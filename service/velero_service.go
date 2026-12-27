package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"

	"github.com/yunzck8s/KubeZhiwei/config"
)

// Velero 备份管理：通过 dynamic client 操作 velero.io/v1 CR
// （Schedule/Backup/Restore/BackupStorageLocation/DownloadRequest/DeleteBackupRequest）。
// 不引入 velero typed client，避免升级整套 k8s.io 依赖。
var (
	veleroScheduleGVR = schema.GroupVersionResource{Group: "velero.io", Version: "v1", Resource: "schedules"}
	veleroBackupGVR   = schema.GroupVersionResource{Group: "velero.io", Version: "v1", Resource: "backups"}
	veleroRestoreGVR  = schema.GroupVersionResource{Group: "velero.io", Version: "v1", Resource: "restores"}
	veleroBSLGVR      = schema.GroupVersionResource{Group: "velero.io", Version: "v1", Resource: "backupstoragelocations"}
	veleroDownloadGVR = schema.GroupVersionResource{Group: "velero.io", Version: "v1", Resource: "downloadrequests"}
	veleroDeleteGVR   = schema.GroupVersionResource{Group: "velero.io", Version: "v1", Resource: "deletebackuprequests"}
)

// veleroDownloadTimeout 等待 DownloadRequest 生成预签名 URL 的超时时间
const veleroDownloadTimeout = 10 * time.Second

// veleroNameRe 资源名合法性（DNS-1123 子集）
var veleroNameRe = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

var Velero veleroService

type veleroService struct{}

// GetDyn 按集群获取 dynamic client（controller 层解析后传入各方法）
func (v *veleroService) GetDyn(cluster string) (dynamic.Interface, error) {
	restCfg, err := K8s.GetRestConfig(cluster)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(restCfg)
	if err != nil {
		return nil, fmt.Errorf("创建dynamic client失败: %w", err)
	}
	return dyn, nil
}

// ---------- 摘要结构 ----------

// VeleroScheduleSummary 备份策略摘要
type VeleroScheduleSummary struct {
	Name               string   `json:"name"`
	Schedule           string   `json:"schedule"`
	Paused             bool     `json:"paused"`
	Phase              string   `json:"phase"`
	LastBackup         string   `json:"last_backup"`
	IncludedNamespaces []string `json:"included_namespaces"`
	TTL                string   `json:"ttl"`
	StorageLocation    string   `json:"storage_location"`
	FsBackup           bool     `json:"fs_backup"`
	CreatedAt          string   `json:"created_at"`
}

// VeleroBackupSummary 备份记录摘要
type VeleroBackupSummary struct {
	Name               string   `json:"name"`
	ScheduleName       string   `json:"schedule_name"`
	Phase              string   `json:"phase"`
	Errors             int64    `json:"errors"`
	Warnings           int64    `json:"warnings"`
	StartedAt          string   `json:"started_at"`
	CompletedAt        string   `json:"completed_at"`
	ExpiresAt          string   `json:"expires_at"`
	IncludedNamespaces []string `json:"included_namespaces"`
	CreatedAt          string   `json:"created_at"`
}

// VeleroRestoreSummary 恢复记录摘要
type VeleroRestoreSummary struct {
	Name               string            `json:"name"`
	BackupName         string            `json:"backup_name"`
	Phase              string            `json:"phase"`
	Warnings           int64             `json:"warnings"`
	Errors             int64             `json:"errors"`
	IncludedNamespaces []string          `json:"included_namespaces"`
	NamespaceMapping   map[string]string `json:"namespace_mapping"`
	CreatedAt          string            `json:"created_at"`
}

// VeleroLocationSummary 备份存储位置（BSL）摘要
type VeleroLocationSummary struct {
	Name          string `json:"name"`
	Phase         string `json:"phase"`
	Provider      string `json:"provider"`
	Bucket        string `json:"bucket"`
	IsDefault     bool   `json:"is_default"`
	LastValidated string `json:"last_validated"`
}

// ---------- 创建入参 ----------

// VeleroScheduleInput 创建备份策略入参
type VeleroScheduleInput struct {
	Name               string   `json:"name"`
	Schedule           string   `json:"schedule"` // 5段cron表达式
	IncludedNamespaces []string `json:"included_namespaces"`
	TTLHours           int      `json:"ttl_hours"`
	FsBackup           bool     `json:"fs_backup"`
	StorageLocation    string   `json:"storage_location"`
}

// VeleroBackupInput 手动备份入参
type VeleroBackupInput struct {
	IncludedNamespaces []string `json:"included_namespaces"`
	TTLHours           int      `json:"ttl_hours"`
	FsBackup           bool     `json:"fs_backup"`
	StorageLocation    string   `json:"storage_location"`
}

// VeleroRestoreInput 恢复入参
type VeleroRestoreInput struct {
	BackupName             string            `json:"backup_name"`
	IncludedNamespaces     []string          `json:"included_namespaces"`
	NamespaceMapping       map[string]string `json:"namespace_mapping"`
	ExistingResourcePolicy string            `json:"existing_resource_policy"` // 空 或 update
}

// ---------- 存储位置 ----------

// ListStorageLocations 获取 BSL 列表（状态卡）
func (v *veleroService) ListStorageLocations(dyn dynamic.Interface) ([]VeleroLocationSummary, error) {
	return v.ListStorageLocationsContext(context.Background(), dyn)
}

// ListStorageLocationsContext 在调用方上下文内获取 BSL 列表
func (v *veleroService) ListStorageLocationsContext(ctx context.Context, dyn dynamic.Interface) ([]VeleroLocationSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	list, err := dyn.Resource(veleroBSLGVR).Namespace(config.VeleroNamespace).
		List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取备份存储位置列表失败: %w", err)
	}
	items := make([]VeleroLocationSummary, 0, len(list.Items))
	for _, item := range list.Items {
		items = append(items, VeleroLocationSummary{
			Name:          item.GetName(),
			Phase:         unstructuredString(item, "status", "phase"),
			Provider:      unstructuredString(item, "spec", "provider"),
			Bucket:        unstructuredString(item, "spec", "objectStorage", "bucket"),
			IsDefault:     unstructuredBool(item, "spec", "default"),
			LastValidated: unstructuredString(item, "status", "lastValidationTime"),
		})
	}
	return items, nil
}

// ---------- 备份策略（Schedule） ----------

// ListSchedules 获取备份策略列表
func (v *veleroService) ListSchedules(dyn dynamic.Interface) ([]VeleroScheduleSummary, error) {
	return v.ListSchedulesContext(context.Background(), dyn)
}

// ListSchedulesContext 在调用方上下文内获取备份策略列表
func (v *veleroService) ListSchedulesContext(ctx context.Context, dyn dynamic.Interface) ([]VeleroScheduleSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	list, err := dyn.Resource(veleroScheduleGVR).Namespace(config.VeleroNamespace).
		List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取备份策略列表失败: %w", err)
	}
	items := make([]VeleroScheduleSummary, 0, len(list.Items))
	for _, item := range list.Items {
		items = append(items, scheduleSummary(item))
	}
	return items, nil
}

// GetSchedule 获取备份策略详情（完整对象）
func (v *veleroService) GetSchedule(dyn dynamic.Interface, name string) (map[string]interface{}, error) {
	obj, err := dyn.Resource(veleroScheduleGVR).Namespace(config.VeleroNamespace).
		Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取备份策略详情失败: %w", err)
	}
	return obj.Object, nil
}

// CreateSchedule 创建备份策略
func (v *veleroService) CreateSchedule(dyn dynamic.Interface, in VeleroScheduleInput) error {
	if !veleroNameRe.MatchString(in.Name) || len(in.Name) > 63 {
		return fmt.Errorf("策略名称不合法: %s（需为小写字母/数字/中划线，最长63字符）", in.Name)
	}
	if err := validateCron(in.Schedule); err != nil {
		return err
	}
	if len(in.IncludedNamespaces) == 0 {
		return fmt.Errorf("包含的命名空间不能为空（全部命名空间请填 *）")
	}
	spec := buildBackupSpecMap(in.IncludedNamespaces, in.TTLHours, in.FsBackup, in.StorageLocation)
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "velero.io/v1",
		"kind":       "Schedule",
		"metadata": map[string]interface{}{
			"name":      in.Name,
			"namespace": config.VeleroNamespace,
		},
		"spec": map[string]interface{}{
			"schedule": in.Schedule,
			"template": spec,
		},
	}}
	_, err := dyn.Resource(veleroScheduleGVR).Namespace(config.VeleroNamespace).
		Create(context.Background(), obj, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("创建备份策略失败: %w", err)
	}
	return nil
}

// SetSchedulePaused 暂停/恢复备份策略
func (v *veleroService) SetSchedulePaused(dyn dynamic.Interface, name string, paused bool) error {
	patch := []byte(fmt.Sprintf(`{"spec":{"paused":%t}}`, paused))
	_, err := dyn.Resource(veleroScheduleGVR).Namespace(config.VeleroNamespace).
		Patch(context.Background(), name, types.MergePatchType, patch, metav1.PatchOptions{})
	if err != nil {
		return fmt.Errorf("更新备份策略暂停状态失败: %w", err)
	}
	return nil
}

// DeleteSchedule 删除备份策略（不删除其已产生的备份）
func (v *veleroService) DeleteSchedule(dyn dynamic.Interface, name string) error {
	err := dyn.Resource(veleroScheduleGVR).Namespace(config.VeleroNamespace).
		Delete(context.Background(), name, metav1.DeleteOptions{})
	if err != nil {
		return fmt.Errorf("删除备份策略失败: %w", err)
	}
	return nil
}

// ---------- 备份（Backup） ----------

// ListBackups 获取备份列表，scheduleName 非空时按来源策略过滤
func (v *veleroService) ListBackups(dyn dynamic.Interface, scheduleName string) ([]VeleroBackupSummary, error) {
	return v.ListBackupsContext(context.Background(), dyn, scheduleName)
}

// ListBackupsContext 在调用方上下文内获取备份列表
func (v *veleroService) ListBackupsContext(ctx context.Context, dyn dynamic.Interface, scheduleName string) ([]VeleroBackupSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	opts := metav1.ListOptions{}
	if scheduleName != "" {
		opts.LabelSelector = "velero.io/schedule-name=" + scheduleName
	}
	list, err := dyn.Resource(veleroBackupGVR).Namespace(config.VeleroNamespace).
		List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("获取备份列表失败: %w", err)
	}
	sortByCreationDesc(list.Items)
	items := make([]VeleroBackupSummary, 0, len(list.Items))
	for _, item := range list.Items {
		items = append(items, backupSummary(item))
	}
	return items, nil
}

// GetBackup 获取备份详情（完整对象）
func (v *veleroService) GetBackup(dyn dynamic.Interface, name string) (map[string]interface{}, error) {
	obj, err := dyn.Resource(veleroBackupGVR).Namespace(config.VeleroNamespace).
		Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取备份详情失败: %w", err)
	}
	return obj.Object, nil
}

// CreateBackup 手动备份（名称自动生成 manual-<时间戳>）
func (v *veleroService) CreateBackup(dyn dynamic.Interface, in VeleroBackupInput) (string, error) {
	if len(in.IncludedNamespaces) == 0 {
		return "", fmt.Errorf("包含的命名空间不能为空（全部命名空间请填 *）")
	}
	name := "manual-" + time.Now().Format("20060102150405")
	spec := buildBackupSpecMap(in.IncludedNamespaces, in.TTLHours, in.FsBackup, in.StorageLocation)
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "velero.io/v1",
		"kind":       "Backup",
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": config.VeleroNamespace,
		},
		"spec": spec,
	}}
	_, err := dyn.Resource(veleroBackupGVR).Namespace(config.VeleroNamespace).
		Create(context.Background(), obj, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("创建手动备份失败: %w", err)
	}
	return name, nil
}

// DeleteBackup 删除备份：创建 DeleteBackupRequest，由 velero 清理对象存储数据
// （直接删 Backup CR 只会删 etcd 记录，存储数据会残留）
func (v *veleroService) DeleteBackup(dyn dynamic.Interface, name string) error {
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "velero.io/v1",
		"kind":       "DeleteBackupRequest",
		"metadata": map[string]interface{}{
			"generateName": "kubea-dbr-",
			"namespace":    config.VeleroNamespace,
			"labels": map[string]interface{}{
				"app.kubernetes.io/managed-by": "kubea",
			},
		},
		"spec": map[string]interface{}{
			"backupName": name,
		},
	}}
	_, err := dyn.Resource(veleroDeleteGVR).Namespace(config.VeleroNamespace).
		Create(context.Background(), obj, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("删除备份失败: %w", err)
	}
	return nil
}

// GetBackupLog 获取备份日志（经 DownloadRequest 换取下载地址，后端抓取后返回文本）
func (v *veleroService) GetBackupLog(dyn dynamic.Interface, name string) (string, error) {
	return v.downloadBackupFile(dyn, "BackupLog", name, false)
}

// GetBackupContents 获取备份内容清单（gzip 解压后返回资源列表文本）
func (v *veleroService) GetBackupContents(dyn dynamic.Interface, name string) (string, error) {
	return v.downloadBackupFile(dyn, "BackupContents", name, true)
}

// downloadBackupFile 创建 DownloadRequest → 轮询 downloadURL → 抓取内容 → 清理 DownloadRequest
func (v *veleroService) downloadBackupFile(dyn dynamic.Interface, kind, backupName string, gunzip bool) (string, error) {
	ctx := context.Background()
	dr := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "velero.io/v1",
		"kind":       "DownloadRequest",
		"metadata": map[string]interface{}{
			"generateName": "kubea-dl-",
			"namespace":    config.VeleroNamespace,
			"labels": map[string]interface{}{
				"app.kubernetes.io/managed-by": "kubea",
			},
		},
		"spec": map[string]interface{}{
			"target": map[string]interface{}{
				"kind": kind,
				"name": backupName,
			},
		},
	}}
	created, err := dyn.Resource(veleroDownloadGVR).Namespace(config.VeleroNamespace).
		Create(ctx, dr, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("创建下载请求失败: %w", err)
	}
	drName := created.GetName()
	// 退出前清理 DownloadRequest
	defer func() {
		_ = dyn.Resource(veleroDownloadGVR).Namespace(config.VeleroNamespace).
			Delete(context.Background(), drName, metav1.DeleteOptions{})
	}()

	// 轮询等待 velero 处理并生成预签名 URL
	deadline := time.Now().Add(veleroDownloadTimeout)
	var downloadURL string
	for time.Now().Before(deadline) {
		obj, err := dyn.Resource(veleroDownloadGVR).Namespace(config.VeleroNamespace).
			Get(ctx, drName, metav1.GetOptions{})
		if err != nil {
			return "", fmt.Errorf("查询下载请求状态失败: %w", err)
		}
		downloadURL = unstructuredString(*obj, "status", "downloadURL")
		if downloadURL != "" {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if downloadURL == "" {
		return "", fmt.Errorf("等待下载地址超时（%v），请确认 velero 服务正常", veleroDownloadTimeout)
	}

	// 后端抓取内容，不把预签名 URL 暴露给前端
	httpClient := &http.Client{Timeout: 30 * time.Second}
	resp, err := httpClient.Get(downloadURL)
	if err != nil {
		return "", fmt.Errorf("下载备份文件失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载备份文件失败, 状态码: %d", resp.StatusCode)
	}
	// 限制读取 4MB，避免异常大文件拖垮内存
	reader := io.LimitReader(resp.Body, 4<<20)
	if gunzip {
		gz, err := gzip.NewReader(reader)
		if err != nil {
			return "", fmt.Errorf("解压备份内容清单失败: %w", err)
		}
		defer gz.Close()
		reader = gz
	}
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(reader); err != nil {
		return "", fmt.Errorf("读取备份文件内容失败: %w", err)
	}
	return buf.String(), nil
}

// ---------- 恢复（Restore） ----------

// ListRestores 获取恢复记录列表
func (v *veleroService) ListRestores(dyn dynamic.Interface) ([]VeleroRestoreSummary, error) {
	list, err := dyn.Resource(veleroRestoreGVR).Namespace(config.VeleroNamespace).
		List(context.Background(), metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取恢复列表失败: %w", err)
	}
	sortByCreationDesc(list.Items)
	items := make([]VeleroRestoreSummary, 0, len(list.Items))
	for _, item := range list.Items {
		items = append(items, restoreSummary(item))
	}
	return items, nil
}

// CreateRestore 从备份创建恢复任务
func (v *veleroService) CreateRestore(dyn dynamic.Interface, in VeleroRestoreInput) (string, error) {
	if in.BackupName == "" {
		return "", fmt.Errorf("来源备份名称不能为空")
	}
	if in.ExistingResourcePolicy != "" && in.ExistingResourcePolicy != "update" {
		return "", fmt.Errorf("existingResourcePolicy 仅支持 update 或留空（跳过已存在资源）")
	}
	name := "restore-" + time.Now().Format("20060102150405")
	spec := map[string]interface{}{
		"backupName": in.BackupName,
	}
	if len(in.IncludedNamespaces) > 0 {
		spec["includedNamespaces"] = toInterfaceSlice(in.IncludedNamespaces)
	}
	if len(in.NamespaceMapping) > 0 {
		mapping := make(map[string]interface{}, len(in.NamespaceMapping))
		for k, val := range in.NamespaceMapping {
			mapping[k] = val
		}
		spec["namespaceMapping"] = mapping
	}
	if in.ExistingResourcePolicy != "" {
		spec["existingResourcePolicy"] = in.ExistingResourcePolicy
	}
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "velero.io/v1",
		"kind":       "Restore",
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": config.VeleroNamespace,
		},
		"spec": spec,
	}}
	_, err := dyn.Resource(veleroRestoreGVR).Namespace(config.VeleroNamespace).
		Create(context.Background(), obj, metav1.CreateOptions{})
	if err != nil {
		return "", fmt.Errorf("创建恢复任务失败: %w", err)
	}
	return name, nil
}

// DeleteRestore 删除恢复记录
func (v *veleroService) DeleteRestore(dyn dynamic.Interface, name string) error {
	err := dyn.Resource(veleroRestoreGVR).Namespace(config.VeleroNamespace).
		Delete(context.Background(), name, metav1.DeleteOptions{})
	if err != nil {
		return fmt.Errorf("删除恢复记录失败: %w", err)
	}
	return nil
}

// ---------- 内部工具 ----------

// sortByCreationDesc 按 metadata.creationTimestamp 倒序；时间相同再按名称倒序。
func sortByCreationDesc(items []unstructured.Unstructured) {
	sort.Slice(items, func(i, j int) bool {
		ti := items[i].GetCreationTimestamp().Time
		tj := items[j].GetCreationTimestamp().Time
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		return items[i].GetName() > items[j].GetName()
	})
}

// buildBackupSpecMap 构造 Schedule.template / Backup.spec 的公共字段
func buildBackupSpecMap(namespaces []string, ttlHours int, fsBackup bool, storageLocation string) map[string]interface{} {
	if ttlHours <= 0 {
		ttlHours = 720 // 默认保留30天
	}
	if storageLocation == "" {
		storageLocation = "default"
	}
	return map[string]interface{}{
		"includedNamespaces":       toInterfaceSlice(namespaces),
		"defaultVolumesToFsBackup": fsBackup,
		// 集群未配置 VolumeSnapshotLocation，快照必然失败，固定关闭
		"snapshotVolumes": false,
		"storageLocation": storageLocation,
		"ttl":             fmt.Sprintf("%dh0m0s", ttlHours),
	}
}

// validateCron 校验 5 段 cron 表达式（字段级字符校验，不展开语义）
func validateCron(expr string) error {
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return fmt.Errorf("cron表达式需为5段（分 时 日 月 周），实际: %q", expr)
	}
	fieldRe := regexp.MustCompile(`^[0-9*/,\-]+$`)
	for _, f := range fields {
		if !fieldRe.MatchString(f) {
			return fmt.Errorf("cron表达式字段含非法字符: %q", f)
		}
	}
	return nil
}

func scheduleSummary(item unstructured.Unstructured) VeleroScheduleSummary {
	return VeleroScheduleSummary{
		Name:               item.GetName(),
		Schedule:           unstructuredString(item, "spec", "schedule"),
		Paused:             unstructuredBool(item, "spec", "paused"),
		Phase:              unstructuredString(item, "status", "phase"),
		LastBackup:         unstructuredString(item, "status", "lastBackup"),
		IncludedNamespaces: unstructuredStringSlice(item, "spec", "template", "includedNamespaces"),
		TTL:                unstructuredString(item, "spec", "template", "ttl"),
		StorageLocation:    unstructuredString(item, "spec", "template", "storageLocation"),
		FsBackup:           unstructuredBool(item, "spec", "template", "defaultVolumesToFsBackup"),
		CreatedAt:          item.GetCreationTimestamp().Format(time.RFC3339),
	}
}

func backupSummary(item unstructured.Unstructured) VeleroBackupSummary {
	return VeleroBackupSummary{
		Name:               item.GetName(),
		ScheduleName:       item.GetLabels()["velero.io/schedule-name"],
		Phase:              unstructuredString(item, "status", "phase"),
		Errors:             unstructuredInt(item, "status", "errors"),
		Warnings:           unstructuredInt(item, "status", "warnings"),
		StartedAt:          unstructuredString(item, "status", "startTimestamp"),
		CompletedAt:        unstructuredString(item, "status", "completionTimestamp"),
		ExpiresAt:          unstructuredString(item, "status", "expiration"),
		IncludedNamespaces: unstructuredStringSlice(item, "spec", "includedNamespaces"),
		CreatedAt:          item.GetCreationTimestamp().Format(time.RFC3339),
	}
}

func restoreSummary(item unstructured.Unstructured) VeleroRestoreSummary {
	mapping, _, _ := unstructured.NestedStringMap(item.Object, "spec", "namespaceMapping")
	return VeleroRestoreSummary{
		Name:               item.GetName(),
		BackupName:         unstructuredString(item, "spec", "backupName"),
		Phase:              unstructuredString(item, "status", "phase"),
		Warnings:           unstructuredInt(item, "status", "warnings"),
		Errors:             unstructuredInt(item, "status", "errors"),
		IncludedNamespaces: unstructuredStringSlice(item, "spec", "includedNamespaces"),
		NamespaceMapping:   mapping,
		CreatedAt:          item.GetCreationTimestamp().Format(time.RFC3339),
	}
}

func unstructuredString(obj unstructured.Unstructured, fields ...string) string {
	val, _, _ := unstructured.NestedString(obj.Object, fields...)
	return val
}

func unstructuredBool(obj unstructured.Unstructured, fields ...string) bool {
	val, _, _ := unstructured.NestedBool(obj.Object, fields...)
	return val
}

func unstructuredInt(obj unstructured.Unstructured, fields ...string) int64 {
	val, _, _ := unstructured.NestedInt64(obj.Object, fields...)
	return val
}

func unstructuredStringSlice(obj unstructured.Unstructured, fields ...string) []string {
	val, _, _ := unstructured.NestedStringSlice(obj.Object, fields...)
	return val
}

func toInterfaceSlice(in []string) []interface{} {
	out := make([]interface{}, 0, len(in))
	for _, s := range in {
		out = append(out, s)
	}
	return out
}
