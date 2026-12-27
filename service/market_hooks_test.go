package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/yaml"
)

func TestMarketHooks_DiscoverPackExtractRoundtripAndRejections(t *testing.T) {
	if got := DiscoverBundleHooks(t.TempDir()); got != nil {
		t.Fatalf("expected nil hooks spec for empty dir, got %+v", got)
	}

	root := t.TempDir()
	mustMkdirAll := func(p string) {
		t.Helper()
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mustWriteFile := func(p, content string) {
		t.Helper()
		mustMkdirAll(filepath.Dir(p))
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	mustWriteFile(filepath.Join(root, "flyway", "upgradeInfo.json"), `{"default_database":"seata","dialect":"mysql"}`)
	mustWriteFile(filepath.Join(root, "flyway", "flyway_run.yml"), "image: harbor.example.com/kubernetes/flyway:v18\ndatabase: seata\n")
	mustWriteFile(filepath.Join(root, "flyway", "seata_sql", "mysql", "V000002__branch.sql"), "CREATE TABLE branch_table (id BIGINT);")
	mustWriteFile(filepath.Join(root, "flyway", "seata_sql", "mysql", "V000001__global.sql"), "CREATE TABLE global_table (id BIGINT);")
	mustWriteFile(filepath.Join(root, "nacos", "seataServer.yaml"), "store:\n  mode: db\n")
	mustWriteFile(filepath.Join(root, "nacos", "extra.properties"), "service.vgroupMapping.default_tx_group=default\n")
	mustWriteFile(filepath.Join(root, "application.yml"), "seata:\n  config:\n    nacos:\n      namespace: seata-ns\n      group: SEATA_GROUP\n")

	spec := DiscoverBundleHooks(root)
	if spec == nil || spec.Flyway == nil || spec.Nacos == nil {
		t.Fatalf("expected both flyway and nacos specs, got %+v", spec)
	}
	if !spec.Flyway.Enabled || !spec.Flyway.HasUpgradeInfo || spec.Flyway.Dialect != "mysql" {
		t.Fatalf("unexpected flyway spec: %+v", spec.Flyway)
	}
	if spec.Flyway.ToolImageHint != "harbor.example.com/kubernetes/flyway:v18" || spec.Flyway.DefaultDatabase != "seata" {
		t.Fatalf("unexpected flyway hints: %+v", spec.Flyway)
	}
	if spec.Flyway.SQLCount != 2 || len(spec.Flyway.SQLFiles) != 2 || spec.Flyway.SQLFiles[0] != "seata_sql/mysql/V000001__global.sql" {
		t.Fatalf("unexpected flyway sql files: %+v", spec.Flyway.SQLFiles)
	}
	if !spec.Nacos.Enabled || spec.Nacos.DefaultNamespace != "seata-ns" || spec.Nacos.DefaultGroup != "SEATA_GROUP" {
		t.Fatalf("unexpected nacos spec: %+v", spec.Nacos)
	}
	if len(spec.Nacos.ConfigFiles) != 2 || spec.Nacos.ConfigFiles[0] != "extra.properties" {
		t.Fatalf("unexpected nacos config files: %+v", spec.Nacos.ConfigFiles)
	}

	tgz1, err := PackHooksArchive(root, spec)
	if err != nil {
		t.Fatalf("PackHooksArchive failed: %v", err)
	}
	tgz2, err := PackHooksArchive(root, spec)
	if err != nil {
		t.Fatalf("second PackHooksArchive failed: %v", err)
	}
	if !bytes.Equal(tgz1, tgz2) {
		t.Fatalf("expected deterministic hooks archive bytes")
	}

	flywayFiles, nacosFiles, err := ExtractHooksArchiveSafe(tgz1)
	if err != nil {
		t.Fatalf("ExtractHooksArchiveSafe failed: %v", err)
	}
	if len(flywayFiles) != 4 || len(nacosFiles) != 2 {
		t.Fatalf("unexpected extracted counts flyway=%d nacos=%d", len(flywayFiles), len(nacosFiles))
	}
	if string(flywayFiles["seata_sql/mysql/V000001__global.sql"]) != "CREATE TABLE global_table (id BIGINT);" {
		t.Fatalf("unexpected extracted sql content: %q", string(flywayFiles["seata_sql/mysql/V000001__global.sql"]))
	}

	// Reject *.sh in PackHooksArchive
	shRoot := t.TempDir()
	mustWriteFile(filepath.Join(shRoot, "flyway", "run.sh"), "#!/bin/sh\necho hi\n")
	if _, err := PackHooksArchive(shRoot, nil); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest packing .sh file, got %v", err)
	}

	// Reject ZipSlip, symlink, hardlink, and .sh in ExtractHooksArchiveSafe
	buildRawTarGz := func(headers ...tar.Header) []byte {
		var buf bytes.Buffer
		gw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gw)
		for _, h := range headers {
			hdr := h
			if hdr.Typeflag == 0 {
				hdr.Typeflag = tar.TypeReg
			}
			var body []byte
			if hdr.Typeflag == tar.TypeReg {
				body = []byte("ok")
				hdr.Size = int64(len(body))
			}
			if err := tw.WriteHeader(&hdr); err != nil {
				t.Fatal(err)
			}
			if len(body) > 0 {
				if _, err := tw.Write(body); err != nil {
					t.Fatal(err)
				}
			}
		}
		_ = tw.Close()
		_ = gw.Close()
		return buf.Bytes()
	}

	for _, tc := range []struct {
		name string
		tgz  []byte
	}{
		{"zipslip", buildRawTarGz(tar.Header{Name: "flyway/../../etc/passwd", Mode: 0o644})},
		{"symlink", buildRawTarGz(tar.Header{Name: "flyway/link.sql", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Mode: 0o777})},
		{"hardlink", buildRawTarGz(tar.Header{Name: "nacos/hard.yaml", Typeflag: tar.TypeLink, Linkname: "other", Mode: 0o644})},
		{"shell_script", buildRawTarGz(tar.Header{Name: "flyway/init.sh", Mode: 0o755})},
	} {
		if _, _, err := ExtractHooksArchiveSafe(tc.tgz); !errors.Is(err, ErrBadRequest) {
			t.Fatalf("%s: expected ErrBadRequest, got %v", tc.name, err)
		}
	}

	// Reject >512 files
	var many []tar.Header
	for i := 0; i < maxHooksArchiveFileCount+1; i++ {
		many = append(many, tar.Header{Name: fmt.Sprintf("flyway/V%04d__m.sql", i), Mode: 0o644})
	}
	if _, _, err := ExtractHooksArchiveSafe(buildRawTarGz(many...)); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for >512 files, got %v", err)
	}

	// Verify password JSON never echoes back and RedactSecretValues masks secrets
	var flyIn MarketFlywayHookInput
	if err := json.Unmarshal([]byte(`{"enabled":true,"db_host":"10.0.0.1","db_port":3306,"db_name":"seata","db_user":"root","db_password":"Pwd!@#Value"}`), &flyIn); err != nil {
		t.Fatal(err)
	}
	if flyIn.DBPassword != "Pwd!@#Value" {
		t.Fatalf("expected unmarshaled DBPassword")
	}
	marshaledFly, err := json.Marshal(flyIn)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(marshaledFly), "Pwd!@#Value") {
		t.Fatalf("MarshalJSON leaked DBPassword: %s", marshaledFly)
	}

	preview := BuildMarketHooksPreview(spec, &MarketDeployHooksInput{Flyway: &flyIn})
	rawPreview, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawPreview), `:null`) {
		t.Fatalf("MarketHooksPreview marshaled nil slice as null: %s", rawPreview)
	}
	if got := RedactSecretValues("connect with Pwd!@#Value failed", "Pwd!@#Value"); strings.Contains(got, "Pwd!@#Value") || !strings.Contains(got, "***") {
		t.Fatalf("unexpected redacted text: %q", got)
	}
}

func TestMarketHooks_FlywayJobLifecycleAndCleanup(t *testing.T) {
	prevPoll := flywayJobPollInterval
	flywayJobPollInterval = 5 * time.Millisecond
	defer func() { flywayJobPollInterval = prevPoll }()

	secretPwd := "FlywaySecret#2026!"
	files := map[string][]byte{
		"upgradeInfo.json":                     []byte(`{"version":"1.8.0"}`),
		"seata_sql/mysql/V000001__initial.sql": []byte("CREATE TABLE t1 (id INT);"),
	}
	input := MarketFlywayHookInput{
		Enabled:    true,
		DBHost:     "mysql.middle.svc",
		DBPort:     3306,
		DBName:     "seata",
		DBUser:     "seata_admin",
		DBPassword: secretPwd,
	}

	// 1. Validation rejections
	if err := ExecuteFlywayMigrationJob(context.Background(), nil, "middle", "task-1", "flyway:v18", files, input, nil); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for nil client, got %v", err)
	}
	badHost := input
	badHost.DBHost = "mysql.svc\nrm -rf /"
	if err := ExecuteFlywayMigrationJob(context.Background(), fake.NewSimpleClientset(), "middle", "task-1", "flyway:v18", files, badHost, nil); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("expected ErrBadRequest for control char in DBHost, got %v", err)
	}

	// 2. Success path: verify Secret, ConfigMap items, Job args/env, log masking, and cleanup
	cs := fake.NewSimpleClientset()
	var logMu sync.Mutex
	var logs []string
	logFn := func(msg string) {
		logMu.Lock()
		logs = append(logs, msg)
		logMu.Unlock()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- ExecuteFlywayMigrationJob(ctx, cs, "middle", "mrt_abc123456789", "harbor.example.com/kubernetes/flyway:v18", files, input, logFn)
	}()

	var createdJob *batchv1.Job
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		jobs, err := cs.BatchV1().Jobs("middle").List(ctx, metav1.ListOptions{})
		if err == nil && len(jobs.Items) == 1 {
			createdJob = &jobs.Items[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if createdJob == nil {
		t.Fatalf("expected flyway Job to be created")
	}

	cmName := "kubea-flyway-mrt-abc123456789"
	secName := "kubea-flyway-sec-mrt-abc123456789"
	if createdJob.Name != cmName {
		t.Fatalf("unexpected job name %q, want %q", createdJob.Name, cmName)
	}
	if createdJob.Spec.BackoffLimit == nil || *createdJob.Spec.BackoffLimit != 0 {
		t.Fatalf("expected backoffLimit=0")
	}
	if createdJob.Spec.ActiveDeadlineSeconds == nil || *createdJob.Spec.ActiveDeadlineSeconds != 300 {
		t.Fatalf("expected activeDeadlineSeconds=300")
	}
	if createdJob.Spec.TTLSecondsAfterFinished == nil || *createdJob.Spec.TTLSecondsAfterFinished != 300 {
		t.Fatalf("expected ttlSecondsAfterFinished=300")
	}

	sec, err := cs.CoreV1().Secrets("middle").Get(ctx, secName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("expected ephemeral secret %s to exist while job running: %v", secName, err)
	}
	if string(sec.Data["DB_PASSWORD"]) != secretPwd || string(sec.Data["DB_PORT"]) != "3306" {
		t.Fatalf("unexpected secret data keys/values")
	}

	cm, err := cs.CoreV1().ConfigMaps("middle").Get(ctx, cmName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("expected configmap %s to exist while job running: %v", cmName, err)
	}
	if len(cm.Data) != 2 {
		t.Fatalf("expected 2 ConfigMap data entries, got %d", len(cm.Data))
	}

	c := createdJob.Spec.Template.Spec.Containers[0]
	if len(c.Args) != 6 || c.Args[4] != "$(DB_PASSWORD)" || c.Args[5] != "/pdm_file" {
		t.Fatalf("unexpected container args: %v", c.Args)
	}
	if len(c.Env) != 5 || c.Env[4].ValueFrom == nil || c.Env[4].ValueFrom.SecretKeyRef.Name != secName {
		t.Fatalf("expected secretKeyRef env vars pointing to %s", secName)
	}
	proj := createdJob.Spec.Template.Spec.Volumes[0].Projected
	if proj == nil || len(proj.Sources) != 1 || proj.Sources[0].ConfigMap == nil {
		t.Fatalf("expected Projected ConfigMap volume")
	}
	items := proj.Sources[0].ConfigMap.Items
	if len(items) != 2 || items[0].Path != "seata_sql/mysql/V000001__initial.sql" || items[1].Path != "upgradeInfo.json" {
		t.Fatalf("unexpected ConfigMap items paths: %+v", items)
	}

	// Mark Job succeeded
	createdJob.Status.Succeeded = 1
	createdJob.Status.Conditions = []batchv1.JobCondition{{Type: batchv1.JobComplete, Status: corev1.ConditionTrue}}
	if _, err := cs.BatchV1().Jobs("middle").UpdateStatus(ctx, createdJob, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := <-errCh; err != nil {
		t.Fatalf("expected Flyway job to succeed, got %v", err)
	}
	if _, err := cs.CoreV1().Secrets("middle").Get(ctx, secName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected ephemeral secret to be deleted after completion, got %v", err)
	}
	if _, err := cs.CoreV1().ConfigMaps("middle").Get(ctx, cmName, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected temporary configmap to be deleted after completion, got %v", err)
	}
	for _, line := range logs {
		if strings.Contains(line, secretPwd) {
			t.Fatalf("password leaked into Flyway logs: %s", line)
		}
	}

	// 3. Failure path: ensure error masked and temp resources still cleaned up
	csFail := fake.NewSimpleClientset()
	logs = nil
	errChFail := make(chan error, 1)
	go func() {
		errChFail <- ExecuteFlywayMigrationJob(ctx, csFail, "middle", "mrt_failcase1", "flyway:v18", files, input, logFn)
	}()

	var failJob *batchv1.Job
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		jobs, err := csFail.BatchV1().Jobs("middle").List(ctx, metav1.ListOptions{})
		if err == nil && len(jobs.Items) == 1 {
			failJob = &jobs.Items[0]
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if failJob == nil {
		t.Fatalf("expected failure test Job to be created")
	}
	failJob.Status.Failed = 1
	failJob.Status.Conditions = []batchv1.JobCondition{{
		Type:    batchv1.JobFailed,
		Status:  corev1.ConditionTrue,
		Reason:  "BackoffLimitExceeded",
		Message: "login failed using password=" + secretPwd,
	}}
	if _, err := csFail.BatchV1().Jobs("middle").UpdateStatus(ctx, failJob, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	failErr := <-errChFail
	if failErr == nil {
		t.Fatalf("expected error on failed Job")
	}
	if strings.Contains(failErr.Error(), secretPwd) {
		t.Fatalf("password leaked in error message: %v", failErr)
	}
	if _, err := csFail.CoreV1().Secrets("middle").Get(ctx, "kubea-flyway-sec-mrt-failcase1", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected ephemeral secret cleanup on failure, got %v", err)
	}
	if _, err := csFail.CoreV1().ConfigMaps("middle").Get(ctx, "kubea-flyway-mrt-failcase1", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected configmap cleanup on failure, got %v", err)
	}
}

func TestMarketHooks_NacosConfigImportAndSSRF(t *testing.T) {
	// 1. SSRF rejection checks (with loopback disabled)
	allowLoopbackForTest = false
	for _, blocked := range []string{
		"169.254.169.254:8848",
		"http://169.254.169.254:8848",
		"100.100.100.200:8848",
		"127.0.0.1:8848",
		"localhost:8848",
	} {
		err := ExecuteNacosConfigHook(context.Background(), nil, map[string][]byte{"a.yaml": []byte("k: v")}, MarketNacosHookInput{
			Enabled: true,
			Servers: []string{blocked},
		}, nil)
		if !errors.Is(err, ErrBadRequest) {
			t.Fatalf("expected ErrBadRequest SSRF rejection for %q, got %v", blocked, err)
		}
	}

	// Enable loopback for httptest.NewServer
	allowLoopbackForTest = true
	defer func() { allowLoopbackForTest = false }()

	var mu sync.Mutex
	namespaces := map[string]bool{}
	configs := map[string]string{}
	configTypes := map[string]string{}
	postCalls := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch r.URL.Path {
		case "/nacos/v1/auth/login":
			if r.FormValue("username") != "nacos-user" || r.FormValue("password") != "NacosLoginPwd!99" {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"accessToken":"tok-secret-xyz"}`))
		case "/nacos/v1/console/namespaces":
			ns := r.FormValue("customNamespaceId")
			mu.Lock()
			namespaces[ns] = true
			mu.Unlock()
			_, _ = w.Write([]byte("true"))
		case "/nacos/v1/cs/configs":
			dataID := r.FormValue("dataId")
			group := r.FormValue("group")
			tenant := r.FormValue("tenant")
			key := tenant + "|" + group + "|" + dataID
			if r.Method == http.MethodGet {
				mu.Lock()
				val, ok := configs[key]
				mu.Unlock()
				if !ok {
					http.Error(w, "config data not exist", http.StatusNotFound)
					return
				}
				_, _ = w.Write([]byte(val))
				return
			}
			if r.Method == http.MethodPost {
				mu.Lock()
				configs[key] = r.FormValue("content")
				configTypes[key] = r.FormValue("type")
				postCalls++
				mu.Unlock()
				_, _ = w.Write([]byte("true"))
				return
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	nacosYAML := `store:
  mode: db
  db:
    datasource: druid
    dbType: mysql
    url: jdbc:mysql://127.0.0.1:3306/seata_old?useUnicode=true&rewriteBatchedStatements=true
    user: old_user
    password: old_password
`
	files := map[string][]byte{
		"seataServer.yaml": []byte(nacosYAML),
	}

	var logLines []string
	logFn := func(msg string) {
		logLines = append(logLines, msg)
	}

	nacosPwd := "NacosLoginPwd!99"
	dbPwd := "SeataDBPwd$2026"
	baseInput := MarketNacosHookInput{
		Enabled:    true,
		Servers:    []string{srv.URL},
		Namespace:  "seata-prod",
		Group:      "SEATA_GROUP",
		Username:   "nacos-user",
		Password:   nacosPwd,
		DBHost:     "mysql-prod.middle.svc",
		DBPort:     3307,
		DBName:     "seata_v2",
		DBUser:     "seata_svc",
		DBPassword: dbPwd,
	}

	// 2. First import: creates namespace + publishes rewritten config
	if err := ExecuteNacosConfigHook(context.Background(), nil, files, baseInput, logFn); err != nil {
		t.Fatalf("ExecuteNacosConfigHook create failed: %v", err)
	}
	if !namespaces["seata-prod"] {
		t.Fatalf("expected namespace seata-prod to be created")
	}
	key := "seata-prod|SEATA_GROUP|seataServer.yaml"
	if configTypes[key] != "yaml" {
		t.Fatalf("expected config type yaml, got %q", configTypes[key])
	}
	var parsed map[string]interface{}
	if err := yaml.Unmarshal([]byte(configs[key]), &parsed); err != nil {
		t.Fatalf("unmarshal published yaml failed: %v", err)
	}
	dbSection := parsed["store"].(map[string]interface{})["db"].(map[string]interface{})
	wantURL := "jdbc:mysql://mysql-prod.middle.svc:3307/seata_v2?useUnicode=true&rewriteBatchedStatements=true"
	if dbSection["url"] != wantURL || dbSection["user"] != "seata_svc" || dbSection["password"] != dbPwd {
		t.Fatalf("unexpected rewritten DB config: %+v", dbSection)
	}
	for _, line := range logLines {
		if strings.Contains(line, nacosPwd) || strings.Contains(line, dbPwd) {
			t.Fatalf("password leaked into Nacos hook log: %s", line)
		}
	}

	// 3. skip_existing: skips existing config (no additional POST)
	prevPosts := postCalls
	configs[key] = "sentinel: keep-me\n"
	if err := ExecuteNacosConfigHook(context.Background(), nil, files, baseInput, logFn); err != nil {
		t.Fatalf("ExecuteNacosConfigHook skip_existing failed: %v", err)
	}
	if postCalls != prevPosts || configs[key] != "sentinel: keep-me\n" {
		t.Fatalf("expected skip_existing not to overwrite existing config, postCalls=%d", postCalls)
	}

	// 4. overwrite: updates existing config
	overwriteIn := baseInput
	overwriteIn.OverwritePolicy = HooksOverwritePolicyOverwrite
	if err := ExecuteNacosConfigHook(context.Background(), nil, files, overwriteIn, logFn); err != nil {
		t.Fatalf("ExecuteNacosConfigHook overwrite failed: %v", err)
	}
	if postCalls != prevPosts+1 || !strings.Contains(configs[key], "mysql-prod.middle.svc:3307/seata_v2") {
		t.Fatalf("expected overwrite to update config, content=%s", configs[key])
	}

	// 5. Fallback to cluster nacos-config when Servers is empty
	nacosCMNamespace, nacosCMName := nacosConfigMapRef()
	cs := fake.NewSimpleClientset(&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name:      nacosCMName,
			Namespace: nacosCMNamespace,
		},
		Data: map[string]string{
			nacosCMURLKey:  srv.URL,
			nacosCMUserKey: "nacos-user",
			nacosCMPassKey: nacosPwd,
		},
	})
	cmInput := MarketNacosHookInput{
		Enabled:         true,
		Namespace:       "seata-cm-ns",
		Group:           "DEFAULT_GROUP",
		OverwritePolicy: HooksOverwritePolicyOverwrite,
	}
	if err := ExecuteNacosConfigHook(context.Background(), cs, map[string][]byte{"app.properties": []byte("a=1")}, cmInput, logFn); err != nil {
		t.Fatalf("ExecuteNacosConfigHook nacos-config fallback failed: %v", err)
	}
	if configs["seata-cm-ns|DEFAULT_GROUP|app.properties"] != "a=1" || configTypes["seata-cm-ns|DEFAULT_GROUP|app.properties"] != "properties" {
		t.Fatalf("unexpected nacos-config fallback result: %q (%s)", configs["seata-cm-ns|DEFAULT_GROUP|app.properties"], configTypes["seata-cm-ns|DEFAULT_GROUP|app.properties"])
	}
}

func TestExecuteNacosConfigHook_BlocksHTTPRedirects(t *testing.T) {
	prevLoopback := allowLoopbackForTest
	allowLoopbackForTest = true
	defer func() { allowLoopbackForTest = prevLoopback }()

	var mu sync.Mutex
	targetHits := 0
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		targetHits++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v1/auth/login") {
			_, _ = w.Write([]byte(`{"accessToken":"secret-tok","tokenTtl":18000}`))
			return
		}
		http.Redirect(w, r, targetSrv.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	defer redirSrv.Close()

	err := ExecuteNacosConfigHook(
		context.Background(),
		nil,
		map[string][]byte{"app.yml": []byte("a: 1")},
		MarketNacosHookInput{
			Enabled:   true,
			Servers:   []string{redirSrv.URL},
			Namespace: "ns-redir",
			Username:  "nacos",
			Password:  "secret-pwd",
		},
		nil,
	)
	if err == nil {
		t.Fatalf("expected error when Nacos endpoint responds with redirect")
	}
	mu.Lock()
	hits := targetHits
	mu.Unlock()
	if hits != 0 {
		t.Fatalf("expected HTTP redirect NOT to be followed, target received %d hits", hits)
	}
}
