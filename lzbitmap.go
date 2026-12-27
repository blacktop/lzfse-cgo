package lzfse

/*
#cgo CFLAGS: -I${SRCDIR}

// zbm_decompress keeps no pointer after it returns and never calls into Go.
#cgo noescape zbm_decompress
#cgo nocallback zbm_decompress

#include <stdlib.h>
#include "libzbitmap.h"

int zbm_decompress(void *dest, size_t dest_size, const void *src, size_t src_size, size_t *out_len);
*/
import "C"
import (
	"unsafe"
)

func LzBitMapDecompress(src, dst []byte) int {
	status, _ := LzBitMapDecompressLen(src, dst)
	return status
}

func LzBitMapDecompressLen(src, dst []byte) (status int, outLen int) {
	// A nil dst must reach C as NULL: it asks for the length only.
	var tempOutLen C.size_t
	status = int(C.zbm_decompress(
		unsafe.Pointer(unsafe.SliceData(dst)),
		(C.size_t)(len(dst)),
		unsafe.Pointer(unsafe.SliceData(src)),
		(C.size_t)(len(src)),
		(*C.size_t)(unsafe.Pointer(&tempOutLen)),
	))
	return status, int(tempOutLen)
}
