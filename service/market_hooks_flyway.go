package service

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

var (
	flywayJobPollInterval = 2 * time.Second
	flywayAPIReqTimeout   = 10 * time.Second
	flywayJobMaxWait      = 330 * time.Second
)

const (
	flywayMountPath             = "/pdm_file"
	flywayActiveDeadlineSeconds = int64(300)
	flywayTTLAfterFinished      = int32(300)
	flywayMaxPodLogBytes        = 64 * 1024
	flywayCleanupTimeout        = 10 * time.Second
)

// ExecuteFlywayMigrationJob 在目标集群命名空间执行一次性 Flyway 数据库迁移 Job。
// 通过 ConfigMap + VolumeProjection ConfigMap.Items 还原 SQL 子目录，通过临时 Secret 注入数据库凭据，
// 并在返回前使用独立有界上下文清理临时 Secret 与 ConfigMap。
func ExecuteFlywayMigrationJob(
	ctx context.Context,
	client kubernetes.Interface,
	namespace string,
	taskID string,
	resolvedToolImage string,
	flywayFiles map[string][]byte,
	input MarketFlywayHookInput,
	logFn func(string),
) error {
	if isNilK8sClient(client) {
		return fmt.Errorf("%w: K8s 客户端未初始化", ErrBadRequest)
	}
	ns := strings.TrimSpace(namespace)
	toolImg := strings.TrimSpace(resolvedToolImage)
	dbHost := strings.TrimSpace(input.DBHost)
	dbName := strings.TrimSpace(input.DBName)
	dbUser := strings.TrimSpace(input.DBUser)

	if err := validateFlywayField("namespace", ns, true); err != nil {
		return err
	}
	if err := validateFlywayField("resolved_tool_image", toolImg, true); err != nil {
		return err
	}
	if err := validateFlywayField("db_host", dbHost, true); err != nil {
		return err
	}
	if input.DBPort < 1 || input.DBPort > 65535 {
		return fmt.Errorf("%w: db_port=%d 必须在 [1, 65535] 范围内", ErrBadRequest, input.DBPort)
	}
	if err := validateFlywayField("db_name", dbName, true); err != nil {
		return err
	}
	if err := validateFlywayField("db_user", dbUser, true); err != nil {
		return err
	}
	if strings.ContainsAny(input.DBPassword, "\r\n\x00") {
		return fmt.Errorf("%w: db_password 包含非法控制字符", ErrBadRequest)
	}
	if len(flywayFiles) == 0 {
		return fmt.Errorf("%w: Flyway 迁移文件映射不能为空", ErrBadRequest)
	}

	if ctx == nil {
		ctx = context.Background()
	}
	waitCtx := ctx
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, flywayJobMaxWait)
		defer cancel()
	}

	safeLog := func(format string, args ...interface{}) {
		if logFn != nil {
			logFn(RedactSecretValues(fmt.Sprintf(format, args...), input.DBPassword))
		}
	}

	shortID := sanitizeFlywayTaskID(taskID)
	cmName := "kubea-flyway-" + shortID
	secretName := "kubea-flyway-sec-" + shortID
	jobName := "kubea-flyway-" + shortID
	commonLabels := map[string]string{
		"app.kubernetes.io/managed-by": "kubea",
		"kubea.io/market-hook":         "flyway",
		"kubea.io/task-id":             shortID,
	}

	cmData, cmBinData, items, err := buildFlywayConfigMapPayload(flywayFiles)
	if err != nil {
		return err
	}

	var createdCM, createdSecret bool
	defer func() {
		cleanCtx, cancel := context.WithTimeout(context.Background(), flywayCleanupTimeout)
		defer cancel()
		if createdSecret {
			_ = client.CoreV1().Secrets(ns).Delete(cleanCtx, secretName, metav1.DeleteOptions{})
		}
		if createdCM {
			_ = client.CoreV1().ConfigMaps(ns).Delete(cleanCtx, cmName, metav1.DeleteOptions{})
		}
	}()

	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      cmName,
			Namespace: ns,
			Labels:    commonLabels,
		},
		Data:       cmData,
		BinaryData: cmBinData,
	}
	cmCtx, cmCancel := context.WithTimeout(waitCtx, flywayAPIReqTimeout)
	_, err = client.CoreV1().ConfigMaps(ns).Create(cmCtx, cm, metav1.CreateOptions{})
	cmCancel()
	if err != nil {
		return fmt.Errorf("创建 Flyway 临时 ConfigMap 失败: %s", RedactSecretValues(err.Error(), input.DBPassword))
	}
	createdCM = true

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: ns,
			Labels:    commonLabels,
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"DB_HOST":     []byte(dbHost),
			"DB_PORT":     []byte(strconv.Itoa(input.DBPort)),
			"DB_NAME":     []byte(dbName),
			"DB_USER":     []byte(dbUser),
			"DB_PASSWORD": []byte(input.DBPassword),
		},
	}
	secCtx, secCancel := context.WithTimeout(waitCtx, flywayAPIReqTimeout)
	_, err = client.CoreV1().Secrets(ns).Create(secCtx, secret, metav1.CreateOptions{})
	secCancel()
	if err != nil {
		return fmt.Errorf("创建 Flyway 临时 Secret 失败: %s", RedactSecretValues(err.Error(), input.DBPassword))
	}
	createdSecret = true

	job := buildFlywayBatchJob(ns, jobName, cmName, secretName, toolImg, commonLabels, items)
	jobCtx, jobCancel := context.WithTimeout(waitCtx, flywayAPIReqTimeout)
	_, err = client.BatchV1().Jobs(ns).Create(jobCtx, job, metav1.CreateOptions{})
	jobCancel()
	if err != nil {
		return fmt.Errorf("创建 Flyway 迁移 Job 失败: %s", RedactSecretValues(err.Error(), input.DBPassword))
	}
	safeLog("已创建 Flyway 迁移任务 %s/%s (files=%d, db=%s:%d/%s)", ns, jobName, len(items), dbHost, input.DBPort, dbName)

	return waitForFlywayJob(waitCtx, client, ns, jobName, input.DBPassword, safeLog)
}

func validateFlywayField(field, val string, rejectWhitespace bool) error {
	if val == "" {
		return fmt.Errorf("%w: %s 不能为空", ErrBadRequest, field)
	}
	if rejectWhitespace && strings.ContainsAny(val, " \t\r\n\x00") {
		return fmt.Errorf("%w: %s 包含非法空白或控制字符", ErrBadRequest, field)
	}
	for _, r := range val {
		if unicode.IsControl(r) {
			return fmt.Errorf("%w: %s 包含非法控制字符", ErrBadRequest, field)
		}
	}
	return nil
}

func sanitizeFlywayTaskID(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevHyphen := false
	for _, r := range lower {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevHyphen = false
		case r == '-' || r == '_':
			if b.Len() > 0 && !prevHyphen {
				b.WriteByte('-')
				prevHyphen = true
			}
		}
		if b.Len() >= 24 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "task"
	}
	return out
}

func buildFlywayConfigMapPayload(flywayFiles map[string][]byte) (map[string]string, map[string][]byte, []corev1.KeyToPath, error) {
	paths := make([]string, 0, len(flywayFiles))
	for rel := range flywayFiles {
		paths = append(paths, rel)
	}
	sort.Strings(paths)

	cmData := make(map[string]string, len(paths))
	cmBinData := make(map[string][]byte)
	items := make([]corev1.KeyToPath, 0, len(paths))
	for idx, rel := range paths {
		cleanRel, err := sanitizeArchiveRelPath(rel)
		if err != nil {
			return nil, nil, nil, err
		}
		if cleanRel == "." || cleanRel == "" {
			return nil, nil, nil, fmt.Errorf("%w: Flyway 相对路径不能为空", ErrBadRequest)
		}
		key := fmt.Sprintf("f%04d", idx)
		raw := flywayFiles[rel]
		if utf8.Valid(raw) {
			cmData[key] = string(raw)
		} else {
			cmBinData[key] = raw
		}
		items = append(items, corev1.KeyToPath{
			Key:  key,
			Path: cleanRel,
		})
	}
	if len(cmBinData) == 0 {
		cmBinData = nil
	}
	return cmData, cmBinData, items, nil
}

func buildFlywayBatchJob(
	namespace string,
	jobName string,
	cmName string,
	secretName string,
	toolImage string,
	labels map[string]string,
	items []corev1.KeyToPath,
) *batchv1.Job {
	backoff := int32(0)
	activeDeadline := flywayActiveDeadlineSeconds
	ttl := flywayTTLAfterFinished
	secretEnv := func(envName string) corev1.EnvVar {
		return corev1.EnvVar{
			Name: envName,
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: secretName},
					Key:                  envName,
				},
			},
		}
	}
	podLabels := make(map[string]string, len(labels)+1)
	for k, v := range labels {
		podLabels[k] = v
	}
	podLabels["job-name"] = jobName

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: namespace,
			Labels:    labels,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoff,
			ActiveDeadlineSeconds:   &activeDeadline,
			TTLSecondsAfterFinished: &ttl,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: podLabels,
				},
				Spec: corev1.PodSpec{
					RestartPolicy: corev1.RestartPolicyNever,
					Containers: []corev1.Container{
						{
							Name:  "flyway",
							Image: toolImage,
							Env: []corev1.EnvVar{
								secretEnv("DB_HOST"),
								secretEnv("DB_PORT"),
								secretEnv("DB_NAME"),
								secretEnv("DB_USER"),
								secretEnv("DB_PASSWORD"),
							},
							Args: []string{
								"$(DB_HOST)",
								"$(DB_PORT)",
								"$(DB_NAME)",
								"$(DB_USER)",
								"$(DB_PASSWORD)",
								flywayMountPath,
							},
							VolumeMounts: []corev1.VolumeMount{
								{
									Name:      "flyway-files",
									MountPath: flywayMountPath,
									ReadOnly:  true,
								},
							},
						},
					},
					Volumes: []corev1.Volume{
						{
							Name: "flyway-files",
							VolumeSource: corev1.VolumeSource{
								Projected: &corev1.ProjectedVolumeSource{
									Sources: []corev1.VolumeProjection{
										{
											ConfigMap: &corev1.ConfigMapProjection{
												LocalObjectReference: corev1.LocalObjectReference{Name: cmName},
												Items:                items,
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

func waitForFlywayJob(
	ctx context.Context,
	client kubernetes.Interface,
	namespace string,
	jobName string,
	dbPassword string,
	safeLog func(string, ...interface{}),
) error {
	interval := flywayJobPollInterval
	if interval <= 0 {
		interval = 10 * time.Millisecond
	}
	for {
		pollCtx, cancel := context.WithTimeout(ctx, flywayAPIReqTimeout)
		job, err := client.BatchV1().Jobs(namespace).Get(pollCtx, jobName, metav1.GetOptions{})
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("等待 Flyway Job %s/%s 超时或被取消: %w", namespace, jobName, ctx.Err())
			}
			if apierrors.IsNotFound(err) {
				return fmt.Errorf("Flyway Job %s/%s 已丢失", namespace, jobName)
			}
			return fmt.Errorf("查询 Flyway Job %s/%s 状态失败: %s", namespace, jobName, RedactSecretValues(err.Error(), dbPassword))
		}

		succeeded, failed, failReason := inspectFlywayJobStatus(job)
		if succeeded {
			emitFlywayJobPodLogs(ctx, client, namespace, jobName, dbPassword, safeLog)
			safeLog("Flyway 迁移任务 %s/%s 执行成功", namespace, jobName)
			return nil
		}
		if failed {
			emitFlywayJobPodLogs(ctx, client, namespace, jobName, dbPassword, safeLog)
			reason := RedactSecretValues(firstNonEmptyTrimmed(failReason, "Job execution failed"), dbPassword)
			return fmt.Errorf("Flyway 迁移任务 %s/%s 执行失败: %s", namespace, jobName, reason)
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("等待 Flyway Job %s/%s 超时或被取消: %w", namespace, jobName, ctx.Err())
		case <-timer.C:
		}
	}
}

func inspectFlywayJobStatus(job *batchv1.Job) (succeeded bool, failed bool, failReason string) {
	if job == nil {
		return false, false, ""
	}
	for _, cond := range job.Status.Conditions {
		if cond.Status != corev1.ConditionTrue {
			continue
		}
		if cond.Type == batchv1.JobComplete {
			return true, false, ""
		}
		if cond.Type == batchv1.JobFailed {
			msg := strings.TrimSpace(strings.TrimSpace(cond.Reason) + " " + strings.TrimSpace(cond.Message))
			return false, true, msg
		}
	}
	if job.Status.Succeeded > 0 {
		return true, false, ""
	}
	if job.Status.Failed > 0 {
		return false, true, "pod failed"
	}
	return false, false, ""
}

func emitFlywayJobPodLogs(
	ctx context.Context,
	client kubernetes.Interface,
	namespace string,
	jobName string,
	dbPassword string,
	safeLog func(string, ...interface{}),
) {
	if safeLog == nil {
		return
	}
	logBaseCtx := ctx
	if logBaseCtx.Err() != nil {
		logBaseCtx = context.Background()
	}
	lCtx, cancel := context.WithTimeout(logBaseCtx, flywayAPIReqTimeout)
	defer cancel()

	pods, err := client.CoreV1().Pods(namespace).List(lCtx, metav1.ListOptions{
		LabelSelector: "job-name=" + jobName,
	})
	if err != nil || pods == nil || len(pods.Items) == 0 {
		return
	}
	tail := int64(200)
	limit := len(pods.Items)
	if limit > 3 {
		limit = 3
	}
	for i := 0; i < limit; i++ {
		podName := pods.Items[i].Name
		req := client.CoreV1().Pods(namespace).GetLogs(podName, &corev1.PodLogOptions{
			Container: "flyway",
			TailLines: &tail,
		})
		stream, serr := req.Stream(lCtx)
		if serr != nil {
			continue
		}
		raw, rerr := io.ReadAll(io.LimitReader(stream, flywayMaxPodLogBytes))
		_ = stream.Close()
		if rerr != nil || len(raw) == 0 {
			continue
		}
		masked := RedactSecretValues(strings.TrimSpace(string(raw)), dbPassword)
		if masked == "" {
			continue
		}
		for _, line := range strings.Split(masked, "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				safeLog("[flyway/%s] %s", podName, trimmed)
			}
		}
	}
}
