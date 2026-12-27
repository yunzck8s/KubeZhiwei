package hprof

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
)

func TestHeapBoundaries(t *testing.T) {
	header := "JAVA PROFILE 1.0.2\x00\x00\x00\x00\x08" + string(make([]byte, 8))
	segment := "\x1c\x00\x00\x00\x00\x00\x00\x00\x01x"
	end := "\x2c" + string(make([]byte, 8))
	full := header + segment + end
	for _, s := range []string{"", header, header + end, header + segment, full + "x", full[:len(full)-1], "bad" + full, header + segment[:6] + end} {
		if Check(bytes.NewReader([]byte(s)), int64(len(s))) == nil {
			t.Fatalf("accepted incomplete heap: %q", s)
		}
	}
	if err := Check(bytes.NewReader([]byte(full)), int64(len(full))); err != nil {
		t.Fatal(err)
	}
}

// virtualHeap represents a 12 GiB segmented HPROF without allocating a 12 GiB file.
type virtualHeap map[int64][]byte

func (h virtualHeap) ReadAt(p []byte, off int64) (int, error) {
	if n := copy(p, h[off]); n != len(p) {
		return n, io.EOF
	}
	return len(p), nil
}
func TestLargeHeap(t *testing.T) {
	h := virtualHeap{0: []byte("JAVA PROFILE 1.0.2\x00\x00\x00\x00\x04" + string(make([]byte, 8)))}
	off := int64(len(h[0]))
	const size = uint32(3 << 30)
	for i := 0; i < 4; i++ {
		record := []byte{0x1c, 0, 0, 0, 0, 0, 0, 0, 0}
		binary.BigEndian.PutUint32(record[5:], size)
		h[off] = record
		off += 9 + int64(size)
	}
	h[off] = append([]byte{0x2c}, make([]byte, 8)...)
	if err := Check(h, off+9); err != nil {
		t.Fatal(err)
	}
	if Check(h, off-1) == nil {
		t.Fatal("accepted truncated large heap")
	}
}
