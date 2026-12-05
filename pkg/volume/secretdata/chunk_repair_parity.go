// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_parity.go：从 **erasure parity** 复原缺失分块并写回（2026-12-05）。
//
// 价值：这是唯一**不需要外部源**的自愈路径——只要卷启用了 `erasure`（k-of-k+1 XOR），
// 任一数据分块丢失都可由 parity ^ 其余分块恢复明文，再按原派生链（CID/salt/块序号）
// 重算出**同名同字节**密文写回。修复流程与本地源/远端源**完全一致**（`repairFromSource`：
// 先备份 → 逐块重算 → 写回 → 复核），差别只是「明文从哪来」。
//
// 安全（与读路径同一判据）：恢复出的明文必须通过 `ci.OrigSHA256` 校验（`verifyRecoveredChunk`
// 内做）——XOR 只能恢复**一块**，多块缺失时 RecoverFromParity 会返回**垃圾**而不报错，
// 所以校验是 fail-closed 的关键；parity 自身缺失/不可解密 ⇒ 明确报错，绝不猜。

import (
	"context"
	"fmt"
	"io"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// ErrParityRepairUnavailable 表示无法用 parity 修复（未启用 erasure / 文件无 parity 记录）。
var ErrParityRepairUnavailable = fmt.Errorf("secretdata: 该卷/文件未启用 erasure parity（无法从 parity 复原）")

// RepairChunksFromParity 从 parity 复原缺失分块（先备份；dryRun 只报计划）。
func (s *SecretdataFS) RepairChunksFromParity(ctx context.Context, rel, backupDir string, dryRun bool) (RepairReport, error) {
	rep := RepairReport{Rel: rel, SourcePath: "parity", DryRun: dryRun}
	if !s.opts.Erasure {
		return rep, ErrParityRepairUnavailable
	}
	return s.repairFromSource(ctx, rep, rel, backupDir, dryRun, func(int64) (repairSource, error) {
		e, m, err := s.entryForParityRepair(ctx, rel)
		if err != nil {
			return nil, err
		}
		if m.Parity == nil || m.Parity.FileName == "" {
			return nil, ErrParityRepairUnavailable
		}
		return &parityRepairSource{fs: s, e: e, m: m, cache: map[int][]byte{}}, nil
	})
}

// entryForParityRepair 取「已加载 meta 的条目」+ meta（复用 repairContext 的校验）。
func (s *SecretdataFS) entryForParityRepair(ctx context.Context, rel string) (*metaEntry, *shardseal.Meta, error) {
	m, _, _, _, _, merr := s.repairContext(ctx, rel) // 复用「能不能修」的全部判据
	if merr != nil {
		return nil, nil, merr
	}
	s.mu.RLock()
	e := s.index[rel]
	s.mu.RUnlock()
	if e == nil {
		return nil, nil, fmt.Errorf("secretdata: 文件不在索引: %s", rel)
	}
	return e, m, nil
}

// parityRepairSource 用 parity 复原任意区间（按分块缓存，避免同块重复 XOR）。
type parityRepairSource struct {
	fs    *SecretdataFS
	e     *metaEntry
	m     *shardseal.Meta
	cache map[int][]byte
}

// Close 无资源需要释放（parity 读取即时完成）。
func (p *parityRepairSource) Close() error { return nil }

// ReadAt 读取 [off, off+len(out)) 区间（区间必须落在单个分块内：修复只按块读）。
func (p *parityRepairSource) ReadAt(ctx context.Context, out []byte, off int64) (int, error) {
	ci, ok := chunkContaining(p.m.Chunks, off, int64(len(out)))
	if !ok {
		return 0, fmt.Errorf("secretdata: parity 复原区间 [%d,+%d) 不落在任何分块内", off, len(out))
	}
	plain, hit := p.cache[ci.Index]
	if !hit {
		var err error
		plain, err = p.fs.recoverMissingPlaintext(ctx, p.e, ci)
		if err != nil {
			return 0, err
		}
		p.cache[ci.Index] = plain
	}
	start := off - ci.Offset
	if start < 0 || start+int64(len(out)) > int64(len(plain)) {
		return 0, fmt.Errorf("secretdata: parity 复原区间越界（chunk=%s off=%d len=%d）", ci.FileName, off, len(out))
	}
	n := copy(out, plain[start:])
	if n != len(out) {
		return n, io.ErrUnexpectedEOF
	}
	return n, nil
}

// chunkContaining 返回覆盖 [off, off+size) 的分块（修复保证区间不跨块）。
func chunkContaining(chunks []shardseal.ChunkInfo, off, size int64) (shardseal.ChunkInfo, bool) {
	for _, ci := range chunks {
		if off >= ci.Offset && off+size <= ci.Offset+ci.OrigSize {
			return ci, true
		}
	}
	return shardseal.ChunkInfo{}, false
}
