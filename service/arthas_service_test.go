package service

import (
	"os"
	"path/filepath"
	"testing"
)

// 在临时目录放置若干预置包，验证扫描/解析/推荐逻辑
func writeArthasPkgs(t *testing.T, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatalf("写入预置包失败: %v", err)
		}
	}
	return dir
}

func TestScanVersions_SortsDescAndMarksRecommended(t *testing.T) {
	dir := writeArthasPkgs(t,
		"arthas-3.5.6.tar.gz",
		"arthas-3.7.2.tar.gz",
		"arthas-3.6.7.tar.gz",
		"arthas-3.7.1.tar.gz",
	)
	got, err := scanVersions(dir)
	if err != nil {
		t.Fatalf("scanVersions 出错: %v", err)
	}
	want := []string{"3.7.2", "3.7.1", "3.6.7", "3.5.6"}
	if len(got) != len(want) {
		t.Fatalf("版本数量 = %d, 期望 %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Version != w {
			t.Errorf("第 %d 个版本 = %q, 期望 %q", i, got[i].Version, w)
		}
	}
	if !got[0].Recommended {
		t.Errorf("最高版本 %q 应被标记为推荐", got[0].Version)
	}
	for i := 1; i < len(got); i++ {
		if got[i].Recommended {
			t.Errorf("非最高版本 %q 不应被标记为推荐", got[i].Version)
		}
	}
}

func TestScanVersions_IgnoresNonMatching(t *testing.T) {
	dir := writeArthasPkgs(t,
		"arthas-3.7.2.tar.gz",
		"arthas-3.7.2.zip", // 非 tar.gz
		"readme.txt",       // 无关文件
		"arthas-.tar.gz",   // 缺版本号
	)
	got, err := scanVersions(dir)
	if err != nil {
		t.Fatalf("scanVersions 出错: %v", err)
	}
	if len(got) != 1 || got[0].Version != "3.7.2" {
		t.Fatalf("应只解析出 3.7.2, 实际 = %+v", got)
	}
}

func TestScanVersions_MissingDir(t *testing.T) {
	got, err := scanVersions(filepath.Join(t.TempDir(), "nope"))
	if err != nil {
		t.Fatalf("缺失目录应返回空列表而非错误, err=%v", err)
	}
	if len(got) != 0 {
		t.Fatalf("缺失目录应返回空列表, 实际 = %+v", got)
	}
}

func TestResolvePackage_KnownVersion(t *testing.T) {
	dir := writeArthasPkgs(t, "arthas-3.7.2.tar.gz")
	path, size, err := resolvePackage(dir, "3.7.2")
	if err != nil {
		t.Fatalf("已知版本解析失败: %v", err)
	}
	if path != filepath.Join(dir, "arthas-3.7.2.tar.gz") {
		t.Errorf("path = %q", path)
	}
	if size != 1 {
		t.Errorf("size = %d, 期望 1", size)
	}
}

func TestResolvePackage_UnknownVersion(t *testing.T) {
	dir := writeArthasPkgs(t, "arthas-3.7.2.tar.gz")
	if _, _, err := resolvePackage(dir, "9.9.9"); err == nil {
		t.Fatal("未知版本应返回错误")
	}
}

func TestResolvePackage_RejectsTraversal(t *testing.T) {
	dir := writeArthasPkgs(t, "arthas-3.7.2.tar.gz")
	for _, bad := range []string{"../etc/passwd", "3.7.2/../../x", "a/b"} {
		if _, _, err := resolvePackage(dir, bad); err == nil {
			t.Errorf("含路径分隔/穿越的版本 %q 应被拒绝", bad)
		}
	}
}

func TestValidateTargetDir(t *testing.T) {
	ok := []string{"/tmp/arthas", "/opt/arthas-3.7.2", "/data/tools/arthas"}
	for _, d := range ok {
		if err := validateTargetDir(d); err != nil {
			t.Errorf("合法目录 %q 被拒绝: %v", d, err)
		}
	}
	bad := []string{"", "tmp/arthas", "/tmp/../etc", "/tmp/arthas; rm -rf /", "/tmp/$(whoami)", "/tmp/a b"}
	for _, d := range bad {
		if err := validateTargetDir(d); err == nil {
			t.Errorf("非法目录 %q 应被拒绝", d)
		}
	}
}
