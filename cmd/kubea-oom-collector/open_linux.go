package main

import (
	"os"
	"syscall"
)

func fileID(st os.FileInfo) uint64 { return st.Sys().(*syscall.Stat_t).Ino }

func openRegular(name string) (*os.File, error) {
	return os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}
