package service

import (
	"encoding/json"
	"errors"
	"github.com/yunzck8s/KubeZhiwei/config"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryV4PlatformPolicyAtomicRecovery(t *testing.T) {
	ctx := t.Context()
	svc := &AgentService{cfg: &config.AgentConfig{SessionsFile: filepath.Join(t.TempDir(), "sessions.json")}}
	initial := svc.EffectivePlatformPolicy(ctx)
	if initial.Revision != 1 || initial.Content != "" || initial.Degraded {
		t.Fatal(initial)
	}
	exact := strings.Repeat("中", 2730) + "ab"
	first, err := svc.SavePlatformPolicy(ctx, PlatformPolicyUpdate{ExpectedRevision: initial.Revision, Content: &exact})
	if err != nil || first.Content != exact || first.Revision == initial.Revision || first.EffectiveRevision != first.Revision {
		t.Fatal(err, first.Revision)
	}
	overflow := exact + "c"
	blank := "  "
	for _, u := range []PlatformPolicyUpdate{{Content: &overflow, ExpectedRevision: first.Revision}, {Content: &blank, ExpectedRevision: first.Revision}, {Content: &exact}, {ExpectedRevision: first.Revision}} {
		_, err := svc.SavePlatformPolicy(ctx, u)
		var fe *AgentFileError
		if !errors.As(err, &fe) || fe.Status != 400 {
			t.Fatalf("expected 400, got %v", err)
		}
	}
	results := make(chan error, 2)
	for _, body := range []string{"revision A", "revision B"} {
		go func() {
			_, err := svc.SavePlatformPolicy(ctx, PlatformPolicyUpdate{Content: &body, ExpectedRevision: first.Revision})
			results <- err
		}()
	}
	conflicts := 0
	for range 2 {
		err := <-results
		var fe *AgentFileError
		if errors.As(err, &fe) && fe.Status == 409 {
			conflicts++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if conflicts != 1 {
		t.Fatalf("expected one CAS conflict, got %d", conflicts)
	}
	winner := svc.EffectivePlatformPolicy(ctx)
	if winner.PreviousContent != exact || winner.PreviousRevision != first.Revision {
		t.Fatal("lost prior policy")
	}
	restored, err := svc.SavePlatformPolicy(ctx, PlatformPolicyUpdate{RestorePrevious: true, ExpectedRevision: winner.Revision})
	if err != nil || restored.Content != exact || restored.PreviousContent != winner.Content {
		t.Fatal("restore", err)
	}
	if err := os.WriteFile(svc.ClaudeMdPath(), []byte(overflow), 0600); err != nil {
		t.Fatal(err)
	}
	fallback := svc.EffectivePlatformPolicy(ctx)
	if fallback.Warning == "" || fallback.EffectiveRevision != winner.Revision || fallback.Content != winner.Content || fallback.Degraded {
		t.Fatal("missing valid fallback")
	}
	if err := os.WriteFile(svc.ClaudeMdPath()+".previous.json", []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	degraded := svc.EffectivePlatformPolicy(ctx)
	if degraded.Warning == "" || !degraded.Degraded || degraded.Content != "" {
		t.Fatal("must never truncate a corrupt policy")
	}
	cleared, err := svc.SavePlatformPolicy(ctx, PlatformPolicyUpdate{Content: new(string), ConfirmClear: true, ExpectedRevision: degraded.Revision})
	if err != nil || cleared.Degraded || cleared.Content != "" {
		t.Fatal(err)
	}
}

func TestMemoryV4PlatformPolicyRemote(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/memory/platform-policy" {
			t.Error("wrong route", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.Method == "GET" {
			http.Error(w, "sidecar unavailable", 503)
			return
		}
		var u PlatformPolicyUpdate
		if err := json.NewDecoder(r.Body).Decode(&u); err != nil || u.ExpectedRevision != 20 {
			t.Error(err, u.ExpectedRevision)
		}
		http.Error(w, "conflict", 409)
	}))
	defer srv.Close()
	svc := &AgentService{sidecarFS: NewSidecarFSClient(srv.URL, "")}
	if got := svc.EffectivePlatformPolicy(t.Context()); !got.Degraded || got.Warning == "" || got.Content != "" {
		t.Fatalf("expected unavailable, got %+v", got)
	}
	content := "test"
	_, err := svc.SavePlatformPolicy(t.Context(), PlatformPolicyUpdate{Content: &content, ExpectedRevision: 20})
	var fe *AgentFileError
	if !errors.As(err, &fe) || fe.Status != 409 {
		t.Fatal(err)
	}
}
