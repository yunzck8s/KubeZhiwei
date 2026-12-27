package service

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/model"

	corev1 "k8s.io/api/core/v1"
)

func TestOOMDumpService_UpdateRecordFields(t *testing.T) {
	// 初始化测试服务
	svc := &OOMDumpService{
		records: make(map[string]*model.DumpRecord),
		cancels: make(map[string]context.CancelFunc),
	}

	// 创建测试记录
	record := &model.DumpRecord{
		ID:        "test-id",
		Namespace: "default",
		PodName:   "test-pod",
		Status:    model.DumpStatusDumping,
	}
	svc.records["test-id"] = record

	// 测试更新字段
	svc.updateRecordFields("test-id", func(r *model.DumpRecord) {
		r.FileName = "test.hprof"
		r.FileSize = 1024
	})

	// 验证更新
	if svc.records["test-id"].FileName != "test.hprof" {
		t.Errorf("FileName未正确更新: got %s", svc.records["test-id"].FileName)
	}
	if svc.records["test-id"].FileSize != 1024 {
		t.Errorf("FileSize未正确更新: got %d", svc.records["test-id"].FileSize)
	}
}

func TestOOMDumpService_ConcurrentAccess(t *testing.T) {
	// 初始化测试服务
	svc := &OOMDumpService{
		records: make(map[string]*model.DumpRecord),
		cancels: make(map[string]context.CancelFunc),
	}

	// 创建测试记录
	record := &model.DumpRecord{
		ID:        "test-id",
		Namespace: "default",
		PodName:   "test-pod",
		Status:    model.DumpStatusDumping,
	}
	svc.recordsMu.Lock()
	svc.records["test-id"] = record
	svc.recordsMu.Unlock()

	// 并发测试
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(3)

		// 并发写入
		go func(val int64) {
			defer wg.Done()
			svc.updateRecordFields("test-id", func(r *model.DumpRecord) {
				r.FileSize = val
			})
		}(int64(i))

		// 并发读取
		go func() {
			defer wg.Done()
			_ = svc.GetRecord("test-id")
		}()

		// 并发更新状态
		go func() {
			defer wg.Done()
			svc.updateRecordStatusOnly("test-id", model.DumpStatusUploading)
		}()
	}

	wg.Wait()
	// 如果没有数据竞争panic，测试通过
}

func TestOOMDumpService_BuildJmapAndPIDCommandsUnsetJavaEnv(t *testing.T) {
	jmapCmd := buildJmapCommand("/tmp/heapdump_auth_20261102.hprof", "8")
	if len(jmapCmd) != 6 || jmapCmd[0] != "sh" || jmapCmd[1] != "-c" {
		t.Fatalf("buildJmapCommand 格式不符合预期: %v", jmapCmd)
	}
	if !strings.Contains(jmapCmd[2], "unset JAVA_TOOL_OPTIONS JDK_JAVA_OPTIONS _JAVA_OPTIONS") {
		t.Errorf("jmap 命令未剥离 JAVA_TOOL_OPTIONS 等环境变量: %s", jmapCmd[2])
	}
	if jmapCmd[4] != "-dump:format=b,file=/tmp/heapdump_auth_20261102.hprof" || jmapCmd[5] != "8" {
		t.Errorf("jmap 参数传递错误: %v", jmapCmd)
	}

	probes := javaPIDProbeCommands()
	if len(probes) < 3 {
		t.Fatalf("期望至少 3 条探测命令, got %d", len(probes))
	}
	// 首条必须为 pgrep -x java（精确匹配进程名，不能用 -f）
	if len(probes[0]) != 3 || probes[0][0] != "pgrep" || probes[0][1] != "-x" || probes[0][2] != "java" {
		t.Errorf("首条 PID 探测必须为 pgrep -x java, got %v", probes[0])
	}
	// jps 兜底必须同样剥离 JAVA_TOOL_OPTIONS 并排除 Jps 自身
	if !strings.Contains(probes[1][2], "unset JAVA_TOOL_OPTIONS JDK_JAVA_OPTIONS _JAVA_OPTIONS") || !strings.Contains(probes[1][2], "sun.tools.jps.Jps") {
		t.Errorf("jps 探测未剥离环境变量或未过滤自身: %v", probes[1])
	}
}

func TestSelectBusinessContainerName_SkipsSidecarFirstPod(t *testing.T) {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "otc-container"},
				{Name: "app-frame-auth"},
			},
		},
	}
	if got := selectBusinessContainerName(pod, ""); got != "app-frame-auth" {
		t.Errorf("空容器名时应自动跳过 otc-container 选中业务容器, got %q", got)
	}
	if got := selectBusinessContainerName(pod, "otc-container"); got != "app-frame-auth" {
		t.Errorf("传入边车名时应自动矫正为业务容器, got %q", got)
	}
	if got := selectBusinessContainerName(pod, "app-frame-auth"); got != "app-frame-auth" {
		t.Errorf("显式传入业务容器名应原样保留, got %q", got)
	}
}

