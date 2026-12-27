package controller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/gin-gonic/gin"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
)

func TestCRDErrorStatus(t *testing.T) {
	gr := schema.GroupResource{Group: "operator.victoriametrics.com", Resource: "vmrules"}
	cases := []struct {
		name string
		err  error
		want int
	}{
		{name: "conflict", err: service.ErrCRConflict, want: http.StatusConflict},
		{name: "k8s_conflict", err: fmt.Errorf("wrap: %w", apierrors.NewConflict(gr, "r1", nil)), want: http.StatusConflict},
		{name: "crd_forbidden", err: service.ErrCRDForbidden, want: http.StatusForbidden},
		{name: "k8s_forbidden", err: fmt.Errorf("wrap: %w", apierrors.NewForbidden(gr, "r1", nil)), want: http.StatusForbidden},
		{name: "k8s_unauthorized", err: fmt.Errorf("wrap: %w", apierrors.NewUnauthorized("denied")), want: http.StatusForbidden},
		{name: "k8s_not_found", err: fmt.Errorf("wrap: %w", apierrors.NewNotFound(gr, "r1")), want: http.StatusNotFound},
		{name: "validation", err: fmt.Errorf("bad: %w", service.ErrCRDValidation), want: http.StatusBadRequest},
		{name: "k8s_bad_request", err: apierrors.NewBadRequest("invalid"), want: http.StatusBadRequest},
	}
	for _, tc := range cases {
		if got := crdErrorStatus(tc.err); got != tc.want {
			t.Errorf("%s: crdErrorStatus() = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestGetCRItemDetail_RedactsOnlyForReadonly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	oldToken := config.AdminToken
	config.AdminToken = "test-admin-token"
	t.Cleanup(func() { config.AdminToken = oldToken })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/vmauths.operator.victoriametrics.com":
			_, _ = w.Write([]byte(`{
				"apiVersion":"apiextensions.k8s.io/v1",
				"kind":"CustomResourceDefinition",
				"metadata":{"name":"vmauths.operator.victoriametrics.com"},
				"spec":{
					"group":"operator.victoriametrics.com",
					"scope":"Namespaced",
					"names":{"kind":"VMAuth","listKind":"VMAuthList","plural":"vmauths","singular":"vmauth"},
					"versions":[{"name":"v1beta1","served":true,"storage":true}]
				}
			}`))
		case "/apis/operator.victoriametrics.com/v1beta1/namespaces/monitoring/vmauths/tenant-auth":
			_, _ = w.Write([]byte(`{
				"apiVersion":"operator.victoriametrics.com/v1beta1",
				"kind":"VMAuth",
				"metadata":{
					"name":"tenant-auth",
					"namespace":"monitoring",
					"annotations":{
						"kubectl.kubernetes.io/last-applied-configuration":"{\"spec\":{\"users\":[{\"password\":\"leak-in-ann\"}]}}",
						"custom.io/owner":"sre"
					}
				},
				"spec":{"users":[{"username":"reader","password":"super-secret-password","bearer_token":"super-secret-bearer"}]}
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","status":"Failure","code":404}`))
		}
	}))
	t.Cleanup(srv.Close)

	savedRest := service.K8s.RestConfigMap
	savedClients := service.K8s.ClientMap
	t.Cleanup(func() {
		service.K8s.RestConfigMap = savedRest
		service.K8s.ClientMap = savedClients
	})
	service.K8s.RestConfigMap = map[string]*rest.Config{"test-cluster": {Host: srv.URL}}
	service.K8s.ClientMap = map[string]*kubernetes.Clientset{"test-cluster": nil}

	r := gin.New()
	r.Use(middle.TokenAuth())
	r.GET("/api/k8s/crds/item/detail", CRD.GetCRItemDetail)

	target := "/api/k8s/crds/item/detail?cluster=test-cluster&crd=vmauths.operator.victoriametrics.com&namespace=monitoring&name=tenant-auth"

	// 1. 只读账号返回 200，但敏感字段与 last-applied-configuration 必须被脱敏
	reqRO := httptest.NewRequest(http.MethodGet, target, nil)
	reqRO.Header.Set("Authorization", "Bearer "+config.ReadonlyToken())
	wRO := httptest.NewRecorder()
	r.ServeHTTP(wRO, reqRO)
	if wRO.Code != http.StatusOK {
		t.Fatalf("readonly GET detail 应返回 200，实际 %d: %s", wRO.Code, wRO.Body.String())
	}
	roBody := wRO.Body.String()
	for _, secret := range []string{"super-secret-password", "super-secret-bearer", "leak-in-ann"} {
		if strings.Contains(roBody, secret) {
			t.Fatalf("只读账号响应泄露明文凭据 %q: %s", secret, roBody)
		}
	}
	if !strings.Contains(roBody, service.RedactedSecretPlaceholder) {
		t.Fatalf("只读账号响应应包含脱敏占位符 %q: %s", service.RedactedSecretPlaceholder, roBody)
	}

	// 2. 管理员账号应拿到完整未脱敏凭据
	reqAdmin := httptest.NewRequest(http.MethodGet, target, nil)
	reqAdmin.Header.Set("Authorization", "Bearer test-admin-token")
	wAdmin := httptest.NewRecorder()
	r.ServeHTTP(wAdmin, reqAdmin)
	if wAdmin.Code != http.StatusOK {
		t.Fatalf("admin GET detail 应返回 200，实际 %d: %s", wAdmin.Code, wAdmin.Body.String())
	}
	var env struct {
		Data service.CRItemDetail `json:"data"`
	}
	if err := json.Unmarshal(wAdmin.Body.Bytes(), &env); err != nil {
		t.Fatalf("解析管理员响应失败: %v", err)
	}
	if !strings.Contains(env.Data.CleanYAML, "super-secret-password") {
		t.Fatalf("管理员应保留原始凭据，实际 CleanYAML=%s", env.Data.CleanYAML)
	}
}
