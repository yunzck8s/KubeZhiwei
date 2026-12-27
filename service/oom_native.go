package service

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/yunzck8s/KubeZhiwei/internal/hprof"
	"github.com/yunzck8s/KubeZhiwei/model"

	"github.com/minio/minio-go/v7"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

const heapCollector = "kubea-oom-collector"
const heapTool = "/usr/local/bin/kubea-oom-collector"

// The Helm /tmp volume is shared by all jobs in a replica. A volume sizeLimit
// is not reflected in statfs, so check both the configured budget and disk.
var dumpStaging = make(chan struct{}, 1)

func reserveDumpSpace(ctx context.Context, n int64) (func(), error) {
	raw := strings.TrimSpace(os.Getenv("KUBEA_OOM_STAGING_LIMIT"))
	if raw == "" {
		raw = "16Gi"
	}
	limit, err := resource.ParseQuantity(raw)
	if err != nil || n <= 0 || n > limit.Value() {
		return nil, fmt.Errorf("堆文件超出暂存容量限制")
	}
	select {
	case dumpStaging <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	release := func() { <-dumpStaging }
	if !hasDumpSpace(n) {
		release()
		return nil, fmt.Errorf("暂存磁盘空间不足")
	}
	return release, nil
}

type heapIdentityKey struct{}
type heapStatus struct {
	identity   string
	state, key string
	size       int64
}

func parseHeapStatus(s string) (heapStatus, error) {
	fields := strings.Fields(s)
	if len(fields) == 1 && fields[0] == "absent" {
		return heapStatus{state: "absent"}, nil
	}
	invalid := fmt.Errorf("采集容器返回无效文件状态")
	if len(fields) != 3 || (fields[0] != "ready" && fields[0] != "writing") {
		return heapStatus{}, invalid
	}
	id, rest, ok := strings.Cut(fields[1], "-")
	if _, err := strconv.ParseUint(id, 10, 64); err != nil || !ok {
		return heapStatus{}, invalid
	}
	stamp, length, ok := strings.Cut(rest, "-")
	if !ok || length != fields[2] {
		return heapStatus{}, invalid
	}
	n, err := strconv.ParseInt(length, 10, 64)
	if err != nil || n < 0 || (fields[0] == "ready" && n == 0) {
		return heapStatus{}, invalid
	}
	if _, err = strconv.ParseUint(stamp, 10, 64); err != nil {
		return heapStatus{}, invalid
	}
	return heapStatus{id, fields[0], fields[1], n}, nil
}

func probeNativeDump(ctx context.Context, cluster string, pod *corev1.Pod) (heapStatus, error) {
	client, err := K8s.GetClient(cluster)
	if err != nil {
		return heapStatus{}, err
	}
	cfg, err := K8s.GetRestConfig(cluster)
	if err != nil {
		return heapStatus{}, err
	}
	return readHeapStatus(ctx, client, cfg, pod)
}

func readHeapStatus(ctx context.Context, client *kubernetes.Clientset, cfg *rest.Config, pod *corev1.Pod) (heapStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data, _, err := (&OOMDumpService{}).execInPod(ctx, client, cfg, pod.Namespace, pod.Name, heapCollector, []string{heapTool, "status"})
	if err != nil {
		return heapStatus{}, err
	}
	return parseHeapStatus(data)
}

func currentDumpPod(ctx context.Context, client *kubernetes.Clientset, r *model.DumpRecord) (*corev1.Pod, error) {
	p, err := client.CoreV1().Pods(r.Namespace).Get(ctx, r.PodName, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	if string(p.UID) != r.PodUID || p.DeletionTimestamp != nil {
		return nil, fmt.Errorf("Pod 已替换或正在终止")
	}
	return p, nil
}

// Only fall back to attach if no native write was observed and the source JVM
// is still in its original container. Never attach to a replacement JVM.
func awaitNative(ctx context.Context, client *kubernetes.Clientset, cfg *rest.Config, r *model.DumpRecord) (heapStatus, error) {
	if r.DumpType != model.DumpTypeAuto {
		return heapStatus{}, nil
	}
	var previous string
	identity, _ := ctx.Value(heapIdentityKey{}).(string)
	lastProgress := time.Now()
	for {
		p, err := currentDumpPod(ctx, client, r)
		if err != nil {
			return heapStatus{}, err
		}
		if p.Annotations["kubea.io/oom-native"] != r.ContainerName {
			return heapStatus{}, nil
		}
		st, err := readHeapStatus(ctx, client, cfg, p)
		if err != nil {
			return heapStatus{}, err
		}
		if identity != "" && identity != st.identity {
			return heapStatus{}, fmt.Errorf("堆文件已被替换")
		}
		identity = st.identity
		switch st.state {
		case "ready":
			return st, nil
		case "absent":
			cs, ok := FindPodContainerStatus(p, r.ContainerName)
			if previous != "" || !ok || cs.ContainerID == "" || cs.ContainerID != oomOriginalContainerID(ctx) || cs.State.Running == nil || cs.RestartCount != 0 {
				return heapStatus{}, fmt.Errorf("容器已重启或文件丢失，禁止抓取替换进程")
			}
			return heapStatus{}, nil
		}
		if previous != st.key {
			previous = st.key
			lastProgress = time.Now()
		}
		if time.Since(lastProgress) > 2*time.Minute {
			return heapStatus{}, hprof.ErrIncomplete
		}
		select {
		case <-ctx.Done():
			return heapStatus{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func verifyLocalHeap(path string, size int64) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() != size {
		return fmt.Errorf("复制大小不符，预期 %d 实际 %d", size, st.Size())
	}
	return hprof.Check(f, size)
}

func retryDumpUpload(ctx context.Context, size int64, delays []time.Duration, send func() (int64, string, error)) (string, error) {
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, url, err := send()
		if err == nil && n == size && size > 0 {
			return url, nil
		}
		if err == nil {
			err = fmt.Errorf("对象大小不符，预期 %d 实际 %d", size, n)
		}
		if attempt >= len(delays) {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(delays[attempt]):
		}
	}
}

func (o *OOMDumpService) uploadChecked(ctx context.Context, objectName, localPath string, metadata map[string]string, size int64) (string, error) {
	if o.uploadDumpFn != nil {
		return retryDumpUpload(ctx, size, nil, func() (int64, string, error) { return o.uploadDumpFn(ctx, objectName, localPath, metadata) })
	}
	if MinIO == nil || !MinIO.IsConfigured() {
		return "", fmt.Errorf("对象存储 (S3) 未配置")
	}
	return retryDumpUpload(ctx, size, []time.Duration{10 * time.Second, 30 * time.Second, 60 * time.Second}, func() (int64, string, error) {
		info, err := MinIO.UploadDumpFromFile(ctx, objectName, localPath, metadata)
		if err != nil {
			return 0, "", err
		}
		if info == nil || info.Size != size {
			return 0, "", fmt.Errorf("上传字节数不符")
		}
		stat, err := MinIO.client.StatObject(ctx, MinIO.bucketName, objectName, minio.StatObjectOptions{})
		if err != nil {
			return 0, "", err
		}
		url, _ := MinIO.GetPresignedURL(ctx, objectName, 24*time.Hour)
		return stat.Size, url, nil
	})
}
