package service

import "sync"

var (
	streamShutdownMu sync.RWMutex
	streamShutdownCh = make(chan struct{})
)

// StreamShutdownChan 返回在服务进入停机阶段时关闭的只读通知通道，用于立即释放长连接 SSE Tail。
func StreamShutdownChan() <-chan struct{} {
	streamShutdownMu.RLock()
	ch := streamShutdownCh
	streamShutdownMu.RUnlock()
	return ch
}

// BeginStreamShutdown 关闭当前流通知通道，使活跃 SSE handler 立即退订退出而不阻断后台回合。
func BeginStreamShutdown() {
	streamShutdownMu.Lock()
	select {
	case <-streamShutdownCh:
	default:
		close(streamShutdownCh)
	}
	streamShutdownMu.Unlock()
}

// ResetStreamShutdownForTest 重置流停机通知通道（仅用于单元测试隔离）。
func ResetStreamShutdownForTest() {
	streamShutdownMu.Lock()
	streamShutdownCh = make(chan struct{})
	streamShutdownMu.Unlock()
}
