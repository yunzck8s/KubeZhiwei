package service

import (
	"context"
	"errors"

	"github.com/wonderivan/logger"
	batchv1 "k8s.io/api/batch/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/client-go/kubernetes"
)

// Batch Job/CronJob 写操作与详情服务（只读列表在 controller/batch.go，直接调用 client）
var Batch batch

type batch struct{}

// jobControllerLabels Job 控制器运行时注入到 pod template 的标签，
// 重跑/手动触发新 Job 时必须剔除，否则新 Job 会沿用旧 selector 错配旧 Pod
var jobControllerLabels = []string{
	"controller-uid",
	"job-name",
	"batch.kubernetes.io/controller-uid",
	"batch.kubernetes.io/job-name",
}

// cleanObjectMeta 清理从已有对象拷贝 metadata 时不应带到新对象上的运行时字段
func cleanObjectMeta(meta *metav1.ObjectMeta) {
	meta.UID = ""
	meta.ResourceVersion = ""
	meta.Generation = 0
	meta.SelfLink = ""
	meta.CreationTimestamp = metav1.Time{}
	meta.DeletionTimestamp = nil
	meta.DeletionGracePeriodSeconds = nil
	meta.OwnerReferences = nil
	meta.Finalizers = nil
	meta.ManagedFields = nil
}

// stripControllerLabels 剔除控制器注入标签，返回清理后的 map（可能为 nil）
func stripControllerLabels(labels map[string]string) map[string]string {
	for _, k := range jobControllerLabels {
		delete(labels, k)
	}
	if len(labels) == 0 {
		return nil
	}
	return labels
}

// TriggerJob 手动触发：cronjob_name 分支从 CronJob 的 JobTemplate 造新 Job，
// job_name 分支从已有 Job 重跑。两者必须且只能提供一个。
func (b *batch) TriggerJob(client kubernetes.Interface, namespace, jobName, cronjobName string) (*batchv1.Job, error) {
	if (jobName == "") == (cronjobName == "") {
		return nil, errors.New("job_name 与 cronjob_name 必须且只能提供一个")
	}
	if cronjobName != "" {
		return b.triggerFromCronJob(client, namespace, cronjobName)
	}
	return b.rerunJob(client, namespace, jobName)
}

// TriggerCronJob 手动触发 CronJob，与 TriggerJob 的 cronjob 分支复用同一逻辑
func (b *batch) TriggerCronJob(client kubernetes.Interface, namespace, cronjobName string) (*batchv1.Job, error) {
	if cronjobName == "" {
		return nil, errors.New("cronjob_name 不能为空")
	}
	return b.triggerFromCronJob(client, namespace, cronjobName)
}

// triggerFromCronJob 从 CronJob 的 JobTemplate 造一个手动 Job：
// 名称 <cronjob名>-manual-<5位随机后缀>，labels/annotations 继承 JobTemplate，spec 原样拷贝
func (b *batch) triggerFromCronJob(client kubernetes.Interface, namespace, cronjobName string) (*batchv1.Job, error) {
	cj, err := client.BatchV1().CronJobs(namespace).Get(context.TODO(), cronjobName, metav1.GetOptions{})
	if err != nil {
		logger.Error(errors.New("获取CronJob失败, " + err.Error()))
		return nil, errors.New("获取CronJob失败, " + err.Error())
	}
	meta := *cj.Spec.JobTemplate.ObjectMeta.DeepCopy()
	cleanObjectMeta(&meta)
	meta.Name = cronjobName + "-manual-" + rand.String(5)
	meta.Namespace = namespace
	job := &batchv1.Job{
		ObjectMeta: meta,
		Spec:       *cj.Spec.JobTemplate.Spec.DeepCopy(),
	}
	created, err := client.BatchV1().Jobs(namespace).Create(context.TODO(), job, metav1.CreateOptions{})
	if err != nil {
		logger.Error(errors.New("触发CronJob创建Job失败, " + err.Error()))
		return nil, errors.New("触发CronJob创建Job失败, " + err.Error())
	}
	return created, nil
}

// rerunJob 从已有 Job 重跑：名称 <job名>-rerun-<5位随机后缀>，
// 清空 spec.selector 并剔除 pod template 中控制器注入标签（否则沿用旧 controller-uid 会错配/adopt 旧 Pod）
func (b *batch) rerunJob(client kubernetes.Interface, namespace, jobName string) (*batchv1.Job, error) {
	src, err := client.BatchV1().Jobs(namespace).Get(context.TODO(), jobName, metav1.GetOptions{})
	if err != nil {
		logger.Error(errors.New("获取Job失败, " + err.Error()))
		return nil, errors.New("获取Job失败, " + err.Error())
	}
	meta := *src.ObjectMeta.DeepCopy()
	cleanObjectMeta(&meta)
	meta.Name = jobName + "-rerun-" + rand.String(5)
	meta.Namespace = namespace
	spec := *src.Spec.DeepCopy()
	spec.Selector = nil
	spec.Template.Labels = stripControllerLabels(spec.Template.Labels)
	job := &batchv1.Job{
		ObjectMeta: meta,
		Spec:       spec,
	}
	created, err := client.BatchV1().Jobs(namespace).Create(context.TODO(), job, metav1.CreateOptions{})
	if err != nil {
		logger.Error(errors.New("重跑Job失败, " + err.Error()))
		return nil, errors.New("重跑Job失败, " + err.Error())
	}
	return created, nil
}

// GetJobDetail 获取 Job 详情，返回原始 batch/v1 Job 对象
func (b *batch) GetJobDetail(client kubernetes.Interface, namespace, jobName string) (*batchv1.Job, error) {
	job, err := client.BatchV1().Jobs(namespace).Get(context.TODO(), jobName, metav1.GetOptions{})
	if err != nil {
		logger.Error(errors.New("获取Job详情失败, " + err.Error()))
		return nil, errors.New("获取Job详情失败, " + err.Error())
	}
	return job, nil
}

// DeleteJob 删除 Job，级联后台删除其 Pod
func (b *batch) DeleteJob(client kubernetes.Interface, namespace, jobName string) error {
	policy := metav1.DeletePropagationBackground
	if err := client.BatchV1().Jobs(namespace).Delete(context.TODO(), jobName, metav1.DeleteOptions{PropagationPolicy: &policy}); err != nil {
		logger.Error(errors.New("删除Job失败, " + err.Error()))
		return errors.New("删除Job失败, " + err.Error())
	}
	return nil
}

// SuspendCronJob 暂停/恢复 CronJob：Get 后改 Spec.Suspend 直接 Update
func (b *batch) SuspendCronJob(client kubernetes.Interface, namespace, cronjobName string, suspend bool) error {
	cj, err := client.BatchV1().CronJobs(namespace).Get(context.TODO(), cronjobName, metav1.GetOptions{})
	if err != nil {
		logger.Error(errors.New("获取CronJob失败, " + err.Error()))
		return errors.New("获取CronJob失败, " + err.Error())
	}
	cj.Spec.Suspend = &suspend
	if _, err := client.BatchV1().CronJobs(namespace).Update(context.TODO(), cj, metav1.UpdateOptions{}); err != nil {
		logger.Error(errors.New("更新CronJob挂起状态失败, " + err.Error()))
		return errors.New("更新CronJob挂起状态失败, " + err.Error())
	}
	return nil
}

// DeleteCronJob 删除 CronJob
func (b *batch) DeleteCronJob(client kubernetes.Interface, namespace, cronjobName string) error {
	policy := metav1.DeletePropagationBackground
	if err := client.BatchV1().CronJobs(namespace).Delete(context.TODO(), cronjobName, metav1.DeleteOptions{PropagationPolicy: &policy}); err != nil {
		logger.Error(errors.New("删除CronJob失败, " + err.Error()))
		return errors.New("删除CronJob失败, " + err.Error())
	}
	return nil
}
