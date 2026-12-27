package service

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/config"
)

func isClusterInternalServiceHost(endpoint string) bool {
	host := strings.ToLower(strings.Trim(strings.TrimSpace(extractHostnameOnly(endpoint)), "."))
	return strings.HasSuffix(host, ".svc") || strings.HasSuffix(host, ".svc.cluster.local")
}

func isLikelyRegistryProxyService(ns, name string) bool {
	joined := strings.ToLower(strings.TrimSpace(ns) + "/" + strings.TrimSpace(name))
	for _, kw := range []string{"proxy", "nginx", "registry", "zot"} {
		if strings.Contains(joined, kw) {
			return true
		}
	}
	return false
}

const defaultSingleNodeRegPortNum int32 = 30500

func matchRegistryProxyNodePort(svc *corev1.Service, targetPort int32) int32 {
	if svc == nil {
		return 0
	}
	for _, p := range svc.Spec.Ports {
		if p.NodePort == defaultSingleNodeRegPortNum {
			return p.NodePort
		}
	}
	for _, p := range svc.Spec.Ports {
		if p.NodePort > 0 && p.Port == targetPort {
			return p.NodePort
		}
	}
	return 0
}

func discoverExternalRegistryNodePort(ctx context.Context, client kubernetes.Interface, targetPort int32) int32 {
	if client == nil {
		return 0
	}
	svcList, err := client.CoreV1().Services("").List(ctx, metav1.ListOptions{})
	if err != nil || svcList == nil {
		return 0
	}
	for i := range svcList.Items {
		for _, p := range svcList.Items[i].Spec.Ports {
			if p.NodePort == defaultSingleNodeRegPortNum {
				return p.NodePort
			}
		}
	}
	for i := range svcList.Items {
		svc := &svcList.Items[i]
		if !isLikelyRegistryProxyService(svc.Namespace, svc.Name) {
			continue
		}
		if np := matchRegistryProxyNodePort(svc, targetPort); np > 0 {
			return np
		}
	}
	return 0
}

func (m *MarketRegistryService) detectInClusterRegistryService(ctx context.Context, client kubernetes.Interface, cluster string) *resolvedRegistry {
	pCtx, cancel := context.WithTimeout(ctx, registryProbeTimeout)
	defer cancel()
	candidates := []struct{ ns, svc, regType, source string }{
		{"middle", "zot", "zot", "k8s_zot"},
		{"registry", "registry-docker-registry", "docker_registry", "k8s_registry"},
	}
	var nodeIP string
	for _, c := range candidates {
		svc, err := client.CoreV1().Services(c.ns).Get(pCtx, c.svc, metav1.GetOptions{})
		if err != nil || svc == nil {
			continue
		}
		var targetPort, nodePort int32 = 5000, 0
		for _, p := range svc.Spec.Ports {
			if p.Port == 5000 || len(svc.Spec.Ports) == 1 {
				if p.Port > 0 {
					targetPort = p.Port
				}
				nodePort = p.NodePort
				break
			}
		}
		pushEP := fmt.Sprintf("%s.%s.svc.cluster.local:%d", c.svc, c.ns, targetPort)
		pullEP := pushEP
		if nodePort == 0 {
			nodePort = discoverExternalRegistryNodePort(pCtx, client, targetPort)
		}
		if nodePort == 0 {
			if nodeIP == "" {
				nodeIP = findClusterNodeIP(pCtx, client, false)
			}
			if nodeIP != "" && m.tcpProbeFn != nil && m.tcpProbeFn(net.JoinHostPort(nodeIP, defaultSingleNodeRegPort), 2*time.Second) {
				if p, perr := strconv.Atoi(defaultSingleNodeRegPort); perr == nil && p > 0 {
					nodePort = int32(p)
				}
			}
		}
		if nodePort > 0 {
			if nodeIP == "" {
				nodeIP = findClusterNodeIP(pCtx, client, false)
			}
			if nodeIP != "" {
				npAddr := net.JoinHostPort(nodeIP, strconv.Itoa(int(nodePort)))
				pullEP = npAddr
				if !config.InClusterMode {
					pushEP = npAddr
				}
			}
		} else if hReg := m.detectFromHostEtcHosts(pCtx, client, cluster); hReg != nil && strings.TrimSpace(hReg.PullRegistry) != "" && !isClusterInternalServiceHost(hReg.PullRegistry) {
			pullEP = strings.TrimSpace(hReg.PullRegistry)
			if !config.InClusterMode && strings.TrimSpace(hReg.PushEndpoint) != "" {
				pushEP = strings.TrimSpace(hReg.PushEndpoint)
			}
		}
		return &resolvedRegistry{ClusterRegistryView: ClusterRegistryView{Cluster: cluster, RegistryType: c.regType, PushEndpoint: pushEP, PullRegistry: pullEP, InsecureHTTP: true, ProjectPrefix: defaultMarketProject, AutoDetected: true, Source: c.source}}
	}
	return nil
}

func (m *MarketRegistryService) detectFromHostEtcHosts(ctx context.Context, client kubernetes.Interface, cluster string) *resolvedRegistry {
	hostsFile := config.EffectiveHostEtcHostsPath()
	if m.hostsPath != nil {
		if v := strings.TrimSpace(m.hostsPath()); v != "" {
			hostsFile = v
		}
	}
	ip := lookupHostInEtcHosts(hostsFile, defaultHarborDomain)
	if ip == "" {
		return nil
	}
	if client != nil {
		nCtx, cancel := context.WithTimeout(ctx, registryProbeTimeout)
		masterIP := findClusterNodeIP(nCtx, client, true)
		cancel()
		if masterIP != "" && ip == masterIP {
			singleAddr := net.JoinHostPort(ip, defaultSingleNodeRegPort)
			if m.tcpProbeFn != nil && m.tcpProbeFn(singleAddr, 2*time.Second) {
				return &resolvedRegistry{ClusterRegistryView: ClusterRegistryView{Cluster: cluster, RegistryType: "docker_registry", PushEndpoint: singleAddr, PullRegistry: singleAddr, ResolveIP: ip, InsecureHTTP: true, ProjectPrefix: defaultMarketProject, AutoDetected: true, Source: "hosts_single_node"}}
			}
		}
	}
	user, pass := config.ResolveHarborCredentials()
	return &resolvedRegistry{ClusterRegistryView: ClusterRegistryView{Cluster: cluster, RegistryType: "harbor", PushEndpoint: defaultHarborDomain, PullRegistry: defaultHarborDomain, ResolveIP: ip, InsecureHTTP: true, Username: user, HasPassword: pass != "", ProjectPrefix: defaultMarketProject, AutoDetected: true, Source: "hosts_harbor"}, Password: pass}
}

func (m *MarketRegistryService) dnsFallbackRegistry(ctx context.Context, cluster string) *resolvedRegistry {
	resolvedIP := ""
	if m.dnsLookup != nil {
		dCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		if ips, err := m.dnsLookup(dCtx, defaultHarborDomain); err == nil && len(ips) > 0 {
			resolvedIP = ips[0]
		}
		cancel()
	}
	user, pass := config.ResolveHarborCredentials()
	return &resolvedRegistry{ClusterRegistryView: ClusterRegistryView{Cluster: cluster, RegistryType: "harbor", PushEndpoint: defaultHarborDomain, PullRegistry: defaultHarborDomain, ResolveIP: resolvedIP, InsecureHTTP: true, Username: user, HasPassword: pass != "", ProjectPrefix: defaultMarketProject, AutoDetected: true, Source: "dns_fallback"}, Password: pass}
}

func lookupHostInEtcHosts(filePath, targetHost string) string {
	f, err := os.Open(filePath)
	if err != nil {
		return ""
	}
	defer f.Close()
	for sc := bufio.NewScanner(f); sc.Scan(); {
		line := strings.SplitN(sc.Text(), "#", 2)[0]
		fields := strings.Fields(line)
		if len(fields) < 2 || net.ParseIP(fields[0]) == nil {
			continue
		}
		for _, h := range fields[1:] {
			if strings.EqualFold(h, targetHost) {
				return fields[0]
			}
		}
	}
	return ""
}

func findClusterNodeIP(ctx context.Context, client kubernetes.Interface, preferControlPlane bool) string {
	nodes, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return ""
	}
	fallback := ""
	for _, n := range nodes.Items {
		ip := nodeInternalIP(&n)
		if ip == "" {
			continue
		}
		if !preferControlPlane || strings.EqualFold(n.Name, "master1") {
			return ip
		}
		if fallback == "" {
			if _, ok := n.Labels["node-role.kubernetes.io/control-plane"]; ok {
				fallback = ip
			} else if _, ok := n.Labels["node-role.kubernetes.io/master"]; ok {
				fallback = ip
			}
		}
	}
	return fallback
}

func nodeInternalIP(n *corev1.Node) string {
	for _, addr := range n.Status.Addresses {
		if addr.Type == corev1.NodeInternalIP && strings.TrimSpace(addr.Address) != "" {
			return strings.TrimSpace(addr.Address)
		}
	}
	return ""
}
