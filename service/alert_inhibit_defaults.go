package service

import "github.com/yunzck8s/KubeZhiwei/config"

// defaultBuiltinInhibitRules 内置告警分级与级联抑制规则（共 7 条）：
//  1. nginx_performance SLA 阶梯抑制（2 条）：同 instance+path 下 critical(P1) 抑制 warning(P2)/info(P3)，warning(P2) 抑制 info(P3)；
//     独立的取消率/慢取消/4xx P3 规则不参与此阶梯；
//  2. 通用 category 分级抑制（1 条，对齐 Alertmanager inhibit_rules）：仅对携带非空 category 标签的规则生效，
//     在同 cluster/namespace/instance/category/mountpoint/device/application 维度下，由 critical 抑制 warning；
//  3. K8s / vmagent 级联抑制（4 条，均含 cluster 维度防多集群串扰）：
//     - KubeNodeNotReady 抑制同节点 KubeNodeUnreachable，及同 vmagent_ha 下 DaemonSet/vmagent 衍生风暴；
//     - TooManyScrapeErrors 抑制同 instance 下 TooManyLogs；
//     - InstanceDown 抑制同 namespace+job 下通用 TargetDown。
//
// 即使 config.yaml 额外配置了自定义 inhibit_rules，内置规则也始终在前置位置生效，避免自定义配置意外覆盖分级抑制。
var defaultBuiltinInhibitRules = []config.InhibitRuleConfig{
	{
		SourceMatchers: []string{"alert_type=nginx_performance", "severity=critical"},
		TargetMatchers: []string{
			"alert_type=nginx_performance", "severity=~warning|info",
			"alertname!=" + SLAAlertIfaceCancelRate, "alertname!=" + SLAAlertSvcCancelRate,
			"alertname!=" + SLAAlertIfaceSlowCancel, "alertname!=" + SLAAlertSvcSlowCancel,
			"alertname!=" + SLAAlertIfaceClient4xx, "alertname!=" + SLAAlertSvcClient4xx,
		},
		Equal: []string{"cluster", "instance", "path"},
	},
	{
		SourceMatchers: []string{"alert_type=nginx_performance", "severity=warning"},
		TargetMatchers: []string{
			"alert_type=nginx_performance", "severity=info",
			"alertname!=" + SLAAlertIfaceCancelRate, "alertname!=" + SLAAlertSvcCancelRate,
			"alertname!=" + SLAAlertIfaceSlowCancel, "alertname!=" + SLAAlertSvcSlowCancel,
			"alertname!=" + SLAAlertIfaceClient4xx, "alertname!=" + SLAAlertSvcClient4xx,
		},
		Equal: []string{"cluster", "instance", "path"},
	},
	{
		SourceMatchers: []string{"severity=critical", "category!="},
		TargetMatchers: []string{"severity=warning", "category!="},
		Equal:          []string{"cluster", "namespace", "instance", "category", "mountpoint", "device", "application"},
	},
	{
		SourceMatchers: []string{"alertname=KubeNodeNotReady"},
		TargetMatchers: []string{"alertname=KubeNodeUnreachable"},
		Equal:          []string{"cluster", "node"},
	},
	{
		SourceMatchers: []string{"alertname=KubeNodeNotReady"},
		TargetMatchers: []string{"alertname=~KubeDaemonSetRolloutStuck|KubeDaemonSetMisScheduled|TooManyScrapeErrors|TooManyLogs"},
		Equal:          []string{"cluster", "vmagent_ha"},
	},
	{
		SourceMatchers: []string{"alertname=TooManyScrapeErrors"},
		TargetMatchers: []string{"alertname=TooManyLogs"},
		Equal:          []string{"cluster", "instance"},
	},
	{
		SourceMatchers: []string{"alertname=InstanceDown"},
		TargetMatchers: []string{"alertname=TargetDown"},
		Equal:          []string{"cluster", "namespace", "job"},
	},
}
