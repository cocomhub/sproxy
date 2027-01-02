// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package databackup

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

func diskFreeBytes(path string) (uint64, bool, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, false, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), true, nil
}

func checkDirWritable(path string) error {
	if err := unix.Access(path, unix.W_OK|unix.X_OK); err != nil {
		return fmt.Errorf("目录 %q 不可写或无访问权限: %w", path, err)
	}
	return nil
}

func deviceID(path string) (uint64, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, fmt.Errorf("无法读取 %q 的设备号", path)
	}
	return uint64(st.Dev), nil
}
