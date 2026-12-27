package main

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

func TestStatusDuringSeal(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile(writing, []byte("heap"), 0600); err != nil {
		t.Fatal(err)
	}
	name, _, err := scanHeap(func(path string) (os.FileInfo, error) {
		if path == writing {
			if err := os.Rename(writing, ready); err != nil {
				t.Fatal(err)
			}
		}
		return os.Lstat(path)
	})
	if err != nil || name != ready {
		t.Fatal(name, err)
	}
}

func TestRestartRecovery(t *testing.T) {
	t.Chdir(t.TempDir())
	var out bytes.Buffer
	status := func() string {
		out.Reset()
		if err := command([]string{"status"}, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if status() != "absent" {
		t.Fatal("expected empty volume")
	}
	heap := "JAVA PROFILE 1.0.2\x00\x00\x00\x00\x08" + string(make([]byte, 8)) + "\x1c\x00\x00\x00\x00\x00\x00\x00\x01x\x2c" + string(make([]byte, 8))
	if err := os.WriteFile(active, []byte(heap[:30]), 0600); err != nil {
		t.Fatal(err)
	}
	if err := claimIncoming(); err != nil {
		t.Fatal(err)
	}
	_, st, _ := first()
	if seal(st) == nil || !strings.HasPrefix(status(), "writing ") {
		t.Fatal("premature seal")
	}
	// A killed JVM left an incomplete dump. HotSpot won't overwrite a file.
	f, err := os.OpenFile(active, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(heap); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := claimIncoming(); err != nil {
		t.Fatal(err)
	}
	_, st, _ = first()
	if err := seal(st); err != nil {
		t.Fatal(err)
	}
	parts := strings.Fields(status())
	if parts[0] != "ready" {
		t.Fatal(parts)
	}
	if err := command([]string{"clean", "other"}, io.Discard); err == nil {
		t.Fatal("stale command")
	}
	out.Reset()
	if err := command([]string{"export", parts[1]}, &out); err != nil {
		t.Fatal(err)
	}
	reader := tar.NewReader(&out)
	if _, err := reader.Next(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil || string(data) != heap {
		t.Fatal("corrupt export")
	}
	if err = command([]string{"clean", parts[1]}, io.Discard); err != nil || status() != "absent" {
		t.Fatal(err)
	}
}
func TestRejectLink(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Symlink("outside", active); err != nil {
		t.Skip(err)
	}
	if _, _, err := first(); err == nil {
		t.Fatal("accepted symlink")
	}
}
