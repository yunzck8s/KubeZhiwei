//go:build !linux

package service

// The Kubernetes deployment is Linux. Other builds still enforce the configured limit.
func hasDumpSpace(int64) bool { return true }
