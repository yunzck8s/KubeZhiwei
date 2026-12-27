package service

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/wonderivan/logger"
)

const encPrefixV1 = "enc:v1:"

// HostCredential 托管的 SSH 认证凭据（密码 / 私钥）
type HostCredential struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Username    string `json:"username"`
	AuthType    string `json:"auth_type"` // password | private_key
	Password    string `json:"password,omitempty"`
	PrivateKey  string `json:"private_key,omitempty"`
	Passphrase  string `json:"passphrase,omitempty"`
	HasSecret   bool   `json:"has_secret"`
	HostCount   int    `json:"host_count,omitempty"`
	Description string `json:"description,omitempty"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// Masked 返回擦除明文密钥后的凭据副本
func (c HostCredential) Masked() HostCredential {
	c.HasSecret = c.Password != "" || c.PrivateKey != ""
	c.Password = ""
	c.PrivateKey = ""
	c.Passphrase = ""
	return c
}

// HostSystemInfo SSH 探测采集的主机硬件与系统指纹
type HostSystemInfo struct {
	OSName         string  `json:"os_name,omitempty"`
	Kernel         string  `json:"kernel,omitempty"`
	Arch           string  `json:"arch,omitempty"`
	Hostname       string  `json:"hostname,omitempty"`
	CPUCores       int     `json:"cpu_cores,omitempty"`
	CPUUsagePct    float64 `json:"cpu_usage_pct,omitempty"`
	MemTotalBytes  uint64  `json:"mem_total_bytes,omitempty"`
	MemUsedBytes   uint64  `json:"mem_used_bytes,omitempty"`
	MemUsagePct    float64 `json:"mem_usage_pct,omitempty"`
	DiskTotalBytes uint64  `json:"disk_total_bytes,omitempty"`
	DiskUsedBytes  uint64  `json:"disk_used_bytes,omitempty"`
	DiskUsagePct   float64 `json:"disk_usage_pct,omitempty"`
	UptimeSeconds  uint64  `json:"uptime_seconds,omitempty"`
}

// HostAsset 纳管的主机资产
type HostAsset struct {
	ID                   string         `json:"id"`
	Name                 string         `json:"name"`
	IP                   string         `json:"ip"`
	Port                 int            `json:"port"`
	Group                string         `json:"group"`
	Tags                 []string       `json:"tags,omitempty"`
	Description          string         `json:"description,omitempty"`
	K8sNodeName          string         `json:"k8s_node_name,omitempty"`
	ClusterName          string         `json:"cluster_name,omitempty"`
	Sensitivity          string         `json:"sensitivity,omitempty"`
	ReadonlyCredentialID string         `json:"readonly_credential_id,omitempty"`
	AuthMode             string         `json:"auth_mode"` // credential | inline
	CredentialID         string         `json:"credential_id,omitempty"`
	CredentialName       string         `json:"credential_name,omitempty"`
	Username             string         `json:"username,omitempty"`
	AuthType             string         `json:"auth_type,omitempty"` // password | private_key
	Password             string         `json:"password,omitempty"`
	PrivateKey           string         `json:"private_key,omitempty"`
	Passphrase           string         `json:"passphrase,omitempty"`
	HasSecret            bool           `json:"has_secret"`
	Status               string         `json:"status"` // online | offline | auth_failed | unknown
	LastCheckedAt        string         `json:"last_checked_at,omitempty"`
	LatencyMs            int64          `json:"latency_ms,omitempty"`
	ErrorMsg             string         `json:"error_msg,omitempty"`
	SystemInfo           HostSystemInfo `json:"system_info"`
	Version              int64          `json:"version,omitempty"`
	CreatedAt            string         `json:"created_at"`
	UpdatedAt            string         `json:"updated_at"`
}

// Masked 返回擦除明文密码/私钥并补全关联凭据元信息后的副本
func (h HostAsset) Masked(credMap map[string]HostCredential) HostAsset {
	if h.AuthMode == "credential" && h.CredentialID != "" {
		if cred, ok := credMap[h.CredentialID]; ok {
			h.CredentialName = cred.Name
			h.Username = cred.Username
			h.AuthType = cred.AuthType
			h.HasSecret = cred.Password != "" || cred.PrivateKey != ""
		} else {
			h.CredentialName = "(凭据已删除)"
			h.HasSecret = false
		}
	} else {
		h.HasSecret = h.Password != "" || h.PrivateKey != ""
	}
	h.Password = ""
	h.PrivateKey = ""
	h.Passphrase = ""
	return h
}

// HostQuickCommand 终端快捷排障指令
type HostQuickCommand struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Category    string `json:"category"`
	Command     string `json:"command"`
	Description string `json:"description,omitempty"`
	BuiltIn     bool   `json:"built_in,omitempty"`
	CreatedAt   string `json:"created_at"`
}

// ResolvedHostAuth 供后端 SSH 拨号使用的解密后认证信息（仅限进程内使用，严禁序列化出网）
type ResolvedHostAuth struct {
	Host       HostAsset
	Username   string
	AuthType   string
	Password   string
	PrivateKey string
	Passphrase string
}

type hostStoreFile struct {
	Hosts         []HostAsset        `json:"hosts"`
	Credentials   []HostCredential   `json:"credentials"`
	QuickCommands []HostQuickCommand `json:"quick_commands"`
}

// HostStore 主机资产、托管凭据与快捷命令存储（AES-256-GCM 加密 + 0600 原子落盘）
type HostStore struct {
	filePath      string
	key           [32]byte
	mu            sync.RWMutex
	data          hostStoreFile
	haLoaded      bool
	haLoadedAt    time.Time
	lastMutatedAt time.Time
}

// Hosts 全局主机资产存储单例
var Hosts *HostStore

// InitHostStore 初始化全局主机存储单例
func InitHostStore(filePath string) error {
	if strings.TrimSpace(filePath) == "" {
		filePath = "./data/hosts.json"
	}
	s, err := NewHostStore(filePath)
	if err != nil {
		return err
	}
	Hosts = s
	return nil
}

// NewHostStore 创建或加载主机资产存储
func NewHostStore(filePath string) (*HostStore, error) {
	if rt := GetHARuntime(); rt != nil && rt.Hosts != nil {
		s := &HostStore{filePath: filePath}
		if err := s.initFromHARepo(rt.Hosts); err != nil {
			return nil, err
		}
		return s, nil
	}
	if dir := filepath.Dir(filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, fmt.Errorf("创建主机数据目录失败: %w", err)
		}
	}
	key, err := loadOrCreateHostMasterKey(filePath)
	if err != nil {
		return nil, err
	}
	s := &HostStore{
		filePath: filePath,
		key:      key,
	}

	raw, err := os.ReadFile(filePath)
	if err != nil && os.IsNotExist(err) {
		if cmRaw, ok := readRuntimeStateFromConfigMap(nil, RuntimeStateKeyHosts); ok {
			raw = cmRaw
			err = nil
		}
	}
	if err != nil {
		if os.IsNotExist(err) {
			s.seedQuickCommandsLocked()
			_ = s.saveLocked()
			return s, nil
		}
		return nil, fmt.Errorf("读取主机资产文件失败: %w", err)
	}

	if len(strings.TrimSpace(string(raw))) > 0 {
		if uerr := json.Unmarshal(raw, &s.data); uerr != nil {
			backup := filePath + ".corrupt-" + time.Now().Format("20060102150405")
			_ = os.Rename(filePath, backup)
			logger.Error("主机资产文件损坏，已备份至 " + backup)
			s.data = hostStoreFile{}
		}
	}

	// 解密凭据与内联密钥到内存
	for i := range s.data.Credentials {
		c := &s.data.Credentials[i]
		c.Password, c.PrivateKey, c.Passphrase = s.decryptField(c.Password), s.decryptField(c.PrivateKey), s.decryptField(c.Passphrase)
	}
	for i := range s.data.Hosts {
		h := &s.data.Hosts[i]
		h.Password, h.PrivateKey, h.Passphrase = s.decryptField(h.Password), s.decryptField(h.PrivateKey), s.decryptField(h.Passphrase)
		h.Version = max(1, h.Version)
		if h.Port <= 0 {
			h.Port = 22
		}
		if h.Group == "" {
			h.Group = "默认分组"
		}
		if h.Status == "" {
			h.Status = "unknown"
		}
	}

	if len(s.data.QuickCommands) == 0 {
		s.seedQuickCommandsLocked()
		_ = s.saveLocked()
	}

	return s, nil
}

func loadOrCreateHostMasterKey(hostsFilePath string) ([32]byte, error) {
	if rt := GetHARuntime(); rt != nil && rt.Hosts != nil {
		return [32]byte{}, nil
	}
	if envKey := strings.TrimSpace(os.Getenv("KUBEA_SECRET_KEY")); envKey != "" {
		return sha256.Sum256([]byte(envKey)), nil
	}
	keyPath := filepath.Join(filepath.Dir(hostsFilePath), ".host_master_key")
	if raw, err := os.ReadFile(keyPath); err == nil && len(strings.TrimSpace(string(raw))) >= 32 {
		return sha256.Sum256([]byte(strings.TrimSpace(string(raw)))), nil
	}
	if cmKey, ok := readRuntimeStateFromConfigMap(nil, RuntimeStateKeyHostMasterKey); ok && len(strings.TrimSpace(string(cmKey))) >= 32 {
		trimmed := strings.TrimSpace(string(cmKey))
		_ = os.WriteFile(keyPath, []byte(trimmed), 0600)
		return sha256.Sum256([]byte(trimmed)), nil
	}
	var randBytes [32]byte
	if _, err := io.ReadFull(rand.Reader, randBytes[:]); err != nil {
		return [32]byte{}, fmt.Errorf("生成主机加密主密钥失败: %w", err)
	}
	hexKey := hex.EncodeToString(randBytes[:])
	if err := os.WriteFile(keyPath, []byte(hexKey), 0600); err != nil {
		logger.Warn("写入主机主密钥文件失败: %v", err)
	}
	_ = writeRuntimeStateToConfigMap(nil, RuntimeStateKeyHostMasterKey, []byte(hexKey))
	return sha256.Sum256([]byte(hexKey)), nil
}

func (s *HostStore) encryptField(plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	if strings.HasPrefix(plain, encPrefixV1) {
		return plain, nil
	}
	block, err := aes.NewCipher(s.key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return encPrefixV1 + base64.StdEncoding.EncodeToString(sealed), nil
}

func (s *HostStore) decryptField(cipherText string) string {
	if cipherText == "" {
		return ""
	}
	if !strings.HasPrefix(cipherText, encPrefixV1) {
		return cipherText
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(cipherText, encPrefixV1))
	if err != nil {
		return ""
	}
	block, err := aes.NewCipher(s.key[:])
	if err != nil {
		return ""
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(raw) < gcm.NonceSize() {
		return ""
	}
	nonce := raw[:gcm.NonceSize()]
	ct := raw[gcm.NonceSize():]
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return ""
	}
	return string(plain)
}

func (s *HostStore) encryptTuple(pw, key, pp string) (string, string, string, error) {
	epw, err := s.encryptField(pw)
	if err != nil {
		return "", "", "", err
	}
	ek, err := s.encryptField(key)
	if err != nil {
		return "", "", "", err
	}
	epp, err := s.encryptField(pp)
	return epw, ek, epp, err
}

func (s *HostStore) saveLocked() error {
	if rt := GetHARuntime(); rt != nil && rt.Hosts != nil {
		return nil
	}
	diskData := hostStoreFile{
		Hosts:         make([]HostAsset, len(s.data.Hosts)),
		Credentials:   make([]HostCredential, len(s.data.Credentials)),
		QuickCommands: make([]HostQuickCommand, len(s.data.QuickCommands)),
	}
	copy(diskData.QuickCommands, s.data.QuickCommands)

	for i, c := range s.data.Credentials {
		encC := c
		var err error
		if encC.Password, encC.PrivateKey, encC.Passphrase, err = s.encryptTuple(c.Password, c.PrivateKey, c.Passphrase); err != nil {
			return err
		}
		diskData.Credentials[i] = encC
	}
	for i, h := range s.data.Hosts {
		encH := h
		var err error
		if encH.Password, encH.PrivateKey, encH.Passphrase, err = s.encryptTuple(h.Password, h.PrivateKey, h.Passphrase); err != nil {
			return err
		}
		diskData.Hosts[i] = encH
	}

	if dir := filepath.Dir(s.filePath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("创建目录失败: %w", err)
		}
	}
	raw, err := json.MarshalIndent(diskData, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return fmt.Errorf("写入主机资产临时文件失败: %w", err)
	}
	if err := os.Rename(tmp, s.filePath); err != nil {
		return err
	}
	_ = writeRuntimeStateToConfigMap(nil, RuntimeStateKeyHosts, raw)
	return nil
}

func (s *HostStore) seedQuickCommandsLocked() {
	s.data.QuickCommands = defaultHostQuickCommands(time.Now().Format(time.RFC3339))
}

// ===== 凭据库 CRUD =====

// ListCredentials 返回掩码后的凭据列表（附带引用该凭据的主机数）
func (s *HostStore) ListCredentials() []HostCredential {
	s.ensureHostHALoaded()
	s.mu.RLock()
	defer s.mu.RUnlock()
	counts := make(map[string]int, len(s.data.Credentials))
	for _, h := range s.data.Hosts {
		if h.AuthMode == "credential" && h.CredentialID != "" {
			counts[h.CredentialID]++
		}
	}
	out := make([]HostCredential, 0, len(s.data.Credentials))
	for _, c := range s.data.Credentials {
		m := c.Masked()
		m.HostCount = counts[c.ID]
		out = append(out, m)
	}
	return out
}

func findIDIndex[T any](items []T, getID func(T) string, id string) int {
	for i := range items {
		if getID(items[i]) == id {
			return i
		}
	}
	return -1
}

func findIDIndexWithReload[T any](s *HostStore, items *[]T, getID func(T) string, id string) int {
	idx := findIDIndex(*items, getID, id)
	if idx < 0 && s.reloadHostHALocked() {
		idx = findIDIndex(*items, getID, id)
	}
	return idx
}

func deleteEntityLocked[T any](s *HostStore, items *[]T, getID func(T) string, id, notFoundMsg string, delHA func(string) (bool, error), haChanged *bool) error {
	idx := findIDIndex(*items, getID, id)
	if handled, err := delHA(id); handled {
		if err != nil {
			return err
		}
		if idx >= 0 {
			*items = append((*items)[:idx], (*items)[idx+1:]...)
		}
		*haChanged = true
		return nil
	}
	if idx < 0 {
		return errors.New(notFoundMsg)
	}
	*items = append((*items)[:idx], (*items)[idx+1:]...)
	return s.saveLocked()
}

func credID(c HostCredential) string { return c.ID }
func hostID(h HostAsset) string      { return h.ID }
func qcID(q HostQuickCommand) string { return q.ID }

func (s *HostStore) beginWrite(haChanged *bool, ensureLoad bool) func() {
	s.mu.Lock()
	if ensureLoad {
		s.ensureHostHALoadedLocked()
	}
	return func() {
		s.mu.Unlock()
		publishHostHAIfChanged(haChanged)
	}
}

func keepIfEmpty(dst *string, old string, trim bool) {
	v := *dst
	if trim {
		v = strings.TrimSpace(v)
	}
	if v == "" {
		*dst = old
	}
}

func (s *HostStore) commitLocalLocked(haChanged bool, revert func()) error {
	if haChanged {
		return nil
	}
	if err := s.saveLocked(); err != nil {
		if revert != nil {
			revert()
		}
		return err
	}
	return nil
}

// GetCredential 返回未掩码的凭据（内部使用）
func (s *HostStore) GetCredential(id string) (*HostCredential, error) {
	s.ensureHostHALoaded()
	for attempt := 0; attempt < 2; attempt++ {
		s.mu.RLock()
		idx := findIDIndex(s.data.Credentials, func(c HostCredential) string { return c.ID }, id)
		if idx >= 0 {
			cp := s.data.Credentials[idx]
			s.mu.RUnlock()
			return &cp, nil
		}
		s.mu.RUnlock()
		if attempt > 0 || !s.reloadHostOnMiss() {
			break
		}
	}
	return nil, fmt.Errorf("凭据不存在: %s", id)
}

// CreateCredential 新建托管凭据
func (s *HostStore) CreateCredential(in HostCredential) (*HostCredential, error) {
	in.Name, in.Username = strings.TrimSpace(in.Name), strings.TrimSpace(in.Username)
	if in.Name == "" {
		return nil, errors.New("凭据名称不能为空")
	}
	if in.Username == "" {
		in.Username = "root"
	}
	if in.AuthType != "password" && in.AuthType != "private_key" {
		if strings.TrimSpace(in.PrivateKey) != "" {
			in.AuthType = "private_key"
		} else {
			in.AuthType = "password"
		}
	}
	if in.AuthType == "password" && in.Password == "" {
		return nil, errors.New("密码认证模式下密码不能为空")
	}
	if in.AuthType == "private_key" && strings.TrimSpace(in.PrivateKey) == "" {
		return nil, errors.New("私钥认证模式下 SSH 私钥不能为空")
	}

	var haChanged bool
	defer s.beginWrite(&haChanged, true)()
	now := time.Now().Format(time.RFC3339)
	in.ID, in.CreatedAt, in.UpdatedAt = "cred-"+uuid.NewString()[:8], now, now
	if err := s.persistCredentialLocked(&in, &haChanged); err != nil {
		return nil, err
	}
	s.data.Credentials = append(s.data.Credentials, in)
	if err := s.commitLocalLocked(haChanged, func() {
		s.data.Credentials = s.data.Credentials[:len(s.data.Credentials)-1]
	}); err != nil {
		return nil, err
	}
	m := in.Masked()
	return &m, nil
}

// UpdateCredential 更新托管凭据（密码/私钥留空表示保持原值不变）
func (s *HostStore) UpdateCredential(id string, in HostCredential) (*HostCredential, error) {
	var haChanged bool
	defer s.beginWrite(&haChanged, true)()
	idx := findIDIndexWithReload(s, &s.data.Credentials, credID, id)
	if idx < 0 {
		return nil, fmt.Errorf("凭据不存在: %s", id)
	}
	old := s.data.Credentials[idx]
	keepIfEmpty(&in.Name, old.Name, true)
	keepIfEmpty(&in.Username, old.Username, true)
	keepIfEmpty(&in.AuthType, old.AuthType, false)
	keepIfEmpty(&in.Password, old.Password, false)
	keepIfEmpty(&in.PrivateKey, old.PrivateKey, true)
	keepIfEmpty(&in.Passphrase, old.Passphrase, false)
	in.ID, in.CreatedAt, in.UpdatedAt = old.ID, old.CreatedAt, time.Now().Format(time.RFC3339)
	if err := s.persistCredentialLocked(&in, &haChanged); err != nil {
		return nil, err
	}
	s.data.Credentials[idx] = in
	if err := s.commitLocalLocked(haChanged, func() { s.data.Credentials[idx] = old }); err != nil {
		return nil, err
	}
	m := in.Masked()
	return &m, nil
}

// DeleteCredential 删除托管凭据（若有主机正在引用则拒绝删除）
func (s *HostStore) DeleteCredential(id string) error {
	var haChanged bool
	defer s.beginWrite(&haChanged, false)()
	s.reloadHostHALocked()
	if err := checkCredentialInUse(s.data.Hosts, id); err != nil {
		return err
	}
	return deleteEntityLocked(s, &s.data.Credentials, credID, id, fmt.Sprintf("凭据不存在: %s", id), s.deleteCredentialHALocked, &haChanged)
}

// ===== 主机资产 CRUD =====

func (s *HostStore) credMapLocked() map[string]HostCredential {
	m := make(map[string]HostCredential, len(s.data.Credentials))
	for _, c := range s.data.Credentials {
		m[c.ID] = c
	}
	return m
}

// ListHosts 返回全部掩码后的主机列表
func (s *HostStore) ListHosts() []HostAsset {
	s.ensureHostHALoaded()
	s.mu.RLock()
	defer s.mu.RUnlock()
	cm := s.credMapLocked()
	out := make([]HostAsset, 0, len(s.data.Hosts))
	for _, h := range s.data.Hosts {
		out = append(out, h.Masked(cm))
	}
	return out
}

func (s *HostStore) withHostForRead(idOrIPOrName string, fn func(*HostAsset, map[string]HostCredential) error) error {
	s.ensureHostHALoaded()
	for attempt := 0; attempt < 2; attempt++ {
		s.mu.RLock()
		h, err := s.findHostLocked(idOrIPOrName)
		if err == nil {
			resErr := fn(h, s.credMapLocked())
			s.mu.RUnlock()
			return resErr
		}
		s.mu.RUnlock()
		if attempt > 0 || !s.reloadHostOnMiss() {
			return err
		}
	}
	return fmt.Errorf("未找到主机: %s", strings.TrimSpace(idOrIPOrName))
}

// GetHostMasked 按 ID、IP 或名称查找掩码后的主机信息
func (s *HostStore) GetHostMasked(idOrIPOrName string) (*HostAsset, error) {
	var out *HostAsset
	err := s.withHostForRead(idOrIPOrName, func(h *HostAsset, cm map[string]HostCredential) error {
		m := h.Masked(cm)
		out = &m
		return nil
	})
	return out, err
}

func (s *HostStore) findHostLocked(idOrIPOrName string) (*HostAsset, error) {
	q := strings.TrimSpace(idOrIPOrName)
	if q == "" {
		return nil, errors.New("主机标识不能为空")
	}
	for i := range s.data.Hosts {
		if s.data.Hosts[i].ID == q {
			return &s.data.Hosts[i], nil
		}
	}
	for i := range s.data.Hosts {
		if s.data.Hosts[i].IP == q || strings.EqualFold(s.data.Hosts[i].Name, q) || strings.EqualFold(s.data.Hosts[i].K8sNodeName, q) {
			return &s.data.Hosts[i], nil
		}
	}
	return nil, fmt.Errorf("未找到主机: %s", q)
}

// ResolveHostAuth 解析指定主机的完整认证凭据（仅限后端内部拨号使用）
func (s *HostStore) ResolveHostAuth(idOrIPOrName string) (*ResolvedHostAuth, error) {
	var res *ResolvedHostAuth
	err := s.withHostForRead(idOrIPOrName, func(h *HostAsset, cm map[string]HostCredential) error {
		r := &ResolvedHostAuth{Host: h.Masked(cm)}
		if h.AuthMode == "credential" {
			cred, ok := cm[h.CredentialID]
			if !ok {
				return fmt.Errorf("主机 %s 绑定的凭据 (%s) 不存在", h.Name, h.CredentialID)
			}
			r.Username, r.AuthType = cred.Username, cred.AuthType
			r.Password, r.PrivateKey, r.Passphrase = cred.Password, cred.PrivateKey, cred.Passphrase
		} else {
			r.Username = h.Username
			if r.Username == "" {
				r.Username = "root"
			}
			r.AuthType, r.Password, r.PrivateKey, r.Passphrase = h.AuthType, h.Password, h.PrivateKey, h.Passphrase
		}
		res = r
		return nil
	})
	return res, err
}

func normalizeAndValidateHost(in *HostAsset, cm map[string]HostCredential, isUpdate bool) error {
	in.Name = strings.TrimSpace(in.Name)
	in.IP = strings.TrimSpace(in.IP)
	in.Group = strings.TrimSpace(in.Group)
	if in.IP == "" {
		return errors.New("主机 IP 地址不能为空")
	}
	if in.Name == "" {
		in.Name = in.IP
	}
	if in.Port <= 0 || in.Port > 65535 {
		in.Port = 22
	}
	if in.Group == "" {
		in.Group = "默认分组"
	}
	if in.Status == "" {
		in.Status = "unknown"
	}
	if in.AuthMode != "credential" && in.AuthMode != "inline" {
		if in.CredentialID != "" {
			in.AuthMode = "credential"
		} else {
			in.AuthMode = "inline"
		}
	}
	if in.AuthMode == "credential" {
		if in.CredentialID == "" {
			return errors.New("凭据库模式下必须选择关联凭据")
		}
		if _, ok := cm[in.CredentialID]; !ok {
			return fmt.Errorf("所选凭据 (%s) 不存在", in.CredentialID)
		}
		in.Password = ""
		in.PrivateKey = ""
		in.Passphrase = ""
	} else {
		in.CredentialID = ""
		in.Username = strings.TrimSpace(in.Username)
		if in.Username == "" {
			in.Username = "root"
		}
		if in.AuthType != "password" && in.AuthType != "private_key" {
			if strings.TrimSpace(in.PrivateKey) != "" {
				in.AuthType = "private_key"
			} else {
				in.AuthType = "password"
			}
		}
		if !isUpdate {
			if in.AuthType == "password" && in.Password == "" {
				return errors.New("直填密码模式下密码不能为空")
			}
			if in.AuthType == "private_key" && strings.TrimSpace(in.PrivateKey) == "" {
				return errors.New("直填私钥模式下私钥不能为空")
			}
		}
	}
	return normalizeHostScopingFields(in, cm)
}

func (s *HostStore) credMapForHostLocked(authMode, credentialID string) map[string]HostCredential {
	cm := s.credMapLocked()
	if authMode == "credential" && credentialID != "" {
		if _, ok := cm[credentialID]; !ok && s.reloadHostHALocked() {
			cm = s.credMapLocked()
		}
	}
	return cm
}

// CreateHost 新增主机资产
func (s *HostStore) CreateHost(in HostAsset) (*HostAsset, error) {
	var haChanged bool
	defer s.beginWrite(&haChanged, true)()
	cm := s.credMapForHostAssetLocked(in)
	if err := normalizeAndValidateHost(&in, cm, false); err != nil {
		return nil, err
	}
	now := time.Now().Format(time.RFC3339)
	in.ID, in.CreatedAt, in.UpdatedAt = "host-"+uuid.NewString()[:8], now, now
	in.Version = 1
	resetHostProbe(&in)
	if err := s.persistHostLocked(&in, &haChanged); err != nil {
		return nil, err
	}
	s.data.Hosts = append(s.data.Hosts, in)
	if err := s.commitLocalLocked(haChanged, func() {
		s.data.Hosts = s.data.Hosts[:len(s.data.Hosts)-1]
	}); err != nil {
		return nil, err
	}
	s.lastMutatedAt = time.Now().UTC()
	m := in.Masked(cm)
	return &m, nil
}

// UpdateHost 更新主机资产（内联密码/私钥传空时保持原值不变）
func (s *HostStore) UpdateHost(id string, in HostAsset) (*HostAsset, error) {
	var haChanged bool
	defer s.beginWrite(&haChanged, true)()
	idx := findIDIndexWithReload(s, &s.data.Hosts, hostID, id)
	if idx < 0 {
		return nil, fmt.Errorf("主机不存在: %s", id)
	}
	cm := s.credMapForHostAssetLocked(in)
	old := s.data.Hosts[idx]
	if in.AuthMode == "inline" || (in.AuthMode == "" && old.AuthMode == "inline" && in.CredentialID == "") {
		keepIfEmpty(&in.Password, old.Password, false)
		keepIfEmpty(&in.PrivateKey, old.PrivateKey, true)
		keepIfEmpty(&in.Passphrase, old.Passphrase, false)
	}
	if err := normalizeAndValidateHost(&in, cm, true); err != nil {
		return nil, err
	}
	in.ID, in.Status, in.LastCheckedAt = old.ID, old.Status, old.LastCheckedAt
	in.LatencyMs, in.ErrorMsg, in.SystemInfo = old.LatencyMs, old.ErrorMsg, old.SystemInfo
	in.Version = old.Version + 1
	if in.IP != old.IP || in.Port != old.Port {
		resetHostProbe(&in)
	}
	keepIfEmpty(&in.K8sNodeName, old.K8sNodeName, false)
	preserveHostScopingOnUpdate(&in, old)
	in.CreatedAt, in.UpdatedAt = old.CreatedAt, time.Now().Format(time.RFC3339)
	if err := s.persistHostLocked(&in, &haChanged); err != nil {
		return nil, err
	}
	s.data.Hosts[idx] = in
	if err := s.commitLocalLocked(haChanged, func() { s.data.Hosts[idx] = old }); err != nil {
		return nil, err
	}
	s.lastMutatedAt = time.Now().UTC()
	m := in.Masked(cm)
	return &m, nil
}

// UpsertK8sNodeHost 从 K8s 节点幂等导入或更新主机（按 IP 或节点名匹配）
func (s *HostStore) UpsertK8sNodeHost(nodeName, ip string, port int, group, credentialID string, sysInfo HostSystemInfo, tags []string) (*HostAsset, bool, error) {
	var haChanged bool
	defer s.beginWrite(&haChanged, false)()
	s.reloadHostHALocked()
	cm := s.credMapLocked()
	if _, ok := cm[credentialID]; !ok {
		return nil, false, fmt.Errorf("所选凭据 (%s) 不存在", credentialID)
	}
	if port <= 0 {
		port = 22
	}
	if strings.TrimSpace(group) == "" {
		group = "K8s 节点"
	}
	now := time.Now().Format(time.RFC3339)
	for i := range s.data.Hosts {
		h := &s.data.Hosts[i]
		if h.IP == ip || (nodeName != "" && h.K8sNodeName == nodeName) {
			old := *h
			h.Name, h.IP, h.Port, h.Group, h.K8sNodeName = nodeName, ip, port, group, nodeName
			h.AuthMode, h.CredentialID, h.UpdatedAt = "credential", credentialID, now
			h.Version++
			if h.IP != old.IP || h.Port != old.Port {
				resetHostProbe(h)
			}
			if len(tags) > 0 {
				h.Tags = tags
			}
			mergeHostSysInfo(&h.SystemInfo, sysInfo)
			if err := s.persistHostLocked(h, &haChanged); err != nil {
				*h = old
				return nil, false, err
			}
			if err := s.commitLocalLocked(haChanged, func() { *h = old }); err != nil {
				return nil, false, err
			}
			s.lastMutatedAt = time.Now().UTC()
			m := h.Masked(cm)
			return &m, false, nil
		}
	}

	newHost := HostAsset{
		ID: "host-" + uuid.NewString()[:8], Name: nodeName, IP: ip, Port: port, Group: group,
		Tags: tags, Description: "从 K8s 节点自动同步导入", K8sNodeName: nodeName,
		AuthMode: "credential", CredentialID: credentialID, Status: "unknown", SystemInfo: sysInfo, Version: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.persistHostLocked(&newHost, &haChanged); err != nil {
		return nil, false, err
	}
	s.data.Hosts = append(s.data.Hosts, newHost)
	if err := s.commitLocalLocked(haChanged, func() {
		s.data.Hosts = s.data.Hosts[:len(s.data.Hosts)-1]
	}); err != nil {
		return nil, false, err
	}
	s.lastMutatedAt = time.Now().UTC()
	m := newHost.Masked(cm)
	return &m, true, nil
}

// UpdateHostProbeResult 更新主机 SSH 探测状态与硬件水位指标
func (s *HostStore) UpdateHostProbeResult(id string, status string, latencyMs int64, errMsg string, sysInfo *HostSystemInfo) (*HostAsset, error) {
	return s.UpdateHostProbeResultWithVersion(id, 0, status, latencyMs, errMsg, sysInfo)
}

func (s *HostStore) updateHostProbeResultLocal(id string, expectedVersion int64, status string, latencyMs int64, errMsg string, sysInfo *HostSystemInfo) (*HostAsset, error) {
	var haChanged bool
	defer s.beginWrite(&haChanged, true)()
	idx := findIDIndexWithReload(s, &s.data.Hosts, hostID, id)
	if idx < 0 {
		return nil, fmt.Errorf("主机不存在: %s", id)
	}
	cm := s.credMapLocked()
	h := &s.data.Hosts[idx]
	if expectedVersion > 0 && h.Version != expectedVersion {
		return nil, fmt.Errorf("主机 %s 已被并发修改，已放弃陈旧探测写回", id)
	}
	old := *h
	h.Status, h.LastCheckedAt, h.LatencyMs, h.ErrorMsg = status, time.Now().Format(time.RFC3339), latencyMs, errMsg
	if sysInfo != nil {
		h.SystemInfo = *sysInfo
	}
	h.UpdatedAt = h.LastCheckedAt
	if err := s.commitLocalLocked(haChanged, func() { *h = old }); err != nil {
		return nil, err
	}
	m := h.Masked(cm)
	return &m, nil
}

// DeleteHost 删除主机资产
func (s *HostStore) DeleteHost(id string) error {
	var haChanged bool
	defer s.beginWrite(&haChanged, true)()
	if err := deleteEntityLocked(s, &s.data.Hosts, hostID, id, fmt.Sprintf("主机不存在: %s", id), s.deleteHostHALocked, &haChanged); err != nil {
		return err
	}
	s.lastMutatedAt = time.Now().UTC()
	return nil
}

// ===== 快捷排障命令库 CRUD =====

// ListQuickCommands 返回快捷排障命令列表
func (s *HostStore) ListQuickCommands() []HostQuickCommand {
	s.ensureHostHALoaded()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]HostQuickCommand, len(s.data.QuickCommands))
	copy(out, s.data.QuickCommands)
	return out
}

// CreateQuickCommand 新增快捷命令
func (s *HostStore) CreateQuickCommand(in HostQuickCommand) (*HostQuickCommand, error) {
	in.Name, in.Command, in.Category = strings.TrimSpace(in.Name), strings.TrimSpace(in.Command), strings.TrimSpace(in.Category)
	if in.Name == "" || in.Command == "" {
		return nil, errors.New("命令名称与指令内容不能为空")
	}
	if in.Category == "" {
		in.Category = "自定义"
	}
	var haChanged bool
	defer s.beginWrite(&haChanged, true)()
	in.ID, in.BuiltIn, in.CreatedAt = "qc-"+uuid.NewString()[:8], false, time.Now().Format(time.RFC3339)
	if err := s.persistQuickCmdLocked(&in, &haChanged); err != nil {
		return nil, err
	}
	s.data.QuickCommands = append(s.data.QuickCommands, in)
	if err := s.commitLocalLocked(haChanged, func() {
		s.data.QuickCommands = s.data.QuickCommands[:len(s.data.QuickCommands)-1]
	}); err != nil {
		return nil, err
	}
	cp := in
	return &cp, nil
}

// UpdateQuickCommand 更新快捷命令
func (s *HostStore) UpdateQuickCommand(id string, in HostQuickCommand) (*HostQuickCommand, error) {
	var haChanged bool
	defer s.beginWrite(&haChanged, true)()
	idx := findIDIndexWithReload(s, &s.data.QuickCommands, qcID, id)
	if idx < 0 {
		return nil, fmt.Errorf("快捷命令不存在: %s", id)
	}
	old := s.data.QuickCommands[idx]
	updated := old
	if n := strings.TrimSpace(in.Name); n != "" {
		updated.Name = n
	}
	if c := strings.TrimSpace(in.Category); c != "" {
		updated.Category = c
	}
	if cmd := strings.TrimSpace(in.Command); cmd != "" {
		updated.Command = cmd
	}
	updated.Description = strings.TrimSpace(in.Description)
	if err := s.persistQuickCmdLocked(&updated, &haChanged); err != nil {
		return nil, err
	}
	s.data.QuickCommands[idx] = updated
	if err := s.commitLocalLocked(haChanged, func() { s.data.QuickCommands[idx] = old }); err != nil {
		return nil, err
	}
	return &updated, nil
}

// DeleteQuickCommand 删除快捷命令
func (s *HostStore) DeleteQuickCommand(id string) error {
	var haChanged bool
	defer s.beginWrite(&haChanged, true)()
	return deleteEntityLocked(s, &s.data.QuickCommands, qcID, id, fmt.Sprintf("快捷命令不存在: %s", id), s.deleteQuickCmdHALocked, &haChanged)
}
