package service

import (
	"encoding/json"
	"strings"
	"testing"

	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	v1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
)

func nativeWebhookFixture(t *testing.T) *v1.Pod {
	t.Helper()
	t.Setenv("KUBEA_OOM_NATIVE_TARGETS", "default/bd/java")
	t.Setenv("KUBEA_OOM_NATIVE_DISK", "16Gi")
	t.Setenv("KUBEA_OOM_NATIVE_PROBE_SECONDS", "121")
	t.Setenv("KUBEA_OOM_COLLECTOR_IMAGE", "registry.local/kubea:v1")
	p := &v1.Pod{}
	p.Labels = map[string]string{"app": "bd"}
	probe := &v1.Probe{ProbeHandler: v1.ProbeHandler{TCPSocket: &v1.TCPSocketAction{}}, PeriodSeconds: 15, FailureThreshold: 4}
	p.Spec.Containers = []v1.Container{{Name: "java", SecurityContext: &v1.SecurityContext{RunAsUser: ptr.To[int64](1234)}, LivenessProbe: probe, ReadinessProbe: probe.DeepCopy(), StartupProbe: probe.DeepCopy()}}
	return p
}

func TestOOMWebhookInjectorNative(t *testing.T) {
	for _, existing := range []bool{true, false} {
		p := nativeWebhookFixture(t)
		if existing {
			p.Annotations = map[string]string{"other": "preserve"}
			p.Spec.Volumes = []v1.Volume{{Name: "data"}}
			p.Spec.Containers[0].VolumeMounts = []v1.VolumeMount{{Name: "data", MountPath: "/data"}}
			p.Spec.Containers[0].Env = []v1.EnvVar{{Name: envJavaToolOptions, Value: "-Xms64m"}}
		}
		inj := newTestInjector()
		ops := inj.buildPodPatchOps("default", p)
		encoded, err := json.Marshal(ops)
		if err != nil {
			t.Fatal(err)
		}
		patch, err := jsonpatch.DecodePatch(encoded)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		patched, err := patch.Apply(raw)
		if err != nil {
			t.Fatal(err)
		}
		var out v1.Pod
		if err = json.Unmarshal(patched, &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Spec.Containers) != 2 || out.Annotations["kubea.io/oom-native"] != "java" || !isPodOOMHookInjected(&out) {
			t.Fatalf("native injection missing: %s", patched)
		}
		app, c := out.Spec.Containers[0], out.Spec.Containers[1]
		flags := app.Env[0].Value
		if !strings.Contains(flags, "-XX:+HeapDumpOnOutOfMemoryError -XX:HeapDumpPath=/kubea-oom/heap.hprof") || !strings.Contains(flags, "/oom-hook/java") || existing && (!strings.Contains(flags, "-Xms64m") || out.Annotations["other"] != "preserve") {
			t.Fatal(flags)
		}
		if app.LivenessProbe.FailureThreshold != 10 || app.ReadinessProbe.FailureThreshold != 4 || app.StartupProbe.FailureThreshold != 4 {
			t.Fatal("probe mismatch")
		}
		vol := out.Spec.Volumes[len(out.Spec.Volumes)-1]
		if vol.EmptyDir == nil || vol.EmptyDir.Medium != "" || vol.EmptyDir.SizeLimit.String() != "16Gi" || c.Resources.Requests.StorageEphemeral().String() != "16Gi" || c.VolumeMounts[0].Name != vol.Name || app.VolumeMounts[len(app.VolumeMounts)-1].Name != vol.Name {
			t.Fatal("storage mismatch")
		}
		if c.Name != "kubea-oom-collector" || *c.SecurityContext.RunAsUser != 1234 || *c.SecurityContext.AllowPrivilegeEscalation || c.Env[0].Name != "OOM_HOOK_URL" || !strings.HasSuffix(c.Env[0].Value, "/oom-hook/java") || selectBusinessContainerName(&out, c.Name) != "java" {
			t.Fatal("collector mismatch")
		}
		if again := inj.buildPodPatchOps("default", &out); len(again) != 0 {
			t.Fatalf("re-injected: %v", again)
		}
	}
}

func TestOOMWebhookInjectorNativeSkips(t *testing.T) {
	for _, reason := range []string{"disabled", "namespace", "app", "container", "root", "unknownUID", "mount", "disk", "threshold", "custom", "existing", "valueFrom", "length", "explicitOff", "collector"} {
		t.Run(reason, func(t *testing.T) {
			p := nativeWebhookFixture(t)
			c := &p.Spec.Containers[0]
			switch reason {
			case "disabled":
				t.Setenv("KUBEA_OOM_NATIVE_TARGETS", "")
			case "namespace":
				t.Setenv("KUBEA_OOM_NATIVE_TARGETS", "other/bd/java")
			case "app":
				p.Labels["app"] = "other"
			case "container":
				c.Name = "different"
			case "root":
				c.SecurityContext.RunAsUser = ptr.To[int64](0)
			case "unknownUID":
				c.SecurityContext = nil
			case "mount":
				c.VolumeMounts = []v1.VolumeMount{{MountPath: "/kubea-oom"}}
			case "disk":
				t.Setenv("KUBEA_OOM_NATIVE_DISK", "0")
			case "threshold":
				t.Setenv("KUBEA_OOM_NATIVE_PROBE_SECONDS", "601")
			case "custom":
				c.Args = []string{"-XX:OnOutOfMemoryError=echo"}
			case "existing":
				c.Env = []v1.EnvVar{{Name: envJavaToolOptions, Value: "-XX:HeapDumpPath=/other"}}
			case "valueFrom":
				c.Env = []v1.EnvVar{{Name: envJavaToolOptions, ValueFrom: &v1.EnvVarSource{}}}
			case "length":
				c.Env = []v1.EnvVar{{Name: envJavaToolOptions, Value: strings.Repeat("x", 850)}}
			case "explicitOff":
				c.Args = []string{"-XX:-HeapDumpOnOutOfMemoryError"}
			case "collector":
				p.Spec.Containers = append(p.Spec.Containers, v1.Container{Name: "kubea-oom-collector"})
			}
			ops := newTestInjector().buildPodPatchOps("default", p)
			raw, _ := json.Marshal(ops)
			if strings.Contains(string(raw), "/kubea-oom") || strings.Contains(string(raw), "failureThreshold") || strings.Contains(string(raw), "HeapDumpOnOutOfMemoryError") {
				t.Fatalf("unexpected patch: %s", raw)
			}
		})
	}
}
