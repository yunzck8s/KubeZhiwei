package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"k8s.io/client-go/kubernetes"
	"github.com/yunzck8s/KubeZhiwei/store"
)

// Only the digest enters the ledger. A repeated call with the same operation in
// the same turn must not execute twice, even if the SDK regenerates a tool ID.
func (s *AgentService) runToolWrite(ctx context.Context, dec *mcpAuthzDecision, kind, tool string, params any, execute func() error) error {
	in := PrepareExternalActionInput{
		ActionKind: kind, OwnerUserID: dec.UserID, TargetSummary: tool,
		ParamsSHA256: ComputeParamsSHA256([]any{dec.EffCluster, tool, params}),
	}
	if dec.Scope != nil {
		in.SessionID, in.TurnID = dec.Scope.SessionID, dec.Scope.TurnID
		// Legacy non-HA signed scopes have no chat turn. Scope the replay key
		// to that delegation instead of generating a fresh ID on each retry.
		if rt := GetHARuntime(); (rt == nil || rt.Redis == nil) && (in.SessionID == "" || in.TurnID == "") {
			in.SessionID = "scope:" + ComputeParamsSHA256(dec.UserID)[:32]
			in.TurnID = "scope:" + ComputeParamsSHA256(dec.Scope)[:32]
		}
	}
	return s.runExternalWrite(ctx, in, func() error {
		if err := verifyInteractiveWriteTurnLease(ctx, dec.Scope, tool); err != nil {
			return err
		}
		return execute()
	})
}

func (s *AgentService) runExternalWrite(ctx context.Context, in PrepareExternalActionInput, execute func() error) error {
	if s == nil || s.ActionLedger == nil {
		return errors.New("外部动作账本不可用")
	}
	ledger := s.ActionLedger
	action, created, err := ledger.Prepare(ctx, in)
	if err != nil {
		return err
	}
	if !created || action == nil {
		if action == nil {
			return errors.New("外部动作登记失败")
		}
		return fmt.Errorf("动作 %s 已登记（%s），禁止重复执行，请核对结果", action.ActionID, action.Status)
	}
	id := action.ActionID
	if _, err = ledger.Transition(ctx, TransitionExternalActionInput{
		ActionID: id, NextStatus: store.AgentExternalActionStatusExecuting, LeaseGeneration: in.LeaseGeneration,
	}); err != nil {
		return err
	}
	err = execute()
	finalCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err != nil {
		// A timeout does not prove that the target did not apply a change.
		_, recordErr := ledger.Transition(finalCtx, TransitionExternalActionInput{
			ActionID: id, NextStatus: store.AgentExternalActionStatusUnknown,
			ErrorMsg: "外部操作未取得确定回执，需要核对目标状态",
		})
		return errors.Join(err, recordErr)
	}
	_, err = ledger.finalizeSucceeded(finalCtx, id, map[string]any{"acknowledged": true})
	return err
}

func (inv *AgentInvestigator) executeTrackedRemediation(ctx context.Context, reportID, actionID string, req remediationToolRequest, client kubernetes.Interface, prepared *remediationPreparedTarget) error {
	return inv.runRemediationWrite(ctx, reportID, actionID, req, func() error {
		return inv.executePreparedAction(ctx, client, prepared)
	})
}

func (inv *AgentInvestigator) runRemediationWrite(ctx context.Context, reportID, actionID string, req remediationToolRequest, execute func() error) error {
	// An approval card can be regenerated. Deduplicate by effect within the report,
	// independent of card ID or the model's wording of the reason.
	digest := ComputeParamsSHA256([]any{reportID, req.Tool, req.Namespace, req.TargetName, req.TargetReplicas})
	return inv.agent.runExternalWrite(ctx, PrepareExternalActionInput{
		ActionID:   "act_" + digest[:40],
		ActionKind: ActionKindRemediation, SessionID: "remediation:" + reportID, TurnID: actionID,
		RunID: reportID, TargetSummary: req.Tool, ParamsSHA256: digest,
	}, execute)
}
