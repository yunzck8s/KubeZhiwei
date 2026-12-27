package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
)

var (
	// nginxGatewayCertWatchInterval 证书轮换巡检周期（可在单测中缩短期望间隔）
	nginxGatewayCertWatchInterval    = 5 * time.Minute
	nginxGatewayCertWatchTickTimeout = 2 * time.Minute
)

// RunNginxGatewayCertWatcher 周期巡检受管 nginx-proxy 绑定的 cert-manager TLS Secret，
// 完成首次无感基线播种与密钥对预校验通过后的零中断 DaemonSet 滚动重载。
func RunNginxGatewayCertWatcher(ctx context.Context) {
	if ctx == nil {
		return
	}
	interval := nginxGatewayCertWatchInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	reconcileNginxGatewayCertsOnce(ctx)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			reconcileNginxGatewayCertsOnce(ctx)
		}
	}
}

func reconcileNginxGatewayCertsOnce(ctx context.Context) {
	gwSvc := getNginxGatewaySingleton()
	if ctx == nil || ctx.Err() != nil || gwSvc == nil {
		return
	}
	clusters := watcherTargetClusters()
	for _, cluster := range clusters {
		if ctx.Err() != nil {
			return
		}
		cCtx, cancel := context.WithTimeout(ctx, nginxGatewayCertWatchTickTimeout)
		reconcileClusterNginxGatewayCerts(cCtx, gwSvc, cluster)
		cancel()
	}
}

func watcherTargetClusters() []string {
	seen := make(map[string]struct{})
	out := make([]string, 0)
	for _, c := range K8s.GetClusters() {
		if c != "" {
			if _, ok := seen[c]; !ok {
				seen[c] = struct{}{}
				out = append(out, c)
			}
		}
	}
	for c := range K8s.ClientMap {
		if c != "" {
			if _, ok := seen[c]; !ok {
				seen[c] = struct{}{}
				out = append(out, c)
			}
		}
	}
	sort.Strings(out)
	return out
}

func reconcileClusterNginxGatewayCerts(ctx context.Context, svc *NginxGatewayService, cluster string) {
	client, err := nginxCertClientFn(cluster)
	if err != nil || client == nil {
		return
	}
	cmInstalled, cmBySecret, err := listCertManagerCertificates(ctx, cluster, "")
	if err != nil || !cmInstalled || len(cmBySecret) == 0 {
		return
	}
	releases, err := nginxCertReleasesFn(ctx, svc, cluster, "")
	if err != nil {
		logger.Debug("[NginxCertWatcher] 列举集群 %s nginx-proxy 实例失败: %v", cluster, err)
		return
	}
	for _, rel := range releases {
		if rel == nil || ctx.Err() != nil {
			return
		}
		reconcileReleaseCertManagerTLS(ctx, svc, client, cluster, rel.Namespace, rel.Name, extractSitesFromHelmRelease(rel), cmBySecret)
	}
}

func reconcileReleaseCertManagerTLS(
	ctx context.Context,
	svc *NginxGatewayService,
	client kubernetes.Interface,
	cluster, namespace, releaseName string,
	sites []NginxSiteConfig,
	cmBySecret map[string]*certManagerCRMeta,
) {
	activeBindings := CollectSiteCertBindings(namespace, releaseName, sites, true)
	allActiveSecrets := ExtractBoundSecretNames(activeBindings)
	if len(allActiveSecrets) == 0 {
		return
	}
	cmBoundSet := make(map[string]bool, len(allActiveSecrets))
	for _, secName := range allActiveSecrets {
		if _, ok := cmBySecret[namespace+"/"+secName]; ok {
			cmBoundSet[secName] = true
		}
	}
	if len(cmBoundSet) == 0 {
		return
	}

	ds, err := findNginxProxyDaemonSet(ctx, client, namespace, releaseName)
	if err != nil || ds == nil {
		return
	}
	if ds.Annotations != nil && ds.Annotations[NginxTLSAutoReloadAnnotation] == "false" {
		return
	}

	// 单次拉取并预校验全部活动绑定 Secret，消除校验与算指纹之间的 TOCTOU 窗口
	fetched := make(map[string]*corev1.Secret, len(allActiveSecrets))
	gCtx, gCancel := context.WithTimeout(ctx, nginxCertListTimeout)
	for _, secName := range allActiveSecrets {
		sec, gErr := client.CoreV1().Secrets(namespace).Get(gCtx, secName, metav1.GetOptions{})
		if gErr != nil {
			gCancel()
			logger.Warn("[NginxCertWatcher] 获取受管 Secret %s/%s 失败: %v", namespace, secName, gErr)
			return
		}
		if _, vErr := ValidateTLSSecretPair(sec); vErr != nil {
			gCancel()
			logger.Warn("[NginxCertWatcher] Secret %s/%s 证书私钥校验未通过，跳过本次重载: %v", namespace, secName, vErr)
			return
		}
		fetched[secName] = sec
	}
	gCancel()

	currentFP, _ := fingerprintFromSecrets(allActiveSecrets, fetched)
	_, cmLatest := fingerprintFromSecrets(sortedMapKeysBool(cmBoundSet), fetched)
	if currentFP == "" {
		return
	}
	observedFP := ""
	if ds.Annotations != nil {
		observedFP = strings.TrimSpace(ds.Annotations[NginxTLSObservedFingerprintAnnotation])
	}
	if observedFP == "" && ds.Spec.Template.Annotations != nil {
		observedFP = strings.TrimSpace(ds.Spec.Template.Annotations[NginxTLSFingerprintAnnotation])
	}
	if observedFP == currentFP {
		return
	}

	oldestStart, hasRunning := findOldestRunningPodStartTime(ctx, client, namespace, releaseName, ds)
	if observedFP == "" {
		// 若无 Running Pod 或无法确认 cert-manager 证书更新时间，延迟到下一轮避免启动期误重启
		if !hasRunning || cmLatest.IsZero() {
			return
		}
		if !cmLatest.After(oldestStart.Add(30 * time.Second)) {
			if pErr := seedDaemonSetObservedFingerprint(ctx, client, namespace, ds.Name, currentFP); pErr != nil {
				logger.Warn("[NginxCertWatcher] 写入首次观测基线指纹失败 (%s/%s): %v", namespace, ds.Name, pErr)
			} else {
				logger.Info("[NginxCertWatcher] 已完成首次静默基线播种: cluster=%s ds=%s/%s", cluster, namespace, ds.Name)
			}
			return
		}
	} else if len(cmBoundSet) < len(allActiveSecrets) {
		// 混合绑定场景：仅当 cert-manager 托管证书自身更新晚于 DaemonSet 上次重启/最老 Pod 启动时间时才自动重载
		var baselineTime time.Time
		if hasRunning {
			baselineTime = oldestStart
		}
		if ds.Spec.Template.Annotations != nil {
			if restartedRaw := strings.TrimSpace(ds.Spec.Template.Annotations["kubectl.kubernetes.io/restartedAt"]); restartedRaw != "" {
				if restartedAt, pErr := time.Parse(time.RFC3339, restartedRaw); pErr == nil && restartedAt.After(baselineTime) {
					baselineTime = restartedAt
				}
			}
		}
		if baselineTime.IsZero() || cmLatest.IsZero() || !cmLatest.After(baselineTime.Add(time.Second)) {
			return
		}
	}

	if _, rErr := nginxCertReloadDSFn(ctx, svc, cluster, namespace, releaseName, currentFP); rErr != nil {
		logger.Warn("[NginxCertWatcher] 证书轮换零中断重载失败 (%s/%s): %v", namespace, releaseName, rErr)
		return
	}
	logger.Info("[NginxCertWatcher] 检测到 cert-manager 证书轮换并已触发零中断滚动重载: cluster=%s release=%s/%s", cluster, namespace, releaseName)
}

func fingerprintFromSecrets(names []string, fetched map[string]*corev1.Secret) (string, time.Time) {
	sorted := normalizeUniqueStrings(names)
	if len(sorted) == 0 {
		return "", time.Time{}
	}
	h := sha256.New()
	var latest time.Time
	for _, name := range sorted {
		sec := fetched[name]
		if sec == nil {
			continue
		}
		fmt.Fprintf(h, "%s:%x:%x\n", name, sha256.Sum256(sec.Data["tls.crt"]), sha256.Sum256(sec.Data["tls.key"]))
		if ts := secretLatestUpdatedTime(sec); ts.After(latest) {
			latest = ts
		}
	}
	return hex.EncodeToString(h.Sum(nil)), latest
}

func sortedMapKeysBool(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func seedDaemonSetObservedFingerprint(ctx context.Context, client kubernetes.Interface, namespace, dsName, fingerprint string) error {
	patch := []byte(`{"metadata":{"annotations":{"` + NginxTLSObservedFingerprintAnnotation + `":"` + fingerprint + `"}}}`)
	pCtx, cancel := context.WithTimeout(ctx, nginxCertOpTimeout)
	defer cancel()
	_, err := client.AppsV1().DaemonSets(namespace).Patch(pCtx, dsName, types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}
