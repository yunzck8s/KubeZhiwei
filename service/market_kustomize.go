package service

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"sigs.k8s.io/kustomize/api/krusty"
	"sigs.k8s.io/kustomize/api/types"
	"sigs.k8s.io/kustomize/kyaml/filesys"
	"sigs.k8s.io/yaml"
)

var forbiddenKustomizeURLSchemes = []string{
	"http://",
	"https://",
	"git::",
	"ssh://",
	"oci://",
	"file://",
}

var kustomizePathFields = map[string]bool{
	"resources":             true,
	"bases":                 true,
	"components":            true,
	"patches":               true,
	"patchesstrategicmerge": true,
	"patchesjson6902":       true,
	"crds":                  true,
	"configurations":        true,
	"generators":            true,
	"transformers":          true,
	"validators":            true,
	"files":                 true,
	"envs":                  true,
	"env":                   true,
	"path":                  true,
	"paths":                 true,
}

// RenderKustomizeInMemory 在纯内存 filesys 中执行 Kustomize 渲染（禁用插件与外部目录加载），
// 并在调用 krusty 前拦截任何远程 URL、目录穿越（..）及 exec/helmCharts 生成器。
func RenderKustomizeInMemory(files map[string][]byte, relDir string) (string, error) {
	if len(files) == 0 {
		return "", fmt.Errorf("%w: kustomize 文件集合不能为空", ErrBadRequest)
	}
	cleanRelDir, err := sanitizeKustomizeRelPath(relDir, true)
	if err != nil {
		return "", err
	}

	memfs := filesys.MakeFsInMemory()
	hasKustomization := false

	for rawPath, content := range files {
		cleanPath, perr := sanitizeKustomizeRelPath(rawPath, false)
		if perr != nil {
			return "", perr
		}
		if cleanPath == "." {
			return "", fmt.Errorf("%w: 非法 kustomize 文件路径 %q", ErrBadRequest, rawPath)
		}

		if isKustomizationFileName(path.Base(cleanPath)) {
			if verr := validateKustomizationYAMLContent(cleanPath, content); verr != nil {
				return "", verr
			}
			if path.Dir(cleanPath) == cleanRelDir {
				hasKustomization = true
			}
		} else if isYAMLFileName(cleanPath) {
			if verr := validateKustomizeResourceYAMLContent(cleanPath, content); verr != nil {
				return "", verr
			}
		}

		memPath := filepath.Join(filesys.Separator, filepath.FromSlash(cleanPath))
		if dir := filepath.Dir(memPath); dir != "" && dir != "." {
			if merr := memfs.MkdirAll(dir); merr != nil {
				return "", fmt.Errorf("构建内存 kustomize 目录失败: %w", merr)
			}
		}
		if werr := memfs.WriteFile(memPath, content); werr != nil {
			return "", fmt.Errorf("写入内存 kustomize 文件 %s 失败: %w", cleanPath, werr)
		}
	}

	if !hasKustomization {
		return "", fmt.Errorf("%w: 目录 %q 缺少 kustomization.yaml", ErrBadRequest, cleanRelDir)
	}

	targetMemDir := filesys.Separator
	if cleanRelDir != "." {
		targetMemDir = filepath.Join(filesys.Separator, filepath.FromSlash(cleanRelDir))
	}

	opts := krusty.MakeDefaultOptions()
	opts.LoadRestrictions = types.LoadRestrictionsRootOnly
	opts.PluginConfig = types.DisabledPluginConfig()

	k := krusty.MakeKustomizer(opts)
	resMap, err := k.Run(memfs, targetMemDir)
	if err != nil {
		return "", fmt.Errorf("kustomize 渲染失败 (%s): %w", cleanRelDir, err)
	}
	outYAML, err := resMap.AsYaml()
	if err != nil {
		return "", fmt.Errorf("序列化 kustomize 渲染结果失败: %w", err)
	}
	return string(outYAML), nil
}

// CollectDirFilesMap 安全地将 rootDir/relDir 下所有常规文件读入内存映射，
// 拒绝任何符号链接、绝对路径与目录穿越（..）。
func CollectDirFilesMap(rootDir, relDir string) (map[string][]byte, error) {
	cleanRoot := strings.TrimSpace(rootDir)
	if cleanRoot == "" {
		return nil, fmt.Errorf("%w: rootDir 不能为空", ErrBadRequest)
	}
	rootInfo, err := os.Lstat(cleanRoot)
	if err != nil {
		return nil, fmt.Errorf("%w: 读取根目录失败: %v", ErrBadRequest, err)
	}
	if rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return nil, fmt.Errorf("%w: 根目录必须为非符号链接目录", ErrBadRequest)
	}

	cleanRelDir, err := sanitizeKustomizeRelPath(relDir, true)
	if err != nil {
		return nil, err
	}

	curDir := cleanRoot
	if cleanRelDir != "." {
		for _, seg := range strings.Split(cleanRelDir, "/") {
			curDir = filepath.Join(curDir, seg)
			info, lerr := os.Lstat(curDir)
			if lerr != nil {
				return nil, fmt.Errorf("%w: 路径 %q 不存在或不可访问: %v", ErrBadRequest, cleanRelDir, lerr)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("%w: 安全策略拒绝符号链接目录 %q", ErrBadRequest, curDir)
			}
			if !info.IsDir() {
				return nil, fmt.Errorf("%w: 目标路径 %q 不是目录", ErrBadRequest, cleanRelDir)
			}
		}
	}

	absTargetDir, err := filepath.Abs(curDir)
	if err != nil {
		return nil, err
	}

	out := make(map[string][]byte)
	var totalBytes int64
	maxBytes := effectiveMaxBundleBytes()

	err = filepath.WalkDir(absTargetDir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: 安全策略拒绝符号链接 %q", ErrBadRequest, p)
		}
		rel, rerr := filepath.Rel(absTargetDir, p)
		if rerr != nil {
			return rerr
		}
		if rel == "." {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		if slashRel == ".." || strings.HasPrefix(slashRel, "../") {
			return fmt.Errorf("%w: 检测到非法路径越界 %q", ErrBadRequest, p)
		}
		if d.IsDir() {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return ierr
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%w: 拒绝非常规文件 %q", ErrBadRequest, slashRel)
		}
		totalBytes += info.Size()
		if totalBytes > maxBytes {
			return fmt.Errorf("%w: 目录文件总大小超出安全上限", ErrBadRequest)
		}
		data, rferr := os.ReadFile(p)
		if rferr != nil {
			return rferr
		}
		key := slashRel
		if cleanRelDir != "." {
			key = path.Join(cleanRelDir, slashRel)
		}
		out[key] = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func sanitizeKustomizeRelPath(raw string, allowDot bool) (string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("%w: 路径含非法空字节", ErrBadRequest)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		if allowDot {
			return ".", nil
		}
		return "", fmt.Errorf("%w: 路径不能为空", ErrBadRequest)
	}
	norm := strings.ReplaceAll(trimmed, "\\", "/")
	if strings.HasPrefix(norm, "/") || hasWindowsDrivePrefix(norm) {
		return "", fmt.Errorf("%w: 禁止绝对路径 %q", ErrBadRequest, raw)
	}
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: 禁止目录穿越 (..) %q", ErrBadRequest, raw)
		}
	}
	cleaned := path.Clean(norm)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%w: 禁止目录穿越 %q", ErrBadRequest, raw)
	}
	if cleaned == "." && !allowDot {
		return "", fmt.Errorf("%w: 非法相对文件路径 %q", ErrBadRequest, raw)
	}
	return cleaned, nil
}

func hasWindowsDrivePrefix(p string) bool {
	if len(p) < 2 {
		return false
	}
	c := p[0]
	return ((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) && p[1] == ':'
}

func isKustomizationFileName(base string) bool {
	return base == "kustomization.yaml" || base == "kustomization.yml" || base == "Kustomization"
}

func isYAMLFileName(p string) bool {
	lower := strings.ToLower(p)
	return strings.HasSuffix(lower, ".yaml") || strings.HasSuffix(lower, ".yml")
}

func validateKustomizationYAMLContent(filePath string, content []byte) error {
	var parsed interface{}
	if err := yaml.Unmarshal(content, &parsed); err != nil {
		return fmt.Errorf("%w: 解析 %s 失败: %v", ErrBadRequest, filePath, err)
	}
	return inspectKustomizeNode(filePath, "", parsed)
}

func inspectKustomizeNode(filePath, parentKey string, node interface{}) error {
	switch v := node.(type) {
	case map[string]interface{}:
		for k, child := range v {
			lk := strings.ToLower(strings.TrimSpace(k))
			if lk == "helmcharts" || lk == "helmglobals" || lk == "exec" || lk == "plugins" {
				return fmt.Errorf("%w: 安全策略禁止在 %s 中使用 %q", ErrBadRequest, filePath, k)
			}
			if lk == "config.kubernetes.io/function" {
				if hasExecFunctionDirective(child) {
					return fmt.Errorf("%w: 安全策略禁止在 %s 中使用 exec KRM 函数", ErrBadRequest, filePath)
				}
			}
			if err := inspectKustomizeNode(filePath, lk, child); err != nil {
				return err
			}
		}
	case []interface{}:
		for _, item := range v {
			if err := inspectKustomizeNode(filePath, parentKey, item); err != nil {
				return err
			}
		}
	case string:
		if hasForbiddenRemoteURL(v) {
			return fmt.Errorf("%w: 安全策略禁止在 %s 中引用远程 URL %q", ErrBadRequest, filePath, v)
		}
		if hasPathTraversalOrAbsRef(v, kustomizePathFields[parentKey]) {
			return fmt.Errorf("%w: 安全策略禁止在 %s 中使用越界路径 %q", ErrBadRequest, filePath, v)
		}
	}
	return nil
}

func validateKustomizeResourceYAMLContent(filePath string, content []byte) error {
	for _, doc := range splitYAMLDocuments(string(content)) {
		var parsed interface{}
		if err := yaml.Unmarshal([]byte(doc), &parsed); err != nil {
			continue
		}
		m, ok := parsed.(map[string]interface{})
		if !ok {
			continue
		}
		if metaMap, ok := m["metadata"].(map[string]interface{}); ok {
			if annMap, ok := metaMap["annotations"].(map[string]interface{}); ok {
				if fnVal, exists := annMap["config.kubernetes.io/function"]; exists && hasExecFunctionDirective(fnVal) {
					return fmt.Errorf("%w: 安全策略禁止在 %s 中使用 exec KRM 函数", ErrBadRequest, filePath)
				}
			}
		}
	}
	return nil
}

func hasExecFunctionDirective(val interface{}) bool {
	s := strings.ToLower(fmt.Sprint(val))
	return strings.Contains(s, "exec:") || strings.Contains(s, "exec ") || strings.TrimSpace(s) == "exec"
}

func hasForbiddenRemoteURL(s string) bool {
	lower := strings.ToLower(strings.TrimSpace(s))
	for _, scheme := range forbiddenKustomizeURLSchemes {
		if strings.Contains(lower, scheme) {
			return true
		}
	}
	return false
}

func hasPathTraversalOrAbsRef(val string, isPathField bool) bool {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return false
	}
	norm := strings.ReplaceAll(trimmed, "\\", "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return true
		}
	}
	if isPathField {
		if strings.HasPrefix(norm, "/") || hasWindowsDrivePrefix(norm) {
			return true
		}
	}
	return false
}
