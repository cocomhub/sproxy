// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import "os"

// canonicalArchiveModeForOS 将源平台 FileMode 归一化为跨平台归档权限位：
//   - POSIX（linux/darwin/...）保留原始 12 位权限（含 setuid/setgid/sticky）；
//   - Windows 不提供 POSIX 权限语义，统一映射为安全默认（普通文件 0644/只读 0444、
//     目录 0755/只读 0555、符号链接 0777），避免 Windows 的 0666/0777 污染 POSIX 目标。
func canonicalArchiveModeForOS(m os.FileMode, entryType, goos string) uint32 {
	if goos != "windows" {
		return entryModeFromFileMode(m)
	}
	switch entryType {
	case EntryTypeDir:
		if m.Perm()&0o200 == 0 {
			return 0o555
		}
		return 0o755
	case EntryTypeSymlink:
		return 0o777
	default:
		if m.Perm()&0o200 == 0 {
			return 0o444
		}
		return 0o644
	}
}

// normalizeLegacyWindowsMode 将旧 Windows 归档（manifest 仍记录 0666/0777/0444 等）
// 在非 Windows 目标恢复时归一化为跨平台安全默认，避免恢复出组/其他可写文件。
func normalizeLegacyWindowsModeForEntry(mode uint32, entryType string) uint32 {
	switch entryType {
	case EntryTypeDir:
		if mode&0o200 == 0 {
			return 0o555
		}
		return 0o755
	case EntryTypeSymlink:
		return 0o777
	default:
		if mode&0o200 == 0 {
			return 0o444
		}
		return 0o644
	}
}
