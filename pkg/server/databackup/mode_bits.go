// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import "os"

// entryModeFromFileMode 把 Go FileMode 编码为 manifest/tar 使用的 Unix 12 位权限
// （07777：rwx + setuid/setgid/sticky）。
func entryModeFromFileMode(m os.FileMode) uint32 {
	bits := uint32(m.Perm())
	if m&os.ModeSetuid != 0 {
		bits |= 0o4000
	}
	if m&os.ModeSetgid != 0 {
		bits |= 0o2000
	}
	if m&os.ModeSticky != 0 {
		bits |= 0o1000
	}
	return bits
}

// fileModeFromEntryMode 把 Unix 12 位权限还原为 Go FileMode（保留特殊位，
// Windows 的 os.Chmod 会忽略其不支持的特殊位）。
func fileModeFromEntryMode(mode uint32) os.FileMode {
	out := os.FileMode(mode & 0o777)
	if mode&0o4000 != 0 {
		out |= os.ModeSetuid
	}
	if mode&0o2000 != 0 {
		out |= os.ModeSetgid
	}
	if mode&0o1000 != 0 {
		out |= os.ModeSticky
	}
	return out
}

func fileModeFromTarMode(mode int64) os.FileMode {
	return fileModeFromEntryMode(uint32(mode & 0o7777))
}

// modeCompatible 比较 manifest 与归档 tar 头权限：优先比较 12 位完整权限；
// 兼容旧归档（manifest 仅记录 0777、tar 头保留特殊位）时允许低 9 位一致。
func modeCompatible(exp, act uint32) bool {
	if exp&0o7777 == act&0o7777 {
		return true
	}
	return exp&0o7000 == 0 && exp&0o777 == act&0o777
}
