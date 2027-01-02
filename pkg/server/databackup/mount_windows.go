// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package databackup

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func diskFreeBytes(path string) (uint64, bool, error) {
	p := strings.TrimSpace(path)
	if p == "" {
		return 0, false, errors.New("空路径")
	}
	// 长路径（>260）统一加 \\?\ 前缀，避免 GetDiskFreeSpaceEx 在长目录上失败。
	if len(p) >= 240 && filepath.IsAbs(p) && !strings.HasPrefix(p, `\\?\`) && !strings.HasPrefix(p, `\\.\`) {
		p = `\\?\` + p
	}
	ptr, err := windows.UTF16PtrFromString(p)
	if err != nil {
		return 0, false, err
	}
	var freeToCaller, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeToCaller, &total, &totalFree); err != nil {
		return 0, false, fmt.Errorf("GetDiskFreeSpaceEx(%q): %w", path, err)
	}
	return freeToCaller, true, nil
}

func checkDirWritable(_ string) error {
	// Windows ACL 无法由 os 权限位可靠判断，交由 create/staging 阶段实际写入时报错。
	return nil
}

func deviceID(_ string) (uint64, error) {
	return 0, nil
}
