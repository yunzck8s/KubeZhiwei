package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"k8s.io/client-go/kubernetes"

	"github.com/yunzck8s/KubeZhiwei/store"
)

func (s *MarketService) executeDeployPreHooks(
	ctx context.Context,
	req MarketDeployRequest,
	cv *store.MarketChartVersion,
	taskID string,
	logFn func(string),
) error {
	if req.Hooks == nil {
		return nil
	}
	runFlyway := req.Hooks.Flyway != nil && req.Hooks.Flyway.Enabled
	runNacos := req.Hooks.Nacos != nil && req.Hooks.Nacos.Enabled
	if !runFlyway && !runNacos {
		return nil
	}

	var cm ChartStoredMeta
	if cv != nil && len(cv.ChartMeta) > 0 {
		_ = json.Unmarshal(cv.ChartMeta, &cm)
	}
	if cm.HooksSpec == nil || strings.TrimSpace(cm.HooksSpec.HooksObjectKey) == "" {
		return fmt.Errorf("%w: 当前 Chart 版本未包含前置 Hook 归档", ErrBadRequest)
	}
	rc, _, err := s.s3().GetObject(ctx, cm.HooksSpec.HooksObjectKey)
	if err != nil {
		return fmt.Errorf("从对象存储读取 Hook 归档失败: %w", err)
	}
	defer rc.Close()
	tgzBytes, err := io.ReadAll(io.LimitReader(rc, maxHooksArchiveTotalBytes+1))
	if err != nil {
		return fmt.Errorf("读取 Hook 归档流失败: %w", err)
	}
	if int64(len(tgzBytes)) > maxHooksArchiveTotalBytes {
		return fmt.Errorf("%w: Hook 归档大小超出安全上限", ErrBadRequest)
	}
	flywayFiles, nacosFiles, err := ExtractHooksArchiveSafe(tgzBytes)
	if err != nil {
		return err
	}

	var kubeClient kubernetes.Interface
	if cs, kerr := K8s.GetClient(req.Cluster); kerr == nil && cs != nil {
		kubeClient = cs
	} else if s.RegSvc() != nil && s.RegSvc().kubeFn != nil {
		kubeClient, _ = s.RegSvc().kubeFn(req.Cluster)
	}

	var secrets []string
	if runFlyway && req.Hooks.Flyway != nil {
		secrets = append(secrets, req.Hooks.Flyway.DBPassword)
	}
	if runNacos && req.Hooks.Nacos != nil {
		secrets = append(secrets, req.Hooks.Nacos.Password, req.Hooks.Nacos.DBPassword)
	}
	redactErr := func(cause error) error {
		if cause == nil {
			return nil
		}
		return fmt.Errorf("%s", RedactSecretValues(cause.Error(), secrets...))
	}

	if runFlyway && req.Hooks.Flyway != nil {
		toolImgHint := ""
		if cm.HooksSpec.Flyway != nil {
			toolImgHint = cm.HooksSpec.Flyway.ToolImageHint
		}
		rawToolImg := firstNonEmpty(strings.TrimSpace(req.Hooks.Flyway.ToolImage), strings.TrimSpace(toolImgHint))
		resolvedImg := s.resolveHookToolImage(ctx, req.Cluster, rawToolImg)
		if logFn != nil {
			logFn("正在执行 Flyway 数据库迁移 Hook...")
		}
		if err := ExecuteFlywayMigrationJob(ctx, kubeClient, req.Namespace, taskID, resolvedImg, flywayFiles, *req.Hooks.Flyway, logFn); err != nil {
			return redactErr(err)
		}
	}

	if runNacos && req.Hooks.Nacos != nil {
		if logFn != nil {
			logFn("正在执行 Nacos 配置导入 Hook...")
		}
		if err := ExecuteNacosConfigHook(ctx, kubeClient, nacosFiles, *req.Hooks.Nacos, logFn); err != nil {
			return redactErr(err)
		}
	}
	return nil
}

func (s *MarketService) resolveHookToolImage(ctx context.Context, cluster, rawToolImg string) string {
	target := strings.TrimSpace(rawToolImg)
	regSvc := s.RegSvc()
	var reg *resolvedRegistry
	if regSvc != nil {
		reg, _ = regSvc.ResolveRegistry(ctx, cluster)
	}
	if target == "" {
		hints := s.collectToolImageHints(ctx, reg)
		for _, h := range hints {
			if strings.Contains(strings.ToLower(h.AppSlug+h.SourceImage), "flyway") {
				return firstNonEmpty(h.TargetImage, h.SourceImage)
			}
		}
		return ""
	}
	if reg != nil && (reg.PullRegistry != "" || reg.PushEndpoint != "") {
		hints := s.collectToolImageHints(ctx, reg)
		_, wantName, wantTag := SplitImageRef(target)
		for _, h := range hints {
			_, hName, hTag := SplitImageRef(h.SourceImage)
			if strings.EqualFold(h.SourceImage, target) || (strings.EqualFold(hName, wantName) && strings.EqualFold(hTag, wantTag)) {
				return firstNonEmpty(h.TargetImage, target)
			}
		}
	}
	return target
}
