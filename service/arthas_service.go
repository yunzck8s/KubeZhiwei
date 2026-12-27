package service

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	v1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/remotecommand"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/yunzck8s/KubeZhiwei/config"
)

var Arthas arthas

type arthas struct{}

// ArthasVersion 描述一个服务端预置的 Arthas 发行包
type ArthasVersion struct {
	Version     string `json:"version"`
	Size        int64  `json:"size"` // 压缩包字节数
	Recommended bool   `json:"recommended"`
}

// 预置包文件名约定：arthas-<version>.tar.gz，version 形如 3.7.2
var pkgNameRe = regexp.MustCompile(`^arthas-([0-9]+(?:\.[0-9]+)*)\.tar\.gz$`)

// 目标目录：绝对路径，仅允许 字母数字 . _ - / ，且不得包含 ..（防注入/穿越）
var targetDirRe = regexp.MustCompile(`^/[A-Za-z0-9._/-]+$`)

// ListVersions 返回服务端预置的 Arthas 版本列表（按版本号降序，最高版本标记为推荐）
func (a *arthas) ListVersions() ([]ArthasVersion, error) {
	return scanVersions(config.ArthasDir)
}

// scanVersions 扫描指定目录下的 arthas-<version>.tar.gz，解析并排序
func scanVersions(dir string) ([]ArthasVersion, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []ArthasVersion{}, nil // 目录尚未配置预置包时，返回空列表而非错误
		}
		return nil, err
	}
	out := make([]ArthasVersion, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		m := pkgNameRe.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, ArthasVersion{Version: m[1], Size: info.Size()})
	}
	sort.Slice(out, func(i, j int) bool { return compareVersion(out[i].Version, out[j].Version) > 0 })
	if len(out) > 0 {
		out[0].Recommended = true
	}
	return out, nil
}

// compareVersion 比较两个点分版本号，返回 >0 / 0 / <0
func compareVersion(a, b string) int {
	as, bs := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		var ai, bi int
		if i < len(as) {
			ai, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bi, _ = strconv.Atoi(bs[i])
		}
		if ai != bi {
			return ai - bi
		}
	}
	return 0
}

// resolvePackage 把 version 映射为已知预置包的本地路径，绝不用原始入参拼路径（防穿越）
func resolvePackage(dir, version string) (string, int64, error) {
	if strings.ContainsAny(version, "/\\") || strings.Contains(version, "..") {
		return "", 0, fmt.Errorf("非法版本号: %q", version)
	}
	versions, err := scanVersions(dir)
	if err != nil {
		return "", 0, err
	}
	for _, v := range versions {
		if v.Version == version {
			return filepath.Join(dir, "arthas-"+version+".tar.gz"), v.Size, nil
		}
	}
	return "", 0, fmt.Errorf("未找到 Arthas 版本: %s", version)
}

// validateTargetDir 校验容器内目标目录，防止 shell 注入与路径穿越
func validateTargetDir(dir string) error {
	if !targetDirRe.MatchString(dir) {
		return fmt.Errorf("目标目录非法（须为绝对路径，仅允许字母数字 . _ - /）: %q", dir)
	}
	if strings.Contains(dir, "..") {
		return fmt.Errorf("目标目录不得包含 ..: %q", dir)
	}
	return nil
}

// countingReader 包裹底层 reader，按读取进度回调上报已传输字节数
type countingReader struct {
	r        io.Reader
	sent     int64
	total    int64
	onUpdate func(sent, total int64)
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if n > 0 {
		c.sent += int64(n)
		if c.onUpdate != nil {
			c.onUpdate(c.sent, c.total)
		}
	}
	return n, err
}

// UploadToPod 把服务端预置的 arthas-<version>.tar.gz 流式推送进容器并解压到 targetDir。
// onProgress 在流式过程中按读取块回调（节流由调用方按时间处理）。
func (a *arthas) UploadToPod(cluster, namespace, podName, containerName, targetDir, version string,
	onProgress func(sent, total int64)) error {
	if err := validateTargetDir(targetDir); err != nil {
		return err
	}
	pkgPath, size, err := resolvePackage(config.ArthasDir, version)
	if err != nil {
		return err
	}

	client, err := K8s.GetClient(cluster)
	if err != nil {
		return err
	}
	restConf, err := K8s.GetRestConfig(cluster)
	if err != nil {
		return err
	}

	f, err := os.Open(pkgPath)
	if err != nil {
		return fmt.Errorf("打开预置包失败: %w", err)
	}
	defer f.Close()
	stdin := &countingReader{r: f, total: size, onUpdate: onProgress}

	cmd := fmt.Sprintf("mkdir -p %s && tar -xzf - -C %s", targetDir, targetDir)
	req := client.CoreV1().RESTClient().Post().
		Resource("pods").
		Name(podName).
		Namespace(namespace).
		SubResource("exec").
		VersionedParams(&v1.PodExecOptions{
			Container: containerName,
			Command:   []string{"sh", "-c", cmd},
			Stdin:     true,
			Stdout:    true,
			Stderr:    true,
			TTY:       false,
		}, scheme.ParameterCodec)

	executor, err := remotecommand.NewSPDYExecutor(restConf, "POST", req.URL())
	if err != nil {
		return err
	}
	var stderr strings.Builder
	err = executor.Stream(remotecommand.StreamOptions{
		Stdin:  stdin,
		Stdout: io.Discard,
		Stderr: &stderr,
		Tty:    false,
	})
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("容器内解压失败: %s (%v)", msg, err)
		}
		return fmt.Errorf("推送 Arthas 失败: %w", err)
	}
	return nil
}

// Command 返回在容器内启动 Arthas 的建议命令
func (a *arthas) Command(targetDir string) string {
	return fmt.Sprintf("cd %s && java -jar arthas-boot.jar", targetDir)
}
