package service

import (
	"net/url"
	"testing"
)

// 构造一份必填参数齐全的 query
func baseLogStreamQuery() url.Values {
	return url.Values{
		"cluster":        {"TST-1"},
		"namespace":      {"default"},
		"pod_name":       {"nginx-abc"},
		"container_name": {"nginx"},
	}
}

// 必填参数 namespace/pod_name/container_name 缺任何一个都应报错
func TestParseLogStreamParams_RequiredMissing(t *testing.T) {
	for _, key := range []string{"namespace", "pod_name", "container_name"} {
		q := baseLogStreamQuery()
		q.Del(key)
		if _, err := ParseLogStreamParams(q); err == nil {
			t.Errorf("缺少必填参数 %s 时应返回错误", key)
		}
	}
	//空串同样视为缺失
	q := baseLogStreamQuery()
	q.Set("pod_name", "")
	if _, err := ParseLogStreamParams(q); err == nil {
		t.Error("pod_name 为空串时应返回错误")
	}
}

// cluster 可省略：前端不携带 cluster，由 K8s.GetClient 归一到已注册集群
func TestParseLogStreamParams_ClusterOptional(t *testing.T) {
	q := baseLogStreamQuery()
	q.Del("cluster")
	if _, err := ParseLogStreamParams(q); err != nil {
		t.Fatalf("缺少 cluster 不应报错: %v", err)
	}
}

// 默认值：tail_lines=200，follow=true，previous=false
func TestParseLogStreamParams_Defaults(t *testing.T) {
	p, err := ParseLogStreamParams(baseLogStreamQuery())
	if err != nil {
		t.Fatalf("ParseLogStreamParams 出错: %v", err)
	}
	if p.TailLines != DefaultLogStreamTailLines {
		t.Errorf("TailLines = %d, 期望默认值 %d", p.TailLines, DefaultLogStreamTailLines)
	}
	if !p.Follow {
		t.Error("Follow 缺省应为 true")
	}
	if p.Previous {
		t.Error("Previous 缺省应为 false")
	}
	if p.Cluster != "TST-1" || p.Namespace != "default" || p.PodName != "nginx-abc" || p.ContainerName != "nginx" {
		t.Errorf("基本字段解析错误: %+v", p)
	}
}

// tail_lines 边界：正常值、上限截断、非法值
func TestParseLogStreamParams_TailLines(t *testing.T) {
	cases := []struct {
		raw     string
		want    int64
		wantErr bool
	}{
		{"100", 100, false},
		{"1", 1, false},
		{"5000", 5000, false},
		{"99999", MaxLogStreamTailLines, false}, //超过上限截断
		{"0", 0, true},
		{"-5", 0, true},
		{"abc", 0, true},
		{"10.5", 0, true},
	}
	for _, c := range cases {
		q := baseLogStreamQuery()
		q.Set("tail_lines", c.raw)
		p, err := ParseLogStreamParams(q)
		if c.wantErr {
			if err == nil {
				t.Errorf("tail_lines=%q 应返回错误", c.raw)
			}
			continue
		}
		if err != nil {
			t.Errorf("tail_lines=%q 不应报错: %v", c.raw, err)
			continue
		}
		if p.TailLines != c.want {
			t.Errorf("tail_lines=%q 解析为 %d, 期望 %d", c.raw, p.TailLines, c.want)
		}
	}
}

// previous 仅 "true" 为真，其余值（含 "TRUE"/"1"）一律 false
func TestParseLogStreamParams_PreviousParsing(t *testing.T) {
	cases := map[string]bool{
		"true": true,
		"TRUE": false,
		"1":    false,
		"yes":  false,
		"":     false,
	}
	for raw, want := range cases {
		q := baseLogStreamQuery()
		q.Set("previous", raw)
		p, err := ParseLogStreamParams(q)
		if err != nil {
			t.Fatalf("ParseLogStreamParams 出错: %v", err)
		}
		if p.Previous != want {
			t.Errorf("previous=%q 解析为 %v, 期望 %v", raw, p.Previous, want)
		}
	}
}

// follow 仅 "false" 为假，其余值（含 "0"/缺省）一律 true
func TestParseLogStreamParams_FollowParsing(t *testing.T) {
	cases := map[string]bool{
		"false": false,
		"0":     true,
		"true":  true,
		"":      true,
	}
	for raw, want := range cases {
		q := baseLogStreamQuery()
		q.Set("follow", raw)
		p, err := ParseLogStreamParams(q)
		if err != nil {
			t.Fatalf("ParseLogStreamParams 出错: %v", err)
		}
		if p.Follow != want {
			t.Errorf("follow=%q 解析为 %v, 期望 %v", raw, p.Follow, want)
		}
	}
}

// previous=true 时强制 follow=false（k8s 不允许 previous+follow 持续跟踪），
// 即使显式传 follow=true 也不例外
func TestParseLogStreamParams_PreviousForcesFollowOff(t *testing.T) {
	for _, followRaw := range []string{"", "true", "false"} {
		q := baseLogStreamQuery()
		q.Set("previous", "true")
		q.Set("follow", followRaw)
		p, err := ParseLogStreamParams(q)
		if err != nil {
			t.Fatalf("ParseLogStreamParams 出错: %v", err)
		}
		if !p.Previous {
			t.Errorf("follow=%q 时 Previous 应为 true", followRaw)
		}
		if p.Follow {
			t.Errorf("previous=true 且 follow=%q 时 Follow 应被强制为 false", followRaw)
		}
	}
}

// /api/k8s/pod/log 增强参数：不带参时行为与旧版一致（previous=false, tail=5000）
func TestParsePodLogOptions(t *testing.T) {
	//旧版不带参调用
	previous, tailLines, err := ParsePodLogOptions("", "")
	if err != nil {
		t.Fatalf("ParsePodLogOptions 出错: %v", err)
	}
	if previous {
		t.Error("previous 缺省应为 false")
	}
	if tailLines != 5000 {
		t.Errorf("tailLines 缺省 = %d, 期望沿用旧值 5000", tailLines)
	}

	//previous 仅 "true" 为真
	previous, _, err = ParsePodLogOptions("true", "")
	if err != nil || !previous {
		t.Error("previous=\"true\" 应解析为 true")
	}
	previous, _, err = ParsePodLogOptions("1", "")
	if err != nil || previous {
		t.Error("previous=\"1\" 应解析为 false")
	}

	//tail_lines 正常值与上限截断
	if _, tailLines, err = ParsePodLogOptions("", "100"); err != nil || tailLines != 100 {
		t.Errorf("tail_lines=\"100\" 解析为 %d, err=%v", tailLines, err)
	}
	if _, tailLines, err = ParsePodLogOptions("", "10000"); err != nil || tailLines != 10000 {
		t.Errorf("tail_lines=\"10000\" 解析为 %d, err=%v", tailLines, err)
	}
	if _, tailLines, err = ParsePodLogOptions("", "99999"); err != nil || tailLines != MaxPodLogTailLines {
		t.Errorf("tail_lines=\"99999\" 应截断为 %d, 实际 %d, err=%v", MaxPodLogTailLines, tailLines, err)
	}

	//非法值
	for _, raw := range []string{"0", "-1", "abc"} {
		if _, _, err = ParsePodLogOptions("", raw); err == nil {
			t.Errorf("tail_lines=%q 应返回错误", raw)
		}
	}
}
