package service

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/ulikunitz/xz"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"sigs.k8s.io/yaml"

	"github.com/yunzck8s/KubeZhiwei/config"
	"github.com/yunzck8s/KubeZhiwei/store"
)

const (
	maxBundleInspectBytes = int64(128) << 20
	bundleCopyBufferSize  = 64 * 1024
	maxNestedTarDepth     = 1
)

func effectiveMaxBundleFileCount() int {
	return config.DefaultMarketMaxBundleFileCount
}

func effectiveMaxBundleBytes() int64 {
	return config.EffectiveMarketMaxBundleUncompressedBytes()
}

var (
	// ErrMarketConflict 表示应用市场版本不可变性、镜像 Tag 摘要篡改或并发锁冲突（HTTP 409）
	ErrMarketConflict = errors.New("应用市场版本或资源冲突")
	// ErrMarketNotReady 表示 PostgreSQL 或对象存储尚未就绪（HTTP 503）
	ErrMarketNotReady = errors.New("应用市场存储依赖未就绪")
	// ErrMarketNotFound 表示应用市场目标资源不存在（HTTP 404）
	ErrMarketNotFound = errors.New("应用市场资源不存在")
	// ErrMarketArtifactEvicted 表示镜像 S3 离线归档已过期清理
	ErrMarketArtifactEvicted = errors.New("镜像 S3 离线归档已过期清理")
)

// ParsedMarketImage 从离线镜像 tar 解析出的镜像制品元数据
type ParsedMarketImage struct {
	SourceImage  string `json:"source_image"`
	RegistryRepo string `json:"registry_repo"`
	ImageName    string `json:"image_name"`
	ImageTag     string `json:"image_tag"`
	Arch         string `json:"arch"`
	OS           string `json:"os"`
	Digest       string `json:"digest"`
	IndexDigest  string `json:"index_digest,omitempty"`
	TarSHA256    string `json:"tar_sha256,omitempty"`
	TarFilePath  string `json:"-"`
	TarFileName  string `json:"tar_file_name"`
	TarSize      int64  `json:"tar_size"`
}

// BundleManifestImage 声明在 bundle.json/bundle.yaml 中的可选镜像校验清单项
type BundleManifestImage struct {
	SourceImage string `json:"source_image,omitempty" yaml:"source_image,omitempty"`
	Image       string `json:"image,omitempty" yaml:"image,omitempty"`
	Digest      string `json:"digest,omitempty" yaml:"digest,omitempty"`
	SHA256      string `json:"sha256,omitempty" yaml:"sha256,omitempty"`
}

// ParsedBundleMeta 解析自离线包 bundle.json/bundle.yaml 的可选扩展元数据与校验清单
type ParsedBundleMeta struct {
	SchemaVersion string                `json:"schema_version,omitempty" yaml:"schema_version,omitempty"`
	Version       string                `json:"version,omitempty" yaml:"version,omitempty"`
	DisplayName   string                `json:"display_name,omitempty" yaml:"display_name,omitempty"`
	Category      string                `json:"category,omitempty" yaml:"category,omitempty"`
	AppType       string                `json:"app_type,omitempty" yaml:"app_type,omitempty"`
	ChartPath     string                `json:"chart_path,omitempty" yaml:"chart_path,omitempty"`
	ChartSHA256   string                `json:"chart_sha256,omitempty" yaml:"chart_sha256,omitempty"`
	Changelog     string                `json:"changelog,omitempty" yaml:"changelog,omitempty"`
	Description   string                `json:"description,omitempty" yaml:"description,omitempty"`
	Images        []BundleManifestImage `json:"images,omitempty" yaml:"images,omitempty"`
}

// ParsedMarketBundle 离线应用包解包与校验后的完整内存结构
type ParsedMarketBundle struct {
	IsImageOnly          bool                        `json:"is_image_only"`
	RuntimeType          string                      `json:"runtime_type"`   // k8s | binary | tool_image
	PackageFormat        string                      `json:"package_format"` // helm | manifest_synth | binary | tool_image | image_only
	PackageKind          string                      `json:"package_kind,omitempty"`
	ChartName            string                      `json:"chart_name"`
	ChartVersion         string                      `json:"chart_version"`
	AppVersion           string                      `json:"app_version"`
	ChartPath            string                      `json:"chart_path"`
	Description          string                      `json:"description"`
	HomeURL              string                      `json:"home_url"`
	IconURL              string                      `json:"icon_url"`
	ChartTGZ             []byte                      `json:"-"`
	ChartContentSHA256   string                      `json:"chart_content_sha256"`
	TemplateDigest       string                      `json:"template_digest"`
	NonImageValuesDigest string                      `json:"non_image_values_digest"`
	DefaultValuesYAML    string                      `json:"default_values_yaml"`
	ValuesSchemaJSON     string                      `json:"values_schema_json"`
	QuestionsYAML        string                      `json:"questions_yaml"`
	ReadmeMD             string                      `json:"readme_md"`
	Variants             []ParsedChartVariant        `json:"variants"`
	HooksSpec            *MarketBundleHooksSpec      `json:"hooks_spec,omitempty"`
	HooksArchiveTGZ      []byte                      `json:"-"`
	BinarySpec           *MarketBinaryMiddlewareSpec `json:"binary_spec,omitempty"`
	PreflightSpec        *MarketBundlePreflightSpec  `json:"preflight_spec,omitempty"`
	SourceRegistries     []string                    `json:"source_registries"`
	NamespaceValueKey    string                      `json:"namespace_value_key,omitempty"`
	Images               []ParsedMarketImage         `json:"images"`
	DeployDefaults       map[string]interface{}      `json:"deploy_defaults"`
	BundleMeta           ParsedBundleMeta            `json:"bundle_meta"`
	BundleMetaV2         *ParsedBundleMetaV2         `json:"-"`
	StackSpecRaw         json.RawMessage             `json:"-"`
	StackAssetsTGZ       []byte                      `json:"-"`
	Warnings             []string                    `json:"warnings"`
	TempDir              string                      `json:"-"`
}

// Cleanup 清理离线包解包临时目录
func (b *ParsedMarketBundle) Cleanup() {
	if b != nil && b.TempDir != "" {
		_ = os.RemoveAll(b.TempDir)
		b.TempDir = ""
	}
}

// BundleClassificationResult 上传包对比既有版本后的五态判定结果
type BundleClassificationResult struct {
	ChangeType           string   `json:"change_type"` // new_app | chart_upgrade | image_only | duplicate | rehydrate
	Outcome              string   `json:"outcome"`     // chart_upgrade | image_only | duplicate | rehydrated
	AlreadyExists        bool     `json:"already_exists"`
	ExistingChartVersion string   `json:"existing_chart_version,omitempty"`
	Warnings             []string `json:"warnings"`
}

// ChartStoredMeta 保存在 market_chart_versions.chart_meta_json 中的扩展元数据
type ChartStoredMeta struct {
	TemplateDigest       string                      `json:"template_digest,omitempty"`
	NonImageValuesDigest string                      `json:"non_image_values_digest,omitempty"`
	ChartPath            string                      `json:"chart_path,omitempty"`
	QuestionsYAML        string                      `json:"questions_yaml,omitempty"`
	DeployDefaults       map[string]interface{}      `json:"deploy_defaults,omitempty"`
	Changelog            string                      `json:"changelog,omitempty"`
	AppType              string                      `json:"app_type,omitempty"`
	PackageFormat        string                      `json:"package_format,omitempty"`
	PackageKind          string                      `json:"package_kind,omitempty"`
	StackAssetsKey       string                      `json:"stack_assets_key,omitempty"`
	Variant              string                      `json:"variant,omitempty"`
	VariantLabel         string                      `json:"variant_label,omitempty"`
	HooksSpec            *MarketBundleHooksSpec      `json:"hooks_spec,omitempty"`
	BinarySpec           *MarketBinaryMiddlewareSpec `json:"binary_spec,omitempty"`
	PreflightSpec        *MarketBundlePreflightSpec  `json:"preflight_spec,omitempty"`
	SourceRegistries     []string                    `json:"source_registries,omitempty"`
	NamespaceValueKey    string                      `json:"namespace_value_key,omitempty"`
}

// ParseUploadedBundle 解析单个离线包（.tar.gz/.tgz/.tar/.tar.xz/.txz）或分离上传的 Chart 与镜像 tar。
func ParseUploadedBundle(archivePath, separateChartPath string, separateImagePaths []string, requestedChartPath string) (*ParsedMarketBundle, error) {
	return ParseUploadedBundleWithOptions(archivePath, separateChartPath, separateImagePaths, MarketUploadMetadata{ChartPath: requestedChartPath})
}

func isGzipMagic(buf []byte) bool {
	return len(buf) >= 2 && buf[0] == 0x1f && buf[1] == 0x8b
}

func isXZMagic(buf []byte) bool {
	return len(buf) >= 6 && buf[0] == 0xFD && buf[1] == 0x37 && buf[2] == 0x7A && buf[3] == 0x58 && buf[4] == 0x5A && buf[5] == 0x00
}

func readArchiveMagic(p string, n int) []byte {
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	buf := make([]byte, n)
	got, _ := io.ReadFull(f, buf)
	return buf[:got]
}

func isGzipArchiveFile(p string) bool { return isGzipMagic(readArchiveMagic(p, 2)) }
func isXZArchiveFile(p string) bool   { return isXZMagic(readArchiveMagic(p, 6)) }

func wrapArchiveDecompressReader(r io.Reader) (io.Reader, func(), error) {
	if r == nil {
		return nil, func() {}, fmt.Errorf("%w: 归档流不能为空", ErrBadRequest)
	}
	br := bufio.NewReaderSize(r, bundleCopyBufferSize)
	head, err := br.Peek(6)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return nil, func() {}, fmt.Errorf("%w: 读取归档文件头失败: %v", ErrBadRequest, err)
	}
	if isXZMagic(head) {
		xr, xerr := xz.NewReader(br)
		if xerr != nil {
			return nil, func() {}, fmt.Errorf("%w: 无效的 xz 压缩包: %v", ErrBadRequest, xerr)
		}
		return xr, func() {}, nil
	}
	if isGzipMagic(head) {
		gz, gerr := gzip.NewReader(br)
		if gerr != nil {
			return nil, func() {}, fmt.Errorf("%w: 无效的 gzip 压缩包: %v", ErrBadRequest, gerr)
		}
		return gz, func() { _ = gz.Close() }, nil
	}
	return br, func() {}, nil
}

func extractBundleSafe(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("打开归档文件失败: %w", err)
	}
	defer f.Close()
	return ExtractBundleFromReaderSafe(f, destDir)
}

// ExtractBundleFromReaderSafe 安全流式解压归档（支持 raw/.tar.gz/.tgz/.tar.xz/.txz，并支持 1 层嵌套归档流式/二次展开与伴生 .sha256 校验）。
func ExtractBundleFromReaderSafe(r io.Reader, destDir string) error {
	decomp, cleanup, err := wrapArchiveDecompressReader(r)
	if err != nil {
		return err
	}
	defer cleanup()

	maxBytes := effectiveMaxBundleBytes()
	maxFiles := effectiveMaxBundleFileCount()
	absDest := destDir
	if abs, aerr := filepath.Abs(destDir); aerr == nil {
		absDest = abs
	}
	var fileCount int
	var totalBytes int64
	copyBuf := make([]byte, bundleCopyBufferSize)
	unwrapped, err := extractTarStreamSafe(io.LimitReader(decomp, maxBytes+(128<<20)), absDest, 0, maxBytes, maxFiles, &fileCount, &totalBytes, copyBuf)
	if err != nil {
		return err
	}
	if !unwrapped {
		return maybeUnwrapNestedArchivePostExtract(absDest, maxBytes, maxFiles, &fileCount, copyBuf)
	}
	return nil
}

func hasSupportedBundleArchiveExt(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.HasSuffix(lower, ".tar") || strings.HasSuffix(lower, ".tar.gz") ||
		strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".tar.xz") || strings.HasSuffix(lower, ".txz")
}

func isSHA256ChecksumFile(name string) bool {
	base := strings.ToLower(path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")))
	return strings.HasSuffix(base, ".sha256") || strings.HasSuffix(base, ".sha256sum") ||
		base == "sha256sums" || base == "sha256sums.txt" || base == "checksums.txt"
}

func isBenignNestedWrapperFile(name string) bool {
	base := strings.ToLower(path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/")))
	if base == "" || base == "." {
		return false
	}
	if isSHA256ChecksumFile(base) || base == ".ds_store" || strings.HasPrefix(base, "._") {
		return true
	}
	if strings.HasSuffix(base, ".md5") || strings.HasSuffix(base, ".md5sum") ||
		strings.HasSuffix(base, ".asc") || strings.HasSuffix(base, ".sig") ||
		base == "md5sums" || base == "md5sums.txt" {
		return true
	}
	switch base {
	case "readme", "readme.md", "readme.txt", "changelog.md", "license", "license.txt", "license.md":
		return true
	default:
		return false
	}
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func parseExpectedSHA256ForFile(content []byte, checksumFileName, targetFileName string) (string, bool) {
	trimmedContent := strings.TrimPrefix(string(content), "\xef\xbb\xbf")
	targetBase := path.Base(strings.ReplaceAll(strings.TrimSpace(targetFileName), "\\", "/"))
	checksumBase := path.Base(strings.ReplaceAll(strings.TrimSpace(checksumFileName), "\\", "/"))
	var lines []string
	for _, ln := range strings.Split(trimmedContent, "\n") {
		s := strings.TrimSpace(ln)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		lines = append(lines, s)
	}
	for _, s := range lines {
		// BSD style: SHA256 (filename) = <64-hex>
		if strings.HasPrefix(strings.ToUpper(s), "SHA256 (") {
			if idx := strings.Index(s, ") = "); idx > len("SHA256 (") {
				fname := strings.TrimSpace(s[len("SHA256 ("):idx])
				hexPart := strings.TrimSpace(s[idx+4:])
				if isValidSHA256Hex(hexPart) && strings.EqualFold(path.Base(strings.ReplaceAll(fname, "\\", "/")), targetBase) {
					return strings.ToLower(hexPart), true
				}
			}
			continue
		}
		// GNU style: <64-hex> [ *]<filename>
		fields := strings.Fields(s)
		if len(fields) >= 2 && isValidSHA256Hex(fields[0]) {
			fname := strings.TrimPrefix(s[len(fields[0]):], " ")
			fname = strings.TrimLeft(fname, " \t")
			fname = strings.TrimPrefix(fname, "*")
			fname = strings.TrimSpace(fname)
			if strings.EqualFold(path.Base(strings.ReplaceAll(fname, "\\", "/")), targetBase) {
				return strings.ToLower(fields[0]), true
			}
		}
	}
	if len(lines) == 1 && isValidSHA256Hex(lines[0]) &&
		(strings.EqualFold(checksumBase, targetBase+".sha256") || strings.EqualFold(checksumBase, targetBase+".sha256sum")) {
		return strings.ToLower(lines[0]), true
	}
	return "", false
}

func verifySHA256ChecksumBytes(content []byte, checksumFileName, targetFileName, actualHex string) error {
	wantHex, ok := parseExpectedSHA256ForFile(content, checksumFileName, targetFileName)
	if !ok {
		base := strings.ToLower(path.Base(strings.ReplaceAll(checksumFileName, "\\", "/")))
		if base == "sha256sums" || base == "sha256sums.txt" || base == "checksums.txt" {
			return nil
		}
		return fmt.Errorf("%w: 嵌套归档校验文件 %s 格式无效或未包含目标 %s", ErrBadRequest, path.Base(checksumFileName), path.Base(targetFileName))
	}
	if !strings.EqualFold(wantHex, strings.TrimSpace(actualHex)) {
		return fmt.Errorf("%w: 嵌套归档 %s SHA-256 校验失败（期望 %s，实际 %s）", ErrBadRequest, path.Base(targetFileName), wantHex, strings.TrimSpace(actualHex))
	}
	return nil
}

func computeFileSHA256Hex(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.CopyBuffer(h, f, make([]byte, bundleCopyBufferSize)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verifyNestedArchiveSHA256(checksumPath, archiveBaseName, actualHex string) error {
	raw, err := os.ReadFile(checksumPath)
	if err != nil {
		return fmt.Errorf("%w: 读取校验文件 %s 失败: %v", ErrBadRequest, filepath.Base(checksumPath), err)
	}
	if len(raw) > 64<<10 {
		return fmt.Errorf("%w: 校验文件 %s 体积过大", ErrBadRequest, filepath.Base(checksumPath))
	}
	return verifySHA256ChecksumBytes(raw, filepath.Base(checksumPath), archiveBaseName, actualHex)
}

func maybeUnwrapNestedArchivePostExtract(absDest string, maxBytes int64, maxFiles int, fileCount *int, copyBuf []byte) error {
	candRoot := unwrapSingleTopDir(absDest)
	entries, err := os.ReadDir(candRoot)
	if err != nil {
		return nil
	}
	var archivePaths, sha256Paths, otherFiles []string
	for _, e := range entries {
		name := e.Name()
		lower := strings.ToLower(name)
		if name == "__MACOSX" || lower == ".ds_store" || strings.HasPrefix(name, "._") {
			continue
		}
		if e.IsDir() {
			return nil
		}
		p := filepath.Join(candRoot, name)
		switch {
		case hasSupportedBundleArchiveExt(name):
			archivePaths = append(archivePaths, p)
		case isSHA256ChecksumFile(name):
			sha256Paths = append(sha256Paths, p)
		case isBenignNestedWrapperFile(name):
		default:
			otherFiles = append(otherFiles, p)
		}
	}
	if len(otherFiles) > 0 || len(archivePaths) != 1 {
		return nil
	}
	nestedPath := archivePaths[0]
	if isDockerOrOCITar(nestedPath) {
		return nil
	}
	if len(sha256Paths) > 0 {
		actualSHA, herr := computeFileSHA256Hex(nestedPath)
		if herr != nil {
			return fmt.Errorf("%w: 计算嵌套归档 SHA-256 失败: %v", ErrBadRequest, herr)
		}
		for _, chk := range sha256Paths {
			if verr := verifyNestedArchiveSHA256(chk, filepath.Base(nestedPath), actualSHA); verr != nil {
				return verr
			}
		}
	}
	stashDir, serr := os.MkdirTemp(filepath.Dir(absDest), ".kubea-nested-*")
	if serr != nil {
		stashDir, serr = os.MkdirTemp("", "kubea-nested-*")
		if serr != nil {
			return serr
		}
	}
	defer os.RemoveAll(stashDir)

	stashedPath := filepath.Join(stashDir, filepath.Base(nestedPath))
	if rerr := os.Rename(nestedPath, stashedPath); rerr != nil {
		in, oerr := os.Open(nestedPath)
		if oerr != nil {
			return oerr
		}
		out, cerr := os.OpenFile(stashedPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if cerr != nil {
			_ = in.Close()
			return cerr
		}
		_, cpErr := io.CopyBuffer(out, in, copyBuf)
		_ = in.Close()
		_ = out.Close()
		if cpErr != nil {
			return cpErr
		}
	}
	topEntries, rerr := os.ReadDir(absDest)
	if rerr != nil {
		return rerr
	}
	for _, e := range topEntries {
		if rmErr := os.RemoveAll(filepath.Join(absDest, e.Name())); rmErr != nil {
			return rmErr
		}
	}
	f, oerr := os.Open(stashedPath)
	if oerr != nil {
		return oerr
	}
	defer f.Close()
	decomp, cleanup, werr := wrapArchiveDecompressReader(f)
	if werr != nil {
		return werr
	}
	defer cleanup()

	var innerBytes int64
	_, err = extractTarStreamSafe(io.LimitReader(decomp, maxBytes+(128<<20)), absDest, 1, maxBytes, maxFiles, fileCount, &innerBytes, copyBuf)
	return err
}

func extractTarStreamSafe(r io.Reader, absDest string, depth int, maxBytes int64, maxFiles int, fileCount *int, totalBytes *int64, copyBuf []byte) (bool, error) {
	tr := tar.NewReader(r)
	var pendingDirs []string
	var regFileCount int
	var nonBenignRegFiles int
	var singleNestedRel string
	var unwrappedNested bool
	var nestedArchiveBase string
	var nestedActualSHA string

	flushPendingDirs := func() error {
		for _, d := range pendingDirs {
			if err := os.MkdirAll(d, 0o755); err != nil {
				return err
			}
		}
		pendingDirs = nil
		return nil
	}

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			if depth > 0 && nonBenignRegFiles == 1 && singleNestedRel != "" {
				singlePath := filepath.Join(absDest, filepath.FromSlash(singleNestedRel))
				if !isDockerOrOCITar(singlePath) {
					return false, fmt.Errorf("%w: 嵌套归档层级超过 %d 层上限", ErrBadRequest, maxNestedTarDepth)
				}
			}
			return unwrappedNested, flushPendingDirs()
		}
		if err != nil {
			return false, fmt.Errorf("%w: 读取归档条目失败: %v", ErrBadRequest, err)
		}
		if *fileCount++; *fileCount > maxFiles {
			return false, fmt.Errorf("%w: 归档文件数量超出安全上限 (%d)", ErrBadRequest, maxFiles)
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			return false, fmt.Errorf("%w: 归档包含禁止的链接条目 %q", ErrBadRequest, hdr.Name)
		}
		if hdr.Typeflag != tar.TypeDir && hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			return false, fmt.Errorf("%w: 归档包含不支持的特殊文件条目 %q", ErrBadRequest, hdr.Name)
		}
		cleanRel, err := sanitizeArchiveRelPath(hdr.Name)
		if err != nil {
			return false, err
		}
		if cleanRel == "." {
			continue
		}
		target := filepath.Join(absDest, filepath.FromSlash(cleanRel))
		if rel, rerr := filepath.Rel(absDest, target); rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
			return false, fmt.Errorf("%w: 非法归档路径 %q", ErrBadRequest, hdr.Name)
		}
		if unwrappedNested {
			if cleanRel == "__MACOSX" || strings.HasPrefix(cleanRel, "__MACOSX/") {
				continue
			}
			baseName := path.Base(cleanRel)
			if (hdr.Typeflag == tar.TypeReg || hdr.Typeflag == tar.TypeRegA) && isBenignNestedWrapperFile(baseName) {
				if isSHA256ChecksumFile(baseName) && nestedActualSHA != "" {
					if hdr.Size > 64<<10 {
						return false, fmt.Errorf("%w: 校验文件 %s 体积过大", ErrBadRequest, baseName)
					}
					chkBytes, rerr := io.ReadAll(io.LimitReader(tr, (64<<10)+1))
					if rerr != nil {
						return false, fmt.Errorf("%w: 读取校验文件 %s 失败: %v", ErrBadRequest, baseName, rerr)
					}
					if verr := verifySHA256ChecksumBytes(chkBytes, baseName, nestedArchiveBase, nestedActualSHA); verr != nil {
						return false, verr
					}
				}
				continue
			}
			return false, fmt.Errorf("%w: 嵌套归档外层包含额外条目 %q", ErrBadRequest, hdr.Name)
		}
		if hdr.Typeflag == tar.TypeDir {
			if depth == 0 && regFileCount == 0 {
				pendingDirs = append(pendingDirs, target)
			} else if err := os.MkdirAll(target, 0o755); err != nil {
				return false, err
			}
			continue
		}
		if hdr.Size < 0 {
			return false, fmt.Errorf("%w: 归档条目大小非法", ErrBadRequest)
		}
		regFileCount++
		if !isBenignNestedWrapperFile(cleanRel) {
			nonBenignRegFiles++
		}
		var entryReader io.Reader = tr
		if depth < maxNestedTarDepth && regFileCount == 1 && strings.HasSuffix(strings.ToLower(cleanRel), ".tar") &&
			!strings.HasPrefix(strings.ToLower(cleanRel), "images/") {
			if hdr.Size > maxBytes-*totalBytes+(64<<20) {
				return false, fmt.Errorf("%w: 归档解压总大小超出安全上限", ErrBadRequest)
			}
			hasher := sha256.New()
			tee := io.TeeReader(io.LimitReader(tr, maxBytes-*totalBytes+(64<<20)), hasher)
			br := bufio.NewReaderSize(tee, 1<<20)
			head, perr := br.Peek(1 << 20)
			if perr != nil && !errors.Is(perr, io.EOF) && !errors.Is(perr, bufio.ErrBufferFull) {
				return false, fmt.Errorf("%w: 读取归档条目失败: %v", ErrBadRequest, perr)
			}
			if !looksLikeContainerImageTarStream(head) {
				unwrappedNested = true
				nestedArchiveBase = path.Base(cleanRel)
				pendingDirs = nil
				if _, ierr := extractTarStreamSafe(br, absDest, depth+1, maxBytes, maxFiles, fileCount, totalBytes, copyBuf); ierr != nil {
					return false, ierr
				}
				if _, derr := io.CopyBuffer(io.Discard, br, copyBuf); derr != nil {
					return false, fmt.Errorf("%w: 读取归档条目失败: %v", ErrBadRequest, derr)
				}
				nestedActualSHA = hex.EncodeToString(hasher.Sum(nil))
				continue
			}
			entryReader = br
		}
		if err := flushPendingDirs(); err != nil {
			return false, err
		}
		if hdr.Size > maxBytes-*totalBytes {
			return false, fmt.Errorf("%w: 归档解压总大小超出安全上限或条目大小非法", ErrBadRequest)
		}
		if depth == 1 && !isBenignNestedWrapperFile(cleanRel) && hasSupportedBundleArchiveExt(cleanRel) {
			singleNestedRel = cleanRel
		}
		rem := maxBytes - *totalBytes
		if IsTopLevelBundleLifecycleScript(cleanRel) {
			n, derr := io.CopyBuffer(io.Discard, io.LimitReader(entryReader, rem+1), copyBuf)
			if derr != nil {
				return false, fmt.Errorf("%w: 读取脚本条目 %q 失败: %v", ErrBadRequest, hdr.Name, derr)
			}
			if *totalBytes += n; *totalBytes > maxBytes {
				return false, fmt.Errorf("%w: 归档解压总大小超出安全上限", ErrBadRequest)
			}
			continue
		}
		if err := writeTarRegFile(target, entryReader, rem, copyBuf, totalBytes, maxBytes); err != nil {
			return false, err
		}
	}
}

func writeTarRegFile(target string, tr io.Reader, rem int64, buf []byte, totalBytes *int64, maxBytes int64) error {
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	outFile, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	written, copyErr := io.CopyBuffer(outFile, io.LimitReader(tr, rem+1), buf)
	closeErr := outFile.Close()
	if copyErr != nil {
		return fmt.Errorf("写入解压文件失败: %w", copyErr)
	}
	if closeErr != nil {
		return closeErr
	}
	if *totalBytes += written; *totalBytes > maxBytes {
		return fmt.Errorf("%w: 归档解压总大小超出安全上限", ErrBadRequest)
	}
	return nil
}

func sanitizeArchiveRelPath(raw string) (string, error) {
	if strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("%w: 归档路径含非法空字节", ErrBadRequest)
	}
	slash := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(slash, "/") || (len(slash) >= 2 && slash[1] == ':') {
		return "", fmt.Errorf("%w: 归档路径禁止绝对路径 %q", ErrBadRequest, raw)
	}
	trimmed := strings.TrimPrefix(slash, "./")
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: 归档路径禁止目录穿越 (..) %q", ErrBadRequest, raw)
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%w: 归档路径禁止目录穿越 %q", ErrBadRequest, raw)
	}
	return cleaned, nil
}

func unwrapSingleTopDir(extractDir string) string {
	entries, err := os.ReadDir(extractDir)
	if err != nil {
		return extractDir
	}
	var dirs []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") || e.Name() == "__MACOSX" {
			continue
		}
		if !e.IsDir() {
			return extractDir
		}
		dirs = append(dirs, filepath.Join(extractDir, e.Name()))
	}
	if len(dirs) == 1 {
		return dirs[0]
	}
	return extractDir
}

func loadOptionalJSONBytes(primaryDir, fallbackDir, filename string) []byte {
	for _, dir := range []string{primaryDir, fallbackDir} {
		if dir != "" {
			if raw, err := os.ReadFile(filepath.Join(dir, filename)); err == nil {
				return raw
			}
		}
	}
	return nil
}

func loadOptionalJSONMapStrict(primaryDir, fallbackDir, filename string) (map[string]interface{}, error) {
	if raw := loadOptionalJSONBytes(primaryDir, fallbackDir, filename); len(bytes.TrimSpace(raw)) > 0 {
		var m map[string]interface{}
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("%w: %s 格式非法: %v", ErrBadRequest, filename, err)
		}
		return m, nil
	}
	return nil, nil
}

func verifyManifestImageDecl(images []ParsedMarketImage, decl BundleManifestImage) error {
	ref := firstNonEmpty(strings.TrimSpace(decl.SourceImage), strings.TrimSpace(decl.Image))
	wantDig := strings.ToLower(strings.TrimSpace(firstNonEmpty(decl.Digest, decl.SHA256)))
	if ref == "" && wantDig == "" {
		return nil
	}
	if wantDig != "" && !strings.HasPrefix(wantDig, "sha256:") {
		wantDig = "sha256:" + wantDig
	}
	for _, img := range images {
		if ref != "" && !strings.EqualFold(img.SourceImage, ref) {
			continue
		}
		if wantDig != "" && !strings.EqualFold(img.Digest, wantDig) {
			return fmt.Errorf("%w: 镜像 %s 摘要校验不匹配（清单声明 %s，实际 %s）", ErrBadRequest, img.SourceImage, wantDig, img.Digest)
		}
		return nil
	}
	if ref != "" {
		return fmt.Errorf("%w: bundle 清单声明的镜像 %s 在离线包中缺失", ErrBadRequest, ref)
	}
	return nil
}

func discoverImageTars(rootDir, extractDir string) []string {
	seen, out := make(map[string]bool), []string(nil)
	for _, base := range []string{rootDir, extractDir} {
		for _, dir := range []string{filepath.Join(base, "images"), base} {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, e := range entries {
				p := filepath.Join(dir, e.Name())
				lower := strings.ToLower(p)
				if !e.IsDir() && (strings.HasSuffix(lower, ".tar") || strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz") || strings.HasSuffix(lower, ".tar.xz") || strings.HasSuffix(lower, ".txz")) && !seen[p] && isDockerOrOCITar(p) {
					seen[p] = true
					out = append(out, p)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

func loadChartFromTGZSafe(tgzPath string) (*chart.Chart, error) {
	maxChart := config.DefaultMarketMaxChartUncompressedBytes
	f, err := os.Open(tgzPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if isGzipArchiveFile(tgzPath) {
		gz, gerr := gzip.NewReader(f)
		if gerr != nil {
			return nil, gerr
		}
		n, cerr := io.Copy(io.Discard, io.LimitReader(gz, maxChart+1))
		_ = gz.Close()
		if cerr != nil {
			return nil, cerr
		}
		if n > maxChart {
			return nil, fmt.Errorf("Chart 压缩包解压大小超出上限 (%d MiB)", maxChart>>20)
		}
		if _, serr := f.Seek(0, io.SeekStart); serr != nil {
			return nil, serr
		}
	}
	return loader.LoadArchive(f)
}

// NormalizeChartToDeterministicTGZ 将 Helm Chart 规范化打包为确定性 .tgz（保留内部 files/*.sh 与子图，跳过顶层运维脚本）。
func NormalizeChartToDeterministicTGZ(ch *chart.Chart) ([]byte, error) {
	return NormalizeChartToDeterministicTGZFull(ch, true)
}

func computeChartTemplateDigest(ch *chart.Chart) string {
	return ComputeChartTemplateDigestFull(ch)
}

// ComputeNonImageValuesDigest 计算剥离镜像仓库/标签/摘要字段后的 values.yaml 规范化摘要。
func ComputeNonImageValuesDigest(valuesYAML string) string {
	var parsed interface{}
	if strings.TrimSpace(valuesYAML) != "" {
		_ = yaml.Unmarshal([]byte(valuesYAML), &parsed)
	}
	canonical, _ := json.Marshal(stripImageFields(parsed, false))
	return sha256Prefixed(canonical)
}

func stripImageFields(v interface{}, insideImageMap bool) interface{} {
	switch val := v.(type) {
	case map[string]interface{}:
		out := make(map[string]interface{}, len(val))
		_, hasRepo := val["repository"]
		_, hasTag := val["tag"]
		isImg := insideImageMap || (hasRepo && hasTag)
		for k, sub := range val {
			lk := strings.ToLower(k)
			if isImg && (lk == "registry" || lk == "repository" || lk == "tag" || lk == "digest") {
				continue
			}
			childImg := lk == "image" || lk == "images"
			if childImg {
				if _, isStr := sub.(string); isStr {
					continue
				}
			}
			out[k] = stripImageFields(sub, childImg)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(val))
		for i, item := range val {
			out[i] = stripImageFields(item, insideImageMap)
		}
		return out
	default:
		return val
	}
}

// nonNilStrings lives in agent_tools_inspection.go.
func sha256Prefixed(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func appendSingleImageAppVersionWarning(res *ParsedMarketBundle) {
	if res == nil || res.IsImageOnly || len(res.Images) == 0 {
		return
	}
	uniq := make(map[string]string)
	for _, img := range res.Images {
		uniq[img.ImageName+":"+img.ImageTag] = img.ImageTag
	}
	if len(uniq) == 1 {
		for _, tag := range uniq {
			if res.AppVersion != "" && tag != "" && res.AppVersion != tag {
				res.Warnings = append(res.Warnings, fmt.Sprintf("单镜像应用的 Chart appVersion (%s) 与主镜像 tag (%s) 不一致，建议保持一致以便追踪", res.AppVersion, tag))
			}
		}
	}
}

func compareSemVerDesc(a, b string) int {
	va, errA := semver.StrictNewVersion(strings.TrimSpace(a))
	vb, errB := semver.StrictNewVersion(strings.TrimSpace(b))
	if errA != nil || errB != nil {
		return strings.Compare(b, a)
	}
	if va.GreaterThan(vb) {
		return -1
	}
	if va.LessThan(vb) {
		return 1
	}
	return 0
}
func sortChartVersionsDesc(cvs []store.MarketChartVersion) {
	sort.Slice(cvs, func(i, j int) bool {
		if c := compareSemVerDesc(cvs[i].Version, cvs[j].Version); c != 0 {
			return c < 0
		}
		return cvs[i].CreatedAt.After(cvs[j].CreatedAt)
	})
}
func pickLatestChartVersion(cvs []store.MarketChartVersion) *store.MarketChartVersion {
	if len(cvs) == 0 {
		return nil
	}
	cp := append([]store.MarketChartVersion(nil), cvs...)
	sortChartVersionsDesc(cp)
	for i := range cp {
		if cp[i].Status != "deprecated" {
			return &cp[i]
		}
	}
	return &cp[0]
}
