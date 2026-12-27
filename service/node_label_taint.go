package service

import (
	"context"
	"fmt"
	"strings"

	"github.com/wonderivan/logger"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"
)

// NodeValidationError 表示节点标签或污点参数不合法或触碰了受保护的系统只读项（映射为 HTTP 400）。
type NodeValidationError struct {
	Message string
}

func (e *NodeValidationError) Error() string {
	return e.Message
}

// NodeTaintInput 前端/调用方提交的单个污点输入
type NodeTaintInput struct {
	Key    string `json:"key"`
	Value  string `json:"value"`
	Effect string `json:"effect"`
}

// RemoveNodeTaintResult 删除节点污点返回结果
type RemoveNodeTaintResult struct {
	Removed   int            `json:"removed"`
	Original  int            `json:"original"`
	Remaining int            `json:"remaining"`
	Taints    []corev1.Taint `json:"taints"`
}

// IsProtectedSystemLabelKey 判断节点标签键是否属于受保护的系统只读标签。
// 规则：
// - kubernetes.io/role 与 node-role.kubernetes.io/* 允许用户增删改（返回 false）；
// - 其余包含 "/" 且域名部分等于或以 .kubernetes.io / .k8s.io 结尾的标签一律视为系统只读标签（返回 true）。
func IsProtectedSystemLabelKey(key string) bool {
	key = strings.TrimSpace(key)
	if key == "kubernetes.io/role" || strings.HasPrefix(key, "node-role.kubernetes.io/") {
		return false
	}
	slashIdx := strings.IndexByte(key, '/')
	if slashIdx <= 0 {
		return false
	}
	domain := key[:slashIdx]
	return domain == "kubernetes.io" ||
		strings.HasSuffix(domain, ".kubernetes.io") ||
		domain == "k8s.io" ||
		strings.HasSuffix(domain, ".k8s.io")
}

// IsProtectedTaintKey 判断污点键是否属于系统或节点退役受保护污点（普通污点管理中只读，不可在此增删改）。
func IsProtectedTaintKey(key string) bool {
	key = strings.TrimSpace(key)
	return key == RetireTaintKey ||
		key == "node.kubernetes.io" ||
		strings.HasPrefix(key, "node.kubernetes.io/") ||
		strings.HasPrefix(key, "node.cloudprovider.kubernetes.io/")
}

// ValidateUserNodeLabels 使用 K8s 标准规则校验用户提交的节点标签键值。
func ValidateUserNodeLabels(labels map[string]string) error {
	for rawK, rawV := range labels {
		k := strings.TrimSpace(rawK)
		if k == "" {
			continue
		}
		v := strings.TrimSpace(rawV)
		if errs := validation.IsQualifiedName(k); len(errs) > 0 {
			return &NodeValidationError{
				Message: fmt.Sprintf("标签键 %q 格式不合法: %s", k, strings.Join(errs, "; ")),
			}
		}
		if errs := validation.IsValidLabelValue(v); len(errs) > 0 {
			return &NodeValidationError{
				Message: fmt.Sprintf("标签 %q 的值 %q 格式不合法: %s", k, v, strings.Join(errs, "; ")),
			}
		}
	}
	return nil
}

// ValidateUserNodeTaints 使用 K8s 标准规则校验用户提交的污点列表（含 Effect 枚举与 key+effect 唯一性）。
func ValidateUserNodeTaints(inputs []NodeTaintInput) ([]corev1.Taint, error) {
	result := make([]corev1.Taint, 0, len(inputs))
	seen := make(map[string]bool, len(inputs))

	for _, raw := range inputs {
		key := strings.TrimSpace(raw.Key)
		if key == "" {
			continue
		}
		value := strings.TrimSpace(raw.Value)
		effect := strings.TrimSpace(raw.Effect)

		if errs := validation.IsQualifiedName(key); len(errs) > 0 {
			return nil, &NodeValidationError{
				Message: fmt.Sprintf("污点键 %q 格式不合法: %s", key, strings.Join(errs, "; ")),
			}
		}
		if value != "" {
			if errs := validation.IsValidLabelValue(value); len(errs) > 0 {
				return nil, &NodeValidationError{
					Message: fmt.Sprintf("污点 %q 的值 %q 格式不合法: %s", key, value, strings.Join(errs, "; ")),
				}
			}
		}

		switch corev1.TaintEffect(effect) {
		case corev1.TaintEffectNoSchedule, corev1.TaintEffectPreferNoSchedule, corev1.TaintEffectNoExecute:
		default:
			return nil, &NodeValidationError{
				Message: fmt.Sprintf("污点 %q 的 effect %q 不合法，仅支持 NoSchedule/PreferNoSchedule/NoExecute", key, raw.Effect),
			}
		}

		uniqKey := key + ":" + effect
		if seen[uniqKey] {
			return nil, &NodeValidationError{
				Message: fmt.Sprintf("存在重复的污点键与效果组合: %s:%s", key, raw.Effect),
			}
		}
		seen[uniqKey] = true

		result = append(result, corev1.Taint{
			Key:    key,
			Value:  value,
			Effect: corev1.TaintEffect(effect),
		})
	}
	return result, nil
}

// UpdateNodeLabels 校验并并发安全地更新节点标签：
// 自动保留节点现有的受保护系统标签（kubernetes.io/*, k8s.io/* 等，不含 node-role.kubernetes.io/*），
// 拒绝篡改或伪造受保护系统标签，并用提交的自定义标签 + 角色标签全集更新。
func UpdateNodeLabels(client kubernetes.Interface, nodeName string, submitted map[string]string) (map[string]string, error) {
	nodeName = strings.TrimSpace(nodeName)
	if nodeName == "" {
		return nil, &NodeValidationError{Message: "node_name 不能为空"}
	}

	userLabels := make(map[string]string, len(submitted))
	submittedProtected := make(map[string]string)
	for rawK, rawV := range submitted {
		k := strings.TrimSpace(rawK)
		if k == "" {
			continue
		}
		v := strings.TrimSpace(rawV)
		if IsProtectedSystemLabelKey(k) {
			submittedProtected[k] = v
		} else {
			userLabels[k] = v
		}
	}

	if err := ValidateUserNodeLabels(userLabels); err != nil {
		return nil, err
	}

	ctx := context.TODO()
	var updatedLabels map[string]string
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		node, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil {
			return err
		}

		for k, v := range submittedProtected {
			existingVal, exists := node.Labels[k]
			if !exists {
				return &NodeValidationError{
					Message: fmt.Sprintf("禁止新增系统保留前缀标签 %q", k),
				}
			}
			if existingVal != v {
				return &NodeValidationError{
					Message: fmt.Sprintf("系统内置标签 %q 为只读，禁止修改", k),
				}
			}
		}

		merged := make(map[string]string, len(node.Labels)+len(userLabels))
		for k, v := range node.Labels {
			if IsProtectedSystemLabelKey(k) {
				merged[k] = v
			}
		}
		for k, v := range userLabels {
			merged[k] = v
		}

		node.Labels = merged
		updated, err := client.CoreV1().Nodes().Update(ctx, node, metav1.UpdateOptions{})
		if err != nil {
			return err
		}
		updatedLabels = updated.Labels
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updatedLabels, nil
}

// UpdateNodeTaints 校验并并发安全地更新节点污点：
// 自动保留节点现有的受保护污点（kubea.io/retired, node.kubernetes.io/* 等），
// 拒绝篡改或伪造受保护污点，并用提交的用户自定义污点全集替换非受保护污点。
func UpdateNodeTaints(client kubernetes.Interface, nodeName string, submitted []NodeTaintInput) ([]corev1.Taint, error) {
	nodeName = strings.TrimSpace(nodeName)
	if nodeName == "" {
		return nil, &NodeValidationError{Message: "node_name 不能为空"}
	}

	var userInputs []NodeTaintInput
	var submittedProtected []NodeTaintInput
	for _, raw := range submitted {
		key := strings.TrimSpace(raw.Key)
		if key == "" {
			continue
		}
		item := NodeTaintInput{
			Key:    key,
			Value:  strings.TrimSpace(raw.Value),
			Effect: strings.TrimSpace(raw.Effect),
		}
		if IsProtectedTaintKey(key) {
			submittedProtected = append(submittedProtected, item)
		} else {
			userInputs = append(userInputs, item)
		}
	}

	userTaints, err := ValidateUserNodeTaints(userInputs)
	if err != nil {
		return nil, err
	}

	ctx := context.TODO()
	var finalTaints []corev1.Taint
	err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
		node, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil {
			return err
		}

		var protectedExisting []corev1.Taint
		for _, t := range node.Spec.Taints {
			if IsProtectedTaintKey(t.Key) {
				protectedExisting = append(protectedExisting, t)
			}
		}

		for _, sp := range submittedProtected {
			matched := false
			for _, pe := range protectedExisting {
				if pe.Key == sp.Key && string(pe.Effect) == sp.Effect && pe.Value == sp.Value {
					matched = true
					break
				}
			}
			if !matched {
				return &NodeValidationError{
					Message: fmt.Sprintf("系统/退役受保护污点 %q 为只读，禁止在此修改", sp.Key),
				}
			}
		}

		merged := make([]corev1.Taint, 0, len(protectedExisting)+len(userTaints))
		merged = append(merged, protectedExisting...)
		merged = append(merged, userTaints...)

		node.Spec.Taints = merged
		if _, err := client.CoreV1().Nodes().Update(ctx, node, metav1.UpdateOptions{}); err != nil {
			return err
		}
		finalTaints = merged
		return nil
	})
	if err != nil {
		return nil, err
	}
	return finalTaints, nil
}

// GetNodeTaints 获取指定节点的污点列表。
func GetNodeTaints(client kubernetes.Interface, nodeName string) ([]corev1.Taint, error) {
	nodeName = strings.TrimSpace(nodeName)
	if nodeName == "" {
		return nil, &NodeValidationError{Message: "node_name 不能为空"}
	}
	node, err := client.CoreV1().Nodes().Get(context.TODO(), nodeName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	return node.Spec.Taints, nil
}

// RemoveNodeTaint 并发安全地按 key（及可选 effect）删除节点污点；
// 若 taintKey 为空则清空全部非受保护污点（保留受保护污点）；若显式指定受保护污点则返回 NodeValidationError。
func RemoveNodeTaint(client kubernetes.Interface, nodeName, taintKey, effect string) (*RemoveNodeTaintResult, error) {
	nodeName = strings.TrimSpace(nodeName)
	taintKey = strings.TrimSpace(taintKey)
	effect = strings.TrimSpace(effect)
	if nodeName == "" {
		return nil, &NodeValidationError{Message: "node_name 不能为空"}
	}
	if taintKey != "" && IsProtectedTaintKey(taintKey) {
		return nil, &NodeValidationError{
			Message: fmt.Sprintf("受保护污点 %q 禁止直接移除", taintKey),
		}
	}

	ctx := context.TODO()
	var result *RemoveNodeTaintResult
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		node, err := client.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
		if err != nil {
			return err
		}

		originalTaints := len(node.Spec.Taints)
		newTaints := make([]corev1.Taint, 0, len(node.Spec.Taints))
		removedCount := 0

		if taintKey == "" {
			for _, taint := range node.Spec.Taints {
				if IsProtectedTaintKey(taint.Key) {
					newTaints = append(newTaints, taint)
				} else {
					removedCount++
				}
			}
			logger.Info(fmt.Sprintf("删除节点 %s 的所有非受保护污点，共 %d 个", nodeName, removedCount))
		} else {
			for _, taint := range node.Spec.Taints {
				shouldRemove := false
				if taint.Key == taintKey {
					if effect != "" {
						if string(taint.Effect) == effect {
							shouldRemove = true
						}
					} else {
						shouldRemove = true
					}
				}
				if shouldRemove {
					removedCount++
					logger.Info(fmt.Sprintf("删除污点: Key=%s, Effect=%s, Value=%s", taint.Key, taint.Effect, taint.Value))
				} else {
					newTaints = append(newTaints, taint)
				}
			}
		}

		if removedCount > 0 {
			node.Spec.Taints = newTaints
			if _, err := client.CoreV1().Nodes().Update(ctx, node, metav1.UpdateOptions{}); err != nil {
				return err
			}
		}

		result = &RemoveNodeTaintResult{
			Removed:   removedCount,
			Original:  originalTaints,
			Remaining: len(newTaints),
			Taints:    newTaints,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
