package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/yunzck8s/KubeZhiwei/store"

	"github.com/wonderivan/logger"
)

// ===== HostStore MySQL CRUD + 热重载衔接 =====

func (s *HostStore) initFromHARepo(repo store.HostRepository) error {
	if s == nil || repo == nil {
		return nil
	}
	haHostRegistry.track(s)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	creds, err := repo.ListCredentials(ctx)
	if err != nil {
		return fmt.Errorf("从 MySQL 加载托管凭据失败: %w", err)
	}
	hosts, err := repo.ListHosts(ctx)
	if err != nil {
		return fmt.Errorf("从 MySQL 加载主机资产失败: %w", err)
	}
	qcs, err := repo.ListQuickCommands(ctx)
	if err != nil {
		return fmt.Errorf("从 MySQL 加载快捷命令失败: %w", err)
	}

	data := hostStoreFile{
		Credentials:   make([]HostCredential, 0, len(creds)),
		Hosts:         make([]HostAsset, 0, len(hosts)),
		QuickCommands: make([]HostQuickCommand, 0, len(qcs)),
	}
	for _, c := range creds {
		data.Credentials = append(data.Credentials, storeCredToService(c))
	}
	for _, h := range hosts {
		data.Hosts = append(data.Hosts, storeHostToService(h))
	}
	if len(qcs) == 0 {
		data.QuickCommands = defaultHostQuickCommands(time.Now().Format(time.RFC3339))
	} else {
		for _, q := range qcs {
			data.QuickCommands = append(data.QuickCommands, HostQuickCommand{
				ID: q.ID, Name: q.Name, Category: q.Category, Command: q.Command,
				Description: q.Description, BuiltIn: q.BuiltIn, CreatedAt: q.CreatedAt,
			})
		}
	}

	s.mu.Lock()
	changed := s.haLoaded && hostsSliceChanged(s.data.Hosts, data.Hosts)
	s.data = data
	s.haLoaded, s.haLoadedAt = true, time.Now()
	if changed {
		s.lastMutatedAt = time.Now().UTC()
	}
	s.mu.Unlock()
	return nil
}

// ReloadFromHA 从 MySQL 重载主机资产、托管凭据与快捷命令缓存
func (s *HostStore) ReloadFromHA() error {
	if s == nil {
		return nil
	}
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil {
		return nil
	}
	return s.initFromHARepo(rt.Hosts)
}

func (s *HostStore) ensureHostHALoaded() {
	if s == nil {
		return
	}
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil {
		return
	}
	haHostRegistry.track(s)
	s.mu.RLock()
	loaded := s.haLoaded && !s.haLoadedAt.IsZero() && time.Since(s.haLoadedAt) < hostStoreHACacheTTL
	s.mu.RUnlock()
	if !loaded {
		if err := s.initFromHARepo(rt.Hosts); err != nil {
			logger.Warn("[HA] 延迟加载 HostStore 失败: %v", err)
		}
	}
}

func (s *HostStore) ensureHostHALoadedLocked() {
	if s == nil {
		return
	}
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil || s.haLoaded {
		return
	}
	_ = s.reloadHostHALocked()
}

func (s *HostStore) reloadHostOnMiss() bool {
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil {
		return false
	}
	return s.initFromHARepo(rt.Hosts) == nil
}

func (s *HostStore) reloadHostHALocked() bool {
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	creds, err := rt.Hosts.ListCredentials(ctx)
	if err != nil {
		return false
	}
	hosts, err := rt.Hosts.ListHosts(ctx)
	if err != nil {
		return false
	}
	qcs, err := rt.Hosts.ListQuickCommands(ctx)
	if err != nil {
		return false
	}
	data := hostStoreFile{
		Credentials:   make([]HostCredential, 0, len(creds)),
		Hosts:         make([]HostAsset, 0, len(hosts)),
		QuickCommands: make([]HostQuickCommand, 0, len(qcs)),
	}
	for _, c := range creds {
		data.Credentials = append(data.Credentials, storeCredToService(c))
	}
	for _, h := range hosts {
		data.Hosts = append(data.Hosts, storeHostToService(h))
	}
	if len(qcs) == 0 {
		data.QuickCommands = defaultHostQuickCommands(time.Now().Format(time.RFC3339))
	} else {
		for _, q := range qcs {
			data.QuickCommands = append(data.QuickCommands, HostQuickCommand{
				ID: q.ID, Name: q.Name, Category: q.Category, Command: q.Command,
				Description: q.Description, BuiltIn: q.BuiltIn, CreatedAt: q.CreatedAt,
			})
		}
	}
	s.data = data
	s.haLoaded, s.haLoadedAt = true, time.Now()
	return true
}

func (s *HostStore) persistCredentialLocked(c *HostCredential, haChanged *bool) error {
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil || c == nil {
		return nil
	}
	sc := serviceCredToStore(*c)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.Hosts.UpsertCredential(ctx, &sc); err != nil {
		return fmt.Errorf("保存凭据到 MySQL 失败: %w", err)
	}
	*c = storeCredToService(sc)
	*haChanged = true
	return nil
}

func (s *HostStore) deleteCredentialHALocked(id string) (bool, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := rt.Hosts.DeleteCredential(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return true, fmt.Errorf("凭据不存在: %s", id)
	}
	return true, err
}

func (s *HostStore) persistHostLocked(h *HostAsset, haChanged *bool) error {
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil || h == nil {
		return nil
	}
	sh := serviceHostToStore(*h)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.Hosts.UpsertHost(ctx, &sh); err != nil {
		return fmt.Errorf("保存主机资产到 MySQL 失败: %w", err)
	}
	*h = storeHostToService(sh)
	*haChanged = true
	return nil
}

func (s *HostStore) deleteHostHALocked(id string) (bool, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := rt.Hosts.DeleteHost(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return true, fmt.Errorf("主机不存在: %s", id)
	}
	return true, err
}

func (s *HostStore) persistQuickCmdLocked(q *HostQuickCommand, haChanged *bool) error {
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil || q == nil {
		return nil
	}
	sq := store.HostQuickCommand{
		ID: q.ID, Name: q.Name, Category: q.Category, Command: q.Command,
		Description: q.Description, BuiltIn: q.BuiltIn, CreatedAt: q.CreatedAt,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rt.Hosts.UpsertQuickCommand(ctx, &sq); err != nil {
		return fmt.Errorf("保存快捷命令到 MySQL 失败: %w", err)
	}
	q.CreatedAt = sq.CreatedAt
	*haChanged = true
	return nil
}

func (s *HostStore) deleteQuickCmdHALocked(id string) (bool, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := rt.Hosts.DeleteQuickCommand(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return true, fmt.Errorf("快捷命令不存在: %s", id)
	}
	return true, err
}

func publishHostHAIfChanged(haChanged *bool) {
	if haChanged != nil && *haChanged {
		publishHAInvalidate("hosts")
	}
}

func storeCredToService(c store.HostCredential) HostCredential {
	return HostCredential{
		ID: c.ID, Name: c.Name, Username: c.Username, AuthType: c.AuthType,
		Password: c.Password, PrivateKey: c.PrivateKey, Passphrase: c.Passphrase,
		HasSecret: c.HasSecret, HostCount: c.HostCount, Description: c.Description,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
}

func serviceCredToStore(c HostCredential) store.HostCredential {
	return store.HostCredential{
		ID: c.ID, Name: c.Name, Username: c.Username, AuthType: c.AuthType,
		Password: c.Password, PrivateKey: c.PrivateKey, Passphrase: c.Passphrase,
		HasSecret: c.HasSecret, HostCount: c.HostCount, Description: c.Description,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
}

// UpdateHostProbeResultWithVersion 在 HA MySQL 模式下按版本号做局部状态更新，避免覆写并发编辑或复活已删主机。
func (s *HostStore) UpdateHostProbeResultWithVersion(id string, expectedVersion int64, status string, latencyMs int64, errMsg string, sysInfo *HostSystemInfo) (*HostAsset, error) {
	rt := GetHARuntime()
	if rt == nil || rt.Hosts == nil {
		return s.updateHostProbeResultLocal(id, expectedVersion, status, latencyMs, errMsg, sysInfo)
	}
	now := time.Now().UTC()
	sys := HostSystemInfo{}
	if sysInfo != nil {
		sys = *sysInfo
	} else {
		s.mu.RLock()
		if idx := findIDIndex(s.data.Hosts, hostID, id); idx >= 0 {
			sys = s.data.Hosts[idx].SystemInfo
		}
		s.mu.RUnlock()
	}
	sysRaw, _ := json.Marshal(sys)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	updated, err := rt.Hosts.UpdateHostProbeStatus(ctx, id, expectedVersion, status, &now, latencyMs, errMsg, string(sysRaw))
	cancel()
	if err != nil {
		return nil, err
	}
	if !updated {
		s.mu.Lock()
		_ = s.reloadHostHALocked()
		s.mu.Unlock()
		return nil, fmt.Errorf("主机 %s 已被删除或并发修改，已放弃陈旧探测写回", id)
	}
	publishHAInvalidate("hosts")
	s.mu.Lock()
	defer s.mu.Unlock()
	if idx := findIDIndex(s.data.Hosts, hostID, id); idx >= 0 {
		h := &s.data.Hosts[idx]
		if expectedVersion > 0 && h.Version != expectedVersion {
			return nil, fmt.Errorf("主机 %s 已被并发修改，已放弃陈旧探测写回", id)
		}
		h.Status, h.LastCheckedAt, h.LatencyMs, h.ErrorMsg = status, formatRFC3339UTCIfZero(now), latencyMs, errMsg
		h.SystemInfo, h.UpdatedAt = sys, h.LastCheckedAt
		m := h.Masked(s.credMapLocked())
		return &m, nil
	}
	if s.reloadHostHALocked() {
		if idx := findIDIndex(s.data.Hosts, hostID, id); idx >= 0 {
			m := s.data.Hosts[idx].Masked(s.credMapLocked())
			return &m, nil
		}
	}
	return nil, fmt.Errorf("主机不存在: %s", id)
}

func formatRFC3339UTCIfZero(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func storeHostToService(h store.HostAsset) HostAsset {
	tags := h.Tags
	if tags == nil {
		tags = []string{}
	}
	return HostAsset{
		ID: h.ID, Name: h.Name, IP: h.IP, Port: h.Port, Group: h.Group,
		Tags: tags, Description: h.Description, K8sNodeName: h.K8sNodeName,
		ClusterName: h.ClusterName, Sensitivity: h.Sensitivity, ReadonlyCredentialID: h.ReadonlyCredentialID,
		AuthMode: h.AuthMode, CredentialID: h.CredentialID,
		Username: h.Username, AuthType: h.AuthType, Password: h.Password,
		PrivateKey: h.PrivateKey, Passphrase: h.Passphrase, HasSecret: h.HasSecret,
		Status: h.Status, LastCheckedAt: h.LastCheckedAt, LatencyMs: h.LatencyMs, ErrorMsg: h.ErrorMsg,
		SystemInfo: HostSystemInfo{
			OSName: h.SystemInfo.OSName, Kernel: h.SystemInfo.Kernel, Arch: h.SystemInfo.Arch,
			Hostname: h.SystemInfo.Hostname, CPUCores: h.SystemInfo.CPUCores, CPUUsagePct: h.SystemInfo.CPUUsagePct,
			MemTotalBytes: h.SystemInfo.MemTotalBytes, MemUsedBytes: h.SystemInfo.MemUsedBytes, MemUsagePct: h.SystemInfo.MemUsagePct,
			DiskTotalBytes: h.SystemInfo.DiskTotalBytes, DiskUsedBytes: h.SystemInfo.DiskUsedBytes, DiskUsagePct: h.SystemInfo.DiskUsagePct,
			UptimeSeconds: h.SystemInfo.UptimeSeconds,
		},
		Version: h.Version, CreatedAt: h.CreatedAt, UpdatedAt: h.UpdatedAt,
	}
}

func serviceHostToStore(h HostAsset) store.HostAsset {
	tags := h.Tags
	if tags == nil {
		tags = []string{}
	}
	return store.HostAsset{
		ID: h.ID, Name: h.Name, IP: h.IP, Port: h.Port, Group: h.Group,
		Tags: tags, Description: h.Description, K8sNodeName: h.K8sNodeName,
		ClusterName: h.ClusterName, Sensitivity: h.Sensitivity, ReadonlyCredentialID: h.ReadonlyCredentialID,
		AuthMode: h.AuthMode, CredentialID: h.CredentialID,
		Username: h.Username, AuthType: h.AuthType, Password: h.Password,
		PrivateKey: h.PrivateKey, Passphrase: h.Passphrase, HasSecret: h.HasSecret,
		Status: h.Status, LastCheckedAt: h.LastCheckedAt, LatencyMs: h.LatencyMs, ErrorMsg: h.ErrorMsg,
		SystemInfo: store.HostSystemInfo{
			OSName: h.SystemInfo.OSName, Kernel: h.SystemInfo.Kernel, Arch: h.SystemInfo.Arch,
			Hostname: h.SystemInfo.Hostname, CPUCores: h.SystemInfo.CPUCores, CPUUsagePct: h.SystemInfo.CPUUsagePct,
			MemTotalBytes: h.SystemInfo.MemTotalBytes, MemUsedBytes: h.SystemInfo.MemUsedBytes, MemUsagePct: h.SystemInfo.MemUsagePct,
			DiskTotalBytes: h.SystemInfo.DiskTotalBytes, DiskUsedBytes: h.SystemInfo.DiskUsedBytes, DiskUsagePct: h.SystemInfo.DiskUsagePct,
			UptimeSeconds: h.SystemInfo.UptimeSeconds,
		},
		Version: h.Version, CreatedAt: h.CreatedAt, UpdatedAt: h.UpdatedAt,
	}
}

func defaultHostQuickCommands(now string) []HostQuickCommand {
	return []HostQuickCommand{
		{ID: "qc-top-load", Name: "系统负载与进程 Top10", Category: "系统负载", Command: "uptime && echo '--- CPU Top 10 ---' && ps -eo pid,user,%cpu,%mem,comm --sort=-%cpu | head -n 11 && echo '--- MEM Top 10 ---' && ps -eo pid,user,%cpu,%mem,comm --sort=-%mem | head -n 11", Description: "查看系统平均负载及 CPU/内存占用最高的前 10 个进程", BuiltIn: true, CreatedAt: now},
		{ID: "qc-disk-inode", Name: "磁盘容量与 Inode 占用检查", Category: "磁盘与存储", Command: "df -hT -x tmpfs -x devtmpfs && echo '--- Inode Usage ---' && df -i -x tmpfs -x devtmpfs", Description: "排查各挂载分区磁盘空间与 Inode 耗尽问题", BuiltIn: true, CreatedAt: now},
		{ID: "qc-net-ss", Name: "网络监听与 TCP 连接态统计", Category: "网络诊断", Command: "ss -s && echo '--- Listening Ports ---' && ss -tulpn | head -n 40", Description: "汇总 TCP 连接状态分布（TIME-WAIT/ESTAB）及监听端口进程", BuiltIn: true, CreatedAt: now},
		{ID: "qc-kubelet-status", Name: "Kubelet 状态与近期日志", Category: "K8s 节点", Command: "systemctl status kubelet --no-pager -l | head -n 30 && echo '--- Recent Kubelet Logs ---' && journalctl -u kubelet --no-pager -n 40", Description: "检查 K8s 节点 kubelet 服务运行状态与最近 40 行日志", BuiltIn: true, CreatedAt: now},
		{ID: "qc-containerd-status", Name: "Containerd 容器运行态检查", Category: "K8s 节点", Command: "systemctl status containerd --no-pager | head -n 20 && crictl ps -a | head -n 35", Description: "检查 containerd 运行状态与本机 CRI 容器列表", BuiltIn: true, CreatedAt: now},
		{ID: "qc-dmesg-oom", Name: "内核 OOM 与 dmesg 异常排查", Category: "内核与日志", Command: "dmesg -T | grep -E -i 'oom|killed|error|fail|segfault|ext4|xfs' | tail -n 50", Description: "检索内核环形缓冲区中的宿主级 OOM Killer、文件系统错误或硬件故障", BuiltIn: true, CreatedAt: now},
		{ID: "qc-mem-detail", Name: "内存分布与 Slab/缓存详情", Category: "系统负载", Command: "free -h && echo '--- /proc/meminfo ---' && grep -E 'MemTotal|MemFree|MemAvailable|Buffers|Cached|SwapTotal|SwapFree|Dirty|Slab|SReclaimable|SUnreclaim|AnonPages|HugePages' /proc/meminfo", Description: "深入分析宿主机可用内存、PageCache、Slab 内核缓存及 Swap 占用", BuiltIn: true, CreatedAt: now},
		{ID: "qc-zombie-dstate", Name: "僵尸进程与 D 状态进程排查", Category: "系统负载", Command: "ps -eo stat,pid,ppid,user,wchan:24,comm | awk 'NR==1 || $1 ~ /^[DZ]/'", Description: "定位 Z（僵尸）进程及 D（不可中断 I/O 阻塞）进程及其内核等待通道", BuiltIn: true, CreatedAt: now},
	}
}
