package lzfse

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math/rand/v2"
	"testing"
	"time"
)

const endOfStream = "bvx$"

func randomBytes(n int) []byte {
	buf := make([]byte, n)
	_, _ = rand.NewChaCha8([32]byte{1}).Read(buf) // never fails
	return buf
}

// blockSamples returns one input per block type EncodeBuffer can emit.
func blockSamples() map[string][]byte {
	return map[string][]byte{
		"bvx-": randomBytes(100),
		"bvxn": bytes.Repeat([]byte("lzvn block "), 100),
		"bvx2": append(randomBytes(2000), make([]byte, 20000)...),
	}
}

func encodeSample(t *testing.T, magic string, raw []byte) []byte {
	t.Helper()
	enc := EncodeBuffer(raw)
	if !bytes.HasPrefix(enc, []byte(magic)) {
		t.Fatalf("EncodeBuffer() did not start with a %s block: % x", magic, enc[:4])
	}
	return enc
}

func TestDecodeLargeHighRatio(t *testing.T) {
	// The first 4x destination is too small and the next one is over 50 MB.
	raw := append(randomBytes(64<<10), make([]byte, 256<<10)...)
	block := bytes.TrimSuffix(EncodeBuffer(raw), []byte(endOfStream))
	repeats := 7<<20/len(block) + 1
	enc := append(bytes.Repeat(block, repeats), endOfStream...)
	want := bytes.Repeat(raw, repeats)
	if len(want) < 4*len(enc) {
		t.Fatalf("sample expands %d bytes to only %d", len(enc), len(want))
	}

	if got := DecodeBuffer(enc); !bytes.Equal(got, want) {
		t.Errorf("DecodeBuffer() returned %d bytes, want %d matching bytes", len(got), len(want))
	}
}

func TestDecodeGrowsRepeatedly(t *testing.T) {
	want := make([]byte, 4<<20)
	got, err := Decode(EncodeBuffer(want))
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("Decode() returned %d bytes, want %d zeros", len(got), len(want))
	}
}

func TestDecodeEmptyStream(t *testing.T) {
	got, err := Decode([]byte(endOfStream))
	if err != nil || len(got) != 0 {
		t.Errorf("Decode() = %d bytes, %v; want 0 bytes, nil", len(got), err)
	}
}

func TestDecodeTruncated(t *testing.T) {
	for magic, raw := range blockSamples() {
		t.Run(magic, func(t *testing.T) {
			enc := encodeSample(t, magic, raw)
			exact := make([]byte, len(raw))
			roomy := make([]byte, len(raw)+1)
			for n := range enc {
				if _, err := Decode(enc[:n]); !errors.Is(err, ErrTruncated) {
					t.Fatalf("Decode(%d of %d bytes) error = %v", n, len(enc), err)
				}
				if _, err := DecodeInto(enc[:n], exact); !errors.Is(err, ErrTruncated) {
					t.Fatalf("DecodeInto(%d of %d bytes) error = %v", n, len(enc), err)
				}
				if got := DecodeBufferInto(enc[:n], roomy); got != 0 {
					t.Fatalf("DecodeBufferInto(%d of %d bytes) = %d", n, len(enc), got)
				}
			}
		})
	}
}

func TestDecodeCorrupt(t *testing.T) {
	lzvn := encodeSample(t, "bvxn", blockSamples()["bvxn"])
	badOpcode := bytes.Clone(lzvn)
	badOpcode[12] = 0x1e // undefined LZVN opcode
	badHeader := encodeSample(t, "bvx2", blockSamples()["bvx2"])
	badHeader[24] = 0 // header_size smaller than the header

	for name, src := range map[string][]byte{
		"magic":       []byte("not lzfse"),
		"lzvn opcode": badOpcode,
		"bvx2 header": badHeader,
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := Decode(src); !errors.Is(err, ErrCorrupt) || got != nil {
				t.Errorf("Decode() = %d bytes, %v; want nil, ErrCorrupt", len(got), err)
			}
			if got := DecodeBuffer(src); len(got) != 0 {
				t.Errorf("DecodeBuffer() returned %d bytes, want 0", len(got))
			}
		})
	}
}

// lzvnStream frames LZVN opcodes as a stream of one bvxn block.
func lzvnStream(rawSize int, opcodes ...byte) []byte {
	payload := append(opcodes, 6, 0, 0, 0, 0, 0, 0, 0) // end-of-stream opcode
	enc := []byte("bvxn")
	enc = binary.LittleEndian.AppendUint32(enc, uint32(rawSize))
	enc = binary.LittleEndian.AppendUint32(enc, uint32(len(payload)))
	enc = append(enc, payload...)
	return append(enc, endOfStream...)
}

func TestDecodeMatchWithoutPreviousDistance(t *testing.T) {
	for name, tc := range map[string]struct {
		rawSize int
		opcodes []byte
	}{
		"small match":               {1, []byte{0xf1}},
		"large match":               {16, []byte{0xf0, 0x00}},
		"small match after literal": {2, []byte{0xe1, 'a', 0xf1}},
		"large match after literal": {17, []byte{0xe1, 'a', 0xf0, 0x00}},
	} {
		t.Run(name, func(t *testing.T) {
			src := lzvnStream(tc.rawSize, tc.opcodes...)
			if got, err := Decode(src); !errors.Is(err, ErrCorrupt) || got != nil {
				t.Errorf("Decode() = % x, %v; want nil, ErrCorrupt", got, err)
			}
			dst := bytes.Repeat([]byte{0x5a}, tc.rawSize)
			if n, err := DecodeInto(src, dst); !errors.Is(err, ErrCorrupt) {
				t.Errorf("DecodeInto() = %d, %v; want ErrCorrupt", n, err)
			}
		})
	}
}

func TestDecodeMatchWithPreviousDistance(t *testing.T) {
	const distance = 9 // more than 8, so a roomy destination takes the wide copy
	want := bytes.Repeat([]byte("abcdefghi"), 5)[:distance+3+5+18]
	src := lzvnStream(len(want),
		0xe9, 'a', 'b', 'c', 'd', 'e', 'f', 'g', 'h', 'i', // 9 literals
		0x00, distance, // match of 3 that sets the distance
		0xf5,       // small match of 5
		0xf0, 0x02, // large match of 18
	)
	if got, err := Decode(src); err != nil || !bytes.Equal(got, want) {
		t.Errorf("Decode() = %q, %v; want %q", got, err, want)
	}
	for _, size := range []int{len(want), len(want) + 32} {
		dst := bytes.Repeat([]byte{0x5a}, size)
		n, err := DecodeInto(src, dst)
		if err != nil || !bytes.Equal(dst[:n], want) {
			t.Errorf("DecodeInto(%d) = %q, %v; want %q", size, dst[:n], err, want)
		}
	}
}

func TestDecodeEmptySource(t *testing.T) {
	for name, src := range map[string][]byte{"nil": nil, "non-nil": {}} {
		t.Run(name, func(t *testing.T) {
			if got, err := Decode(src); !errors.Is(err, ErrTruncated) || got != nil {
				t.Errorf("Decode() = %d bytes, %v; want nil, ErrTruncated", len(got), err)
			}
			for _, dst := range [][]byte{nil, {}, make([]byte, 1)} {
				if n, err := DecodeInto(src, dst); !errors.Is(err, ErrTruncated) || n != 0 {
					t.Errorf("DecodeInto(%d) = %d, %v; want 0, ErrTruncated", len(dst), n, err)
				}
				if n := DecodeBufferInto(src, dst); n != 0 {
					t.Errorf("DecodeBufferInto(%d) = %d, want 0", len(dst), n)
				}
			}
		})
	}
}

func TestDecodeEmptyDestination(t *testing.T) {
	for name, dst := range map[string][]byte{"nil": nil, "non-nil": {}} {
		t.Run(name, func(t *testing.T) {
			if n, err := DecodeInto([]byte(endOfStream), dst); err != nil || n != 0 {
				t.Errorf("empty stream: DecodeInto() = %d, %v; want 0, nil", n, err)
			}
			for magic, raw := range blockSamples() {
				enc := encodeSample(t, magic, raw)
				if n, err := DecodeInto(enc, dst); !errors.Is(err, ErrShortBuffer) || n != 0 {
					t.Errorf("%s: DecodeInto() = %d, %v; want 0, ErrShortBuffer", magic, n, err)
				}
				if n := DecodeBufferInto(enc, dst); n != 0 {
					t.Errorf("%s: DecodeBufferInto() = %d, want 0", magic, n)
				}
			}
		})
	}
}

func TestDecodeIntoShortBuffer(t *testing.T) {
	for magic, raw := range blockSamples() {
		enc := encodeSample(t, magic, raw)
		for _, size := range []int{0, 1, len(raw) - 1} {
			dst := make([]byte, size)
			n, err := DecodeInto(enc, dst)
			if !errors.Is(err, ErrShortBuffer) || n != size {
				t.Errorf("%s: DecodeInto(%d) = %d, %v; want ErrShortBuffer", magic, size, n, err)
			}
			if !bytes.Equal(dst, raw[:size]) {
				t.Errorf("%s: DecodeInto(%d) did not fill dst with the output", magic, size)
			}
			if got := DecodeBufferInto(enc, dst); got != size {
				t.Errorf("%s: DecodeBufferInto(%d) = %d, want len(dst)", magic, size, got)
			}
		}
	}
}

func TestDecodeIntoSufficientBuffer(t *testing.T) {
	for magic, raw := range blockSamples() {
		enc := encodeSample(t, magic, raw)
		for _, size := range []int{len(raw), len(raw) + 1} {
			dst := make([]byte, size)
			n, err := DecodeInto(enc, dst)
			if err != nil || !bytes.Equal(dst[:n], raw) {
				t.Errorf("%s: DecodeInto(%d) = %d, %v; want full output", magic, size, n, err)
			}
		}
	}
}

func TestDecodeBufferWithScratchDoesNotAllocate(t *testing.T) {
	raw := randomBytes(100)
	enc, dst := EncodeBuffer(raw), make([]byte, len(raw))
	scratch := make([]byte, DecodeScratchSize())
	allocs := testing.AllocsPerRun(10, func() {
		DecodeBufferWithScratch(enc, dst, scratch)
	})
	if allocs != 0 {
		t.Errorf("DecodeBufferWithScratch() made %v allocations, want 0", allocs)
	}
}

func TestEncodeBufferSmall(t *testing.T) {
	random := randomBytes(32)
	for size := 1; size <= len(random); size++ {
		for name, raw := range map[string][]byte{
			"random": random[:size],
			"zeros":  make([]byte, size),
		} {
			got, err := Decode(EncodeBuffer(raw))
			if err != nil || !bytes.Equal(got, raw) {
				t.Errorf("%s: %d bytes round-tripped to %x, %v", name, size, got, err)
			}
		}
	}
	if got := EncodeBuffer(nil); len(got) != 0 {
		t.Errorf("EncodeBuffer(nil) returned %d bytes, want 0", len(got))
	}
}

func TestLzBitMapShortChunk(t *testing.T) {
	const zbmInval = -2
	for _, chunkLen := range []byte{0, 5} {
		src := []byte{'Z', 'B', 'M', '\t', chunkLen, 0, 0, 1, 0, 0}
		status := make(chan int, 1)
		go func() {
			got, _ := LzBitMapDecompressLen(src, nil)
			status <- got
		}()
		select {
		case got := <-status:
			if got != zbmInval {
				t.Errorf("chunk length %d: status = %d, want %d", chunkLen, got, zbmInval)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("chunk length %d: LzBitMapDecompressLen did not return", chunkLen)
		}
	}
}

func TestLzBitMapLength(t *testing.T) {
	src := []byte("ZBM\t\x09\x00\x00\x03\x00\x00abc\x06\x00\x00\x00\x00\x00")
	if status, n := LzBitMapDecompressLen(src, nil); status != 0 || n != 3 {
		t.Errorf("length mode = %d, %d; want 0, 3", status, n)
	}
	dst := make([]byte, 3)
	if status, n := LzBitMapDecompressLen(src, dst); status != 0 || string(dst[:n]) != "abc" {
		t.Errorf("decode = %d, %q; want 0, \"abc\"", status, dst[:n])
	}
}
