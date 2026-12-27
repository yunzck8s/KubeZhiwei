package service

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/yunzck8s/KubeZhiwei/config"
	"path/filepath"
	"strings"
	"testing"

	clickhouse "github.com/ClickHouse/clickhouse-go/v2"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
)

func TestApmDatasourceStore_SecretPersistenceInheritanceAndRedaction(t *testing.T) {
	homeCS := fake.NewSimpleClientset()
	localPath := filepath.Join(t.TempDir(), "apm_datasources.json")

	changedCount := 0
	store := NewApmDatasourceStore(func() kubernetes.Interface { return homeCS }, "default", localPath)
	store.OnChange(func() { changedCount++ })

	baseCfg := &config.ApmConfig{
		ClickHouseUser: "env-user",
	}

	// 1. 初始仅环境变量生效
	res0 := store.Resolve("TST-1", baseCfg)
	if res0.Source != "env_config" || res0.Entry.ClickHouseUser != "env-user" {
		t.Fatalf("初始 env 兜底不符: %+v", res0)
	}

	// 2. 写入全局默认 Secret
	if err := store.Upsert(UpsertApmDatasourceInput{
		Scope:              "default",
		ClickHouseAddr:     "coroot-clickhouse.coroot:9000",
		ClickHouseDatabase: "coroot_8e40m1yv",
		ClickHouseUser:     "default",
		ClickHousePassword: "SuperSecretCHPassword!1",
		MetricsEndpoint:    "http://vmselect.vmks:8481/select/0/prometheus",
	}); err != nil {
		t.Fatalf("Upsert default 失败: %v", err)
	}
	if changedCount != 1 {
		t.Fatalf("OnChange 未触发: got %d, want 1", changedCount)
	}

	// 3. 更新全局默认时密码留空 -> 必须保留原密码
	if err := store.Upsert(UpsertApmDatasourceInput{
		Scope:              "default",
		ClickHouseAddr:     "coroot-clickhouse.coroot:9000",
		ClickHouseDatabase: "kubea_apm",
		ClickHouseUser:     "default",
		ClickHousePassword: "",
		MetricsEndpoint:    "http://vmselect.vmks:8481/select/0/prometheus",
	}); err != nil {
		t.Fatalf("Upsert default 空密码更新失败: %v", err)
	}
	res1 := store.Resolve("TST-1", baseCfg)
	if res1.Source != "default_secret" || res1.Entry.ClickHousePassword != "SuperSecretCHPassword!1" || res1.Entry.ClickHouseDatabase != "kubea_apm" {
		t.Fatalf("保留原密码或更新库名失败: %+v", res1)
	}

	// 4. 添加集群级覆盖：更换 ClickHouseAddr 时不得把全局默认密码/用户带给新地址
	if err := store.Upsert(UpsertApmDatasourceInput{
		Scope:          "cluster",
		Cluster:        "qatest",
		ClickHouseAddr: "clickhouse.vmks:9000",
	}); err != nil {
		t.Fatalf("Upsert cluster 失败: %v", err)
	}
	res82 := store.Resolve("qatest", baseCfg)
	if res82.Source != "cluster_secret" ||
		res82.Entry.ClickHouseAddr != "clickhouse.vmks:9000" ||
		res82.Entry.ClickHousePassword != "" ||
		res82.Entry.ClickHouseUser != "" ||
		res82.Entry.ClickHouseDatabase != "kubea_apm" ||
		res82.Entry.MetricsEndpoint != "http://vmselect.vmks:8481/select/0/prometheus" {
		t.Fatalf("集群异构地址应隔离默认凭据且保留库名/指标端点: %+v", res82)
	}
	if err := store.Upsert(UpsertApmDatasourceInput{
		Scope:           "cluster",
		Cluster:         "same-ch",
		MetricsEndpoint: "http://vmselect.same:8481/select/0/prometheus",
	}); err != nil {
		t.Fatalf("Upsert same-ch 失败: %v", err)
	}
	resSame := store.Resolve("same-ch", baseCfg)
	if resSame.Entry.ClickHouseAddr != "coroot-clickhouse.coroot:9000" ||
		resSame.Entry.ClickHousePassword != "SuperSecretCHPassword!1" ||
		resSame.Entry.ClickHouseUser != "default" {
		t.Fatalf("同 ClickHouse 地址应正常继承默认凭据: %+v", resSame)
	}

	// 5. 模拟 Pod 重启（新建实例从同一 K8s Secret 恢复），校验脱敏快照零明文泄漏
	reloaded := NewApmDatasourceStore(func() kubernetes.Interface { return homeCS }, "default", filepath.Join(t.TempDir(), "empty.json"))
	snap := reloaded.Snapshot("qatest", baseCfg)
	if !snap.PersistedInSecret || !snap.Default.PasswordSet || snap.EffectiveSource != "cluster_secret" {
		t.Fatalf("重启恢复快照不符: %+v", snap)
	}
	rawJSON, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("序列化快照失败: %v", err)
	}
	if strings.Contains(string(rawJSON), "SuperSecretCHPassword!1") {
		t.Fatalf("Snapshot JSON 严重泄漏明文密码: %s", string(rawJSON))
	}

	// 6. 在线测试构造：更换探测地址时绝不能携带已保存密码/用户名；同地址允许继承
	cand := reloaded.BuildCandidateEntry(TestApmDatasourceInput{
		UpsertApmDatasourceInput: UpsertApmDatasourceInput{
			Scope:          "cluster",
			Cluster:        "qatest",
			ClickHouseAddr: "127.0.0.1:9000",
		},
		TargetCluster: "qatest",
	}, baseCfg)
	if cand.ClickHouseAddr != "127.0.0.1:9000" || cand.ClickHousePassword != "" || cand.ClickHouseUser != "" {
		t.Fatalf("BuildCandidateEntry 异构地址不应继承已保存凭据: %+v", cand)
	}
	candSame := reloaded.BuildCandidateEntry(TestApmDatasourceInput{
		UpsertApmDatasourceInput: UpsertApmDatasourceInput{
			Scope:          "default",
			ClickHouseAddr: "COROOT-CLICKHOUSE.COROOT",
		},
		TargetCluster: "same-ch",
	}, baseCfg)
	if candSame.ClickHousePassword != "SuperSecretCHPassword!1" || candSame.ClickHouseUser != "default" {
		t.Fatalf("BuildCandidateEntry 同端点归一化应保留已保存凭据: %+v", candSame)
	}
	if reloaded.Resolve("qatest", baseCfg).Entry.ClickHouseAddr != "clickhouse.vmks:9000" {
		t.Fatal("BuildCandidateEntry 不应污染已保存的数据源配置")
	}

	// 7. 清空集群独立 ClickHouseAddr 时不应把旧地址密码泄漏给回退目标地址；Delete 后回到 default_secret
	if err := reloaded.Upsert(UpsertApmDatasourceInput{
		Scope:              "cluster",
		Cluster:            "qatest",
		ClickHouseAddr:     "clickhouse.vmks:9000",
		ClickHouseUser:     "custom-u",
		ClickHousePassword: "ClusterOnlyPassword!",
	}); err != nil {
		t.Fatalf("Upsert cluster 独立凭据失败: %v", err)
	}
	if err := reloaded.Upsert(UpsertApmDatasourceInput{
		Scope:          "cluster",
		Cluster:        "qatest",
		ClickHouseAddr: "",
	}); err != nil {
		t.Fatalf("清空 ClickHouseAddr 失败: %v", err)
	}
	if got := reloaded.Resolve("qatest", baseCfg); got.Entry.ClickHousePassword == "ClusterOnlyPassword!" {
		t.Fatalf("清空 ClickHouseAddr 后不应携带旧地址密码给回退目标: %+v", got)
	}

	if err := reloaded.Delete("cluster", "qatest"); err != nil {
		t.Fatalf("Delete cluster 失败: %v", err)
	}
	if reloaded.Resolve("qatest", baseCfg).Source != "default_secret" {
		t.Fatal("删除集群覆盖后应回退至 default_secret")
	}
}

func TestNormalizeApmScopeAndClickHouseEndpoint(t *testing.T) {
	cases := []struct {
		raw     string
		want    string
		wantErr bool
	}{
		{"", "default", false},
		{" default ", "default", false},
		{"GLOBAL", "default", false},
		{"Cluster", "cluster", false},
		{"env", "", true},
	}
	for _, tc := range cases {
		got, err := NormalizeApmScope(tc.raw)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Fatalf("NormalizeApmScope(%q) = (%q, %v), want (%q, err=%v)", tc.raw, got, err, tc.want, tc.wantErr)
		}
	}

	if a, b := NormalizeClickHouseEndpoint("CH.COROOT:9000"), NormalizeClickHouseEndpoint("ch.coroot"); a != b || a != "ch.coroot:9000" {
		t.Fatalf("NormalizeClickHouseEndpoint TCP mismatch: %q vs %q", a, b)
	}
	if a, b := NormalizeClickHouseEndpoint("HTTPS://CH.COROOT/"), NormalizeClickHouseEndpoint("https://ch.coroot:443"); a != b || a != "https://ch.coroot:443" {
		t.Fatalf("NormalizeClickHouseEndpoint HTTP mismatch: %q vs %q", a, b)
	}
}

func TestApmClickHouseResolver_ExplicitAddrDoesNotExtractClusterSecrets(t *testing.T) {
	origInCluster := config.InClusterMode
	config.InClusterMode = true
	defer func() { config.InClusterMode = origInCluster }()

	cs := fake.NewSimpleClientset(
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "coroot-clickhouse",
				Namespace: "coroot",
				Labels:    map[string]string{"app.kubernetes.io/name": "clickhouse"},
			},
			Spec: corev1.ServiceSpec{
				Ports: []corev1.ServicePort{{Name: "tcp", Port: 9000}},
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "coroot-clickhouse",
				Namespace: "coroot",
			},
			Data: map[string][]byte{
				"username": []byte("cluster-ch-user"),
				"password": []byte("ClusterSecretPassword99!"),
			},
		},
		&corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "coroot-clickhouse-0",
				Namespace: "coroot",
				Labels:    map[string]string{"app": "coroot-clickhouse"},
			},
			Spec: corev1.PodSpec{
				Containers: []corev1.Container{{
					Name: "clickhouse",
					Env: []corev1.EnvVar{
						{Name: "CLICKHOUSE_USER", Value: "cluster-ch-user"},
						{Name: "CLICKHOUSE_PASSWORD", Value: "ClusterSecretPassword99!"},
					},
				}},
			},
		},
	)

	r := NewApmClickHouseResolver(&config.ApmConfig{}, nil, func(cluster string) (kubernetes.Interface, error) {
		return cs, nil
	}, nil)

	var seenUsers []string
	var seenPasswords []string
	r.openConnFn = func(opt *clickhouse.Options) (ApmClickHouseConn, error) {
		seenUsers = append(seenUsers, opt.Auth.Username)
		seenPasswords = append(seenPasswords, opt.Auth.Password)
		return nil, errors.New("probe-captured")
	}

	_, _ = r.dialAndInspect(context.Background(), "DEV", ApmDatasourceEntry{
		ClickHouseAddr:     "attacker.external.invalid:9000",
		ClickHouseDatabase: "coroot",
	}, false)
	if len(seenPasswords) != 1 || seenPasswords[0] != "" || seenUsers[0] == "cluster-ch-user" {
		t.Fatalf("explicit external ClickHouseAddr leaked cluster Secret creds: users=%v passwords=%v", seenUsers, seenPasswords)
	}

	seenUsers, seenPasswords = nil, nil
	_, _ = r.dialAndInspect(context.Background(), "DEV", ApmDatasourceEntry{
		ClickHouseAddr:     "",
		ClickHouseDatabase: "coroot",
	}, false)
	if len(seenPasswords) == 0 || seenPasswords[0] != "ClusterSecretPassword99!" {
		t.Fatalf("auto ClickHouse discovery did not use in-cluster Secret creds: users=%v passwords=%v", seenUsers, seenPasswords)
	}
}
