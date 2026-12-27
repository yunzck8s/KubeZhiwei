package main

import (
	"encoding/json"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/service"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/alertmanager/template"
)

func TestLeaderTimeoutPreservesStandaloneAlertSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name string
		ha   bool
	}{
		{name: "standalone"},
		{name: "HA", ha: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := &config.AppConfig{AlertPipeline: config.AlertPipelineConfig{
				RepeatInterval: "1h",
				SilencesFile:   filepath.Join(dir, "silences.json"),
				StatesFile:     filepath.Join(dir, "alerts.json"),
			}}
			if err := service.InitAlertPipeline(cfg); err != nil {
				t.Fatal(err)
			}
			pipe := service.AlertPipe
			t.Cleanup(func() {
				pipe.Stop()
				service.AlertPipe = nil
			})
			if !tc.ha {
				pipe.ProcessCycle("traffic", []template.Alert{{
					Status: "firing", StartsAt: time.Now(),
					Labels: template.KV{"alertname": "traffic", "path": "/export"},
				}})
			}
			if waitForLeaderShutdown(func(time.Duration) bool { return false }, tc.ha, pipe.Stop) {
				t.Fatal("dependency cleanup is unsafe while the Leader is still running")
			}
			data, err := os.ReadFile(cfg.AlertPipeline.StatesFile)
			if tc.ha {
				if !os.IsNotExist(err) {
					t.Fatalf("HA timeout unexpectedly wrote a final snapshot: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("read final alert snapshot: %v", err)
			}
			var snapshot struct {
				CycleSets map[string][]string `json:"cycle_sets"`
			}
			if err := json.Unmarshal(data, &snapshot); err != nil {
				t.Fatalf("decode final alert snapshot: %v", err)
			}
			if len(snapshot.CycleSets["traffic"]) != 1 {
				t.Fatalf("final snapshot lost the traffic cycle: %+v", snapshot.CycleSets)
			}
		})
	}
}

func TestLeaderTimeoutBoundsStandaloneAlertSnapshotWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		blocked := make(chan struct{})
		defer close(blocked)
		start := time.Now()
		drained := waitForLeaderShutdown(func(budget time.Duration) bool {
			time.Sleep(budget)
			return false
		}, false, func() {
			close(started)
			<-blocked
		})
		if drained {
			t.Fatal("dependency cleanup is unsafe while the Leader is still running")
		}
		select {
		case <-started:
		default:
			t.Fatal("Leader timeout skipped final snapshot")
		}
		if got := time.Since(start); got != 6*time.Second {
			t.Fatalf("shutdown waited %s, want separate 3s Leader and snapshot budgets", got)
		}
	})
}
