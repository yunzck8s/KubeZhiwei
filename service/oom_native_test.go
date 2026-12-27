package service

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestNativeCollectorStatus(t *testing.T) {
	for _, s := range []string{"ready ../../x 3", "ready 1-4 -4", "ready 1-4 5", "absent x", "ready", "writing 0-0 x"} {
		if _, err := parseHeapStatus(s); err == nil {
			t.Errorf("invalid status %q", s)
		}
	}
	if st, err := parseHeapStatus("ready 7-123-45 45"); err != nil || st.size != 45 || st.identity != "7" {
		t.Fatal(st, err)
	}
}

func TestDumpStagingBudget(t *testing.T) {
	t.Setenv("KUBEA_OOM_STAGING_LIMIT", "1Mi")
	if _, err := reserveDumpSpace(context.Background(), 1<<20+1); err == nil {
		t.Fatal("accepted oversized heap")
	}
	release, err := reserveDumpSpace(context.Background(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = reserveDumpSpace(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestVerifiedDumpUpload(t *testing.T) {
	calls := 0
	_, err := retryDumpUpload(context.Background(), 5, []time.Duration{0, 0}, func() (int64, string, error) {
		calls++
		if calls == 1 {
			return 0, "", errors.New("down")
		}
		if calls == 2 {
			return 4, "", nil
		}
		return 5, "url", nil
	})
	if err != nil || calls != 3 {
		t.Fatal(err, calls)
	}
	_, err = retryDumpUpload(context.Background(), 5, nil, func() (int64, string, error) { return 0, "", nil })
	if err == nil {
		t.Fatal("empty upload accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = retryDumpUpload(ctx, 5, []time.Duration{time.Hour}, func() (int64, string, error) { t.Fatal("upload after cancel"); return 0, "", nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
