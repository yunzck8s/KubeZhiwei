package service

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestApmPartialPodMemoryLimits(t *testing.T) {
	const mib = 1024 * 1024
	always := corev1.ContainerRestartPolicyAlways
	proxy := corev1.Container{Name: "proxy", RestartPolicy: &always}
	proxy.Resources.Limits = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")}
	pod := &corev1.Pod{Spec: corev1.PodSpec{
		Containers:     []corev1.Container{{Name: "exporter"}},
		InitContainers: []corev1.Container{{Name: "init"}, proxy},
	}}
	for _, tt := range []struct {
		name       string
		cadvisor   bool
		proxyUsage float64
		wantStatus string
		wantLabel  string
	}{
		{"node-agent", false, 20, "ok", "proxy 31%"},
		{"cadvisor", true, 20, "ok", "proxy 31%"},
		{"node-agent-high", false, 60, "critical", "proxy 94%"},
		{"cadvisor-high", true, 60, "critical", "proxy 94%"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			inst := &ApmInstanceSnapshot{PodName: "p", Containers: []string{"exporter", "proxy"}, Ready: true}
			inst.setPodMemoryLimits(PodRuntimeContainerSpecs(pod))
			app := &ApmAppSnapshot{ID: "a", Namespace: "vmks", Instances: []*ApmInstanceSnapshot{inst}}
			w := &ApmWorld{Apps: map[string]*ApmAppSnapshot{"a": app}, ContainerToApp: map[string]string{}}
			pk := apmPodKey{ns: "vmks", pod: "p"}
			sample := func(name string, n float64) PromVectorSample {
				return PromVectorSample{Metric: map[string]string{
					"container_id": "/k8s/vmks/p/uid/" + name, "namespace": "vmks", "pod": "p", "container": name,
				}, Value: n * mib}
			}
			batches := &apmRawPromBatches{memLimit: []PromVectorSample{sample("proxy", 64)}}
			usage := []PromVectorSample{sample("exporter", 54), sample("proxy", tt.proxyUsage)}
			if tt.cadvisor {
				batches.cadvisorMem = usage
			} else {
				batches.memRSS = usage
			}
			builder := &ApmWorldBuilder{}
			builder.applyPromMetricsToWorld(w, batches, nil, map[apmPodKey]*ApmInstanceSnapshot{pk: inst}, map[apmPodKey]*ApmAppSnapshot{pk: app}, nil, nil)
			if inst.MemLimitBytes != 0 || inst.MemRSSBytes != (54+tt.proxyUsage)*mib {
				t.Fatalf("partial limit used as pod limit or total RSS lost: %+v", inst)
			}
			cell := buildApplicationMatrixItem(w, app, nil, nil).Metrics.Memory
			if cell.Status != tt.wantStatus || !strings.Contains(cell.Value, tt.wantLabel) {
				t.Fatalf("memory cell = %+v", cell)
			}
			reports := buildSevenDiagnosticReports(w, app, nil, nil, nil, appDetailRangeCharts{})
			if r := reports[3]; r.Name != "Memory" || r.Status != tt.wantStatus || !strings.Contains(r.Checks[0].Message, tt.wantLabel) {
				t.Fatalf("memory report = %+v", r)
			}
		})
	}
}

func TestApmMemoryPodAndFallbackLimits(t *testing.T) {
	const mib = 1024 * 1024
	c := corev1.Container{Name: "main"}
	c.Resources.Limits = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("64Mi")}
	side := c
	side.Name = "side"
	inst := &ApmInstanceSnapshot{PodName: "p", Containers: []string{"main", "side"}}
	inst.setPodMemoryLimits([]corev1.Container{c, side})
	inst.addMemoryUsage("main", 60*mib)
	inst.addMemoryUsage("side", 60*mib)
	if inst.MemLimitBytes != 128*mib || inst.memoryPeak().pct != 93.75 {
		t.Fatalf("complete pod limits lost: %+v", inst)
	}
	for _, inst := range []*ApmInstanceSnapshot{{PodName: "p", Containers: []string{"main"}}, {Name: "docker"}} {
		inst.applyMemoryLimitFallback(64 * mib)
		if inst.MemLimitBytes != 64*mib {
			t.Fatalf("single container fallback lost: %+v", inst)
		}
	}
}
