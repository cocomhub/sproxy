// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build !unix && !windows

package cache

import "os"

// ensureRootDir 在 Windows/js 之外的极少数目标上只创建目录、不做权限校验（非生产平台）：
// 读路径本身走 Lstat→Open 的保守实现，缓存目录的信任边界由部署方保证。
func ensureRootDir(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	return os.MkdirAll(path, 0o700)
}
