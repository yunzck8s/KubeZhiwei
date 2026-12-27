package service

import (
	"testing"

	"k8s.io/client-go/kubernetes"
)

// 平台只服务单集群，但外部调用方（external-auto-deployment）仍会带 cluster 字段。
// Normalize 必须把任意取值（含空串、未知名）归一到已注册的集群键，
// 否则 informer 快路径会因 IsSynced(未知名)==false 静默退化成全量 apiserver List。
func TestNormalizeCollapsesAnyClusterName(t *testing.T) {
	saved := K8s
	t.Cleanup(func() { K8s = saved })

	K8s = k8s{
		ClientMap:      map[string]*kubernetes.Clientset{"TST-1": {}},
		defaultCluster: "TST-1",
	}

	for _, in := range []string{"", "TST-1", "PROD-2", "  ", "不存在的集群"} {
		if got := K8s.Normalize(in); got != "TST-1" {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, "TST-1")
		}
	}
}

// 多集群配置下 Normalize 不得吞掉精确命中的集群名（该分支目前无部署在用，但语义要正确）
func TestNormalizeKeepsExactMatch(t *testing.T) {
	saved := K8s
	t.Cleanup(func() { K8s = saved })

	K8s = k8s{
		ClientMap:      map[string]*kubernetes.Clientset{"a": {}, "b": {}},
		defaultCluster: "a",
	}

	if got := K8s.Normalize("b"); got != "b" {
		t.Errorf("Normalize(\"b\") = %q, want \"b\"", got)
	}
	if got := K8s.Normalize("c"); got != "a" {
		t.Errorf("Normalize(\"c\") = %q, want default \"a\"", got)
	}
}

// 尚无集群注册时原样返回：绝不把具体取值抹成空串，
// 否则依赖 Normalize 的过滤器（如巡检 finding 的 ?cluster=）会被静默放宽成「不过滤」
func TestNormalizeWithNoClusters(t *testing.T) {
	saved := K8s
	t.Cleanup(func() { K8s = saved })

	K8s = k8s{ClientMap: map[string]*kubernetes.Clientset{}}
	for _, in := range []string{"", "anything"} {
		if got := K8s.Normalize(in); got != in {
			t.Errorf("Normalize(%q) on empty registry = %q, want %q", in, got, in)
		}
	}
}
