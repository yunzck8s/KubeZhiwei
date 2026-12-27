package service

import "strings"

// ClassifyCRDEcosystem 根据 CRD 的 API Group、Kind 与 Categories 归类所属生态领域与品牌标识。
// 与前端 web/src/lib/crdBrand.ts 保持一致的识别优先级，供目录聚合与 AI MCP 检索使用。
func ClassifyCRDEcosystem(group, kind string, categories []string) (ecosystem string, brandKey string) {
	g := strings.ToLower(strings.TrimSpace(group))
	k := strings.ToLower(strings.TrimSpace(kind))
	cats := strings.ToLower(strings.Join(categories, ","))

	switch {
	case strings.Contains(g, "victoriametrics"):
		return "observability", "victoriametrics"
	case g == "monitoring.coreos.com" || strings.Contains(g, "prometheus"):
		return "observability", "prometheus"
	case strings.Contains(g, "grafana.com") || strings.Contains(g, "loki") || strings.Contains(g, "tempo"):
		return "observability", "grafana"
	case strings.Contains(g, "opentelemetry"):
		return "observability", "opentelemetry"
	case strings.Contains(g, "deepflow"):
		return "observability", "deepflow"

	case strings.Contains(g, "cilium.io"):
		return "networking", "cilium"
	case strings.Contains(g, "calico") || strings.Contains(g, "projectcalico"):
		return "networking", "calico"
	case strings.Contains(g, "istio.io"):
		return "networking", "istio"
	case strings.Contains(g, "traefik"):
		return "networking", "traefik"
	case strings.Contains(g, "apisix"):
		return "networking", "apisix"
	case strings.Contains(g, "nginx"):
		return "networking", "nginx"
	case g == "gateway.networking.k8s.io":
		return "networking", "gateway-api"
	case strings.Contains(g, "metallb"):
		return "networking", "metallb"
	case strings.Contains(g, "envoyproxy") || strings.Contains(g, "projectcontour"):
		return "networking", "envoy"

	case strings.Contains(g, "velero.io"):
		return "storage", "velero"
	case strings.Contains(g, "longhorn.io"):
		return "storage", "longhorn"
	case strings.Contains(g, "rook.io"):
		return "storage", "rook-ceph"
	case strings.Contains(g, "min.io") || strings.Contains(g, "minio"):
		return "storage", "minio"

	case strings.Contains(g, "cert-manager.io"):
		return "security", "cert-manager"
	case strings.Contains(g, "kyverno.io") || strings.Contains(g, "wgpolicyk8s.io"):
		return "security", "kyverno"
	case strings.Contains(g, "external-secrets.io"):
		return "security", "external-secrets"
	case strings.Contains(g, "bitnami.com") && strings.Contains(k, "sealedsecret"):
		return "security", "sealed-secrets"

	case strings.Contains(g, "argoproj.io"):
		return "delivery", "argo"
	case strings.Contains(g, "fluxcd.io"):
		return "delivery", "flux"
	case strings.Contains(g, "kubevirt.io"):
		return "delivery", "kubevirt"

	case strings.Contains(g, "clickhouse"):
		return "middleware", "clickhouse"
	case strings.Contains(g, "redis") || strings.Contains(g, "valkey"):
		return "middleware", "redis"
	case strings.Contains(g, "mysql") || strings.Contains(g, "mariadb"):
		return "middleware", "mysql"
	case strings.Contains(g, "postgres") || strings.Contains(g, "cnpg.io") || g == "acid.zalan.do":
		return "middleware", "postgresql"
	case strings.Contains(g, "strimzi.io") || strings.Contains(g, "kafka"):
		return "middleware", "kafka"
	case strings.Contains(g, "rabbitmq"):
		return "middleware", "rabbitmq"
	case strings.Contains(g, "elastic.co") || strings.Contains(g, "opensearch"):
		return "middleware", "elasticsearch"
	}

	if strings.Contains(cats, "observability") || strings.Contains(cats, "monitoring") {
		return "observability", "custom"
	}
	if strings.Contains(cats, "network") {
		return "networking", "custom"
	}
	if strings.Contains(cats, "storage") || strings.Contains(cats, "backup") {
		return "storage", "custom"
	}
	return "custom", "custom"
}
