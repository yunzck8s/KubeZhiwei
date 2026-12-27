package service

import (
	"reflect"
	"regexp"
	"strings"
)

const auditRedactedPlaceholder = "***REDACTED***"

var (
	auditPEMPrivateKeyRe = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	auditAuthHeaderRe    = regexp.MustCompile(`(?i)(authorization\s*[:=]\s*(?:bearer|basic)\s+)(?:'[^']*'|"[^"]*"|[^\s,;'"&]+)`)
	auditFromLiteralRe   = regexp.MustCompile(`(?i)(--from-literal(?:=|\s+))([A-Za-z0-9_.-]+)=(?:'[^']*'|"[^"]*"|[^\s;|&]+)`)
	auditCLISecretFlagRe = regexp.MustCompile(`(?i)(--(?:password|passwd|api[-_]?key|secret[-_]?key|access[-_]?token|refresh[-_]?token|token)(?:=|\s+))(?:'[^']*'|"[^"]*"|[^\s;|&]+)`)
	auditSSHPassFlagRe   = regexp.MustCompile(`(?i)(\bsshpass\b[^\n;|&]*?\s-p\s*)(?:'[^']*'|"[^"]*"|[^\s;|&]+)`)
	auditMySQLPassFlagRe = regexp.MustCompile(`(?i)(\b(?:mysql|mysqldump|mysqladmin)\b[^\n;|&]*?\s-p=?)(?:'[^']*'|"[^"]*"|[^\s;|&]+)`)
	auditURLUserinfoRe   = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^:/@\s'"]+:)([^@\s/'"]+)(@)`)
	auditURLQueryRe      = regexp.MustCompile(`(?i)([?&](?:password|passwd|pwd|secret|token|access_token|refresh_token|api_key|apikey|secret_key|access_key_id|secret_access_key|key|sig|signature|credential)=)([^&\s'"]+)`)
	auditKVCredentialRe  = regexp.MustCompile(`(?i)(^|[\s,{;"'\[])(["']?(?:aws_secret_access_key|aws_access_key_id|secret_access_key|access_key_id|password|passwd|secret_key|api_key|access_token|refresh_token|private_key|minio_root_password|kubea_admin_pwd|kubea_secret_key|client-key-data|client-certificate-data|client_key_data|client_certificate_data|token)["']?\s*[:=]\s*)(?:'[^']*'|"[^"]*"|[^\s,;}"'\]]+)`)
	auditShadowHashRe    = regexp.MustCompile(`\$(?:1|5|6|y)\$(?:[^\s:,'"$]+\$)+[A-Za-z0-9./+=_-]{8,}`)
)

// SanitizeAuditText 对审计文本中的凭据（INI/ENV/KV、kubeconfig 密钥/Token、/etc/shadow 哈希、CLI 敏感参数、Authorization 头与 URL 凭据）执行脱敏。
func SanitizeAuditText(raw string) string {
	if raw == "" {
		return ""
	}
	out := raw
	out = auditPEMPrivateKeyRe.ReplaceAllString(out, auditRedactedPlaceholder)
	out = auditAuthHeaderRe.ReplaceAllString(out, "${1}"+auditRedactedPlaceholder)
	out = auditFromLiteralRe.ReplaceAllString(out, "${1}${2}="+auditRedactedPlaceholder)
	out = auditCLISecretFlagRe.ReplaceAllString(out, "${1}"+auditRedactedPlaceholder)
	out = auditSSHPassFlagRe.ReplaceAllString(out, "${1}"+auditRedactedPlaceholder)
	out = auditMySQLPassFlagRe.ReplaceAllString(out, "${1}"+auditRedactedPlaceholder)
	out = auditURLUserinfoRe.ReplaceAllString(out, "${1}"+auditRedactedPlaceholder+"${3}")
	out = auditURLQueryRe.ReplaceAllString(out, "${1}"+auditRedactedPlaceholder)
	out = auditKVCredentialRe.ReplaceAllString(out, "${1}${2}"+auditRedactedPlaceholder)
	out = auditShadowHashRe.ReplaceAllString(out, auditRedactedPlaceholder)
	return out
}

func isSuspiciousAuditKey(key string) bool {
	norm := strings.ToLower(strings.TrimSpace(key))
	if norm == "" {
		return false
	}
	norm = strings.ReplaceAll(norm, "-", "_")
	switch norm {
	case "password", "passwd", "pwd",
		"secret", "secret_key", "secret_access_key",
		"token", "access_token", "refresh_token", "auth_token", "id_token",
		"api_key", "apikey",
		"access_key", "access_key_id",
		"aws_secret_access_key", "aws_access_key_id",
		"private_key", "credential", "credentials",
		"client_key_data", "client_certificate_data",
		"authorization", "bearer",
		"minio_root_password", "kubea_admin_pwd", "kubea_secret_key",
		"values", "stringdata", "data":
		return true
	}
	for _, suffix := range []string{
		"_password", "_passwd", "_pwd",
		"_secret", "_secret_key",
		"_token",
		"_api_key", "_apikey",
		"_private_key", "_access_key",
		"_credential", "_credentials",
	} {
		if strings.HasSuffix(norm, suffix) {
			return true
		}
	}
	return false
}

// SanitizeAuditInput 递归清洗审计结构化输入（脱敏敏感键及嵌套字符串中的凭据，不修改入参底层对象）。
func SanitizeAuditInput(v any) any {
	if v == nil {
		return nil
	}
	switch val := v.(type) {
	case string:
		return SanitizeAuditText(val)
	case []byte:
		return SanitizeAuditText(string(val))
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSuspiciousAuditKey(k) {
				out[k] = auditRedactedPlaceholder
				continue
			}
			out[k] = SanitizeAuditInput(item)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(val))
		for k, item := range val {
			if isSuspiciousAuditKey(k) {
				out[k] = auditRedactedPlaceholder
				continue
			}
			out[k] = SanitizeAuditText(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = SanitizeAuditInput(item)
		}
		return out
	case []string:
		out := make([]string, len(val))
		for i, item := range val {
			out[i] = SanitizeAuditText(item)
		}
		return out
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return val
	default:
		return sanitizeAuditReflect(reflect.ValueOf(v))
	}
}

func sanitizeAuditReflect(rv reflect.Value) any {
	if !rv.IsValid() {
		return nil
	}
	for rv.Kind() == reflect.Ptr || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.String:
		return SanitizeAuditText(rv.String())
	case reflect.Map:
		if rv.IsNil() {
			return nil
		}
		out := make(map[string]any, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			k := iter.Key().String()
			if isSuspiciousAuditKey(k) {
				out[k] = auditRedactedPlaceholder
				continue
			}
			out[k] = SanitizeAuditInput(iter.Value().Interface())
		}
		return out
	case reflect.Slice, reflect.Array:
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return nil
		}
		out := make([]any, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			out[i] = SanitizeAuditInput(rv.Index(i).Interface())
		}
		return out
	case reflect.Struct:
		rt := rv.Type()
		out := make(map[string]any, rt.NumField())
		for i := 0; i < rt.NumField(); i++ {
			f := rt.Field(i)
			if !f.IsExported() {
				continue
			}
			name := f.Name
			if tag := f.Tag.Get("json"); tag != "" {
				parts := strings.Split(tag, ",")
				if parts[0] == "-" {
					continue
				}
				if parts[0] != "" {
					name = parts[0]
				}
			}
			if isSuspiciousAuditKey(name) {
				out[name] = auditRedactedPlaceholder
				continue
			}
			out[name] = SanitizeAuditInput(rv.Field(i).Interface())
		}
		return out
	default:
		return rv.Interface()
	}
}
