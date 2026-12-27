package service

import (
	"context"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/model"
	"github.com/yunzck8s/KubeZhiwei/store"
	"testing"
	"time"
)

func newTestAutoDumpServices(t *testing.T, objs ...*corev1.Pod) (*OOMDumpService, *LogOOMAutoDumpService, *fake.Clientset) {
	t.Helper()
	oldDump := OOMDump
	oldK8s := K8s
	oldInterval, oldTimeout := autoDumpPollInterval, autoDumpWaitTimeout
	t.Cleanup(func() {
		OOMDump = oldDump
		K8s = oldK8s
		autoDumpPollInterval, autoDumpWaitTimeout = oldInterval, oldTimeout
	})
	autoDumpPollInterval = 5 * time.Millisecond
	autoDumpWaitTimeout = time.Second

	cs := fake.NewSimpleClientset()
	for _, p := range objs {
		if _, err := cs.CoreV1().Pods(p.Namespace).Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
			t.Fatalf("create fake pod: %v", err)
		}
	}

	K8s.SetDefaultClusterForTest("TST-1")
	dumpSvc := &OOMDumpService{
		records:     make(map[string]*model.DumpRecord),
		cancels:     make(map[string]context.CancelFunc),
		k8sClientFn: func(string) (kubernetes.Interface, error) { return cs, nil },
	}
	OOMDump = dumpSvc

	autoSvc := &LogOOMAutoDumpService{
		deduplicator: NewDumpDeduplicator(24*time.Hour, ""),
		config: &config.LogOOMAutoDumpConfig{
			Enabled:     true,
			TriggerMode: config.OOMTriggerModeHybrid,
			AutoTrigger: config.AutoTriggerConfig{DefaultCluster: "TST-1"},
		},
		pendingRestarts: map[string]*OOMLogEntry{},
		hookSeen:        map[string]time.Time{},
	}
	return dumpSvc, autoSvc, cs
}

func (r *testMemOOMRepo) QuarantineRecords(ctx context.Context, _ []string) ([]store.OOMDumpRecord, error) {
	rows, _, err := r.ListRecords(ctx, store.OOMDumpRecordFilter{})
	return rows, err
}
func (r *fakeOOMRepo) QuarantineRecords(ctx context.Context, _ []string) ([]store.OOMDumpRecord, error) {
	rows, _, err := r.ListRecords(ctx, store.OOMDumpRecordFilter{})
	return rows, err
}
func (r *paginatedOOMRepo) QuarantineRecords(ctx context.Context, _ []string) ([]store.OOMDumpRecord, error) {
	var rows []store.OOMDumpRecord
	for _, row := range r.ordered {
		rows = append(rows, *row)
	}
	return rows, nil
}
func quarantinePod(ctx context.Context, client kubernetes.Interface, p *corev1.Pod) (bool, error) {
	return claimQuarantine(ctx, client, p, "fixture")
}
func cleanupQuarantinedPods(client kubernetes.Interface, namespaces []string) {
	cleanupQuarantinedPodsWithContext(context.Background(), client, namespaces)
}
func cleanupQuarantinedPodsWithContext(ctx context.Context, client kubernetes.Interface, namespaces []string) {
	s := &LogOOMAutoDumpService{}
	s.sweepQuarantine(ctx, client, namespaces, "TST-1", time.Now())
}
