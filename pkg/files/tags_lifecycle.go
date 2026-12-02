// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// tags_lifecycle.go 统一「用户标签在复制 / 移动 / 删除三类操作下的生命周期」。
//
// 为什么单独成文件：标签存 `meta/tags/<sha256(纯rel)>.json`，在**租户根**（owner 级、不按卷），
// 因此不同操作的语义**互相耦合**，必须放在一起看才不出错——
//   - copy：目标**继承**源标签（产品决策 2026-12：标签随内容一起复制）；
//   - move 同 rel（跨卷搬卷）：标签**保持**（rel 未变、owner 级不随卷走）；
//   - move 新 rel：标签**迁移**（源清、目标有）；
//   - delete 硬删：标签**清理**（`removeTags`，软删保留供恢复）。
//
// 关键陷阱（曾在此踩坑）：`MoveFile` 复用 `CopyFile` 做目标写入，而删源走 `DeleteFile`
// ⇒ 后者会 `removeTags`。若只加「copy 继承」，跨卷 move（同 rel）会在删源时把标签删掉，
// 表现为「移动后标签消失」。本文件的 snapshot/restore 就是为这一条存在的。

// snapshotTags 读取某 rel 的标签（移动/删除等**会清理标签**的操作之前抓取）。
func (s *Service) snapshotTags(owner, rel string) []string {
	tnt := s.tagsTenant(owner)
	if tnt == nil || tnt.Root() == nil {
		return nil
	}
	return loadTagsFromStore(tnt, rel)
}

// restoreTags 把标签写回某 rel（best-effort：失败只 Warn，不影响主操作）。
// store 与搜索索引经 `applyTagsToStoreAndIndex` 同步 ⇒ 与 `POST /api/tags` 同源。
func (s *Service) restoreTags(owner, rel string, tags []string) {
	if len(tags) == 0 {
		return
	}
	tnt := s.tagsTenant(owner)
	if tnt == nil || tnt.Root() == nil {
		return
	}
	if err := s.applyTagsToStoreAndIndex(owner, tnt, []string{rel}, tags); err != nil {
		s.rt.logger().Warn("写入标签失败（不影响主操作）", "rel", rel, "error", err.Error())
	}
}

// inheritTagsOnCopy 复制后把源标签带到目标（空标签 = 无操作，不产生写放大）。
func (s *Service) inheritTagsOnCopy(owner, from, to string) {
	if from == to {
		return // 同一 rel（跨卷搬卷）：标签在 owner 级，rel 未变 ⇒ 无需搬动
	}
	s.restoreTags(owner, to, s.snapshotTags(owner, from))
}
