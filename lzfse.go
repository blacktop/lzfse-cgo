package lzfse

/*
#cgo CFLAGS: -I${SRCDIR} -DNDEBUG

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
	"bytes"
	"errors"
	"fmt"
	"math"
	"os"
	"testing"
	"unsafe"
)

var (
	// ErrTruncated reports that the input ended before the end-of-stream marker.
	ErrTruncated = errors.New("lzfse: truncated input")
	// ErrCorrupt reports that the input is not a valid LZFSE stream.
	ErrCorrupt = errors.New("lzfse: corrupt input")
	// ErrShortBuffer reports that the output does not fit in the destination.
	ErrShortBuffer = errors.New("lzfse: destination buffer too small")
)

// uncompressedOverhead is the framing around input stored uncompressed: an
// 8-byte block header and a 4-byte end-of-stream marker.
const uncompressedOverhead = 12

type sliceHeader struct {
	Data unsafe.Pointer
	Len  int
	Cap  int
}

// EncodeScratchSize function as declared in lzfse.h:56
func EncodeScratchSize() uint {
	__ret := C.lzfse_encode_scratch_size()
	__v := (uint)(__ret)
	return __v
}

// EncodeBuffer compresses srcBuffer into a new LZFSE stream. Input that does not
// compress is stored uncompressed. It returns an empty slice for empty input or
// on failure.
func EncodeBuffer(srcBuffer []byte) []byte {
	if len(srcBuffer) == 0 {
		return []byte{}
	}
	dst := make([]byte, max(2*len(srcBuffer), len(srcBuffer)+uncompressedOverhead))
	n := C.lzfse_encode_buffer(
		(*C.uint8_t)(unsafe.Pointer(&dst[0])),
		(C.size_t)(len(dst)),
		(*C.uint8_t)(unsafe.Pointer(&srcBuffer[0])),
		(C.size_t)(len(srcBuffer)),
		nil,
	)
	return dst[:n]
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
// stream. The buffer grows only while the decoder keeps filling it, so memory
// follows the real output size, which can be thousands of times len(src) for a
// hostile stream. Use DecodeInto to cap the output of untrusted input.
func Decode(src []byte) ([]byte, error) {
	scratch := make([]byte, DecodeScratchSize())
	size := len(src)
	if size <= math.MaxInt/4 {
		size *= 4
	}
	dst := make([]byte, size)
	for {
		n, err := decode(src, dst, scratch)
		if err == nil {
			return dst[:n], nil
		}
		if !errors.Is(err, ErrShortBuffer) {
			return nil, err
		}
		if len(dst) > math.MaxInt/2 {
			return nil, fmt.Errorf("%w: output exceeds %d bytes", err, len(dst))
		}
		dst = make([]byte, 2*len(dst))
	}
}

// DecodeInto decompresses the LZFSE stream in src into dst and returns the
// number of bytes written. A dst of exactly the decompressed size is enough.
//
// The error is ErrShortBuffer when the output does not fit in dst, which then
// holds the first len(dst) bytes of it, and ErrTruncated or ErrCorrupt when src
// is not a complete, valid stream.
func DecodeInto(src, dst []byte) (int, error) {
	return decode(src, dst, make([]byte, DecodeScratchSize()))
}

func decode(src, dst, scratch []byte) (int, error) {
	if len(src) == 0 {
		return 0, ErrTruncated
	}
	dstData := unsafe.SliceData(dst)
	if len(dst) == 0 {
		dstData = new(byte) // the decoder does arithmetic on dst, so it must not be nil
	}
	result := C.lzfse_decode_buffer_status(
		(*C.uint8_t)(unsafe.Pointer(dstData)),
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
	return DecodeBufferWithScratch(src, dst, make([]byte, DecodeScratchSize()))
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
// Memory follows the output size without a limit, as for Decode. Use DecodeInto
// to cap the output of untrusted input.
func DecodeBuffer(srcBuffer []byte) []byte {
	dst, err := Decode(srcBuffer)
	if err != nil {
		return []byte{}
	}
	return dst
}

// EncodeLZVNBuffer function as declared in lzvn_encode_base.c:383
func EncodeLZVNBuffer(srcBuf, dstBuf []byte) uint {
	scratch := make([]byte, C.lzvn_encode_scratch_size())
	__ret := C.lzvn_encode_buffer(
		unsafe.Pointer((*sliceHeader)(unsafe.Pointer(&dstBuf)).Data),
		(C.size_t)(len(dstBuf)),
		unsafe.Pointer((*sliceHeader)(unsafe.Pointer(&srcBuf)).Data),
		(C.size_t)(len(srcBuf)),
		unsafe.Pointer((*sliceHeader)(unsafe.Pointer(&scratch)).Data),
	)
	__v := (uint)(__ret)
	return __v
}

// DecodeLZVNBuffer function as declared in lzfse_internal.h:413
func DecodeLZVNBuffer(encBuf, decBuf []byte) uint {
	__ret := C.lzvn_decode_buffer(
		unsafe.Pointer((*sliceHeader)(unsafe.Pointer(&decBuf)).Data),
		(C.size_t)(len(decBuf)),
		unsafe.Pointer((*sliceHeader)(unsafe.Pointer(&encBuf)).Data),
		(C.size_t)(len(encBuf)),
	)
	__v := (uint)(__ret)
	return __v
}

func testDecodeBuffer(t *testing.T, encBuf, wantBuf []byte) {
	t.Run("README", func(t *testing.T) {
		if got := DecodeBuffer(encBuf); !bytes.Equal(got, wantBuf) {
			os.WriteFile("fail.out", got, 0755)
			t.Errorf("DecodeBuffer() = %v, want %v", got, wantBuf)
		}
	})
}

func testEncodeBuffer(t *testing.T, encBuf, wantBuf []byte) {
	t.Run("README", func(t *testing.T) {
		if got := EncodeBuffer(encBuf); !bytes.Equal(got, wantBuf) {
			os.WriteFile("fail.out", got, 0755)
			t.Errorf("DecodeBuffer() = %v, want %v", got, wantBuf)
		}
	})
}

func testDecodeLZVNBuffer(t *testing.T, encBuf, wantBuf []byte) {
	t.Run("test/lzvn_enc.bin", func(t *testing.T) {
		got := make([]byte, 68608)
		if DecodeLZVNBuffer(encBuf, got); !bytes.Contains(got, wantBuf) {
			if err := os.WriteFile("fail.out", got, 0755); err != nil {
				t.Errorf("failed to write fail.out: %v", err)
			}
			t.Errorf("DecodeLZVNBuffer() = %v, want %v", got, wantBuf)
		}
	})
}

func testEncodeLZVNBuffer(t *testing.T, srcBuf, wantBuf []byte) {
	t.Run("test/lzvn_dec.bin", func(t *testing.T) {
		got := make([]byte, len(srcBuf)*4)
		if EncodeLZVNBuffer(srcBuf, got); !bytes.Contains(got, wantBuf) {
			if err := os.WriteFile("fail.out", got, 0755); err != nil {
				t.Errorf("failed to write fail.out: %v", err)
			}
			t.Errorf("EncodeLZVNBuffer() = %v, want %v", got, wantBuf)
		}
	})
}
