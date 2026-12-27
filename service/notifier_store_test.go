package service

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/yunzck8s/KubeZhiwei/config"
)

func newTestNotifierStore(t *testing.T) *NotifierStore {
	t.Helper()
	s, err := NewNotifierStore(filepath.Join(t.TempDir(), "notifiers.json"))
	if err != nil {
		t.Fatalf("创建 notifier store 失败: %v", err)
	}
	return s
}

// 设置配置文件侧通知配置（模拟 third init 的 SetNotificationConfig）
func setTestNotificationConfig(t *testing.T) {
	t.Helper()
	config.SetNotificationConfig(
		[]string{"wechat"}, // client: 只启用 wechat，dingtalk 配置被门控
		map[string][]string{
			"wechat":   {"https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=config-key-1"},
			"dingtalk": {"https://oapi.dingtalk.com/robot/send?access_token=config-token-x"},
		},
	)
	t.Cleanup(func() { config.SetNotificationConfig(nil, nil) })
}

// 合并视图：配置地址受 client: 门控；平台添加地址始终生效
func TestNotifierStoreMerged(t *testing.T) {
	setTestNotificationConfig(t)
	s := newTestNotifierStore(t)
	if _, err := s.Add("dingtalk", "https://oapi.dingtalk.com/robot/send?access_token=custom-1", "值班群"); err != nil {
		t.Fatal(err)
	}
	m := s.Merged()
	if len(m["wechat"]) != 1 || !strings.Contains(m["wechat"][0], "config-key-1") {
		t.Fatalf("启用的配置渠道应生效: %+v", m)
	}
	if len(m["dingtalk"]) != 1 || !strings.Contains(m["dingtalk"][0], "custom-1") {
		t.Fatalf("被门控的配置 dingtalk 不应出现，平台添加的应出现: %+v", m)
	}
}

// List：来源标记、URL 掩码不泄密、enabled 标记
func TestNotifierStoreList(t *testing.T) {
	setTestNotificationConfig(t)
	s := newTestNotifierStore(t)
	e, err := s.Add("wechat", "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=custom-secret", "SRE 群")
	if err != nil {
		t.Fatal(err)
	}
	views := s.List()
	if len(views) != 3 { // 配置 wechat + 配置 dingtalk + 自定义 wechat
		t.Fatalf("视图条数不符: %d", len(views))
	}
	for _, v := range views {
		if strings.Contains(v.URL, "config-key-1") || strings.Contains(v.URL, "custom-secret") || strings.Contains(v.URL, "config-token-x") {
			t.Fatalf("URL 未掩码: %s", v.URL)
		}
		if v.Source == "config" && v.ID != "" {
			t.Fatal("配置默认条目不应有 ID（不可删）")
		}
	}
	var customSeen bool
	for _, v := range views {
		if v.ID == e.ID {
			customSeen = true
			if v.Source != "custom" || !v.Enabled || v.Remark != "SRE 群" {
				t.Fatalf("自定义条目视图不符: %+v", v)
			}
		}
	}
	if !customSeen {
		t.Fatal("自定义条目未出现在列表")
	}
}

// Add 校验：类型白名单、URL 合法性、与配置/自定义地址去重；Delete 语义
func TestNotifierStoreAddDelete(t *testing.T) {
	setTestNotificationConfig(t)
	s := newTestNotifierStore(t)
	if _, err := s.Add("slack", "https://x.example/hook", ""); err == nil {
		t.Fatal("不支持类型应报错")
	}
	if _, err := s.Add("wechat", "not-a-url", ""); err == nil {
		t.Fatal("非法 URL 应报错")
	}
	if _, err := s.Add("wechat", "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=config-key-1", ""); err == nil {
		t.Fatal("与配置地址重复应报错")
	}
	e, err := s.Add("wechat", "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=new-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("wechat", "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=new-1", ""); err == nil {
		t.Fatal("与自定义地址重复应报错")
	}
	if err := s.Delete(e.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(e.ID); err == nil {
		t.Fatal("重复删除应报错")
	}
	if n := len(s.List()); n != 2 { // 剩两个配置条目
		t.Fatalf("删除后应剩 2 条配置条目: %d", n)
	}
}

// 落盘重载
func TestNotifierStoreReload(t *testing.T) {
	file := filepath.Join(t.TempDir(), "notifiers.json")
	s, err := NewNotifierStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add("feishu", "https://open.feishu.cn/open-apis/bot/v2/hook/abc", ""); err != nil {
		t.Fatal(err)
	}
	s2, err := NewNotifierStore(file)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(s2.List()); n != 1 {
		t.Fatalf("重载后应有 1 条: %d", n)
	}
}
