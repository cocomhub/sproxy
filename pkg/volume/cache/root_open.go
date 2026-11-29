// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// 读路径条目打开的**分平台实现**（P2-2 / 安全 TOCTOU 根治）：
//
//   - `root_open_linux.go`：openat2 + RESOLVE_BENEATH|NO_MAGICLINKS|NO_SYMLINKS
//     （内核 < 5.6 回落逐段 openat）；
//   - `root_open_unix.go`：逐段 openat(O_NOFOLLOW|O_DIRECTORY)；
//   - `root_open_container.go`：Windows / js（无 openat）⇒ Lstat+Open，TOCTOU 由
//     `openCacheRoot` 的启动期独占校验兜底。

package cache
