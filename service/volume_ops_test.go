package service

import (
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestVolumeOps_PVCDetailAndExpand(t *testing.T) {
	pvcObj := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "data-pvc", Namespace: "app"},
		Spec: corev1.PersistentVolumeClaimSpec{
			Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse("10Gi"),
				},
			},
		},
	}
	podB := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pod-b", Namespace: "app"},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: "vol",
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data-pvc"},
					},
				},
			},
		},
	}
	podA := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pod-a", Namespace: "app"},
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{
				{
					Name: "vol",
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data-pvc"},
					},
				},
			},
		},
	}
	podOther := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pod-other", Namespace: "app"},
	}

	client := fake.NewSimpleClientset(pvcObj, podB, podA, podOther)

	detail, err := PVC.GetPVCDetail(client, "data-pvc", "app")
	if err != nil {
		t.Fatalf("GetPVCDetail failed: %v", err)
	}
	wantPods := []string{"pod-a", "pod-b"}
	if !reflect.DeepEqual(detail.MountedPods, wantPods) {
		t.Errorf("MountedPods = %v, want %v", detail.MountedPods, wantPods)
	}

	// 缩容或等容量应报错
	if err := PVC.ExpandPVC(client, "data-pvc", "app", "5Gi"); err == nil {
		t.Fatal("expected error when shrinking PVC")
	}
	if err := PVC.ExpandPVC(client, "data-pvc", "app", "10Gi"); err == nil {
		t.Fatal("expected error when expanding PVC to same size")
	}

	// 正常扩容至 20Gi
	if err := PVC.ExpandPVC(client, "data-pvc", "app", "20Gi"); err != nil {
		t.Fatalf("ExpandPVC failed: %v", err)
	}
	after, _ := PVC.GetPVCDetail(client, "data-pvc", "app")
	gotQty := after.PVC.Spec.Resources.Requests[corev1.ResourceStorage]
	if gotQty.Cmp(resource.MustParse("20Gi")) != 0 {
		t.Errorf("storage after expand = %s, want 20Gi", gotQty.String())
	}

	// 删除 PVC
	if err := PVC.DeletePVC(client, "data-pvc", "app"); err != nil {
		t.Fatalf("DeletePVC failed: %v", err)
	}
	if _, err := PVC.GetPVCDetail(client, "data-pvc", "app"); err == nil {
		t.Fatal("expected error after PVC deletion")
	}
}

func TestVolumeOps_PVBoundProtection(t *testing.T) {
	boundPV := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "pv-bound"},
		Status:     corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound},
	}
	availPV := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "pv-avail"},
		Status:     corev1.PersistentVolumeStatus{Phase: corev1.VolumeAvailable},
	}
	client := fake.NewSimpleClientset(boundPV, availPV)

	if err := PV.DeletePV(client, "pv-bound"); err == nil {
		t.Fatal("Bound PV 应禁止直接删除")
	}
	if err := PV.DeletePV(client, "pv-avail"); err != nil {
		t.Fatalf("Available PV 删除失败: %v", err)
	}
}

func TestVolumeOps_SetDefaultStorageClass(t *testing.T) {
	reclaim := corev1.PersistentVolumeReclaimDelete
	sc1 := &storagev1.StorageClass{
		ObjectMeta: metav1.ObjectMeta{
			Name: "sc-old",
			Annotations: map[string]string{
				"storageclass.kubernetes.io/is-default-class": "true",
			},
		},
		Provisioner:   "kubernetes.io/no-provisioner",
		ReclaimPolicy: &reclaim,
	}
	sc2 := &storagev1.StorageClass{
		ObjectMeta:    metav1.ObjectMeta{Name: "sc-new"},
		Provisioner:   "rancher.io/local-path",
		ReclaimPolicy: &reclaim,
	}
	client := fake.NewSimpleClientset(sc1, sc2)

	if err := StorageClass.SetDefaultStorageClass(client, "sc-new"); err != nil {
		t.Fatalf("SetDefaultStorageClass failed: %v", err)
	}

	got1, _ := client.StorageV1().StorageClasses().Get(t.Context(), "sc-old", metav1.GetOptions{})
	got2, _ := client.StorageV1().StorageClasses().Get(t.Context(), "sc-new", metav1.GetOptions{})
	if got1.Annotations["storageclass.kubernetes.io/is-default-class"] != "false" {
		t.Errorf("sc-old is-default-class = %q, want false", got1.Annotations["storageclass.kubernetes.io/is-default-class"])
	}
	if got2.Annotations["storageclass.kubernetes.io/is-default-class"] != "true" {
		t.Errorf("sc-new is-default-class = %q, want true", got2.Annotations["storageclass.kubernetes.io/is-default-class"])
	}
}
