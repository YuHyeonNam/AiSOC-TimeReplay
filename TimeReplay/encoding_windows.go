package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

type textReader struct {
	in      *bufio.Reader
	pending []byte
	err     error
	enc     string
	order   binary.ByteOrder
}

func decoded(in io.Reader, enc string) (*bufio.Reader, error) {
	b := bufio.NewReader(in)
	switch enc {
	case "utf-8", "utf-8-sig", "":
		if p, _ := b.Peek(3); bytes.Equal(p, []byte{239, 187, 191}) {
			b.Discard(3)
		}
		return b, nil
	case "cp949", "utf-16":
	default:
		return nil, fmt.Errorf("알 수 없는 인코딩 %s", enc)
	}
	r := &textReader{in: b, enc: enc, order: binary.LittleEndian}
	if enc == "utf-16" {
		p, _ := b.Peek(2)
		if bytes.Equal(p, []byte{254, 255}) {
			r.order = binary.BigEndian
			b.Discard(2)
		} else if bytes.Equal(p, []byte{255, 254}) {
			b.Discard(2)
		}
	}
	return bufio.NewReader(r), nil
}

var convertCP = syscall.NewLazyDLL("kernel32.dll").NewProc("MultiByteToWideChar")

func (r *textReader) Read(buf []byte) (int, error) {
	if len(r.pending) == 0 && r.err == nil {
		var units []uint16
		if r.enc == "cp949" {
			var line []byte
			line, r.err = r.in.ReadBytes('\n')
			if len(line) > 0 {
				units = make([]uint16, len(line))
				n, _, err := convertCP.Call(949, 8, uintptr(unsafe.Pointer(&line[0])), uintptr(len(line)), uintptr(unsafe.Pointer(&units[0])), uintptr(len(units)))
				if n == 0 {
					return 0, err
				}
				units = units[:n]
			}
		} else {
			var pair [2]byte
			for len(units) < 8192 || len(units) > 0 && units[len(units)-1] >= 0xd800 && units[len(units)-1] <= 0xdbff {
				_, r.err = io.ReadFull(r.in, pair[:])
				if r.err != nil {
					break
				}
				units = append(units, r.order.Uint16(pair[:]))
			}
		}
		r.pending = []byte(string(utf16.Decode(units)))
	}
	if len(r.pending) == 0 {
		return 0, r.err
	}
	n := copy(buf, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}
