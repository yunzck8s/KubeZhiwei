package service

import (
	"encoding/json"
	jsonpatch "gopkg.in/evanphx/json-patch.v4"
	v1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"
	"strings"
	"testing"
)

func TestOOMRootRelease(t *testing.T) {
	const target = "default/bd/java=registry.local/bd/app:3.26.60.28"
	for _, tt := range []struct {
		name string
		want bool
	}{
		{"new", true}, {"explicitRoot", true}, {"old", false}, {"rollback", false}, {"untagged", false}, {"unknown", false}, {"repository", false}, {"nonRoot", false}, {"podPolicy", false}, {"shared", false}, {"host", false}, {"disabled", false}, {"ambiguous", false}, {"duplicate", false}, {"wrongContainer", false}, {"otherApp", false}, {"invalid", false}, {"replaced", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := nativeWebhookFixture(t)
			t.Setenv("KUBEA_OOM_NATIVE_TARGETS", "")
			t.Setenv("KUBEA_OOM_NATIVE_ROOT_TARGETS", target)
			app := &p.Spec.Containers[0]
			app.Image = "registry.local/bd/app:3.26.60.29"
			app.SecurityContext = nil
			switch tt.name {
			case "explicitRoot":
				app.SecurityContext = &v1.SecurityContext{RunAsUser: ptr.To[int64](0)}
			case "old":
				app.Image = "registry.local/bd/app:3.26.60.28"
			case "rollback":
				app.Image = "registry.local/bd/app:3.26.60.9"
			case "untagged":
				app.Image = "registry.local/bd/app"
			case "unknown":
				app.Image = "registry.local/bd/app:latest"
			case "repository":
				app.Image = "other.local/bd/app:3.26.60.29"
			case "nonRoot":
				app.SecurityContext = &v1.SecurityContext{RunAsUser: ptr.To[int64](99)}
			case "podPolicy":
				p.Spec.SecurityContext = &v1.PodSecurityContext{RunAsNonRoot: ptr.To(true)}
			case "shared":
				p.Spec.ShareProcessNamespace = ptr.To(true)
			case "host":
				p.Spec.HostPID = true
			case "disabled":
				t.Setenv("KUBEA_OOM_NATIVE_ROOT_TARGETS", "")
			case "ambiguous":
				t.Setenv("KUBEA_OOM_NATIVE_TARGETS", "default/bd/java")
			case "duplicate":
				t.Setenv("KUBEA_OOM_NATIVE_ROOT_TARGETS", target+","+target)
			case "wrongContainer":
				app.Name = "other"
			case "otherApp":
				p.Labels["app"] = "other"
			case "invalid":
				t.Setenv("KUBEA_OOM_NATIVE_ROOT_TARGETS", "default/bd/java")
			case "replaced":
				app.Image = "registry.local/bd/app:3.26.60.29@sha256:" + strings.Repeat("1", 64)
			}
			inj := newTestInjector()
			raw, _ := json.Marshal(p)
			ops, _ := json.Marshal(inj.buildPodPatchOps("default", p))
			patch, err := jsonpatch.DecodePatch(ops)
			if err != nil {
				t.Fatal(err)
			}
			b, err := patch.Apply(raw)
			if err != nil {
				t.Fatal(err)
			}
			var out v1.Pod
			if err = json.Unmarshal(b, &out); err != nil {
				t.Fatal(err)
			}
			got := len(out.Spec.Containers) == 2
			if got != tt.want || !isPodOOMHookInjected(&out) {
				t.Fatalf("collector=%v expected %v or hook missing", got, tt.want)
			}
			if !got {
				if strings.Contains(string(b), "HeapDumpPath") || out.Spec.Containers[0].LivenessProbe.FailureThreshold != 4 {
					t.Fatal("partial mutation")
				}
				return
			}
			c := out.Spec.Containers[1]
			sc := c.SecurityContext
			if *sc.RunAsUser != 0 || *sc.RunAsNonRoot || *sc.AllowPrivilegeEscalation || !*sc.ReadOnlyRootFilesystem || ptr.Deref(sc.Privileged, false) || sc.SeccompProfile.Type != v1.SeccompProfileTypeRuntimeDefault || len(sc.Capabilities.Add) != 0 || sc.Capabilities.Drop[0] != "ALL" || len(c.VolumeMounts) != 2 || c.VolumeMounts[0].MountPath != "/kubea-oom" || len(c.Env) != 1 {
				t.Fatal("collector security")
			}
			mask := c.VolumeMounts[1]
			if mask.MountPath != "/var/run/secrets/kubernetes.io/serviceaccount" || !mask.ReadOnly || len(out.Spec.Volumes) != 2 || out.Spec.Volumes[0].Name != mask.Name || out.Spec.Volumes[0].EmptyDir == nil || len(out.Spec.Containers[0].VolumeMounts) != 1 || out.Spec.AutomountServiceAccountToken != nil {
				t.Fatal("service account isolation")
			}
			if app.SecurityContext == nil && out.Spec.Containers[0].SecurityContext != nil {
				t.Fatal("changed app uid")
			}
		})
	}
}
