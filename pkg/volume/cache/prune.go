// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// prune.go —— 删除条目后清理**空父目录链**（唯一实现）。
//
// 为什么需要（2026-12-03 生产取证）：删除/淘汰/失效只 `Remove` 文件，从不删父目录。缓存条目
// 路径是远端路径 1:1（secretdata 的密文 blob 实测 **8–17 层**），每处理一次就留下一条空目录链
// ⇒ 长期运行目录数无界增长：inode 泄漏、`find`/`du`/备份变慢、`ReadDir` 缓存失真。
// 生产快照（冗余壳目录）：`.sproxy-staging` **33 个目录 / 0 个文件**、`.sproxy-parts` 12 个
// 空目录、`<volume>` 8 个空目录。
//
// 三条边界（缺一就会误删或失效）：
//  1. **只删空目录**：用 `Remove`（非空返回 ENOTEMPTY）而不是 `RemoveAll`——并发写入可能在
//     同一目录下刚建了新条目，`RemoveAll` 会把它连目录一起删掉（数据丢失）。
//  2. **不跨越第一段**：停在 `<命名空间>/<卷名>/` 或 `<卷名>/` 之上就不再往上——卷段与
//     命名空间根是被「卷是否存在」「保留前缀」逻辑引用的结构，删掉会让后续写入/判定踩空。
//  3. **best-effort**：任何错误（权限/并发/不支持）都只记 debug 并停止向上；缓存是加速层，
//     目录清理失败绝不能升级为业务错误，也不能阻断删除本身。
package cache

import (
	"errors"
	"io/fs"
	"log/slog"
	"path"
	"strings"
)

// pruneEmptyParents 从 rel 的**父目录**开始向上逐级删除空目录，直到「第一段目录」为止。
//
// rel 是被删除文件的 root 相对名（"/" 分隔，如 `.sproxy-parts/v/s/a/b/blob.W0.0-4194304`）。
// 保留层级：对 `.sproxy-parts/<卷>/...` 与 `.sproxy-staging/<卷>/...` 保留 `/.sproxy-*/<卷>`
// 两级；对 `<卷>/...` 保留 `/<卷>` 一级。非保留前缀（未来新增命名空间）同样只保留前两级，
// 这是「保守少删」方向——多留一层目录的代价只是少量 inode，误删结构则会影响功能。
//
// 调用时机：**每次成功删除条目文件之后**（淘汰 / 失效 / purge / 自愈 / staging 清理）。
// 幂等：目录已不存在或非空都直接停止。
func (r *cacheRoot) pruneEmptyParents(rel string) {
	if r == nil || r.h == nil {
		return
	}
	rel = strings.Trim(filepathToSlash(rel), "/")
	if rel == "" {
		return
	}
	keep := pruneKeepSegments(rel)
	for dir := path.Dir(rel); pruneMayRemove(dir, keep); dir = path.Dir(dir) {
		if !r.removeDirIfEmpty(dir) {
			return // 非空/已不存在/权限：停止向上（见 removeDirIfEmpty 的说明）
		}
	}
}

// pruneKeepSegments 返回必须**保留**的目录段数：命中保留前缀时保留 `<命名空间>/<卷名>`
// 两级，否则保留 `<卷名>` 一级。
func pruneKeepSegments(rel string) int {
	seg := strings.SplitN(rel, "/", 2)
	if len(seg) > 0 && isReservedSegment(seg[0]) {
		return 2
	}
	return 1
}

// pruneMayRemove 报告 dir 是否仍高于保留层级（可以尝试删除）。
func pruneMayRemove(dir string, keep int) bool {
	if dir == "." || dir == "/" || dir == "" {
		return false
	}
	return strings.Count(dir, "/")+1 > keep
}

// removeDirIfEmpty 尝试删除一个**空**目录；返回 true 表示已删除、可以继续向上。
//
// 用 `Remove` 而不是 `RemoveAll`：并发写入可能刚在同一目录下建了新条目，`RemoveAll` 会把它
// 连目录一起删掉（数据丢失）。非空/不存在/权限错误一律返回 false（停止向上，不外传）。
func (r *cacheRoot) removeDirIfEmpty(dir string) bool {
	if err := r.h.Remove(dir); err != nil {
		if !errors.Is(err, fs.ErrNotExist) && !isDirNotEmptyErr(err) {
			slog.Debug("缓存清空父目录失败（忽略）", "dir", r.abs(dir), "error", err)
		}
		return false
	}
	// 「删除即检查」是自动行为：每删掉一个空目录就计数，供 doctor/pool stats 展示。
	if r.pool != nil {
		r.pool.stats.emptyDirsPruned.Add(1)
	}
	return true
}

// filepathToSlash 把本地分隔符归一为 "/"（条目相对名一律以 "/" 表达）。
func filepathToSlash(p string) string {
	if strings.Contains(p, "\\") {
		return strings.ReplaceAll(p, "\\", "/")
	}
	return p
}

// isReservedSegment 报告该段是否命中内部保留前缀（`.sproxy-`，大小写不敏感）。
func isReservedSegment(seg string) bool {
	return len(seg) >= len(reservedNamePrefix) &&
		strings.EqualFold(seg[:len(reservedNamePrefix)], reservedNamePrefix)
}
