package lzfse

/*
#cgo CFLAGS: -I${SRCDIR} -DNDEBUG

// None of these functions calls into Go. The LZVN ones also leave no copy of a
// pointer behind. The LZFSE ones do, in the scratch buffer, so they are not
// marked noescape.
#cgo nocallback lzfse_encode_buffer
#cgo nocallback lzfse_decode_buffer_status
#cgo noescape lzvn_encode_buffer
#cgo nocallback lzvn_encode_buffer
#cgo noescape lzvn_decode_buffer
#cgo nocallback lzvn_decode_buffer

#include <stdlib.h>
#include "lzfse.h"
#include "lzvn_decode_base.h"
#include "lzvn_encode_base.h"

size_t lzvn_decode_buffer(void *__restrict dst, size_t dst_size,
                          const void *__restrict src, size_t src_size);

size_t lzvn_decode_buffer(void *__restrict dst, size_t dst_size,
                          const void *__restrict src, size_t src_size) {
  // Init LZVN decoder state
  lzvn_decoder_state dstate;
  memset(&dstate, 0x00, sizeof(dstate));
  dstate.src = src;
  dstate.src_end = (const unsigned char*) src + src_size;

  dstate.dst_begin = dst;
  dstate.dst = dst;
  dstate.dst_end = (unsigned char*) dst + dst_size;

  dstate.d_prev = 0;
  dstate.end_of_stream = 0;

  // Run LZVN decoder
  lzvn_decode(&dstate);

  // This is how much we decompressed
  return dstate.dst - (unsigned char*) dst;
}
*/
import "C"
import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"unsafe"
)

var (
	// ErrTruncated reports that the input ended before the end-of-stream marker.
	ErrTruncated = errors.New("lzfse: truncated input")
	// ErrCorrupt reports that the input is not a valid LZFSE stream.
	ErrCorrupt = errors.New("lzfse: corrupt input")
	// ErrShortBuffer reports that the output does not fit in the destination.
	ErrShortBuffer = errors.New("lzfse: destination buffer too small")
	// ErrLimitExceeded reports that a stream declares more output than allowed.
	ErrLimitExceeded = errors.New("lzfse: output limit exceeded")
)

// maxStoredSize is INT32_MAX: lzfse_encode_buffer stores only input shorter than
// this uncompressed.
const maxStoredSize = math.MaxInt32

// storedOverhead is the framing around input stored uncompressed: a block header
// and the end-of-stream marker.
const storedOverhead = uncompressedHeaderSize + magicSize

var (
	encodeScratch = sync.Pool{New: func() any { return newScratch(EncodeScratchSize()) }}
	decodeScratch = sync.Pool{New: func() any { return newScratch(DecodeScratchSize()) }}
)

// newScratch returns size bytes aligned for the C state structs, whose widest
// members are 8 bytes.
func newScratch(size uint) *[]byte {
	words := make([]uint64, (size+7)/8)
	scratch := unsafe.Slice((*byte)(unsafe.Pointer(unsafe.SliceData(words))), size)
	return &scratch
}

// dataPtr returns a pointer to the data of buf. It is never nil, because the C
// code does arithmetic on the pointers of empty buffers.
func dataPtr(buf []byte) *byte {
	if len(buf) == 0 {
		return new(byte)
	}
	return unsafe.SliceData(buf)
}

// EncodeScratchSize function as declared in lzfse.h:56
func EncodeScratchSize() uint {
	__ret := C.lzfse_encode_scratch_size()
	__v := (uint)(__ret)
	return __v
}

// fullEncodeCapacity returns a destination size for encoding n bytes that never
// limits the encoder. It always has room to store the input uncompressed.
func fullEncodeCapacity(n uint64) uint64 {
	return max(2*n, n+storedOverhead)
}

// encodeCapacity returns the destination size to try first for encoding n bytes.
//
// Input that does not compress grows by about the framing of its blocks, so there
// is room for a full header per block of literals. That is not always enough,
// because the encoder can end a block early.
//
// Small input gets the full capacity, which costs little. So does input too large
// to be stored, because its encoding has no fallback.
func encodeCapacity(n uint64) uint64 {
	if n < C.LZFSE_ENCODE_LZVN_THRESHOLD || n >= maxStoredSize {
		return fullEncodeCapacity(n)
	}
	return n + (n/literalsPerBlock+1)*maxV2HeaderSize
}

// EncodeBuffer compresses srcBuffer into a new LZFSE stream. Input that does not
// compress is stored uncompressed. It returns an empty slice for empty input or
// on failure.
func EncodeBuffer(srcBuffer []byte) []byte {
	size := uint64(len(srcBuffer))
	capacity, full := encodeCapacity(size), fullEncodeCapacity(size)
	if size == 0 || capacity > math.MaxInt {
		return []byte{}
	}
	enc := encode(srcBuffer, capacity)
	// The encoder also stores input when it runs out of room, so make sure that
	// the capacity was not the reason.
	if capacity < full && full <= math.MaxInt && isStored(enc) {
		enc = encode(srcBuffer, full)
	}
	if len(enc) <= cap(enc)/2 {
		return slices.Clone(enc) // do not keep a mostly unused buffer alive
	}
	return enc
}

// encode compresses src, which is not empty, into a new buffer of the given
// capacity. The result is empty when the stream does not fit.
func encode(src []byte, capacity uint64) []byte {
	dst := make([]byte, capacity)
	scratch := encodeScratch.Get().(*[]byte)
	n := C.lzfse_encode_buffer(
		(*C.uint8_t)(unsafe.Pointer(&dst[0])),
		(C.size_t)(len(dst)),
		(*C.uint8_t)(unsafe.Pointer(&src[0])),
		(C.size_t)(len(src)),
		unsafe.Pointer(&(*scratch)[0]),
	)
	encodeScratch.Put(scratch)
	return dst[:n]
}

// isStored reports whether enc starts with an uncompressed block.
func isStored(enc []byte) bool {
	return len(enc) >= magicSize && binary.LittleEndian.Uint32(enc) == magicUncompressed
}

// DecodeScratchSize function as declared in lzfse.h:94
func DecodeScratchSize() uint {
	__ret := C.lzfse_decode_scratch_size()
	__v := (uint)(__ret)
	return __v
}

// Decode decompresses the LZFSE stream in src into a new buffer.
//
// The error is ErrTruncated or ErrCorrupt when src is not a complete, valid
// stream. The buffer starts at no more than 4 times len(src) and grows only while
// the decoder keeps filling it, so memory follows the real output size, which can
// be thousands of times len(src) for a hostile stream. Use DecodeAll or
// DecodeInto to cap the output of untrusted input.
func Decode(src []byte) ([]byte, error) {
	budget := uint64(len(src))
	if budget <= math.MaxInt/4 {
		budget *= 4
	}
	size := budget
	if declared, _, err := DecodedLen(src); err == nil && declared <= budget {
		size = declared
	}
	for {
		dst := make([]byte, size)
		n, err := DecodeInto(src, dst)
		if err == nil {
			return dst[:n], nil
		}
		if !errors.Is(err, ErrShortBuffer) {
			return nil, err
		}
		if size > math.MaxInt/2 {
			return nil, fmt.Errorf("%w: output exceeds %d bytes", err, size)
		}
		size = max(2*size, budget) // a stream can hold more than it declares
	}
}

// DecodeAll decompresses the LZFSE stream in src into a new buffer of the size
// that DecodedLen returns. Data after the end-of-stream marker is ignored.
//
// The error is ErrLimitExceeded, before any output is allocated, when that size
// is over limit. A limit of 0 means no limit. The error is ErrTruncated or
// ErrCorrupt when src is not a complete, valid stream. Unlike Decode, DecodeAll
// also rejects a stream whose output is not of the size that it declares.
func DecodeAll(src []byte, limit uint64) ([]byte, error) {
	size, _, err := DecodedLen(src)
	if err != nil {
		return nil, err
	}
	if limit == 0 || limit > math.MaxInt {
		limit = math.MaxInt
	}
	if size > limit {
		return nil, fmt.Errorf("%w: declared size %d is over the limit of %d bytes",
			ErrLimitExceeded, size, limit)
	}
	dst := make([]byte, size)
	n, err := DecodeInto(src, dst)
	if errors.Is(err, ErrShortBuffer) {
		return nil, fmt.Errorf("%w: output exceeds the declared %d bytes", ErrCorrupt, size)
	}
	if err != nil {
		return nil, err
	}
	if n != len(dst) {
		return nil, fmt.Errorf("%w: output of %d bytes, declared %d", ErrCorrupt, n, size)
	}
	return dst, nil
}

// DecodeInto decompresses the LZFSE stream in src into dst and returns the
// number of bytes written. A dst of exactly the decompressed size is enough.
//
// The error is ErrShortBuffer when the output does not fit in dst, which then
// holds the first len(dst) bytes of it, and ErrTruncated or ErrCorrupt when src
// is not a complete, valid stream.
func DecodeInto(src, dst []byte) (int, error) {
	scratch := decodeScratch.Get().(*[]byte)
	n, err := decode(src, dst, *scratch)
	decodeScratch.Put(scratch)
	return n, err
}

func decode(src, dst, scratch []byte) (int, error) {
	if len(src) == 0 {
		return 0, ErrTruncated
	}
	result := C.lzfse_decode_buffer_status(
		(*C.uint8_t)(unsafe.Pointer(dataPtr(dst))),
		(C.size_t)(len(dst)),
		(*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(src))),
		(C.size_t)(len(src)),
		unsafe.Pointer(&scratch[0]),
	)
	written := int(result.written)
	switch result.status {
	case C.LZFSE_STATUS_OK:
		return written, nil
	case C.LZFSE_STATUS_DST_FULL:
		return written, ErrShortBuffer
	case C.LZFSE_STATUS_SRC_EMPTY:
		return written, ErrTruncated
	default:
		return written, ErrCorrupt
	}
}

// DecodeBufferInto decodes LZFSE compressed data into a pre-allocated destination buffer.
// This is more efficient than DecodeBuffer when the decompressed size is known,
// as it avoids growing the destination.
//
// Returns the number of bytes written to dst, or 0 on failure. If dst is too
// small, it is filled and len(dst) is returned, which looks the same as output
// of exactly len(dst) bytes. Use DecodeInto to tell these cases apart.
func DecodeBufferInto(src, dst []byte) int {
	scratch := decodeScratch.Get().(*[]byte)
	n := DecodeBufferWithScratch(src, dst, *scratch)
	decodeScratch.Put(scratch)
	return n
}

// DecodeBufferWithScratch decodes LZFSE data into dst using a provided scratch buffer.
// The scratch buffer must be at least DecodeScratchSize() bytes.
// This variant allows full control over all allocations for maximum performance.
//
// The result has the same meaning as for DecodeBufferInto.
func DecodeBufferWithScratch(src, dst, scratch []byte) int {
	if len(src) == 0 || len(dst) == 0 || len(scratch) < int(DecodeScratchSize()) {
		return 0
	}
	n, err := decode(src, dst, scratch)
	if err != nil && !errors.Is(err, ErrShortBuffer) {
		return 0
	}
	return n
}

// DecodeBuffer decompresses the LZFSE stream in srcBuffer into a new buffer. It
// returns an empty slice on failure, which looks the same as a stream with no
// output. Use Decode to get the reason for a failure.
//
// Memory follows the output size without a limit, as for Decode. Use DecodeAll or
// DecodeInto to cap the output of untrusted input.
func DecodeBuffer(srcBuffer []byte) []byte {
	dst, err := Decode(srcBuffer)
	if err != nil {
		return []byte{}
	}
	return dst
}

// EncodeLZVNBuffer function as declared in lzvn_encode_base.c:383
func EncodeLZVNBuffer(srcBuf, dstBuf []byte) uint {
	// The LZFSE scratch size covers LZVN, which LZFSE uses for small input.
	scratch := encodeScratch.Get().(*[]byte)
	n := C.lzvn_encode_buffer(
		unsafe.Pointer(dataPtr(dstBuf)),
		(C.size_t)(len(dstBuf)),
		unsafe.Pointer(dataPtr(srcBuf)),
		(C.size_t)(len(srcBuf)),
		unsafe.Pointer(&(*scratch)[0]),
	)
	encodeScratch.Put(scratch)
	return uint(n)
}

// DecodeLZVNBuffer function as declared in lzfse_internal.h:413
func DecodeLZVNBuffer(encBuf, decBuf []byte) uint {
	return uint(C.lzvn_decode_buffer(
		unsafe.Pointer(dataPtr(decBuf)),
		(C.size_t)(len(decBuf)),
		unsafe.Pointer(dataPtr(encBuf)),
		(C.size_t)(len(encBuf)),
	))
}
