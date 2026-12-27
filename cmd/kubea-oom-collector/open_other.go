//go:build !linux

package main

import "os"

func fileID(os.FileInfo) uint64 { return 0 }

func openRegular(name string) (*os.File, error) { return os.Open(name) }
