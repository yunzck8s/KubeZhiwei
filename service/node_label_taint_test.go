package service

import (
	"errors"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestNodeLabelClassificationAndUpdate(t *testing.T) {
	// 1. 校验 IsProtectedSystemLabelKey 分类
	if !IsProtectedSystemLabelKey("kubernetes.io/hostname") {
		t.Fatal("expected kubernetes.io/hostname to be protected")
	}
	if !IsProtectedSystemLabelKey("beta.kubernetes.io/arch") {
		t.Fatal("expected beta.kubernetes.io/arch to be protected")
	}
	if !IsProtectedSystemLabelKey("topology.k8s.io/zone") {
		t.Fatal("expected topology.k8s.io/zone to be protected")
	}
	if IsProtectedSystemLabelKey("node-role.kubernetes.io/worker") {
		t.Fatal("expected node-role.kubernetes.io/worker to be editable")
	}
	if IsProtectedSystemLabelKey("kubernetes.io/role") {
		t.Fatal("expected kubernetes.io/role to be editable")
	}
	if IsProtectedSystemLabelKey("env") || IsProtectedSystemLabelKey("company.com/tier") {
		t.Fatal("expected custom labels to be editable")
	}

	// 2. 自定义标签与 node-role.kubernetes.io/worker 新增/修改/删除成功，且底层系统标签在客户端漏传时自动保留
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "worker-1",
			Labels: map[string]string{
				"kubernetes.io/hostname":         "worker-1",
				"beta.kubernetes.io/arch":        "amd64",
				"node-role.kubernetes.io/master": "",
				"old-custom":                     "1",
			},
		},
	}
	client := fake.NewSimpleClientset(node)

	updated, err := UpdateNodeLabels(client, "worker-1", map[string]string{
		"node-role.kubernetes.io/worker": "",
		"env":                            "prod",
		"workload-type":                  "gpu",
	})
	if err != nil {
		t.Fatalf("unexpected error updating labels: %v", err)
	}
	if updated["kubernetes.io/hostname"] != "worker-1" || updated["beta.kubernetes.io/arch"] != "amd64" {
		t.Fatalf("expected system labels to be preserved, got %v", updated)
	}
	if _, ok := updated["node-role.kubernetes.io/worker"]; !ok {
		t.Fatalf("expected node-role.kubernetes.io/worker to be added, got %v", updated)
	}
	if _, ok := updated["node-role.kubernetes.io/master"]; ok {
		t.Fatalf("expected removed role label master to be deleted, got %v", updated)
	}
	if _, ok := updated["old-custom"]; ok {
		t.Fatalf("expected old-custom to be removed, got %v", updated)
	}
	if updated["env"] != "prod" || updated["workload-type"] != "gpu" {
		t.Fatalf("expected custom labels to be updated, got %v", updated)
	}

	// 3. 试图篡改已有 kubernetes.io/hostname 值或新增 kubernetes.io/custom 时返回 *NodeValidationError
	var valErr *NodeValidationError
	_, err = UpdateNodeLabels(client, "worker-1", map[string]string{
		"kubernetes.io/hostname": "hacked-host",
		"env":                    "prod",
	})
	if !errors.As(err, &valErr) {
		t.Fatalf("expected *NodeValidationError when modifying system label, got %v", err)
	}

	_, err = UpdateNodeLabels(client, "worker-1", map[string]string{
		"kubernetes.io/custom": "val",
	})
	if !errors.As(err, &valErr) {
		t.Fatalf("expected *NodeValidationError when adding new system prefix label, got %v", err)
	}

	// 4. 非法标签 key 或非法/超长 value 返回 *NodeValidationError
	_, err = UpdateNodeLabels(client, "worker-1", map[string]string{
		"invalid key!": "val",
	})
	if !errors.As(err, &valErr) {
		t.Fatalf("expected *NodeValidationError on invalid label key, got %v", err)
	}

	_, err = UpdateNodeLabels(client, "worker-1", map[string]string{
		"env": strings.Repeat("a", 64),
	})
	if !errors.As(err, &valErr) {
		t.Fatalf("expected *NodeValidationError on overlong label value, got %v", err)
	}

	// 5. 节点不存在时返回 NotFound
	_, err = UpdateNodeLabels(client, "non-existent-node", map[string]string{"env": "dev"})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected NotFound error for missing node, got %v", err)
	}
}

func TestNodeTaintValidationAndProtectedPreservation(t *testing.T) {
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name: "worker-2",
		},
		Spec: corev1.NodeSpec{
			Taints: []corev1.Taint{
				{Key: RetireTaintKey, Value: "true", Effect: corev1.TaintEffectNoSchedule},
				{Key: "node.kubernetes.io/not-ready", Value: "", Effect: corev1.TaintEffectNoExecute},
				{Key: "old-taint", Value: "1", Effect: corev1.TaintEffectNoSchedule},
			},
		},
	}
	client := fake.NewSimpleClientset(node)

	// 1. 新增 NoSchedule / PreferNoSchedule / NoExecute 成功，且已有受保护污点自动保留
	taints, err := UpdateNodeTaints(client, "worker-2", []NodeTaintInput{
		{Key: "dedicated", Value: "gpu", Effect: "NoSchedule"},
		{Key: "dedicated", Value: "gpu", Effect: "PreferNoSchedule"},
		{Key: "maintenance", Value: "draining", Effect: "NoExecute"},
	})
	if err != nil {
		t.Fatalf("unexpected error updating taints: %v", err)
	}
	if len(taints) != 5 {
		t.Fatalf("expected 2 protected + 3 user taints = 5, got %d (%v)", len(taints), taints)
	}

	hasRetired := false
	hasNotReady := false
	hasNoExecuteMaint := false
	for _, item := range taints {
		if item.Key == RetireTaintKey && item.Value == "true" && item.Effect == corev1.TaintEffectNoSchedule {
			hasRetired = true
		}
		if item.Key == "node.kubernetes.io/not-ready" && item.Effect == corev1.TaintEffectNoExecute {
			hasNotReady = true
		}
		if item.Key == "maintenance" && item.Value == "draining" && item.Effect == corev1.TaintEffectNoExecute {
			hasNoExecuteMaint = true
		}
		if item.Key == "old-taint" {
			t.Fatalf("expected old-taint to be replaced, still present: %v", taints)
		}
	}
	if !hasRetired || !hasNotReady || !hasNoExecuteMaint {
		t.Fatalf("expected protected and new taints to be present, got %v", taints)
	}

	// 2. 非法 Effect 返回 *NodeValidationError
	var valErr *NodeValidationError
	_, err = UpdateNodeTaints(client, "worker-2", []NodeTaintInput{
		{Key: "dedicated", Value: "gpu", Effect: "InvalidEffect"},
	})
	if !errors.As(err, &valErr) {
		t.Fatalf("expected *NodeValidationError for invalid effect, got %v", err)
	}

	// 3. 重复 (key, effect) 返回 *NodeValidationError
	_, err = UpdateNodeTaints(client, "worker-2", []NodeTaintInput{
		{Key: "dedicated", Value: "a", Effect: "NoSchedule"},
		{Key: "dedicated", Value: "b", Effect: "NoSchedule"},
	})
	if !errors.As(err, &valErr) {
		t.Fatalf("expected *NodeValidationError for duplicate key:effect, got %v", err)
	}

	// 4. 试图篡改受保护污点或直接 RemoveNodeTaint 删除受保护污点返回 *NodeValidationError
	_, err = UpdateNodeTaints(client, "worker-2", []NodeTaintInput{
		{Key: RetireTaintKey, Value: "false", Effect: "NoSchedule"},
	})
	if !errors.As(err, &valErr) {
		t.Fatalf("expected *NodeValidationError when tampering with retired taint, got %v", err)
	}

	_, err = RemoveNodeTaint(client, "worker-2", RetireTaintKey, "")
	if !errors.As(err, &valErr) {
		t.Fatalf("expected *NodeValidationError when removing protected taint, got %v", err)
	}

	// 5. RemoveNodeTaint 清空非受保护污点时保留受保护污点
	res, err := RemoveNodeTaint(client, "worker-2", "", "")
	if err != nil {
		t.Fatalf("unexpected error clearing user taints: %v", err)
	}
	if res.Removed != 3 || res.Remaining != 2 {
		t.Fatalf("expected 3 removed and 2 protected remaining, got %+v", res)
	}

	// 6. 节点不存在返回 NotFound
	_, err = UpdateNodeTaints(client, "missing-node", nil)
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected NotFound error for missing node, got %v", err)
	}
}
