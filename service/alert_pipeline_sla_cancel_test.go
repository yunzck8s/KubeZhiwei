package service

import (
	"testing"
	"time"

	"github.com/prometheus/alertmanager/template"
)

func TestSLACancellationIsIndependentOfBusinessFaultInhibition(t *testing.T) {
	rules, err := compileInhibitRules(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"interface", "service"} {
		t.Run(scope, func(t *testing.T) {
			p := newTestPipeline(t, time.Hour, rules)
			business := mkAlert(map[string]string{
				"alertname": SLAAlertIface5xxP1, "severity": "critical", "priority": "P1",
				"alert_type": "nginx_performance", "level": scope, "instance": "api.example.com", "path": "/orders",
			})
			slowCancel := mkAlert(map[string]string{
				"alertname": SLAAlertIfaceSlowCancel, "severity": "info", "priority": "P3",
				"alert_type": "nginx_performance", "level": scope, "instance": "api.example.com", "path": "/orders",
			})
			client4xx := mkAlert(map[string]string{
				"alertname": SLAAlertIfaceClient4xx, "severity": "info", "priority": "P3",
				"alert_type": "nginx_performance", "level": scope, "instance": "api.example.com", "path": "/orders",
			})
			if scope == "service" {
				business.Labels["alertname"] = SLAAlertSvc5xxP1
				slowCancel.Labels["alertname"] = SLAAlertSvcSlowCancel
				client4xx.Labels["alertname"] = SLAAlertSvcClient4xx
				for _, a := range []template.Alert{business, slowCancel, client4xx} {
					a.Labels["service"], a.Labels["instance"] = "order-service", "order-service"
					delete(a.Labels, "path")
				}
			}
			if alertKey(business) == alertKey(slowCancel) || alertKey(business) == alertKey(client4xx) {
				t.Fatal("业务故障与慢取消/4xx告警必须有独立指纹")
			}
			if got := p.ProcessCycle("nginx", []template.Alert{business, slowCancel, client4xx}); len(got) != 3 {
				t.Fatalf("业务故障不得压制独立慢取消/4xx P3 告警，实际 %+v", got)
			}
			got := p.ProcessCycle("nginx", []template.Alert{business})
			if len(got) != 2 || got[0].Status != "resolved" || got[1].Status != "resolved" {
				t.Fatalf("业务故障持续时慢取消与4xx仍应独立恢复，实际 %+v", got)
			}
		})
	}
}

func TestSLACancellationP3DoesNotStartAIInvestigation(t *testing.T) {
	inv, reports, _ := newTestInvestigator(t, true)
	for _, name := range []string{SLAAlertIfaceCancelRate, SLAAlertSvcCancelRate, SLAAlertIfaceSlowCancel, SLAAlertSvcSlowCancel, SLAAlertIfaceClient4xx, SLAAlertSvcClient4xx} {
		inv.OnNewFiring(mkAlert(map[string]string{"alertname": name, "severity": "info", "priority": "P3"}))
	}
	if len(inv.queue) != 0 || len(reports.List("", 0)) != 0 {
		t.Fatal("P3 取消率/慢取消/4xx 通知不应触发 AI 自动分诊")
	}
}
