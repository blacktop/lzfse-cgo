# lzfse-cgo

[![Go](https://github.com/blacktop/lzfse-cgo/actions/workflows/go.yml/badge.svg)](https://github.com/blacktop/lzfse-cgo/actions/workflows/go.yml)
[![GoDoc](https://godoc.org/github.com/blacktop/lzfse-cgo?status.svg)](https://godoc.org/github.com/blacktop/lzfse-cgo) [![GitHub release (latest by date)](https://img.shields.io/github/v/release/blacktop/lzfse-cgo)](https://github.com/blacktop/lzfse-cgo/releases/latest)
![GitHub](https://img.shields.io/github/license/blacktop/lzfse-cgo?color=blue)

> Go bindings for [lzfse](https://github.com/lzfse/lzfse) compression.

---

## Install

```bash
go get github.com/blacktop/lzfse-cgo
```

## Getting Started

```golang
import (
    "fmt"
    "log"
    "os"

    "github.com/blacktop/lzfse-cgo"
)

func main() {

    dat, err := os.ReadFile("encoded.file")
    if err != nil {
        log.Fatal(fmt.Errorf("failed to read compressed file: %v", err))
    }

    decompressed, err := lzfse.Decode(dat)
    if err != nil {
        log.Fatal(fmt.Errorf("failed to decompress file: %v", err))
    }

    err = os.WriteFile("decoded.file", decompressed, 0644)
    if err != nil {
        log.Fatal(fmt.Errorf("failed to write decompressed file: %v", err))
    }
}
```

## Credit

- <https://github.com/zchee/go-lzfse>
- <https://github.com/eafer/libzbitmap>

## License

MIT Copyright (c) 2019-2024 blacktop
