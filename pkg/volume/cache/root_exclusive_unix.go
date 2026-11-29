// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package cache

import (
	"fmt"
	"os"
)

// ensureRootDir 创建（不存在时，0700）并校验缓存盘根**只允许服务账号写**。
//
// 读路径在 Linux/其他 Unix 已用 openat2/逐段 openat 消除「检查后打开」窗口；该校验是
// 纵深防御：盘根若被 group/other 可写，不可信写者可直接篡改缓存内容本身，任何文件级
// 防护都失去意义。只检查权限位（不要求 owner==euid：服务账号与文件属主由部署方保证）。
// 父目录的可写性不在此校验，部署前提见 docs/config.md。
func ensureRootDir(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if mkErr := os.MkdirAll(path, 0o700); mkErr != nil {
			return fmt.Errorf("cache: 创建盘根目录 %q: %w", path, mkErr)
		}
		if info, err = os.Stat(path); err != nil {
			return fmt.Errorf("cache: 校验盘根 %q: %w", path, err)
		}
	}
	if !info.IsDir() {
		return fmt.Errorf("cache: 盘根 %q 不是目录", path)
	}
	if perm := info.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("cache: 盘根 %q 权限 %04o 允许 group/other 写（要求仅服务账号可写，如 0700；"+
			"升级前已手工创建的目录请 chmod 0700）", path, perm)
	}
	return nil
}
