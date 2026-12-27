package service

import (
	"context"
	"time"
)

// 默认超时时间配置
const (
	DefaultTimeout = 30 * time.Second // 默认超时
	ShortTimeout   = 10 * time.Second // 短超时（单个资源操作）
	LongTimeout    = 60 * time.Second // 长超时（批量操作）
	WriteTimeout   = 45 * time.Second // 写操作超时
)

// contextHelper 提供带超时的 context 创建工具
type contextHelper struct{}

// ContextHelper 全局 Context 工具单例
var ContextHelper = &contextHelper{}

// WithDefaultTimeout 创建带默认超时的 context
func (c *contextHelper) WithDefaultTimeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), DefaultTimeout)
}

// WithShortTimeout 创建带短超时的 context
func (c *contextHelper) WithShortTimeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), ShortTimeout)
}

// WithLongTimeout 创建带长超时的 context
func (c *contextHelper) WithLongTimeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), LongTimeout)
}

// WithWriteTimeout 创建带写操作超时的 context
func (c *contextHelper) WithWriteTimeout() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), WriteTimeout)
}

// WithCustomTimeout 创建带自定义超时的 context
func (c *contextHelper) WithCustomTimeout(d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), d)
}

// FromParent 从父 context 创建带超时的子 context
func (c *contextHelper) FromParent(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, d)
}
