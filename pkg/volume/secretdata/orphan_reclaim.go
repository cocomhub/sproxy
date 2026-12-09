// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// orphan_reclaim.go：**孤儿块回收**（2026-12-09）。
//
// 场景：`volume orphans` 能列出「无任何 meta 引用」的分块，但只能看不能删 —— 删需要 `GC()`
// （周期工具，默认关闭：`gc_interval=0`）。真机实测：回收 4 个冗余 meta 后留下 28 个孤儿块
// （≈2.8 GB），没有任何入口能清掉。
//
// 安全判据完全复用 `OrphanChunks`（它已 fail-closed：引用集合不可信就报错、不给清单）：
//   - 引用集合 = 索引 + **逐容器重读全部 file meta**（不是只看索引，防漏读误删）；
//   - 池引用（dedup）单独保护；
//   - 孤儿占比超阈值 ⇒ 判引用集合不完整 ⇒ 拒绝出清单（更拒绝删）。
//
// 删除前把清单落盘（`<backupDir>/orphan-chunks-<时间戳>.json`）作为审计记录——
// 孤儿块**内容本身无法备份**（正是没人引用的数据），因此清单是唯一的可追溯物。

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// OrphanReclaimReport 是孤儿块回收结果（API 直接序列化）。
type OrphanReclaimReport struct {
	DryRun bool `json:"dry_run"`
	// Candidates 是清单里的孤儿块数。
	Candidates int `json:"candidates"`
	// Reclaimed 是实际删除的块数（dry-run 恒 0）。
	Reclaimed int `json:"reclaimed"`
	// Items 是逐块位置（`容器/名字`，最多 200 条）。
	Items []string `json:"items,omitempty"`
	// Skipped 是删除失败的块（含原因）。
	Skipped []string `json:"skipped,omitempty"`
	// Manifest 是删除前落盘的清单路径（写模式）。
	Manifest string `json:"manifest,omitempty"`
	// BackupDir 是清单落点（写模式必填）。
	BackupDir string `json:"backup_dir,omitempty"`
}

// orphanReclaimItemCap 限制报告里列出的条目数（真机孤儿可能成百上千）。
const orphanReclaimItemCap = 200

// ErrNoOrphanManifestDir 表示写模式缺少清单目录（拒绝无记录删除）。
var ErrNoOrphanManifestDir = fmt.Errorf("secretdata: 备份目录为空（拒绝在无清单记录的情况下删除孤儿块）")

// ReclaimOrphanChunks 回收「无任何 meta 引用」的分块。
//
// dryRun=true 只出清单（不写文件）；写模式必须给 backupDir，且**先落盘清单再删**（清单写失败 ⇒ 不删）。
func (s *SecretdataFS) ReclaimOrphanChunks(ctx context.Context, backupDir string, dryRun bool) (OrphanReclaimReport, error) {
	// 清单来自既有只读审计（含 fail-closed 校验与顺序稳定化）——不重复实现扫描。
	rep, err := s.OrphanChunks(ctx)
	if err != nil {
		return OrphanReclaimReport{}, err
	}
	out := OrphanReclaimReport{DryRun: dryRun, Candidates: len(rep.Chunks), BackupDir: backupDir}
	for i, b := range rep.Chunks {
		if i >= orphanReclaimItemCap {
			break
		}
		out.Items = append(out.Items, b.Container+"/"+b.Name)
	}
	if dryRun || len(rep.Chunks) == 0 {
		return out, nil
	}
	if backupDir == "" {
		return out, ErrNoOrphanManifestDir
	}
	manifest, werr := writeOrphanManifest(backupDir, s.opts.VolumeName, rep.Chunks)
	if werr != nil {
		return out, fmt.Errorf("写孤儿清单失败（不删）: %w", werr)
	}
	out.Manifest = manifest
	kills := make([]gcKill, 0, len(rep.Chunks))
	for _, b := range rep.Chunks {
		kills = append(kills, gcKill{container: b.Container, name: b.Name})
	}
	deleted, ok := s.deleteKillsLocked(ctx, kills)
	out.Reclaimed = deleted
	if !ok {
		out.Skipped = append(out.Skipped, "部分块删除失败（详见服务端日志）；可重跑本命令（幂等）")
	}
	slog.Info("secretdata: 孤儿块回收完成",
		"candidates", out.Candidates, "reclaimed", deleted, "manifest", manifest)
	return out, nil
}

// orphanManifest 是落盘的孤儿清单（删除前唯一可追溯物）。
type orphanManifest struct {
	Volume    string               `json:"volume"`
	CreatedAt string               `json:"created_at"`
	Count     int                  `json:"count"`
	Chunks    []syncpkg.OrphanBlob `json:"chunks"`
}

// writeOrphanManifest 把清单落盘（容器/名字/owner + 时间），返回路径。
func writeOrphanManifest(backupDir, volumeName string, chunks []syncpkg.OrphanBlob) (string, error) {
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return "", err
	}
	mf := orphanManifest{
		Volume:    volumeName,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Count:     len(chunks),
		Chunks:    chunks,
	}
	blob, jerr := json.MarshalIndent(mf, "", "  ")
	if jerr != nil {
		return "", jerr
	}
	p := filepath.Join(backupDir, "orphan-chunks-"+time.Now().Format("20060102-150405")+".json")
	if werr := os.WriteFile(p, blob, 0o600); werr != nil {
		return "", werr
	}
	return p, nil
}
