package service

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	"github.com/yunzck8s/KubeZhiwei/config"
)

// newFakeVeleroDyn 构造注册了 velero 各 ListKind 的 fake dynamic client
func newFakeVeleroDyn(objs ...runtime.Object) dynamic.Interface {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{
			veleroScheduleGVR: "ScheduleList",
			veleroBackupGVR:   "BackupList",
			veleroRestoreGVR:  "RestoreList",
			veleroBSLGVR:      "BackupStorageLocationList",
			veleroDownloadGVR: "DownloadRequestList",
			veleroDeleteGVR:   "DeleteBackupRequestList",
		},
		objs...,
	)
}

func newTestSchedule(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "velero.io/v1",
		"kind":       "Schedule",
		"metadata": map[string]interface{}{
			"name":      name,
			"namespace": config.VeleroNamespace,
		},
		"spec": map[string]interface{}{
			"schedule": "30 2 * * *",
			"template": map[string]interface{}{
				"includedNamespaces": []interface{}{"*"},
				"ttl":                "360h0m0s",
				"storageLocation":    "default",
			},
		},
		"status": map[string]interface{}{
			"phase":      "Enabled",
			"lastBackup": "2026-08-17T02:30:05Z",
		},
	}}
}

func TestVeleroCreateSchedule(t *testing.T) {
	dyn := newFakeVeleroDyn()
	err := Velero.CreateSchedule(dyn, VeleroScheduleInput{
		Name:               "daily-app",
		Schedule:           "0 3 * * *",
		IncludedNamespaces: []string{"app-a", "app-b"},
		TTLHours:           168,
		FsBackup:           true,
	})
	if err != nil {
		t.Fatalf("创建策略失败: %v", err)
	}

	obj, err := dyn.Resource(veleroScheduleGVR).Namespace(config.VeleroNamespace).
		Get(context.Background(), "daily-app", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("获取新建策略失败: %v", err)
	}
	cron, _, _ := unstructured.NestedString(obj.Object, "spec", "schedule")
	if cron != "0 3 * * *" {
		t.Fatalf("cron不符, 实际: %s", cron)
	}
	fs, _, _ := unstructured.NestedBool(obj.Object, "spec", "template", "defaultVolumesToFsBackup")
	if !fs {
		t.Fatal("fsBackup应为true")
	}
	snap, _, _ := unstructured.NestedBool(obj.Object, "spec", "template", "snapshotVolumes")
	if snap {
		t.Fatal("snapshotVolumes应固定为false")
	}
	ttl, _, _ := unstructured.NestedString(obj.Object, "spec", "template", "ttl")
	if ttl != "168h0m0s" {
		t.Fatalf("ttl不符, 实际: %s", ttl)
	}
	loc, _, _ := unstructured.NestedString(obj.Object, "spec", "template", "storageLocation")
	if loc != "default" {
		t.Fatalf("storageLocation应默认default, 实际: %s", loc)
	}
}

func TestVeleroCreateSchedule_InvalidInput(t *testing.T) {
	dyn := newFakeVeleroDyn()
	cases := []VeleroScheduleInput{
		{Name: "Bad_Name", Schedule: "0 3 * * *", IncludedNamespaces: []string{"*"}},
		{Name: "ok", Schedule: "0 3 * *", IncludedNamespaces: []string{"*"}},
		{Name: "ok", Schedule: "0 3 * * abc", IncludedNamespaces: []string{"*"}},
		{Name: "ok", Schedule: "0 3 * * *", IncludedNamespaces: nil},
	}
	for i, in := range cases {
		if err := Velero.CreateSchedule(dyn, in); err == nil {
			t.Fatalf("用例%d应返回错误", i)
		}
	}
}

func TestVeleroListAndPauseSchedule(t *testing.T) {
	dyn := newFakeVeleroDyn(newTestSchedule("velero-ns"))

	list, err := Velero.ListSchedules(dyn)
	if err != nil {
		t.Fatalf("获取策略列表失败: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("策略数量应为1, 实际: %d", len(list))
	}
	s := list[0]
	if s.Name != "velero-ns" || s.Schedule != "30 2 * * *" || s.Phase != "Enabled" {
		t.Fatalf("策略摘要不符: %+v", s)
	}
	if s.TTL != "360h0m0s" || s.StorageLocation != "default" {
		t.Fatalf("模板字段不符: %+v", s)
	}

	if err := Velero.SetSchedulePaused(dyn, "velero-ns", true); err != nil {
		t.Fatalf("暂停策略失败: %v", err)
	}
	obj, _ := dyn.Resource(veleroScheduleGVR).Namespace(config.VeleroNamespace).
		Get(context.Background(), "velero-ns", metav1.GetOptions{})
	paused, _, _ := unstructured.NestedBool(obj.Object, "spec", "paused")
	if !paused {
		t.Fatal("策略应已暂停")
	}

	if err := Velero.DeleteSchedule(dyn, "velero-ns"); err != nil {
		t.Fatalf("删除策略失败: %v", err)
	}
	list, _ = Velero.ListSchedules(dyn)
	if len(list) != 0 {
		t.Fatalf("删除后策略应为0, 实际: %d", len(list))
	}
}

func TestVeleroCreateBackup(t *testing.T) {
	dyn := newFakeVeleroDyn()
	name, err := Velero.CreateBackup(dyn, VeleroBackupInput{
		IncludedNamespaces: []string{"*"},
	})
	if err != nil {
		t.Fatalf("创建手动备份失败: %v", err)
	}
	if name == "" || len(name) > 63 {
		t.Fatalf("备份名称不合法: %q", name)
	}
	obj, err := dyn.Resource(veleroBackupGVR).Namespace(config.VeleroNamespace).
		Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("获取新建备份失败: %v", err)
	}
	ttl, _, _ := unstructured.NestedString(obj.Object, "spec", "ttl")
	if ttl != "720h0m0s" {
		t.Fatalf("ttl应默认720h, 实际: %s", ttl)
	}
}

func TestVeleroDeleteBackup_CreatesDeleteBackupRequest(t *testing.T) {
	dyn := newFakeVeleroDyn()
	if err := Velero.DeleteBackup(dyn, "backup-to-del"); err != nil {
		t.Fatalf("删除备份失败: %v", err)
	}
	list, err := dyn.Resource(veleroDeleteGVR).Namespace(config.VeleroNamespace).
		List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatalf("获取DeleteBackupRequest列表失败: %v", err)
	}
	if len(list.Items) != 1 {
		t.Fatalf("应创建1个DeleteBackupRequest, 实际: %d", len(list.Items))
	}
	backupName, _, _ := unstructured.NestedString(list.Items[0].Object, "spec", "backupName")
	if backupName != "backup-to-del" {
		t.Fatalf("backupName不符, 实际: %s", backupName)
	}
}

func TestVeleroCreateRestore(t *testing.T) {
	dyn := newFakeVeleroDyn()
	name, err := Velero.CreateRestore(dyn, VeleroRestoreInput{
		BackupName:             "velero-ns-20260817023005",
		IncludedNamespaces:     []string{"app-a"},
		NamespaceMapping:       map[string]string{"app-a": "app-a-restore"},
		ExistingResourcePolicy: "update",
	})
	if err != nil {
		t.Fatalf("创建恢复失败: %v", err)
	}
	obj, err := dyn.Resource(veleroRestoreGVR).Namespace(config.VeleroNamespace).
		Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("获取新建恢复失败: %v", err)
	}
	backup, _, _ := unstructured.NestedString(obj.Object, "spec", "backupName")
	if backup != "velero-ns-20260817023005" {
		t.Fatalf("backupName不符, 实际: %s", backup)
	}
	mapping, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "namespaceMapping")
	if mapping["app-a"] != "app-a-restore" {
		t.Fatalf("namespaceMapping不符: %v", mapping)
	}
	policy, _, _ := unstructured.NestedString(obj.Object, "spec", "existingResourcePolicy")
	if policy != "update" {
		t.Fatalf("existingResourcePolicy不符, 实际: %s", policy)
	}

	// 非法 policy 应报错
	if _, err := Velero.CreateRestore(dyn, VeleroRestoreInput{
		BackupName: "b", ExistingResourcePolicy: "overwrite",
	}); err == nil {
		t.Fatal("非法existingResourcePolicy应返回错误")
	}
}

func TestVeleroListBackups_FilterBySchedule(t *testing.T) {
	mkBackup := func(name, schedule string) *unstructured.Unstructured {
		labels := map[string]interface{}{}
		if schedule != "" {
			labels["velero.io/schedule-name"] = schedule
		}
		return &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "velero.io/v1",
			"kind":       "Backup",
			"metadata": map[string]interface{}{
				"name":      name,
				"namespace": config.VeleroNamespace,
				"labels":    labels,
			},
			"spec":   map[string]interface{}{},
			"status": map[string]interface{}{"phase": "Completed"},
		}}
	}
	dyn := newFakeVeleroDyn(mkBackup("b-from-schedule", "velero-ns"), mkBackup("b-manual", ""))

	all, err := Velero.ListBackups(dyn, "")
	if err != nil || len(all) != 2 {
		t.Fatalf("全量备份应为2, 实际: %d, err: %v", len(all), err)
	}
	filtered, err := Velero.ListBackups(dyn, "velero-ns")
	if err != nil {
		t.Fatalf("按策略过滤备份失败: %v", err)
	}
	if len(filtered) != 1 || filtered[0].Name != "b-from-schedule" {
		t.Fatalf("过滤结果不符: %+v", filtered)
	}
	if filtered[0].ScheduleName != "velero-ns" || filtered[0].Phase != "Completed" {
		t.Fatalf("备份摘要字段不符: %+v", filtered[0])
	}
}

func TestVeleroListBackups_NewestFirst(t *testing.T) {
	mkBackup := func(name, created string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "velero.io/v1",
			"kind":       "Backup",
			"metadata": map[string]interface{}{
				"name":              name,
				"namespace":         config.VeleroNamespace,
				"creationTimestamp": created,
			},
			"spec":   map[string]interface{}{},
			"status": map[string]interface{}{"phase": "Completed"},
		}}
	}
	// 写入顺序故意打乱：中、旧、新
	dyn := newFakeVeleroDyn(
		mkBackup("b-mid", "2026-06-15T03:00:00Z"),
		mkBackup("b-old", "2026-01-02T01:00:00Z"),
		mkBackup("b-new", "2026-11-09T18:30:00Z"),
	)
	list, err := Velero.ListBackups(dyn, "")
	if err != nil {
		t.Fatalf("获取备份列表失败: %v", err)
	}
	if len(list) != 3 {
		t.Fatalf("备份数量应为3, 实际: %d", len(list))
	}
	if list[0].Name != "b-new" || list[1].Name != "b-mid" || list[2].Name != "b-old" {
		t.Fatalf("应按 creationTimestamp 倒序, 实际: %s, %s, %s", list[0].Name, list[1].Name, list[2].Name)
	}

	tied := newFakeVeleroDyn(
		mkBackup("alpha", "2026-04-01T00:00:00Z"),
		mkBackup("charlie", "2026-04-01T00:00:00Z"),
		mkBackup("bravo", "2026-04-01T00:00:00Z"),
	)
	same, err := Velero.ListBackups(tied, "")
	if err != nil {
		t.Fatalf("获取时间相同的备份失败: %v", err)
	}
	if len(same) != 3 || same[0].Name != "charlie" || same[1].Name != "bravo" || same[2].Name != "alpha" {
		t.Fatalf("时间相同时应按名称倒序, 实际: %+v", same)
	}
}

func TestVeleroListRestores_NewestFirst(t *testing.T) {
	mkRestore := func(name, created string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]interface{}{
			"apiVersion": "velero.io/v1",
			"kind":       "Restore",
			"metadata": map[string]interface{}{
				"name":              name,
				"namespace":         config.VeleroNamespace,
				"creationTimestamp": created,
			},
			"spec": map[string]interface{}{"backupName": "src"},
		}}
	}
	dyn := newFakeVeleroDyn(
		mkRestore("r-mid", "2026-06-15T03:00:00Z"),
		mkRestore("r-old", "2026-01-02T01:00:00Z"),
		mkRestore("r-new", "2026-11-09T18:30:00Z"),
	)
	list, err := Velero.ListRestores(dyn)
	if err != nil {
		t.Fatalf("获取恢复列表失败: %v", err)
	}
	if len(list) != 3 || list[0].Name != "r-new" || list[1].Name != "r-mid" || list[2].Name != "r-old" {
		got := make([]string, len(list))
		for i, item := range list {
			got[i] = item.Name
		}
		t.Fatalf("恢复应按 creationTimestamp 倒序, 实际: %v", got)
	}
}
