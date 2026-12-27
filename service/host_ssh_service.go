package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// HostSSH 全局主机 SSH 拨号、探测与远程执行服务
var HostSSH = &HostSSHService{}

type HostSSHService struct{}

// HostExecResult 非交互式 SSH 命令执行结果
type HostExecResult struct {
	HostID     string `json:"host_id"`
	HostName   string `json:"host_name"`
	HostIP     string `json:"host_ip"`
	SSHUser    string `json:"ssh_user,omitempty"`
	Command    string `json:"command"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	ExitCode   int    `json:"exit_code"`
	DurationMs int64  `json:"duration_ms"`
}

const hostProbePosixScript = `export LC_ALL=C
echo "HOSTNAME=$(hostname 2>/dev/null || uname -n 2>/dev/null)"
echo "KERNEL=$(uname -r 2>/dev/null)"
echo "ARCH=$(uname -m 2>/dev/null)"
if [ -r /etc/os-release ]; then
  . /etc/os-release
  echo "OS_NAME=${PRETTY_NAME:-$NAME}"
fi
echo "CPU_CORES=$(nproc 2>/dev/null || grep -c '^processor' /proc/cpuinfo 2>/dev/null || echo 1)"
if [ -r /proc/uptime ]; then
  awk '{printf "UPTIME=%d\n", $1}' /proc/uptime 2>/dev/null
fi
if [ -r /proc/meminfo ]; then
  awk '/^MemTotal:/ {t=$2*1024} /^MemAvailable:/ {a=$2*1024} /^MemFree:/ {f=$2*1024} /^Buffers:/ {b=$2*1024} /^Cached:/ {c=$2*1024} END {if(t>0){avail=a>0?a:(f+b+c); used=t-avail; if(used<0)used=0; printf "MEM_TOTAL=%.0f\nMEM_USED=%.0f\nMEM_PCT=%.1f\n", t, used, (used*100.0)/t}}' /proc/meminfo 2>/dev/null
fi
df -B1 / 2>/dev/null | awk 'NR==2 {if($2>0) printf "DISK_TOTAL=%s\nDISK_USED=%s\nDISK_PCT=%.1f\n", $2, $3, ($3*100.0)/$2}'
if [ -r /proc/stat ]; then
  s1=$(awk '/^cpu / {print $2+$3+$4+$5+$6+$7+$8, $5+$6}' /proc/stat)
  sleep 0.12 2>/dev/null || sleep 1
  s2=$(awk '/^cpu / {print $2+$3+$4+$5+$6+$7+$8, $5+$6}' /proc/stat)
  echo "$s1 $s2" | awk '{dt=$3-$1; di=$4-$2; if(dt>0) printf "CPU_PCT=%.1f\n", (dt-di)*100.0/dt}'
fi
`

// DialWithAuth 使用显式认证参数建立 SSH 客户端连接并返回握手延迟（ms）
func (s *HostSSHService) DialWithAuth(
	ctx context.Context,
	ip string,
	port int,
	username, authType, password, privateKey, passphrase string,
) (*ssh.Client, int64, error) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return nil, 0, errors.New("主机 IP 不能为空")
	}
	if port <= 0 || port > 65535 {
		port = 22
	}
	username = strings.TrimSpace(username)
	if username == "" {
		username = "root"
	}

	var authMethods []ssh.AuthMethod
	if authType == "private_key" || strings.TrimSpace(privateKey) != "" {
		keyBytes := []byte(strings.TrimSpace(privateKey))
		var signer ssh.Signer
		var err error
		if passphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase(keyBytes, []byte(passphrase))
		} else {
			signer, err = ssh.ParsePrivateKey(keyBytes)
		}
		if err != nil {
			return nil, 0, fmt.Errorf("解析 SSH 私钥失败: %w", err)
		}
		authMethods = append(authMethods, ssh.PublicKeys(signer))
	}
	if password != "" {
		authMethods = append(authMethods,
			ssh.Password(password),
			ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range questions {
					answers[i] = password
				}
				return answers, nil
			}),
		)
	}
	if len(authMethods) == 0 {
		return nil, 0, errors.New("未配置有效的 SSH 密码或私钥")
	}

	timeout := 8 * time.Second
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl); rem > 0 && rem < timeout {
			timeout = rem
		}
	}

	sshCfg := &ssh.ClientConfig{
		User:            username,
		Auth:            authMethods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         timeout,
	}

	addr := net.JoinHostPort(ip, strconv.Itoa(port))
	started := time.Now()
	dialer := net.Dialer{Timeout: timeout}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, 0, fmt.Errorf("TCP 连接 %s 失败: %w", addr, err)
	}
	_ = rawConn.SetDeadline(time.Now().Add(timeout))
	stopHandshake := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
	defer stopHandshake()
	c, chans, reqs, err := ssh.NewClientConn(rawConn, addr, sshCfg)
	if err != nil {
		_ = rawConn.Close()
		return nil, 0, err
	}
	_ = rawConn.SetDeadline(time.Time{})
	latency := time.Since(started).Milliseconds()
	if latency < 1 {
		latency = 1
	}
	return ssh.NewClient(c, chans, reqs), latency, nil
}

// DialHost 根据已纳管的主机 ID / IP / 名称自动解密凭据并建立 SSH 连接
func (s *HostSSHService) DialHost(ctx context.Context, idOrIPOrName string) (*ssh.Client, *ResolvedHostAuth, int64, error) {
	if Hosts == nil {
		return nil, nil, 0, errors.New("主机资产存储尚未初始化")
	}
	resolved, err := Hosts.ResolveHostAuth(idOrIPOrName)
	if err != nil {
		return nil, nil, 0, err
	}
	cli, latency, err := s.DialWithAuth(
		ctx,
		resolved.Host.IP,
		resolved.Host.Port,
		resolved.Username,
		resolved.AuthType,
		resolved.Password,
		resolved.PrivateKey,
		resolved.Passphrase,
	)
	if err != nil {
		return nil, resolved, 0, err
	}
	return cli, resolved, latency, nil
}

// ParseProbeOutput 解析 POSIX 采集脚本输出的主机硬件与系统水位
func ParseProbeOutput(out string, fallback HostSystemInfo) HostSystemInfo {
	info := fallback
	for _, rawLine := range strings.Split(out, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.Trim(strings.TrimSpace(line[idx+1:]), `"`)
		if v == "" {
			continue
		}
		switch k {
		case "HOSTNAME":
			info.Hostname = v
		case "KERNEL":
			info.Kernel = v
		case "ARCH":
			info.Arch = v
		case "OS_NAME":
			info.OSName = v
		case "CPU_CORES":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				info.CPUCores = n
			}
		case "UPTIME":
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				info.UptimeSeconds = n
			}
		case "MEM_TOTAL":
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				info.MemTotalBytes = n
			}
		case "MEM_USED":
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				info.MemUsedBytes = n
			}
		case "MEM_PCT":
			if f, err := strconv.ParseFloat(v, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				info.MemUsagePct = math.Round(f*10) / 10
			}
		case "DISK_TOTAL":
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				info.DiskTotalBytes = n
			}
		case "DISK_USED":
			if n, err := strconv.ParseUint(v, 10, 64); err == nil {
				info.DiskUsedBytes = n
			}
		case "DISK_PCT":
			if f, err := strconv.ParseFloat(v, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				info.DiskUsagePct = math.Round(f*10) / 10
			}
		case "CPU_PCT":
			if f, err := strconv.ParseFloat(v, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				if f < 0 {
					f = 0
				}
				if f > 100 {
					f = 100
				}
				info.CPUUsagePct = math.Round(f*10) / 10
			}
		}
	}
	return info
}

// ProbeRawConnection 在保存主机前直接测试 SSH 连通性并采集系统指纹
func (s *HostSSHService) ProbeRawConnection(
	ctx context.Context,
	ip string,
	port int,
	username, authType, password, privateKey, passphrase string,
) (*HostSystemInfo, int64, error) {
	cli, latency, err := s.DialWithAuth(ctx, ip, port, username, authType, password, privateKey, passphrase)
	if err != nil {
		return nil, 0, err
	}
	defer cli.Close()

	sess, err := cli.NewSession()
	if err != nil {
		return &HostSystemInfo{}, latency, nil
	}
	defer sess.Close()

	var stdout bytes.Buffer
	sess.Stdout = &stdout
	_ = sess.Run(hostProbePosixScript)
	sysInfo := ParseProbeOutput(stdout.String(), HostSystemInfo{})
	return &sysInfo, latency, nil
}

// ProbeHost 对指定主机执行 SSH 连通性探测与硬件/系统水位采集并落盘更新
func (s *HostSSHService) ProbeHost(ctx context.Context, idOrIPOrName string) (*HostAsset, error) {
	if Hosts == nil {
		return nil, errors.New("主机资产存储尚未初始化")
	}
	resolved, err := Hosts.ResolveHostAuth(idOrIPOrName)
	if err != nil {
		return nil, err
	}
	return s.probeResolved(ctx, resolved)
}

func (s *HostSSHService) probeResolved(ctx context.Context, resolved *ResolvedHostAuth) (*HostAsset, error) {
	hostID := resolved.Host.ID

	probeCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	cli, latency, dialErr := s.DialWithAuth(
		probeCtx,
		resolved.Host.IP,
		resolved.Host.Port,
		resolved.Username,
		resolved.AuthType,
		resolved.Password,
		resolved.PrivateKey,
		resolved.Passphrase,
	)
	if dialErr != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		status := "offline"
		errStr := dialErr.Error()
		lower := strings.ToLower(errStr)
		if strings.Contains(lower, "unable to authenticate") ||
			strings.Contains(lower, "no supported methods remain") ||
			strings.Contains(lower, "解析 ssh 私钥失败") ||
			strings.Contains(lower, "未配置有效的") {
			status = "auth_failed"
		}
		updated, writeErr := Hosts.UpdateHostProbeResultWithVersion(hostID, resolved.Host.Version, status, 0, errStr, &HostSystemInfo{})
		if writeErr != nil {
			return nil, writeErr
		}
		return updated, dialErr
	}
	defer cli.Close()

	// 同时覆盖 NewSession 和脚本读取。退租或请求取消时不得写入虚假的离线状态。
	stop := context.AfterFunc(probeCtx, func() { _ = cli.Close() })
	defer stop()
	sess, err := cli.NewSession()
	var out []byte
	if err == nil {
		defer sess.Close()
		out, err = sess.Output(hostProbePosixScript)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	sysInfo := ParseProbeOutput(string(out), HostSystemInfo{})
	if err != nil || probeCtx.Err() != nil || sysInfo == (HostSystemInfo{}) {
		const msg = "SSH 已连接，但系统水位采集失败"
		updated, writeErr := Hosts.UpdateHostProbeResultWithVersion(hostID, resolved.Host.Version, "unknown", latency, msg, &HostSystemInfo{})
		if writeErr != nil {
			return nil, writeErr
		}
		return updated, errors.New(msg)
	}
	return Hosts.UpdateHostProbeResultWithVersion(hostID, resolved.Host.Version, "online", latency, "", &sysInfo)
}

// ProbeAllHosts 并发巡检全部纳管主机的 SSH 连通性与系统水位
func (s *HostSSHService) ProbeAllHosts(ctx context.Context) []HostAsset {
	if Hosts == nil {
		return nil
	}
	all := Hosts.ListHosts()
	if len(all) == 0 {
		return all
	}
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for _, h := range all {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			_, _ = s.ProbeHost(ctx, id)
		}(h.ID)
	}
	wg.Wait()
	return Hosts.ListHosts()
}

// ExecCommand 在目标主机上执行非交互式 Shell 命令并记入审计（供快捷诊断与历史调用方使用）
func (s *HostSSHService) ExecCommand(
	ctx context.Context,
	idOrIPOrName, command, actor, sessionID, clientIP string,
	timeout time.Duration,
) (*HostExecResult, error) {
	return s.ExecCommandWithAudit(ctx, idOrIPOrName, command, "", actor, "", sessionID, clientIP, timeout)
}

// ExecCommandWithAudit 在目标主机上执行非交互式 Shell 命令并写入含用户 ID 与动作类型的主机审计日志
func (s *HostSSHService) ExecCommandWithAudit(
	ctx context.Context,
	idOrIPOrName, command, userID, actor, action, sessionID, clientIP string,
	timeout time.Duration,
) (*HostExecResult, error) {
	uid, act := normalizeHostAuditActor(userID, actor)
	actKind := strings.TrimSpace(action)
	if actKind == "" {
		actKind = "ssh_cmd"
		if act == "ai-agent" {
			actKind = "ai_exec"
		}
	}
	return s.ExecCommandWithAuditV2(ctx, idOrIPOrName, command, HostExecAuditMeta{
		UserID:    uid,
		Actor:     act,
		ViaAgent:  strings.HasPrefix(strings.ToLower(actKind), "ai_") || act == "ai-agent",
		Action:    actKind,
		SessionID: sessionID,
		ClientIP:  clientIP,
		Tier:      1, // 保持历史调用方使用主凭据拨号语义
	}, timeout)
}

// ExecCommandWithAuditV2 支持双凭据拨号（DialHostForTier）与完整 v2 审计归因（actor_type / via_agent / turn_id / tool_use_id / risk_tier / approval_mode）。
func (s *HostSSHService) ExecCommandWithAuditV2(
	ctx context.Context,
	idOrIPOrName, command string,
	meta HostExecAuditMeta,
	timeout time.Duration,
) (*HostExecResult, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return nil, errors.New("执行命令不能为空")
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if timeout > 5*time.Minute {
		timeout = 5 * time.Minute
	}
	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	started := time.Now()
	cli, resolved, _, err := s.DialHostForTier(execCtx, idOrIPOrName, meta.Tier, meta.Principal, meta.RequireNonRootForNormalUsers)
	if err != nil {
		return nil, err
	}
	defer cli.Close()

	sess, err := cli.NewSession()
	if err != nil {
		return nil, fmt.Errorf("创建 SSH 会话失败: %w", err)
	}
	defer sess.Close()

	var stdout, stderr bytes.Buffer
	sess.Stdout = &stdout
	sess.Stderr = &stderr

	runDone := make(chan error, 1)
	go func() {
		runDone <- sess.Run(command)
	}()

	var runErr error
	select {
	case <-execCtx.Done():
		_ = sess.Close()
		runErr = fmt.Errorf("命令执行超时 (%s)", timeout)
	case runErr = <-runDone:
	}

	exitCode := 0
	if runErr != nil {
		var exitErr *ssh.ExitError
		if errors.As(runErr, &exitErr) {
			exitCode = exitErr.ExitStatus()
		} else {
			exitCode = -1
		}
	}
	durationMs := time.Since(started).Milliseconds()
	risk, _, _ := ClassifyHostCommandRisk(command)
	uid := strings.TrimSpace(meta.UserID)
	act := strings.TrimSpace(meta.Actor)
	actKind := strings.TrimSpace(meta.Action)
	if actKind == "" {
		actKind = "ssh_cmd"
		if meta.ViaAgent || act == "ai-agent" {
			actKind = "ai_exec"
		}
	}
	if !meta.ViaAgent && uid == "" && act == "" {
		uid, act = normalizeHostAuditActor(uid, act)
	}
	if HostAudit != nil {
		HostAudit.Append(HostAuditEntry{
			UserID:       uid,
			Actor:        act,
			ActorType:    strings.TrimSpace(meta.ActorType),
			ViaAgent:     meta.ViaAgent,
			SessionID:    strings.TrimSpace(meta.SessionID),
			TurnID:       strings.TrimSpace(meta.TurnID),
			ToolUseID:    strings.TrimSpace(meta.ToolUseID),
			ClientIP:     strings.TrimSpace(meta.ClientIP),
			HostID:       resolved.Host.ID,
			HostName:     resolved.Host.Name,
			HostIP:       resolved.Host.IP,
			SSHUser:      resolved.Username,
			Action:       actKind,
			Command:      command,
			RiskLevel:    risk,
			RiskTier:     strings.TrimSpace(meta.RiskTier),
			ApprovalMode: strings.TrimSpace(meta.ApprovalMode),
			ExitCode:     exitCode,
			DurationMs:   durationMs,
		})
	}

	const maxExecOutputBytes = 64 * 1024
	truncateExecOut := func(s string) string {
		if len(s) <= maxExecOutputBytes {
			return s
		}
		return s[:maxExecOutputBytes] + "\n...[output truncated at 64 KiB]"
	}

	res := &HostExecResult{
		HostID:     resolved.Host.ID,
		HostName:   resolved.Host.Name,
		HostIP:     resolved.Host.IP,
		SSHUser:    resolved.Username,
		Command:    command,
		Stdout:     truncateExecOut(stdout.String()),
		Stderr:     truncateExecOut(stderr.String()),
		ExitCode:   exitCode,
		DurationMs: durationMs,
	}
	if runErr != nil && exitCode == -1 {
		return res, runErr
	}
	return res, nil
}

// ImportFromK8sNodes 从 K8s 集群节点一键同步导入主机并绑定指定凭据
func (s *HostSSHService) ImportFromK8sNodes(
	ctx context.Context,
	cluster, credentialID, group string,
	port int,
	nodeNames []string,
	autoProbe bool,
) ([]HostAsset, error) {
	if Hosts == nil {
		return nil, errors.New("主机资产存储尚未初始化")
	}
	client, err := K8s.GetClient(cluster)
	if err != nil {
		return nil, fmt.Errorf("获取 K8s 集群客户端失败: %w", err)
	}
	nodeList, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("查询 K8s 节点列表失败: %w", err)
	}

	allowSet := make(map[string]bool, len(nodeNames))
	for _, n := range nodeNames {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			allowSet[trimmed] = true
		}
	}

	clusterName := firstNonEmpty(strings.TrimSpace(cluster), NormalizeClusterForRBAC(""))
	imported := make([]HostAsset, 0, len(nodeList.Items))
	for _, node := range nodeList.Items {
		if len(allowSet) > 0 && !allowSet[node.Name] {
			continue
		}
		ip := extractNodeInternalIP(&node)
		if ip == "" {
			continue
		}
		sysInfo := HostSystemInfo{
			OSName:   node.Status.NodeInfo.OSImage,
			Kernel:   node.Status.NodeInfo.KernelVersion,
			Arch:     node.Status.NodeInfo.Architecture,
			Hostname: node.Name,
		}
		if cpuQty, ok := node.Status.Capacity[corev1.ResourceCPU]; ok {
			sysInfo.CPUCores = int(cpuQty.Value())
		}
		if memQty, ok := node.Status.Capacity[corev1.ResourceMemory]; ok {
			if v := memQty.Value(); v > 0 {
				sysInfo.MemTotalBytes = uint64(v)
			}
		}
		tags := extractNodeRoleTags(&node)
		sensitivity := HostSensitivityStandard
		if isK8sControlPlaneNode(&node, tags) {
			sensitivity = HostSensitivityControlPlane
		}
		hostAsset, _, uerr := Hosts.UpsertK8sNodeHostWithMeta(node.Name, ip, port, group, credentialID, clusterName, sensitivity, sysInfo, tags)
		if uerr != nil {
			return nil, uerr
		}
		imported = append(imported, *hostAsset)
	}

	if autoProbe && len(imported) > 0 {
		sem := make(chan struct{}, 6)
		var wg sync.WaitGroup
		for i := range imported {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				if updated, perr := s.ProbeHost(ctx, imported[idx].ID); perr == nil && updated != nil {
					imported[idx] = *updated
				}
			}(i)
		}
		wg.Wait()
	}

	return imported, nil
}

func extractNodeInternalIP(node *corev1.Node) string {
	for _, addr := range node.Status.Addresses {
		if addr.Type == corev1.NodeInternalIP && strings.TrimSpace(addr.Address) != "" {
			return strings.TrimSpace(addr.Address)
		}
	}
	for _, addr := range node.Status.Addresses {
		if addr.Type == corev1.NodeExternalIP && strings.TrimSpace(addr.Address) != "" {
			return strings.TrimSpace(addr.Address)
		}
	}
	return ""
}

func extractNodeRoleTags(node *corev1.Node) []string {
	var roles []string
	for k, v := range node.Labels {
		if strings.HasPrefix(k, "node-role.kubernetes.io/") {
			r := strings.TrimPrefix(k, "node-role.kubernetes.io/")
			if r != "" {
				roles = append(roles, r)
			}
		} else if k == "kubernetes.io/role" && v != "" {
			roles = append(roles, v)
		}
	}
	if len(roles) == 0 {
		roles = append(roles, "worker")
	}
	return roles
}

func isK8sControlPlaneNode(node *corev1.Node, tags []string) bool {
	if node != nil {
		for k, v := range node.Labels {
			lk := strings.ToLower(strings.TrimSpace(k))
			lv := strings.ToLower(strings.TrimSpace(v))
			if lk == "node-role.kubernetes.io/control-plane" || lk == "node-role.kubernetes.io/master" {
				return true
			}
			if lk == "kubernetes.io/role" && (lv == "master" || lv == "control-plane" || lv == "control_plane") {
				return true
			}
		}
	}
	for _, t := range tags {
		lt := strings.ToLower(strings.TrimSpace(t))
		if lt == "control-plane" || lt == "control_plane" || lt == "master" {
			return true
		}
	}
	return false
}
