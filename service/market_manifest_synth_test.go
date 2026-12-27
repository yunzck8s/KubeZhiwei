package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	"sigs.k8s.io/yaml"
)

func mustWriteFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

func writeSynthTestTarGZ(t *testing.T, p string, entries map[string]string) {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatalf("create %s: %v", p, err)
	}
	defer f.Close()
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	for name, body := range entries {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatalf("header %s: %v", name, err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatalf("body %s: %v", name, err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
}

func TestMarketVariantDiscovery_MultiVariantAndDeclaredV2(t *testing.T) {
	root := t.TempDir()
	// 1) Nacos/XXL-Job shape: single/<name> + cluster/<name> sharing version 0.1.5, plus flyway/nacos ignored.
	mustWriteFile(t, filepath.Join(root, "single", "nacos", "Chart.yaml"), "apiVersion: v2\nname: nacos\nversion: 0.1.5\nappVersion: 2.2.3\n")
	mustWriteFile(t, filepath.Join(root, "single", "nacos", "values.yaml"), "replicaCount: 1\n")
	mustWriteFile(t, filepath.Join(root, "single", "nacos", "templates", "sts.yaml"), "apiVersion: apps/v1\nkind: StatefulSet\n")
	mustWriteFile(t, filepath.Join(root, "cluster", "nacos", "Chart.yaml"), "apiVersion: v2\nname: nacos\nversion: 0.1.5\nappVersion: 2.2.3\n")
	mustWriteFile(t, filepath.Join(root, "cluster", "nacos", "values.yaml"), "replicaCount: 3\n")
	mustWriteFile(t, filepath.Join(root, "cluster", "nacos", "templates", "sts.yaml"), "apiVersion: apps/v1\nkind: StatefulSet\n")
	mustWriteFile(t, filepath.Join(root, "flyway", "Chart.yaml"), "apiVersion: v2\nname: ignored\nversion: 1.0.0\n")
	mustWriteFile(t, filepath.Join(root, "nacos", "Chart.yaml"), "apiVersion: v2\nname: ignored\nversion: 1.0.0\n")

	cands, err := DiscoverAllChartsInDir(root, root, "", nil)
	if err != nil {
		t.Fatalf("DiscoverAllChartsInDir failed: %v", err)
	}
	if len(cands) != 2 {
		t.Fatalf("expected 2 variants, got %d: %+v", len(cands), cands)
	}
	byVar := map[string]DiscoveredChartCandidate{}
	for _, c := range cands {
		byVar[c.Variant] = c
	}
	if byVar["single"].VariantLabel != "单机模式" || byVar["single"].RelPath != "single/nacos" {
		t.Fatalf("unexpected single candidate: %+v", byVar["single"])
	}
	if byVar["cluster"].VariantLabel != "高可用集群" || byVar["cluster"].RelPath != "cluster/nacos" {
		t.Fatalf("unexpected cluster candidate: %+v", byVar["cluster"])
	}

	// Explicit requestedChartPath narrows to single candidate.
	singleOnly, err := DiscoverAllChartsInDir(root, root, "single/nacos", nil)
	if err != nil || len(singleOnly) != 1 || singleOnly[0].Variant != "default" {
		t.Fatalf("expected single default candidate, got %+v err=%v", singleOnly, err)
	}

	// bundle.yaml v1.1 declared variants + preflight + manifest_packaging.
	mustWriteFile(t, filepath.Join(root, "bundle.yaml"), `schema_version: "1.1"
version: "0.1.5"
runtime_type: k8s
variants:
  - name: single
    label: 单节点版
    chart_path: single/nacos
  - name: cluster
    label: 集群版
    chart_path: cluster/nacos
preflight:
  required_node_labels:
    - middle=true
`)
	v2, err := LoadBundleMetaV2Strict(root, root)
	if err != nil {
		t.Fatalf("LoadBundleMetaV2Strict failed: %v", err)
	}
	if v2.RuntimeType != "k8s" || len(v2.Variants) != 2 || v2.Preflight == nil || len(v2.Preflight.RequiredNodeLabels) != 1 {
		t.Fatalf("unexpected v2 meta: %+v", v2)
	}
	declaredCands, err := DiscoverAllChartsInDir(root, root, "", v2.Variants)
	if err != nil || len(declaredCands) != 2 || declaredCands[0].VariantLabel != "单节点版" {
		t.Fatalf("unexpected declared candidates: %+v err=%v", declaredCands, err)
	}

	// Duplicate variant rejection.
	_, dupErr := DiscoverAllChartsInDir(root, root, "", []MarketBundleVariantSpec{
		{Name: "single", ChartPath: "single/nacos"},
		{Name: "SINGLE", ChartPath: "cluster/nacos"},
	})
	if !errors.Is(dupErr, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest on duplicate variant name, got %v", dupErr)
	}
}

func TestMarketSubchartDedupAndDigestAndDeterministicTGZ(t *testing.T) {
	chartDir := t.TempDir()
	mustWriteFile(t, filepath.Join(chartDir, "Chart.yaml"), "apiVersion: v2\nname: metersphere\nversion: 2.10.26\nappVersion: v2.10.26-lts\ndependencies:\n  - name: kafka\n    version: 26.0.0\n")
	mustWriteFile(t, filepath.Join(chartDir, "values.yaml"), "common:\n  imagePrefix: harbor.example.com/metersphere\n")
	mustWriteFile(t, filepath.Join(chartDir, "templates", "deploy.yaml"), "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: ms-server\n")
	mustWriteFile(t, filepath.Join(chartDir, "files", "init.sh"), "#!/bin/sh\necho internal\n")

	// Duplicate subchart: charts/kafka/ AND charts/kafka-26.0.0.tgz AND tmpcharts/
	mustWriteFile(t, filepath.Join(chartDir, "charts", "kafka", "Chart.yaml"), "apiVersion: v2\nname: kafka\nversion: 26.0.0\n")
	mustWriteFile(t, filepath.Join(chartDir, "charts", "kafka", "templates", "sts.yaml"), "apiVersion: apps/v1\nkind: StatefulSet\nmetadata:\n  name: kafka\n")
	mustWriteFile(t, filepath.Join(chartDir, "tmpcharts", "stale.txt"), "stale")

	subTGZ := filepath.Join(chartDir, "charts", "kafka-26.0.0.tgz")
	writeSynthTestTarGZ(t, subTGZ, map[string]string{
		"kafka/Chart.yaml":         "apiVersion: v2\nname: kafka\nversion: 26.0.0\n",
		"kafka/templates/sts.yaml": "apiVersion: apps/v1\nkind: StatefulSet\n",
	})

	if err := DeduplicateSubchartsInDir(chartDir); err != nil {
		t.Fatalf("DeduplicateSubchartsInDir failed: %v", err)
	}
	if _, err := os.Stat(subTGZ); !os.IsNotExist(err) {
		t.Fatalf("expected duplicate subchart tgz %s to be removed", subTGZ)
	}
	if _, err := os.Stat(filepath.Join(chartDir, "tmpcharts")); !os.IsNotExist(err) {
		t.Fatalf("expected tmpcharts/ to be removed")
	}

	ch1, err := loader.LoadDir(chartDir)
	if err != nil {
		t.Fatalf("loader.LoadDir after dedup failed: %v", err)
	}
	if len(ch1.Dependencies()) != 1 {
		t.Fatalf("expected exactly 1 kafka dependency, got %d", len(ch1.Dependencies()))
	}
	d1 := ComputeChartTemplateDigestFull(ch1)

	// Modify subchart template and verify digest changes.
	mustWriteFile(t, filepath.Join(chartDir, "charts", "kafka", "templates", "sts.yaml"), "apiVersion: apps/v1\nkind: StatefulSet\nmetadata:\n  name: kafka-v2\n")
	ch2, err := loader.LoadDir(chartDir)
	if err != nil {
		t.Fatalf("loader.LoadDir v2 failed: %v", err)
	}
	d2 := ComputeChartTemplateDigestFull(ch2)
	if d1 == d2 {
		t.Fatalf("expected ComputeChartTemplateDigestFull to change when subchart template changes (%s)", d1)
	}

	// Deterministic TGZ preserves chart-internal files/init.sh while IsTopLevelBundleLifecycleScript detects root scripts.
	tgz1, err := NormalizeChartToDeterministicTGZFull(ch1, true)
	if err != nil {
		t.Fatalf("NormalizeChartToDeterministicTGZFull failed: %v", err)
	}
	tgz2, err := NormalizeChartToDeterministicTGZFull(ch1, true)
	if err != nil {
		t.Fatalf("second NormalizeChartToDeterministicTGZFull failed: %v", err)
	}
	if !bytes.Equal(tgz1, tgz2) {
		t.Fatalf("expected byte-identical deterministic chart tgz")
	}

	entries := listTGZEntryNames(t, tgz1)
	if !entries["metersphere/files/init.sh"] {
		t.Fatalf("expected chart internal files/init.sh to be preserved, got %v", entries)
	}
	if !entries["metersphere/charts/kafka/templates/sts.yaml"] {
		t.Fatalf("expected subchart templates to be preserved, got %v", entries)
	}

	for _, top := range []string{"install.sh", "pkg/install_all.sh", "pkg/uninstall.sh", "restart.sh", "status.sh", "podList.sh", "log.sh"} {
		if !IsTopLevelBundleLifecycleScript(top) {
			t.Fatalf("expected %q to be classified as top-level lifecycle script", top)
		}
	}
	for _, internal := range []string{"metersphere/files/init.sh", "files/install.sh", "charts/kafka/files/setup.sh", "templates/install.sh"} {
		if IsTopLevelBundleLifecycleScript(internal) {
			t.Fatalf("expected %q NOT to be classified as top-level lifecycle script", internal)
		}
	}
}

func listTGZEntryNames(t *testing.T, tgz []byte) map[string]bool {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		t.Fatalf("gzip reader: %v", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	out := make(map[string]bool)
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		out[hdr.Name] = true
	}
	return out
}

func TestMarketSynth_NativeK8sYAMLAndHelmDryRun(t *testing.T) {
	if NormalizeToSemVer("1.8.0.2") != "1.8.0-2" {
		t.Fatalf("expected 1.8.0-2, got %s", NormalizeToSemVer("1.8.0.2"))
	}
	if NormalizeToSemVer("v1.0") != "1.0.0" {
		t.Fatalf("expected 1.0.0, got %s", NormalizeToSemVer("v1.0"))
	}
	if NormalizeToSemVer("bad!!") != "0.1.0" {
		t.Fatalf("expected 0.1.0, got %s", NormalizeToSemVer("bad!!"))
	}

	extractDir := t.TempDir()
	rootDir := filepath.Join(extractDir, "seata-server-1.8.0.2")
	mustWriteFile(t, filepath.Join(rootDir, "seata-server.yaml"), `apiVersion: apps/v1
kind: Deployment
metadata:
  name: seata-server
  namespace: old-ns
  labels:
    app: seata-server
spec:
  replicas: 1
  selector:
    matchLabels:
      app: seata-server
  template:
    metadata:
      labels:
        app: seata-server
    spec:
      containers:
        - name: seata-server
          image: harbor.example.com/app/seata-server:1.8.0.2
          ports:
            - containerPort: 8091
          volumeMounts:
            - name: seata-cfg
              mountPath: /seata-server/resources/application.yml
              subPath: application.yml
      volumes:
        - name: seata-cfg
          configMap:
            name: seata-config
---
apiVersion: v1
kind: Service
metadata:
  name: seata-server
  namespace: old-ns
spec:
  type: NodePort
  selector:
    app: seata-server
  ports:
    - name: tcp
      port: 8091
      targetPort: 8091
      nodePort: 30091
`)
	mustWriteFile(t, filepath.Join(rootDir, "application.yml"), "seata:\n  enabled: true\n  service:\n    vgroup-mapping:\n      default_tx_group: default\n")
	mustWriteFile(t, filepath.Join(rootDir, "flyway", "sql", "V1__init.sql"), "CREATE TABLE undo_log (id BIGINT);")
	mustWriteFile(t, filepath.Join(rootDir, "nacos", "seataServer.yaml"), "store:\n  mode: db\n")

	ch, relPath, err := SynthesizeChartFromManifestDir(rootDir, extractDir, "seata-server-1.8.0.2.tar.gz", ParsedBundleMeta{}, nil)
	if err != nil {
		t.Fatalf("SynthesizeChartFromManifestDir failed: %v", err)
	}
	if ch == nil || relPath != "seata-server-1.8.0.2" {
		t.Fatalf("expected synthesized chart at seata-server-1.8.0.2, got ch=%v rel=%q", ch, relPath)
	}
	if ch.Metadata.Name != "seata-server" || ch.Metadata.Version != "1.8.0-2" || ch.Metadata.AppVersion != "1.8.0.2" {
		t.Fatalf("unexpected chart metadata: %+v", ch.Metadata)
	}

	// Render with Helm SDK Dry-Run (ClientOnly) into target namespace "prod-middle".
	cfg := new(action.Configuration)
	cfg.Releases = storage.Init(driver.NewMemory())
	cfg.KubeClient = &kubefake.PrintingKubeClient{}
	cfg.Log = func(string, ...interface{}) {}
	inst := action.NewInstall(cfg)
	inst.DryRun = true
	inst.ClientOnly = true
	inst.ReleaseName = "seata-demo"
	inst.Namespace = "prod-middle"

	vals := chartutil.Values(ch.Values)
	rel, err := inst.Run(ch, vals)
	if err != nil {
		t.Fatalf("Helm Dry-Run failed: %v\nvalues:\n%v", err, ch.Values)
	}
	if !strings.Contains(rel.Manifest, "namespace: prod-middle") {
		t.Fatalf("expected namespace parameterized to prod-middle, got manifest:\n%s", rel.Manifest)
	}
	if strings.Contains(rel.Manifest, "namespace: old-ns") {
		t.Fatalf("unexpected leftover old-ns namespace in manifest:\n%s", rel.Manifest)
	}

	// Verify rendered YAML docs parse cleanly with typed/numeric replicas & nodePort and synthesized ConfigMap.
	var foundCM, foundDeploy, foundSvc bool
	for _, docStr := range splitYAMLDocuments(rel.Manifest) {
		var obj map[string]interface{}
		if err := yaml.Unmarshal([]byte(docStr), &obj); err != nil {
			t.Fatalf("rendered doc invalid YAML: %v\n%s", err, docStr)
		}
		kind, _ := obj["kind"].(string)
		switch kind {
		case "ConfigMap":
			foundCM = true
			data, _ := obj["data"].(map[string]interface{})
			appYML, _ := data["application.yml"].(string)
			if !strings.Contains(appYML, "default_tx_group: default") {
				t.Fatalf("expected application.yml content in ConfigMap, got: %v", data)
			}
		case "Deployment":
			foundDeploy = true
			spec, _ := obj["spec"].(map[string]interface{})
			rep, ok := spec["replicas"].(float64)
			if !ok || rep != 1 {
				t.Fatalf("expected numeric replicas=1, got %T %v", spec["replicas"], spec["replicas"])
			}
		case "Service":
			foundSvc = true
			spec, _ := obj["spec"].(map[string]interface{})
			ports, _ := spec["ports"].([]interface{})
			p0, _ := ports[0].(map[string]interface{})
			np, ok := p0["nodePort"].(float64)
			if !ok || np != 30091 {
				t.Fatalf("expected numeric nodePort=30091, got %T %v", p0["nodePort"], p0["nodePort"])
			}
		}
	}
	if !foundCM || !foundDeploy || !foundSvc {
		t.Fatalf("expected ConfigMap (%v), Deployment (%v), and Service (%v) in rendered manifest", foundCM, foundDeploy, foundSvc)
	}
}

func TestMarketBinarySpecDetection(t *testing.T) {
	redisDir := filepath.Join(t.TempDir(), "redis-cluster-7.2")
	mustWriteFile(t, filepath.Join(redisDir, "deploy.json"), `{
  "runtimeType": "binary",
  "deploymentNames": [{"deploymentName": "redis-cluster"}],
  "servicePorts": [6379, 16379],
  "restart": {"mode": "systemd", "units": ["redis-6379.service", "redis-16379.service"]}
}`)
	spec := DetectBinaryMiddlewareSpec(redisDir, redisDir, nil)
	if spec == nil {
		t.Fatalf("expected non-nil binary spec for redis-cluster")
	}
	if spec.MiddlewareType != "redis" || !reflect.DeepEqual(spec.ServicePorts, []int{6379, 16379}) || spec.RestartMode != "systemd" || len(spec.RestartUnits) != 2 {
		t.Fatalf("unexpected redis binary spec: %+v", spec)
	}

	// Also verify SynthesizeChartFromManifestDir skips binary packages even if a yaml file exists.
	mustWriteFile(t, filepath.Join(redisDir, "sample.yaml"), "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n")
	ch, _, err := SynthesizeChartFromManifestDir(redisDir, redisDir, "redis.tar.gz", ParsedBundleMeta{}, nil)
	if err != nil || ch != nil {
		t.Fatalf("expected binary package to skip YAML synthesis, got ch=%v err=%v", ch, err)
	}

	// MySQL fallback from rootDir basename when deploymentNames is omitted.
	mysqlDir := filepath.Join(t.TempDir(), "mysql-primary-8.0")
	spec2 := DetectBinaryMiddlewareSpec(mysqlDir, mysqlDir, map[string]interface{}{
		"runtimeType":  "BINARY",
		"servicePorts": []interface{}{float64(3306)},
	})
	if spec2 == nil || spec2.MiddlewareType != "mysql" || !reflect.DeepEqual(spec2.ServicePorts, []int{3306}) {
		t.Fatalf("unexpected mysql binary spec: %+v", spec2)
	}
}

func TestMarketSniffChartEnvMetadataAndAppVersionFallback(t *testing.T) {
	ch := &chart.Chart{
		Metadata: &chart.Metadata{
			Name:    "nacos",
			Version: "0.1.5",
		},
		Values: map[string]interface{}{
			"namespace": "middle",
			"image": map[string]interface{}{
				"registry":   "harbor.example.com",
				"repository": "harbor.example.com/middle/nacos-server",
				"tag":        "v2.2.3",
			},
			"persistence": map[string]interface{}{
				"storageClassName": "managed-nfs-storage",
			},
			"nodeSelector": map[string]interface{}{
				"metersphere": "true",
			},
		},
		Templates: []*chart.File{
			{
				Name: "templates/sts.yaml",
				Data: []byte(`apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: nacos
  namespace: {{ .Values.namespace }}
spec:
  template:
    spec:
      nodeSelector:
        workload: middleware
      containers:
        - name: nacos
          image: 10.0.0.155:30500/middle/nacos-server:v2.2.3
  volumeClaimTemplates:
    - spec:
        storageClassName: {{ .Values.persistence.storageClassName | default "managed-nfs-storage" }}
`),
			},
			{
				Name: "templates/rbac.yaml",
				Data: []byte("apiVersion: rbac.authorization.k8s.io/v1\nkind: Role\nmetadata:\n  name: nacos-role\n---\napiVersion: rbac.authorization.k8s.io/v1\nkind: RoleBinding\nmetadata:\n  name: nacos-rb\n"),
			},
		},
	}

	nsKey, regs, scs, labels, rbac := SniffChartEnvMetadata(ch)
	if nsKey != "namespace" {
		t.Fatalf("expected namespaceValueKey=namespace, got %q", nsKey)
	}
	if !reflect.DeepEqual(regs, []string{"10.0.0.155:30500", "harbor.example.com"}) {
		t.Fatalf("unexpected registries: %v", regs)
	}
	if !reflect.DeepEqual(scs, []string{"managed-nfs-storage"}) {
		t.Fatalf("unexpected storageClasses: %v", scs)
	}
	if !reflect.DeepEqual(labels, []string{"metersphere=true", "workload=middleware"}) {
		t.Fatalf("unexpected requiredNodeLabels: %v", labels)
	}
	if !reflect.DeepEqual(rbac, []string{"Role", "RoleBinding"}) {
		t.Fatalf("unexpected rbacResources: %v", rbac)
	}

	if got := ResolveEffectiveAppVersion(ch.Metadata, []ParsedMarketImage{{ImageTag: "v2.2.3"}}); got != "v2.2.3" {
		t.Fatalf("expected image tag fallback v2.2.3, got %q", got)
	}
	if got := ResolveEffectiveAppVersion(ch.Metadata, nil); got != "0.1.5" {
		t.Fatalf("expected chart version fallback 0.1.5, got %q", got)
	}
}
