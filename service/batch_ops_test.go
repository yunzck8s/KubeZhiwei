package service

import (
	"context"
	"strings"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// newTestCronJob 构造带标签/注解的测试 CronJob
func newTestCronJob() *batchv1.CronJob {
	return &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "ops"},
		Spec: batchv1.CronJobSpec{
			JobTemplate: batchv1.JobTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      map[string]string{"app": "backup", "team": "infra"},
					Annotations: map[string]string{"note": "nightly"},
				},
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "backup"}},
						Spec: corev1.PodSpec{
							RestartPolicy: corev1.RestartPolicyNever,
							Containers:    []corev1.Container{{Name: "c", Image: "busybox"}},
						},
					},
				},
			},
		},
	}
}

// TestTriggerJobFromCronJob 从 CronJob 触发：名称前缀 <cj>-manual-、labels/annotations 继承 JobTemplate、template 原样携带
func TestTriggerJobFromCronJob(t *testing.T) {
	client := fake.NewSimpleClientset(newTestCronJob())

	job, err := Batch.TriggerJob(client, "ops", "", "backup")
	if err != nil {
		t.Fatalf("TriggerJob 失败: %v", err)
	}
	if !strings.HasPrefix(job.Name, "backup-manual-") {
		t.Errorf("名称 = %q, 应有 backup-manual- 前缀", job.Name)
	}
	if len(job.Name) != len("backup-manual-")+5 {
		t.Errorf("名称 = %q, 随机后缀应为5位", job.Name)
	}
	if job.Namespace != "ops" {
		t.Errorf("namespace = %q, want ops", job.Namespace)
	}
	if job.Labels["app"] != "backup" || job.Labels["team"] != "infra" {
		t.Errorf("labels 未继承 JobTemplate: %v", job.Labels)
	}
	if job.Annotations["note"] != "nightly" {
		t.Errorf("annotations 未继承 JobTemplate: %v", job.Annotations)
	}
	if job.Spec.Template.Labels["app"] != "backup" {
		t.Errorf("pod template labels 未携带: %v", job.Spec.Template.Labels)
	}
	if len(job.Spec.Template.Spec.Containers) != 1 || job.Spec.Template.Spec.Containers[0].Image != "busybox" {
		t.Errorf("pod template spec 未携带: %+v", job.Spec.Template.Spec)
	}
	// 确认确实已创建
	if _, err := client.BatchV1().Jobs("ops").Get(context.TODO(), job.Name, metav1.GetOptions{}); err != nil {
		t.Errorf("新 Job 未创建: %v", err)
	}
}

// TestTriggerCronJob 复用 cronjob 分支逻辑，产出同样的 manual Job
func TestTriggerCronJob(t *testing.T) {
	client := fake.NewSimpleClientset(newTestCronJob())

	job, err := Batch.TriggerCronJob(client, "ops", "backup")
	if err != nil {
		t.Fatalf("TriggerCronJob 失败: %v", err)
	}
	if !strings.HasPrefix(job.Name, "backup-manual-") {
		t.Errorf("名称 = %q, 应有 backup-manual- 前缀", job.Name)
	}
}

// TestTriggerJobParamExclusive job_name 与 cronjob_name 二选一校验
func TestTriggerJobParamExclusive(t *testing.T) {
	client := fake.NewSimpleClientset(newTestCronJob())
	if _, err := Batch.TriggerJob(client, "ops", "", ""); err == nil {
		t.Error("两者都为空应报错")
	}
	if _, err := Batch.TriggerJob(client, "ops", "j1", "cj1"); err == nil {
		t.Error("两者都提供应报错")
	}
}

// TestRerunJob 重跑已有 Job：名称前缀 <job>-rerun-、selector 清空、控制器注入标签剔除、业务标签保留
func TestRerunJob(t *testing.T) {
	src := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "import-data",
			Namespace: "ops",
			Labels:    map[string]string{"app": "import"},
		},
		Spec: batchv1.JobSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"controller-uid": "uid-123"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{
					"app":            "import",
					"controller-uid": "uid-123",
					"job-name":       "import-data",
				}},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Containers:    []corev1.Container{{Name: "c", Image: "importer:v1"}},
				},
			},
		},
	}
	client := fake.NewSimpleClientset(src)

	job, err := Batch.TriggerJob(client, "ops", "import-data", "")
	if err != nil {
		t.Fatalf("重跑Job失败: %v", err)
	}
	if !strings.HasPrefix(job.Name, "import-data-rerun-") {
		t.Errorf("名称 = %q, 应有 import-data-rerun- 前缀", job.Name)
	}
	if job.Spec.Selector != nil {
		t.Errorf("selector 应清空, got %+v", job.Spec.Selector)
	}
	if _, ok := job.Spec.Template.Labels["controller-uid"]; ok {
		t.Errorf("controller-uid 标签应剔除: %v", job.Spec.Template.Labels)
	}
	if _, ok := job.Spec.Template.Labels["job-name"]; ok {
		t.Errorf("job-name 标签应剔除: %v", job.Spec.Template.Labels)
	}
	if job.Spec.Template.Labels["app"] != "import" {
		t.Errorf("业务标签应保留: %v", job.Spec.Template.Labels)
	}
	if job.Labels["app"] != "import" {
		t.Errorf("Job 自身标签应保留: %v", job.Labels)
	}
	if job.Spec.Template.Spec.Containers[0].Image != "importer:v1" {
		t.Errorf("pod template 未携带: %+v", job.Spec.Template.Spec)
	}
}

// TestSuspendCronJob suspend true/false 往返
func TestSuspendCronJob(t *testing.T) {
	client := fake.NewSimpleClientset(newTestCronJob())

	getSuspend := func() bool {
		cj, err := client.BatchV1().CronJobs("ops").Get(context.TODO(), "backup", metav1.GetOptions{})
		if err != nil {
			t.Fatalf("查询CronJob失败: %v", err)
		}
		if cj.Spec.Suspend == nil {
			return false
		}
		return *cj.Spec.Suspend
	}

	if getSuspend() {
		t.Fatal("初始应为未挂起")
	}
	if err := Batch.SuspendCronJob(client, "ops", "backup", true); err != nil {
		t.Fatalf("挂起失败: %v", err)
	}
	if !getSuspend() {
		t.Error("挂起后 Spec.Suspend 应为 true")
	}
	if err := Batch.SuspendCronJob(client, "ops", "backup", false); err != nil {
		t.Fatalf("恢复失败: %v", err)
	}
	if getSuspend() {
		t.Error("恢复后 Spec.Suspend 应为 false")
	}
}

// TestDeleteJob 删除 Job 后查询不到
func TestDeleteJob(t *testing.T) {
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "j1", Namespace: "ops"}}
	client := fake.NewSimpleClientset(job)
	if err := Batch.DeleteJob(client, "ops", "j1"); err != nil {
		t.Fatalf("删除Job失败: %v", err)
	}
	if _, err := client.BatchV1().Jobs("ops").Get(context.TODO(), "j1", metav1.GetOptions{}); err == nil {
		t.Error("删除后仍查询到 Job")
	}
}

// TestDeleteCronJob 删除 CronJob 后查询不到
func TestDeleteCronJob(t *testing.T) {
	client := fake.NewSimpleClientset(newTestCronJob())
	if err := Batch.DeleteCronJob(client, "ops", "backup"); err != nil {
		t.Fatalf("删除CronJob失败: %v", err)
	}
	if _, err := client.BatchV1().CronJobs("ops").Get(context.TODO(), "backup", metav1.GetOptions{}); err == nil {
		t.Error("删除后仍查询到 CronJob")
	}
}
