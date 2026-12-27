package service

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func dialTestTerminalSession(t *testing.T) (*TerminalSession, *websocket.Conn, func()) {
	t.Helper()
	sessCh := make(chan *TerminalSession, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, err := NewTerminalSession(w, r, nil)
		if err != nil {
			t.Errorf("NewTerminalSession failed: %v", err)
			return
		}
		sessCh <- sess
	}))

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	clientConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		srv.Close()
		t.Fatalf("websocket dial failed: %v", err)
	}

	var sess *TerminalSession
	select {
	case sess = <-sessCh:
	case <-time.After(2 * time.Second):
		_ = clientConn.Close()
		srv.Close()
		t.Fatalf("timed out waiting for TerminalSession")
	}

	cleanup := func() {
		_ = clientConn.Close()
		_ = sess.Close()
		srv.Close()
	}
	return sess, clientConn, cleanup
}

func TestTerminalSession_WriteAndWriteErrorOperations(t *testing.T) {
	sess, clientConn, cleanup := dialTestTerminalSession(t)
	defer cleanup()

	if n, err := sess.Write([]byte("hello stdout")); err != nil || n != len("hello stdout") {
		t.Fatalf("Write() = (%d, %v), want (%d, nil)", n, err, len("hello stdout"))
	}
	var stdoutMsg TerminalMessage
	if err := clientConn.ReadJSON(&stdoutMsg); err != nil {
		t.Fatalf("ReadJSON stdout failed: %v", err)
	}
	if stdoutMsg.Operation != "stdout" || stdoutMsg.Data != "hello stdout" {
		t.Fatalf("stdoutMsg = %+v, want operation=stdout data='hello stdout'", stdoutMsg)
	}

	errPayload := "Exec to pod error: executable file not found"
	if err := sess.WriteError(errPayload); err != nil {
		t.Fatalf("WriteError() error = %v", err)
	}
	var errMsg TerminalMessage
	if err := clientConn.ReadJSON(&errMsg); err != nil {
		t.Fatalf("ReadJSON error failed: %v", err)
	}
	if errMsg.Operation != "error" || errMsg.Data != errPayload {
		t.Fatalf("errMsg = %+v, want operation=error data=%q", errMsg, errPayload)
	}
}

func TestTerminalSession_ReadAndDoneIdempotent(t *testing.T) {
	sess, clientConn, cleanup := dialTestTerminalSession(t)
	defer cleanup()

	if err := clientConn.WriteJSON(TerminalMessage{Operation: "stdin", Data: "ls -la\n"}); err != nil {
		t.Fatalf("WriteJSON stdin failed: %v", err)
	}
	buf := make([]byte, 64)
	n, err := sess.Read(buf)
	if err != nil {
		t.Fatalf("Read stdin failed: %v", err)
	}
	if string(buf[:n]) != "ls -la\n" {
		t.Fatalf("Read stdin = %q, want %q", string(buf[:n]), "ls -la\n")
	}

	// resize blocks on unbuffered sizeChan until Next() consumes it
	resizeErrCh := make(chan error, 1)
	if err := clientConn.WriteJSON(TerminalMessage{Operation: "resize", Cols: 120, Rows: 40}); err != nil {
		t.Fatalf("WriteJSON resize failed: %v", err)
	}
	go func() {
		rn, rerr := sess.Read(buf)
		if rerr == nil && rn != 0 {
			rerr = http.ErrBodyReadAfterClose
		}
		resizeErrCh <- rerr
	}()
	sz := sess.Next()
	if sz == nil || sz.Width != 120 || sz.Height != 40 {
		t.Fatalf("Next() = %+v, want 120x40", sz)
	}
	if rerr := <-resizeErrCh; rerr != nil {
		t.Fatalf("Read resize failed: %v", rerr)
	}

	if err := clientConn.WriteJSON(TerminalMessage{Operation: "ping"}); err != nil {
		t.Fatalf("WriteJSON ping failed: %v", err)
	}
	n, err = sess.Read(buf)
	if err != nil || n != 0 {
		t.Fatalf("Read ping = (%d, %v), want (0, nil)", n, err)
	}

	// Done() must be idempotent and cause Next() to return nil
	sess.Done()
	sess.Done()
	if got := sess.Next(); got != nil {
		t.Fatalf("Next() after Done() = %+v, want nil", got)
	}

	// Resize arriving after Done() must return io.EOF instead of deadlocking on sizeChan
	if err := clientConn.WriteJSON(TerminalMessage{Operation: "resize", Cols: 90, Rows: 30}); err != nil {
		t.Fatalf("WriteJSON post-done resize failed: %v", err)
	}
	postDoneErr := make(chan error, 1)
	go func() {
		_, rerr := sess.Read(buf)
		postDoneErr <- rerr
	}()
	select {
	case rerr := <-postDoneErr:
		if !errors.Is(rerr, io.EOF) {
			t.Fatalf("Read resize after Done() err = %v, want io.EOF", rerr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Read resize after Done() deadlocked on unbuffered sizeChan")
	}
}
