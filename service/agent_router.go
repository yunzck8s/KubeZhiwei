package service

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wonderivan/logger"
)

// ===== agent 路由层：把「场景 + 请求的 provider/模型/思考档位」解析成凭据包 =====
//
// 凭据包随请求下发给 sidecar（sidecar 无状态、不持久化任何 key），
// 或由 Go LLM 路由器在进程内消费（API key 永不出 Go 进程）。

// AgentCredentials 一次 LLM 调用所需的完整凭据与生效参数（对应 sidecar 的 Credentials+effort）
type AgentCredentials struct {
	ProviderID    string `json:"provider_id"`
	ProviderName  string `json:"provider_name"`
	OwnerUserID   string `json:"owner_user_id,omitempty"`
	OwnerScope    string `json:"owner_scope,omitempty"`
	Template      string `json:"template,omitempty"`
	BaseURL       string `json:"base_url"`
	APIProtocol   string `json:"api_protocol,omitempty"`
	AuthStyle     string `json:"auth_style"`
	APIKey        string `json:"api_key"`
	Model         string `json:"model"`
	ModelLabel    string `json:"model_label,omitempty"`
	ContextWindow int    `json:"context_window"`
	Effort        string `json:"effort"`                // 实际生效档（经能力表降级）
	EffortNote    string `json:"effort_note,omitempty"` // 降级说明（UI 展示「实际生效档」）
}

// AgentScene 使用场景
const (
	AgentSceneChat        = "chat"        // 人工对话
	AgentSceneInvestigate = "investigate" // 告警自动诊断（P2）
)

// ResolveChat 解析人工对话的凭据（显式要求 provider_id + model_id，不再静默回退 ChatDefault）。
func (s *AgentProviderStore) ResolveChat(ref AgentModelRef) (*AgentCredentials, error) {
	if strings.TrimSpace(ref.ProviderID) == "" || strings.TrimSpace(ref.ModelID) == "" {
		return nil, errString("未指定模型供应商或模型，请先在对话栏选择模型")
	}
	return s.resolveRef(ref)
}

// ResolveChatForUser 为指定用户解析主模型与子代理模型凭据（校验归属/共享权限与额度，子代理不可用时自动回退主模型并返回原因）。
func (s *AgentProviderStore) ResolveChatForUser(userID string, mainRef, subRef AgentModelRef) (mainCreds *AgentCredentials, subCreds *AgentCredentials, subFallbackReason string, err error) {
	if strings.TrimSpace(mainRef.ProviderID) == "" || strings.TrimSpace(mainRef.ModelID) == "" {
		return nil, nil, "", errString("未指定主模型供应商或模型，请先选择模型")
	}
	if _, _, err := s.CanUserAccessProviderModel(userID, mainRef.ProviderID, mainRef.ModelID); err != nil {
		return nil, nil, "", err
	}
	if quotaSvc := s.QuotaService(); quotaSvc != nil && strings.TrimSpace(userID) != "" {
		qCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		st, qerr := quotaSvc.GetUserQuotaStatus(qCtx, mainRef.ProviderID, userID)
		cancel()
		if qerr != nil {
			return nil, nil, "", qerr
		}
		if st != nil && !st.Allowed {
			return nil, nil, "", fmt.Errorf("当前模型额度不可用（%w）: %s", ErrQuotaExceeded, st.Reason)
		}
	}
	mainCreds, err = s.resolveRef(mainRef)
	if err != nil {
		return nil, nil, "", err
	}

	if strings.TrimSpace(subRef.ProviderID) == "" || strings.TrimSpace(subRef.ModelID) == "" {
		return mainCreds, mainCreds, "", nil
	}
	if strings.TrimSpace(subRef.Effort) == "" {
		subRef.Effort = AgentEffortLow
	}

	subCreds, subErr := s.resolveSingleForUser(userID, subRef)
	if subErr != nil {
		return mainCreds, mainCreds, "子代理模型不可用（" + subErr.Error() + "），已自动回退为主模型", nil
	}
	return mainCreds, subCreds, "", nil
}

func (s *AgentProviderStore) resolveSingleForUser(userID string, ref AgentModelRef) (*AgentCredentials, error) {
	if _, _, err := s.CanUserAccessProviderModel(userID, ref.ProviderID, ref.ModelID); err != nil {
		return nil, err
	}
	if quotaSvc := s.QuotaService(); quotaSvc != nil && strings.TrimSpace(userID) != "" {
		qCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		st, qerr := quotaSvc.GetUserQuotaStatus(qCtx, ref.ProviderID, userID)
		cancel()
		if qerr != nil {
			return nil, qerr
		}
		if st != nil && !st.Allowed {
			return nil, errString("额度已耗尽: " + st.Reason)
		}
	}
	return s.resolveRef(ref)
}

// ResolveInvestigate 解析自动诊断的凭据链：主 + 降级链（跳过未启用/不存在的供应商）。
// 调用方按序尝试，遇限流/失败切换下一个。
func (s *AgentProviderStore) ResolveInvestigate() ([]*AgentCredentials, error) {
	settings := s.Settings()
	if settings.Investigate.ProviderID == "" {
		return nil, errString("未配置自动诊断供应商，请先在知微治理页配置")
	}
	refs := append([]AgentModelRef{settings.Investigate}, settings.InvestigateFallbacks...)
	var out []*AgentCredentials
	for _, ref := range refs {
		creds, err := s.resolveRef(ref)
		if err != nil {
			logger.Warn("agent 自动诊断降级链跳过不可用供应商 " + ref.ProviderID + ": " + err.Error())
			continue
		}
		out = append(out, creds)
	}
	if len(out) == 0 {
		return nil, errString("自动诊断供应商及降级链全部不可用")
	}
	return out, nil
}

// resolveRef 把单个 ModelRef 解析成凭据包（含 effort 能力表降级）
func (s *AgentProviderStore) resolveRef(ref AgentModelRef) (*AgentCredentials, error) {
	p, err := s.Get(ref.ProviderID)
	if err != nil {
		return nil, err
	}
	if !p.Enabled {
		return nil, errString("供应商已停用: " + p.Name)
	}
	if p.APIKey == "" {
		return nil, errString("供应商未配置接口密钥: " + p.Name)
	}
	model := p.FindModel(ref.ModelID)
	if model == nil {
		if ref.ModelID == "" && len(p.Models) > 0 {
			model = &p.Models[0] // 未指定模型：用供应商的第一个（供后台自动诊断兼容）
		} else {
			return nil, errString("供应商「" + p.Name + "」下不存在模型: " + ref.ModelID)
		}
	}
	effort, note := nearestAgentEffort(model.EffortLevels, ref.Effort)
	modelLabel := model.Label
	if modelLabel == "" {
		modelLabel = model.ID
	}
	return &AgentCredentials{
		ProviderID:    p.ID,
		ProviderName:  p.Name,
		OwnerUserID:   p.OwnerUserID,
		OwnerScope:    p.OwnerScope,
		Template:      p.Template,
		BaseURL:       p.BaseURL,
		APIProtocol:   NormalizeAgentAPIProtocol(p.APIProtocol),
		AuthStyle:     p.AuthStyle,
		APIKey:        p.APIKey,
		Model:         model.ID,
		ModelLabel:    modelLabel,
		ContextWindow: model.ContextWindow,
		Effort:        effort,
		EffortNote:    note,
	}, nil
}
