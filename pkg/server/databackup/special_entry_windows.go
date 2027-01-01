// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package databackup

import (
	"encoding/binary"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

const (
	fsctlGetReparsePoint    = 0x000900A8
	fileFlagBackupSemantics = 0x02000000
	fileFlagOpenReparse     = 0x00200000
	reparseTagMountPoint    = 0xA0000003
	reparseTagSymlink       = 0xA000000C
	reparseTagAppExecLink   = 0x8000001B
)

// windowsReparseTag 查询路径的 reparse tag；非 reparse point 或查询失败返回 0。
func windowsReparseTag(path string) uint32 {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0
	}
	h, err := windows.CreateFile(p, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, fileFlagBackupSemantics|fileFlagOpenReparse, 0)
	if err != nil {
		return 0
	}
	defer func() { _ = windows.CloseHandle(h) }()
	buf := make([]byte, 16*1024)
	var returned uint32
	if err := windows.DeviceIoControl(h, fsctlGetReparsePoint, nil, 0, &buf[0], uint32(len(buf)), &returned, nil); err != nil || returned < 4 {
		return 0
	}
	return binary.LittleEndian.Uint32(buf[:4])
}

func describeUnsupportedEntry(path string, _ os.FileMode) string {
	switch tag := windowsReparseTag(path); tag {
	case reparseTagMountPoint:
		return "Windows 目录联接（junction / reparse point）"
	case reparseTagSymlink:
		return "Windows 符号链接（reparse point）"
	case reparseTagAppExecLink:
		return "Windows AppExecLink（reparse point）"
	case 0:
		return "特殊文件"
	default:
		return fmt.Sprintf("Windows reparse point（tag=0x%08X）", tag)
	}
}
