package service

import (
	"bytes"
	"encoding/base64"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"testing"
)

// TestGetSecretValue 明文解码：合法 UTF-8 直接转字符串，二进制保留 base64 原文
func TestGetSecretValue(t *testing.T) {
	binary := []byte{0xff, 0xfe, 0x00}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "s1", Namespace: "ns1"},
		Data: map[string][]byte{
			"username": []byte("admin"),
			"password": []byte("p@ss w0rd"),
			"binary":   binary,
		},
	}
	client := fake.NewSimpleClientset(sec)

	vals, err := Secret.GetSecretValue(client, "s1", "ns1")
	if err != nil {
		t.Fatalf("GetSecretValue 失败: %v", err)
	}
	if len(vals) != 3 {
		t.Fatalf("应返回3个键, got %d: %v", len(vals), vals)
	}
	if vals["username"] != "admin" {
		t.Errorf("username = %q, want admin", vals["username"])
	}
	if vals["password"] != "p@ss w0rd" {
		t.Errorf("password = %q, want p@ss w0rd", vals["password"])
	}
	if want := base64.StdEncoding.EncodeToString(binary); vals["binary"] != want {
		t.Errorf("binary = %q, want base64 原文 %q", vals["binary"], want)
	}
}

// TestGetSecretValue_NotFound Secret 不存在返回错误
func TestGetSecretValue_NotFound(t *testing.T) {
	client := fake.NewSimpleClientset()
	if _, err := Secret.GetSecretValue(client, "no-such", "ns1"); err == nil {
		t.Fatal("Secret 不存在应返回错误")
	}
}

func TestUpdateSecretData(t *testing.T) {
	binary := []byte{0xff, 0xfe, 0x00, 0x89}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "s1",
			Namespace: "ns1",
			Labels:    map[string]string{"env": "prod"},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"username": []byte("admin"),
			"old_key":  []byte("to-be-removed"),
			"bin_key":  binary,
		},
	}
	client := fake.NewSimpleClientset(sec)

	binB64 := base64.StdEncoding.EncodeToString(binary)
	err := Secret.UpdateSecretData(client, "s1", "ns1", map[string]string{
		"username": "new-admin",
		"added":    "val123",
		"bin_key":  binB64, // 未修改的二进制键（base64 原文）应保持原字节
	})
	if err != nil {
		t.Fatalf("UpdateSecretData 失败: %v", err)
	}

	vals, err := Secret.GetSecretValue(client, "s1", "ns1")
	if err != nil {
		t.Fatalf("GetSecretValue 失败: %v", err)
	}
	if vals["username"] != "new-admin" {
		t.Errorf("username = %q, want new-admin", vals["username"])
	}
	if vals["added"] != "val123" {
		t.Errorf("added = %q, want val123", vals["added"])
	}
	if _, exists := vals["old_key"]; exists {
		t.Errorf("old_key should have been deleted")
	}

	rawSec, err := client.CoreV1().Secrets("ns1").Get(t.Context(), "s1", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("Get raw secret failed: %v", err)
	}
	if !bytes.Equal(rawSec.Data["bin_key"], binary) {
		t.Errorf("bin_key raw bytes = %v, want %v", rawSec.Data["bin_key"], binary)
	}
	if rawSec.Labels["env"] != "prod" {
		t.Errorf("labels not preserved: %v", rawSec.Labels)
	}
}

func TestUpdateSecretData_Immutable(t *testing.T) {
	imm := true
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "imm-sec", Namespace: "ns1"},
		Immutable:  &imm,
		Data:       map[string][]byte{"k": []byte("v")},
	}
	client := fake.NewSimpleClientset(sec)
	if err := Secret.UpdateSecretData(client, "imm-sec", "ns1", map[string]string{"k": "v2"}); err == nil {
		t.Fatal("immutable Secret 应拒绝更新")
	}
}
