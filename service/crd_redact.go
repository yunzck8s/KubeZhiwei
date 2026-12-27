package service

import (
	"strings"

	syaml "sigs.k8s.io/yaml"
)

const (
	// RedactedSecretPlaceholder CR 凭据脱敏统一占位符
	RedactedSecretPlaceholder = "***REDACTED***"
	lastAppliedAnnotationKey  = "kubectl.kubernetes.io/last-applied-configuration"
)

// sensitiveCRKeys 精确匹配常见凭据字段名（归一化：去连字符/下划线并转小写）；
// 故意排除裸 "key"，避免误伤 K8s secretKeyRef/configMapKeyRef 中的引用键名。
var sensitiveCRKeys = map[string]bool{
	"password":         true,
	"passwd":           true,
	"secret":           true,
	"apisecret":        true,
	"secretkey":        true,
	"accesskey":        true,
	"accesskeyid":      true,
	"secretaccesskey":  true,
	"privatekey":       true,
	"sshprivatekey":    true,
	"token":            true,
	"bearertoken":      true,
	"accesstoken":      true,
	"refreshtoken":     true,
	"bottoken":         true,
	"authtoken":        true,
	"idtoken":          true,
	"apitoken":         true,
	"secrettoken":      true,
	"sessiontoken":     true,
	"apikey":           true,
	"keyauth":          true,
	"basicauth":        true,
	"jwtauth":          true,
	"webhook":          true,
	"webhookurl":       true,
	"webhooksecret":    true,
	"clientsecret":     true,
	"corpsecret":       true,
	"appsecret":        true,
	"sharedsecret":     true,
	"hmacsecret":       true,
	"jwtsecret":        true,
	"signingkey":       true,
	"encryptionkey":    true,
	"masterkey":        true,
	"servicekey":       true,
	"credentials":      true,
	"passphrase":       true,
	"authorization":    true,
	"kubeconfig":       true,
	"cakey":            true,
	"tlskey":           true,
	"connectionstring": true,
	"dsn":              true,
}

var authKeyParentScopes = map[string]bool{
	"keyauth":   true,
	"basicauth": true,
	"jwtauth":   true,
}

var webhookURLParentScopes = map[string]bool{
	"webhookconfig":   true,
	"webhookconfigs":  true,
	"wechatconfig":    true,
	"wechatconfigs":   true,
	"dingtalkconfig":  true,
	"dingtalkconfigs": true,
	"slackconfig":     true,
	"slackconfigs":    true,
}

var annotationSensitiveMarkers = []string{
	"password",
	"passwd",
	"secret",
	"token",
	"apikey",
	"privatekey",
	"webhook",
	"passphrase",
	"authorization",
	"kubeconfig",
	"connectionstring",
}

func normalizeCRKey(k string) string {
	var b strings.Builder
	b.Grow(len(k))
	for i := 0; i < len(k); i++ {
		ch := k[i]
		if ch == '-' || ch == '_' {
			continue
		}
		if ch >= 'A' && ch <= 'Z' {
			ch += 'a' - 'A'
		}
		b.WriteByte(ch)
	}
	return b.String()
}

func isSensitiveAnnotationKey(k string) bool {
	norm := normalizeCRKey(k)
	if sensitiveCRKeys[norm] {
		return true
	}
	for _, marker := range annotationSensitiveMarkers {
		if strings.Contains(norm, marker) {
			return true
		}
	}
	return false
}

func isNonEmptyScalar(v interface{}) bool {
	switch val := v.(type) {
	case nil, map[string]interface{}, []interface{}:
		return false
	case string:
		return strings.TrimSpace(val) != ""
	case []byte:
		return len(val) > 0
	default:
		return true
	}
}

func redactAnnotationsMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return map[string]string{}
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		if k == lastAppliedAnnotationKey {
			continue
		}
		if isSensitiveAnnotationKey(k) && strings.TrimSpace(v) != "" {
			out[k] = RedactedSecretPlaceholder
			continue
		}
		out[k] = v
	}
	return out
}

func redactCRValue(v interface{}, parentNorm string) interface{} {
	switch node := v.(type) {
	case map[string]interface{}:
		for k, child := range node {
			norm := normalizeCRKey(k)
			isSecretField := sensitiveCRKeys[norm] ||
				(norm == "key" && authKeyParentScopes[parentNorm]) ||
				(norm == "url" && webhookURLParentScopes[parentNorm])
			if isSecretField && isNonEmptyScalar(child) {
				node[k] = RedactedSecretPlaceholder
				continue
			}
			node[k] = redactCRValue(child, norm)
		}
		return node
	case []interface{}:
		for i, item := range node {
			node[i] = redactCRValue(item, parentNorm)
		}
		return node
	default:
		return v
	}
}

func redactCRYAMLText(rawYAML string) string {
	if strings.TrimSpace(rawYAML) == "" {
		return rawYAML
	}
	var doc map[string]interface{}
	if err := syaml.Unmarshal([]byte(rawYAML), &doc); err != nil || doc == nil {
		return ""
	}
	if meta, ok := doc["metadata"].(map[string]interface{}); ok {
		delete(meta, "managedFields")
		if ann, ok := meta["annotations"].(map[string]interface{}); ok {
			delete(ann, lastAppliedAnnotationKey)
			for k, v := range ann {
				if isSensitiveAnnotationKey(k) && isNonEmptyScalar(v) {
					ann[k] = RedactedSecretPlaceholder
				}
			}
		}
	}
	for rootKey, sub := range doc {
		if rootKey == "apiVersion" || rootKey == "kind" || rootKey == "metadata" {
			continue
		}
		norm := normalizeCRKey(rootKey)
		if sensitiveCRKeys[norm] && isNonEmptyScalar(sub) {
			doc[rootKey] = RedactedSecretPlaceholder
			continue
		}
		doc[rootKey] = redactCRValue(sub, norm)
	}
	out, err := syaml.Marshal(doc)
	if err != nil {
		return ""
	}
	return string(out)
}

// RedactSensitiveCRDetail 对 CR 实例详情进行敏感凭据脱敏（供只读账号及 AI 自动分诊消费）。
// 剥离 last-applied-configuration 注解并掩码注解及 spec/data/stringData/auth 中的明文密钥，保留结构与引用字段。
func RedactSensitiveCRDetail(detail *CRItemDetail) *CRItemDetail {
	if detail == nil {
		return nil
	}
	copied := *detail
	copied.Annotations = redactAnnotationsMap(detail.Annotations)
	copied.CleanYAML = redactCRYAMLText(detail.CleanYAML)
	copied.RawYAML = redactCRYAMLText(detail.RawYAML)
	return &copied
}

// lookupCachedKind 从内存 CRD 缓存查找标准 CRD 名（如 vmrules.operator.victoriametrics.com）对应的 Kind
func (s *crdService) lookupCachedKind(crdName string) string {
	target := strings.TrimSpace(crdName)
	if target == "" {
		return ""
	}
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	for _, entry := range s.countCache {
		for _, item := range entry.items {
			if strings.EqualFold(item.Name, target) && item.Kind != "" {
				return item.Kind
			}
		}
	}
	return ""
}
