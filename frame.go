package lzfse

import (
	"encoding/binary"
)

// Block magics, as little-endian uint32 values.
const (
	magicEndOfStream  = 0x24787662 // bvx$
	magicUncompressed = 0x2d787662 // bvx-
	magicLZFSEv1      = 0x31787662 // bvx1
	magicLZFSEv2      = 0x32787662 // bvx2
	magicLZVN         = 0x6e787662 // bvxn
)

// Header sizes in bytes.
const (
	magicSize              = 4
	uncompressedHeaderSize = 8
	lzvnHeaderSize         = 12
	lzvnEndSize            = 8                        // of the opcode that ends every LZVN payload
	freqTablesSize         = 2 * (20 + 20 + 64 + 256) // L, M, D and literal symbols
	v1HeaderSize           = 52 + freqTablesSize
	minV2HeaderSize        = 32 // without the compressed frequency tables
	maxV2HeaderSize        = minV2HeaderSize + freqTablesSize

	// The compressed frequency tables hold one code of 2 to 14 bits per symbol.
	minV2TablesSize = freqTablesSize / 2 * 2 / 8
	maxV2TablesSize = freqTablesSize / 2 * 14 / 8
)

// LZFSE block limits, which the decoder enforces too.
const (
	matchesPerBlock  = 10000
	literalsPerBlock = 4 * matchesPerBlock
	// minMatchPayload is the least that the decoder loads before the first match,
	// even in a block without matches: 7 bytes, or 3 in a 32-bit build.
	minMatchPayload = 3
)

// Sizes of the decoder's state tables, which the initial states index.
const (
	literalStates       = 1024
	literalLengthStates = 64
	matchLengthStates   = 64
	distanceStates      = 256
)

// lzfseHeader holds the fields of a bvx1 or bvx2 header that DecodedLen checks.
type lzfseHeader struct {
	size           uint64 // of the header itself
	rawSize        uint64
	literals       uint64
	matches        uint64
	literalPayload uint64
	matchPayload   uint64

	literalState       uint64 // the largest of the four
	literalLengthState uint64
	matchLengthState   uint64
	distanceState      uint64
}

// DecodedLen returns the output size that the LZFSE stream in src declares and
// the number of bytes the stream occupies, up to and including its end-of-stream
// marker. Data after the marker is ignored.
//
// It reads the block headers only, so it does not find errors in the payloads.
// The error is ErrTruncated when src ends before the stream does. It is
// ErrCorrupt when a header is invalid or declares more output than its payload
// can produce.
func DecodedLen(src []byte) (size uint64, consumed int, err error) {
	for {
		rest := src[consumed:]
		if len(rest) < magicSize {
			return 0, 0, ErrTruncated
		}
		if binary.LittleEndian.Uint32(rest) == magicEndOfStream {
			return size, consumed + magicSize, nil
		}
		rawSize, blockSize, err := parseBlock(rest)
		if err != nil {
			return 0, 0, err
		}
		// This cannot overflow: a block declares less than 2^18 bytes of output per
		// byte of src, and src is far smaller than 2^46 bytes.
		size += rawSize
		consumed += int(blockSize) // at most len(rest)
	}
}

// parseBlock returns the declared output size and the total size of the block at
// the start of src, which holds at least a magic.
func parseBlock(src []byte) (rawSize, blockSize uint64, err error) {
	switch binary.LittleEndian.Uint32(src) {
	case magicUncompressed:
		return parseUncompressed(src)
	case magicLZVN:
		return parseLZVN(src)
	case magicLZFSEv1:
		header, err := parseV1Header(src)
		if err != nil {
			return 0, 0, err
		}
		return header.checkBlock(src)
	case magicLZFSEv2:
		header, err := parseV2Header(src)
		if err != nil {
			return 0, 0, err
		}
		return header.checkBlock(src)
	default:
		return 0, 0, ErrCorrupt
	}
}

func parseUncompressed(src []byte) (rawSize, blockSize uint64, err error) {
	if len(src) < uncompressedHeaderSize {
		return 0, 0, ErrTruncated
	}
	rawSize = uint64(binary.LittleEndian.Uint32(src[4:]))
	if rawSize > uint64(len(src)-uncompressedHeaderSize) {
		return 0, 0, ErrTruncated
	}
	return rawSize, uncompressedHeaderSize + rawSize, nil
}

func parseLZVN(src []byte) (rawSize, blockSize uint64, err error) {
	if len(src) < lzvnHeaderSize {
		return 0, 0, ErrTruncated
	}
	rawSize = uint64(binary.LittleEndian.Uint32(src[4:]))
	payload := uint64(binary.LittleEndian.Uint32(src[8:]))
	if payload > uint64(len(src)-lzvnHeaderSize) {
		return 0, 0, ErrTruncated
	}
	if payload < lzvnEndSize || rawSize > maxLZVNOutput(payload) {
		return 0, 0, ErrCorrupt
	}
	return rawSize, lzvnHeaderSize + payload, nil
}

// maxLZVNOutput returns the most output that an LZVN payload of at least
// lzvnEndSize bytes can produce.
//
// The densest opcode is the 2-byte large match of up to 271 bytes. It repeats the
// distance of an earlier match in the block, so the first match has to carry one:
// it produces up to 10 bytes from a 2-byte opcode, or 34 from a 3-byte one.
func maxLZVNOutput(payload uint64) uint64 {
	const largeMatch = 271
	opcodes := payload - lzvnEndSize
	switch {
	case opcodes < 2:
		return 0
	case opcodes%2 == 0:
		return 10 + (opcodes-2)/2*largeMatch
	default:
		return 34 + (opcodes-3)/2*largeMatch
	}
}

func parseV1Header(src []byte) (lzfseHeader, error) {
	if len(src) < v1HeaderSize {
		return lzfseHeader{}, ErrTruncated
	}
	field := func(offset int) uint64 {
		return uint64(binary.LittleEndian.Uint32(src[offset:]))
	}
	state := func(offset int) uint64 {
		return uint64(binary.LittleEndian.Uint16(src[offset:]))
	}
	return lzfseHeader{
		size:           v1HeaderSize,
		rawSize:        field(4),
		literals:       field(12),
		matches:        field(16),
		literalPayload: field(20),
		matchPayload:   field(24),

		literalState:       max(state(32), state(34), state(36), state(38)),
		literalLengthState: state(44),
		matchLengthState:   state(46),
		distanceState:      state(48),
	}, nil
}

func parseV2Header(src []byte) (lzfseHeader, error) {
	if len(src) < minV2HeaderSize {
		return lzfseHeader{}, ErrTruncated
	}
	size := uint64(binary.LittleEndian.Uint32(src[24:]))
	if size > uint64(len(src)) {
		return lzfseHeader{}, ErrTruncated
	}
	tables := size - minV2HeaderSize // wraps around when size is too small
	if tables != 0 && (tables < minV2TablesSize || tables > maxV2TablesSize) {
		return lzfseHeader{}, ErrCorrupt
	}
	const (
		mask      = 1<<20 - 1
		stateMask = 1<<10 - 1
	)
	fields0 := binary.LittleEndian.Uint64(src[8:])
	fields1 := binary.LittleEndian.Uint64(src[16:])
	fields2 := binary.LittleEndian.Uint64(src[24:])
	return lzfseHeader{
		size:           size,
		rawSize:        uint64(binary.LittleEndian.Uint32(src[4:])),
		literals:       fields0 & mask,
		literalPayload: fields0 >> 20 & mask,
		matches:        fields0 >> 40 & mask,
		matchPayload:   fields1 >> 40 & mask,

		// The literal states have 10 bits here, so they are always in range.
		literalLengthState: fields2 >> 32 & stateMask,
		matchLengthState:   fields2 >> 42 & stateMask,
		distanceState:      fields2 >> 52 & stateMask,
	}, nil
}

// checkBlock returns the results of parseBlock for the block at the start of src
// that has header h.
func (h lzfseHeader) checkBlock(src []byte) (rawSize, blockSize uint64, err error) {
	blockSize = h.size + h.literalPayload + h.matchPayload
	if blockSize > uint64(len(src)) {
		return 0, 0, ErrTruncated
	}
	if !h.inRange() || h.rawSize > h.maxOutput() {
		return 0, 0, ErrCorrupt
	}
	return h.rawSize, blockSize, nil
}

// inRange reports whether the fields of h are within the limits of the decoder.
func (h lzfseHeader) inRange() bool {
	return h.literals <= literalsPerBlock &&
		h.matches <= matchesPerBlock &&
		h.matchPayload >= minMatchPayload &&
		h.literalState < literalStates &&
		h.literalLengthState < literalLengthStates &&
		h.matchLengthState < matchLengthStates &&
		h.distanceState < distanceStates
}

// maxOutput returns the most output that a block with header h can produce: its
// matches, and up to 315 literals before each of them. A match of up to 15 bytes
// can take no payload at all. Longer ones store extra length bits, and the most
// bytes per bit come from the longest, which adds 2344 bytes for 11 bits.
func (h lzfseHeader) maxOutput() uint64 {
	const (
		maxLiterals  = 315
		maxFreeMatch = 15
		maxMatch     = 2359
		maxMatchBits = 11
	)
	extra := h.matchPayload * 8 * (maxMatch - maxFreeMatch) / maxMatchBits
	return min(h.literals, h.matches*maxLiterals) +
		min(h.matches*maxMatch, h.matches*maxFreeMatch+extra)
}
