// kubea-oom-collector has no Kubernetes or object store credentials. The only
// commands available via exec operate on the first heap in this Pod's volume.
package main

import (
	"archive/tar"
	"fmt"
	"io"
	"github.com/yunzck8s/KubeZhiwei/internal/hprof"
	"log"
	"net/http"
	"os"
	"time"
)

const active = "heap.hprof"
const writing = "writing.hprof"
const ready = "ready.hprof"

func main() {
	if err := os.Chdir("/kubea-oom"); err != nil {
		log.Fatal(err)
	}
	if len(os.Args) > 1 {
		if err := command(os.Args[1:], os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	}
	watch(os.Getenv("OOM_HOOK_URL"))
}

func first() (string, os.FileInfo, error) {
	return scanHeap(os.Lstat)
}

// Follow the direction of both atomic moves. An exec concurrent with seal
// must not report an empty volume between the old and new names.
func scanHeap(stat func(string) (os.FileInfo, error)) (string, os.FileInfo, error) {
	var selected string
	var info os.FileInfo
	for _, name := range []string{active, writing, ready} {
		st, err := stat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if !st.Mode().IsRegular() {
			return "", nil, fmt.Errorf("invalid dump type")
		}
		selected, info = name, st
	}
	return selected, info, nil
}

func key(st os.FileInfo) string {
	return fmt.Sprintf("%d-%d-%d", fileID(st), st.ModTime().UnixNano(), st.Size())
}

// HotSpot writes through an open descriptor. Moving its directory entry early
// releases the fixed destination even if the JVM dies in the middle of a dump.
func claimIncoming() error {
	st, err := os.Lstat(active)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("invalid incoming heap")
	}
	if prior, err := os.Lstat(writing); err == nil {
		// A new file means a subsequent JVM. Preserve a completed first dump.
		if _, err := os.Lstat(ready); os.IsNotExist(err) {
			if err := seal(prior); err != nil && err != hprof.ErrIncomplete {
				return err
			}
		}
	}
	return os.Rename(active, writing)
}

func command(args []string, out io.Writer) error {
	name, st, err := first()
	if err != nil {
		return err
	}
	if args[0] == "status" {
		switch name {
		case "":
			fmt.Fprint(out, "absent")
		case ready:
			fmt.Fprintf(out, "ready %s %d", key(st), st.Size())
		default:
			fmt.Fprintf(out, "writing %s %d", key(st), st.Size())
		}
		return nil
	}
	if name != ready || len(args) != 2 || key(st) != args[1] {
		return fmt.Errorf("dump identity changed")
	}
	switch args[0] {
	case "clean":
		return os.Remove(ready)
	case "export":
		f, err := openHeap(ready, st)
		if err != nil {
			return err
		}
		defer f.Close()
		tw := tar.NewWriter(out)
		if err := tw.WriteHeader(&tar.Header{Name: ready, Mode: 0600, Size: st.Size()}); err != nil {
			return err
		}
		if _, err := io.CopyN(tw, f, st.Size()); err != nil {
			return err
		}
		return tw.Close()
	}
	return fmt.Errorf("unknown command")
}

func openHeap(name string, st os.FileInfo) (*os.File, error) {
	f, err := openRegular(name)
	if err != nil {
		return nil, err
	}
	current, err := f.Stat()
	if err != nil || !os.SameFile(st, current) || key(current) != key(st) {
		f.Close()
		return nil, fmt.Errorf("heap changed")
	}
	return f, nil
}

// A complete segment terminator is required. File size alone is not proof:
// HotSpot can stall for many seconds in the middle of a large write.
func seal(st os.FileInfo) error {
	f, err := openHeap(writing, st)
	if err != nil {
		return err
	}
	err = hprof.Check(f, st.Size())
	f.Close()
	if err != nil {
		return err
	}
	end, err := os.Lstat(writing)
	if err != nil || !os.SameFile(st, end) || key(end) != key(st) {
		return fmt.Errorf("heap changed")
	}
	return os.Rename(writing, ready)
}

func watch(url string) {
	client := http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{}}
	var last string
	var next time.Time
	for range time.Tick(time.Second) {
		if err := claimIncoming(); err != nil {
			log.Print(err)
			continue
		}
		name, st, err := first()
		if err != nil {
			log.Print(err)
			continue
		}
		if name == "" {
			last = ""
			next = time.Time{}
			continue
		}
		if time.Since(st.ModTime()) > 45*time.Minute {
			if err := os.Remove(name); err != nil {
				log.Print(err)
			}
			continue
		}
		if name == writing && last == key(st) {
			if err := seal(st); err == nil {
				log.Print("HPROF ready")
			}
		}
		last = key(st)
		if time.Now().Before(next) {
			continue
		}
		next = time.Now().Add(15 * time.Second)
		resp, err := client.Post(url, "application/octet-stream", nil)
		if err != nil {
			log.Print("hook unavailable")
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusAccepted {
			next = time.Now().Add(90 * time.Second)
		}
	}
}
