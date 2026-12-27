package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

const (
	maxHooksArchiveFileCount  = 512
	maxHooksArchiveTotalBytes = int64(64) << 20 // 64 MiB
	hooksArchiveCopyBufSize   = 32 * 1024

	// HooksOverwritePolicySkipExisting 默认冲突策略：跳过 Nacos 中已存在的配置
	HooksOverwritePolicySkipExisting = "skip_existing"
	// HooksOverwritePolicyOverwrite 冲突策略：覆盖 Nacos 中已存在的配置
	HooksOverwritePolicyOverwrite = "overwrite"
)

// MarketFlywayHookSpec 描述离线包中发现的 Flyway 数据库迁移 Hook 元数据。
type MarketFlywayHookSpec struct {
	Enabled         bool     `json:"enabled"`
	Dialect         string   `json:"dialect"`
	DefaultDatabase string   `json:"default_database"`
	ToolImageHint   string   `json:"tool_image_hint"`
	SQLCount        int      `json:"sql_count"`
	SQLFiles        []string `json:"sql_files"`
	HasUpgradeInfo  bool     `json:"has_upgrade_info"`
}

// MarketNacosHookSpec 描述离线包中发现的 Nacos 配置导入 Hook 元数据。
type MarketNacosHookSpec struct {
	Enabled          bool     `json:"enabled"`
	DefaultNamespace string   `json:"default_namespace"`
	DefaultGroup     string   `json:"default_group"`
	ConfigFiles      []string `json:"config_files"`
}

// MarketBundleHooksSpec 描述离线包内包含的全部前置初始化 Hook 规格。
type MarketBundleHooksSpec struct {
	Flyway         *MarketFlywayHookSpec `json:"flyway,omitempty"`
	Nacos          *MarketNacosHookSpec  `json:"nacos,omitempty"`
	HooksObjectKey string                `json:"hooks_object_key,omitempty"`
}

// MarketFlywayHookInput 描述部署时传入的 Flyway 迁移目标数据库与工具镜像参数。
// 反序列化支持读取 db_password，但序列化为 JSON 时永不回传密码。
type MarketFlywayHookInput struct {
	Enabled    bool   `json:"enabled"`
	DBHost     string `json:"db_host"`
	DBPort     int    `json:"db_port"`
	DBName     string `json:"db_name"`
	DBUser     string `json:"db_user"`
	DBPassword string `json:"db_password"`
	ToolImage  string `json:"tool_image"`
}

// MarshalJSON 保证 Flyway 输入结构体序列化时永不回传明文密码。
func (in MarketFlywayHookInput) MarshalJSON() ([]byte, error) {
	type sanitized struct {
		Enabled   bool   `json:"enabled"`
		DBHost    string `json:"db_host"`
		DBPort    int    `json:"db_port"`
		DBName    string `json:"db_name"`
		DBUser    string `json:"db_user"`
		ToolImage string `json:"tool_image"`
	}
	return json.Marshal(sanitized{
		Enabled:   in.Enabled,
		DBHost:    in.DBHost,
		DBPort:    in.DBPort,
		DBName:    in.DBName,
		DBUser:    in.DBUser,
		ToolImage: in.ToolImage,
	})
}

// MarketNacosHookInput 描述部署时传入的 Nacos 配置导入与可选 DB 占位替换参数。
// 反序列化支持读取 password 与 db_password，但序列化为 JSON 时永不回传密码。
type MarketNacosHookInput struct {
	Enabled         bool     `json:"enabled"`
	Servers         []string `json:"servers"`
	Namespace       string   `json:"namespace"`
	Group           string   `json:"group"`
	Username        string   `json:"username"`
	Password        string   `json:"password"`
	OverwritePolicy string   `json:"overwrite_policy"`
	DBHost          string   `json:"db_host"`
	DBPort          int      `json:"db_port"`
	DBName          string   `json:"db_name"`
	DBUser          string   `json:"db_user"`
	DBPassword      string   `json:"db_password"`
}

// MarshalJSON 保证 Nacos 输入结构体序列化时永不回传明文密码。
func (in MarketNacosHookInput) MarshalJSON() ([]byte, error) {
	type sanitized struct {
		Enabled         bool     `json:"enabled"`
		Servers         []string `json:"servers"`
		Namespace       string   `json:"namespace"`
		Group           string   `json:"group"`
		Username        string   `json:"username"`
		OverwritePolicy string   `json:"overwrite_policy"`
		DBHost          string   `json:"db_host"`
		DBPort          int      `json:"db_port"`
		DBName          string   `json:"db_name"`
		DBUser          string   `json:"db_user"`
	}
	return json.Marshal(sanitized{
		Enabled:         in.Enabled,
		Servers:         nonNilStrings(in.Servers),
		Namespace:       in.Namespace,
		Group:           in.Group,
		Username:        in.Username,
		OverwritePolicy: in.OverwritePolicy,
		DBHost:          in.DBHost,
		DBPort:          in.DBPort,
		DBName:          in.DBName,
		DBUser:          in.DBUser,
	})
}

// MarketDeployHooksInput 汇总部署请求的声明式前置 Hook 参数。
type MarketDeployHooksInput struct {
	Flyway *MarketFlywayHookInput `json:"flyway,omitempty"`
	Nacos  *MarketNacosHookInput  `json:"nacos,omitempty"`
}

// MarketHooksPreview 返回给前端部署向导的 Hook 预检摘要（无任何密码字段）。
type MarketHooksPreview struct {
	FlywayReady          bool     `json:"flyway_ready"`
	FlywaySQLCount       int      `json:"flyway_sql_count"`
	FlywayWarnings       []string `json:"flyway_warnings"`
	NacosConfigCount     int      `json:"nacos_config_count"`
	NacosTargetNamespace string   `json:"nacos_target_namespace"`
	NacosTargetGroup     string   `json:"nacos_target_group"`
	NacosWarnings        []string `json:"nacos_warnings"`
}

// BuildMarketHooksPreview 根据离线包 Hook 元数据与用户输入构造非空切片的预检摘要。
func BuildMarketHooksPreview(spec *MarketBundleHooksSpec, input *MarketDeployHooksInput) MarketHooksPreview {
	out := MarketHooksPreview{
		FlywayWarnings: make([]string, 0),
		NacosWarnings:  make([]string, 0),
	}
	if spec == nil {
		return out
	}
	if spec.Flyway != nil && spec.Flyway.Enabled {
		out.FlywaySQLCount = spec.Flyway.SQLCount
		enabled := input == nil || input.Flyway == nil || input.Flyway.Enabled
		if enabled && input != nil && input.Flyway != nil {
			f := input.Flyway
			if strings.TrimSpace(f.DBHost) == "" || f.DBPort <= 0 || strings.TrimSpace(f.DBName) == "" || strings.TrimSpace(f.DBUser) == "" {
				out.FlywayWarnings = append(out.FlywayWarnings, "Flyway 数据库迁移已启用，但目标数据库连接信息（host/port/database/user）尚不完整")
			} else {
				out.FlywayReady = true
			}
			if strings.TrimSpace(firstNonEmpty(f.ToolImage, spec.Flyway.ToolImageHint)) == "" {
				out.FlywayReady = false
				out.FlywayWarnings = append(out.FlywayWarnings, "未指定 Flyway 工具镜像且包内未检测到默认工具镜像提示")
			}
		} else if enabled {
			out.FlywayWarnings = append(out.FlywayWarnings, "包内包含 Flyway SQL 迁移脚本，请在部署前填写目标数据库连接信息")
		}
	}
	if spec.Nacos != nil && spec.Nacos.Enabled {
		out.NacosConfigCount = len(spec.Nacos.ConfigFiles)
		out.NacosTargetNamespace = firstNonEmpty(spec.Nacos.DefaultNamespace, "public")
		out.NacosTargetGroup = firstNonEmpty(spec.Nacos.DefaultGroup, "DEFAULT_GROUP")
		if input != nil && input.Nacos != nil {
			if ns := strings.TrimSpace(input.Nacos.Namespace); ns != "" {
				out.NacosTargetNamespace = ns
			}
			if grp := strings.TrimSpace(input.Nacos.Group); grp != "" {
				out.NacosTargetGroup = grp
			}
			if input.Nacos.Enabled && len(spec.Nacos.ConfigFiles) == 0 {
				out.NacosWarnings = append(out.NacosWarnings, "Nacos 配置目录为空，无可导入配置文件")
			}
		}
	}
	return out
}

// DiscoverBundleHooks 扫描离线包解包根目录下的 flyway/ 与 nacos/ 子目录。
// 若两者均不存在则返回 nil。
func DiscoverBundleHooks(rootDir string) *MarketBundleHooksSpec {
	cleanRoot := strings.TrimSpace(rootDir)
	if cleanRoot == "" {
		return nil
	}
	flywaySpec := discoverFlywayHookSpec(cleanRoot)
	nacosSpec := discoverNacosHookSpec(cleanRoot)
	if flywaySpec == nil && nacosSpec == nil {
		return nil
	}
	return &MarketBundleHooksSpec{
		Flyway: flywaySpec,
		Nacos:  nacosSpec,
	}
}

func discoverFlywayHookSpec(rootDir string) *MarketFlywayHookSpec {
	flywayDir := filepath.Join(rootDir, "flyway")
	info, err := os.Lstat(flywayDir)
	if err != nil || !info.IsDir() {
		return nil
	}
	spec := &MarketFlywayHookSpec{
		SQLFiles: make([]string, 0),
	}
	_ = filepath.WalkDir(flywayDir, func(absPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d == nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(flywayDir, absPath)
		if rerr != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		lowerBase := strings.ToLower(path.Base(slashRel))
		switch {
		case lowerBase == "upgradeinfo.json":
			spec.HasUpgradeInfo = true
			if raw, err := os.ReadFile(absPath); err == nil {
				parseFlywayUpgradeInfoHints(raw, spec)
			}
		case lowerBase == "flyway_run.yml" || lowerBase == "flyway_run.yaml":
			if raw, err := os.ReadFile(absPath); err == nil {
				parseFlywayRunHints(raw, spec)
			}
		case strings.HasSuffix(lowerBase, ".sql"):
			spec.SQLFiles = append(spec.SQLFiles, slashRel)
			if spec.Dialect == "" {
				spec.Dialect = inferSQLDialectFromPath(slashRel)
			}
		}
		return nil
	})
	sort.Strings(spec.SQLFiles)
	spec.SQLCount = len(spec.SQLFiles)
	if spec.SQLCount == 0 && !spec.HasUpgradeInfo && spec.ToolImageHint == "" {
		return nil
	}
	spec.Enabled = true
	return spec
}

func parseFlywayUpgradeInfoHints(raw []byte, spec *MarketFlywayHookSpec) {
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return
	}
	if spec.DefaultDatabase == "" {
		spec.DefaultDatabase = firstNonEmptyTrimmed(
			stringValue(m["default_database"]),
			stringValue(m["defaultDatabase"]),
			stringValue(m["db_name"]),
			stringValue(m["dbName"]),
			stringValue(m["database"]),
		)
	}
	if spec.Dialect == "" {
		spec.Dialect = strings.ToLower(firstNonEmptyTrimmed(
			stringValue(m["dialect"]),
			stringValue(m["db_type"]),
			stringValue(m["dbType"]),
		))
	}
	if spec.ToolImageHint == "" {
		spec.ToolImageHint = firstNonEmptyTrimmed(
			stringValue(m["tool_image"]),
			stringValue(m["toolImage"]),
			stringValue(m["image"]),
		)
	}
}

func parseFlywayRunHints(raw []byte, spec *MarketFlywayHookSpec) {
	var doc map[string]interface{}
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc) == 0 {
		return
	}
	if spec.ToolImageHint == "" {
		spec.ToolImageHint = firstNonEmptyTrimmed(
			stringValue(doc["tool_image"]),
			stringValue(doc["toolImage"]),
			stringValue(doc["image"]),
			findImageInContainersMap(doc),
		)
	}
	if spec.DefaultDatabase == "" {
		spec.DefaultDatabase = firstNonEmptyTrimmed(
			stringValue(doc["default_database"]),
			stringValue(doc["defaultDatabase"]),
			stringValue(doc["db_name"]),
			stringValue(doc["dbName"]),
			stringValue(doc["database"]),
			findEnvValueInContainersMap(doc, "DB_NAME", "FLYWAY_SCHEMAS"),
		)
	}
	if spec.Dialect == "" {
		spec.Dialect = strings.ToLower(firstNonEmptyTrimmed(
			stringValue(doc["dialect"]),
			stringValue(doc["db_type"]),
			stringValue(doc["dbType"]),
		))
	}
}

func findImageInContainersMap(doc map[string]interface{}) string {
	for _, c := range extractContainersSlice(doc) {
		if img := stringValue(c["image"]); img != "" {
			return img
		}
	}
	return ""
}

func findEnvValueInContainersMap(doc map[string]interface{}, keys ...string) string {
	for _, c := range extractContainersSlice(doc) {
		envs, ok := c["env"].([]interface{})
		if !ok {
			continue
		}
		for _, item := range envs {
			em, ok := item.(map[string]interface{})
			if !ok {
				continue
			}
			name := strings.TrimSpace(stringValue(em["name"]))
			for _, target := range keys {
				if strings.EqualFold(name, target) {
					if val := strings.TrimSpace(stringValue(em["value"])); val != "" {
						return val
					}
				}
			}
		}
	}
	return ""
}

func extractContainersSlice(doc map[string]interface{}) []map[string]interface{} {
	candidates := make([]interface{}, 0)
	if direct, ok := doc["containers"].([]interface{}); ok {
		candidates = append(candidates, direct...)
	}
	if specMap, ok := doc["spec"].(map[string]interface{}); ok {
		if direct, ok := specMap["containers"].([]interface{}); ok {
			candidates = append(candidates, direct...)
		}
		if tpl, ok := specMap["template"].(map[string]interface{}); ok {
			if podSpec, ok := tpl["spec"].(map[string]interface{}); ok {
				if direct, ok := podSpec["containers"].([]interface{}); ok {
					candidates = append(candidates, direct...)
				}
			}
		}
	}
	out := make([]map[string]interface{}, 0, len(candidates))
	for _, item := range candidates {
		if m, ok := item.(map[string]interface{}); ok {
			out = append(out, m)
		}
	}
	return out
}

func inferSQLDialectFromPath(rel string) string {
	lower := "/" + strings.ToLower(rel) + "/"
	switch {
	case strings.Contains(lower, "/mysql/"):
		return "mysql"
	case strings.Contains(lower, "/postgresql/") || strings.Contains(lower, "/postgres/"):
		return "postgresql"
	case strings.Contains(lower, "/oracle/"):
		return "oracle"
	case strings.Contains(lower, "/dm/") || strings.Contains(lower, "/dameng/"):
		return "dm"
	default:
		return ""
	}
}

func discoverNacosHookSpec(rootDir string) *MarketNacosHookSpec {
	nacosDir := filepath.Join(rootDir, "nacos")
	info, err := os.Lstat(nacosDir)
	if err != nil || !info.IsDir() {
		return nil
	}
	files := make([]string, 0)
	_ = filepath.WalkDir(nacosDir, func(absPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d == nil {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(nacosDir, absPath)
		if rerr != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		ext := strings.ToLower(path.Ext(slashRel))
		if ext == ".yaml" || ext == ".yml" || ext == ".properties" {
			files = append(files, slashRel)
		}
		return nil
	})
	sort.Strings(files)
	if len(files) == 0 {
		return nil
	}
	ns, grp := parseSiblingNacosDefaults(rootDir)
	return &MarketNacosHookSpec{
		Enabled:          true,
		DefaultNamespace: firstNonEmpty(ns, "public"),
		DefaultGroup:     firstNonEmpty(grp, "DEFAULT_GROUP"),
		ConfigFiles:      files,
	}
}

func parseSiblingNacosDefaults(rootDir string) (namespace string, group string) {
	for _, candidate := range []string{"application.yml", "application.yaml"} {
		raw, err := os.ReadFile(filepath.Join(rootDir, candidate))
		if err != nil || len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var doc map[string]interface{}
		if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc) == 0 {
			continue
		}
		if ns, grp := lookupNestedNacosCoords(doc, "seata", "config", "nacos"); ns != "" || grp != "" {
			return ns, grp
		}
		if ns, grp := lookupNestedNacosCoords(doc, "seata", "registry", "nacos"); ns != "" || grp != "" {
			return ns, grp
		}
		if ns, grp := lookupNestedNacosCoords(doc, "nacos", "config"); ns != "" || grp != "" {
			return ns, grp
		}
		if ns, grp := lookupNestedNacosCoords(doc, "nacos"); ns != "" || grp != "" {
			return ns, grp
		}
	}
	return "", ""
}

func lookupNestedNacosCoords(root map[string]interface{}, keys ...string) (string, string) {
	cur := root
	for _, k := range keys {
		next, ok := cur[k].(map[string]interface{})
		if !ok {
			return "", ""
		}
		cur = next
	}
	return strings.TrimSpace(stringValue(cur["namespace"])), strings.TrimSpace(stringValue(cur["group"]))
}

func stringValue(v interface{}) string {
	switch tv := v.(type) {
	case string:
		return tv
	default:
		return ""
	}
}

type hookArchiveEntry struct {
	relPath string
	data    []byte
}

// PackHooksArchive 将 rootDir 下的 flyway/ 与 nacos/ 目录打包为确定性 gzipped tar 归档。
// 严格拒绝符号链接、目录穿越与 *.sh 脚本，限制总文件数 <= 512、总未压缩体积 <= 64 MiB。
func PackHooksArchive(rootDir string, spec *MarketBundleHooksSpec) ([]byte, error) {
	cleanRoot := strings.TrimSpace(rootDir)
	if cleanRoot == "" {
		return nil, fmt.Errorf("%w: rootDir 不能为空", ErrBadRequest)
	}
	absRoot, err := filepath.Abs(cleanRoot)
	if err != nil {
		return nil, fmt.Errorf("%w: 解析根目录失败: %v", ErrBadRequest, err)
	}

	includeFlyway := spec == nil || (spec.Flyway != nil && spec.Flyway.Enabled)
	includeNacos := spec == nil || (spec.Nacos != nil && spec.Nacos.Enabled)

	var entries []hookArchiveEntry
	var totalBytes int64
	if includeFlyway {
		if err := collectHooksDirEntries(absRoot, "flyway", &entries, &totalBytes); err != nil {
			return nil, err
		}
	}
	if includeNacos {
		if err := collectHooksDirEntries(absRoot, "nacos", &entries, &totalBytes); err != nil {
			return nil, err
		}
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("%w: 未发现可打包的 flyway/ 或 nacos/ Hook 文件", ErrBadRequest)
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].relPath < entries[j].relPath })

	var buf bytes.Buffer
	gw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		return nil, err
	}
	zeroTime := time.Unix(0, 0).UTC()
	gw.Header.ModTime, gw.Header.OS = zeroTime, 255
	tw := tar.NewWriter(gw)
	for _, ent := range entries {
		hdr := &tar.Header{
			Name:     ent.relPath,
			Mode:     0o644,
			Size:     int64(len(ent.data)),
			ModTime:  zeroTime,
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(ent.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func collectHooksDirEntries(absRoot, subDir string, entries *[]hookArchiveEntry, totalBytes *int64) error {
	targetDir := filepath.Join(absRoot, subDir)
	info, err := os.Lstat(targetDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: Hook 目录禁止符号链接 (%s)", ErrBadRequest, subDir)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s 不是有效目录", ErrBadRequest, subDir)
	}
	return filepath.WalkDir(targetDir, func(absPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: Hook 归档禁止符号链接 %q", ErrBadRequest, absPath)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%w: Hook 归档禁止非常规文件 %q", ErrBadRequest, absPath)
		}
		rel, rerr := filepath.Rel(absRoot, absPath)
		if rerr != nil {
			return fmt.Errorf("%w: 非法相对路径: %v", ErrBadRequest, rerr)
		}
		cleanRel, serr := sanitizeArchiveRelPath(rel)
		if serr != nil {
			return serr
		}
		if strings.HasSuffix(strings.ToLower(cleanRel), ".sh") {
			return fmt.Errorf("%w: Hook 归档禁止包含脚本文件 %q", ErrBadRequest, cleanRel)
		}
		if len(*entries)+1 > maxHooksArchiveFileCount {
			return fmt.Errorf("%w: Hook 归档文件数量超出安全上限 (%d)", ErrBadRequest, maxHooksArchiveFileCount)
		}
		finfo, serr := d.Info()
		if serr != nil {
			return serr
		}
		if finfo.Size() < 0 || *totalBytes+finfo.Size() > maxHooksArchiveTotalBytes {
			return fmt.Errorf("%w: Hook 归档总大小超出安全上限 (%d MiB)", ErrBadRequest, maxHooksArchiveTotalBytes>>20)
		}
		data, rerr := os.ReadFile(absPath)
		if rerr != nil {
			return rerr
		}
		if *totalBytes += int64(len(data)); *totalBytes > maxHooksArchiveTotalBytes {
			return fmt.Errorf("%w: Hook 归档总大小超出安全上限 (%d MiB)", ErrBadRequest, maxHooksArchiveTotalBytes>>20)
		}
		*entries = append(*entries, hookArchiveEntry{relPath: cleanRel, data: data})
		return nil
	})
}

// ExtractHooksArchiveSafe 安全解包 Hooks 归档，分离 flyway/ 与 nacos/ 相对路径字节映射。
// 拒绝符号链接、硬链接、目录穿越、*.sh 脚本及超出 512 文件 / 64 MiB 上限的归档。
func ExtractHooksArchiveSafe(tgzBytes []byte) (flywayFiles map[string][]byte, nacosFiles map[string][]byte, err error) {
	flywayFiles = make(map[string][]byte)
	nacosFiles = make(map[string][]byte)
	if len(tgzBytes) == 0 {
		return flywayFiles, nacosFiles, fmt.Errorf("%w: Hook 归档内容为空", ErrBadRequest)
	}
	gz, err := gzip.NewReader(bytes.NewReader(tgzBytes))
	if err != nil {
		return flywayFiles, nacosFiles, fmt.Errorf("%w: 无效的 gzip Hook 归档: %v", ErrBadRequest, err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var fileCount int
	var totalBytes int64
	copyBuf := make([]byte, hooksArchiveCopyBufSize)
	for {
		hdr, herr := tr.Next()
		if herr == io.EOF {
			return flywayFiles, nacosFiles, nil
		}
		if herr != nil {
			return flywayFiles, nacosFiles, fmt.Errorf("%w: 读取 Hook tar 归档失败: %v", ErrBadRequest, herr)
		}
		if fileCount++; fileCount > maxHooksArchiveFileCount {
			return flywayFiles, nacosFiles, fmt.Errorf("%w: Hook 归档文件数量超出安全上限 (%d)", ErrBadRequest, maxHooksArchiveFileCount)
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return flywayFiles, nacosFiles, fmt.Errorf("%w: Hook 归档禁止链接条目 %q", ErrBadRequest, hdr.Name)
		}
		if hdr.Typeflag != tar.TypeDir && hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return flywayFiles, nacosFiles, fmt.Errorf("%w: Hook 归档包含不支持的条目类型 %q", ErrBadRequest, hdr.Name)
		}
		cleanRel, serr := sanitizeArchiveRelPath(hdr.Name)
		if serr != nil {
			return flywayFiles, nacosFiles, serr
		}
		if cleanRel == "." || hdr.Typeflag == tar.TypeDir {
			continue
		}
		if strings.HasSuffix(strings.ToLower(cleanRel), ".sh") {
			return flywayFiles, nacosFiles, fmt.Errorf("%w: Hook 归档禁止包含脚本文件 %q", ErrBadRequest, cleanRel)
		}
		if hdr.Size < 0 || hdr.Size > maxHooksArchiveTotalBytes-totalBytes {
			return flywayFiles, nacosFiles, fmt.Errorf("%w: Hook 归档解压大小超出安全上限或条目大小非法", ErrBadRequest)
		}
		rem := maxHooksArchiveTotalBytes - totalBytes
		var out bytes.Buffer
		n, cerr := io.CopyBuffer(&out, io.LimitReader(tr, rem+1), copyBuf)
		if cerr != nil {
			return flywayFiles, nacosFiles, fmt.Errorf("%w: 读取 Hook 条目 %q 失败: %v", ErrBadRequest, cleanRel, cerr)
		}
		if totalBytes += n; totalBytes > maxHooksArchiveTotalBytes {
			return flywayFiles, nacosFiles, fmt.Errorf("%w: Hook 归档解压总大小超出安全上限", ErrBadRequest)
		}
		switch {
		case strings.HasPrefix(cleanRel, "flyway/"):
			subRel := strings.TrimPrefix(cleanRel, "flyway/")
			if subRel != "" {
				flywayFiles[subRel] = out.Bytes()
			}
		case strings.HasPrefix(cleanRel, "nacos/"):
			subRel := strings.TrimPrefix(cleanRel, "nacos/")
			if subRel != "" {
				nacosFiles[subRel] = out.Bytes()
			}
		default:
			return flywayFiles, nacosFiles, fmt.Errorf("%w: Hook 归档包含未知前缀路径 %q", ErrBadRequest, cleanRel)
		}
	}
}

// RedactSecretValues 使用 "***" 替换日志或错误信息中的全部非空敏感凭据（含 URL 转义形态）。
func RedactSecretValues(text string, secrets ...string) string {
	if text == "" || len(secrets) == 0 {
		return text
	}
	candidates := make([]string, 0, len(secrets)*2)
	seen := make(map[string]struct{}, len(secrets)*2)
	addCandidate := func(s string) {
		if s == "" {
			return
		}
		if _, ok := seen[s]; ok {
			return
		}
		seen[s] = struct{}{}
		candidates = append(candidates, s)
	}
	for _, sec := range secrets {
		if sec == "" {
			continue
		}
		addCandidate(sec)
		if escaped := url.QueryEscape(sec); escaped != sec {
			addCandidate(escaped)
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		return len(candidates[i]) > len(candidates[j])
	})
	masked := text
	for _, sec := range candidates {
		masked = strings.ReplaceAll(masked, sec, "***")
	}
	return masked
}
