package service

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
	"k8s.io/utils/pointer"
	syaml "sigs.k8s.io/yaml"
)

const (
	k8sAgentFieldManager = "kubea-agent"
	maxPreviewDiffBytes  = 6144
	maxRolloutWaitSec    = 90
)

var k8sApplyClientFactory = func(cluster string) (dynamic.Interface, meta.RESTMapper, error) {
	return Apply.newApplyClients(cluster)
}

func (s *AgentService) registerK8sWriteTools() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "get_secret_metadata",
		Description: "只读查询 Secret 元数据与键名列表（调用脱敏接口，绝不返回任何 Secret 明文值）。" +
			"需修改 Secret 时请先用本工具确认现有键名，再调用 k8s_prepare_secret_update。",
	}, s.toolGetSecretMetadata)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "k8s_rollout_restart",
		Description: "对指定工作负载（Deployment / StatefulSet / DaemonSet）触发滚动重启（kubectl.kubernetes.io/restartedAt）。" +
			"支持可选 wait_ready_seconds（0-90）等待副本就绪；自动拦截 KubeZhiwei 自保护对象并提示系统命名空间与 Helm/ArgoCD/Flux 漂移风险。",
	}, s.toolK8sRolloutRestart)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "k8s_scale_workload",
		Description: "调整指定 Deployment 或 StatefulSet 的副本数（replicas >= 0）。" +
			"自动检测关联 HPA 并给出覆盖提示，自动拦截 KubeZhiwei 自保护对象。",
	}, s.toolK8sScaleWorkload)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "k8s_rollback_workload",
		Description: "将 Deployment 回滚到指定或上一历史 ReplicaSet 版本，返回版本镜像变更与模板 diff。" +
			"自动拦截 KubeZhiwei 自保护对象。",
	}, s.toolK8sRollbackWorkload)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "k8s_delete_pod",
		Description: "删除指定 Pod 以触发重建或清理异常副本。硬拦截 KubeZhiwei 自保护 Pod、OOM 隔离抓包中（kubea.io/oom-dump=quarantined）Pod 与静态镜像 Pod；" +
			"对无上级控制器的裸 Pod 会给出不可自愈告警。",
	}, s.toolK8sDeletePod)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "k8s_patch_configmap",
		Description: "按 set_keys / delete_keys 增量更新 ConfigMap（不覆写未提及的键）。执行前进行 DryRun=All 校验与统一 diff 预览，" +
			"自动拦截 immutable 与 KubeZhiwei 自保护 ConfigMap。",
	}, s.toolK8sPatchConfigmap)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "k8s_apply_yaml",
		Description: "以 Server-Side Apply（FieldManager=kubea-agent）应用多文档 YAML。在写入前整批预检并 DryRun=All：" +
			"硬拦截高危控制面组/Node、KubeZhiwei 自保护对象与 Secret（Secret 请改用 k8s_prepare_secret_update），并逐文档校验集群/命名空间 RBAC。",
	}, s.toolK8sApplyYaml)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: "k8s_prepare_secret_update",
		Description: "带外零明文 Secret 更新工具。调用时会在控制台弹出安全表单，由操作员直接填写密钥并直写 K8s，大模型全程零接触明文；" +
			"系统自动注入一次性 ticket_id 回执并核销。",
	}, s.toolK8sPrepareSecretUpdate)
}

// ----- 输入结构 -----

type agentGetSecretMetadataInput struct {
	Cluster   string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace string `json:"namespace" jsonschema:"Secret 所在命名空间，必填"`
	Name      string `json:"name" jsonschema:"Secret 名称，必填"`
}

type agentK8sRolloutRestartInput struct {
	Cluster          string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace        string `json:"namespace" jsonschema:"目标命名空间，必填"`
	Kind             string `json:"kind" jsonschema:"工作负载类型：Deployment / StatefulSet / DaemonSet，必填"`
	Name             string `json:"name" jsonschema:"工作负载名称，必填"`
	WaitReadySeconds int    `json:"wait_ready_seconds,omitempty" jsonschema:"可选：触发重启后等待就绪的最长秒数（0-90，默认 0 不等待）"`
	Reason           string `json:"reason,omitempty" jsonschema:"变更原因说明"`
}

type agentK8sScaleWorkloadInput struct {
	Cluster   string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace string `json:"namespace" jsonschema:"目标命名空间，必填"`
	Kind      string `json:"kind" jsonschema:"工作负载类型：Deployment / StatefulSet，必填"`
	Name      string `json:"name" jsonschema:"工作负载名称，必填"`
	Replicas  *int32 `json:"replicas" jsonschema:"目标副本数（非负整数），必填"`
	Reason    string `json:"reason,omitempty" jsonschema:"扩缩容原因说明"`
}

type agentK8sRollbackWorkloadInput struct {
	Cluster        string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace      string `json:"namespace" jsonschema:"目标命名空间，必填"`
	Kind           string `json:"kind,omitempty" jsonschema:"工作负载类型（当前支持 Deployment，默认 Deployment）"`
	Name           string `json:"name" jsonschema:"Deployment 名称，必填"`
	TargetRevision int64  `json:"target_revision,omitempty" jsonschema:"可选：目标历史版本号（不填则自动回滚至上一版本）"`
	Reason         string `json:"reason,omitempty" jsonschema:"回滚原因说明"`
}

type agentK8sDeletePodInput struct {
	Cluster            string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace          string `json:"namespace" jsonschema:"Pod 所在命名空间，必填"`
	Name               string `json:"name" jsonschema:"Pod 名称，必填"`
	GracePeriodSeconds *int64 `json:"grace_period_seconds,omitempty" jsonschema:"可选：优雅终止宽限期（秒，非负整数）"`
	Reason             string `json:"reason,omitempty" jsonschema:"删除原因说明"`
}

type agentK8sPatchConfigmapInput struct {
	Cluster    string            `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace  string            `json:"namespace" jsonschema:"ConfigMap 所在命名空间，必填"`
	Name       string            `json:"name" jsonschema:"ConfigMap 名称，必填"`
	SetKeys    map[string]string `json:"set_keys,omitempty" jsonschema:"要新增或更新的键值映射"`
	DeleteKeys []string          `json:"delete_keys,omitempty" jsonschema:"要删除的键名列表"`
	Reason     string            `json:"reason,omitempty" jsonschema:"变更原因说明"`
}

type agentK8sApplyYamlInput struct {
	Cluster          string `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Yaml             string `json:"yaml" jsonschema:"多文档 YAML 内容（--- 分隔），必填"`
	DefaultNamespace string `json:"default_namespace,omitempty" jsonschema:"可选：未显式声明 metadata.namespace 的命名空间级资源默认落盘命名空间"`
	Reason           string `json:"reason,omitempty" jsonschema:"应用变更原因说明"`
}

type agentK8sPrepareSecretUpdateInput struct {
	Cluster         string   `json:"cluster,omitempty" jsonschema:"可选：目标集群名（缺省使用会话绑定集群）"`
	Namespace       string   `json:"namespace" jsonschema:"Secret 所在命名空间，必填"`
	Name            string   `json:"name" jsonschema:"Secret 名称，必填"`
	Keys            []string `json:"keys" jsonschema:"需要操作员在控制台安全表单中填写或更新的键名列表（禁止传递明文值），必填"`
	FormatHint      string   `json:"format_hint,omitempty" jsonschema:"可选：值格式提示（如 env/pem/json/password）"`
	CreateIfMissing bool     `json:"create_if_missing,omitempty" jsonschema:"当目标 Secret 不存在时是否允许创建，默认 false"`
	Reason          string   `json:"reason,omitempty" jsonschema:"变更原因说明"`
	TicketID        string   `json:"ticket_id,omitempty" jsonschema:"由控制台安全表单提交后系统自动注入的一次性回执票据 ID"`
}

// ----- 1. get_secret_metadata -----

func (s *AgentService) toolGetSecretMetadata(ctx context.Context, _ *mcp.CallToolRequest, in agentGetSecretMetadataInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "get_secret_metadata", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	ns := strings.TrimSpace(in.Namespace)
	name := strings.TrimSpace(in.Name)
	if ns == "" || name == "" {
		return agentToolError("参数缺失：namespace 与 name 均为必填")
	}
	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}
	info, err := Secret.GetSecretDetail(client, name, ns)
	if err != nil {
		return agentToolError("查询 Secret 元数据失败: %v", err)
	}
	keys := info.Keys
	if keys == nil {
		keys = []string{}
	}
	meta := metav1.ObjectMeta{Name: info.Name, Namespace: info.Namespace, Labels: info.Labels, Annotations: info.Annotations}
	return s.toolResult(map[string]any{
		"cluster":            dec.EffCluster,
		"namespace":          info.Namespace,
		"name":               info.Name,
		"type":               info.Type,
		"keys":               keys,
		"creation_timestamp": info.CreationTimestamp,
		"labels":             info.Labels,
		"annotations":        info.Annotations,
		"system_namespace":   isInteractiveHighRiskNamespace(ns),
		"managed_by":         detectManagedByDrift(meta),
		"note":               "仅返回 Secret 元数据与键名，绝不返回任何明文值；如需修改请使用 k8s_prepare_secret_update",
	})
}

// ----- 2. k8s_rollout_restart -----

func (s *AgentService) toolK8sRolloutRestart(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sRolloutRestartInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "k8s_rollout_restart", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	ns := strings.TrimSpace(in.Namespace)
	name := strings.TrimSpace(in.Name)
	if ns == "" || name == "" {
		return agentToolError("参数缺失：namespace 与 name 均为必填")
	}
	kind, err := normalizeK8sWorkloadKind(in.Kind, true)
	if err != nil {
		return agentToolError("%s", err.Error())
	}
	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}

	kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	objMeta, err := checkWorkloadSelfProtectedAndMeta(kctx, client, kind, ns, name)
	if err != nil {
		return agentToolError("%s", err.Error())
	}

	startedAt := time.Now()
	restartedAt := startedAt.UTC().Format(time.RFC3339)
	attrAnn := buildAgentK8sAttributionAnnotations(dec)
	tplAnn := mergeK8sAnnotations(map[string]string{"kubectl.kubernetes.io/restartedAt": restartedAt}, attrAnn)
	patchBytes, _ := json.Marshal(map[string]any{
		"metadata": map[string]any{"annotations": attrAnn},
		"spec": map[string]any{
			"template": map[string]any{
				"metadata": map[string]any{
					"annotations": tplAnn,
				},
			},
		},
	})
	if err := verifyInteractiveWriteTurnLease(kctx, dec.Scope, "k8s_rollout_restart"); err != nil {
		return agentToolError("%s", err.Error())
	}
	if err := s.runToolWrite(kctx, dec, ActionKindK8sWrite, "k8s_rollout_restart", []string{kind, ns, name}, func() error {
		return patchWorkloadRaw(kctx, client, kind, ns, name, patchBytes, false)
	}); err != nil {
		recordMCPToolPlatformAudit(ctx, dec, "k8s_rollout_restart", "POST", "AI 滚动重启 "+kind, kind, ns, name, 500, startedAt)
		return agentToolError("滚动重启 %s %s/%s 失败: %v", kind, ns, name, err)
	}
	recordMCPToolPlatformAudit(ctx, dec, "k8s_rollout_restart", "POST", "AI 滚动重启 "+kind, kind, ns, name, 200, startedAt)

	waitSec := in.WaitReadySeconds
	if waitSec < 0 {
		waitSec = 0
	}
	if waitSec > maxRolloutWaitSec {
		waitSec = maxRolloutWaitSec
	}
	ready := false
	readyDetail := "已触发滚动重启（未等待就绪）"
	waitedSec := 0
	if waitSec > 0 {
		ready, readyDetail, waitedSec = waitForWorkloadReady(ctx, client, kind, ns, name, time.Duration(waitSec)*time.Second)
	}

	managedBy := detectManagedByDrift(objMeta)
	return s.toolResult(map[string]any{
		"cluster":          dec.EffCluster,
		"namespace":        ns,
		"kind":             kind,
		"name":             name,
		"restarted_at":     restartedAt,
		"ready":            ready,
		"ready_detail":     readyDetail,
		"waited_seconds":   waitedSec,
		"system_namespace": isInteractiveHighRiskNamespace(ns),
		"managed_by":       managedBy,
		"warnings":         buildInteractiveWarnings(ns, managedBy),
	})
}

func checkWorkloadSelfProtectedAndMeta(ctx context.Context, client kubernetes.Interface, kind, ns, name string) (metav1.ObjectMeta, error) {
	switch kind {
	case "Deployment":
		d, err := client.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return metav1.ObjectMeta{}, fmt.Errorf("获取 Deployment %s/%s 失败: %w", ns, name, err)
		}
		if isProtectedKubeaObjectMeta(d.Labels, d.Spec.Template.Labels) {
			return metav1.ObjectMeta{}, fmt.Errorf("安全策略拦截: 禁止操作带 kubea 自保护标签的 Deployment (%s/%s)", ns, name)
		}
		return d.ObjectMeta, nil
	case "StatefulSet":
		sts, err := client.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return metav1.ObjectMeta{}, fmt.Errorf("获取 StatefulSet %s/%s 失败: %w", ns, name, err)
		}
		if isProtectedKubeaObjectMeta(sts.Labels, sts.Spec.Template.Labels) {
			return metav1.ObjectMeta{}, fmt.Errorf("安全策略拦截: 禁止操作带 kubea 自保护标签的 StatefulSet (%s/%s)", ns, name)
		}
		return sts.ObjectMeta, nil
	case "DaemonSet":
		ds, err := client.AppsV1().DaemonSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return metav1.ObjectMeta{}, fmt.Errorf("获取 DaemonSet %s/%s 失败: %w", ns, name, err)
		}
		if isProtectedKubeaObjectMeta(ds.Labels, ds.Spec.Template.Labels) {
			return metav1.ObjectMeta{}, fmt.Errorf("安全策略拦截: 禁止操作带 kubea 自保护标签的 DaemonSet (%s/%s)", ns, name)
		}
		return ds.ObjectMeta, nil
	default:
		return metav1.ObjectMeta{}, fmt.Errorf("不支持的工作负载类型: %s", kind)
	}
}

func patchWorkloadRaw(ctx context.Context, client kubernetes.Interface, kind, ns, name string, patchBytes []byte, dryRun bool) error {
	opts := metav1.PatchOptions{}
	if dryRun {
		opts.DryRun = []string{metav1.DryRunAll}
	}
	switch kind {
	case "Deployment":
		_, err := client.AppsV1().Deployments(ns).Patch(ctx, name, types.StrategicMergePatchType, patchBytes, opts)
		return err
	case "StatefulSet":
		_, err := client.AppsV1().StatefulSets(ns).Patch(ctx, name, types.StrategicMergePatchType, patchBytes, opts)
		return err
	case "DaemonSet":
		_, err := client.AppsV1().DaemonSets(ns).Patch(ctx, name, types.StrategicMergePatchType, patchBytes, opts)
		return err
	default:
		return fmt.Errorf("不支持的工作负载类型: %s", kind)
	}
}

func waitForWorkloadReady(ctx context.Context, client kubernetes.Interface, kind, ns, name string, timeout time.Duration) (bool, string, int) {
	start := time.Now()
	deadline := start.Add(timeout)
	lastDetail := "等待副本就绪"
	for {
		kctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		passed, detail := checkWorkloadReadyOnce(kctx, client, RemediationAction{
			Namespace:     ns,
			OwnerWorkload: kind + "/" + name,
		}, "")
		cancel()
		lastDetail = detail
		if passed {
			return true, detail, int(time.Since(start).Seconds())
		}
		if time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return false, "等待被取消: " + lastDetail, int(time.Since(start).Seconds())
		case <-time.After(2 * time.Second):
		}
	}
	return false, lastDetail, int(time.Since(start).Seconds())
}

// ----- 3. k8s_scale_workload -----

func (s *AgentService) toolK8sScaleWorkload(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sScaleWorkloadInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "k8s_scale_workload", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	ns := strings.TrimSpace(in.Namespace)
	name := strings.TrimSpace(in.Name)
	if ns == "" || name == "" || in.Replicas == nil || *in.Replicas < 0 {
		return agentToolError("参数非法：namespace、name 必填且 replicas >= 0")
	}
	kind, err := normalizeK8sWorkloadKind(in.Kind, false)
	if err != nil {
		return agentToolError("%s", err.Error())
	}
	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}

	kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	objMeta, curReplicas, hpaWarning, err := inspectScaleTarget(kctx, client, kind, ns, name)
	if err != nil {
		return agentToolError("%s", err.Error())
	}

	startedAt := time.Now()
	patchBytes, _ := json.Marshal(map[string]any{
		"metadata": map[string]any{"annotations": buildAgentK8sAttributionAnnotations(dec)},
		"spec":     map[string]any{"replicas": *in.Replicas},
	})
	if err := verifyInteractiveWriteTurnLease(kctx, dec.Scope, "k8s_scale_workload"); err != nil {
		return agentToolError("%s", err.Error())
	}
	if err := s.runToolWrite(kctx, dec, ActionKindK8sWrite, "k8s_scale_workload", []any{kind, ns, name, *in.Replicas}, func() error {
		return patchWorkloadRaw(kctx, client, kind, ns, name, patchBytes, false)
	}); err != nil {
		recordMCPToolPlatformAudit(ctx, dec, "k8s_scale_workload", "POST", "AI 扩缩容 "+kind, kind, ns, name, 500, startedAt)
		return agentToolError("扩缩容 %s %s/%s 失败: %v", kind, ns, name, err)
	}
	recordMCPToolPlatformAudit(ctx, dec, "k8s_scale_workload", "POST", "AI 扩缩容 "+kind, kind, ns, name, 200, startedAt)

	managedBy := detectManagedByDrift(objMeta)
	return s.toolResult(map[string]any{
		"cluster":          dec.EffCluster,
		"namespace":        ns,
		"kind":             kind,
		"name":             name,
		"from_replicas":    curReplicas,
		"to_replicas":      *in.Replicas,
		"system_namespace": isInteractiveHighRiskNamespace(ns),
		"managed_by":       managedBy,
		"warnings":         buildInteractiveWarnings(ns, managedBy, hpaWarning),
	})
}

func inspectScaleTarget(ctx context.Context, client kubernetes.Interface, kind, ns, name string) (metav1.ObjectMeta, int32, string, error) {
	var (
		meta        metav1.ObjectMeta
		curReplicas int32 = 1
	)
	switch kind {
	case "Deployment":
		d, err := client.AppsV1().Deployments(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return meta, 0, "", fmt.Errorf("获取 Deployment %s/%s 失败: %w", ns, name, err)
		}
		if isProtectedKubeaObjectMeta(d.Labels, d.Spec.Template.Labels) {
			return meta, 0, "", fmt.Errorf("安全策略拦截: 禁止操作带 kubea 自保护标签的 Deployment (%s/%s)", ns, name)
		}
		meta = d.ObjectMeta
		if d.Spec.Replicas != nil {
			curReplicas = *d.Spec.Replicas
		}
	case "StatefulSet":
		sts, err := client.AppsV1().StatefulSets(ns).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return meta, 0, "", fmt.Errorf("获取 StatefulSet %s/%s 失败: %w", ns, name, err)
		}
		if isProtectedKubeaObjectMeta(sts.Labels, sts.Spec.Template.Labels) {
			return meta, 0, "", fmt.Errorf("安全策略拦截: 禁止操作带 kubea 自保护标签的 StatefulSet (%s/%s)", ns, name)
		}
		meta = sts.ObjectMeta
		if sts.Spec.Replicas != nil {
			curReplicas = *sts.Spec.Replicas
		}
	default:
		return meta, 0, "", fmt.Errorf("不支持扩缩容的工作负载类型: %s", kind)
	}
	hpaWarning := findMatchingHPAWarning(ctx, client, kind, ns, name)
	return meta, curReplicas, hpaWarning, nil
}

func findMatchingHPAWarning(ctx context.Context, client kubernetes.Interface, kind, ns, name string) string {
	hpaList, err := client.AutoscalingV2().HorizontalPodAutoscalers(ns).List(ctx, metav1.ListOptions{})
	if err != nil || hpaList == nil {
		return ""
	}
	for _, hpa := range hpaList.Items {
		ref := hpa.Spec.ScaleTargetRef
		if strings.EqualFold(ref.Kind, kind) && ref.Name == name {
			var minRep int32 = 1
			if hpa.Spec.MinReplicas != nil {
				minRep = *hpa.Spec.MinReplicas
			}
			return fmt.Sprintf("检测到关联 HPA(%s, min=%d, max=%d)，手动扩缩容副本数可能被 HPA 控制器覆盖", hpa.Name, minRep, hpa.Spec.MaxReplicas)
		}
	}
	return ""
}

// ----- 4. k8s_rollback_workload -----

func (s *AgentService) toolK8sRollbackWorkload(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sRollbackWorkloadInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "k8s_rollback_workload", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	ns := strings.TrimSpace(in.Namespace)
	name := strings.TrimSpace(in.Name)
	if ns == "" || name == "" {
		return agentToolError("参数缺失：namespace 与 name 均为必填")
	}
	kind := strings.TrimSpace(in.Kind)
	if kind != "" && !strings.EqualFold(kind, "deployment") && !strings.EqualFold(kind, "deploy") {
		return agentToolError("k8s_rollback_workload 当前仅支持 Deployment（收到 %q）", kind)
	}
	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}

	deploy, prevRS, fromRev, toRev, fromImg, toImg, diffText, err := prepareDeploymentRollback(ctx, client, ns, name, in.TargetRevision)
	if err != nil {
		return agentToolError("%s", err.Error())
	}

	startedAt := time.Now()
	attrAnn := buildAgentK8sAttributionAnnotations(dec)
	err = s.runToolWrite(ctx, dec, ActionKindK8sWrite, "k8s_rollback_workload", []any{ns, name, in.TargetRevision}, func() error {
		return retry.RetryOnConflict(retry.DefaultRetry, func() error {
			cur, gerr := getDeploymentWithTimeout(ctx, client, ns, name)
			if gerr != nil {
				return gerr
			}
			if isProtectedKubeaObjectMeta(cur.Labels, cur.Spec.Template.Labels) {
				return fmt.Errorf("安全策略拦截: 禁止回滚带 kubea 自保护标签的 Deployment (%s/%s)", ns, name)
			}
			tpl := *prevRS.Spec.Template.DeepCopy()
			if tpl.Labels != nil {
				delete(tpl.Labels, "pod-template-hash")
			}
			cur.Annotations = mergeK8sAnnotations(cur.Annotations, attrAnn)
			cur.Spec.Template = tpl
			uctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			if err := verifyInteractiveWriteTurnLease(uctx, dec.Scope, "k8s_rollback_workload"); err != nil {
				return err
			}
			_, uerr := client.AppsV1().Deployments(ns).Update(uctx, cur, metav1.UpdateOptions{})
			return uerr
		})
	})
	if err != nil {
		recordMCPToolPlatformAudit(ctx, dec, "k8s_rollback_workload", "POST", "AI 回滚 Deployment", "Deployment", ns, name, 500, startedAt)
		return agentToolError("回滚 Deployment %s/%s 失败: %v", ns, name, err)
	}
	recordMCPToolPlatformAudit(ctx, dec, "k8s_rollback_workload", "POST", "AI 回滚 Deployment", "Deployment", ns, name, 200, startedAt)

	managedBy := detectManagedByDrift(deploy.ObjectMeta)
	return s.toolResult(map[string]any{
		"cluster":          dec.EffCluster,
		"namespace":        ns,
		"kind":             "Deployment",
		"name":             name,
		"from_revision":    fromRev,
		"to_revision":      toRev,
		"from_image":       fromImg,
		"to_image":         toImg,
		"diff":             diffText,
		"system_namespace": isInteractiveHighRiskNamespace(ns),
		"managed_by":       managedBy,
		"warnings":         buildInteractiveWarnings(ns, managedBy),
	})
}

func prepareDeploymentRollback(ctx context.Context, client kubernetes.Interface, ns, name string, wantRev int64) (*appsv1.Deployment, *appsv1.ReplicaSet, int64, int64, string, string, string, error) {
	kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	deploy, err := client.AppsV1().Deployments(ns).Get(kctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, nil, 0, 0, "", "", "", fmt.Errorf("获取 Deployment %s/%s 失败: %w", ns, name, err)
	}
	if isProtectedKubeaObjectMeta(deploy.Labels, deploy.Spec.Template.Labels) {
		return nil, nil, 0, 0, "", "", "", fmt.Errorf("安全策略拦截: 禁止操作带 kubea 自保护标签的 Deployment (%s/%s)", ns, name)
	}
	curRev, _ := strconv.ParseInt(strings.TrimSpace(deploy.Annotations["deployment.kubernetes.io/revision"]), 10, 64)
	prevRS, targetRev, err := findPreviousReplicaSet(ctx, client, deploy, wantRev)
	if err != nil {
		return nil, nil, 0, 0, "", "", "", err
	}
	if curRev > 0 && targetRev == curRev {
		return nil, nil, 0, 0, "", "", "", fmt.Errorf("目标版本 #%d 已是当前运行版本", targetRev)
	}
	fromImg, toImg := diffPodTemplateImages(deploy.Spec.Template.Spec, prevRS.Spec.Template.Spec)
	beforeYAML, _ := syaml.Marshal(deploy.Spec.Template.Spec)
	afterYAML, _ := syaml.Marshal(prevRS.Spec.Template.Spec)
	diffText := truncatePreviewDiff(UnifiedTextDiff(
		fmt.Sprintf("revision-%d", curRev),
		fmt.Sprintf("revision-%d", targetRev),
		string(beforeYAML),
		string(afterYAML),
	))
	return deploy, prevRS, curRev, targetRev, fromImg, toImg, diffText, nil
}

// ----- 5. k8s_delete_pod -----

func (s *AgentService) toolK8sDeletePod(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sDeletePodInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "k8s_delete_pod", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	ns := strings.TrimSpace(in.Namespace)
	name := strings.TrimSpace(in.Name)
	if ns == "" || name == "" {
		return agentToolError("参数缺失：namespace 与 name 均为必填")
	}
	if in.GracePeriodSeconds != nil && *in.GracePeriodSeconds < 0 {
		return agentToolError("参数非法：grace_period_seconds 不能小于 0")
	}
	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}

	kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	pod, barePod, ownerLabel, extraWarn, err := inspectDeletePodTarget(kctx, client, ns, name)
	if err != nil {
		return agentToolError("%s", err.Error())
	}

	delOpts := metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &pod.UID},
	}
	if in.GracePeriodSeconds != nil {
		gp := *in.GracePeriodSeconds
		delOpts.GracePeriodSeconds = &gp
	}
	startedAt := time.Now()
	if err := verifyInteractiveWriteTurnLease(kctx, dec.Scope, "k8s_delete_pod"); err != nil {
		return agentToolError("%s", err.Error())
	}
	if err := s.runToolWrite(kctx, dec, ActionKindK8sWrite, "k8s_delete_pod", []string{ns, name}, func() error {
		return client.CoreV1().Pods(ns).Delete(kctx, name, delOpts)
	}); err != nil {
		recordMCPToolPlatformAudit(ctx, dec, "k8s_delete_pod", "DELETE", "AI 删除 Pod", "Pod", ns, name, 500, startedAt)
		return agentToolError("删除 Pod %s/%s 失败: %v", ns, name, err)
	}
	recordMCPToolPlatformAudit(ctx, dec, "k8s_delete_pod", "DELETE", "AI 删除 Pod", "Pod", ns, name, 200, startedAt)

	managedBy := detectManagedByDrift(pod.ObjectMeta)
	return s.toolResult(map[string]any{
		"cluster":          dec.EffCluster,
		"namespace":        ns,
		"name":             name,
		"deleted":          true,
		"owner":            ownerLabel,
		"bare_pod":         barePod,
		"system_namespace": isInteractiveHighRiskNamespace(ns),
		"managed_by":       managedBy,
		"warnings":         buildInteractiveWarnings(ns, managedBy, extraWarn),
	})
}

func inspectDeletePodTarget(ctx context.Context, client kubernetes.Interface, ns, name string) (*corev1.Pod, bool, string, string, error) {
	pod, err := client.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, false, "", "", fmt.Errorf("获取 Pod %s/%s 失败: %w", ns, name, err)
	}
	if isProtectedKubeaObjectMeta(pod.Labels) {
		return nil, false, "", "", fmt.Errorf("安全策略拦截: 禁止删除带 kubea 自保护标签的 Pod (%s/%s)", ns, name)
	}
	if pod.Labels[oomDumpQuarantineLabel] == oomDumpQuarantineValue {
		return nil, false, "", "", fmt.Errorf("安全策略拦截: Pod %s/%s 正在执行 OOM 隔离抓包（%s=%s），禁止删除", ns, name, oomDumpQuarantineLabel, oomDumpQuarantineValue)
	}
	if pod.Annotations["kubernetes.io/config.mirror"] != "" {
		return nil, false, "", "", fmt.Errorf("安全策略拦截: 静态镜像 Pod (%s/%s) 受系统保护，禁止删除", ns, name)
	}
	ctrl := metav1.GetControllerOf(pod)
	if ctrl == nil {
		return pod, true, "", "该 Pod 无上级控制器（裸 Pod），删除后将不会自动重建", nil
	}
	return pod, false, ctrl.Kind + "/" + ctrl.Name, "", nil
}

// ----- 6. k8s_patch_configmap -----

func (s *AgentService) toolK8sPatchConfigmap(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sPatchConfigmapInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "k8s_patch_configmap", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	ns := strings.TrimSpace(in.Namespace)
	name := strings.TrimSpace(in.Name)
	if ns == "" || name == "" {
		return agentToolError("参数缺失：namespace 与 name 均为必填")
	}
	if len(in.SetKeys) == 0 && len(in.DeleteKeys) == 0 {
		return agentToolError("参数缺失：set_keys 与 delete_keys 不能同时为空")
	}
	client, err := dec.k8sClient()
	if err != nil || client == nil {
		return agentToolError("获取集群客户端失败: %v", err)
	}

	kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	prep, err := prepareConfigMapPatch(kctx, client, ns, name, in.SetKeys, in.DeleteKeys)
	if err != nil {
		return agentToolError("%s", err.Error())
	}
	if !prep.DryRunOK {
		return agentToolError("ConfigMap DryRun 校验失败: %s", prep.DryRunError)
	}
	startedAt := time.Now()
	prep.Updated.Annotations = mergeK8sAnnotations(prep.Updated.Annotations, buildAgentK8sAttributionAnnotations(dec))
	if err := verifyInteractiveWriteTurnLease(kctx, dec.Scope, "k8s_patch_configmap"); err != nil {
		return agentToolError("%s", err.Error())
	}
	if err := s.runToolWrite(kctx, dec, ActionKindK8sWrite, "k8s_patch_configmap", []any{ns, name, prep.Updated.Data}, func() error {
		_, updateErr := client.CoreV1().ConfigMaps(ns).Update(kctx, prep.Updated, metav1.UpdateOptions{})
		return updateErr
	}); err != nil {
		recordMCPToolPlatformAudit(ctx, dec, "k8s_patch_configmap", "POST", "AI 更新 ConfigMap", "ConfigMap", ns, name, 500, startedAt)
		return agentToolError("更新 ConfigMap %s/%s 失败: %v", ns, name, err)
	}
	recordMCPToolPlatformAudit(ctx, dec, "k8s_patch_configmap", "POST", "AI 更新 ConfigMap", "ConfigMap", ns, name, 200, startedAt)

	return s.toolResult(map[string]any{
		"cluster":          dec.EffCluster,
		"namespace":        ns,
		"name":             name,
		"updated":          true,
		"keys_updated":     prep.KeysUpdated,
		"keys_deleted":     prep.KeysDeleted,
		"diff":             prep.Diff,
		"system_namespace": isInteractiveHighRiskNamespace(ns),
		"managed_by":       prep.ManagedBy,
		"warnings":         buildInteractiveWarnings(ns, prep.ManagedBy),
	})
}

type preparedConfigMapPatch struct {
	Updated     *corev1.ConfigMap
	KeysUpdated []string
	KeysDeleted []string
	Diff        string
	ManagedBy   *K8sManagedByInfo
	DryRunOK    bool
	DryRunError string
}

func prepareConfigMapPatch(ctx context.Context, client kubernetes.Interface, ns, name string, setKeys map[string]string, deleteKeys []string) (*preparedConfigMapPatch, error) {
	cm, err := client.CoreV1().ConfigMaps(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("获取 ConfigMap %s/%s 失败: %w", ns, name, err)
	}
	if isProtectedKubeaObjectMeta(cm.Labels) {
		return nil, fmt.Errorf("安全策略拦截: 禁止修改带 kubea 自保护标签的 ConfigMap (%s/%s)", ns, name)
	}
	if cm.Immutable != nil && *cm.Immutable {
		return nil, fmt.Errorf("安全策略拦截: ConfigMap %s/%s 为 immutable，禁止修改", ns, name)
	}

	beforeData := make(map[string]string, len(cm.Data))
	for k, v := range cm.Data {
		beforeData[k] = v
	}

	updated := cm.DeepCopy()
	if updated.Data == nil {
		updated.Data = make(map[string]string, len(setKeys))
	}
	keysUpdated := make([]string, 0, len(setKeys))
	for k, v := range setKeys {
		updated.Data[k] = v
		keysUpdated = append(keysUpdated, k)
	}
	sort.Strings(keysUpdated)

	keysDeleted := make([]string, 0, len(deleteKeys))
	for _, k := range deleteKeys {
		trimmed := strings.TrimSpace(k)
		if trimmed == "" {
			continue
		}
		if _, exists := updated.Data[trimmed]; exists {
			keysDeleted = append(keysDeleted, trimmed)
		}
		delete(updated.Data, trimmed)
	}
	sort.Strings(keysDeleted)

	beforeYAML, _ := syaml.Marshal(beforeData)
	afterYAML, _ := syaml.Marshal(updated.Data)
	diffText := truncatePreviewDiff(UnifiedTextDiff(
		fmt.Sprintf("configmap/%s (before)", name),
		fmt.Sprintf("configmap/%s (after)", name),
		string(beforeYAML),
		string(afterYAML),
	))

	dryRunOK := true
	dryRunErr := ""
	if _, derr := client.CoreV1().ConfigMaps(ns).Update(ctx, updated, metav1.UpdateOptions{DryRun: []string{metav1.DryRunAll}}); derr != nil {
		dryRunOK = false
		dryRunErr = derr.Error()
	}

	return &preparedConfigMapPatch{
		Updated:     updated,
		KeysUpdated: keysUpdated,
		KeysDeleted: keysDeleted,
		Diff:        diffText,
		ManagedBy:   detectManagedByDrift(cm.ObjectMeta),
		DryRunOK:    dryRunOK,
		DryRunError: dryRunErr,
	}, nil
}

// ----- 7. k8s_apply_yaml -----

func (s *AgentService) toolK8sApplyYaml(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sApplyYamlInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "k8s_apply_yaml", in.Cluster, in.DefaultNamespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if strings.TrimSpace(in.Yaml) == "" {
		return agentToolError("参数缺失：yaml 不能为空")
	}

	kctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	dyn, mapper, err := k8sApplyClientFactory(dec.queryCluster())
	if err != nil {
		return agentToolError("创建集群 Apply 客户端失败: %v", err)
	}

	prep, err := prepareAgentApplyDocs(kctx, dyn, mapper, dec, nil, dec.queryCluster(), in.Yaml, in.DefaultNamespace)
	if err != nil {
		return agentToolError("%s", err.Error())
	}
	if !prep.DryRunOK {
		return agentToolError("YAML DryRun 预检失败（全部文档均未执行）: %s", prep.DryRunError)
	}

	attrAnn := buildAgentK8sAttributionAnnotations(dec)
	results := make([]ApplyResult, 0, len(prep.Docs))
	for _, d := range prep.Docs {
		docStart := time.Now()
		if err := verifyInteractiveWriteTurnLease(kctx, dec.Scope, "k8s_apply_yaml"); err != nil {
			return agentToolError("%s", err.Error())
		}
		patchBytes := d.PatchBytes
		if d.Obj != nil {
			stamped := d.Obj.DeepCopy()
			stamped.SetAnnotations(mergeK8sAnnotations(stamped.GetAnnotations(), attrAnn))
			if b, merr := stamped.MarshalJSON(); merr == nil {
				patchBytes = b
			}
		}
		patchErr := s.runToolWrite(kctx, dec, ActionKindK8sWrite, "k8s_apply_yaml", []any{d.Kind, d.Namespace, d.Obj.GetName(), patchBytes}, func() error {
			_, patchErr := d.RI.Patch(kctx, d.Obj.GetName(), types.ApplyPatchType, patchBytes,
				metav1.PatchOptions{FieldManager: k8sAgentFieldManager, Force: pointer.Bool(true)})
			return patchErr
		})
		if patchErr != nil {
			recordMCPToolPlatformAudit(ctx, dec, "k8s_apply_yaml", "POST", "AI 应用 YAML", d.Kind, d.Namespace, d.Obj.GetName(), 500, docStart)
			results = append(results, ApplyResult{
				Kind:      d.Kind,
				Name:      d.Obj.GetName(),
				Namespace: d.Namespace,
				Action:    "failed",
				Error:     patchErr.Error(),
			})
			continue
		}
		recordMCPToolPlatformAudit(ctx, dec, "k8s_apply_yaml", "POST", "AI 应用 YAML", d.Kind, d.Namespace, d.Obj.GetName(), 200, docStart)
		action := "updated"
		if !d.Exists {
			action = "created"
		}
		results = append(results, ApplyResult{
			Kind:      d.Kind,
			Name:      d.Obj.GetName(),
			Namespace: d.Namespace,
			Action:    action,
		})
	}

	return s.toolResult(map[string]any{
		"cluster":          dec.EffCluster,
		"results":          results,
		"diff":             prep.Diff,
		"system_namespace": prep.SystemNamespace,
		"managed_by":       prep.ManagedBy,
		"warnings":         prep.Warnings,
	})
}

// ----- 8. k8s_prepare_secret_update -----

func (s *AgentService) toolK8sPrepareSecretUpdate(ctx context.Context, _ *mcp.CallToolRequest, in agentK8sPrepareSecretUpdateInput) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, "k8s_prepare_secret_update", in.Cluster, in.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	ns := strings.TrimSpace(in.Namespace)
	name := strings.TrimSpace(in.Name)
	if ns == "" || name == "" {
		return agentToolError("参数缺失：namespace 与 name 均为必填")
	}
	ticketID := strings.TrimSpace(in.TicketID)
	if ticketID == "" {
		return agentToolError("缺少带外 Secret 提交票据 ticket_id；请通过控制台安全表单填写并提交密钥（严禁在对话中传递明文）")
	}

	sessionID := ""
	turnID := ""
	if dec.Scope != nil {
		sessionID = dec.Scope.SessionID
		turnID = dec.Scope.TurnID
	}
	receipt, err := AgentSecretOOB.ConsumeReceiptBound(ctx, ticketID, dec.UserID, sessionID, turnID, MCPToolUseIDFromContext(ctx), dec.EffCluster, ns, name)
	if err != nil {
		return agentToolError("%s", err.Error())
	}
	keysUpdated := receipt.KeysUpdated
	if keysUpdated == nil {
		keysUpdated = []string{}
	}
	keysDeleted := receipt.KeysDeleted
	if keysDeleted == nil {
		keysDeleted = []string{}
	}
	return s.toolResult(map[string]any{
		"ticket_id":        receipt.TicketID,
		"committed":        true,
		"cluster":          receipt.Cluster,
		"namespace":        receipt.Namespace,
		"name":             receipt.Name,
		"keys_updated":     keysUpdated,
		"keys_deleted":     keysDeleted,
		"sha256_prefix":    receipt.SHA256Prefix,
		"system_namespace": isInteractiveHighRiskNamespace(receipt.Namespace),
		"managed_by":       receipt.ManagedBy,
		"warnings":         buildInteractiveWarnings(receipt.Namespace, receipt.ManagedBy),
	})
}
