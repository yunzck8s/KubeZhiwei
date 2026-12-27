package service

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/partial"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

const (
	maxSeekableImageTarEntries   = 8192
	maxCompressedImageTarEntries = 2048
)

func isHexSHA256String(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

func isLegacyDockerSaveEntry(clean string) bool {
	if len(clean) == 69 && strings.HasSuffix(clean, ".json") && isHexSHA256String(clean[:64]) {
		return true
	}
	slash := strings.IndexByte(clean, '/')
	if slash == 64 && isHexSHA256String(clean[:64]) {
		rest := clean[65:]
		return rest == "layer.tar" || rest == "VERSION" || rest == "json"
	}
	return false
}

func isDockerOrOCITar(archivePath string) bool {
	f, err := os.Open(archivePath)
	if err != nil {
		return false
	}
	defer f.Close()

	var magic [6]byte
	n, _ := io.ReadFull(f, magic[:])
	head := magic[:n]
	if _, serr := f.Seek(0, io.SeekStart); serr != nil {
		return false
	}

	compressed := isGzipMagic(head) || isXZMagic(head)
	var tr *tar.Reader
	var lr *io.LimitedReader
	maxEntries := maxSeekableImageTarEntries
	if !compressed {
		// Uncompressed *os.File implements io.ReadSeeker so archive/tar discards multi-GiB blobs via Seek in <1ms.
		tr = tar.NewReader(f)
	} else {
		decomp, cleanup, derr := wrapArchiveDecompressReader(f)
		if derr != nil {
			return false
		}
		defer cleanup()
		lr = &io.LimitedReader{R: decomp, N: maxBundleInspectBytes}
		tr = tar.NewReader(lr)
		maxEntries = maxCompressedImageTarEntries
	}

	var hasManifest, hasOCI, hasImageLayoutPrefix, hasBundleOrChart bool
	var reachedEOF, truncated bool
	for i := 0; i < maxEntries; i++ {
		hdr, err := tr.Next()
		if err == io.EOF {
			reachedEOF = true
			if lr != nil && lr.N == 0 {
				truncated = true
			}
			break
		}
		if err != nil {
			if lr != nil && lr.N == 0 && errors.Is(err, io.ErrUnexpectedEOF) {
				truncated = true
				break
			}
			return false
		}
		clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(hdr.Name, "\\", "/"), "./"))
		base := path.Base(clean)
		hasManifest = hasManifest || clean == "manifest.json"
		hasOCI = hasOCI || clean == "oci-layout"
		hasImageLayoutPrefix = hasImageLayoutPrefix || clean == "index.json" || clean == "repositories" ||
			strings.HasPrefix(clean, "blobs/sha256/") || isLegacyDockerSaveEntry(clean)
		hasBundleOrChart = hasBundleOrChart || base == "Chart.yaml" || base == "bundle.yaml" || base == "bundle.yml" || base == "bundle.json"
		if hasBundleOrChart {
			return false
		}
	}
	if !reachedEOF && !truncated {
		truncated = true
	}
	if hasManifest || hasOCI {
		return true
	}
	return truncated && hasImageLayoutPrefix
}

func looksLikeContainerImageTarStream(head []byte) bool {
	tr := tar.NewReader(bytes.NewReader(head))
	var hasImgMeta, hasImgBlob, hasBundleOrChart bool
	for i := 0; i < 64; i++ {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(hdr.Name, "\\", "/"), "./"))
		base := path.Base(clean)
		if clean == "manifest.json" || clean == "oci-layout" || clean == "index.json" {
			hasImgMeta = true
		}
		if strings.HasPrefix(clean, "blobs/sha256/") || clean == "repositories" || isLegacyDockerSaveEntry(clean) {
			hasImgBlob = true
		}
		if base == "Chart.yaml" || base == "bundle.yaml" || base == "bundle.yml" || base == "bundle.json" {
			hasBundleOrChart = true
		}
	}
	return !hasBundleOrChart && (hasImgMeta || hasImgBlob)
}

// ComputeFileSHA256 流式计算文件 SHA-256 小写十六进制摘要（不将整文件载入内存）。
// ComputeFileSHA256 流式计算文件 SHA-256 小写十六进制摘要（不将整文件载入内存）。
func ComputeFileSHA256(filePath string) (string, error) {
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

// OpenDecompressedImageTar 若归档为 gzip/xz 压缩（.tar.gz/.tgz/.tar.xz/.txz），按安全解压上限流式解压至临时 .tar 并返回清理函数；否则直接返回原路径。
func OpenDecompressedImageTar(tarPath string) (string, func(), error) {
	if !isGzipArchiveFile(tarPath) && !isXZArchiveFile(tarPath) {
		return tarPath, func() {}, nil
	}
	tmpTar, err := decompressArchiveToTempFile(tarPath)
	if err != nil {
		return "", func() {}, err
	}
	return tmpTar, func() { _ = os.Remove(tmpTar) }, nil
}

// ParseImageTar 使用 go-containerregistry 解析 Docker save / Docker 25+ OCI tar 与纯 OCI layout tar（兼容 .tar/.tar.gz/.tgz/.tar.xz/.txz）。
func ParseImageTar(tarPath string) ([]ParsedMarketImage, error) {
	st, err := os.Stat(tarPath)
	if err != nil {
		return nil, err
	}
	tarSHA256, err := ComputeFileSHA256(tarPath)
	if err != nil {
		return nil, fmt.Errorf("计算镜像归档 SHA-256 失败: %w", err)
	}
	effPath, cleanup, err := OpenDecompressedImageTar(tarPath)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	opener := func() (io.ReadCloser, error) { return os.Open(effPath) }
	manifest, err := tarball.LoadManifest(opener)
	if err == nil && len(manifest) > 0 {
		out := make([]ParsedMarketImage, 0, len(manifest))
		for _, desc := range manifest {
			if len(desc.RepoTags) == 0 {
				if len(manifest) > 1 {
					return nil, errors.New("多镜像归档包含缺少 RepoTags 的条目，无法唯一定位镜像")
				}
				img, ierr := tarball.Image(opener, nil)
				if ierr != nil {
					return nil, fmt.Errorf("加载无标签镜像失败: %w", ierr)
				}
				out = append(out, buildParsedImage("unknown:latest", img, tarPath, st.Size(), tarSHA256))
				continue
			}
			for _, rt := range desc.RepoTags {
				tagObj, terr := name.NewTag(rt, name.WeakValidation)
				if terr != nil {
					return nil, fmt.Errorf("解析镜像标签 %q 失败: %w", rt, terr)
				}
				img, ierr := tarball.Image(opener, &tagObj)
				if ierr != nil {
					return nil, fmt.Errorf("加载镜像 %q 失败: %w", rt, ierr)
				}
				out = append(out, buildParsedImage(rt, img, tarPath, st.Size(), tarSHA256))
			}
		}
		return out, nil
	}
	ociImgs, ociFound, ociErr := parseOCILayoutImageTar(effPath, tarPath, st.Size(), tarSHA256)
	if ociFound {
		return ociImgs, ociErr
	}
	if err != nil {
		return nil, fmt.Errorf("读取镜像 manifest.json 失败: %w", err)
	}
	return nil, errors.New("镜像 tar manifest.json 为空")
}

func extractOCIImageRefAnnotation(ann map[string]string) string {
	return firstNonEmpty(strings.TrimSpace(ann["io.containerd.image.name"]), strings.TrimSpace(ann["org.opencontainers.image.ref.name"]))
}

func hasExplicitImageTag(ref string) bool {
	lastColon, lastSlash := strings.LastIndex(ref, ":"), strings.LastIndex(ref, "/")
	return lastColon > lastSlash && lastColon < len(ref)-1
}

func parseOCILayoutImageTar(effTarPath, origTarPath string, tarSize int64, tarSHA256 string) ([]ParsedMarketImage, bool, error) {
	tmpDir, err := os.MkdirTemp("", "kubea-oci-layout-*")
	if err != nil {
		return nil, true, err
	}
	defer os.RemoveAll(tmpDir)
	if err := extractBundleSafe(effTarPath, tmpDir); err != nil {
		return nil, false, err
	}
	ociRoot := unwrapSingleTopDir(tmpDir)
	if st, serr := os.Stat(filepath.Join(ociRoot, "oci-layout")); serr != nil || st.IsDir() {
		return nil, false, nil
	}
	lp, err := layout.FromPath(ociRoot)
	if err != nil {
		return nil, true, fmt.Errorf("读取 OCI layout index.json 失败: %w", err)
	}
	ii, err := lp.ImageIndex()
	if err != nil {
		return nil, true, err
	}
	idxManifest, err := ii.IndexManifest()
	if err != nil {
		return nil, true, fmt.Errorf("解析 OCI index.json 失败: %w", err)
	}
	if idxManifest == nil || len(idxManifest.Manifests) == 0 {
		return nil, true, errors.New("OCI 镜像 index.json 为空")
	}
	out := make([]ParsedMarketImage, 0, len(idxManifest.Manifests))
	for _, desc := range idxManifest.Manifests {
		ref := extractOCIImageRefAnnotation(desc.Annotations)
		if ref == "" || !hasExplicitImageTag(ref) {
			return nil, true, fmt.Errorf("OCI 镜像条目 %s 缺少有效的名称/标签注解 (io.containerd.image.name / org.opencontainers.image.ref.name)", desc.Digest)
		}
		if _, terr := name.NewTag(ref, name.WeakValidation); terr != nil {
			return nil, true, fmt.Errorf("解析 OCI 镜像注解 %q 失败: %w", ref, terr)
		}
		if desc.MediaType.IsIndex() {
			childIdx, cerr := ii.ImageIndex(desc.Digest)
			if cerr != nil {
				return nil, true, fmt.Errorf("加载 OCI 子索引 %q 失败: %w", ref, cerr)
			}
			childManifest, merr := childIdx.IndexManifest()
			if merr != nil {
				return nil, true, merr
			}
			idxDigest := desc.Digest.String()
			for _, cdesc := range childManifest.Manifests {
				if !cdesc.MediaType.IsImage() || (cdesc.Platform != nil && cdesc.Platform.Architecture == "unknown") {
					continue
				}
				childRef := firstNonEmpty(extractOCIImageRefAnnotation(cdesc.Annotations), ref)
				img, ierr := childIdx.Image(cdesc.Digest)
				if ierr != nil {
					return nil, true, fmt.Errorf("加载 OCI 多架构镜像 %q 失败: %w", childRef, ierr)
				}
				parsedImg := buildParsedImage(childRef, img, origTarPath, tarSize, tarSHA256)
				parsedImg.IndexDigest = idxDigest
				out = append(out, parsedImg)
			}
			continue
		}
		img, ierr := ii.Image(desc.Digest)
		if ierr != nil {
			return nil, true, fmt.Errorf("加载 OCI 镜像 %q 失败: %w", ref, ierr)
		}
		out = append(out, buildParsedImage(ref, img, origTarPath, tarSize, tarSHA256))
	}
	if len(out) == 0 {
		return nil, true, errors.New("OCI 镜像 index.json 未包含有效镜像条目")
	}
	return out, true, nil
}

// LoadImageFromTarSmart 智能加载离线镜像 tar（兼容 .tar/.tar.gz/.tgz/.tar.xz/.txz，支持 Docker manifest.json 与纯 OCI layout 回退）。
func LoadImageFromTarSmart(tarPath, sourceImage string) (v1.Image, error) {
	return LoadImageFromTarForArtifact(tarPath, sourceImage, "", "")
}

// LoadImageFromTarForArtifact 按制品的 sourceImage、摘要与架构精确加载离线镜像 tar（禁止盲目回退 amd64）。
func LoadImageFromTarForArtifact(tarPath, sourceImage, wantDigest, wantArch string) (v1.Image, error) {
	if strings.TrimSpace(tarPath) == "" {
		return nil, errors.New("镜像归档路径不能为空")
	}
	opener := newSmartTarOpener(tarPath)
	if manifest, merr := tarball.LoadManifest(opener); merr == nil && len(manifest) > 0 {
		var img v1.Image
		var loadErr error
		if strings.TrimSpace(sourceImage) != "" {
			if tag, err := name.NewTag(sourceImage, name.WeakValidation); err == nil {
				img, loadErr = tarball.Image(opener, &tag)
			} else {
				loadErr = err
			}
		} else {
			img, loadErr = tarball.Image(opener, nil)
		}
		if loadErr != nil && len(manifest) == 1 {
			img, loadErr = tarball.Image(opener, nil)
		}
		if loadErr != nil {
			return nil, loadErr
		}
		if err := verifyLoadedImageArtifact(img, sourceImage, wantDigest, wantArch); err != nil {
			return nil, err
		}
		return img, nil
	}
	img, err := loadOCIImageFromTarOpener(opener, sourceImage, wantDigest, wantArch)
	if err != nil {
		return nil, err
	}
	if err := verifyLoadedImageArtifact(img, sourceImage, wantDigest, wantArch); err != nil {
		return nil, err
	}
	return img, nil
}

// LoadOCIImageIndexFromTar 从纯 OCI layout 归档中精确加载多架构 OCI ImageIndex 并校验索引摘要。
func LoadOCIImageIndexFromTar(tarPath, sourceImage, wantIndexDigest string) (v1.ImageIndex, error) {
	if strings.TrimSpace(tarPath) == "" {
		return nil, errors.New("镜像归档路径不能为空")
	}
	opener := newSmartTarOpener(tarPath)
	idx, err := readOCIRootIndexManifest(opener)
	if err != nil {
		return nil, err
	}
	picked := pickOCISubIndexDescriptor(idx.Manifests, sourceImage, wantIndexDigest)
	if picked == nil {
		return nil, fmt.Errorf("OCI 归档中未找到匹配的多架构索引 (image=%q, index_digest=%q)", sourceImage, wantIndexDigest)
	}
	loaded, err := loadOCITarIndexByDescriptor(opener, *picked)
	if err != nil {
		return nil, err
	}
	if want := strings.TrimSpace(wantIndexDigest); want != "" {
		d, derr := loaded.Digest()
		if derr != nil {
			return nil, fmt.Errorf("计算 OCI 索引摘要失败: %w", derr)
		}
		if !strings.EqualFold(d.String(), want) {
			return nil, fmt.Errorf("OCI 索引摘要不匹配: 期望 %s, 实际 %s", want, d.String())
		}
	}
	return loaded, nil
}

func verifyLoadedImageArtifact(img v1.Image, sourceImage, wantDigest, wantArch string) error {
	if img == nil {
		return errors.New("加载的镜像实例为空")
	}
	if want := strings.TrimSpace(wantDigest); want != "" {
		d, err := img.Digest()
		if err != nil {
			return fmt.Errorf("计算镜像 %s 摘要失败: %w", sourceImage, err)
		}
		if !strings.EqualFold(d.String(), want) {
			return fmt.Errorf("镜像 %s 摘要不匹配: 期望 %s, 实际 %s", sourceImage, want, d.String())
		}
	}
	if wantA := strings.TrimSpace(wantArch); wantA != "" {
		cfg, err := img.ConfigFile()
		if err == nil && cfg != nil {
			gotArch := strings.TrimSpace(cfg.Architecture)
			if gotArch != "" && !strings.EqualFold(gotArch, wantA) {
				return fmt.Errorf("镜像 %s 架构不匹配: 期望 %s, 实际 %s", sourceImage, wantA, gotArch)
			}
		}
	}
	return nil
}

type smartTarReadCloser struct {
	io.Reader
	closeFn func() error
}

func (c *smartTarReadCloser) Close() error { return c.closeFn() }

func newSmartTarOpener(tarPath string) tarball.Opener {
	return func() (io.ReadCloser, error) {
		f, err := os.Open(tarPath)
		if err != nil {
			return nil, err
		}
		decomp, cleanup, derr := wrapArchiveDecompressReader(f)
		if derr != nil {
			_ = f.Close()
			return nil, derr
		}
		return &smartTarReadCloser{
			Reader: decomp,
			closeFn: func() error {
				cleanup()
				return f.Close()
			},
		}, nil
	}
}

func readTarEntriesFromOpener(opener tarball.Opener, targets map[string]bool) (map[string][]byte, error) {
	rc, err := opener()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	tr := tar.NewReader(rc)
	found := make(map[string][]byte, len(targets))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(hdr.Name, "\\", "/"), "./"))
		for t := range targets {
			if clean == t || strings.HasSuffix(clean, "/"+t) {
				b, rerr := io.ReadAll(io.LimitReader(tr, 32<<20))
				if rerr != nil {
					return nil, rerr
				}
				found[t] = b
				if len(found) == len(targets) {
					return found, nil
				}
			}
		}
	}
	return found, nil
}

func openTarEntryFromOpener(opener tarball.Opener, targetRel string) (io.ReadCloser, error) {
	rc, err := opener()
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(rc)
	for {
		hdr, err := tr.Next()
		if err != nil {
			_ = rc.Close()
			if err == io.EOF {
				return nil, fmt.Errorf("OCI 归档缺少条目 %s", targetRel)
			}
			return nil, err
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != tar.TypeRegA {
			continue
		}
		clean := path.Clean(strings.TrimPrefix(strings.ReplaceAll(hdr.Name, "\\", "/"), "./"))
		if clean == targetRel || strings.HasSuffix(clean, "/"+targetRel) {
			return &smartTarReadCloser{Reader: tr, closeFn: rc.Close}, nil
		}
	}
}

func ociBlobRelPath(h v1.Hash) string {
	return path.Join("blobs", h.Algorithm, h.Hex)
}

func readOCIRootIndexManifest(opener tarball.Opener) (*v1.IndexManifest, error) {
	files, err := readTarEntriesFromOpener(opener, map[string]bool{"oci-layout": true, "index.json": true})
	if err != nil {
		return nil, err
	}
	if _, ok := files["oci-layout"]; !ok || len(files["index.json"]) == 0 {
		return nil, errors.New("镜像归档缺少 manifest.json 与有效的 OCI layout (oci-layout/index.json)")
	}
	var idx v1.IndexManifest
	if err := json.Unmarshal(files["index.json"], &idx); err != nil {
		return nil, fmt.Errorf("解析 OCI index.json 失败: %w", err)
	}
	if len(idx.Manifests) == 0 {
		return nil, errors.New("OCI index.json 为空")
	}
	return &idx, nil
}

func loadOCITarImageByDescriptor(opener tarball.Opener, desc v1.Descriptor) (v1.Image, error) {
	manRel := ociBlobRelPath(desc.Digest)
	manMap, err := readTarEntriesFromOpener(opener, map[string]bool{manRel: true})
	if err != nil || len(manMap[manRel]) == 0 {
		return nil, fmt.Errorf("读取 OCI manifest %s 失败: %v", manRel, err)
	}
	var man v1.Manifest
	if err := json.Unmarshal(manMap[manRel], &man); err != nil {
		return nil, fmt.Errorf("解析 OCI manifest 失败: %w", err)
	}
	cfgRel := ociBlobRelPath(man.Config.Digest)
	cfgMap, err := readTarEntriesFromOpener(opener, map[string]bool{cfgRel: true})
	if err != nil || len(cfgMap[cfgRel]) == 0 {
		return nil, fmt.Errorf("读取 OCI config %s 失败: %v", cfgRel, err)
	}
	mt := desc.MediaType
	if mt == "" {
		mt = types.OCIManifestSchema1
	}
	return partial.CompressedToImage(&ociTarImageCore{
		opener: opener, mediaType: mt, rawManifest: manMap[manRel], rawConfig: cfgMap[cfgRel], manifest: &man,
	})
}

func loadOCITarIndexByDescriptor(opener tarball.Opener, desc v1.Descriptor) (v1.ImageIndex, error) {
	subRel := ociBlobRelPath(desc.Digest)
	subMap, err := readTarEntriesFromOpener(opener, map[string]bool{subRel: true})
	if err != nil || len(subMap[subRel]) == 0 {
		return nil, fmt.Errorf("读取 OCI 子索引 %s 失败: %v", subRel, err)
	}
	var subIdx v1.IndexManifest
	if err := json.Unmarshal(subMap[subRel], &subIdx); err != nil {
		return nil, fmt.Errorf("解析 OCI 子索引 %s 失败: %w", subRel, err)
	}
	mt := desc.MediaType
	if mt == "" {
		mt = types.OCIImageIndex
	}
	return &ociTarIndexCore{
		opener:      opener,
		mediaType:   mt,
		rawManifest: subMap[subRel],
		manifest:    &subIdx,
	}, nil
}

func loadOCIImageFromTarOpener(opener tarball.Opener, sourceImage, wantDigest, wantArch string) (v1.Image, error) {
	idx, err := readOCIRootIndexManifest(opener)
	if err != nil {
		return nil, err
	}
	candidates := matchingOCITopDescriptors(idx.Manifests, sourceImage)
	if len(candidates) == 0 {
		return nil, fmt.Errorf("OCI 归档中未找到匹配镜像 %q", sourceImage)
	}
	var directImages []v1.Descriptor
	for _, cand := range candidates {
		if cand.MediaType.IsIndex() {
			subRel := ociBlobRelPath(cand.Digest)
			subMap, serr := readTarEntriesFromOpener(opener, map[string]bool{subRel: true})
			if serr != nil || len(subMap[subRel]) == 0 {
				return nil, fmt.Errorf("读取 OCI 子索引 %s 失败: %v", subRel, serr)
			}
			var subIdx v1.IndexManifest
			if jerr := json.Unmarshal(subMap[subRel], &subIdx); jerr != nil {
				return nil, jerr
			}
			if picked := pickOCIPlatformDescriptor(opener, subIdx.Manifests, wantDigest, wantArch); picked != nil {
				return loadOCITarImageByDescriptor(opener, *picked)
			}
			continue
		}
		if cand.MediaType.IsImage() {
			directImages = append(directImages, cand)
		}
	}
	if len(directImages) > 0 {
		if picked := pickOCIPlatformDescriptor(opener, directImages, wantDigest, wantArch); picked != nil {
			return loadOCITarImageByDescriptor(opener, *picked)
		}
	}
	if strings.TrimSpace(wantDigest) != "" {
		return nil, fmt.Errorf("OCI 归档中未找到摘要为 %s 的镜像 %q", wantDigest, sourceImage)
	}
	if strings.TrimSpace(wantArch) != "" {
		return nil, fmt.Errorf("OCI 归档中未找到架构为 %s 的镜像 %q", wantArch, sourceImage)
	}
	return nil, errors.New("OCI 子索引未包含有效镜像清单")
}

func matchingOCITopDescriptors(descs []v1.Descriptor, sourceImage string) []v1.Descriptor {
	want := strings.TrimSpace(sourceImage)
	if want == "" {
		return descs
	}
	_, wantName, wantTag := SplitImageRef(want)
	var out []v1.Descriptor
	for _, d := range descs {
		ref := extractOCIImageRefAnnotation(d.Annotations)
		if strings.EqualFold(ref, want) {
			out = append(out, d)
			continue
		}
		_, n, t := SplitImageRef(ref)
		if n == wantName && t == wantTag {
			out = append(out, d)
		}
	}
	return out
}

func pickOCISubIndexDescriptor(descs []v1.Descriptor, sourceImage, wantIndexDigest string) *v1.Descriptor {
	wantDig := strings.TrimSpace(wantIndexDigest)
	if wantDig != "" {
		for i := range descs {
			if descs[i].MediaType.IsIndex() && strings.EqualFold(descs[i].Digest.String(), wantDig) {
				return &descs[i]
			}
		}
		return nil
	}
	candidates := matchingOCITopDescriptors(descs, sourceImage)
	for i := range candidates {
		if candidates[i].MediaType.IsIndex() {
			return &candidates[i]
		}
	}
	return nil
}

func isValidOCIImageDescriptor(d v1.Descriptor) bool {
	return d.MediaType.IsImage() && (d.Platform == nil || d.Platform.Architecture != "unknown")
}

func readOCIDescriptorArch(opener tarball.Opener, d v1.Descriptor) string {
	if d.Platform != nil && strings.TrimSpace(d.Platform.Architecture) != "" {
		return strings.TrimSpace(d.Platform.Architecture)
	}
	img, err := loadOCITarImageByDescriptor(opener, d)
	if err != nil {
		return ""
	}
	cfg, err := img.ConfigFile()
	if err != nil || cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfg.Architecture)
}

func pickOCIPlatformDescriptor(opener tarball.Opener, descs []v1.Descriptor, wantDigest, wantArch string) *v1.Descriptor {
	wantDig := strings.TrimSpace(wantDigest)
	if wantDig != "" {
		for i := range descs {
			if isValidOCIImageDescriptor(descs[i]) && strings.EqualFold(descs[i].Digest.String(), wantDig) {
				return &descs[i]
			}
		}
		return nil
	}
	wantA := strings.TrimSpace(wantArch)
	if wantA != "" {
		for i := range descs {
			if !isValidOCIImageDescriptor(descs[i]) {
				continue
			}
			if arch := readOCIDescriptorArch(opener, descs[i]); arch != "" && strings.EqualFold(arch, wantA) {
				return &descs[i]
			}
		}
		return nil
	}
	var fallback *v1.Descriptor
	for i := range descs {
		if !isValidOCIImageDescriptor(descs[i]) {
			continue
		}
		if fallback == nil {
			fallback = &descs[i]
		}
		if descs[i].Platform != nil && descs[i].Platform.OS == "linux" && descs[i].Platform.Architecture == "amd64" {
			return &descs[i]
		}
	}
	return fallback
}

type ociTarIndexCore struct {
	opener      tarball.Opener
	mediaType   types.MediaType
	rawManifest []byte
	manifest    *v1.IndexManifest
}

func (c *ociTarIndexCore) MediaType() (types.MediaType, error) { return c.mediaType, nil }
func (c *ociTarIndexCore) Digest() (v1.Hash, error) {
	h, _, err := v1.SHA256(bytes.NewReader(c.rawManifest))
	return h, err
}
func (c *ociTarIndexCore) Size() (int64, error)                    { return int64(len(c.rawManifest)), nil }
func (c *ociTarIndexCore) IndexManifest() (*v1.IndexManifest, error) { return c.manifest, nil }
func (c *ociTarIndexCore) RawManifest() ([]byte, error)            { return c.rawManifest, nil }
func (c *ociTarIndexCore) Image(h v1.Hash) (v1.Image, error) {
	for _, d := range c.manifest.Manifests {
		if d.Digest == h && !d.MediaType.IsIndex() {
			return loadOCITarImageByDescriptor(c.opener, d)
		}
	}
	return nil, fmt.Errorf("OCI 索引中未找到子镜像 %s", h)
}
func (c *ociTarIndexCore) ImageIndex(h v1.Hash) (v1.ImageIndex, error) {
	for _, d := range c.manifest.Manifests {
		if d.Digest == h && d.MediaType.IsIndex() {
			return loadOCITarIndexByDescriptor(c.opener, d)
		}
	}
	return nil, fmt.Errorf("OCI 索引中未找到子索引 %s", h)
}

type ociTarImageCore struct {
	opener      tarball.Opener
	mediaType   types.MediaType
	rawManifest []byte
	rawConfig   []byte
	manifest    *v1.Manifest
}

func (c *ociTarImageCore) MediaType() (types.MediaType, error) { return c.mediaType, nil }
func (c *ociTarImageCore) RawManifest() ([]byte, error)        { return c.rawManifest, nil }
func (c *ociTarImageCore) RawConfigFile() ([]byte, error)      { return c.rawConfig, nil }
func (c *ociTarImageCore) LayerByDigest(h v1.Hash) (partial.CompressedLayer, error) {
	if h == c.manifest.Config.Digest {
		return &ociTarBlobLayer{opener: c.opener, desc: c.manifest.Config}, nil
	}
	for _, l := range c.manifest.Layers {
		if l.Digest == h {
			return &ociTarBlobLayer{opener: c.opener, desc: l}, nil
		}
	}
	return nil, fmt.Errorf("OCI manifest 中未找到层 %s", h)
}

type ociTarBlobLayer struct {
	opener tarball.Opener
	desc   v1.Descriptor
}

func (l *ociTarBlobLayer) Digest() (v1.Hash, error)            { return l.desc.Digest, nil }
func (l *ociTarBlobLayer) Size() (int64, error)                { return l.desc.Size, nil }
func (l *ociTarBlobLayer) MediaType() (types.MediaType, error) { return l.desc.MediaType, nil }
func (l *ociTarBlobLayer) Compressed() (io.ReadCloser, error) {
	return openTarEntryFromOpener(l.opener, ociBlobRelPath(l.desc.Digest))
}

func buildParsedImage(repoTag string, img v1.Image, tarPath string, tarSize int64, tarSHA256 string) ParsedMarketImage {
	registryRepo, imageName, imageTag := SplitImageRef(repoTag)
	arch, osName := "amd64", "linux"
	if cfg, err := img.ConfigFile(); err == nil && cfg != nil {
		arch, osName = firstNonEmpty(strings.TrimSpace(cfg.Architecture), arch), firstNonEmpty(strings.TrimSpace(cfg.OS), osName)
	}
	digestStr := ""
	if d, err := img.Digest(); err == nil {
		digestStr = d.String()
	}
	return ParsedMarketImage{
		SourceImage: repoTag, RegistryRepo: registryRepo, ImageName: imageName, ImageTag: imageTag,
		Arch: arch, OS: osName, Digest: digestStr, TarSHA256: tarSHA256,
		TarFilePath: tarPath, TarFileName: filepath.Base(tarPath), TarSize: tarSize,
	}
}

func decompressArchiveToTempFile(archivePath string) (string, error) {
	in, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer in.Close()
	decomp, cleanup, err := wrapArchiveDecompressReader(in)
	if err != nil {
		return "", err
	}
	defer cleanup()
	tmp, err := os.CreateTemp("", "kubea-img-tar-*.tar")
	if err != nil {
		return "", err
	}
	maxBytes := effectiveMaxBundleBytes()
	n, err := io.CopyBuffer(tmp, io.LimitReader(decomp, maxBytes+1), make([]byte, bundleCopyBufferSize))
	closeErr := tmp.Close()
	if err != nil {
		_ = os.Remove(tmp.Name())
		return "", err
	}
	if closeErr != nil {
		_ = os.Remove(tmp.Name())
		return "", closeErr
	}
	if n > maxBytes {
		_ = os.Remove(tmp.Name())
		return "", fmt.Errorf("%w: 镜像归档解压大小超出安全上限", ErrBadRequest)
	}
	return tmp.Name(), nil
}
