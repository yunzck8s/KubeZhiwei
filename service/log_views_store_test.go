package service

import (
	"encoding/json"
	"errors"
	"fmt"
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

func TestLogViewsBuiltinAndSliceNonNil(t *testing.T) {
	client := fake.NewSimpleClientset()
	mgr := NewLogSavedViewsManager(filepath.Join(t.TempDir(), "views.json"))
	mgr.SetRuntimeClient(client)

	views, warning, err := mgr.List()
	if err != nil || warning != "" {
		t.Fatalf("List() failed: warning=%q err=%v", warning, err)
	}
	if len(views) != 4 {
		t.Fatalf("expected 4 builtin views, got %d", len(views))
	}
	expectedIDs := []string{
		"builtin-errors-15m",
		"builtin-oom-crash",
		"builtin-middleware-errors",
		"builtin-gateway-5xx",
	}
	for i, wantID := range expectedIDs {
		if views[i].ID != wantID || !views[i].Builtin {
			t.Fatalf("builtin[%d] = %+v, want id=%s builtin=true", i, views[i], wantID)
		}
		if views[i].Columns == nil {
			t.Fatalf("builtin[%d].Columns must be non-nil slice", i)
		}
	}
	rawJSON, err := json.Marshal(views)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawJSON), `"columns":null`) {
		t.Fatalf("views JSON must not contain null columns: %s", rawJSON)
	}

	// Builtin views must be immutable even without a cluster client
	mgrNoClient := NewLogSavedViewsManager(filepath.Join(t.TempDir(), "no-cli.json"))
	for _, id := range expectedIDs {
		if _, _, err := mgrNoClient.Update(id, LogSavedView{Name: "覆盖", Query: "x"}); !errors.Is(err, ErrLogViewBuiltinImmutable) {
			t.Fatalf("Update(%s) err=%v, want ErrLogViewBuiltinImmutable", id, err)
		}
		if _, err := mgrNoClient.Delete(id); !errors.Is(err, ErrLogViewBuiltinImmutable) {
			t.Fatalf("Delete(%s) err=%v, want ErrLogViewBuiltinImmutable", id, err)
		}
		if _, _, err := mgrNoClient.Create(LogSavedView{ID: id, Name: "冲突", Query: "x"}); !errors.Is(err, ErrLogViewBuiltinImmutable) {
			t.Fatalf("Create(id=%s) err=%v, want ErrLogViewBuiltinImmutable", id, err)
		}
	}
	if _, _, err := mgrNoClient.Create(LogSavedView{ID: "builtin-custom", Name: "冲突", Query: "x"}); !errors.Is(err, ErrLogViewBuiltinImmutable) {
		t.Fatalf("Create(builtin-custom) err=%v, want ErrLogViewBuiltinImmutable", err)
	}
}

func TestLogViewsCRUDAndValidation(t *testing.T) {
	client := fake.NewSimpleClientset()
	mgr := NewLogSavedViewsManager(filepath.Join(t.TempDir(), "views.json"))
	mgr.SetRuntimeClient(client)

	created, warn, err := mgr.Create(LogSavedView{
		Name:    "  支付网关报错  ",
		Query:   "service:pay-gw status:error",
		Columns: []string{"service", "pod", "service", "  "},
		Builtin: true, // must be forced false on create
	})
	if err != nil || warn != "" {
		t.Fatalf("Create failed: warn=%q err=%v", warn, err)
	}
	if created.ID == "" || created.Builtin || created.Name != "支付网关报错" || created.TimeRange != "15m" || created.ViewMode != "list" || len(created.Columns) != 2 || created.UpdatedAt == "" {
		t.Fatalf("unexpected created view: %+v", created)
	}

	updated, warn, err := mgr.Update(created.ID, LogSavedView{
		Name:      "支付网关模式聚类",
		Query:     "service:pay-gw",
		TimeRange: "6h",
		ViewMode:  "patterns",
		UpdatedBy: "ops-admin",
	})
	if err != nil || warn != "" {
		t.Fatalf("Update failed: warn=%q err=%v", warn, err)
	}
	if updated.ID != created.ID || updated.ViewMode != "patterns" || updated.TimeRange != "6h" || updated.Columns == nil || len(updated.Columns) != 0 || updated.UpdatedBy != "ops-admin" {
		t.Fatalf("unexpected updated view: %+v", updated)
	}

	views, _, err := mgr.List()
	if err != nil || len(views) != 5 || views[4].ID != created.ID || !views[0].Builtin {
		t.Fatalf("List after update unexpected: len=%d views=%+v err=%v", len(views), views, err)
	}

	// Update/Delete missing custom view -> ErrLogViewNotFound
	if _, _, err := mgr.Update("view-missing", LogSavedView{Name: "x"}); !errors.Is(err, ErrLogViewNotFound) {
		t.Fatalf("expected ErrLogViewNotFound on Update, got %v", err)
	}
	if _, err := mgr.Delete("view-missing"); !errors.Is(err, ErrLogViewNotFound) {
		t.Fatalf("expected ErrLogViewNotFound on Delete, got %v", err)
	}

	// Validation checks
	if _, _, err := mgr.Create(LogSavedView{Name: "   "}); !errors.Is(err, ErrLogViewValidation) {
		t.Fatalf("expected ErrLogViewValidation for empty name, got %v", err)
	}
	// Custom view with nil Columns must still return non-nil slice and marshal []
	nilColsView, _, err := mgr.Create(LogSavedView{Name: "无列配置", Query: "status:warn", Columns: nil})
	if err != nil || nilColsView.Columns == nil {
		t.Fatalf("Create with nil Columns failed or returned nil Columns: %+v %v", nilColsView, err)
	}
	if _, err := mgr.Delete(nilColsView.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mgr.Create(LogSavedView{Name: strings.Repeat("错", 65)}); !errors.Is(err, ErrLogViewValidation) {
		t.Fatalf("expected ErrLogViewValidation for >64 runes name, got %v", err)
	}
	if _, _, err := mgr.Create(LogSavedView{Name: "ok", Query: strings.Repeat("a", 2049)}); !errors.Is(err, ErrLogViewValidation) {
		t.Fatalf("expected ErrLogViewValidation for >2048B query, got %v", err)
	}
	tooManyCols := make([]string, 21)
	for i := range tooManyCols {
		tooManyCols[i] = fmt.Sprintf("col_%d", i)
	}
	if _, _, err := mgr.Create(LogSavedView{Name: "ok", Columns: tooManyCols}); !errors.Is(err, ErrLogViewValidation) {
		t.Fatalf("expected ErrLogViewValidation for >20 columns, got %v", err)
	}
	if _, _, err := mgr.Create(LogSavedView{Name: "ok", ViewMode: "unknown"}); !errors.Is(err, ErrLogViewValidation) {
		t.Fatalf("expected ErrLogViewValidation for invalid view_mode, got %v", err)
	}
	if _, _, err := mgr.Create(LogSavedView{Name: "ok", TimeRange: "3d"}); !errors.Is(err, ErrLogViewValidation) {
		t.Fatalf("expected ErrLogViewValidation for invalid time_range, got %v", err)
	}

	// Delete created view
	if warn, err := mgr.Delete(created.ID); err != nil || warn != "" {
		t.Fatalf("Delete failed: warn=%q err=%v", warn, err)
	}
	afterDel, _, _ := mgr.List()
	if len(afterDel) != 4 {
		t.Fatalf("expected 4 builtin views after delete, got %d", len(afterDel))
	}

	// Verify maxCustomSavedViews = 100 cap
	for i := 0; i < maxCustomSavedViews; i++ {
		if _, _, err := mgr.createInternal(LogSavedView{ID: fmt.Sprintf("v-%03d", i), Name: fmt.Sprintf("View %d", i)}, false); err != nil {
			t.Fatalf("createInternal #%d failed: %v", i, err)
		}
	}
	if _, _, err := mgr.createInternal(LogSavedView{ID: "v-101", Name: "Over Limit"}, false); !errors.Is(err, ErrLogViewValidation) {
		t.Fatalf("expected ErrLogViewValidation at cap 100, got %v", err)
	}
}

func TestLogViewsRejectsConfigMapFailureWithoutChangingState(t *testing.T) {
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
			file := filepath.Join(t.TempDir(), "views.json")
			mgr := NewLogSavedViewsManager(file)
			mgr.SetRuntimeClient(client)
			before, _, err := mgr.createInternal(LogSavedView{ID: "v1", Name: "初始视图", Query: "status:error"}, false)
			if err != nil {
				t.Fatal(err)
			}
			original, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}

			if _, _, err := mgr.Create(LogSavedView{ID: "v2", Name: "未持久化视图", Query: "status:warn"}); !errors.Is(err, ErrLogViewsPersistence) {
				t.Fatalf("ConfigMap %s failure must return ErrLogViewsPersistence, got %v", operation, err)
			}
			if _, _, err := mgr.Update(before.ID, LogSavedView{Name: "被篡改视图", Query: "status:warn"}); !errors.Is(err, ErrLogViewsPersistence) {
				t.Fatalf("Update ConfigMap %s failure must return ErrLogViewsPersistence, got %v", operation, err)
			}
			if _, err := mgr.Delete(before.ID); !errors.Is(err, ErrLogViewsPersistence) {
				t.Fatalf("Delete ConfigMap %s failure must return ErrLogViewsPersistence, got %v", operation, err)
			}

			localViews, _, _ := mgr.listInternal(false)
			if len(localViews) != 5 || localViews[4].Name != "初始视图" {
				t.Fatalf("failed persistence mutated memory: %+v", localViews)
			}
			after, err := os.ReadFile(file)
			if err != nil || string(after) != string(original) {
				t.Fatalf("failed persistence changed local cache: err=%v before=%s after=%s", err, original, after)
			}
		})
	}
}

func TestLogViewsConfigMapConflictRetriesAndExhaustion(t *testing.T) {
	for _, conflicts := range []int32{1, 3} {
		t.Run(fmt.Sprintf("conflicts_%d", conflicts), func(t *testing.T) {
			client := fake.NewSimpleClientset(&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: runtimeStateConfigMapName, Namespace: resolveRuntimeStateNamespace()},
			})
			var updates atomic.Int32
			client.PrependReactor("update", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
				if updates.Add(1) <= conflicts {
					return true, nil, apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, runtimeStateConfigMapName, errors.New("conflict"))
				}
				return false, nil, nil
			})
			mgr := NewLogSavedViewsManager(filepath.Join(t.TempDir(), "views.json"))
			mgr.SetRuntimeClient(client)
			_, warn, err := mgr.Create(LogSavedView{ID: "v-retry", Name: "重试视图", Query: "status:error"})
			if conflicts == 3 {
				if !errors.Is(err, ErrLogViewsPersistence) || updates.Load() != 3 {
					t.Fatalf("conflicts must exhaust after 3 attempts: err=%v attempts=%d", err, updates.Load())
				}
				localViews, _, _ := mgr.listInternal(false)
				if len(localViews) != 4 {
					t.Fatalf("exhausted conflicts leaked view into memory: %+v", localViews)
				}
			} else {
				if err != nil || warn != "" || updates.Load() != 2 {
					t.Fatalf("retry did not succeed: err=%v warn=%q attempts=%d", err, warn, updates.Load())
				}
				localViews, _, _ := mgr.listInternal(false)
				if len(localViews) != 5 || localViews[4].ID != "v-retry" {
					t.Fatalf("retried save missing from memory: %+v", localViews)
				}
			}
		})
	}
}

func TestLogViewsRestoresClusterStateAfterCacheIsDeleted(t *testing.T) {
	client := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: runtimeStateConfigMapName, Namespace: resolveRuntimeStateNamespace()},
		Data:       map[string]string{"unrelated": "preserved"},
	})
	file := filepath.Join(t.TempDir(), "views.json")
	mgr := NewLogSavedViewsManager(file)
	mgr.SetRuntimeClient(client)

	created, warn, err := mgr.Create(LogSavedView{
		ID:        "team-oom",
		Name:      "团队 OOM 追踪",
		Query:     "OOMKilled",
		TimeRange: "6h",
		ViewMode:  "analytics",
		Columns:   []string{"namespace", "pod"},
	})
	if err != nil || warn != "" {
		t.Fatalf("Create failed: warn=%q err=%v", warn, err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}

	restarted := NewLogSavedViewsManager(file)
	restarted.SetRuntimeClient(client)
	got, warn, err := restarted.List()
	if err != nil || warn != "" || len(got) != 5 || got[4].ID != created.ID || got[4].ViewMode != "analytics" {
		t.Fatalf("fresh manager did not restore cluster state: got=%+v warn=%q err=%v", got, warn, err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("restored cache missing: %v", err)
	}
	if strings.Contains(string(raw), "persistence_warning") {
		t.Fatalf("cache must never contain persistence_warning: %s", raw)
	}
	cm, err := client.CoreV1().ConfigMaps(resolveRuntimeStateNamespace()).Get(t.Context(), runtimeStateConfigMapName, metav1.GetOptions{})
	if err != nil || cm.Data["unrelated"] != "preserved" || strings.Contains(cm.Data[RuntimeStateKeyLogSavedViews], "persistence_warning") {
		t.Fatalf("cluster payload corrupt: %v %+v", err, cm)
	}
}

func TestLogViewsCacheFailureWarnsAfterClusterSave(t *testing.T) {
	for _, phase := range []string{"prepare", "commit"} {
		t.Run(phase, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "views.json")
			if phase == "prepare" {
				if err := os.WriteFile(filepath.Join(root, "blocker"), []byte("file"), 0o600); err != nil {
					t.Fatal(err)
				}
				file = filepath.Join(root, "blocker", "views.json")
			} else {
				if err := os.Mkdir(file, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(file, "blocker"), []byte("file"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			client := fake.NewSimpleClientset()
			mgr := NewLogSavedViewsManager(file)
			mgr.SetRuntimeClient(client)

			saved, warn, err := mgr.Create(LogSavedView{ID: "v-cache-fail", Name: "集群已落盘", Query: "status:error"})
			if err != nil || warn == "" || saved.ID != "v-cache-fail" {
				t.Fatalf("durable save must succeed with warning: saved=%+v warn=%q err=%v", saved, warn, err)
			}

			restarted := NewLogSavedViewsManager(filepath.Join(t.TempDir(), "views.json"))
			restarted.SetRuntimeClient(client)
			restored, rWarn, rErr := restarted.List()
			if rErr != nil || rWarn != "" || len(restored) != 5 || restored[4].ID != "v-cache-fail" {
				t.Fatalf("cluster-saved view not recoverable: restored=%+v warn=%q err=%v", restored, rWarn, rErr)
			}
			if phase == "commit" {
				leftovers, err := filepath.Glob(filepath.Join(root, ".log-saved-views-*.json"))
				if err != nil || len(leftovers) != 0 {
					t.Fatalf("temp cache leaked: %v %v", leftovers, err)
				}
			}
		})
	}
}

func TestLogViewsNoClusterClientFailsBeforePublishing(t *testing.T) {
	previous := K8s
	K8s = k8s{}
	t.Cleanup(func() { K8s = previous })

	mgr := NewLogSavedViewsManager(filepath.Join(t.TempDir(), "views.json"))
	if _, _, err := mgr.Create(LogSavedView{Name: "无集群视图", Query: "status:error"}); !errors.Is(err, ErrLogViewsPersistence) {
		t.Fatalf("missing cluster client must reject Create: %v", err)
	}
	views, warn, err := mgr.List()
	if err != nil || warn == "" || len(views) != 4 {
		t.Fatalf("List without cluster client must return 4 builtins + warning, got len=%d warn=%q err=%v", len(views), warn, err)
	}
}

func TestLogViewsReadFailureWarnsAboutFallbackAndRetriesRecovery(t *testing.T) {
	for _, hasCache := range []bool{false, true} {
		t.Run(map[bool]string{false: "builtins_only", true: "cache"}[hasCache], func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "views.json")
			if hasCache {
				local := NewLogSavedViewsManager(file)
				if _, _, err := local.createInternal(LogSavedView{ID: "cached-v1", Name: "缓存视图", Query: "pod:web"}, false); err != nil {
					t.Fatal(err)
				}
			}
			client := fake.NewSimpleClientset()
			client.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, runtimeStateConfigMapName, errors.New("denied"))
			})
			mgr := NewLogSavedViewsManager(file)
			mgr.SetRuntimeClient(client)
			got, warn, err := mgr.List()
			wantLen := 4
			if hasCache {
				wantLen = 5
			}
			if err != nil || warn == "" || len(got) != wantLen {
				t.Fatalf("fallback unexpected: len=%d want=%d warn=%q err=%v", len(got), wantLen, warn, err)
			}
			for _, action := range client.Actions() {
				if action.GetVerb() != "get" {
					t.Fatalf("unreadable CM must not be overwritten: %s", action.GetVerb())
				}
			}
		})
	}

	// Transient outage followed by recovery
	payload, err := json.Marshal(logSavedViewsPayload{
		Views: []LogSavedView{{
			ID:        "cm-v1",
			Name:      "集群恢复视图",
			Query:     "status:error",
			TimeRange: "15m",
			ViewMode:  "list",
			Columns:   []string{},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: runtimeStateConfigMapName, Namespace: resolveRuntimeStateNamespace()},
		Data:       map[string]string{RuntimeStateKeyLogSavedViews: string(payload)},
	})
	var reads atomic.Int32
	client.PrependReactor("get", "configmaps", func(k8stesting.Action) (bool, runtime.Object, error) {
		if reads.Add(1) == 1 {
			return true, nil, apierrors.NewServiceUnavailable("temporary outage")
		}
		return false, nil, nil
	})
	mgr := NewLogSavedViewsManager(filepath.Join(t.TempDir(), "views.json"))
	mgr.SetRuntimeClient(client)

	fallback, warn1, _ := mgr.List()
	if len(fallback) != 4 || warn1 == "" {
		t.Fatalf("first read must fall back explicitly: len=%d warn=%q", len(fallback), warn1)
	}
	recovered, warn2, _ := mgr.List()
	if len(recovered) != 5 || recovered[4].ID != "cm-v1" || warn2 != "" {
		t.Fatalf("second read must recover from CM: len=%d warn=%q views=%+v", len(recovered), warn2, recovered)
	}
}

func TestLogViewsConcurrentSavesKeepClusterCacheAndMemoryConsistent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "views.json")
	client := fake.NewSimpleClientset()
	mgr := NewLogSavedViewsManager(file)
	mgr.SetRuntimeClient(client)

	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 1; i <= 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, _, err := mgr.Create(LogSavedView{
				ID:    fmt.Sprintf("concurrent-%d", idx),
				Name:  fmt.Sprintf("并发视图 %d", idx),
				Query: fmt.Sprintf("service:svc-%d", idx),
			})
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
	persisted, err := parseLogSavedViewsPayload([]byte(cm.Data[RuntimeStateKeyLogSavedViews]))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	cached, err := parseLogSavedViewsPayload(raw)
	if err != nil {
		t.Fatal(err)
	}
	live, _, _ := mgr.listInternal(false)
	if len(persisted) != 6 || len(cached) != 6 || len(live) != 10 {
		t.Fatalf("stores count mismatch: persisted=%d cached=%d live=%d", len(persisted), len(cached), len(live))
	}
	for i := range persisted {
		if persisted[i].ID != cached[i].ID || persisted[i].ID != live[i+4].ID {
			t.Fatalf("order/content mismatch at %d: persisted=%s cached=%s live=%s", i, persisted[i].ID, cached[i].ID, live[i+4].ID)
		}
	}
}
