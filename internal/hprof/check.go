// Package hprof checks the framing of binary HotSpot heap dumps without loading the heap.
package hprof

import (
	"encoding/binary"
	"errors"
	"io"
)

var ErrIncomplete = errors.New("HPROF 文件头、记录边界或结束标记不完整")

func Check(r io.ReaderAt, size int64) error {
	var header [31]byte
	if _, err := r.ReadAt(header[:], 0); err != nil {
		return ErrIncomplete
	}
	version := string(header[:19])
	if version != "JAVA PROFILE 1.0.2\x00" && version != "JAVA PROFILE 1.0.1\x00" {
		return ErrIncomplete
	}
	if width := binary.BigEndian.Uint32(header[19:]); width != 4 && width != 8 {
		return ErrIncomplete
	}
	var rec [9]byte
	segmented, whole := false, false
	for pos := int64(len(header)); pos < size; {
		if _, err := r.ReadAt(rec[:], pos); err != nil {
			return ErrIncomplete
		}
		n := int64(binary.BigEndian.Uint32(rec[5:]))
		pos += 9 + n
		if pos > size {
			return ErrIncomplete
		}
		switch rec[0] {
		case 0x0c:
			whole = n > 0
		case 0x1c:
			segmented = segmented || n > 0
		case 0x2c:
			if segmented && pos == size && n == 0 {
				return nil
			}
			return ErrIncomplete
		}
	}
	if whole && !segmented {
		return nil
	}
	return ErrIncomplete
}
