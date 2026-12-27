package service

import (
	"context"
	"errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/store"
	"testing"
	"time"
)

func TestOOMFreshIsolationSurvivesConcurrentSweep(t *testing.T) {
	p := newOOMTestPod("order", controllerRef("ReplicaSet", "order-1"), time.Now())
	p.UID = "uid"
	p.ResourceVersion = "1"
	c := fake.NewSimpleClientset(p)
	if ok, err := quarantinePod(context.Background(), c, p); err != nil || !ok {
		t.Fatal(err)
	}
	cleanupQuarantinedPods(c, []string{"biz"})
	if _, err := c.CoreV1().Pods("biz").Get(context.Background(), p.Name, metav1.GetOptions{}); err != nil {
		t.Fatal("newly isolated Pod deleted", err)
	}
}

type failingOOMCreate struct{ store.OOMRepository }

func (f failingOOMCreate) CreateRecord(context.Context, *store.OOMDumpRecord) error {
	return errors.New("unavailable")
}

func TestOOMReservationFailureNeverIsolates(t *testing.T) {
	rt, _, _, _, _, _ := setupHALeaderTestRuntime(t, "holder")
	rt.OOM = failingOOMCreate{rt.OOM}
	p := newOOMTestPod("order", controllerRef("ReplicaSet", "order-1"), time.Now())
	p.UID = "uid"
	p.ResourceVersion = "1"
	o, s, c := newTestAutoDumpServices(t, p)
	o.captureDumpFn = func(context.Context, string, *model.DumpRecord, string, string) (int64, error) {
		return 0, errors.New("unexpected execution")
	}
	now := time.Now()
	if !s.claimHookPodUID(p.UID, now) {
		t.Fatal("claim failed")
	}
	s.triggerDump(context.Background(), c, p, &OOMLogEntry{Namespace: "biz", PodName: p.Name, Container: "order", FromHook: true, Timestamp: now})
	if !s.claimHookPodUID(p.UID, now.Add(time.Second)) {
		t.Fatal("failed reservation blocked retry")
	}
	s.finishWg.Wait()
	o.waitExecForTest()
	for _, a := range c.Actions() {
		if a.GetVerb() == "patch" || a.GetVerb() == "delete" {
			t.Fatalf("unsafe action %s", a.GetVerb())
		}
	}
	if len(o.records) != 0 || len(o.cancels) != 0 || len(s.deduplicator.windows) != 0 {
		t.Fatal("reservation leaked")
	}
}

func TestOOMPendingCancelDoesNotStartExecutor(t *testing.T) {
	p := newOOMTestPod("order", nil, time.Now())
	o, _, _ := newTestAutoDumpServices(t, p)
	job, err := o.prepareDump("TST-1", p, &model.TriggerDumpRequest{Namespace: p.Namespace, PodName: p.Name})
	if err != nil {
		t.Fatal(err)
	}
	if !o.cancelLocalOnly(job.record.ID) {
		t.Fatal("pending task cannot be canceled")
	}
	if o.executionStopped(job.record.ID) {
		t.Fatal("cancellation signal treated as executor exit")
	}
	if _, err = job.launch(); err == nil {
		t.Fatal("canceled task started")
	}
	if !o.executionStopped(job.record.ID) {
		t.Fatal("pending task failed to unwind")
	}
}

func TestOOMRestartDoesNotDeleteNewlyQuarantinedPod(t *testing.T) {
	p := newOOMTestPod("order", controllerRef("ReplicaSet", "order-1"), time.Now())
	c := fake.NewSimpleClientset(p)
	// 调用方持有的是隔离前的 Pod 快照，删除前必须以 live 对象为准
	stale := p.DeepCopy()
	if ok, err := claimQuarantine(context.Background(), c, p, "other"); err != nil || !ok {
		t.Fatal("claim failed", err)
	}
	if err := restartOOMPod(context.Background(), c, stale); err != nil {
		t.Fatal(err)
	}
	for _, a := range c.Actions() {
		if a.GetVerb() == "delete" {
			t.Fatal("restart deleted active quarantine")
		}
	}
}

func TestOOMPendingVisibleBeforePatch(t *testing.T) {
	_, _, _, _, repo, _ := setupHALeaderTestRuntime(t, "holder")
	p := newOOMTestPod("order", controllerRef("ReplicaSet", "order-1"), time.Now())
	p.UID = "uid"
	p.ResourceVersion = "1"
	o, s, c := newTestAutoDumpServices(t, p)
	o.captureDumpFn = func(context.Context, string, *model.DumpRecord, string, string) (int64, error) {
		return 0, errors.New("test failure")
	}
	c.PrependReactor("patch", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		rows, _, _ := repo.ListRecords(context.Background(), store.OOMDumpRecordFilter{})
		if len(rows) != 1 || rows[0].Status != "pending" || rows[0].HeartbeatAt == nil {
			t.Errorf("missing pending: %+v", rows)
		}
		return false, nil, nil
	})
	s.triggerDump(context.Background(), c, p, &OOMLogEntry{Namespace: "biz", PodName: p.Name, Container: "order"})
	s.finishWg.Wait()
	o.waitExecForTest()
	rows, _, _ := repo.ListRecords(context.Background(), store.OOMDumpRecordFilter{})
	if len(rows) != 1 || rows[0].Status != "failed" {
		t.Fatalf("terminal: %+v", rows)
	}
	for _, a := range c.Actions() {
		if d, ok := a.(k8stesting.DeleteAction); ok && a.GetVerb() == "delete" {
			pre := d.GetDeleteOptions().Preconditions
			if pre == nil || pre.UID == nil || *pre.UID != p.UID || pre.ResourceVersion == nil {
				t.Fatal("unguarded delete")
			}
			return
		}
	}
	t.Fatal("missing safe cleanup")
}
