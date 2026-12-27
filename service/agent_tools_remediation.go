package service

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ===== 受控自愈 MCP 工具层（仅告警分诊一次性运行令牌有效时允许调用） =====

type agentRemediateDeletePodInput struct {
	Namespace string `json:"namespace" jsonschema:"目标 Pod 所在业务命名空间，必填"`
	Pod       string `json:"pod" jsonschema:"目标异常 Pod 名称，必填"`
	Reason    string `json:"reason" jsonschema:"触发重建该 Pod 的已确认根因依据，必填"`
}

type agentRemediateDeploymentInput struct {
	Namespace  string `json:"namespace" jsonschema:"目标 Deployment 所在业务命名空间，必填"`
	Deployment string `json:"deployment" jsonschema:"目标无状态 Deployment 名称，必填"`
	Reason     string `json:"reason" jsonschema:"触发自愈操作的已确认根因依据，必填"`
}

type agentRemediateScaleDeploymentInput struct {
	Namespace      string `json:"namespace" jsonschema:"目标 Deployment 所在业务命名空间，必填"`
	Deployment     string `json:"deployment" jsonschema:"目标无状态 Deployment 名称，必填"`
	TargetReplicas int32  `json:"target_replicas" jsonschema:"期望扩容后的目标副本数（必须大于当前副本数，且单次最多 +2），必填"`
	Reason         string `json:"reason" jsonschema:"触发扩容预案的已确认根因依据，必填"`
}

func (s *AgentService) registerRemediationTools() {
	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: remediationToolDeletePod,
		Description: "【L1 受控自愈】重建单个异常业务 Pod（如偶发卡死、健康检查持续失败的副本）。" +
			"仅限告警分诊受控流水线内部调用；受命名空间白名单、KubeZhiwei 自保护、有状态负载（StatefulSet/PVC）、OOM 隔离抓包与双重熔断保护。" +
			"每次告警分诊最多调用 1 次任意自愈工具。",
	}, s.toolRemediateDeletePod)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: remediationToolRolloutRestart,
		Description: "【L1 受控自愈】对无状态业务 Deployment 执行标准滚动重启（kubectl.kubernetes.io/restartedAt）。" +
			"适用于配置热加载失效、连接池/内存泄漏需平滑轮换全部副本的场景。仅限告警分诊受控流水线内部调用；受白名单与熔断保护。",
	}, s.toolRemediateRolloutRestart)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: remediationToolScaleDeploy,
		Description: "【L2 受控自愈（固定转人工待批）】为无状态业务 Deployment 拟定受限水平扩容预案（仅扩不缩，单次最多 +2 副本，上限 20）。" +
			"调用后不会直接修改集群，而是生成待批动作卡供值班运维在控制台一键批准。",
	}, s.toolRemediateScaleDeployment)

	mcp.AddTool(s.mcpServer, &mcp.Tool{
		Name: remediationToolRollbackDeploy,
		Description: "【L2 受控自愈（固定转人工待批）】为无状态业务 Deployment 拟定回滚至上一历史版本 ReplicaSet 的预案（适用于近期发布后立刻出现错误率飙升/CrashLoop）。" +
			"调用后不会直接修改集群，而是提取前后镜像对比并生成待批动作卡供值班运维批准。",
	}, s.toolRemediateRollbackDeployment)
}

func (s *AgentService) dispatchRemediationTool(ctx context.Context, req remediationToolRequest) (*mcp.CallToolResult, any, error) {
	dec, authErr := authorizeMCPTool(ctx, req.Tool, "", req.Namespace)
	if authErr != nil {
		return agentToolError("%s", authErr.Error())
	}
	if s.EvidenceReviews != nil && (req.Tool == remediationToolScaleDeploy || req.Tool == remediationToolRollbackDeploy) {
		var sid, tid string
		if dec != nil && dec.Scope != nil {
			sid, tid = dec.Scope.SessionID, dec.Scope.TurnID
		}
		candidate, _ := json.Marshal([]any{req.Tool, req.Namespace, req.TargetName, req.TargetReplicas, req.Reason})
		if err := s.EvidenceReviews.VerifySubmissionGate(ctx, sid, tid, "remediation", string(candidate)); err != nil {
			return agentToolError("%s", err.Error())
		}
	}
	if AgentInvest == nil {
		return agentToolError("告警分诊自愈执行器未初始化")
	}
	res, err := AgentInvest.HandleRemediationToolCall(ctx, req)
	if err != nil {
		return agentToolError("%v", err)
	}
	return s.toolResult(res)
}

func (s *AgentService) toolRemediateDeletePod(ctx context.Context, _ *mcp.CallToolRequest, in agentRemediateDeletePodInput) (*mcp.CallToolResult, any, error) {
	return s.dispatchRemediationTool(ctx, remediationToolRequest{
		Tool:       remediationToolDeletePod,
		Namespace:  in.Namespace,
		TargetName: in.Pod,
		Reason:     in.Reason,
	})
}

func (s *AgentService) toolRemediateRolloutRestart(ctx context.Context, _ *mcp.CallToolRequest, in agentRemediateDeploymentInput) (*mcp.CallToolResult, any, error) {
	return s.dispatchRemediationTool(ctx, remediationToolRequest{
		Tool:       remediationToolRolloutRestart,
		Namespace:  in.Namespace,
		TargetName: in.Deployment,
		Reason:     in.Reason,
	})
}

func (s *AgentService) toolRemediateScaleDeployment(ctx context.Context, _ *mcp.CallToolRequest, in agentRemediateScaleDeploymentInput) (*mcp.CallToolResult, any, error) {
	return s.dispatchRemediationTool(ctx, remediationToolRequest{
		Tool:           remediationToolScaleDeploy,
		Namespace:      in.Namespace,
		TargetName:     in.Deployment,
		TargetReplicas: in.TargetReplicas,
		Reason:         in.Reason,
	})
}

func (s *AgentService) toolRemediateRollbackDeployment(ctx context.Context, _ *mcp.CallToolRequest, in agentRemediateDeploymentInput) (*mcp.CallToolResult, any, error) {
	return s.dispatchRemediationTool(ctx, remediationToolRequest{
		Tool:       remediationToolRollbackDeploy,
		Namespace:  in.Namespace,
		TargetName: in.Deployment,
		Reason:     in.Reason,
	})
}
