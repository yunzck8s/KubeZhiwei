package service

import (
	"fmt"
	"path"
	"strings"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/utils/ptr"
)

const (
	nativeDumpFlags     = "-XX:+HeapDumpOnOutOfMemoryError -XX:HeapDumpPath=/kubea-oom/heap.hprof"
	nativeDumpMount     = "/kubea-oom"
	nativeDumpVolume    = "kubea-oom"
	collectorMaskVolume = "kubea-oom-no-token"
)

// HotSpot creates mode 0600 files. UID 0 or an unspecified UID needs explicit release approval.
func nativeDumpUID(p *v1.Pod, c *v1.Container) int64 {
	if sc := c.SecurityContext; sc != nil && sc.RunAsUser != nil {
		return *sc.RunAsUser
	}
	if sc := p.Spec.SecurityContext; sc != nil && sc.RunAsUser != nil {
		return *sc.RunAsUser
	}
	return 0
}

func nativeDumpConflict(p *v1.Pod, c *v1.Container, hook string, root bool) string {
	if len(hook)+len(nativeDumpFlags)+1 >= jdk8JavaToolOptionsMaxLen {
		return "JAVA_TOOL_OPTIONS 超长"
	}
	if _, ok := p.Annotations["kubea.io/oom-native"]; ok {
		return "已有原生采集标记"
	}
	if root {
		if nativeDumpUID(p, c) != 0 || (c.SecurityContext != nil && ptr.Deref(c.SecurityContext.RunAsNonRoot, false)) || (p.Spec.SecurityContext != nil && ptr.Deref(p.Spec.SecurityContext.RunAsNonRoot, false)) {
			return "root 目标与安全上下文冲突"
		}
		if p.Spec.HostPID || p.Spec.HostIPC || ptr.Deref(p.Spec.ShareProcessNamespace, false) {
			return "root 采集禁止共享进程或宿主 IPC"
		}
	} else if nativeDumpUID(p, c) <= 0 {
		return "需显式指定非 root runAsUser"
	}
	if p.Spec.OS != nil && p.Spec.OS.Name != v1.Linux || p.Spec.RestartPolicy != "" && p.Spec.RestartPolicy != v1.RestartPolicyAlways {
		return "仅支持常驻 Linux Pod"
	}
	for _, containers := range [][]v1.Container{p.Spec.Containers, p.Spec.InitContainers} {
		for _, other := range containers {
			if other.Name == "kubea-oom-collector" {
				return "已有同名采集容器"
			}
		}
	}
	for _, v := range p.Spec.Volumes {
		if v.Name == nativeDumpVolume || v.Name == collectorMaskVolume {
			return "已有同名卷"
		}
	}
	for _, m := range c.VolumeMounts {
		if strings.HasPrefix(path.Clean(m.MountPath)+"/", nativeDumpMount+"/") {
			return "挂载路径冲突"
		}
	}
	options := strings.Join(c.Command, " ") + " " + strings.Join(c.Args, " ")
	found := false
	for _, e := range c.Env {
		switch e.Name {
		case envJavaToolOptions, "JAVA_OPTS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS":
			if e.ValueFrom != nil {
				return "JVM 参数来自外部引用"
			}
			options += " " + e.Value
			if e.Name == envJavaToolOptions {
				if found || !hasBalancedQuotes(e.Value) || len(e.Value)+len(hook)+len(nativeDumpFlags)+2 >= jdk8JavaToolOptionsMaxLen {
					return "JAVA_TOOL_OPTIONS 重复、引号异常或超长"
				}
				found = true
			}
		}
	}
	if strings.Contains(options, "-XX:OnOutOfMemoryError=") {
		return "自定义 OOM Hook"
	}
	if strings.Contains(options, "/oom-hook") || strings.Contains(options, "HeapDumpOnOutOfMemoryError") || strings.Contains(options, "-XX:HeapDumpPath=") {
		return "已有 OOM 或 HeapDump 参数"
	}
	return ""
}

func (w *OOMWebhookInjector) nativeDumpPatch(p *v1.Pod, i int) []jsonPatchOp {
	c := &p.Spec.Containers[i]
	mount := v1.VolumeMount{Name: nativeDumpVolume, MountPath: nativeDumpMount}
	vol := v1.Volume{Name: nativeDumpVolume, VolumeSource: v1.VolumeSource{EmptyDir: &v1.EmptyDirVolumeSource{SizeLimit: &w.native.Disk}}}
	url := strings.TrimRight(strings.TrimSpace(w.cfg.Webhook.CallbackURL), "/") + "/" + c.Name
	uid := nativeDumpUID(p, c)
	collector := v1.Container{
		Name: "kubea-oom-collector", Image: w.native.Image, ImagePullPolicy: v1.PullIfNotPresent,
		Command:      []string{"/usr/local/bin/kubea-oom-collector"},
		Env:          []v1.EnvVar{{Name: "OOM_HOOK_URL", Value: url}},
		VolumeMounts: []v1.VolumeMount{mount},
		SecurityContext: &v1.SecurityContext{
			Privileged: ptr.To(false), RunAsNonRoot: ptr.To(uid != 0), RunAsUser: ptr.To(uid), RunAsGroup: ptr.To[int64](65532),
			ReadOnlyRootFilesystem: ptr.To(true), AllowPrivilegeEscalation: ptr.To(false),
			Capabilities:   &v1.Capabilities{Drop: []v1.Capability{"ALL"}},
			SeccompProfile: &v1.SeccompProfile{Type: v1.SeccompProfileTypeRuntimeDefault},
		},
		Resources: v1.ResourceRequirements{
			Requests: v1.ResourceList{v1.ResourceEphemeralStorage: w.native.Disk, v1.ResourceCPU: resource.MustParse("10m"), v1.ResourceMemory: resource.MustParse("16Mi")},
			Limits:   v1.ResourceList{v1.ResourceEphemeralStorage: w.native.Disk, v1.ResourceCPU: resource.MustParse("1"), v1.ResourceMemory: resource.MustParse("128Mi")},
		},
	}
	// ServiceAccount admission can run again after mutation. Reserve its
	// default mount path on this container only, leaving the application intact.
	volumes := []v1.Volume{vol}
	if ptr.Deref(p.Spec.AutomountServiceAccountToken, true) {
		mask := v1.Volume{Name: collectorMaskVolume, VolumeSource: v1.VolumeSource{EmptyDir: &v1.EmptyDirVolumeSource{SizeLimit: ptr.To(resource.MustParse("1Mi"))}}}
		collector.VolumeMounts = append(collector.VolumeMounts, v1.VolumeMount{Name: mask.Name, MountPath: "/var/run/secrets/kubernetes.io/serviceaccount", ReadOnly: true})
		volumes = []v1.Volume{mask, vol}
	}
	prefix := fmt.Sprintf("/spec/containers/%d", i)
	ops := []jsonPatchOp{
		{Op: "add", Path: "/metadata/annotations/kubea.io~1oom-native", Value: c.Name},
		{Op: "add", Path: "/spec/containers/-", Value: collector},
	}
	if len(p.Spec.Volumes) == 0 {
		ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/volumes", Value: volumes})
	} else {
		for _, v := range volumes {
			ops = append(ops, jsonPatchOp{Op: "add", Path: "/spec/volumes/-", Value: v})
		}
	}
	if len(c.VolumeMounts) == 0 {
		ops = append(ops, jsonPatchOp{Op: "add", Path: prefix + "/volumeMounts", Value: []v1.VolumeMount{mount}})
	} else {
		ops = append(ops, jsonPatchOp{Op: "add", Path: prefix + "/volumeMounts/-", Value: mount})
	}
	// Allow for the first failed probe occurring immediately after OOM.
	if probe := c.LivenessProbe; probe != nil && probe.TCPSocket != nil && w.native.ProbeSeconds > 0 {
		period := probe.PeriodSeconds
		if period <= 0 {
			period = 10
		}
		failures := probe.FailureThreshold
		if failures <= 0 {
			failures = 3
		}
		if n := 2 + (w.native.ProbeSeconds-1)/period; n > failures {
			ops = append(ops, jsonPatchOp{Op: "add", Path: prefix + "/livenessProbe/failureThreshold", Value: n})
		}
	}
	return ops
}
