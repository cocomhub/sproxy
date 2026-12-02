// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import "context"

// MD5Lister 是 ListDir 的**带摘要列举**可选能力：一次底层调用（如 `ls -l`）同时给出
// 名字、近似 size、mtime 与 **md5 + 摘要是否可靠**。
//
// 与既有能力的差异（2026-12-02 实测数据支撑）：
//   - `ListDir`：精确 size，但 baidupcs 需**逐文件 `meta`**（50/批）⇒ 234 文件目录实测 **41.8s**；
//   - `ListDirNames`：只给名字 + 是否目录，**无 md5**；
//   - `ListDirWithMD5`：一次 `ls -l` ⇒ 同目录实测 **0.44s**（快约 95 倍），且**带 md5 与可靠性**。
//
// 消费方契约：
//   - `Entry.Size` 是**近似值**（底层人类可读串，带舍入误差）⇒ 需要**字节精确 size** 时走 `ListDir`；
//   - `Entry.Checksum` 可能是 md5（非 sha256），`Entry.MD5Unreliable` 表示该摘要不可信
//     （百度对分片上传对象标「(可能不正确)」）⇒ 消费方**不得**把不可靠摘要当权威值使用。
type MD5Lister interface {
	// ListDirWithMD5 列目录单层条目，并尽量填充 md5 与可靠性标志。
	ListDirWithMD5(ctx context.Context, relPath string) ([]Entry, error) // NOSONAR: S8196 — 能力接口，设计保留
}

// AssertMD5Lister 查询文件系统是否提供带摘要的列举能力
// （未实现 ⇒ ok=false，调用方回落 ListDir 或 NameLister）。
func AssertMD5Lister(fsys FS) (MD5Lister, bool) {
	ml, ok := fsys.(MD5Lister)
	return ml, ok
}
