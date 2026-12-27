package service

import (
	"context"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"github.com/yunzck8s/KubeZhiwei/store"
	"testing"
	"time"
)

func TestOOMNativeRestartRequiresFileAndOriginalSource(t *testing.T) {
	p := newOOMTestPod("native", nil, time.Now())
	p.Status.PodIP = "10.0.0.10"
	cs := p.Status.ContainerStatuses[0]
	cs.ContainerID = "new"
	cs.RestartCount = 1
	if !nativeDumpAvailable(cs, "old", true) || nativeDumpAvailable(cs, "old", false) || nativeDumpAvailable(cs, "new", false) {
		t.Fatal("unsafe fallback across restart")
	}
	cs.RestartCount = 0
	if nativeDumpAvailable(cs, "old", false) || !nativeDumpAvailable(cs, "new", false) {
		t.Fatal("original JVM fallback not bounded by ID")
	}
	e := &OOMLogEntry{FromHook: true, Container: "order", Timestamp: time.Now()}
	for _, src := range []oomHookSource{{"other", p.Status.PodIP}, {p.UID, "10.0.0.99"}} {
		if validDumpSource(context.WithValue(context.Background(), oomHookSourceKey{}, src), p, e, nil) {
			t.Fatal("accepted replaced source")
		}
	}
}

func TestOOMLegacyQuarantineObservedAcrossLeaderChange(t *testing.T) {
	p := newOOMTestPod("legacy", nil, time.Now().Add(-48*time.Hour))
	p.Labels[oomDumpQuarantineLabel] = oomDumpQuarantineValue
	c := fake.NewSimpleClientset(p)
	ctx := context.Background()
	first, second := &LogOOMAutoDumpService{}, &LogOOMAutoDumpService{}
	now := time.Now()
	first.sweepQuarantine(ctx, c, nil, "TST-1", now)
	second.sweepQuarantine(ctx, c, nil, "TST-1", now.Add(3*time.Minute))
	if _, err := c.CoreV1().Pods(p.Namespace).Get(ctx, p.Name, metav1.GetOptions{}); err != nil {
		t.Fatal("legacy pod deleted on first observation")
	}
	second.sweepQuarantine(ctx, c, nil, "TST-1", now.Add(6*time.Minute))
	if _, err := c.CoreV1().Pods(p.Namespace).Get(ctx, p.Name, metav1.GetOptions{}); err == nil {
		t.Fatal("orphan never reclaimed")
	}
}

func TestOOMSafeDeleteRejectsReplacementAndTaskChange(t *testing.T) {
	p := newOOMTestPod("order", nil, time.Now())
	p.Labels[oomDumpQuarantineLabel] = oomDumpQuarantineValue
	p.Annotations = map[string]string{oomTaskAnnotation: "owner"}
	for _, field := range []string{"uid", "id", "label", "terminating"} {
		current := p.DeepCopy()
		switch field {
		case "uid":
			current.UID = "new"
		case "id":
			current.Annotations[oomTaskAnnotation] = "winner"
		case "label":
			delete(current.Labels, oomDumpQuarantineLabel)
		case "terminating":
			now := metav1.Now()
			current.DeletionTimestamp = &now
		}
		c := fake.NewSimpleClientset(current)
		safeDeleteQuarantined(context.Background(), c, "TST-1", p, "owner")
		for _, a := range c.Actions() {
			if a.GetVerb() == "delete" {
				t.Fatalf("deleted after change to %s", field)
			}
		}
	}
}

func TestOOMActiveStatesProtectUntilReclaimed(t *testing.T) {
	p := newOOMTestPod("order", nil, time.Now())
	now := time.Now()
	for _, state := range []string{"pending", "dumping", "uploading"} {
		rec := store.OOMDumpRecord{Namespace: p.Namespace, PodName: p.Name, Status: state, CreatedAt: now.Add(-time.Hour)}
		if !quarantineProtected("TST-1", p, "", []store.OOMDumpRecord{rec}, now) {
			t.Errorf("unreclaimed %s missed", state)
		}
		rec.PodUID = "replaced"
		if quarantineProtected("TST-1", p, "", []store.OOMDumpRecord{rec}, now) {
			t.Errorf("unrelated UID protected pod")
		}
	}
}
