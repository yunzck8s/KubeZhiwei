package service

import (
	"fmt"
	"strings"
)

// MarketStackSpec 描述 bundle.yaml (schema_version: "2.0", kind: stack) 的多组件编排清单。
type MarketStackSpec struct {
	SchemaVersion string                 `json:"schema_version" yaml:"schema_version"`
	Kind          string                 `json:"kind" yaml:"kind"`
	RuntimeType   string                 `json:"runtime_type" yaml:"runtime_type"`
	Metadata      MarketStackMetadata    `json:"metadata" yaml:"metadata"`
	Preflight     *MarketStackPreflight  `json:"preflight,omitempty" yaml:"preflight,omitempty"`
	Parameters    []MarketStackParamSpec `json:"parameters,omitempty" yaml:"parameters,omitempty"`
	Images        *MarketStackImagesSpec `json:"images,omitempty" yaml:"images,omitempty"`
	Steps         []MarketStackStepSpec  `json:"steps" yaml:"steps"`
}

// MarketStackMetadata 描述 stack 应用元信息与版本边界。
type MarketStackMetadata struct {
	AppSlug          string `json:"app_slug" yaml:"app_slug"`
	DisplayName      string `json:"display_name" yaml:"display_name"`
	Version          string `json:"version" yaml:"version"`
	AppVersion       string `json:"app_version" yaml:"app_version"`
	Category         string `json:"category" yaml:"category"`
	Description      string `json:"description" yaml:"description"`
	Changelog        string `json:"changelog,omitempty" yaml:"changelog,omitempty"`
	DefaultNamespace string `json:"default_namespace,omitempty" yaml:"default_namespace,omitempty"`
	MinKubeVersion   string `json:"min_kube_version,omitempty" yaml:"min_kube_version,omitempty"`
}

// MarketStackPreflight 描述 stack 部署前集群准入与存量冲突检测规则。
type MarketStackPreflight struct {
	RequiresClusterAdmin   bool                      `json:"requires_cluster_admin,omitempty" yaml:"requires_cluster_admin,omitempty"`
	MinNodes               int                       `json:"min_nodes,omitempty" yaml:"min_nodes,omitempty"`
	RecommendedNodes       int                       `json:"recommended_nodes,omitempty" yaml:"recommended_nodes,omitempty"`
	RequiredStorageClasses []string                  `json:"required_storage_classes" yaml:"required_storage_classes"`
	RequiredNodeLabels     []string                  `json:"required_node_labels,omitempty" yaml:"required_node_labels,omitempty"`
	Conflicts              []MarketStackConflictSpec `json:"conflicts,omitempty" yaml:"conflicts,omitempty"`
}

// MarketStackConflictSpec 描述需检测的存量冲突项（如已有 Helm Release）。
type MarketStackConflictSpec struct {
	Type               string   `json:"type" yaml:"type"`
	Namespace          string   `json:"namespace" yaml:"namespace"`
	ReleaseNames       []string `json:"release_names,omitempty" yaml:"release_names,omitempty"`
	Action             string   `json:"action" yaml:"action"` // warn | block
	AllowGuidedCleanup bool     `json:"allow_guided_cleanup,omitempty" yaml:"allow_guided_cleanup,omitempty"`
	Message            string   `json:"message" yaml:"message"`
}

// MarketStackConflictMatch 描述预检阶段命中集群存量资源的冲突详情与引导清理能力。
type MarketStackConflictMatch struct {
	Type               string   `json:"type"`
	Namespace          string   `json:"namespace"`
	ReleaseNames       []string `json:"release_names"`
	Action             string   `json:"action"` // warn | block
	AllowGuidedCleanup bool     `json:"allow_guided_cleanup,omitempty"`
	Message            string   `json:"message"`
	ExistingReleases   []string `json:"existing_releases"`
}

// MarketStackParamSpec 描述部署向导参数表单定义。
type MarketStackParamSpec struct {
	Name        string      `json:"name" yaml:"name"`
	Label       string      `json:"label" yaml:"label"`
	Type        string      `json:"type" yaml:"type"` // string | boolean | number | storage_class | secret
	Required    bool        `json:"required,omitempty" yaml:"required,omitempty"`
	Default     interface{} `json:"default,omitempty" yaml:"default,omitempty"`
	When        string      `json:"when,omitempty" yaml:"when,omitempty"`
	Description string      `json:"description,omitempty" yaml:"description,omitempty"`
}

// MarketStackImagesSpec 描述 stack 源镜像仓库与各镜像归档声明。
type MarketStackImagesSpec struct {
	SourceRegistries []string                      `json:"source_registries,omitempty" yaml:"source_registries,omitempty"`
	Archives         []MarketStackImageArchiveSpec `json:"archives,omitempty" yaml:"archives,omitempty"`
}

// MarketStackImageArchiveSpec 描述单个离线镜像归档文件与关联部署步骤。
type MarketStackImageArchiveSpec struct {
	File       string   `json:"file" yaml:"file"`
	Arch       string   `json:"arch,omitempty" yaml:"arch,omitempty"`
	ImageCount int      `json:"image_count,omitempty" yaml:"image_count,omitempty"`
	Steps      []string `json:"steps,omitempty" yaml:"steps,omitempty"`
	Note       string   `json:"note,omitempty" yaml:"note,omitempty"`
}

// MarketStackStepSpec 描述 DAG 中的单个组件部署步骤（helm / kustomize / manifest）。
type MarketStackStepSpec struct {
	ID                string                         `json:"id" yaml:"id"`
	Type              string                         `json:"type" yaml:"type"` // helm | kustomize | manifest
	DependsOn         []string                       `json:"depends_on,omitempty" yaml:"depends_on,omitempty"`
	EnabledWhen       string                         `json:"enabled_when,omitempty" yaml:"enabled_when,omitempty"`
	ReleaseName       string                         `json:"release_name,omitempty" yaml:"release_name,omitempty"`
	ChartPath         string                         `json:"chart_path,omitempty" yaml:"chart_path,omitempty"`
	Path              string                         `json:"path,omitempty" yaml:"path,omitempty"`
	Namespace         string                         `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	CreateNamespace   bool                           `json:"create_namespace,omitempty" yaml:"create_namespace,omitempty"`
	UpgradeCRDs       bool                           `json:"upgrade_crds,omitempty" yaml:"upgrade_crds,omitempty"`
	Timeout           string                         `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	ValueBindings     map[string]string              `json:"value_bindings,omitempty" yaml:"value_bindings,omitempty"`
	ConditionalValues []MarketStackConditionalValues `json:"conditional_values,omitempty" yaml:"conditional_values,omitempty"`
	TemplateVars      map[string]string              `json:"template_vars,omitempty" yaml:"template_vars,omitempty"`
	Wait              *MarketStackWaitSpec           `json:"wait,omitempty" yaml:"wait,omitempty"`
}

// MarketStackConditionalValues 描述按条件表达式注入的 Helm dotted values 覆写。
type MarketStackConditionalValues struct {
	When string                 `json:"when" yaml:"when"`
	Set  map[string]interface{} `json:"set" yaml:"set"`
}

// MarketStackWaitSpec 描述步骤执行后的就绪等待门控。
type MarketStackWaitSpec struct {
	Timeout    string                     `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	Conditions []MarketStackWaitCondition `json:"conditions,omitempty" yaml:"conditions,omitempty"`
}

// MarketStackWaitCondition 描述单个 K8s 资源、Pod 集合或 CRD 就绪条件。
type MarketStackWaitCondition struct {
	APIVersion    string   `json:"apiVersion,omitempty" yaml:"apiVersion,omitempty"`
	Kind          string   `json:"kind" yaml:"kind"`
	Name          string   `json:"name,omitempty" yaml:"name,omitempty"`
	Names         []string `json:"names,omitempty" yaml:"names,omitempty"`
	LabelSelector string   `json:"label_selector,omitempty" yaml:"label_selector,omitempty"`
	AllPods       bool     `json:"all_pods,omitempty" yaml:"all_pods,omitempty"`
	Status        string   `json:"status,omitempty" yaml:"status,omitempty"`
	Condition     string   `json:"condition,omitempty" yaml:"condition,omitempty"`
}

// MarketStackAppliedObject 记录 kustomize/manifest 步骤实际下发的资源标识，供展示与回滚清理使用。
type MarketStackAppliedObject struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace,omitempty"`
	Name       string `json:"name"`
	UID        string `json:"uid,omitempty"`
}

// MarketStackStepRunView 为单个 stack 步骤运行状态的对外 DTO（所有切片保证非 nil）。
type MarketStackStepRunView struct {
	ID              string                     `json:"id"`
	InstanceID      string                     `json:"instance_id"`
	TaskID          string                     `json:"task_id,omitempty"`
	StepID          string                     `json:"step_id"`
	StepOrder       int                        `json:"step_order"`
	StepType        string                     `json:"step_type"`
	TargetNamespace string                     `json:"target_namespace"`
	ReleaseName     string                     `json:"release_name,omitempty"`
	Revision        int                        `json:"revision,omitempty"`
	Status          string                     `json:"status"`
	AppliedObjects  []MarketStackAppliedObject `json:"applied_objects"`
	LogText         string                     `json:"log_text,omitempty"`
	ErrorText       string                     `json:"error_text,omitempty"`
	StartedAt       string                     `json:"started_at,omitempty"`
	FinishedAt      string                     `json:"finished_at,omitempty"`
	CreatedAt       string                     `json:"created_at"`
	UpdatedAt       string                     `json:"updated_at"`
}

// MarketStackInstanceView 为 stack 部署实例详情的对外 DTO（所有切片与 secret 参数脱敏保证安全）。
type MarketStackInstanceView struct {
	ID             string                   `json:"id"`
	Cluster        string                   `json:"cluster"`
	Namespace      string                   `json:"namespace"`
	InstanceName   string                   `json:"instance_name"`
	AppID          string                   `json:"app_id"`
	AppSlug        string                   `json:"app_slug,omitempty"`
	DisplayName    string                   `json:"display_name,omitempty"`
	ChartVersionID string                   `json:"chart_version_id"`
	ChartVersion   string                   `json:"chart_version"`
	Params         map[string]interface{}   `json:"params"`
	Status         string                   `json:"status"`
	CurrentStep    string                   `json:"current_step,omitempty"`
	LastTaskID     string                   `json:"last_task_id,omitempty"`
	LastError      string                   `json:"last_error,omitempty"`
	CreatedBy      string                   `json:"created_by"`
	CreatedAt      string                   `json:"created_at"`
	UpdatedAt      string                   `json:"updated_at"`
	Steps          []MarketStackStepRunView `json:"steps"`
}

// MarketStackPreviewRequest 为 stack Dry-Run 预览请求。
type MarketStackPreviewRequest struct {
	Cluster         string                 `json:"cluster"`
	Namespace       string                 `json:"namespace"`
	InstanceName    string                 `json:"instance_name"`
	AppID           string                 `json:"app_id,omitempty"`
	ChartVersionID  string                 `json:"chart_version_id"`
	Params          map[string]interface{} `json:"params"`
	ValuesOverrides map[string]string      `json:"values_overrides,omitempty"`
	ImageOverrides  map[string]string      `json:"image_overrides,omitempty"`
}

// MarketStackStepPreview 为预览响应中单个步骤的渲染摘要（所有切片保证非 nil）。
type MarketStackStepPreview struct {
	StepID                string                `json:"step_id"`
	StepOrder             int                   `json:"step_order"`
	StepType              string                `json:"step_type"`
	Enabled               bool                  `json:"enabled"`
	DependsOn             []string              `json:"depends_on"`
	TargetNamespace       string                `json:"target_namespace"`
	ReleaseName           string                `json:"release_name,omitempty"`
	ChartPath             string                `json:"chart_path,omitempty"`
	Path                  string                `json:"path,omitempty"`
	EffectiveValuesYAML   string                `json:"effective_values_yaml,omitempty"`
	RenderedManifest      string                `json:"rendered_manifest,omitempty"`
	ManifestDiff          string                `json:"manifest_diff,omitempty"`
	ResolvedImages        []MarketResolvedImage `json:"resolved_images"`
	RequiredRBACResources []string              `json:"required_rbac_resources"`
	Warnings              []string              `json:"warnings"`
}

// MarketStackPreviewResponse 为 stack Dry-Run 预览响应（所有切片保证非 nil）。
type MarketStackPreviewResponse struct {
	Blocked               bool                       `json:"blocked"`
	PreflightChecks       []MarketPreflightCheck     `json:"preflight_checks"`
	Conflicts             []MarketStackConflictMatch `json:"conflicts"`
	EnvHints              *MarketClusterEnvHints     `json:"env_hints,omitempty"`
	Steps                 []MarketStackStepPreview   `json:"steps"`
	Warnings              []string                   `json:"warnings"`
	RequiredRBACResources []string                   `json:"required_rbac_resources"`
	ResolvedImages        []MarketResolvedImage      `json:"resolved_images"`
}

// MarketStackConflictCleanupRequest 为 Stack 部署前引导式冲突 Release 清理请求。
type MarketStackConflictCleanupRequest struct {
	AppID          string   `json:"app_id,omitempty"`
	ChartVersionID string   `json:"chart_version_id,omitempty"`
	Cluster        string   `json:"cluster,omitempty"`
	Namespace      string   `json:"namespace"`
	ReleaseNames   []string `json:"release_names,omitempty"`
	Confirm        bool     `json:"confirm"`
}

// MarketStackConflictCleanupResult 为引导式冲突清理执行结果（所有切片保证非 nil）。
type MarketStackConflictCleanupResult struct {
	Cleaned []string `json:"cleaned"`
	Deleted []string `json:"deleted"`
	Skipped []string `json:"skipped"`
	Message string   `json:"message,omitempty"`
}

// EnsureNonNilSlices 确保 MarketStackConflictCleanupResult 的所有切片字段非 nil。
func (r *MarketStackConflictCleanupResult) EnsureNonNilSlices() {
	if r == nil {
		return
	}
	r.Cleaned = nonNilStrings(r.Cleaned)
	r.Deleted = nonNilStrings(r.Deleted)
	r.Skipped = nonNilStrings(r.Skipped)
}

// MarketStackDeployRequest 为 stack 安装或升级执行请求。
type MarketStackDeployRequest struct {
	Cluster         string                 `json:"cluster"`
	Namespace       string                 `json:"namespace"`
	InstanceName    string                 `json:"instance_name"`
	AppID           string                 `json:"app_id,omitempty"`
	ChartVersionID  string                 `json:"chart_version_id"`
	Params          map[string]interface{} `json:"params"`
	ValuesOverrides map[string]string      `json:"values_overrides,omitempty"`
	ImageOverrides  map[string]string      `json:"image_overrides,omitempty"`
	IgnoreWarnings  bool                   `json:"ignore_warnings,omitempty"`
}

// MarketStackRetryRequest 为 stack 从失败或指定步骤继续重试请求。
type MarketStackRetryRequest struct {
	FromStepID      string                 `json:"from_step_id,omitempty"`
	Params          map[string]interface{} `json:"params,omitempty"`
	ValuesOverrides map[string]string      `json:"values_overrides,omitempty"`
	ImageOverrides  map[string]string      `json:"image_overrides,omitempty"`
}

// EnsureNonNilSlices 初始化 MarketStackSpec 内所有切片为非 nil，避免 JSON 序列化输出 null。
func (s *MarketStackSpec) EnsureNonNilSlices() {
	if s == nil {
		return
	}
	if s.Parameters == nil {
		s.Parameters = []MarketStackParamSpec{}
	}
	if s.Steps == nil {
		s.Steps = []MarketStackStepSpec{}
	}
	for i := range s.Steps {
		if s.Steps[i].DependsOn == nil {
			s.Steps[i].DependsOn = []string{}
		}
		if s.Steps[i].Wait != nil && s.Steps[i].Wait.Conditions == nil {
			s.Steps[i].Wait.Conditions = []MarketStackWaitCondition{}
		}
	}
	if s.Preflight != nil {
		s.Preflight.RequiredStorageClasses = nonNilStrings(s.Preflight.RequiredStorageClasses)
		s.Preflight.RequiredNodeLabels = nonNilStrings(s.Preflight.RequiredNodeLabels)
		if s.Preflight.Conflicts == nil {
			s.Preflight.Conflicts = []MarketStackConflictSpec{}
		}
		for i := range s.Preflight.Conflicts {
			s.Preflight.Conflicts[i].ReleaseNames = nonNilStrings(s.Preflight.Conflicts[i].ReleaseNames)
		}
	}
	if s.Images != nil {
		s.Images.SourceRegistries = nonNilStrings(s.Images.SourceRegistries)
		if s.Images.Archives == nil {
			s.Images.Archives = []MarketStackImageArchiveSpec{}
		}
		for i := range s.Images.Archives {
			s.Images.Archives[i].Steps = nonNilStrings(s.Images.Archives[i].Steps)
		}
	}
}

// EnsureNonNilSlices 确保 MarketStackStepRunView 的切片字段非 nil。
func (v *MarketStackStepRunView) EnsureNonNilSlices() {
	if v == nil {
		return
	}
	if v.AppliedObjects == nil {
		v.AppliedObjects = []MarketStackAppliedObject{}
	}
}

// EnsureNonNilSlices 确保 MarketStackInstanceView 的切片和 Params 映射非 nil。
func (v *MarketStackInstanceView) EnsureNonNilSlices() {
	if v == nil {
		return
	}
	if v.Params == nil {
		v.Params = map[string]interface{}{}
	}
	if v.Steps == nil {
		v.Steps = []MarketStackStepRunView{}
	}
	for i := range v.Steps {
		v.Steps[i].EnsureNonNilSlices()
	}
}

// EnsureNonNilSlices 确保 MarketStackStepPreview 的所有切片字段非 nil。
func (v *MarketStackStepPreview) EnsureNonNilSlices() {
	if v == nil {
		return
	}
	v.DependsOn = nonNilStrings(v.DependsOn)
	v.RequiredRBACResources = nonNilStrings(v.RequiredRBACResources)
	v.Warnings = nonNilStrings(v.Warnings)
	if v.ResolvedImages == nil {
		v.ResolvedImages = []MarketResolvedImage{}
	}
}

// EnsureNonNilSlices 确保 MarketStackPreviewResponse 的所有切片字段非 nil。
func (v *MarketStackPreviewResponse) EnsureNonNilSlices() {
	if v == nil {
		return
	}
	if v.PreflightChecks == nil {
		v.PreflightChecks = []MarketPreflightCheck{}
	}
	if v.Conflicts == nil {
		v.Conflicts = []MarketStackConflictMatch{}
	}
	for i := range v.Conflicts {
		v.Conflicts[i].ReleaseNames = nonNilStrings(v.Conflicts[i].ReleaseNames)
		v.Conflicts[i].ExistingReleases = nonNilStrings(v.Conflicts[i].ExistingReleases)
	}
	if v.Steps == nil {
		v.Steps = []MarketStackStepPreview{}
	}
	for i := range v.Steps {
		v.Steps[i].EnsureNonNilSlices()
	}
	v.Warnings = nonNilStrings(v.Warnings)
	v.RequiredRBACResources = nonNilStrings(v.RequiredRBACResources)
	if v.ResolvedImages == nil {
		v.ResolvedImages = []MarketResolvedImage{}
	}
}

// RedactStackParams 返回一份新参数映射副本，将 spec 中声明为 type: secret 的非空参数值替换为脱敏占位符，
// 防止凭据随实例视图或日志泄露。
func RedactStackParams(spec *MarketStackSpec, params map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(params))
	secretKeys := make(map[string]struct{})
	if spec != nil {
		for _, p := range spec.Parameters {
			if strings.EqualFold(strings.TrimSpace(p.Type), "secret") {
				if name := strings.TrimSpace(p.Name); name != "" {
					secretKeys[name] = struct{}{}
				}
			}
		}
	}
	for k, v := range params {
		if _, isSecret := secretKeys[k]; isSecret {
			if v != nil && strings.TrimSpace(fmt.Sprint(v)) != "" {
				out[k] = RedactedSecretPlaceholder
			} else {
				out[k] = ""
			}
			continue
		}
		out[k] = v
	}
	return out
}
