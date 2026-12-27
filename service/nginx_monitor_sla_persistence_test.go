package service

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func TestSLASettingsRejectsConfigMapFailureWithoutChangingState(t *testing.T) {
	for _, operation := range []string{"update", "create"} {
		t.Run(operation, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			if operation == "update" {
				_, err := client.CoreV1().ConfigMaps(resolveRuntimeStateNamespace()).Create(t.Context(), &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Name: runtimeStateConfigMapName},
				}, metav1.CreateOptions{})
				if err != nil {
					t.Fatal(err)
				}
			}
			client.PrependReactor(operation, "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, runtimeStateConfigMapName, errors.New("denied"))
			})
			file := filepath.Join(t.TempDir(), "settings.json")
			mgr := NewSLASettingsManager(nil, file)
			mgr.runtimeClient = client
			before, err := mgr.UpdateLocal(DefaultMonitorSLASettings(nil))
			if err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var callbacks atomic.Int32
			mgr.OnChange(func(MonitorSLASettings) { callbacks.Add(1) })
			next := before
			next.AlertEnabled = true
			if _, err := mgr.Update(next); err == nil || !strings.Contains(err.Error(), "ConfigMap") {
				t.Fatalf("ConfigMap %s failure must be returned, got %v", operation, err)
			}
			if mgr.GetLocal().AlertEnabled || callbacks.Load() != 0 {
				t.Fatal("failed persistence must not update memory or notify subscribers")
			}
			after, err := os.ReadFile(file)
			if err != nil || string(after) != string(original) {
				t.Fatalf("failed persistence changed local cache: err=%v before=%s after=%s", err, original, after)
			}
		})
	}
}

func TestSLASettingsConfigMapConflictRetriesAndExhaustion(t *testing.T) {
	for _, conflicts := range []int32{1, 3} {
		t.Run(string(rune('0'+conflicts)), func(t *testing.T) {
			client := fake.NewSimpleClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: runtimeStateConfigMapName, Namespace: resolveRuntimeStateNamespace()}})
			var updates atomic.Int32
			client.PrependReactor("update", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
				if updates.Add(1) <= conflicts {
					return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, runtimeStateConfigMapName, errors.New("conflict"))
				}
				return false, nil, nil
			})
			mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "settings.json"))
			mgr.runtimeClient = client
			next := mgr.GetLocal()
			next.AlertEnabled = true
			var callbacks atomic.Int32
			mgr.OnChange(func(MonitorSLASettings) { callbacks.Add(1) })
			_, err := mgr.Update(next)
			if conflicts == 3 {
				if !errors.Is(err, ErrSLASettingsPersistence) || mgr.GetLocal().AlertEnabled || callbacks.Load() != 0 || updates.Load() != 3 {
					t.Fatalf("conflicts must exhaust honestly: err=%v callbacks=%d attempts=%d", err, callbacks.Load(), updates.Load())
				}
			} else if err != nil || !mgr.GetLocal().AlertEnabled || callbacks.Load() != 1 || updates.Load() != 2 {
				t.Fatalf("retry did not save: err=%v callbacks=%d attempts=%d", err, callbacks.Load(), updates.Load())
			}
		})
	}
}

func TestSLASettingsRestoresClusterStateAfterCacheIsDeleted(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: runtimeStateConfigMapName, Namespace: resolveRuntimeStateNamespace()},
		Data:       map[string]string{"unrelated": "preserved"},
	})
	file := filepath.Join(t.TempDir(), "settings.json")
	mgr := NewSLASettingsManager(nil, file)
	mgr.runtimeClient = client
	next := DefaultMonitorSLASettings(nil)
	next.AlertEnabled = true
	next.EvalWindowMinutes = 2
	next.PersistenceWarning = "stale client warning"
	saved, err := mgr.Update(next)
	if err != nil || saved.PersistenceWarning != "" {
		t.Fatalf("save failed: %+v %v", saved, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}

	restarted := NewSLASettingsManager(nil, file)
	restarted.runtimeClient = client
	got := restarted.Get()
	if !got.AlertEnabled || got.EvalWindowMinutes != 2 || got.ShortWindowMinutes != 2 || got.PersistenceWarning != "" {
		t.Fatalf("fresh manager did not restore cluster state: %+v", got)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("restored cache missing: %v", err)
	}
	var cached MonitorSLASettings
	if err := json.Unmarshal(raw, &cached); err != nil || !cached.AlertEnabled || cached.PersistenceWarning != "" {
		t.Fatalf("cache=%+v err=%v", cached, err)
	}
	cm, err := client.CoreV1().ConfigMaps(resolveRuntimeStateNamespace()).Get(t.Context(), runtimeStateConfigMapName, metav1.GetOptions{})
	if err != nil || cm.Data["unrelated"] != "preserved" || strings.Contains(cm.Data[RuntimeStateKeyMonitorSLASettings], "persistence_warning") {
		t.Fatalf("cluster payload corrupt: %v %+v", err, cm)
	}
}

func TestSLASettingsCacheFailureWarnsAfterClusterSave(t *testing.T) {
	for _, phase := range []string{"prepare", "commit"} {
		t.Run(phase, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "settings.json")
			if phase == "prepare" {
				if err := os.WriteFile(filepath.Join(root, "blocker"), []byte("file"), 0o600); err != nil {
					t.Fatal(err)
				}
				file = filepath.Join(root, "blocker", "settings.json")
			} else {
				if err := os.Mkdir(file, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(file, "blocker"), []byte("file"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			client := fake.NewSimpleClientset()
			mgr := NewSLASettingsManager(nil, file)
			mgr.runtimeClient = client
			var callbacks atomic.Int32
			mgr.OnChange(func(MonitorSLASettings) { callbacks.Add(1) })
			next := DefaultMonitorSLASettings(nil)
			next.AlertEnabled = true
			got, err := mgr.Update(next)
			if err != nil || !got.AlertEnabled || got.PersistenceWarning == "" || callbacks.Load() != 1 {
				t.Fatalf("durable save must return warning with live state: got=%+v err=%v callbacks=%d", got, err, callbacks.Load())
			}
			restarted := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "settings.json"))
			restarted.runtimeClient = client
			if restored := restarted.Get(); !restored.AlertEnabled || restored.PersistenceWarning != "" {
				t.Fatalf("durably saved state not recoverable: %+v", restored)
			}
			if phase == "commit" {
				leftovers, err := filepath.Glob(filepath.Join(root, ".sla-settings-*.json"))
				if err != nil || len(leftovers) != 0 {
					t.Fatalf("temp cache leaked: %v %v", leftovers, err)
				}
			}
		})
	}
}

func TestSLASettingsNoClusterClientFailsBeforePublishing(t *testing.T) {
	previous := K8s
	K8s = k8s{}
	t.Cleanup(func() { K8s = previous })
	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "settings.json"))
	next := mgr.GetLocal()
	next.AlertEnabled = true
	if _, err := mgr.Update(next); !errors.Is(err, ErrSLASettingsPersistence) {
		t.Fatalf("missing cluster client must reject durable save: %v", err)
	}
	if mgr.GetLocal().AlertEnabled {
		t.Fatal("failed save changed state")
	}
}

func TestSLASettingsReadFailureWarnsAboutFallback(t *testing.T) {
	for _, hasCache := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "cache"}[hasCache], func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "settings.json")
			if hasCache {
				local := NewSLASettingsManager(nil, file)
				next := DefaultMonitorSLASettings(nil)
				next.AlertEnabled = true
				if _, err := local.UpdateLocal(next); err != nil {
					t.Fatal(err)
				}
			}
			client := fake.NewSimpleClientset()
			client.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, runtimeStateConfigMapName, errors.New("denied"))
			})
			mgr := NewSLASettingsManager(nil, file)
			mgr.runtimeClient = client
			got := mgr.Get()
			if got.AlertEnabled != hasCache || got.PersistenceWarning == "" {
				t.Fatalf("fallback not explicit: %+v", got)
			}
			for _, action := range client.Actions() {
				if action.GetVerb() != "get" {
					t.Fatalf("unreadable CM must not be overwritten: %s", action.GetVerb())
				}
			}
		})
	}
}

func TestSLASettingsRetriesClusterRecoveryAfterReadFailure(t *testing.T) {
	next := DefaultMonitorSLASettings(nil)
	next.AlertEnabled = true
	raw, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: runtimeStateConfigMapName, Namespace: resolveRuntimeStateNamespace()},
		Data:       map[string]string{RuntimeStateKeyMonitorSLASettings: string(raw)},
	})
	var reads atomic.Int32
	client.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		if reads.Add(1) == 1 {
			return true, nil, apierrors.NewServiceUnavailable("temporary outage")
		}
		return false, nil, nil
	})
	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "settings.json"))
	mgr.runtimeClient = client
	if fallback := mgr.Get(); fallback.AlertEnabled || fallback.PersistenceWarning == "" {
		t.Fatalf("first read must explicitly fall back: %+v", fallback)
	}
	if recovered := mgr.Get(); !recovered.AlertEnabled || recovered.PersistenceWarning != "" {
		t.Fatalf("temporary read failure stuck on default state: %+v", recovered)
	}
}

func TestSLASettingsLocalCacheFailureDoesNotPublish(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	if err := os.Mkdir(file, 0o755); err != nil {
		t.Fatal(err)
	}
	mgr := NewSLASettingsManager(nil, file)
	var callbacks atomic.Int32
	mgr.OnChange(func(MonitorSLASettings) { callbacks.Add(1) })
	next := DefaultMonitorSLASettings(nil)
	next.AlertEnabled = true
	if _, err := mgr.UpdateLocal(next); !errors.Is(err, ErrSLASettingsPersistence) {
		t.Fatalf("local-only cache failure must be returned: %v", err)
	}
	if mgr.GetLocal().AlertEnabled || callbacks.Load() != 0 {
		t.Fatal("local-only persistence failure published unsaved configuration")
	}
}

func TestSLASettingsConcurrentSavesKeepClusterCacheAndMemoryConsistent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "settings.json")
	client := fake.NewSimpleClientset()
	mgr := NewSLASettingsManager(nil, file)
	mgr.runtimeClient = client
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 1; i <= 6; i++ {
		wg.Add(1)
		go func(minutes int) {
			defer wg.Done()
			next := DefaultMonitorSLASettings(nil)
			next.EvalWindowMinutes = minutes
			_, err := mgr.Update(next)
			errs <- err
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	cm, err := client.CoreV1().ConfigMaps(resolveRuntimeStateNamespace()).Get(t.Context(), runtimeStateConfigMapName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var persisted, cached MonitorSLASettings
	if err := json.Unmarshal([]byte(cm.Data[RuntimeStateKeyMonitorSLASettings]), &persisted); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cached); err != nil {
		t.Fatal(err)
	}
	live := mgr.GetLocal()
	if live.EvalWindowMinutes != cached.EvalWindowMinutes || live.EvalWindowMinutes != persisted.EvalWindowMinutes {
		t.Fatalf("stores disagree: live=%d cache=%d cluster=%d", live.EvalWindowMinutes, cached.EvalWindowMinutes, persisted.EvalWindowMinutes)
	}
}

func TestSLASettingsAutoMigratesLegacyV1ConfigMap(t *testing.T) {
	legacyJSON := `{
		"alert_enabled": true,
		"check_interval_seconds": 30,
		"short_window_minutes": 1,
		"long_window_minutes": 10,
		"fluctuation_min_delta_ms": 50,
		"resolve_cycles": 2,
		"ops_release_lookback_hours": 48,
		"ignore_websocket": false,
		"websocket_paths": ["/custom-ws"],
		"ignored_paths": ["/ossProxy/*"],
		"service_mappings": [{"path_prefix": "/mainApi/orders", "service": "order-svc"}],
		"updated_at": "2026-11-10T10:00:00Z"
	}`
	client := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: runtimeStateConfigMapName, Namespace: resolveRuntimeStateNamespace()},
		Data:       map[string]string{RuntimeStateKeyMonitorSLASettings: legacyJSON},
	})
	mgr := NewSLASettingsManager(nil, filepath.Join(t.TempDir(), "settings.json"))
	mgr.runtimeClient = client

	got := mgr.Get()
	if got.RuleSchemaVersion != 2 || !got.AlertEnabled || got.CheckIntervalSeconds != 30 {
		t.Fatalf("legacy migration basic fields mismatch: %+v", got)
	}
	if got.EvalWindowMinutes != 10 || got.LatencyMinDeltaMs != 2000 || got.ResolveCycles != 5 || got.LongWindowMinutes != 20 {
		t.Fatalf("legacy migration must apply v2 defaults and clamp LongWindowMinutes>=20: %+v", got)
	}
	if got.IgnoreWebSocket || len(got.WebSocketPaths) != 1 || got.WebSocketPaths[0] != "/custom-ws" || len(got.IgnoredPaths) != 1 || got.IgnoredPaths[0] != "/ossProxy/*" {
		t.Fatalf("legacy migration did not preserve path filters: %+v", got)
	}
	if len(got.LatencyExemptPaths) != len(DefaultLatencyExemptPaths) || len(got.ServiceMappings) != 1 || got.OpsReleaseLookbackHours != 48 {
		t.Fatalf("legacy migration did not seed LatencyExemptPaths/mappings/lookback: %+v", got)
	}
}
