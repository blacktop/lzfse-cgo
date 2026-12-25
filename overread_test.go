//go:build darwin || linux

package lzfse

import (
	"bytes"
	"errors"
	"os"
	"syscall"
	"testing"
)

// guardedCopy returns a copy of src that ends right before an unreadable page.
func guardedCopy(t *testing.T, src []byte) []byte {
	t.Helper()
	page := os.Getpagesize()
	size := (len(src) + page - 1) / page * page
	mem, err := syscall.Mmap(-1, 0, size+page,
		syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatalf("mmap: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Munmap(mem) })
	if err := syscall.Mprotect(mem[size:], syscall.PROT_NONE); err != nil {
		t.Fatalf("mprotect: %v", err)
	}
	guarded := mem[size-len(src) : size]
	copy(guarded, src)
	return guarded
}

func TestDecodeDoesNotReadPastInput(t *testing.T) {
	// An over-read needs a payload that ends on a byte boundary, which about one
	// size in eight has. It crashes the test binary.
	random := randomBytes(8000)
	for size := 5000; size < 5064; size++ {
		raw := append(bytes.Clone(random[:size]), make([]byte, 5000)...)
		enc := encodeSample(t, "bvx2", raw)
		src := guardedCopy(t, bytes.TrimSuffix(enc, []byte(endOfStream)))
		if _, err := DecodeInto(src, make([]byte, len(raw))); !errors.Is(err, ErrTruncated) {
			t.Errorf("DecodeInto() of %d raw bytes: error = %v, want ErrTruncated", len(raw), err)
		}
	}
}
