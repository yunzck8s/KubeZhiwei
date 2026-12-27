package controller

import (
	"encoding/json"
	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/middle"
	"github.com/yunzck8s/KubeZhiwei/service"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestGetMonitorServiceReleaseRouteAndHints(t *testing.T) {
	gin.SetMode(gin.TestMode)

	oldToken := config.AdminToken
	config.AdminToken = "test-admin-token"
	t.Cleanup(func() { config.AdminToken = oldToken })

	// 工作负载名与服务名不同且不在默认命名空间，只有透传 namespace/deployment 提示才能命中
	fakeK8s := fake.NewSimpleClientset(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "order-deploy", Namespace: "shop"},
	})
	checker := service.NewReleaseChecker(nil, func() (kubernetes.Interface, error) { return fakeK8s, nil })

	oldChecker := NginxMonitor.releaseChecker
	NginxMonitor.releaseChecker = checker
	t.Cleanup(func() { NginxMonitor.releaseChecker = oldChecker })

	r := gin.New()
	r.Use(middle.TokenAuth())
	Router.InitApiRouter(r)

	// 1. 未认证请求返回 401
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/k8s/monitor/service-release?service=order-svc", nil)
	unauthRec := httptest.NewRecorder()
	r.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauthRec.Code)
	}

	roHeader := "Bearer " + config.ReadonlyToken()

	// 2. 缺失 service 参数返回 400
	badReq := httptest.NewRequest(http.MethodGet, "/api/k8s/monitor/service-release?service=%20%20", nil)
	badReq.Header.Set("Authorization", roHeader)
	badRec := httptest.NewRecorder()
	r.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on missing service, got %d (%s)", badRec.Code, badRec.Body.String())
	}

	// 3. 携带 service + namespace + deployment 只读请求返回 200 且按工作负载提示核查 K8s Deployment
	okReq := httptest.NewRequest(
		http.MethodGet,
		"/api/k8s/monitor/service-release?service=order-svc&namespace=shop&deployment=order-deploy&hours=24",
		nil,
	)
	okReq.Header.Set("Authorization", roHeader)
	okRec := httptest.NewRecorder()
	r.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on service-release, got %d (%s)", okRec.Code, okRec.Body.String())
	}

	rawBody := okRec.Body.String()
	if strings.Contains(rawBody, `:null`) || !strings.Contains(rawBody, `"records":[]`) {
		t.Fatalf("expected non-null records array [] in response: %s", rawBody)
	}
	var env struct {
		Msg  string                     `json:"msg"`
		Data service.ReleaseCheckResult `json:"data"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &env); err != nil {
		t.Fatalf("unmarshal response failed: %v", err)
	}
	if env.Data.Service != "order-svc" || env.Data.Deployment != "order-deploy" || env.Data.Namespace != "shop" || env.Data.LookbackHours != 24 {
		t.Fatalf("unexpected ReleaseCheckResult payload: %+v", env.Data)
	}
	if !env.Data.Checked || env.Data.HasRelease || env.Data.Source != "k8s_deployment" {
		t.Fatalf("unexpected ReleaseCheckResult status: %+v", env.Data)
	}
}
