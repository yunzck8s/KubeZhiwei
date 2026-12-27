package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wonderivan/logger"

	"github.com/yunzck8s/KubeZhiwei/store"
)

// StartStackDeploy 创建（或接管失败态）Stack 部署实例并异步按 DAG 拓扑序同步镜像与执行各步骤。
func (s *MarketService) StartStackDeploy(ctx context.Context, req MarketStackDeployRequest, principal *store.Principal, operatorID, operatorName string) (*MarketStackInstanceView, error) {
	return s.startStackExecution(ctx, "", "install", req, MarketStackRetryRequest{}, principal, operatorID, operatorName)
}

// StartStackUpgrade 对已有 Stack 实例发起版本或参数升级。
func (s *MarketService) StartStackUpgrade(ctx context.Context, instanceID string, req MarketStackDeployRequest, principal *store.Principal, operatorID, operatorName string) (*MarketStackInstanceView, error) {
	return s.startStackExecution(ctx, instanceID, "upgrade", req, MarketStackRetryRequest{}, principal, operatorID, operatorName)
}

// RetryStackInstance 从失败步骤或指定步骤断点续装，跳过已 succeeded 步骤且不破坏已成功组件。
func (s *MarketService) RetryStackInstance(ctx context.Context, instanceID string, req MarketStackRetryRequest, principal *store.Principal, operatorID, operatorName string) (*MarketStackInstanceView, error) {
	return s.startStackExecution(ctx, instanceID, "retry", MarketStackDeployRequest{}, req, principal, operatorID, operatorName)
}

func (s *MarketService) startStackExecution(
	ctx context.Context,
	instanceID, mode string,
	deployReq MarketStackDeployRequest,
	retryReq MarketStackRetryRequest,
	principal *store.Principal,
	operatorID, operatorName string,
) (*MarketStackInstanceView, error) {
	repo, err := s.readyRepo()
	if err != nil {
		return nil, err
	}

	var existingInst *store.MarketStackInstance
	if instanceID != "" {
		existingInst, err = repo.GetStackInstance(ctx, strings.TrimSpace(instanceID))
		if err != nil {
			return nil, wrapMarketNotFound(err, fmt.Sprintf("Stack 实例 %s 不存在", instanceID))
		}
		if existingInst.Status == "installing" || existingInst.Status == "upgrading" || existingInst.Status == "uninstalling" {
			return nil, fmt.Errorf("%w: Stack 实例 %s 当前处于 %s 状态，请稍后重试", ErrMarketConflict, existingInst.InstanceName, existingInst.Status)
		}
	}

	normCluster, targetNS, instName, appID, cvID, valuesOverrides, imageOverrides, err := resolveStartStackInputs(mode, existingInst, deployReq, retryReq)
	if err != nil {
		return nil, err
	}
	if instName == "" {
		return nil, fmt.Errorf("%w: instance_name 不能为空", ErrBadRequest)
	}

	app, cv, err := s.resolveStackAppAndChart(ctx, appID, cvID)
	if err != nil {
		return nil, err
	}
	spec, err := parseStackSpecFromChartVersion(cv)
	if err != nil {
		return nil, err
	}
	if targetNS == "" {
		targetNS = firstNonEmpty(strings.TrimSpace(deployReq.Namespace), strings.TrimSpace(spec.Metadata.DefaultNamespace), "default")
	}

	rawUserParams := deployReq.Params
	if existingInst != nil && (mode == "retry" || mode == "upgrade") {
		if mode == "retry" {
			rawUserParams = mergeRetryOrUpgradeStackParams(spec, existingInst.Params, retryReq.Params)
		} else {
			rawUserParams = mergeRetryOrUpgradeStackParams(spec, existingInst.Params, deployReq.Params)
		}
	}

	orderedSteps, err := topoSortStackSteps(spec.Steps)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrBadRequest, err)
	}
	assetsMap, err := s.loadStackAssets(ctx, cv)
	if err != nil {
		return nil, err
	}

	hints, kubeClient := s.collectEnvHintsWithExecutor(ctx, normCluster)
	resolvedParams, evalCtx, secretVals, err := resolveStackParamsAndEvalContext(spec, rawUserParams, hints, targetNS)
	if err != nil {
		return nil, err
	}

	pfChecks, _, _, adminForbidden := evaluateStackSpecPreflight(ctx, kubeClient, spec, hints, principal, mode == "install")
	if adminForbidden {
		return nil, fmt.Errorf("%w: 该 Stack 套装要求集群超级管理员权限", ErrMarketForbidden)
	}
	if mode != "retry" {
		for _, chk := range pfChecks {
			if chk.Status != "fail" {
				continue
			}
			if strings.HasPrefix(chk.Name, "stack_conflict") {
				return nil, fmt.Errorf("%w: %s", ErrMarketConflict, chk.Message)
			}
			return nil, fmt.Errorf("%w: %s", ErrBadRequest, chk.Message)
		}
	}

	skipSteps, err := computeStackRetrySkipSteps(ctx, repo, mode, existingInst, orderedSteps, retryReq.FromStepID)
	if err != nil {
		return nil, redactStackError(err, secretVals)
	}
	enabledMap, stepNSMap, err := evaluateStackStepSchedule(orderedSteps, evalCtx, targetNS)
	if err != nil {
		return nil, redactStackError(err, secretVals)
	}
	if err := s.precheckStackStepsRBAC(ctx, normCluster, targetNS, orderedSteps, enabledMap, skipSteps, stepNSMap, assetsMap, evalCtx, valuesOverrides, secretVals, principal); err != nil {
		return nil, redactStackError(err, secretVals)
	}

	releaseLock, err := acquireMarketStackLock(ctx, normCluster, targetNS, instName)
	if err != nil {
		return nil, err
	}
	lockTransferred := false
	defer func() {
		if !lockTransferred && releaseLock != nil {
			releaseLock()
		}
	}()

	if mode == "install" {
		if dup, derr := repo.GetStackInstanceByKey(ctx, normCluster, targetNS, instName); derr == nil && dup != nil {
			if dup.Status != "uninstalled" {
				return nil, fmt.Errorf("%w: Stack 实例 %s/%s 已存在 (status=%s)，请使用升级或断点续装", ErrMarketConflict, targetNS, instName, dup.Status)
			}
			existingInst = dup
		}
	}

	storedParamsJSON, err := encryptStackParamsForStore(spec, resolvedParams)
	if err != nil {
		return nil, err
	}

	now, ownerPod := time.Now().UTC(), currentPodName()
	task := &store.MarketReleaseTask{
		ID: newMarketID("mrt_", 12), Cluster: normCluster, Namespace: targetNS, ReleaseName: instName,
		AppID: app.ID, ChartVersionID: cv.ID, TargetVersion: cv.Version, Action: "stack_" + mode, Status: "running",
		LogText:    fmt.Sprintf("[%s] 开始执行 Stack %s (%s/%s)", now.Format(time.RFC3339), mode, targetNS, instName),
		OperatorID: operatorID, OperatorName: operatorName, OwnerPod: ownerPod, HeartbeatAt: &now, StartedAt: &now,
	}

	instStatus := "installing"
	if mode == "upgrade" {
		instStatus = "upgrading"
	}
	inst := &store.MarketStackInstance{
		Cluster: normCluster, Namespace: targetNS, InstanceName: instName,
		AppID: app.ID, ChartVersionID: cv.ID, ChartVersion: cv.Version,
		Params: storedParamsJSON, Status: instStatus, LastTaskID: task.ID, LastError: "", CreatedBy: operatorName,
	}
	existingID := ""
	if existingInst != nil {
		existingID = existingInst.ID
		inst.ID = existingInst.ID
		inst.CreatedBy = firstNonEmpty(existingInst.CreatedBy, operatorName)
	}

	stepRuns := buildInitialStackStepRuns(ctx, repo, existingID, task.ID, mode, orderedSteps, enabledMap, skipSteps, stepNSMap)
	if err := repo.StartStackExecutionTx(ctx, task, inst, stepRuns); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, fmt.Errorf("%w: Stack 实例 %s/%s 已有正在运行的发布任务", ErrMarketConflict, targetNS, instName)
		}
		return nil, err
	}

	view := toStackInstanceView(*inst, app, spec, stepRuns)
	lockTransferred = true
	go s.runStackDeployAsync(
		inst, task, app, cv, spec, orderedSteps, enabledMap, skipSteps, stepNSMap,
		assetsMap, hints, evalCtx, secretVals, valuesOverrides, imageOverrides,
		principal, operatorName, releaseLock,
	)
	return &view, nil
}

func resolveStartStackInputs(
	mode string,
	existingInst *store.MarketStackInstance,
	deployReq MarketStackDeployRequest,
	retryReq MarketStackRetryRequest,
) (cluster, ns, instName, appID, cvID string, valOvr, imgOvr map[string]string, err error) {
	switch mode {
	case "retry":
		if existingInst == nil {
			return "", "", "", "", "", nil, nil, fmt.Errorf("%w: 断点续装缺少目标 Stack 实例", ErrBadRequest)
		}
		return normalizeMarketClusterForReleaseList(existingInst.Cluster), strings.TrimSpace(existingInst.Namespace),
			strings.TrimSpace(existingInst.InstanceName), strings.TrimSpace(existingInst.AppID), existingInst.ChartVersionID,
			retryReq.ValuesOverrides, retryReq.ImageOverrides, nil
	case "upgrade":
		if existingInst == nil {
			return "", "", "", "", "", nil, nil, fmt.Errorf("%w: 升级缺少目标 Stack 实例", ErrBadRequest)
		}
		lockedCluster := normalizeMarketClusterForReleaseList(existingInst.Cluster)
		lockedNS := strings.TrimSpace(existingInst.Namespace)
		lockedName := strings.TrimSpace(existingInst.InstanceName)
		lockedAppID := strings.TrimSpace(existingInst.AppID)
		if reqCluster := strings.TrimSpace(deployReq.Cluster); reqCluster != "" && normalizeMarketClusterForReleaseList(reqCluster) != lockedCluster {
			return "", "", "", "", "", nil, nil, fmt.Errorf("%w: Stack 升级不允许变更集群 (%s != %s)", ErrBadRequest, reqCluster, lockedCluster)
		}
		if reqNS := strings.TrimSpace(deployReq.Namespace); reqNS != "" && reqNS != lockedNS {
			return "", "", "", "", "", nil, nil, fmt.Errorf("%w: Stack 升级不允许变更命名空间 (%s != %s)", ErrBadRequest, reqNS, lockedNS)
		}
		if reqName := strings.TrimSpace(deployReq.InstanceName); reqName != "" && reqName != lockedName {
			return "", "", "", "", "", nil, nil, fmt.Errorf("%w: Stack 升级不允许变更实例名 (%s != %s)", ErrBadRequest, reqName, lockedName)
		}
		if reqAppID := strings.TrimSpace(deployReq.AppID); reqAppID != "" && reqAppID != lockedAppID {
			return "", "", "", "", "", nil, nil, fmt.Errorf("%w: Stack 升级不允许变更应用 (%s != %s)", ErrBadRequest, reqAppID, lockedAppID)
		}
		return lockedCluster, lockedNS, lockedName, lockedAppID,
			firstNonEmpty(strings.TrimSpace(deployReq.ChartVersionID), existingInst.ChartVersionID),
			deployReq.ValuesOverrides, deployReq.ImageOverrides, nil
	default:
		return normalizeMarketClusterForReleaseList(deployReq.Cluster), "",
			strings.TrimSpace(deployReq.InstanceName), strings.TrimSpace(deployReq.AppID), strings.TrimSpace(deployReq.ChartVersionID),
			deployReq.ValuesOverrides, deployReq.ImageOverrides, nil
	}
}

func computeStackRetrySkipSteps(ctx context.Context, repo store.MarketRepository, mode string, existingInst *store.MarketStackInstance, orderedSteps []MarketStackStepSpec, rawFrom string) (map[string]bool, error) {
	skipSteps := make(map[string]bool)
	if mode != "retry" || existingInst == nil {
		return skipSteps, nil
	}
	prevRuns, _ := repo.ListStackStepRuns(ctx, existingInst.ID)
	prevStatus := make(map[string]string, len(prevRuns))
	for _, r := range prevRuns {
		prevStatus[r.StepID] = r.Status
	}
	fromStep := strings.TrimSpace(rawFrom)
	foundFrom := fromStep == ""
	for _, step := range orderedSteps {
		if !foundFrom {
			if step.ID == fromStep {
				foundFrom = true
			} else if prevStatus[step.ID] == "succeeded" {
				skipSteps[step.ID] = true
			}
		} else if fromStep == "" && prevStatus[step.ID] == "succeeded" {
			skipSteps[step.ID] = true
		}
	}
	if fromStep != "" && !foundFrom {
		return nil, fmt.Errorf("%w: 指定的重试起始步骤 %q 不存在", ErrBadRequest, fromStep)
	}
	return skipSteps, nil
}

func (s *MarketService) precheckStackStepsRBAC(
	ctx context.Context,
	normCluster, targetNS string,
	orderedSteps []MarketStackStepSpec,
	enabledMap, skipSteps map[string]bool,
	stepNSMap map[string]string,
	assetsMap map[string][]byte,
	evalCtx StackEvalContext,
	valuesOverrides map[string]string,
	secretVals []string,
	principal *store.Principal,
) error {
	if principal == nil {
		return fmt.Errorf("%w: 未认证主体禁止执行 Stack 部署操作", ErrMarketForbidden)
	}
	if !principal.IsSuperAdmin && !principal.Breakglass {
		if !PrincipalHasNamespacePerm(principal, normCluster, targetNS, "helm.write") {
			return fmt.Errorf("%w: 缺少命名空间 %s 的 helm.write 权限", ErrMarketForbidden, targetNS)
		}
	}
	for _, step := range orderedSteps {
		if !enabledMap[step.ID] || skipSteps[step.ID] {
			continue
		}
		if principal.IsSuperAdmin || principal.Breakglass {
			continue
		}
		stepNS := stepNSMap[step.ID]
		if !PrincipalHasNamespacePerm(principal, normCluster, stepNS, "helm.write") {
			return fmt.Errorf("%w: 缺少步骤 %s 目标命名空间 %s 的 helm.write 权限", ErrMarketForbidden, step.ID, stepNS)
		}
		if step.Type == "helm" {
			ch, err := loadHelmChartFromStackAssets(assetsMap, step.ChartPath)
			if err != nil {
				return redactStackError(err, secretVals)
			}
			effVals, _, err := buildStackStepHelmValues(step, evalCtx, valuesOverrides[step.ID])
			if err != nil {
				return redactStackError(err, secretVals)
			}
			_, fullWithHooks, dryErr := s.helmEngine().renderDryRunManifestWithHooks(nil, normCluster, "install", stepNS, step.ReleaseName, ch, effVals, nil)
			if dryErr != nil {
				return redactStackError(fmt.Errorf("步骤 %s 预演失败: %w", step.ID, dryErr), secretVals)
			}
			if rerr := validateHelmChartAndManifestWithOptions(ctx, normCluster, principal, stepNS, ch, fullWithHooks, step.CreateNamespace, step.UpgradeCRDs); rerr != nil {
				return redactStackError(rerr, secretVals)
			}
		} else {
			templated, err := renderStackNonHelmBaseManifest(step, assetsMap, evalCtx)
			if err != nil {
				return redactStackError(err, secretVals)
			}
			if rerr := validateStackNonHelmStepRBAC(ctx, normCluster, principal, stepNS, templated, step.CreateNamespace); rerr != nil {
				return redactStackError(rerr, secretVals)
			}
		}
	}
	return nil
}

func buildInitialStackStepRuns(
	ctx context.Context,
	repo store.MarketRepository,
	existingInstID, taskID, mode string,
	orderedSteps []MarketStackStepSpec,
	enabledMap, skipSteps map[string]bool,
	stepNSMap map[string]string,
) []store.MarketStackStepRun {
	existingRunsMap := make(map[string]store.MarketStackStepRun)
	if existingInstID != "" {
		if oldRuns, err := repo.ListStackStepRuns(ctx, existingInstID); err == nil {
			for _, r := range oldRuns {
				existingRunsMap[r.StepID] = r
			}
		}
	}
	stepRuns := make([]store.MarketStackStepRun, 0, len(orderedSteps))
	for i, step := range orderedSteps {
		if mode == "retry" && skipSteps[step.ID] {
			if prev, ok := existingRunsMap[step.ID]; ok {
				stepRuns = append(stepRuns, prev)
				continue
			}
		}
		st := "pending"
		if !enabledMap[step.ID] {
			st = "skipped"
		}
		sr := store.MarketStackStepRun{
			InstanceID: existingInstID, TaskID: taskID, StepID: step.ID, StepOrder: i + 1, StepType: step.Type,
			TargetNamespace: stepNSMap[step.ID], ReleaseName: step.ReleaseName, Status: st,
		}
		if prev, ok := existingRunsMap[step.ID]; ok {
			sr.ID = prev.ID
			sr.Revision = prev.Revision
			sr.AppliedObjects = prev.AppliedObjects
		}
		stepRuns = append(stepRuns, sr)
	}
	return stepRuns
}

func (s *MarketService) runStackDeployAsync(
	inst *store.MarketStackInstance,
	task *store.MarketReleaseTask,
	app *store.MarketApp,
	cv *store.MarketChartVersion,
	spec *MarketStackSpec,
	orderedSteps []MarketStackStepSpec,
	enabledMap, skipSteps map[string]bool,
	stepNSMap map[string]string,
	assetsMap map[string][]byte,
	hints *MarketClusterEnvHints,
	evalCtx StackEvalContext,
	secretVals []string,
	valuesOverrides, imageOverrides map[string]string,
	principal *store.Principal,
	operatorName string,
	releaseLock func(),
) {
	repo := s.repo()
	runner := newMarketTaskRunner(repo, task, task.OwnerPod)
	hbCtx, hbCancel := context.WithCancel(context.Background())
	hbDone := make(chan struct{})
	hbInterval := marketReleaseTaskHeartbeatInterval
	if hbInterval <= 0 {
		hbInterval = 30 * time.Second
	}
	go func() {
		defer close(hbDone)
		ticker := time.NewTicker(hbInterval)
		defer ticker.Stop()
		for {
			select {
			case <-hbCtx.Done():
				return
			case <-ticker.C:
				tCtx, tCancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = repo.TouchReleaseTaskHeartbeat(tCtx, task.ID, task.OwnerPod)
				tCancel()
			}
		}
	}()

	runCtx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	failStack := func(stepRun *store.MarketStackStepRun, rawErr error) {
		safeMsg := RedactSecretValues(rawErr.Error(), secretVals...)
		now := time.Now().UTC()
		pCtx, pCancel := context.WithTimeout(context.Background(), marketReleaseTaskPersistTimeout)
		defer pCancel()
		if stepRun != nil {
			stepRun.Status = "failed"
			stepRun.ErrorText = safeMsg
			stepRun.FinishedAt = &now
			if stepRun.LogText != "" {
				stepRun.LogText += "\n"
			}
			stepRun.LogText += "[ERROR] " + safeMsg
			_ = repo.UpsertStackStepRun(pCtx, stepRun)
		}
		inst.Status = "failed"
		inst.LastError = safeMsg
		_ = repo.UpsertStackInstance(pCtx, inst)
		runner.fail("Stack 执行失败: ", errors.New(safeMsg))
	}

	defer func() {
		if r := recover(); r != nil {
			sanitized := RedactSecretValues(sanitizeMarketPanicReason(r), secretVals...)
			logger.Error("[Market] Stack 任务协程 panic (inst=%s): %s", inst.ID, sanitized)
			failStack(nil, errors.New(sanitized))
		}
		hbCancel()
		<-hbDone
		cancel()
		if releaseLock != nil {
			releaseLock()
		}
		runner.finalizeIfNonTerminal("Stack 发布任务未正常收敛，已自动标记为失败")
	}()

	exec := getStackClusterExecutor()
	cm := parseChartStoredMeta(cv)
	if ownErr := s.precheckStackHelmOwnershipBeforeDeploy(
		runCtx, exec, inst.Cluster, orderedSteps, enabledMap, skipSteps, stepNSMap, assetsMap, evalCtx, cm, valuesOverrides,
	); ownErr != nil {
		failStack(nil, ownErr)
		return
	}

	allArts := s.listImageArtifactsForChartVersion(runCtx, cv)
	syncTargets := filterStackImageArtifacts(spec, assetsMap, allArts, enabledMap)
	if len(syncTargets) > 0 {
		runner.appendLog(fmt.Sprintf("正在同步 %d 个关联镜像到集群仓库...", len(syncTargets)))
		batchRes, serr := s.RegSvc().SyncChartImagesBatch(runCtx, inst.Cluster, syncTargets)
		if serr != nil || (batchRes != nil && batchRes.Failed > 0) {
			if serr == nil {
				serr = fmt.Errorf("%d 个镜像同步失败", batchRes.Failed)
			}
			failStack(nil, fmt.Errorf("镜像同步失败: %w", serr))
			return
		}
		if batchRes != nil {
			runner.appendLog(fmt.Sprintf("关联镜像同步完成 (%d/%d)", batchRes.Synced, batchRes.Total))
		}
	}

	sourceRegistries := collectStackSourceRegistries(spec, cv)
	pullRegistry, projectPrefix := s.resolveClusterPullRegistry(runCtx, inst.Cluster, hints.PullRegistry)

	for i, step := range orderedSteps {
		if !enabledMap[step.ID] || skipSteps[step.ID] {
			continue
		}
		stepNS := stepNSMap[step.ID]
		now := time.Now().UTC()
		inst.CurrentStep = step.ID
		_ = repo.UpsertStackInstance(runCtx, inst)

		stepRun := &store.MarketStackStepRun{
			InstanceID: inst.ID, TaskID: task.ID, StepID: step.ID, StepOrder: i + 1,
			StepType: step.Type, TargetNamespace: stepNS, ReleaseName: step.ReleaseName,
			Status: "running", StartedAt: &now,
		}
		if prevRuns, lerr := repo.ListStackStepRuns(runCtx, inst.ID); lerr == nil {
			for _, pr := range prevRuns {
				if pr.StepID == step.ID {
					stepRun.ID, stepRun.Revision, stepRun.AppliedObjects = pr.ID, pr.Revision, pr.AppliedObjects
					break
				}
			}
		}
		_ = repo.UpsertStackStepRun(runCtx, stepRun)

		var stepLogs []string
		stepLogFn := func(msg string) {
			safe := RedactSecretValues(strings.TrimSpace(msg), secretVals...)
			if safe == "" {
				return
			}
			stepLogs = append(stepLogs, fmt.Sprintf("[%s] %s", time.Now().UTC().Format("15:04:05"), safe))
			runner.appendLog(fmt.Sprintf("[%s] %s", step.ID, safe))
		}

		stepCtx, stepCancel := context.WithTimeout(runCtx, parseStepTimeout(step.Timeout))
		stepErr := s.executeSingleStackStep(
			stepCtx, exec, inst, task, app, cv, step, stepNS, stepRun, assetsMap, evalCtx, cm,
			syncTargets, sourceRegistries, pullRegistry, projectPrefix, valuesOverrides, imageOverrides,
			secretVals, principal, operatorName, stepLogFn,
		)
		stepCancel()

		stepRun.LogText = strings.Join(stepLogs, "\n")
		if stepErr != nil {
			failStack(stepRun, stepErr)
			return
		}
		fin := time.Now().UTC()
		stepRun.Status, stepRun.ErrorText, stepRun.FinishedAt = "succeeded", "", &fin
		if uerr := repo.UpsertStackStepRun(runCtx, stepRun); uerr != nil {
			failStack(stepRun, uerr)
			return
		}
	}

	finCtx, finCancel := context.WithTimeout(context.Background(), marketReleaseTaskPersistTimeout)
	defer finCancel()
	inst.Status, inst.CurrentStep, inst.LastError = "deployed", "", ""
	_ = repo.UpsertStackInstance(finCtx, inst)
	runner.succeed(inst.ID, 1)
}

func (s *MarketService) precheckStackHelmOwnershipBeforeDeploy(
	ctx context.Context,
	exec stackClusterExecutor,
	cluster string,
	orderedSteps []MarketStackStepSpec,
	enabledMap, skipSteps map[string]bool,
	stepNSMap map[string]string,
	assetsMap map[string][]byte,
	evalCtx StackEvalContext,
	cm *ChartStoredMeta,
	valuesOverrides map[string]string,
) error {
	if exec == nil {
		return nil
	}
	kubeClient, _ := exec.GetKubeClient(cluster)
	dyn, mapper, err := exec.GetDynamicAndMapper(cluster)
	if err != nil || dyn == nil || mapper == nil {
		return nil
	}
	eng := s.helmEngine()
	for _, step := range orderedSteps {
		if !enabledMap[step.ID] || skipSteps[step.ID] || step.Type != "helm" {
			continue
		}
		stepNS := stepNSMap[step.ID]
		ch, cerr := loadHelmChartFromStackAssets(assetsMap, step.ChartPath)
		if cerr != nil {
			continue
		}
		effVals, _, verr := buildStackStepHelmValues(step, evalCtx, valuesOverrides[step.ID])
		if verr != nil {
			continue
		}
		effVals, _ = eng.alignChartValuesForCluster(ctx, cluster, stepNS, ch, cm, effVals, nil)
		mode := "install"
		actionCfg, _ := NewHelmActionConfigForCluster(cluster, stepNS, nil)
		if exRel, gerr := exec.GetHelmRelease(cluster, stepNS, step.ReleaseName); gerr == nil && exRel != nil {
			if !isNeverDeployedFailedHelmRelease(cluster, stepNS, step.ReleaseName, exRel) {
				mode = "upgrade_chart"
			}
		}
		manifest, _, dryErr := eng.renderDryRunManifestWithHooks(actionCfg, cluster, mode, stepNS, step.ReleaseName, ch, effVals, nil)
		if dryErr != nil {
			// 部分步骤可能强依赖前置步骤安装的 CRD，模板预演报错时不阻断启动，交由执行阶段处理。
			continue
		}
		if ownChk, _ := checkHelmManifestOwnershipConflicts(ctx, kubeClient, dyn, mapper, mode, stepNS, step.ReleaseName, manifest, ch); ownChk != nil {
			return fmt.Errorf("步骤 %s (%s/%s) 部署前归属检查失败: %s", step.ID, stepNS, step.ReleaseName, ownChk.Message)
		}
	}
	return nil
}
