package config

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/distribution/reference"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
)

// OOMNativeConfig is local to this cluster's admission webhook. Each target
// explicitly selects one verified HotSpot container per namespace/app.
type OOMNativeConfig struct {
	Targets       map[string]string
	RootBaselines map[string]string
	Image         string
	Disk          resource.Quantity
	ProbeSeconds  int32
}

func GetOOMNativeConfig() (OOMNativeConfig, error) {
	var disabled OOMNativeConfig
	targets := strings.TrimSpace(os.Getenv("KUBEA_OOM_NATIVE_TARGETS"))
	rootTargets := strings.TrimSpace(os.Getenv("KUBEA_OOM_NATIVE_ROOT_TARGETS"))
	if targets == "" && rootTargets == "" {
		return disabled, nil
	}
	cfg := OOMNativeConfig{Targets: map[string]string{}, RootBaselines: map[string]string{}, Image: strings.TrimSpace(os.Getenv("KUBEA_OOM_COLLECTOR_IMAGE"))}
	if _, err := reference.ParseNormalizedNamed(cfg.Image); err != nil {
		return disabled, fmt.Errorf("invalid KUBEA_OOM_COLLECTOR_IMAGE")
	}
	for _, group := range []struct {
		raw  string
		root bool
	}{{targets, false}, {rootTargets, true}} {
		if group.raw == "" {
			continue
		}
		for _, entry := range strings.Split(group.raw, ",") {
			target, baseline, hasImage := strings.Cut(entry, "=")
			if group.root != hasImage {
				return disabled, fmt.Errorf("root target requires namespace/app/container=repository:baseline")
			}
			parts := strings.Split(strings.TrimSpace(target), "/")
			if len(parts) != 3 || len(validation.IsDNS1123Label(parts[0])) != 0 || parts[1] == "" || len(validation.IsValidLabelValue(parts[1])) != 0 || len(validation.IsDNS1123Label(parts[2])) != 0 {
				return disabled, fmt.Errorf("invalid KUBEA_OOM_NATIVE_TARGETS, expected namespace/app/container")
			}
			key := parts[0] + "/" + parts[1]
			if cfg.Targets[key] != "" {
				return disabled, fmt.Errorf("duplicate namespace/app in KUBEA_OOM_NATIVE_TARGETS")
			}
			if group.root {
				if _, _, ok := rootRelease(baseline); !ok {
					return disabled, fmt.Errorf("invalid root target image baseline")
				}
				cfg.RootBaselines[key] = baseline
			}
			cfg.Targets[key] = parts[2]
		}
	}
	disk, err := resource.ParseQuantity(strings.TrimSpace(os.Getenv("KUBEA_OOM_NATIVE_DISK")))
	if err != nil || disk.Sign() <= 0 {
		return disabled, fmt.Errorf("positive KUBEA_OOM_NATIVE_DISK required")
	}
	cfg.Disk = disk
	if raw := strings.TrimSpace(os.Getenv("KUBEA_OOM_NATIVE_PROBE_SECONDS")); raw != "" {
		seconds, err := strconv.Atoi(raw)
		if err != nil || seconds < 0 || seconds > 600 {
			return disabled, fmt.Errorf("KUBEA_OOM_NATIVE_PROBE_SECONDS must be in [0,600]")
		}
		cfg.ProbeSeconds = int32(seconds)
	}
	return cfg, nil
}

// Root approval applies only to later numbered releases of this repository.
func (c OOMNativeConfig) RootReleaseAllowed(key, image string) bool {
	base, versions, ok := rootRelease(c.RootBaselines[key])
	if !ok {
		return false
	}
	repo, candidate, ok := rootRelease(image)
	return ok && repo == base && slices.Compare(candidate[:], versions[:]) > 0
}

func rootRelease(image string) (string, [4]uint64, bool) {
	var version [4]uint64
	ref, err := reference.ParseNamed(image)
	if err != nil || strings.Contains(image, "@") {
		return "", version, false
	}
	tagged, ok := ref.(reference.NamedTagged)
	if !ok {
		return "", version, false
	}
	parts := strings.Split(tagged.Tag(), ".")
	if len(parts) != len(version) {
		return "", version, false
	}
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 64)
		if err != nil || strconv.FormatUint(n, 10) != part {
			return "", version, false
		}
		version[i] = n
	}
	return ref.Name(), version, true
}
