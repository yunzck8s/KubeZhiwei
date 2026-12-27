package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

const (
	agentSecretTicketTTL  = 10 * time.Minute
	agentSecretReceiptTTL = 5 * time.Minute
)

var (
	ErrK8sOpsForbidden  = errors.New("k8s ops forbidden")
	ErrK8sOpsNotFound   = errors.New("k8s ops not found")
	ErrK8sOpsConflict   = errors.New("k8s ops conflict")
	ErrK8sOpsBadRequest = errors.New("k8s ops bad request")
)

// K8sManagedByInfo 描述资源受外部 GitOps / Helm 托管的漂移告警信息
type K8sManagedByInfo struct {
	Tool    string `json:"tool"`
	Release string `json:"release"`
	Warning string `json:"warning"`
}

// PrepareSecretChangeRequest 带外 Secret 变更准备请求（严禁包含任何明文值）
type PrepareSecretChangeRequest struct {
	SessionID       string   `json:"session_id"`
	TurnID          string   `json:"turn_id"`
	ToolUseID       string   `json:"tool_use_id"`
	Cluster         string   `json:"cluster"`
	Namespace       string   `json:"namespace"`
	Name            string   `json:"name"`
	Keys            []string `json:"keys"`
	FormatHint      string   `json:"format_hint"`
	CreateIfMissing bool     `json:"create_if_missing"`
	Reason          string   `json:"reason"`
}

// PrepareSecretChangeResponse 带外 Secret 变更准备响应（零明文）
type PrepareSecretChangeResponse struct {
	TicketID         string            `json:"ticket_id"`
	ExpiresInSeconds int               `json:"expires_in_seconds"`
	Cluster          string            `json:"cluster"`
	Namespace        string            `json:"namespace"`
	Name             string            `json:"name"`
	Exists           bool              `json:"exists"`
	Immutable        bool              `json:"immutable"`
	SecretType       string            `json:"secret_type"`
	ExistingKeys     []string          `json:"existing_keys"`
	RequestedKeys    []string          `json:"requested_keys"`
	FormatHint       string            `json:"format_hint"`
	SystemNamespace  bool              `json:"system_namespace"`
	RiskLevel        string            `json:"risk_level"`
	RiskReasons      []string          `json:"risk_reasons"`
	ManagedBy        *K8sManagedByInfo `json:"managed_by,omitempty"`
}

// CommitSecretChangeRequest 带外 Secret 变更提交请求（Values 仅在内存直写 K8s，绝不落日志/审计/回执）
type CommitSecretChangeRequest struct {
	TurnID     string            `json:"turn_id"`
	Values     map[string]string `json:"values"`
	DeleteKeys []string          `json:"delete_keys"`
}

// CommitSecretChangeResponse 带外 Secret 变更提交回执（零明文）
type CommitSecretChangeResponse struct {
	TicketID     string            `json:"ticket_id"`
	Committed    bool              `json:"committed"`
	Cluster      string            `json:"cluster"`
	Namespace    string            `json:"namespace"`
	Name         string            `json:"name"`
	KeysUpdated  []string          `json:"keys_updated"`
	KeysDeleted  []string          `json:"keys_deleted"`
	SHA256Prefix string            `json:"sha256_prefix"`
	ManagedBy    *K8sManagedByInfo `json:"managed_by,omitempty"`
}

type agentSecretOOBTicket struct {
	TicketID        string            `json:"ticket_id"`
	UserID          string            `json:"user_id"`
	Actor           string            `json:"actor"`
	SessionID       string            `json:"session_id"`
	TurnID          string            `json:"turn_id"`
	ToolUseID       string            `json:"tool_use_id"`
	Cluster         string            `json:"cluster"`
	Namespace       string            `json:"namespace"`
	Name            string            `json:"name"`
	Keys            []string          `json:"keys"`
	CreateIfMissing bool              `json:"create_if_missing"`
	ManagedBy       *K8sManagedByInfo `json:"managed_by,omitempty"`
	CreatedAt       time.Time         `json:"created_at"`
	ExpiresAt       time.Time         `json:"expires_at"`
}

// AgentSecretOOBReceipt 零明文 Secret 提交回执（供 MCP 工具 k8s_prepare_secret_update 消费）
type AgentSecretOOBReceipt struct {
	TicketID     string            `json:"ticket_id"`
	UserID       string            `json:"user_id"`
	SessionID    string            `json:"session_id"`
	TurnID       string            `json:"turn_id"`
	ToolUseID    string            `json:"tool_use_id"`
	Cluster      string            `json:"cluster"`
	Namespace    string            `json:"namespace"`
	Name         string            `json:"name"`
	KeysUpdated  []string          `json:"keys_updated"`
	KeysDeleted  []string          `json:"keys_deleted"`
	SHA256Prefix string            `json:"sha256_prefix"`
	ManagedBy    *K8sManagedByInfo `json:"managed_by,omitempty"`
	CommittedAt  time.Time         `json:"committed_at"`
	ExpiresAt    time.Time         `json:"expires_at"`
}

// AgentSecretOOBStore 管理带外 Secret 变更票据与零明文回执（HA 模式走 Valkey GETDEL，单机回落互斥内存映射）。
type AgentSecretOOBStore struct {
	mu       sync.Mutex
	tickets  map[string]agentSecretOOBTicket
	receipts map[string]AgentSecretOOBReceipt
	clientFn func(cluster string) (kubernetes.Interface, error)
}

// AgentSecretOOB 全局带外 Secret 变更票据存储单例
var AgentSecretOOB = NewAgentSecretOOBStore()

// NewAgentSecretOOBStore 创建带外 Secret 变更票据存储实例
func NewAgentSecretOOBStore() *AgentSecretOOBStore {
	return &AgentSecretOOBStore{
		tickets:  make(map[string]agentSecretOOBTicket),
		receipts: make(map[string]AgentSecretOOBReceipt),
	}
}

func (s *AgentSecretOOBStore) getK8sClient(cluster string) (kubernetes.Interface, error) {
	if s != nil && s.clientFn != nil {
		return s.clientFn(cluster)
	}
	return K8s.GetClient(cluster)
}

func normalizeSecretKeyList(keys []string) []string {
	out := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		trimmed := strings.TrimSpace(k)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

func resolveK8sOpsCluster(p *store.Principal, explicitCluster, sessionID string) (string, error) {
	explicit := strings.TrimSpace(explicitCluster)
	if explicit != "" {
		if p != nil && !p.IsSuperAdmin && !p.Breakglass && !HasExplicitClusterAgentChatPerm(p, explicit) {
			return "", fmt.Errorf("%w: 缺少目标集群 %s 的 agent.chat 权限", ErrK8sOpsForbidden, explicit)
		}
		return normalizeExplicitCluster(explicit), nil
	}
	if sid := strings.TrimSpace(sessionID); sid != "" && Agent != nil && Agent.Sessions != nil {
		if sess := Agent.Sessions.Get(sid); sess != nil && strings.TrimSpace(sess.SourceCluster) != "" {
			cl := normalizeExplicitCluster(sess.SourceCluster)
			if p != nil && !p.IsSuperAdmin && !p.Breakglass && !HasExplicitClusterAgentChatPerm(p, cl) {
				return "", fmt.Errorf("%w: 缺少会话集群 %s 的 agent.chat 权限", ErrK8sOpsForbidden, cl)
			}
			return cl, nil
		}
	}
	return resolveDefaultAuthorizedCluster(p), nil
}

// PrepareSecretChange 校验实时 secret.write 权限（不要求 secret.value.read）、读取 Secret 元数据并签发 10 分钟一次性票据。
func (s *AgentSecretOOBStore) PrepareSecretChange(ctx context.Context, p *store.Principal, req PrepareSecretChangeRequest) (*PrepareSecretChangeResponse, error) {
	if s == nil {
		return nil, fmt.Errorf("%w: 带外 Secret 存储未初始化", ErrK8sOpsBadRequest)
	}
	sid := strings.TrimSpace(req.SessionID)
	reqTurnID := strings.TrimSpace(req.TurnID)
	tid := strings.TrimSpace(req.ToolUseID)
	ns := strings.TrimSpace(req.Namespace)
	name := strings.TrimSpace(req.Name)
	if reqTurnID == "" {
		return nil, newTurnIDRequiredErr("turn_id 不能为空")
	}
	if sid == "" || tid == "" || ns == "" || name == "" {
		return nil, fmt.Errorf("%w: session_id、tool_use_id、namespace 与 name 均为必填", ErrK8sOpsBadRequest)
	}
	userID, actor := principalUserAndActor(p)
	if Turns == nil {
		return nil, fmt.Errorf("%w: 回合代理未初始化，拒绝签发带外 Secret 变更票据", ErrK8sOpsConflict)
	}
	activeTurnID, meta, ownerUserID, found, hasActiveTurn := Turns.LookupPendingToolMeta(sid, tid)
	if !hasActiveTurn || strings.TrimSpace(activeTurnID) == "" {
		return nil, fmt.Errorf("%w: 当前会话没有活跃回合", ErrK8sOpsConflict)
	}
	if activeTurnID != reqTurnID {
		return nil, fmt.Errorf("%w: 目标回合与当前活跃回合不匹配", ErrK8sOpsConflict)
	}
	if !found || !IsSecretOOBTool(meta.ToolName) {
		return nil, fmt.Errorf("%w: 未找到对应的待确认 Secret 变更工具调用", ErrK8sOpsConflict)
	}
	if ownerUserID != "" && p != nil && userID != ownerUserID {
		return nil, fmt.Errorf("%w: 当前用户无权为他人回合准备 Secret 变更", ErrK8sOpsForbidden)
	}
	if meta.Namespace != "" && meta.Namespace != ns {
		return nil, fmt.Errorf("%w: 目标命名空间与待确认调用不一致", ErrK8sOpsBadRequest)
	}
	if meta.SecretName != "" && meta.SecretName != name {
		return nil, fmt.Errorf("%w: 目标 Secret 名称与待确认调用不一致", ErrK8sOpsBadRequest)
	}
	metaCluster := strings.TrimSpace(meta.Cluster)
	if metaCluster == "" {
		return nil, fmt.Errorf("%w: 待确认 Secret 调用缺少已固化的目标集群，拒绝签发变更票据", ErrK8sOpsConflict)
	}
	if ok, bound := Turns.CheckTurnClusterAllowed(sid, reqTurnID, metaCluster); !ok {
		return nil, fmt.Errorf("%w: 目标集群 %s 与当前回合绑定集群 %s 不一致，已拒绝签发票据", ErrK8sOpsForbidden, metaCluster, bound)
	}
	reqCluster := strings.TrimSpace(req.Cluster)
	if reqCluster != "" && !(strings.EqualFold(reqCluster, "default") && !isRegisteredMCPCluster(reqCluster)) && !SameRBACCluster(metaCluster, reqCluster) {
		return nil, fmt.Errorf("%w: 目标集群与待确认调用不一致", ErrK8sOpsBadRequest)
	}
	sessCluster := ""
	if Agent != nil && Agent.Sessions != nil {
		if sess := Agent.Sessions.Get(sid); sess != nil {
			sessCluster = strings.TrimSpace(sess.SourceCluster)
		}
	}
	cluster, err := ResolveAuthoritativeTurnCluster(nil, p, metaCluster, sessCluster)
	if err != nil {
		return nil, err
	}
	if ok, bound := Turns.CheckTurnClusterAllowed(sid, reqTurnID, cluster); !ok {
		return nil, fmt.Errorf("%w: 目标集群 %s 与当前回合绑定集群 %s 不一致，已拒绝签发票据", ErrK8sOpsForbidden, cluster, bound)
	}
	if strings.TrimSpace(cluster) == "" {
		return nil, fmt.Errorf("%w: 无法确定目标集群，请显式指定 cluster", ErrK8sOpsBadRequest)
	}
	if p != nil && !p.IsSuperAdmin && !p.Breakglass {
		if !PrincipalHasNamespacePerm(p, cluster, ns, "secret.write") {
			return nil, fmt.Errorf("%w: 缺少集群 %s 命名空间 %s 的 secret.write 权限", ErrK8sOpsForbidden, cluster, ns)
		}
	}

	client, err := s.getK8sClient(cluster)
	if err != nil || client == nil {
		return nil, fmt.Errorf("获取集群客户端失败: %v", err)
	}

	kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	var (
		exists       bool
		immutable    bool
		secretType   = string(corev1.SecretTypeOpaque)
		existingKeys = make([]string, 0)
		managedBy    *K8sManagedByInfo
	)

	sec, getErr := client.CoreV1().Secrets(ns).Get(kctx, name, metav1.GetOptions{})
	if getErr != nil {
		if !apierrors.IsNotFound(getErr) {
			return nil, fmt.Errorf("查询 Secret 元数据失败: %w", getErr)
		}
		if !req.CreateIfMissing {
			return nil, fmt.Errorf("%w: 目标 Secret %s/%s 不存在（如需新建请设置 create_if_missing=true）", ErrK8sOpsNotFound, ns, name)
		}
	} else {
		exists = true
		if isProtectedKubeaLabels(sec.Labels) {
			return nil, fmt.Errorf("%w: 安全策略拦截: 禁止修改带 kubea 自保护标签的 Secret (%s/%s)", ErrK8sOpsForbidden, ns, name)
		}
		if sec.Immutable != nil && *sec.Immutable {
			return nil, fmt.Errorf("%w: 目标 Secret %s/%s 为 immutable，禁止修改", ErrK8sOpsConflict, ns, name)
		}
		if sec.Type != "" {
			secretType = string(sec.Type)
		}
		for k := range sec.Data {
			existingKeys = append(existingKeys, k)
		}
		sort.Strings(existingKeys)
		managedBy = detectManagedByDrift(sec.ObjectMeta)
	}

	requestedKeys := normalizeSecretKeyList(req.Keys)
	sysNS := isInteractiveHighRiskNamespace(ns)
	riskLevel := "medium"
	riskReasons := []string{"涉及 Secret 敏感配置变更，已启用带外零明文提交与单次确认"}
	if sysNS {
		riskLevel = "high"
		riskReasons = append(riskReasons, fmt.Sprintf("目标位于系统受保护命名空间 %s", ns))
	}
	if managedBy != nil {
		riskReasons = append(riskReasons, managedBy.Warning)
	}

	now := time.Now().UTC()
	ticketID := "oob-" + uuid.NewString()
	ticket := agentSecretOOBTicket{
		TicketID:        ticketID,
		UserID:          userID,
		Actor:           actor,
		SessionID:       sid,
		TurnID:          reqTurnID,
		ToolUseID:       tid,
		Cluster:         cluster,
		Namespace:       ns,
		Name:            name,
		Keys:            requestedKeys,
		CreateIfMissing: req.CreateIfMissing,
		ManagedBy:       managedBy,
		CreatedAt:       now,
		ExpiresAt:       now.Add(agentSecretTicketTTL),
	}
	if err := s.saveTicket(ctx, ticket); err != nil {
		return nil, fmt.Errorf("签发带外 Secret 变更票据失败: %w", err)
	}

	return &PrepareSecretChangeResponse{
		TicketID:         ticketID,
		ExpiresInSeconds: int(agentSecretTicketTTL.Seconds()),
		Cluster:          cluster,
		Namespace:        ns,
		Name:             name,
		Exists:           exists,
		Immutable:        immutable,
		SecretType:       secretType,
		ExistingKeys:     existingKeys,
		RequestedKeys:    requestedKeys,
		FormatHint:       strings.TrimSpace(req.FormatHint),
		SystemNamespace:  sysNS,
		RiskLevel:        riskLevel,
		RiskReasons:      riskReasons,
		ManagedBy:        managedBy,
	}, nil
}

// CommitSecretChange 验证票据归属与实时 secret.write 权限，原子消费票据后将键值对写入 K8s Secret，返回并持久化零明文回执与审计。
func (s *AgentSecretOOBStore) CommitSecretChange(ctx context.Context, p *store.Principal, ticketID string, req CommitSecretChangeRequest) (*CommitSecretChangeResponse, error) {
	if s == nil {
		return nil, fmt.Errorf("%w: 带外 Secret 存储未初始化", ErrK8sOpsBadRequest)
	}
	tid := strings.TrimSpace(ticketID)
	if tid == "" {
		return nil, fmt.Errorf("%w: ticket_id 不能为空", ErrK8sOpsBadRequest)
	}
	reqTurnID := strings.TrimSpace(req.TurnID)
	if reqTurnID == "" {
		return nil, newTurnIDRequiredErr("turn_id 不能为空")
	}
	deleteKeys := normalizeSecretKeyList(req.DeleteKeys)
	if len(req.Values) == 0 && len(deleteKeys) == 0 {
		return nil, fmt.Errorf("%w: values 与 delete_keys 不能同时为空", ErrK8sOpsBadRequest)
	}

	// 1. 先预检票据归属、回合绑定、实时权限与活动 pending，避免非法请求销毁票据或触发任何 K8s 写入
	peek, err := s.peekTicket(ctx, tid)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(peek.TurnID) == "" || peek.TurnID != reqTurnID {
		return nil, fmt.Errorf("%w: Secret 变更票据回合标识不匹配", ErrK8sOpsConflict)
	}
	if p != nil && Agent != nil && Agent.Sessions != nil {
		if sess := Agent.Sessions.Get(peek.SessionID); sess != nil && !CanPrincipalChatOnSession(sess, p) {
			return nil, fmt.Errorf("%w: 当前用户无权操作该会话", ErrK8sOpsForbidden)
		}
	}
	userID, actor := principalUserAndActor(p)
	if p != nil && peek.UserID != "" && userID != peek.UserID {
		return nil, fmt.Errorf("%w: 当前用户无权提交他人发起的 Secret 变更票据", ErrK8sOpsForbidden)
	}
	if p != nil && !p.IsSuperAdmin && !p.Breakglass {
		if !PrincipalHasNamespacePerm(p, peek.Cluster, peek.Namespace, "secret.write") {
			return nil, fmt.Errorf("%w: 缺少集群 %s 命名空间 %s 的 secret.write 权限", ErrK8sOpsForbidden, peek.Cluster, peek.Namespace)
		}
	}
	if Turns == nil {
		return nil, fmt.Errorf("%w: 回合代理未初始化，拒绝提交 Secret 变更", ErrK8sOpsConflict)
	}
	activeTurnID, meta, ownerUserID, found, hasActiveTurn := Turns.LookupPendingToolMeta(peek.SessionID, peek.ToolUseID)
	if !hasActiveTurn || strings.TrimSpace(activeTurnID) == "" || activeTurnID != peek.TurnID {
		return nil, fmt.Errorf("%w: 对应回合已结束、停止或失租，拒绝提交 Secret 变更", ErrK8sOpsConflict)
	}
	if !found || !IsSecretOOBTool(meta.ToolName) {
		return nil, fmt.Errorf("%w: 未找到对应的待确认 Secret 变更工具调用", ErrK8sOpsConflict)
	}
	if ownerUserID != "" && p != nil && userID != ownerUserID {
		return nil, fmt.Errorf("%w: 当前用户无权提交他人回合的 Secret 变更", ErrK8sOpsForbidden)
	}
	if strings.TrimSpace(meta.Cluster) == "" {
		return nil, fmt.Errorf("%w: 待确认 Secret 调用缺少已固化的目标集群，拒绝提交变更", ErrK8sOpsConflict)
	}
	if !SameRBACCluster(meta.Cluster, peek.Cluster) {
		return nil, fmt.Errorf("%w: 票据集群与待确认调用不一致", ErrK8sOpsConflict)
	}
	if ok, bound := Turns.CheckTurnClusterAllowed(peek.SessionID, peek.TurnID, peek.Cluster); !ok {
		return nil, fmt.Errorf("%w: 票据集群 %s 与当前回合绑定集群 %s 不一致，已拒绝提交", ErrK8sOpsForbidden, peek.Cluster, bound)
	}
	if meta.Namespace != "" && meta.Namespace != peek.Namespace {
		return nil, fmt.Errorf("%w: 票据命名空间与待确认调用不一致", ErrK8sOpsConflict)
	}
	if meta.SecretName != "" && meta.SecretName != peek.Name {
		return nil, fmt.Errorf("%w: 票据 Secret 名称与待确认调用不一致", ErrK8sOpsConflict)
	}

	// 2. 原子消费一次性票据（Valkey GETDEL / 内存互斥删除）
	ticket, err := s.consumeTicket(ctx, tid)
	if err != nil {
		return nil, err
	}
	if p != nil && ticket.UserID != "" && userID != ticket.UserID {
		return nil, fmt.Errorf("%w: 票据归属用户校验失败", ErrK8sOpsForbidden)
	}
	if ticket.TurnID == "" || ticket.TurnID != reqTurnID {
		return nil, fmt.Errorf("%w: 票据回合校验失败", ErrK8sOpsConflict)
	}

	client, err := s.getK8sClient(ticket.Cluster)
	if err != nil || client == nil {
		return nil, fmt.Errorf("获取集群客户端失败: %v", err)
	}

	kctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	keysUpdated := make([]string, 0, len(req.Values))
	for k := range req.Values {
		if trimmed := strings.TrimSpace(k); trimmed != "" {
			keysUpdated = append(keysUpdated, trimmed)
		}
	}
	sort.Strings(keysUpdated)
	if len(keysUpdated) == 0 && len(deleteKeys) == 0 {
		return nil, fmt.Errorf("%w: 缺少有效的键名", ErrK8sOpsBadRequest)
	}

	deleteSet := make(map[string]bool, len(deleteKeys))
	for _, k := range deleteKeys {
		deleteSet[k] = true
	}
	keysDeleted := make([]string, 0, len(deleteKeys))

	managedBy := ticket.ManagedBy
	sec, getErr := client.CoreV1().Secrets(ticket.Namespace).Get(kctx, ticket.Name, metav1.GetOptions{})
	if getErr != nil {
		if !apierrors.IsNotFound(getErr) {
			return nil, fmt.Errorf("获取目标 Secret 失败: %w", getErr)
		}
		if !ticket.CreateIfMissing {
			return nil, fmt.Errorf("%w: 目标 Secret %s/%s 不存在", ErrK8sOpsNotFound, ticket.Namespace, ticket.Name)
		}
		data := make(map[string][]byte, len(req.Values))
		for k, v := range req.Values {
			tk := strings.TrimSpace(k)
			if tk == "" || deleteSet[tk] {
				continue
			}
			data[tk] = []byte(v)
		}
		newSec := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      ticket.Name,
				Namespace: ticket.Namespace,
			},
			Type: corev1.SecretTypeOpaque,
			Data: data,
		}
		if err := Agent.runExternalWrite(ctx, PrepareExternalActionInput{
			ActionKind: ActionKindK8sWrite, SessionID: ticket.SessionID, TurnID: ticket.TurnID, OwnerUserID: ticket.UserID,
			TargetSummary: "k8s_secret_commit", ParamsSHA256: ComputeParamsSHA256([]string{ticket.Cluster, ticket.Namespace, ticket.Name, ticket.ToolUseID}),
		}, func() error {
			if err := recheckSecretCommitAuthz(ctx, p, ticket); err != nil {
				return err
			}
			_, err := client.CoreV1().Secrets(ticket.Namespace).Create(kctx, newSec, metav1.CreateOptions{})
			return err
		}); err != nil {
			return nil, fmt.Errorf("创建 Secret 失败: %w", err)
		}
	} else {
		if isProtectedKubeaLabels(sec.Labels) {
			return nil, fmt.Errorf("%w: 安全策略拦截: 禁止修改带 kubea 自保护标签的 Secret (%s/%s)", ErrK8sOpsForbidden, ticket.Namespace, ticket.Name)
		}
		if sec.Immutable != nil && *sec.Immutable {
			return nil, fmt.Errorf("%w: 目标 Secret %s/%s 为 immutable，禁止修改", ErrK8sOpsConflict, ticket.Namespace, ticket.Name)
		}
		managedBy = detectManagedByDrift(sec.ObjectMeta)
		if sec.Data == nil {
			sec.Data = make(map[string][]byte, len(req.Values))
		}
		for k, v := range req.Values {
			tk := strings.TrimSpace(k)
			if tk == "" {
				continue
			}
			sec.Data[tk] = []byte(v)
		}
		for _, dk := range deleteKeys {
			if _, ok := sec.Data[dk]; ok {
				keysDeleted = append(keysDeleted, dk)
			}
			delete(sec.Data, dk)
		}
		sort.Strings(keysDeleted)
		sec.StringData = nil
		if err := Agent.runExternalWrite(ctx, PrepareExternalActionInput{
			ActionKind: ActionKindK8sWrite, SessionID: ticket.SessionID, TurnID: ticket.TurnID, OwnerUserID: ticket.UserID,
			TargetSummary: "k8s_secret_commit", ParamsSHA256: ComputeParamsSHA256([]string{ticket.Cluster, ticket.Namespace, ticket.Name, ticket.ToolUseID}),
		}, func() error {
			if err := recheckSecretCommitAuthz(ctx, p, ticket); err != nil {
				return err
			}
			_, err := client.CoreV1().Secrets(ticket.Namespace).Update(kctx, sec, metav1.UpdateOptions{})
			return err
		}); err != nil {
			return nil, fmt.Errorf("更新 Secret 失败: %w", err)
		}
	}

	sort.Strings(keysDeleted)
	shaPrefix := computeSecretDigestPrefix(keysUpdated, req.Values, keysDeleted)
	now := time.Now().UTC()
	receipt := AgentSecretOOBReceipt{
		TicketID:     tid,
		UserID:       ticket.UserID,
		SessionID:    ticket.SessionID,
		TurnID:       ticket.TurnID,
		ToolUseID:    ticket.ToolUseID,
		Cluster:      ticket.Cluster,
		Namespace:    ticket.Namespace,
		Name:         ticket.Name,
		KeysUpdated:  keysUpdated,
		KeysDeleted:  keysDeleted,
		SHA256Prefix: shaPrefix,
		ManagedBy:    managedBy,
		CommittedAt:  now,
		ExpiresAt:    now.Add(agentSecretReceiptTTL),
	}
	if err := s.saveReceipt(ctx, receipt); err != nil {
		return nil, fmt.Errorf("写入 Secret 变更回执失败: %w", err)
	}

	recordSecretOOBPlatformAudit(ticket, firstNonEmptyTrimmed(actor, ticket.Actor, "ai-user"), firstNonEmptyTrimmed(userID, ticket.UserID))

	return &CommitSecretChangeResponse{
		TicketID:     tid,
		Committed:    true,
		Cluster:      ticket.Cluster,
		Namespace:    ticket.Namespace,
		Name:         ticket.Name,
		KeysUpdated:  keysUpdated,
		KeysDeleted:  keysDeleted,
		SHA256Prefix: shaPrefix,
		ManagedBy:    managedBy,
	}, nil
}

// VerifyCommittedReceipt 非消费式核验已提交的带外 Secret 回执，严格绑定用户、会话、回合、工具及目标。
func (s *AgentSecretOOBStore) VerifyCommittedReceipt(ctx context.Context, ticketID, userID, sessionID, turnID, toolUseID, cluster, namespace, name string) (*AgentSecretOOBReceipt, error) {
	if s == nil {
		return nil, fmt.Errorf("%w: 带外 Secret 存储未初始化", ErrK8sOpsBadRequest)
	}
	tid := strings.TrimSpace(ticketID)
	if tid == "" {
		return nil, fmt.Errorf("%w: ticket_id 不能为空", ErrK8sOpsBadRequest)
	}
	receipt, err := s.peekReceipt(ctx, tid)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrK8sOpsBadRequest, err.Error())
	}
	if err := validateSecretReceiptBindingStrict(receipt, userID, sessionID, turnID, toolUseID, cluster, namespace, name, true); err != nil {
		return nil, err
	}
	return receipt, nil
}

// ConsumeReceipt 原子消费带外 Secret 变更回执并校验主体与目标一致性。
func (s *AgentSecretOOBStore) ConsumeReceipt(ctx context.Context, ticketID, userID, cluster, namespace, name string) (*AgentSecretOOBReceipt, error) {
	return s.consumeReceiptInternal(ctx, ticketID, userID, "", "", "", cluster, namespace, name, false)
}

// ConsumeReceiptBound 原子消费带外 Secret 变更回执并严格校验用户、会话、回合、工具与目标一致性。
func (s *AgentSecretOOBStore) ConsumeReceiptBound(ctx context.Context, ticketID, userID, sessionID, turnID, toolUseID, cluster, namespace, name string) (*AgentSecretOOBReceipt, error) {
	return s.consumeReceiptInternal(ctx, ticketID, userID, sessionID, turnID, toolUseID, cluster, namespace, name, true)
}

func (s *AgentSecretOOBStore) consumeReceiptInternal(ctx context.Context, ticketID, userID, sessionID, turnID, toolUseID, cluster, namespace, name string, requireSessionTool bool) (*AgentSecretOOBReceipt, error) {
	if s == nil {
		return nil, errors.New("带外 Secret 存储未初始化")
	}
	tid := strings.TrimSpace(ticketID)
	if tid == "" {
		return nil, errors.New("ticket_id 不能为空")
	}
	peek, err := s.peekReceipt(ctx, tid)
	if err != nil {
		return nil, err
	}
	if err := validateSecretReceiptBindingStrict(peek, userID, sessionID, turnID, toolUseID, cluster, namespace, name, requireSessionTool); err != nil {
		return nil, err
	}
	receipt, err := s.consumeReceiptRaw(ctx, tid)
	if err != nil {
		return nil, err
	}
	if err := validateSecretReceiptBindingStrict(receipt, userID, sessionID, turnID, toolUseID, cluster, namespace, name, requireSessionTool); err != nil {
		return nil, err
	}
	return receipt, nil
}

func validateSecretReceiptBindingStrict(r *AgentSecretOOBReceipt, userID, sessionID, turnID, toolUseID, cluster, namespace, name string, requireSessionTool bool) error {
	if r == nil {
		return errors.New("回执不存在")
	}
	uid := strings.TrimSpace(userID)
	if r.UserID != "" && uid != "" && uid != r.UserID {
		return fmt.Errorf("%w: Secret 变更回执与当前用户不匹配", ErrK8sOpsForbidden)
	}
	if requireSessionTool {
		recUID := strings.TrimSpace(r.UserID)
		if recUID == "" || uid == "" || uid != recUID {
			return fmt.Errorf("%w: Secret 变更回执缺少或未匹配当前用户身份", ErrK8sOpsForbidden)
		}
		recSID := strings.TrimSpace(r.SessionID)
		sid := strings.TrimSpace(sessionID)
		if recSID == "" || sid == "" || sid != recSID {
			return fmt.Errorf("%w: Secret 变更回执缺少或未匹配当前会话", ErrK8sOpsForbidden)
		}
		recTurnID := strings.TrimSpace(r.TurnID)
		tid := strings.TrimSpace(turnID)
		if recTurnID == "" || tid == "" || tid != recTurnID {
			return fmt.Errorf("%w: Secret 变更回执缺少或未匹配当前回合", ErrK8sOpsForbidden)
		}
		recTUID := strings.TrimSpace(r.ToolUseID)
		tuID := strings.TrimSpace(toolUseID)
		if recTUID == "" || tuID == "" || tuID != recTUID {
			return fmt.Errorf("%w: Secret 变更回执缺少或未匹配当前工具调用", ErrK8sOpsForbidden)
		}
	} else {
		if sid := strings.TrimSpace(sessionID); sid != "" && r.SessionID != "" && sid != r.SessionID {
			return fmt.Errorf("%w: Secret 变更回执与当前会话不匹配", ErrK8sOpsForbidden)
		}
		if tid := strings.TrimSpace(turnID); tid != "" && r.TurnID != "" && tid != r.TurnID {
			return fmt.Errorf("%w: Secret 变更回执与当前回合不匹配", ErrK8sOpsForbidden)
		}
		if tuID := strings.TrimSpace(toolUseID); tuID != "" && r.ToolUseID != "" && tuID != r.ToolUseID {
			return fmt.Errorf("%w: Secret 变更回执与当前工具调用不匹配", ErrK8sOpsForbidden)
		}
	}
	ns := strings.TrimSpace(namespace)
	nm := strings.TrimSpace(name)
	if (ns != "" || nm != "") && (r.Namespace != ns || r.Name != nm) {
		return fmt.Errorf("%w: Secret 变更回执目标(%s/%s)与当前调用目标(%s/%s)不一致", ErrK8sOpsBadRequest, r.Namespace, r.Name, namespace, name)
	}
	recCluster := strings.TrimSpace(r.Cluster)
	cl := strings.TrimSpace(cluster)
	if requireSessionTool {
		if recCluster == "" || cl == "" || !SameRBACCluster(recCluster, cl) {
			return fmt.Errorf("%w: Secret 变更回执集群(%s)缺少或与当前集群(%s)不一致", ErrK8sOpsBadRequest, r.Cluster, cluster)
		}
	} else if cl != "" && recCluster != "" && !SameRBACCluster(recCluster, cl) {
		return fmt.Errorf("%w: Secret 变更回执集群(%s)与当前集群(%s)不一致", ErrK8sOpsBadRequest, r.Cluster, cluster)
	}
	return nil
}

func computeSecretDigestPrefix(keysUpdated []string, values map[string]string, keysDeleted []string) string {
	h := sha256.New()
	for _, k := range keysUpdated {
		h.Write([]byte("u:"))
		h.Write([]byte(k))
		h.Write([]byte("="))
		h.Write([]byte(values[k]))
		h.Write([]byte("\n"))
	}
	for _, k := range keysDeleted {
		h.Write([]byte("d:"))
		h.Write([]byte(k))
		h.Write([]byte("\n"))
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:])[:8]
}

func recheckSecretCommitAuthz(ctx context.Context, p *store.Principal, ticket agentSecretOOBTicket) error {
	if ctx != nil && ctx.Err() != nil {
		return fmt.Errorf("%w: 提交 Secret 变更前请求已取消或超时", ErrK8sOpsConflict)
	}
	liveP := p
	if p != nil && strings.TrimSpace(p.User.ID) != "" {
		if rt := GetHARuntime(); rt != nil && rt.IAM != nil {
			rp, err := rt.IAM.ResolvePrincipal(ctx, p.User.ID)
			if err != nil || rp == nil {
				return fmt.Errorf("%w: 无法验证用户实时权限，已中止 Secret 写入", ErrK8sOpsForbidden)
			}
			if st := strings.TrimSpace(rp.User.Status); st != "" && st != "active" {
				return fmt.Errorf("%w: 当前账号已被禁用或锁定，已中止 Secret 写入", ErrK8sOpsForbidden)
			}
			if rp.User.MustChangePassword {
				return fmt.Errorf("%w: 当前账号需先完成密码重置，已中止 Secret 写入", ErrK8sOpsForbidden)
			}
			liveP = rp
		}
	}
	if liveP != nil && (Agent == nil || Agent.Sessions == nil) {
		return fmt.Errorf("%w: 无法确认会话归属", ErrK8sOpsForbidden)
	}
	if liveP != nil {
		if sess := Agent.Sessions.Get(ticket.SessionID); sess == nil || !CanPrincipalChatOnSession(sess, liveP) {
			return fmt.Errorf("%w: 当前用户无权操作该会话", ErrK8sOpsForbidden)
		}
	}
	userID, _ := principalUserAndActor(liveP)
	if liveP != nil && !liveP.IsSuperAdmin && !liveP.Breakglass {
		if !HasExplicitClusterAgentChatPerm(liveP, ticket.Cluster) {
			return fmt.Errorf("%w: 目标集群聊权已失效", ErrK8sOpsForbidden)
		}
		if !PrincipalHasNamespacePerm(liveP, ticket.Cluster, ticket.Namespace, "secret.write") {
			return fmt.Errorf("%w: 缺少集群 %s 命名空间 %s 的 secret.write 权限", ErrK8sOpsForbidden, ticket.Cluster, ticket.Namespace)
		}
	}
	if Turns == nil {
		return fmt.Errorf("%w: 回合代理未初始化，拒绝提交 Secret 变更", ErrK8sOpsConflict)
	}
	meta, actorUserID, err := Turns.LookupActivePendingForTurn(ctx, ticket.SessionID, ticket.TurnID, ticket.ToolUseID)
	if err != nil {
		return err
	}
	if !IsSecretOOBTool(meta.ToolName) {
		return fmt.Errorf("%w: 未找到对应的待确认 Secret 变更工具调用", ErrK8sOpsConflict)
	}
	if actorUserID != "" && liveP != nil && userID != actorUserID {
		return fmt.Errorf("%w: 当前用户无权提交他人回合的 Secret 变更", ErrK8sOpsForbidden)
	}
	if strings.TrimSpace(meta.Cluster) == "" || !SameRBACCluster(meta.Cluster, ticket.Cluster) {
		return fmt.Errorf("%w: 票据集群与待确认调用不一致", ErrK8sOpsConflict)
	}
	if ok, bound := Turns.CheckTurnClusterAllowed(ticket.SessionID, ticket.TurnID, ticket.Cluster); !ok {
		return fmt.Errorf("%w: 票据集群 %s 与当前回合绑定集群 %s 不一致，已拒绝提交", ErrK8sOpsForbidden, ticket.Cluster, bound)
	}
	if meta.Namespace != "" && meta.Namespace != ticket.Namespace {
		return fmt.Errorf("%w: 票据命名空间与待确认调用不一致", ErrK8sOpsConflict)
	}
	if meta.SecretName != "" && meta.SecretName != ticket.Name {
		return fmt.Errorf("%w: 票据 Secret 名称与待确认调用不一致", ErrK8sOpsConflict)
	}
	return Turns.claimSecretWrite(ctx, ticket, meta, actorUserID)
}

func principalUserAndActor(p *store.Principal) (string, string) {
	if p == nil {
		return "", ""
	}
	uid := strings.TrimSpace(p.User.ID)
	actor := firstNonEmptyTrimmed(p.User.Username, p.User.DisplayName, uid)
	return uid, actor
}

func recordSecretOOBPlatformAudit(ticket agentSecretOOBTicket, actor, userID string) {
	entry := PlatformAuditEntry{
		Ts:        time.Now().UTC().Format(time.RFC3339),
		UserID:    userID,
		Actor:     actor,
		ActorType: AuditActorTypeHumanViaAI,
		ViaAgent:  true,
		SessionID: strings.TrimSpace(ticket.SessionID),
		TurnID:    strings.TrimSpace(ticket.TurnID),
		ToolUseID: strings.TrimSpace(ticket.ToolUseID),
		ToolName:  mcpToolPrefix + "k8s_prepare_secret_update",
		Method:    "POST",
		Path:      "/api/agent/k8s/secret-changes/" + ticket.TicketID + "/commit",
		Action:    "带外更新 Secret（零明文）",
		Cluster:   ticket.Cluster,
		Kind:      "Secret",
		Namespace: ticket.Namespace,
		Name:      ticket.Name,
		Status:    200,
	}
	if PlatformAudit != nil {
		PlatformAudit.Append(entry)
		return
	}
	AppendPlatformAuditAsync(entry)
}

func activeRedisClient() redis.UniversalClient {
	if rt := GetHARuntime(); rt != nil && rt.Redis != nil && rt.Redis.Client() != nil {
		return rt.Redis.Client()
	}
	return nil
}

func (s *AgentSecretOOBStore) saveTicket(ctx context.Context, ticket agentSecretOOBTicket) error {
	if rc := activeRedisClient(); rc != nil {
		raw, err := json.Marshal(ticket)
		if err != nil {
			return err
		}
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return rc.Set(rctx, store.RedisKeyAgentSecretTicket(ticket.TicketID), string(raw), agentSecretTicketTTL).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeExpiredLocked(time.Now().UTC())
	s.tickets[ticket.TicketID] = ticket
	return nil
}

func (s *AgentSecretOOBStore) peekTicket(ctx context.Context, ticketID string) (agentSecretOOBTicket, error) {
	var zero agentSecretOOBTicket
	if rc := activeRedisClient(); rc != nil {
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		raw, err := rc.Get(rctx, store.RedisKeyAgentSecretTicket(ticketID)).Result()
		if err == redis.Nil {
			return zero, fmt.Errorf("%w: Secret 变更票据不存在或已过期", ErrK8sOpsNotFound)
		}
		if err != nil {
			return zero, err
		}
		var t agentSecretOOBTicket
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			return zero, err
		}
		if !t.ExpiresAt.IsZero() && time.Now().UTC().After(t.ExpiresAt) {
			return zero, fmt.Errorf("%w: Secret 变更票据已过期", ErrK8sOpsNotFound)
		}
		return t, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[ticketID]
	if !ok || time.Now().UTC().After(t.ExpiresAt) {
		delete(s.tickets, ticketID)
		return zero, fmt.Errorf("%w: Secret 变更票据不存在或已过期", ErrK8sOpsNotFound)
	}
	return t, nil
}

func (s *AgentSecretOOBStore) consumeTicket(ctx context.Context, ticketID string) (agentSecretOOBTicket, error) {
	var zero agentSecretOOBTicket
	if rc := activeRedisClient(); rc != nil {
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		raw, err := rc.GetDel(rctx, store.RedisKeyAgentSecretTicket(ticketID)).Result()
		if err == redis.Nil {
			return zero, fmt.Errorf("%w: Secret 变更票据不存在、已使用或已过期", ErrK8sOpsNotFound)
		}
		if err != nil {
			return zero, err
		}
		var t agentSecretOOBTicket
		if err := json.Unmarshal([]byte(raw), &t); err != nil {
			return zero, err
		}
		if !t.ExpiresAt.IsZero() && time.Now().UTC().After(t.ExpiresAt) {
			return zero, fmt.Errorf("%w: Secret 变更票据已过期", ErrK8sOpsNotFound)
		}
		return t, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[ticketID]
	if !ok {
		return zero, fmt.Errorf("%w: Secret 变更票据不存在、已使用或已过期", ErrK8sOpsNotFound)
	}
	delete(s.tickets, ticketID)
	if time.Now().UTC().After(t.ExpiresAt) {
		return zero, fmt.Errorf("%w: Secret 变更票据已过期", ErrK8sOpsNotFound)
	}
	return t, nil
}

func (s *AgentSecretOOBStore) saveReceipt(ctx context.Context, receipt AgentSecretOOBReceipt) error {
	if rc := activeRedisClient(); rc != nil {
		raw, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return rc.Set(rctx, store.RedisKeyAgentSecretReceipt(receipt.TicketID), string(raw), agentSecretReceiptTTL).Err()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeExpiredLocked(time.Now().UTC())
	s.receipts[receipt.TicketID] = receipt
	return nil
}

func (s *AgentSecretOOBStore) peekReceipt(ctx context.Context, ticketID string) (*AgentSecretOOBReceipt, error) {
	if rc := activeRedisClient(); rc != nil {
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		raw, err := rc.Get(rctx, store.RedisKeyAgentSecretReceipt(ticketID)).Result()
		if err == redis.Nil {
			return nil, errors.New("带外 Secret 变更回执不存在或已过期")
		}
		if err != nil {
			return nil, err
		}
		var r AgentSecretOOBReceipt
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, err
		}
		if !r.ExpiresAt.IsZero() && time.Now().UTC().After(r.ExpiresAt) {
			return nil, errors.New("带外 Secret 变更回执已过期")
		}
		return &r, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.receipts[ticketID]
	if !ok || time.Now().UTC().After(r.ExpiresAt) {
		delete(s.receipts, ticketID)
		return nil, errors.New("带外 Secret 变更回执不存在或已过期")
	}
	return &r, nil
}

func (s *AgentSecretOOBStore) consumeReceiptRaw(ctx context.Context, ticketID string) (*AgentSecretOOBReceipt, error) {
	if rc := activeRedisClient(); rc != nil {
		rctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		raw, err := rc.GetDel(rctx, store.RedisKeyAgentSecretReceipt(ticketID)).Result()
		if err == redis.Nil {
			return nil, errors.New("带外 Secret 变更回执不存在、已消费或已过期")
		}
		if err != nil {
			return nil, err
		}
		var r AgentSecretOOBReceipt
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			return nil, err
		}
		if !r.ExpiresAt.IsZero() && time.Now().UTC().After(r.ExpiresAt) {
			return nil, errors.New("带外 Secret 变更回执已过期")
		}
		return &r, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.receipts[ticketID]
	if !ok {
		return nil, errors.New("带外 Secret 变更回执不存在、已消费或已过期")
	}
	delete(s.receipts, ticketID)
	if time.Now().UTC().After(r.ExpiresAt) {
		return nil, errors.New("带外 Secret 变更回执已过期")
	}
	return &r, nil
}

func (s *AgentSecretOOBStore) purgeExpiredLocked(now time.Time) {
	for k, v := range s.tickets {
		if now.After(v.ExpiresAt) {
			delete(s.tickets, k)
		}
	}
	for k, v := range s.receipts {
		if now.After(v.ExpiresAt) {
			delete(s.receipts, k)
		}
	}
}
