package store

import (
	"context"
	"encoding/json"
	"testing"
)

func TestStripJSONNullEscapes(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "clean payload unchanged",
			in:   `{"role":"toolResult","content":[{"type":"text","text":"hello world"}]}`,
			want: `{"role":"toolResult","content":[{"type":"text","text":"hello world"}]}`,
		},
		{
			name: "single and multiple unicode null escapes stripped",
			in:   `{"text":"\u0000PNG\u0000\u0000\u000dIHDR\u0000"}`,
			want: `{"text":"PNG\u000dIHDR"}`,
		},
		{
			name: "escaped backslash followed by real null escape strips only null",
			in:   `{"text":"a\\\u0000b"}`,
			want: `{"text":"a\\b"}`,
		},
		{
			name: "literal backslash-u0000 preserved",
			in:   `{"text":"pattern=\\u0000"}`,
			want: `{"text":"pattern=\\u0000"}`,
		},
		{
			name: "double escaped backslash followed by literal u0000 preserved",
			in:   `{"text":"\\\\u0000"}`,
			want: `{"text":"\\\\u0000"}`,
		},
		{
			name: "other unicode escapes preserved",
			in:   `{"text":"\u0001\u4e2d\u0000\u6587"}`,
			want: `{"text":"\u0001\u4e2d\u6587"}`,
		},
		{
			name: "raw null bytes stripped inside and outside strings",
			in:   "{\x00\"text\":\"a\x00b\"}",
			want: `{"text":"ab"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := string(stripJSONNullEscapes([]byte(tc.in)))
			if got != tc.want {
				t.Fatalf("stripJSONNullEscapes(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if !json.Valid([]byte(got)) {
				t.Fatalf("output is not valid JSON: %q", got)
			}
		})
	}
}

func TestNormalizeSessionEntriesAndFileRepoStripNullEscapes(t *testing.T) {
	rawPayload := json.RawMessage(`{"role":"toolResult","content":[{"type":"text","text":"hdr\u0000\u0000ok literal=\\u0000"}]}`)
	normalized, err := normalizeSessionEntries("pi:nul-test", "u-alice", []AgentSessionEntry{
		{
			EntryID:   "e-1",
			Seq:       1,
			EntryType: "message",
			Payload:   rawPayload,
		},
	})
	if err != nil {
		t.Fatalf("normalizeSessionEntries failed: %v", err)
	}
	wantPayload := `{"role":"toolResult","content":[{"type":"text","text":"hdrok literal=\\u0000"}]}`
	if string(normalized[0].Payload) != wantPayload {
		t.Fatalf("normalized payload = %s, want %s", string(normalized[0].Payload), wantPayload)
	}

	repo := NewFileAgentSessionEntriesRepo(t.TempDir())
	ctx := context.Background()
	if err := repo.AppendEntries(ctx, "pi:nul-file", "u-alice", []AgentSessionEntry{
		{
			EntryID:   "e-1",
			Seq:       1,
			EntryType: "message",
			Payload:   rawPayload,
		},
	}); err != nil {
		t.Fatalf("FileAgentSessionEntriesRepo.AppendEntries failed: %v", err)
	}
	got, err := repo.ListEntries(ctx, "pi:nul-file", "u-alice")
	if err != nil {
		t.Fatalf("FileAgentSessionEntriesRepo.ListEntries failed: %v", err)
	}
	if len(got) != 1 || string(got[0].Payload) != wantPayload {
		t.Fatalf("listed entries = %+v, want single payload %s", got, wantPayload)
	}
}
