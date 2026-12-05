// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// snapshot_meta_rewrite_test.go 钉住「meta 重写必须使索引快照失效/重算」（2026-12-05 真机）。
//
// 真机现象：`tag add` 于 21:53 重写 meta（新 meta blob `AABQP27L…`，旧 `AAAOU2dL…` 按流程删除），
// 进程重启后从**旧快照**加载 ⇒ 索引里仍是旧 `metaName` ⇒ 读 meta 报
// `baidupcs: not found: file does not exist` ⇒ 该文件所有读/修都 500，直到全量重扫。
//
// 根因：`updateMetaExtraOnce` 更新了索引里的 `metaName`，但**没有** `invalidateIndexSnapshot()`；
// 其余写路径（`commitLocked` 等）都调用了它 ⇒ 快照保留旧 metaName。

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestUpdateMetaExtra_InvalidatesIndexSnapshot meta 重写后快照必须消失（或已重算为新 metaName）。
func TestUpdateMetaExtra_InvalidatesIndexSnapshot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	snap := root + "/idx.enc"
	fs, err := NewFS(syncpkg.NewLocalFS(root, nil), Options{
		Secret:            convTestSecret,
		Algorithm:         shardseal.AlgorithmNameConvergent,
		TempDir:           t.TempDir(),
		IndexSnapshotPath: snap,
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	payload := bytes.Repeat([]byte("snap-meta-"), 8<<10)
	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "a/b.bin", bytes.NewReader(payload), int64(len(payload)), 0); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	// 等待/触发一次快照落盘（写路径 debounce），确保「重写前存在快照」。
	fs.flushIndexSnapshotForTest()
	before, rerr := os.ReadFile(snap)
	if rerr != nil {
		t.Fatalf("夹具前提：重写前应有快照: %v", rerr)
	}
	fs.mu.RLock()
	oldMeta := fs.index["a/b.bin"].metaName
	fs.mu.RUnlock()

	if uerr := fs.UpdateMetaExtra(context.Background(), "a/b.bin", map[string]any{"k": "v"}); uerr != nil {
		t.Fatalf("UpdateMetaExtra: %v", uerr)
	}
	fs.mu.RLock()
	newMeta := fs.index["a/b.bin"].metaName
	fs.mu.RUnlock()
	if newMeta == oldMeta {
		t.Fatalf("夹具失效：meta 重写应换 metaName（old=%s）", oldMeta)
	}

	// 断言：要么快照已删（下次启动全量重建），要么已重算且**含新 metaName**。
	if _, serr := os.Stat(snap); serr != nil {
		return // 已失效删除 —— 符合要求
	}
	after, _ := os.ReadFile(snap)
	if bytes.Equal(before, after) {
		t.Fatal("meta 重写后快照**未失效也未重算** ⇒ 重启会加载旧 metaName ⇒ 读 meta 404（真机事故）")
	}
}
