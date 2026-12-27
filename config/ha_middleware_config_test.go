package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestApplyHARBACDefaultsAndEnv_Defaults(t *testing.T) {
	cfg := &AppConfig{}
	ApplyHARBACDefaultsAndEnv(cfg)

	if cfg.Postgres.Port != DefaultPGPort || cfg.Postgres.Database != DefaultPGDatabase || cfg.Postgres.User != DefaultPGUser || cfg.Postgres.SSLMode != DefaultPGSSLMode {
		t.Fatalf("unexpected Postgres defaults: %+v", cfg.Postgres)
	}
	if cfg.Postgres.MaxOpenConns != DefaultPGMaxOpenConns || cfg.Postgres.MaxIdleConns != DefaultPGMaxIdleConns {
		t.Fatalf("unexpected Postgres pool defaults: %+v", cfg.Postgres)
	}
	if cfg.Postgres.ConnMaxLifetimeDuration() != 30*time.Minute || cfg.Postgres.ConnMaxIdleTimeDuration() != 5*time.Minute {
		t.Fatalf("unexpected Postgres durations: life=%v idle=%v", cfg.Postgres.ConnMaxLifetimeDuration(), cfg.Postgres.ConnMaxIdleTimeDuration())
	}
	if !cfg.Postgres.ShouldAutoMigrate() || cfg.Postgres.QueryTimeout() != 10*time.Second || cfg.Postgres.IsConfigured() {
		t.Fatalf("unexpected Postgres migrate/timeout/configured defaults: %+v", cfg.Postgres)
	}
	if cfg.Redis.Addrs == nil || len(cfg.Redis.Addrs) != 0 || !cfg.Redis.ShouldUseSentinelAuth() {
		t.Fatalf("expected non-nil empty Redis.Addrs & default SentinelAuth=true, got %#v", cfg.Redis)
	}
	if cfg.Redis.DialTimeout() != 5*time.Second || cfg.Redis.ReadTimeout() != 3*time.Second || cfg.Redis.PoolSize != 32 {
		t.Fatalf("unexpected Redis defaults: %+v", cfg.Redis)
	}
	if cfg.HA.LeaseName != DefaultHALeaseName || cfg.HA.SidecarStorageMode != DefaultSidecarStorageMode || cfg.HA.LegacyImportMode != DefaultLegacyImportMode {
		t.Fatalf("unexpected HA defaults: %+v", cfg.HA)
	}
	if cfg.Security.SessionTTL() != 24*time.Hour || !cfg.Security.ShouldRequirePasswordChange() {
		t.Fatalf("unexpected Security defaults: %+v", cfg.Security)
	}
}

func TestPostgresBuildDSN_StructuredEscapingAndDSNPrecedence(t *testing.T) {
	cfg := PostgresConfig{
		Host:     "kubea-postgresql",
		Port:     5432,
		Database: "kubea_db",
		User:     "kubea",
		Password: "p@ss:w/ord?#%",
		SSLMode:  "require",
	}
	if !cfg.IsConfigured() {
		t.Fatal("structured Host should mark PostgresConfig as configured")
	}
	got := cfg.BuildDSN()
	want := "postgres://kubea:p%40ss%3Aw%2Ford%3F%23%25@kubea-postgresql:5432/kubea_db?sslmode=require"
	if got != want {
		t.Fatalf("BuildDSN() = %q, want %q", got, want)
	}

	cfg.DSN = "postgres://override:pass@ext-pg:5433/prod?sslmode=verify-full"
	if cfg.BuildDSN() != cfg.DSN {
		t.Fatalf("explicit DSN must override structured fields, got %q", cfg.BuildDSN())
	}
}

func TestApplyHARBACDefaultsAndEnv_AllEnvOverridesBeatYAML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yamlContent := `client:
  - wechat
notifiers:
  wechat:
    webhook_url: "https://example.com/hook"
postgresql:
  host: "yaml-pg"
  port: 5432
  database: "yaml_db"
  user: "yaml_user"
  max_open_conns: 80
  auto_migrate: false
valkey:
  addrs:
    - "10.0.0.1:6379"
  username: "yaml-user"
  password: "yaml-password"
  tls_enabled: false
ha:
  enabled: false
  lease_name: "yaml-lease"
  startup_test_notify: false
  sidecar_storage_mode: "local"
  legacy_import_mode: "skip"
  pod_name: "yaml-pod"
  pod_namespace: "yaml-ns"
  pod_ip: "10.0.0.9"
security:
  secret_key: "yaml-secret"
  breakglass_token: "yaml-bg"
  session_ttl_hours: 48
  require_first_login_password_change: false
`
	if err := os.WriteFile(path, []byte(yamlContent), 0644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("KUBEA_PG_HOST", "env-pg")
	t.Setenv("KUBEA_PG_PORT", "15432")
	t.Setenv("KUBEA_PG_DATABASE", "env_db")
	t.Setenv("KUBEA_PG_USER", "env_pg_user")
	t.Setenv("KUBEA_PG_PASSWORD", "env_pg_pass")
	t.Setenv("KUBEA_PG_SSLMODE", "require")
	t.Setenv("KUBEA_REDIS_ADDRS", "127.0.0.1:6379")
	t.Setenv("KUBEA_VALKEY_ADDRS", " 127.0.0.1:17001 , 127.0.0.1:17002, ,127.0.0.1:17003 ")
	t.Setenv("KUBEA_VALKEY_MODE", "sentinel")
	t.Setenv("KUBEA_VALKEY_MASTER_NAME", "mymaster")
	t.Setenv("KUBEA_VALKEY_DB", "2")
	t.Setenv("KUBEA_REDIS_USERNAME", "old-ruser")
	t.Setenv("KUBEA_VALKEY_USERNAME", "env-vuser")
	t.Setenv("KUBEA_REDIS_PASSWORD", "old-rpass")
	t.Setenv("KUBEA_VALKEY_PASSWORD", "env-vpass")
	t.Setenv("KUBEA_VALKEY_SENTINEL_USERNAME", "sen-user")
	t.Setenv("KUBEA_VALKEY_SENTINEL_PASSWORD", "sen-pass")
	t.Setenv("KUBEA_VALKEY_SENTINEL_AUTH", "false")
	t.Setenv("KUBEA_VALKEY_TLS", "true")
	t.Setenv("KUBEA_SECRET_KEY", "env-secret-key-32-bytes-minimum")
	t.Setenv("KUBEA_BREAKGLASS_TOKEN", "env-breakglass-token")
	t.Setenv("KUBEA_HA_ENABLED", "true")
	t.Setenv("KUBEA_HA_LEASE_NAME", "env-kubea-leader")
	t.Setenv("KUBEA_HA_STARTUP_TEST_NOTIFY", "true")
	t.Setenv("KUBEA_SIDECAR_STORAGE_MODE", "REMOTE")
	t.Setenv("KUBEA_LEGACY_IMPORT_MODE", "STRICT")
	t.Setenv("POD_NAME", "kubea-server-0")
	t.Setenv("POD_NAMESPACE", "default")
	t.Setenv("POD_IP", "10.244.1.25")

	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	if cfg.Postgres.Host != "env-pg" || cfg.Postgres.Port != 15432 || cfg.Postgres.Database != "env_db" ||
		cfg.Postgres.User != "env_pg_user" || cfg.Postgres.Password != "env_pg_pass" || cfg.Postgres.SSLMode != "require" {
		t.Fatalf("Postgres structured env override failed: %+v", cfg.Postgres)
	}
	if cfg.Postgres.MaxOpenConns != 80 || cfg.Postgres.ShouldAutoMigrate() {
		t.Fatalf("YAML non-overridden Postgres fields should persist: %+v", cfg.Postgres)
	}
	wantAddrs := []string{"127.0.0.1:17001", "127.0.0.1:17002", "127.0.0.1:17003"}
	if !reflect.DeepEqual(cfg.Redis.Addrs, wantAddrs) {
		t.Fatalf("KUBEA_VALKEY_ADDRS = %v, want %v", cfg.Redis.Addrs, wantAddrs)
	}
	if cfg.Redis.Mode != "sentinel" || cfg.Redis.MasterName != "mymaster" || cfg.Redis.DB != 2 ||
		cfg.Redis.Username != "env-vuser" || cfg.Redis.Password != "env-vpass" ||
		cfg.Redis.SentinelUsername != "sen-user" || cfg.Redis.SentinelPassword != "sen-pass" ||
		cfg.Redis.ShouldUseSentinelAuth() || !cfg.Redis.TLSEnabled {
		t.Fatalf("Valkey env overrides failed: %+v", cfg.Redis)
	}
	if !cfg.HA.Enabled || cfg.HA.LeaseName != "env-kubea-leader" || !cfg.HA.StartupTestNotify {
		t.Fatalf("HA boolean/lease env overrides failed: %+v", cfg.HA)
	}
	if cfg.HA.SidecarStorageMode != "remote" {
		t.Fatalf("KUBEA_SIDECAR_STORAGE_MODE = %q, want remote", cfg.HA.SidecarStorageMode)
	}
	if cfg.HA.LegacyImportMode != "strict" {
		t.Fatalf("KUBEA_LEGACY_IMPORT_MODE = %q, want strict", cfg.HA.LegacyImportMode)
	}
	if cfg.HA.PodName != "kubea-server-0" || cfg.HA.PodNamespace != "default" || cfg.HA.PodIP != "10.244.1.25" {
		t.Fatalf("Pod identity env overrides failed: %+v", cfg.HA)
	}
	if cfg.Security.SecretKey != "env-secret-key-32-bytes-minimum" || cfg.Security.BreakglassToken != "env-breakglass-token" {
		t.Fatalf("Security env overrides failed: %+v", cfg.Security)
	}
	if cfg.Security.SessionTTL() != 48*time.Hour || cfg.Security.ShouldRequirePasswordChange() {
		t.Fatalf("YAML Security fields should persist: %+v", cfg.Security)
	}
}

func TestApplyHARBACDefaultsAndEnv_FalseBoolEnvOverridesTrueYAML(t *testing.T) {
	t.Setenv("KUBEA_HA_ENABLED", "false")
	t.Setenv("KUBEA_REDIS_TLS", "0")
	t.Setenv("KUBEA_HA_STARTUP_TEST_NOTIFY", "false")

	cfg := &AppConfig{
		HA: HAConfig{
			Enabled:           true,
			StartupTestNotify: true,
		},
		Redis: RedisConfig{
			TLSEnabled: true,
		},
	}
	ApplyHARBACDefaultsAndEnv(cfg)
	if cfg.HA.Enabled || cfg.HA.StartupTestNotify || cfg.Redis.TLSEnabled {
		t.Fatalf("false bool env should override true YAML: ha=%+v redis=%+v", cfg.HA, cfg.Redis)
	}
}

func TestApplyHARBACDefaultsAndEnv_LegacyImportModeNormalization(t *testing.T) {
	cfg := &AppConfig{HA: HAConfig{LegacyImportMode: "invalid-mode"}}
	ApplyHARBACDefaultsAndEnv(cfg)
	if cfg.HA.LegacyImportMode != DefaultLegacyImportMode {
		t.Fatalf("invalid LegacyImportMode should fallback to %q, got %q", DefaultLegacyImportMode, cfg.HA.LegacyImportMode)
	}

	t.Setenv("KUBEA_LEGACY_IMPORT_MODE", " SKIP ")
	cfg2 := &AppConfig{HA: HAConfig{LegacyImportMode: "strict"}}
	ApplyHARBACDefaultsAndEnv(cfg2)
	if cfg2.HA.LegacyImportMode != "skip" {
		t.Fatalf("env KUBEA_LEGACY_IMPORT_MODE = %q, want skip", cfg2.HA.LegacyImportMode)
	}
}

func TestObjectStorageConfig_NoHardcodedDefaultAndS3EnvPrecedence(t *testing.T) {
	t.Cleanup(func() { ApplyDumpConfigFromStore(nil) })

	InitDumpConfigFromYaml(&DumpYamlConfig{})
	if IsMinIOConfigured() {
		t.Fatal("empty object storage config must NOT fall back to hardcoded credentials")
	}
	dc := GetDumpConfig()
	if dc.MinIO.Endpoint != "" || dc.MinIO.SecretAccessKey != "" {
		t.Fatalf("unexpected non-empty default endpoint/secret: %+v", dc.MinIO)
	}

	t.Setenv("MINIO_ENDPOINT", "minio.middle:9000")
	t.Setenv("KUBEA_S3_ENDPOINT", "kubea-rustfs:9000")
	t.Setenv("KUBEA_S3_EXTERNAL_ENDPOINT", "https://s3.example.com")
	t.Setenv("MINIO_ACCESS_KEY", "old-ak")
	t.Setenv("KUBEA_S3_ACCESS_KEY", "rustfs-ak")
	t.Setenv("KUBEA_S3_SECRET_KEY", "rustfs-sk")
	t.Setenv("KUBEA_S3_BUCKET_NAME", "kubea-dumps")
	t.Setenv("KUBEA_S3_USE_SSL", "true")
	t.Setenv("KUBEA_S3_REGION", "us-east-1")

	var y MinIOYamlConfig
	ApplyObjectStorageEnvOverrides(&y)
	InitDumpConfigFromYaml(&DumpYamlConfig{MinIO: y})
	if !IsMinIOConfigured() {
		t.Fatal("expected IsMinIOConfigured=true when KUBEA_S3_* envs set")
	}
	got := GetDumpConfig().MinIO
	if got.Endpoint != "kubea-rustfs:9000" || got.ExternalEndpoint != "https://s3.example.com" ||
		got.AccessKeyID != "rustfs-ak" || got.SecretAccessKey != "rustfs-sk" ||
		got.BucketName != "kubea-dumps" || !got.UseSSL || got.Region != "us-east-1" {
		t.Fatalf("KUBEA_S3_* overrides failed: %+v", got)
	}
}


func TestMaskDSN_RedactsUserinfoQueryAndMalformedSecrets(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		secrets  []string
		wantSafe string
	}{
		{
			name:     "userinfo and query password",
			raw:      "postgres://kubea:SuperSecret123@pg.internal:5432/kubea?sslmode=bad&password=QuerySecret456&sslpassword=TlsSecret789",
			secrets:  []string{"SuperSecret123", "QuerySecret456", "TlsSecret789"},
			wantSafe: "postgres://kubea:%2A%2A%2A@pg.internal:5432/kubea?password=REDACTED&sslmode=bad&sslpassword=REDACTED",
		},
		{
			name:    "unescaped hash fragment in password",
			raw:     "postgres://kubea:sec#ret@pg.internal:5432/kubea",
			secrets: []string{"sec#ret", "sec"},
		},
		{
			name:    "trailing hash without fragment",
			raw:     "postgres://kubea:TrailingHashSecret99#",
			secrets: []string{"TrailingHashSecret99"},
		},
		{
			name:    "opaque scheme URL missing double slash",
			raw:     "postgres:kubea:OpaqueSecret11@pg.internal:5432/kubea",
			secrets: []string{"OpaqueSecret11"},
		},
		{
			name:    "opaque scheme keyword value",
			raw:     "postgresql:host=pg password=OpaqueKwSecret22",
			secrets: []string{"OpaqueKwSecret22"},
		},
		{
			name:    "invalid port in URL",
			raw:     "postgres://kubea:PassWord99@pg.internal:notaport/kubea",
			secrets: []string{"PassWord99"},
		},
		{
			name:    "malformed query escape",
			raw:     "postgres://kubea:PassWord88@pg.internal:5432/kubea?password=QueryBad%ZZ",
			secrets: []string{"PassWord88", "QueryBad"},
		},
		{
			name:    "keyword value DSN",
			raw:     "host=pg.internal port=abc user=kubea password=KwSecret77 dbname=kubea",
			secrets: []string{"KwSecret77"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			masked := MaskDSN(tc.raw)
			if masked == "" {
				t.Fatal("MaskDSN returned empty string")
			}
			for _, s := range tc.secrets {
				if strings.Contains(masked, s) {
					t.Fatalf("MaskDSN leaked secret %q in %q", s, masked)
				}
			}
			if tc.wantSafe != "" && !strings.HasPrefix(masked, tc.wantSafe) {
				t.Fatalf("MaskDSN = %q, want prefix %q", masked, tc.wantSafe)
			}
		})
	}
}
