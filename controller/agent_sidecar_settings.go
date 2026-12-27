package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/yunzck8s/KubeZhiwei/service"

	"github.com/gin-gonic/gin"
	"github.com/wonderivan/logger"
)

// ===== sidecar 运行时参数（UI 可配，随 /chat 请求体下发覆盖 sidecar env）=====

// GetSidecarSettings 获取 sidecar 运行时参数：GET /api/agent/sidecar-settings
func (a *agentCtl) GetSidecarSettings(ctx *gin.Context) {
	if !a.available(ctx) {
		return
	}
	if service.Agent.SidecarSettings == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "sidecar settings store 未初始化", "data": nil})
		return
	}
	// auto-memory 两项的真值在 CLI 的 settings.json 里（不在本 store），严格读取并回填，
	// 任一存储读取失败或文件损坏时拒绝向全量 PUT 管理端返回假默认值。
	cur, err := service.Agent.SidecarSettings.GetStrict(ctx.Request.Context())
	if err != nil {
		logger.Error("agent sidecar settings strict get failed: %v", err)
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "获取 sidecar 设置失败，存储暂不可用", "data": nil})
		return
	}
	autoMemory, autoDream, err := service.Agent.ReadMemoryTogglesStrict()
	if err != nil {
		logger.Error("agent sidecar settings read memory toggles failed: %v", err)
		var afe *service.AgentFileError
		if errors.Is(err, service.ErrSettingsFileCorrupt) || (errors.As(err, &afe) && afe.Status == http.StatusUnprocessableEntity) {
			ctx.JSON(http.StatusUnprocessableEntity, gin.H{"error": "settings_json_corrupt", "msg": "记忆开关配置文件损坏，请检查 settings.json", "data": nil})
			return
		}
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "读取记忆开关失败，请稍后重试", "data": nil})
		return
	}
	cur.AutoMemoryEnabled = &autoMemory
	cur.AutoDreamEnabled = &autoDream
	ctx.JSON(http.StatusOK, gin.H{"msg": "获取 sidecar 设置成功", "data": cur})
}

// UpdateSidecarSettings 保存 sidecar 运行时参数：PUT /api/agent/sidecar-settings
// body 为全量设置（字段留空 = 未设置 = sidecar 跟随自身 env/默认）
func (a *agentCtl) UpdateSidecarSettings(ctx *gin.Context) {
	if !a.available(ctx) {
		return
	}
	if service.Agent.SidecarSettings == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"msg": "sidecar settings store 未初始化", "data": nil})
		return
	}
	rawBody, err := io.ReadAll(io.LimitReader(ctx.Request.Body, 1<<20))
	if err != nil {
		logger.Error("agent sidecar settings read body failed: %v", err)
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "读取参数失败", "data": nil})
		return
	}
	var rawFields map[string]json.RawMessage
	_ = json.Unmarshal(rawBody, &rawFields)
	rawPiDisabled, hasPiDisabled := rawFields["pi_disabled"]
	piDisabledIsNull := hasPiDisabled && bytes.Equal(bytes.TrimSpace(rawPiDisabled), []byte("null"))
	var clearPiDisabled bool
	if rawClear, ok := rawFields["clear_pi_disabled"]; ok {
		if err := json.Unmarshal(rawClear, &clearPiDisabled); err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "clear_pi_disabled 参数必须是布尔值", "data": nil})
			return
		}
	}
	var expectedVersion *int64
	if rawVer, ok := rawFields["expected_version"]; ok && !bytes.Equal(bytes.TrimSpace(rawVer), []byte("null")) {
		var v int64
		if err := json.Unmarshal(rawVer, &v); err != nil || v < 0 {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "expected_version 参数无效", "data": nil})
			return
		}
		expectedVersion = &v
	} else if rawVer, ok := rawFields["settings_version"]; ok && !bytes.Equal(bytes.TrimSpace(rawVer), []byte("null")) {
		var v int64
		if err := json.Unmarshal(rawVer, &v); err != nil || v < 0 {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": "settings_version 参数无效", "data": nil})
			return
		}
		expectedVersion = &v
	}

	in := new(service.SidecarSettings)
	if err := json.Unmarshal(rawBody, in); err != nil {
		logger.Error("agent sidecar settings bind json failed: %v", err)
		ctx.JSON(http.StatusBadRequest, gin.H{"msg": "请求参数格式无效", "data": nil})
		return
	}
	if in.AutoMemoryEnabled != nil || in.AutoDreamEnabled != nil {
		if err := service.Agent.EnsureSettingsJSONLegacyBackup(); err != nil {
			logger.Error("agent sidecar settings legacy backup failed: %v", err)
			ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "记忆开关备份失败，已中止保存，请稍后重试或查看服务端日志", "data": nil})
			return
		}
	}
	prev, committed, err := service.Agent.SidecarSettings.SetWithOptionsReturning(*in, service.SetSidecarOptions{
		ExplicitPiDisabled: hasPiDisabled,
		PiDisabledIsNull:   piDisabledIsNull,
		ClearPiDisabled:    clearPiDisabled,
		ExpectedVersion:    expectedVersion,
		RequireClearAction: true,
	})
	if err != nil {
		if errors.Is(err, service.ErrHarnessEngineSwitchBlocked) {
			ctx.JSON(http.StatusConflict, gin.H{"error": "harness_engine_locked", "msg": err.Error(), "data": nil})
			return
		}
		if errors.Is(err, service.ErrSettingsVersionConflict) {
			ctx.JSON(http.StatusConflict, gin.H{"error": "settings_version_conflict", "msg": err.Error(), "data": nil})
			return
		}
		if errors.Is(err, service.ErrSidecarSettingsInvalid) {
			ctx.JSON(http.StatusBadRequest, gin.H{"msg": err.Error(), "data": nil})
			return
		}
		logger.Error("agent sidecar settings update failed: %v", err)
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "保存 sidecar 设置失败，请稍后重试或查看服务端日志", "data": nil})
		return
	}
	// auto-memory 两项不走请求体下发（CLI 启动时读文件），落到 settings.json；失败时执行 CAS 补偿回滚。
	if err := service.Agent.ApplyMemorySettingsWithVersion(in.AutoMemoryEnabled, in.AutoDreamEnabled, committed.SettingsVersion); err != nil {
		if rbErr := service.Agent.SidecarSettings.RollbackSettingsIfVersion(committed.SettingsVersion, prev); rbErr != nil {
			logger.Warn("agent sidecar settings: 记忆开关写入失败后的补偿回滚失败: " + rbErr.Error())
		}
		var afe *service.AgentFileError
		if errors.Is(err, service.ErrSettingsVersionConflict) || (errors.As(err, &afe) && afe.Status == http.StatusConflict) {
			ctx.JSON(http.StatusConflict, gin.H{"error": "settings_version_conflict", "msg": service.ErrSettingsVersionConflict.Error(), "data": nil})
			return
		}
		logger.Error("agent sidecar settings memory toggles write failed: %v", err)
		ctx.JSON(http.StatusInternalServerError, gin.H{"msg": "记忆开关写入失败，请稍后重试或查看服务端日志", "data": nil})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"msg": "已保存", "data": gin.H{"settings_version": committed.SettingsVersion}})
}
