package lzfse

import (
	"bytes"
	"encoding/binary"
	"errors"
	"maps"
	"math"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
)

// v2Frequencies decodes the frequency tables of a bvx2 header.
func v2Frequencies(tables []byte) []uint16 {
	sizes := [32]int{
		2, 3, 2, 5, 2, 3, 2, 8, 2, 3, 2, 5, 2, 3, 2, 14,
		2, 3, 2, 5, 2, 3, 2, 8, 2, 3, 2, 5, 2, 3, 2, 14,
	}
	values := [32]uint16{
		0, 2, 1, 4, 0, 3, 1, 0, 0, 2, 1, 5, 0, 3, 1, 0,
		0, 2, 1, 6, 0, 3, 1, 0, 0, 2, 1, 7, 0, 3, 1, 0,
	}
	padded := append(bytes.Clone(tables), 0, 0, 0, 0)
	pos := 0
	freqs := make([]uint16, freqTablesSize/2)
	for i := range freqs {
		bits := binary.LittleEndian.Uint32(padded[pos/8:]) >> (pos % 8)
		size := sizes[bits&31]
		switch size {
		case 8:
			freqs[i] = uint16(8 + bits>>4&0xf)
		case 14:
			freqs[i] = uint16(24 + bits>>4&0x3ff)
		default:
			freqs[i] = values[bits&31]
		}
		pos += size
	}
	return freqs
}

// v1Stream converts a stream that starts with a bvx2 block to one that starts
// with a bvx1 block, which EncodeBuffer never emits.
func v1Stream(t *testing.T, v2 []byte) []byte {
	t.Helper()
	header, err := parseV2Header(v2)
	if err != nil {
		t.Fatalf("parseV2Header() error = %v", err)
	}
	le := binary.LittleEndian
	fields0, fields1, fields2 := le.Uint64(v2[8:]), le.Uint64(v2[16:]), le.Uint64(v2[24:])
	enc := []byte("bvx1")
	for _, value := range []uint64{
		header.rawSize, header.literalPayload + header.matchPayload,
		header.literals, header.matches, header.literalPayload, header.matchPayload,
		(fields0 >> 60 & 7) - 7,
	} {
		enc = le.AppendUint32(enc, uint32(value))
	}
	for shift := 0; shift < 40; shift += 10 {
		enc = le.AppendUint16(enc, uint16(fields1>>shift&0x3ff))
	}
	enc = le.AppendUint32(enc, uint32((fields1>>60&7)-7))
	for shift := 32; shift < 62; shift += 10 {
		enc = le.AppendUint16(enc, uint16(fields2>>shift&0x3ff))
	}
	for _, freq := range v2Frequencies(v2[minV2HeaderSize:header.size]) {
		enc = le.AppendUint16(enc, freq)
	}
	enc = append(enc, 0, 0) // struct padding
	return append(enc, v2[header.size:]...)
}

type sample struct{ enc, raw []byte }

// frameSamples returns a stream of each block type, and one that has them all.
func frameSamples(t *testing.T) map[string]sample {
	t.Helper()
	samples := map[string]sample{}
	for magic, raw := range blockSamples() {
		samples[magic] = sample{encodeSample(t, magic, raw), raw}
	}
	samples["bvx1"] = sample{v1Stream(t, samples["bvx2"].enc), samples["bvx2"].raw}
	var all sample
	for _, magic := range []string{"bvx-", "bvx1", "bvx2", "bvxn"} {
		all.enc = append(all.enc, bytes.TrimSuffix(samples[magic].enc, []byte(endOfStream))...)
		all.raw = append(all.raw, samples[magic].raw...)
	}
	all.enc = append(all.enc, endOfStream...)
	samples["all"] = all
	samples["empty"] = sample{[]byte(endOfStream), []byte{}}
	return samples
}

// withRawSize returns enc with the declared size of its first block replaced.
func withRawSize(enc []byte, size uint32) []byte {
	enc = bytes.Clone(enc)
	binary.LittleEndian.PutUint32(enc[4:], size)
	return enc
}

func TestDecodedLen(t *testing.T) {
	for name, s := range frameSamples(t) {
		for _, trailer := range []string{"", "x", "bvx-", endOfStream} {
			src := append(bytes.Clone(s.enc), trailer...)
			size, consumed, err := DecodedLen(src)
			if err != nil || size != uint64(len(s.raw)) || consumed != len(s.enc) {
				t.Errorf("%s + %q: DecodedLen() = %d, %d, %v; want %d, %d, nil",
					name, trailer, size, consumed, err, len(s.raw), len(s.enc))
			}
			if got, err := DecodeAll(src, 0); err != nil || !bytes.Equal(got, s.raw) {
				t.Errorf("%s + %q: DecodeAll() = %d bytes, %v", name, trailer, len(got), err)
			}
		}
	}
}

func TestDecodedLenHighRatio(t *testing.T) {
	raw := make([]byte, 4<<20)
	enc := EncodeBuffer(raw)
	if size, consumed, err := DecodedLen(enc); err != nil || size != 4<<20 || consumed != len(enc) {
		t.Errorf("DecodedLen() = %d, %d, %v; want %d, %d, nil", size, consumed, err, 4<<20, len(enc))
	}
}

// v2Block returns a bvx2 block of which only the given fields are not zero. A
// header size of minV2HeaderSize means that the frequency tables are omitted.
func v2Block(rawSize uint32, literals, matches uint64, headerSize, matchPayload int) []byte {
	le := binary.LittleEndian
	block := le.AppendUint32([]byte("bvx2"), rawSize)
	block = le.AppendUint64(block, literals|matches<<40)
	block = le.AppendUint64(block, uint64(matchPayload)<<40|7<<60)
	block = le.AppendUint64(block, uint64(headerSize))
	return append(block, make([]byte, headerSize-minV2HeaderSize+matchPayload)...)
}

// checkCorrupt reports whether DecodedLen and DecodeAll reject src.
func checkCorrupt(t *testing.T, name string, src []byte) {
	t.Helper()
	size, consumed, err := DecodedLen(src)
	if !errors.Is(err, ErrCorrupt) || size != 0 || consumed != 0 {
		t.Errorf("%s: DecodedLen() = %d, %d, %v; want 0, 0, ErrCorrupt", name, size, consumed, err)
	}
	if got, err := DecodeAll(src, 0); !errors.Is(err, ErrCorrupt) || got != nil {
		t.Errorf("%s: DecodeAll() = %d bytes, %v; want nil, ErrCorrupt", name, len(got), err)
	}
}

// checkDeclares reports whether DecodedLen accepts all of src with this size.
func checkDeclares(t *testing.T, name string, src []byte, want uint64) {
	t.Helper()
	if size, consumed, err := DecodedLen(src); err != nil || size != want || consumed != len(src) {
		t.Errorf("%s: DecodedLen() = %d, %d, %v; want %d, %d, nil",
			name, size, consumed, err, want, len(src))
	}
}

func TestDecodedLenTruncated(t *testing.T) {
	for name, s := range frameSamples(t) {
		for n := range s.enc {
			size, consumed, err := DecodedLen(s.enc[:n])
			if !errors.Is(err, ErrTruncated) || size != 0 || consumed != 0 {
				t.Fatalf("%s: DecodedLen(%d of %d bytes) = %d, %d, %v; want 0, 0, ErrTruncated",
					name, n, len(s.enc), size, consumed, err)
			}
			if got, err := DecodeAll(s.enc[:n], 0); !errors.Is(err, ErrTruncated) || got != nil {
				t.Fatalf("%s: DecodeAll(%d of %d bytes) error = %v", name, n, len(s.enc), err)
			}
		}
	}
}

func TestDecodedLenCorrupt(t *testing.T) {
	samples := frameSamples(t)
	v2 := samples["bvx2"].enc
	shortHeader := bytes.Clone(v2)
	binary.LittleEndian.PutUint32(shortHeader[24:], minV2HeaderSize-1)
	manyLiterals := bytes.Clone(samples["bvx1"].enc)
	binary.LittleEndian.PutUint32(manyLiterals[12:], literalsPerBlock+1)
	manyMatches := bytes.Clone(samples["bvx1"].enc)
	binary.LittleEndian.PutUint32(manyMatches[16:], matchesPerBlock+1)
	noMatchPayload := append([]byte("bvx2"), make([]byte, minV2HeaderSize-magicSize)...)
	binary.LittleEndian.PutUint32(noMatchPayload[4:], literalsPerBlock+15*matchesPerBlock)
	binary.LittleEndian.PutUint64(noMatchPayload[8:], literalsPerBlock|matchesPerBlock<<40)
	binary.LittleEndian.PutUint32(noMatchPayload[24:], minV2HeaderSize)

	for name, src := range map[string][]byte{
		"magic":              []byte("bvx?"),
		"bvx2 header size":   shortHeader,
		"literal count":      manyLiterals,
		"match count":        manyMatches,
		"bvx1 size":          withRawSize(samples["bvx1"].enc, math.MaxUint32),
		"bvx2 size":          withRawSize(v2, math.MaxUint32),
		"bvxn size":          withRawSize(samples["bvxn"].enc, math.MaxUint32),
		"bvx2 empty payload": append(noMatchPayload, endOfStream...),
		"bvxn empty payload": []byte("bvxn\xff\xff\xff\xff\x00\x00\x00\x00" + endOfStream),
	} {
		checkCorrupt(t, name, src)
	}
}

func TestDecodedLenLiteralLimit(t *testing.T) {
	const maxOutputPerMatch = 315 + 2359
	for name, tc := range map[string]struct {
		rawSize  uint32
		literals uint64
		matches  uint64
		corrupt  bool
	}{
		"no matches":                {0, literalsPerBlock, 0, false},
		"no matches, 1 byte":        {1, literalsPerBlock, 0, true},
		"no matches, all literals":  {literalsPerBlock, literalsPerBlock, 0, true},
		"one match":                 {maxOutputPerMatch, literalsPerBlock, 1, false},
		"one match, 1 byte over":    {maxOutputPerMatch + 1, literalsPerBlock, 1, true},
		"one match, all literals":   {literalsPerBlock, literalsPerBlock, 1, true},
		"one match, few literals":   {4 + 2359, 4, 1, false},
		"one match, 1 literal over": {4 + 2359 + 1, 4, 1, true},
	} {
		src := append(v2Block(tc.rawSize, tc.literals, tc.matches, minV2HeaderSize, 8), endOfStream...)
		if tc.corrupt {
			checkCorrupt(t, name, src)
		} else {
			checkDeclares(t, name, src, uint64(tc.rawSize))
		}
	}
}

func TestDecodedLenV2HeaderSize(t *testing.T) {
	const minTables, maxTables = minV2HeaderSize + 90, minV2HeaderSize + 630
	for _, headerSize := range []int{minV2HeaderSize, minTables, maxTables} {
		src := append(v2Block(1, 4, 1, headerSize, 8), endOfStream...)
		checkDeclares(t, "valid header size", src, 1)
	}
	for _, headerSize := range []int{33, minTables - 1, maxTables + 1, maxV2HeaderSize, 753} {
		src := append(v2Block(1, 4, 1, headerSize, 8), endOfStream...)
		checkCorrupt(t, "invalid header size", src)
		if _, err := DecodeInto(src, make([]byte, 1)); !errors.Is(err, ErrCorrupt) {
			t.Errorf("header size %d: DecodeInto() error = %v, want ErrCorrupt", headerSize, err)
		}
	}
}

func TestDecodedLenV1States(t *testing.T) {
	raw := bytes.Repeat([]byte("abcdefgh"), 1000)
	enc := v1Stream(t, encodeSample(t, "bvx2", raw))
	for offset, states := range map[int]uint16{
		32: literalStates, 34: literalStates, 36: literalStates, 38: literalStates,
		44: literalLengthStates, 46: matchLengthStates, 48: distanceStates,
	} {
		src := bytes.Clone(enc)
		binary.LittleEndian.PutUint16(src[offset:], states-1)
		checkDeclares(t, "largest state", src, uint64(len(raw)))
		for _, state := range []uint16{states, math.MaxUint16} {
			binary.LittleEndian.PutUint16(src[offset:], state)
			checkCorrupt(t, "state out of range", src)
		}
	}
}

func TestDecodedLenV2States(t *testing.T) {
	const maxState = 1<<10 - 1
	raw := bytes.Repeat([]byte("abcdefgh"), 1000)
	enc := encodeSample(t, "bvx2", raw)
	withState := func(offset, shift int, state uint64) []byte {
		src := bytes.Clone(enc)
		fields := binary.LittleEndian.Uint64(src[offset:])
		fields = fields&^(maxState<<shift) | state<<shift
		binary.LittleEndian.PutUint64(src[offset:], fields)
		return src
	}
	for shift, states := range map[int]uint64{
		32: literalLengthStates, 42: matchLengthStates, 52: distanceStates,
	} {
		checkDeclares(t, "largest state", withState(24, shift, states-1), uint64(len(raw)))
		checkCorrupt(t, "state out of range", withState(24, shift, states))
		checkCorrupt(t, "largest field value", withState(24, shift, maxState))
	}
	for shift := 0; shift < 40; shift += 10 { // these cannot be out of range
		checkDeclares(t, "literal state", withState(16, shift, maxState), uint64(len(raw)))
	}
}

func TestDecodedLenLZVNPayloadSize(t *testing.T) {
	for _, n := range []int{0, 1, 7} { // no room for the end opcode
		src := append([]byte("bvxn\x00\x00\x00\x00"), byte(n), 0, 0, 0)
		src = append(src, []byte{6, 0, 0, 0, 0, 0, 0, 0}[:n]...)
		checkCorrupt(t, "short payload", append(bytes.Clone(src), endOfStream...))
		if _, _, err := DecodedLen(src[:len(src)-1]); !errors.Is(err, ErrTruncated) {
			t.Errorf("cut payload of %d bytes: DecodedLen() error = %v, want ErrTruncated", n, err)
		}
	}
	const nop = 0x0e
	checkDeclares(t, "end opcode only", lzvnStream(0), 0)
	checkDeclares(t, "1 opcode byte", lzvnStream(0, nop), 0)
	for _, rawSize := range []int{1, 15, 135, 271} { // needs at least 2 opcode bytes
		checkCorrupt(t, "1 opcode byte", lzvnStream(rawSize, nop))
	}
}

func TestMaxLZVNOutputIsReachable(t *testing.T) {
	const prefix = 64 // bytes that the first match can refer to
	first := append([]byte("bvx-\x40\x00\x00\x00"), make([]byte, prefix)...)
	for _, opcodes := range [][]byte{
		{0x38, 10},                     // match of 10 at distance 10
		{0xa7, 0xa3, 0x00},             // match of 34 at distance 40
		{0x38, 10, 0xf0, 0xff},         // and a match of 271
		{0xa7, 0xa3, 0x00, 0xf0, 0xff}, // and a match of 271
	} {
		limit := int(maxLZVNOutput(uint64(len(opcodes) + lzvnEndSize)))
		stream := slices.Concat(first, lzvnStream(limit, opcodes...))
		if got, err := DecodeAll(stream, 0); err != nil || len(got) != prefix+limit {
			t.Errorf("% x: DecodeAll() = %d bytes, %v; want %d", opcodes, len(got), err, prefix+limit)
		}
		checkCorrupt(t, "over the limit", slices.Concat(first, lzvnStream(limit+1, opcodes...)))
	}
}

func TestDecodedLenLZVNLimit(t *testing.T) {
	// One literal, then only the densest opcode: large matches of 271 bytes.
	const matches = 1000
	opcodes := []byte{0xe1, 'a', 0x00, 0x01} // match of 3 at distance 1
	opcodes = append(opcodes, bytes.Repeat([]byte{0xf0, 0xff}, matches)...)
	want := bytes.Repeat([]byte{'a'}, 1+3+271*matches)
	src := lzvnStream(len(want), opcodes...)
	if got, err := DecodeAll(src, 0); err != nil || !bytes.Equal(got, want) {
		t.Errorf("DecodeAll() = %d bytes, %v; want %d", len(got), err, len(want))
	}
	limit := maxLZVNOutput(uint64(len(opcodes) + 8))
	if _, _, err := DecodedLen(withRawSize(src, uint32(limit))); err != nil {
		t.Errorf("DecodedLen() at the limit: error = %v", err)
	}
	if _, _, err := DecodedLen(withRawSize(src, uint32(limit+1))); !errors.Is(err, ErrCorrupt) {
		t.Errorf("DecodedLen() over the limit: error = %v, want ErrCorrupt", err)
	}
}

func TestDecodeAllLimit(t *testing.T) {
	for name, s := range frameSamples(t) {
		size := uint64(len(s.raw))
		for _, limit := range []uint64{0, size, size + 1, math.MaxUint64} {
			got, err := DecodeAll(s.enc, limit)
			if err != nil || !bytes.Equal(got, s.raw) {
				t.Errorf("%s: DecodeAll(limit %d) = %d bytes, %v", name, limit, len(got), err)
			}
		}
	}
}

func TestDecodeAllOverLimit(t *testing.T) {
	raw := blockSamples()["bvx2"] // 22000 bytes
	got, err := DecodeAll(EncodeBuffer(raw), uint64(len(raw)-1))
	if !errors.Is(err, ErrLimitExceeded) || got != nil {
		t.Fatalf("DecodeAll() = %d bytes, %v; want nil, ErrLimitExceeded", len(got), err)
	}
	if msg := err.Error(); !strings.Contains(msg, "22000") || !strings.Contains(msg, "21999") {
		t.Errorf("error %q does not name the size and the limit", msg)
	}
}

func TestDecodeMisdeclaredSize(t *testing.T) {
	// The decoder ignores the declared size of these blocks, and so does Decode.
	samples := frameSamples(t)
	for _, magic := range []string{"bvx1", "bvx2"} {
		s := samples[magic]
		for _, size := range []uint32{
			0, 1, uint32(len(s.raw) - 1), uint32(len(s.raw) + 1), math.MaxUint32,
		} {
			src := withRawSize(s.enc, size)
			if got, err := Decode(src); err != nil || !bytes.Equal(got, s.raw) {
				t.Errorf("%s declaring %d: Decode() = %d bytes, %v", magic, size, len(got), err)
			}
			if got, err := DecodeAll(src, 0); !errors.Is(err, ErrCorrupt) || got != nil {
				t.Errorf("%s declaring %d: DecodeAll() = %d bytes, %v; want nil, ErrCorrupt",
					magic, size, len(got), err)
			}
		}
	}
}

func TestDecodeAllShortOutput(t *testing.T) {
	v2 := encodeSample(t, "bvx2", bytes.Repeat([]byte("abcdefgh"), 1000))
	for magic, enc := range map[string][]byte{"bvx1": v1Stream(t, v2), "bvx2": v2} {
		src := withRawSize(enc, 8001)
		checkDeclares(t, magic, src, 8001)
		got, err := DecodeAll(src, 0)
		if !errors.Is(err, ErrCorrupt) || got != nil {
			t.Fatalf("%s: DecodeAll() = %d bytes, %v; want nil, ErrCorrupt", magic, len(got), err)
		}
		if msg := err.Error(); !strings.Contains(msg, "8000") || !strings.Contains(msg, "8001") {
			t.Errorf("%s: error %q does not name both sizes", magic, msg)
		}
	}
}

func TestDecodeAllocatesExactSize(t *testing.T) {
	const size = 64 << 10 // a Go size class, so that make does not round it up
	highRatio := EncodeBuffer(bytes.Repeat([]byte("exact size "), size)[:size])
	if got, err := DecodeAll(highRatio, 0); err != nil || len(got) != size || cap(got) != size {
		t.Errorf("DecodeAll() = len %d, cap %d, %v; want %d", len(got), cap(got), err, size)
	}
	// Decode does so only within 4 times the input.
	lowRatio := EncodeBuffer(append(randomBytes(size/2), make([]byte, size/2)...))
	if got, err := Decode(lowRatio); err != nil || len(got) != size || cap(got) != size {
		t.Errorf("Decode() = len %d, cap %d, %v; want %d", len(got), cap(got), err, size)
	}
}

// allocatedBytes returns the number of bytes that f allocates in Go.
func allocatedBytes(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func TestDecodeCorruptAllocation(t *testing.T) {
	blocks := bytes.Repeat(v2Block(190000, literalsPerBlock, matchesPerBlock, minV2HeaderSize, 7), 128)
	complete := append(bytes.Clone(blocks), endOfStream...)
	checkDeclares(t, "complete", complete, 128*190000)

	// A block with an undefined opcode, before one that has 4 MiB of output.
	zeros := EncodeBuffer(make([]byte, 4<<20))
	badOpcode := append(bytes.TrimSuffix(lzvnStream(1, 0x1e), []byte(endOfStream)), zeros...)
	possible := append(bytes.TrimSuffix(lzvnStream(1, 0x1e, 0), []byte(endOfStream)), zeros...)
	checkDeclares(t, "possible size", possible, 1+4<<20)

	for name, src := range map[string][]byte{
		"complete": complete, "no end of stream": blocks,
		"bad opcode": badOpcode, "bad opcode, possible size": possible,
	} {
		// The slack is for the rounding of allocations.
		limit := uint64(4*len(src)) + uint64(DecodeScratchSize()) + 16<<10
		if n := allocatedBytes(func() {
			if got, err := Decode(src); !errors.Is(err, ErrCorrupt) || got != nil {
				t.Errorf("%s: Decode() = %d bytes, %v; want nil, ErrCorrupt", name, len(got), err)
			}
		}); n > limit {
			t.Errorf("%s: Decode() of %d bytes allocated %d, want at most %d", name, len(src), n, limit)
		}
		if n := allocatedBytes(func() {
			if got := DecodeBuffer(src); len(got) != 0 {
				t.Errorf("%s: DecodeBuffer() = %d bytes, want 0", name, len(got))
			}
		}); n > limit {
			t.Errorf("%s: DecodeBuffer() of %d bytes allocated %d, want at most %d",
				name, len(src), n, limit)
		}
	}
}

func TestDecodeKeepsNoUndeliveredCapacity(t *testing.T) {
	// Literals without a match, which are never output.
	block := v2Block(literalsPerBlock, literalsPerBlock, 0, minV2HeaderSize, 7)
	src := append(bytes.Repeat(block, 128), endOfStream...)
	checkCorrupt(t, "literals without matches", src)
	got, err := Decode(src)
	if err != nil || len(got) != 0 || cap(got) > 5*len(src) {
		t.Errorf("Decode() = len %d, cap %d, %v; want 0, at most %d, nil",
			len(got), cap(got), err, 5*len(src))
	}
}

// decodeGrowing decodes src without use of the declared sizes.
func decodeGrowing(src []byte) ([]byte, error) {
	for size := 4 * len(src); ; size *= 2 {
		dst := make([]byte, size)
		n, err := DecodeInto(src, dst)
		if err == nil {
			return dst[:n], nil
		}
		if !errors.Is(err, ErrShortBuffer) {
			return nil, err
		}
	}
}

// mutate returns a copy of enc with some bits flipped, and sometimes cut short.
func mutate(rng *rand.Rand, enc []byte) []byte {
	src := bytes.Clone(enc)
	limit := len(src)
	if rng.IntN(2) == 0 {
		limit = min(limit, minV2HeaderSize) // aim at the header of the first block
	}
	for range 1 + rng.IntN(3) {
		src[rng.IntN(limit)] ^= 1 << rng.IntN(8)
	}
	if rng.IntN(4) == 0 {
		src = src[:rng.IntN(len(src)+1)]
	}
	return src
}

func TestDecodeMatchesGrowingDecode(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	samples := frameSamples(t)
	for _, name := range slices.Sorted(maps.Keys(samples)) { // so that rng repeats
		for range 2000 {
			src := mutate(rng, samples[name].enc)
			got, gotErr := Decode(src)
			want, wantErr := decodeGrowing(src)
			if !errors.Is(gotErr, wantErr) || !bytes.Equal(got, want) || (got == nil) != (want == nil) {
				t.Fatalf("%s: Decode(% x) = %d bytes, %v; want %d bytes, %v",
					name, src[:min(len(src), 40)], len(got), gotErr, len(want), wantErr)
			}
		}
	}
}

func TestEncodeBufferIncompressible(t *testing.T) {
	for _, size := range []int{12, 100, 4095, 4096, 5000, 40000, 40001, 1 << 20} {
		raw := randomBytes(size)
		enc := EncodeBuffer(raw)
		if got, err := DecodeAll(enc, uint64(size)); err != nil || !bytes.Equal(got, raw) {
			t.Errorf("%d bytes round-tripped to %d bytes, %v", size, len(got), err)
		}
		if size >= 4096 && !bytes.HasPrefix(enc, []byte("bvx2")) {
			t.Errorf("%d bytes were not encoded as bvx2: % x", size, enc[:4])
		}
	}
}

func TestEncodeBufferSmallGrowth(t *testing.T) {
	for size := 1; size <= 64; size++ {
		if enc := EncodeBuffer(make([]byte, size)); len(enc) > size+storedOverhead {
			t.Errorf("%d zeros grew to %d bytes, want at most %d", size, len(enc), size+storedOverhead)
		}
	}
}

func TestEncodeBufferReleasesUnusedCapacity(t *testing.T) {
	if enc := EncodeBuffer(make([]byte, 4<<20)); cap(enc) > 2*len(enc) {
		t.Errorf("EncodeBuffer() = len %d, cap %d", len(enc), cap(enc))
	}
}

func TestEncodeCapacity(t *testing.T) {
	for n, want := range map[uint64]uint64{
		1:                    1 + storedOverhead,
		20:                   40,
		4095:                 2 * 4095, // the largest input that LZVN encodes
		4096:                 4096 + maxV2HeaderSize,
		literalsPerBlock - 1: literalsPerBlock - 1 + maxV2HeaderSize,
		literalsPerBlock:     literalsPerBlock + 2*maxV2HeaderSize,
		math.MaxInt32:        2 * math.MaxInt32, // too large to store uncompressed
	} {
		if got := encodeCapacity(n); got != want {
			t.Errorf("encodeCapacity(%d) = %d, want %d", n, got, want)
		}
	}
}

func TestEncodeBufferEarlyBlockSplit(t *testing.T) {
	// A match near the end makes the encoder start a second block, for which the
	// first capacity has no room.
	raw := make([]byte, literalsPerBlock-1)
	_, _ = rand.NewChaCha8([32]byte{}).Read(raw) // never fails
	copy(raw[39960:], raw[:8])
	if enc := encode(raw, encodeCapacity(uint64(len(raw)))); !isStored(enc) {
		t.Fatalf("the first capacity is enough: % x", enc[:4])
	}
	enc := EncodeBuffer(raw)
	if !bytes.HasPrefix(enc, []byte("bvx2")) || len(enc) != 40557 {
		t.Errorf("EncodeBuffer() = %d bytes, % x; want 40557 bytes of bvx2", len(enc), enc[:4])
	}
	if got, err := DecodeAll(enc, 0); err != nil || !bytes.Equal(got, raw) {
		t.Errorf("DecodeAll() = %d bytes, %v; want the input", len(got), err)
	}
}

func TestEncodeBufferIgnoresCapacity(t *testing.T) {
	random := randomBytes(3*literalsPerBlock + 1)
	for _, size := range []int{
		1, 7, 8, 100, 753, 4095, 4096, 39600, 39690, 39984, 39985, 39999,
		40000, 40001, 79380, 79999, 80000, 119070, 119999, 120001,
	} {
		raw := bytes.Clone(random[:size])
		copy(raw[max(0, size-39):], raw[:min(size, 8)])
		want := encode(raw, fullEncodeCapacity(uint64(size)))
		if got := EncodeBuffer(raw); !bytes.Equal(got, want) {
			t.Errorf("%d bytes: EncodeBuffer() = %d bytes, % x; want %d bytes, % x",
				size, len(got), got[:4], len(want), want[:4])
		}
	}
}

func TestLZVNEmptyBuffers(t *testing.T) {
	endOpcode := []byte{6, 0, 0, 0, 0, 0, 0, 0}
	for _, empty := range [][]byte{nil, {}} {
		dst := make([]byte, 16)
		if n := EncodeLZVNBuffer(empty, dst); !bytes.Equal(dst[:n], endOpcode) {
			t.Errorf("EncodeLZVNBuffer(empty) = % x, want % x", dst[:n], endOpcode)
		}
		if n := EncodeLZVNBuffer([]byte("some input"), empty); n != 0 {
			t.Errorf("EncodeLZVNBuffer() to an empty buffer = %d, want 0", n)
		}
		if n := EncodeLZVNBuffer(empty, empty); n != 0 {
			t.Errorf("EncodeLZVNBuffer(empty) to an empty buffer = %d, want 0", n)
		}
		if n := DecodeLZVNBuffer(empty, dst); n != 0 {
			t.Errorf("DecodeLZVNBuffer(empty) = %d, want 0", n)
		}
		if n := DecodeLZVNBuffer(endOpcode, empty); n != 0 {
			t.Errorf("DecodeLZVNBuffer() to an empty buffer = %d, want 0", n)
		}
		if n := DecodeLZVNBuffer(empty, empty); n != 0 {
			t.Errorf("DecodeLZVNBuffer(empty) to an empty buffer = %d, want 0", n)
		}
	}
}

func encodeLZVN(raw []byte) []byte {
	dst := make([]byte, 2*len(raw))
	return dst[:EncodeLZVNBuffer(raw, dst)]
}

// checkCodecs reports output that differs from that of the samples.
func checkCodecs(t *testing.T, samples map[string]sample, lzvn []byte) {
	for name, s := range samples {
		if got, err := Decode(s.enc); err != nil || !bytes.Equal(got, s.raw) {
			t.Errorf("%s: Decode() = %d bytes, %v", name, len(got), err)
		}
	}
	for _, magic := range []string{"bvx-", "bvx2", "bvxn"} {
		if got := EncodeBuffer(samples[magic].raw); !bytes.Equal(got, samples[magic].enc) {
			t.Errorf("%s: EncodeBuffer() output changed", magic)
		}
	}
	if !bytes.Equal(encodeLZVN(samples["bvxn"].raw), lzvn) {
		t.Error("EncodeLZVNBuffer() output changed")
	}
}

func TestPooledScratchConcurrently(t *testing.T) {
	samples := frameSamples(t)
	lzvn := encodeLZVN(samples["bvxn"].raw)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				checkCodecs(t, samples, lzvn)
			}
		})
	}
	wg.Wait()
}

func TestDecodeIntoReusesScratch(t *testing.T) {
	raw := randomBytes(100)
	enc, dst := EncodeBuffer(raw), make([]byte, len(raw))
	// The race detector makes the pool drop some buffers, so allow fewer than one
	// allocation per run on average, which AllocsPerRun rounds down to 0.
	allocs := testing.AllocsPerRun(1000, func() {
		if _, err := DecodeInto(enc, dst); err != nil {
			t.Errorf("DecodeInto() error = %v", err)
		}
	})
	if allocs != 0 {
		t.Errorf("DecodeInto() made %v allocations, want 0", allocs)
	}
}
