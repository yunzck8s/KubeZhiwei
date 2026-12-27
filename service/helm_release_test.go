package service

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func encodeReleasePayload(t *testing.T, payload map[string]interface{}) string {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestDecodeHelmReleaseData(t *testing.T) {
	manifest := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
`
	encoded := encodeReleasePayload(t, map[string]interface{}{
		"name":      "demo",
		"namespace": "default",
		"version":   2,
		"manifest":  manifest,
	})
	got, err := decodeHelmReleaseData(encoded)
	if err != nil {
		t.Fatalf("decodeHelmReleaseData: %v", err)
	}
	if got["name"] != "demo" {
		t.Fatalf("name=%v", got["name"])
	}
	if got["manifest"] != manifest {
		t.Fatalf("manifest mismatch: %v", got["manifest"])
	}
}

func TestControllersFromManifest(t *testing.T) {
	manifest := `
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
---
apiVersion: v1
kind: Service
metadata:
  name: web
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: db
---
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: agent
---
apiVersion: batch/v1
kind: Job
metadata:
  name: migrate
  namespace: other-ns
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
`
	items, err := controllersFromManifest(manifest, "default")
	if err != nil {
		t.Fatalf("controllersFromManifest: %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("want 4 controllers, got %d: %+v", len(items), items)
	}
	// sorted by kind, then namespace, then name: DaemonSet, Deployment, Job, StatefulSet
	if items[0].Kind != "DaemonSet" || items[0].Name != "agent" || items[0].Namespace != "default" {
		t.Fatalf("items[0]=%+v", items[0])
	}
	if items[1].Kind != "Deployment" || items[1].Name != "web" || items[1].APIVersion != "apps/v1" {
		t.Fatalf("items[1]=%+v", items[1])
	}
	// Job's manifest carries its own namespace, so it must not fall back to releaseNamespace.
	if items[2].Kind != "Job" || items[2].Name != "migrate" || items[2].Namespace != "other-ns" {
		t.Fatalf("items[2]=%+v", items[2])
	}
	if items[3].Kind != "StatefulSet" || items[3].Name != "db" || items[3].Namespace != "default" {
		t.Fatalf("items[3]=%+v", items[3])
	}
}

func TestPodStatusString(t *testing.T) {
	running := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	if got := podStatusString(running); got != "Running" {
		t.Fatalf("phase only: %s", got)
	}

	crash := &corev1.Pod{Status: corev1.PodStatus{
		Phase: corev1.PodRunning,
		ContainerStatuses: []corev1.ContainerStatus{{
			Ready: false,
			State: corev1.ContainerState{
				Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
			},
		}},
	}}
	if got := podStatusString(crash); got != "CrashLoopBackOff" {
		t.Fatalf("waiting: %s", got)
	}

	oom := &corev1.Pod{Status: corev1.PodStatus{
		Phase: corev1.PodFailed,
		ContainerStatuses: []corev1.ContainerStatus{{
			Ready: false,
			State: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled"},
			},
		}},
	}}
	if got := podStatusString(oom); got != "OOMKilled" {
		t.Fatalf("terminated: %s", got)
	}
}

func TestFormatRunDuration(t *testing.T) {
	now := time.Date(2026, 7, 15, 12, 0, 0, 0, time.UTC)
	from := now.Add(-(12*24*time.Hour + 5*time.Hour + 42*time.Minute + 19*time.Second))
	got := formatRunDuration(from, now)
	if got != "12d5h42m19s" {
		t.Fatalf("got %q", got)
	}
	if formatRunDuration(time.Time{}, now) != "" {
		t.Fatal("zero from should be empty")
	}
	if formatRunDuration(now, now) != "0s" {
		t.Fatalf("zero duration: %s", formatRunDuration(now, now))
	}
}

func TestListReleaseControllers(t *testing.T) {
	manifest := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
`
	encoded := encodeReleasePayload(t, map[string]interface{}{
		"name":      "demo",
		"namespace": "default",
		"version":   float64(2),
		"manifest":  manifest,
	})
	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "sh.helm.release.v1.demo.v2",
			Namespace: "default",
			Labels: map[string]string{
				"owner":   "helm",
				"name":    "demo",
				"status":  "deployed",
				"version": "2",
			},
		},
		Type: "helm.sh/release.v1",
		Data: map[string][]byte{"release": []byte(encoded)},
	})

	resp, err := Helm.ListReleaseControllers(client, "default", "demo")
	if err != nil {
		t.Fatalf("ListReleaseControllers: %v", err)
	}
	if resp.Release != "demo" || resp.Namespace != "default" || resp.Revision != 2 {
		t.Fatalf("meta: %+v", resp)
	}
	if resp.Total != 1 || len(resp.Items) != 1 {
		t.Fatalf("items: %+v", resp.Items)
	}
	if resp.Items[0].Kind != "Deployment" || resp.Items[0].Name != "web" || resp.Items[0].Namespace != "default" {
		t.Fatalf("item: %+v", resp.Items[0])
	}
	// No live Deployment "web" registered in the fake clientset, so the cross-check must
	// report Exists=false rather than error.
	if resp.Items[0].Live.Exists {
		t.Fatalf("live: %+v", resp.Items[0].Live)
	}
}

func TestListReleaseControllers_LiveStatusCrossCheck(t *testing.T) {
	manifest := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
`
	encoded := encodeReleasePayload(t, map[string]interface{}{
		"name": "demo", "namespace": "default", "version": float64(1), "manifest": manifest,
	})
	replicas := int32(3)
	client := fake.NewSimpleClientset(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name: "sh.helm.release.v1.demo.v1", Namespace: "default",
				Labels: map[string]string{"owner": "helm", "name": "demo", "status": "deployed", "version": "1"},
			},
			Data: map[string][]byte{"release": []byte(encoded)},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"},
			Spec: appsv1.DeploymentSpec{
				Replicas: &replicas,
				Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Image: "nginx:1.25"}},
				}},
			},
			Status: appsv1.DeploymentStatus{ReadyReplicas: 2},
		},
	)

	resp, err := Helm.ListReleaseControllers(client, "default", "demo")
	if err != nil {
		t.Fatalf("ListReleaseControllers: %v", err)
	}
	live := resp.Items[0].Live
	if !live.Exists || live.Replicas != 3 || live.ReadyReplicas != 2 || live.Image != "nginx:1.25" {
		t.Fatalf("live: %+v", live)
	}
}

func TestListReleaseControllers_FallsBackWhenNotDeployed(t *testing.T) {
	manifest := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
`
	encoded := encodeReleasePayload(t, map[string]interface{}{
		"name": "demo", "namespace": "default", "version": float64(1), "manifest": manifest,
	})
	client := fake.NewSimpleClientset(&corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "sh.helm.release.v1.demo.v1",
			Namespace: "default",
			Labels: map[string]string{
				"owner":   "helm",
				"name":    "demo",
				"status":  "superseded",
				"version": "1",
			},
		},
		Data: map[string][]byte{"release": []byte(encoded)},
	})
	resp, err := Helm.ListReleaseControllers(client, "default", "demo")
	if err != nil {
		t.Fatalf("ListReleaseControllers: %v", err)
	}
	if resp.Revision != 1 {
		t.Fatalf("want fallback to revision 1, got: %+v", resp)
	}
}

func TestListReleaseControllers_NotFound(t *testing.T) {
	client := fake.NewSimpleClientset()
	_, err := Helm.ListReleaseControllers(client, "default", "demo")
	if !errors.Is(err, ErrHelmReleaseNotFound) {
		t.Fatalf("want ErrHelmReleaseNotFound, got %v", err)
	}
}

func TestListWorkloadPods(t *testing.T) {
	client := fake.NewSimpleClientset(
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default"},
			Spec: appsv1.DeploymentSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "web-b",
				Namespace: "default",
				Labels:    map[string]string{"app": "web"},
			},
			Spec:   corev1.PodSpec{NodeName: "n1"},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.0.0.2"},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "web-a",
				Namespace: "default",
				Labels:    map[string]string{"app": "web"},
			},
			Spec:   corev1.PodSpec{NodeName: "n1"},
			Status: corev1.PodStatus{Phase: corev1.PodRunning, PodIP: "10.0.0.1"},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "other",
				Namespace: "default",
				Labels:    map[string]string{"app": "other"},
			},
		},
	)

	resp, err := Helm.ListWorkloadPods(client, "default", "Deployment", "web")
	if err != nil {
		t.Fatalf("ListWorkloadPods: %v", err)
	}
	if resp.Total != 2 {
		t.Fatalf("total=%d items=%+v", resp.Total, resp.Items)
	}
	if resp.Items[0].Name != "web-a" || resp.Items[1].Name != "web-b" {
		t.Fatalf("sort: %+v", resp.Items)
	}
}

func TestListWorkloadPods_NotFound(t *testing.T) {
	client := fake.NewSimpleClientset()
	_, err := Helm.ListWorkloadPods(client, "default", "Deployment", "missing")
	if !errors.Is(err, ErrWorkloadNotFound) {
		t.Fatalf("want ErrWorkloadNotFound, got %v", err)
	}
}

func TestListWorkloadPods_Job(t *testing.T) {
	client := fake.NewSimpleClientset(
		&batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{Name: "migrate", Namespace: "default"},
			Spec: batchv1.JobSpec{
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"job-name": "migrate"}},
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: "migrate-x1", Namespace: "default",
				Labels: map[string]string{"job-name": "migrate"},
			},
			Status: corev1.PodStatus{Phase: corev1.PodSucceeded},
		},
	)
	resp, err := Helm.ListWorkloadPods(client, "default", "Job", "migrate")
	if err != nil {
		t.Fatalf("ListWorkloadPods: %v", err)
	}
	if resp.Total != 1 || resp.Items[0].Name != "migrate-x1" {
		t.Fatalf("items: %+v", resp.Items)
	}
}

func TestHelmReleases_ListDetailRollbackUninstall(t *testing.T) {
	manifestV1 := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: redis-master
`
	manifestV2 := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: redis-master
`
	secV1 := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "sh.helm.release.v1.redis.v1",
			Namespace: "middle",
			Labels: map[string]string{
				"owner":   "helm",
				"name":    "redis",
				"status":  "superseded",
				"version": "1",
			},
		},
		Type: "helm.sh/release.v1",
		Data: map[string][]byte{
			"release": []byte(encodeReleasePayload(t, map[string]interface{}{
				"name":      "redis",
				"namespace": "middle",
				"version":   float64(1),
				"info": map[string]interface{}{
					"status":        "superseded",
					"last_deployed": "2026-07-01T10:00:00Z",
					"description":   "Install complete",
				},
				"chart": map[string]interface{}{
					"metadata": map[string]interface{}{
						"name":       "redis",
						"version":    "18.0.0",
						"appVersion": "7.2.0",
					},
					"values": map[string]interface{}{"replicaCount": float64(1)},
				},
				"config":   map[string]interface{}{"replicaCount": float64(2)},
				"manifest": manifestV1,
			})),
		},
	}
	secV2 := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "sh.helm.release.v1.redis.v2",
			Namespace: "middle",
			Labels: map[string]string{
				"owner":   "helm",
				"name":    "redis",
				"status":  "deployed",
				"version": "2",
			},
		},
		Type: "helm.sh/release.v1",
		Data: map[string][]byte{
			"release": []byte(encodeReleasePayload(t, map[string]interface{}{
				"name":      "redis",
				"namespace": "middle",
				"version":   float64(2),
				"info": map[string]interface{}{
					"status":        "deployed",
					"last_deployed": "2026-07-02T10:00:00Z",
					"description":   "Upgrade complete",
					"notes":         "Redis cluster ready",
				},
				"chart": map[string]interface{}{
					"metadata": map[string]interface{}{
						"name":       "redis",
						"version":    "18.1.0",
						"appVersion": "7.2.4",
					},
					"values": map[string]interface{}{"replicaCount": float64(1)},
				},
				"config":   map[string]interface{}{"replicaCount": float64(3)},
				"manifest": manifestV2,
			})),
		},
	}

	client := fake.NewSimpleClientset(secV1, secV2)

	// 1. ListReleases 应按 release 聚合且选取 v2 (deployed)
	list, err := Helm.ListReleases(client, "middle", "")
	if err != nil {
		t.Fatalf("ListReleases failed: %v", err)
	}
	if len(list) != 1 || list[0].Name != "redis" || list[0].Revision != 2 || list[0].ChartVersion != "18.1.0" {
		t.Fatalf("unexpected ListReleases: %+v", list)
	}

	// 2. GetReleaseDetail 应包含完整 History(2条)、Values、Config 与 Controllers
	detail, err := Helm.GetReleaseDetail(client, "middle", "redis")
	if err != nil {
		t.Fatalf("GetReleaseDetail failed: %v", err)
	}
	if len(detail.History) != 2 || detail.History[0].Revision != 2 || detail.History[1].Revision != 1 {
		t.Errorf("unexpected history: %+v", detail.History)
	}
	if detail.Notes != "Redis cluster ready" || len(detail.Controllers) != 1 {
		t.Errorf("unexpected detail notes/controllers: %+v", detail)
	}

	// 3. 初始化失败时不得仅修改 Secret 状态伪造成功回滚。
	client.ClearActions()
	if err := Helm.RollbackRelease(t.Context(), client, nil, nil, "c1", "middle", "redis", 1, "127.0.0.1"); err == nil || len(client.Actions()) != 0 {
		t.Errorf("missing clients must abort rollback before API calls: err=%v actions=%d", err, len(client.Actions()))
	}
	afterRollback, err := Helm.ListReleases(client, "middle", "")
	if err != nil || len(afterRollback) != 1 || afterRollback[0].Revision != 2 {
		t.Fatalf("expected active revision 2 after failed rollback, got %+v (err=%v)", afterRollback, err)
	}

	// 4. UninstallRelease 应清理全部 Secret
	removed, err := Helm.UninstallRelease(t.Context(), client, nil, nil, "middle", "redis")
	if err != nil || removed < 2 {
		t.Fatalf("UninstallRelease failed: removed=%d err=%v", removed, err)
	}
	afterUninstall, _ := Helm.ListReleases(client, "middle", "")
	if len(afterUninstall) != 0 {
		t.Errorf("expected 0 releases after uninstall, got %+v", afterUninstall)
	}
}
