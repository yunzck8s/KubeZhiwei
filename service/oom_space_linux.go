package service

import "syscall"

func hasDumpSpace(n int64) bool {
	var st syscall.Statfs_t
	return syscall.Statfs("/tmp", &st) == nil && uint64(st.Bavail)*uint64(st.Bsize) >= uint64(n)
}
