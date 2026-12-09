// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdav_test

// 本文件此前放着 `memFS` / `newMemFS` / `pathBase` / `notExistError` / `doRequest`
// 一整套夹具 —— 与 `webdavcore/gateway_behavior_test.go` 里的那套**逐字相同**
// （2026-12-09 收敛）。现在唯一实现是 `pkg/gateway/webdav/webdavtest`：
//
//	fs := webdavtest.NewMemFS()
//	resp := webdavtest.DoRequest(t, handler, http.MethodPut, "/a.txt", body, headers)
//
// 注意 `webdavcore/local_test.go` 里还有一个同名的 `memFS`，那是**刻意保留的极简桩**
// （`Stat` 缺失返回 (nil,nil)、`ListDir` 恒 nil），语义与本夹具不同，不要合并。
