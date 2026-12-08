// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair_volumecopy.go：用**卷内同内容副本**补齐缺失分块（2026-12-08）。
//
// 为什么需要：修复链路此前只有三条源（本地原件 / 远端直链 / erasure parity）。真机上出现过
// 「最后 1 条缺块，本地原件已删、分享下架、无 parity」的情形，但**卷内还有另一份同 sha256 的
// 副本**（同一部片子被重复上传到不同目录），于是本可以零外部依赖修好，却只能人工换源。
//
// 判据（逐条 fail-closed）：
//   - 副本必须**目标整文件 sha256 相同**（不是同名、不是同大小：内容一致才算同源）；
//   - 副本自身**不得缺失任何分块**（副本也坏 ⇒ 不猜，直接报错）；
//   - 逐块仍走既有校验：读回的明文 `OrigSHA256` 不符即拒绝写入（绝不写错块）。
//
// 读路径复用本卷 `OpenRangeRead`（blocklet 级定位 + 最小下载 + 解密），因此**不新增**任何
// 下载/解密实现，也不违反「用户内容必须经卷层读写」的约束。

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"strings"
)

// RepairChunksFromVolumeCopy 用卷内同内容副本作为只读明文源，只修缺失分块。
//
// 与 `RepairChunksFromLocalSource` 的区别仅在「源从哪读」：这里是卷内另一条 rel，
// 整条流程（备份 → 逐块重加密 → 写回 → 复核）完全复用 `repairFromSource`。
func (s *SecretdataFS) RepairChunksFromVolumeCopy(ctx context.Context, rel, backupDir string, dryRun bool) (RepairReport, error) {
	rel = strings.TrimPrefix(rel, "/")
	var picked string
	rep, err := s.repairFromSource(ctx, RepairReport{Rel: rel, DryRun: dryRun}, rel, backupDir, dryRun,
		func(int64) (repairSource, error) {
			cand, perr := s.pickVolumeCopy(ctx, rel)
			if perr != nil {
				return nil, perr
			}
			picked = cand
			return volumeCopyRepairSource{s: s, rel: cand}, nil
		})
	if picked != "" {
		// 展示字段（dry-run 也要能看到"用哪份副本"）——open 回调里的写入拿不到返回值，
		// 因此在拿到最终报告后回填。
		rep.SourcePath = "volume:" + picked
	}
	return rep, err
}

// volumeCopyRepairSource 把卷内另一条 rel 的**明文区间读**适配成 repairSource。
type volumeCopyRepairSource struct {
	s   *SecretdataFS
	rel string
}

func (v volumeCopyRepairSource) ReadAt(ctx context.Context, p []byte, off int64) (int, error) {
	rc, err := v.s.OpenRangeRead(ctx, v.rel, off, int64(len(p)))
	if err != nil {
		return 0, err
	}
	defer func() { _ = rc.Close() }()
	return io.ReadFull(rc, p)
}

// Close 无状态（每次 ReadAt 自开自关读流），满足 repairSource 契约。
func (v volumeCopyRepairSource) Close() error { return nil }

// pickVolumeCopy 在索引里找**同整文件 sha256 且自身无缺失**的另一条 rel。
//
// 顺序：先按名字相同优先（`kcf9.com@X.mp4` 与 `X.mp4` 这类镜像命名），再按 rel 字典序，
// 保证同一卷多次修复选到**同一份**副本（可复现，便于人工复核）。
func (s *SecretdataFS) pickVolumeCopy(ctx context.Context, rel string) (string, error) {
	want, err := s.fileWholeSHA256(ctx, rel)
	if err != nil {
		return "", err
	}
	s.mu.RLock()
	cands := make([]string, 0, 4)
	for k, e := range s.index {
		if k == rel || e == nil || e.meta == nil && e.origSHA256 == "" || e.hotOrigSHA256() != want {
			continue
		}
		// 目录条目没有 meta/blob（只看文件）；`dirSeg == ""` 即目录。
		if e.dirSeg == "" {
			continue
		}
		cands = append(cands, k)
	}
	s.mu.RUnlock()
	if len(cands) == 0 {
		return "", fmt.Errorf("secretdata: 卷内没有同内容副本（sha256=%s…），无法用它修缺失分块: %w",
			want[:min(12, len(want))], ErrNoVolumeCopy)
	}
	sortCandidatesByName(cands, rel)
	var skipped []string
	for _, c := range cands {
		ok, cerr := s.volumeCopyUsable(ctx, c)
		if cerr != nil {
			skipped = append(skipped, c+": "+cerr.Error())
			continue
		}
		if ok {
			return c, nil
		}
		skipped = append(skipped, c+": 副本自身也有缺失分块")
	}
	return "", fmt.Errorf("secretdata: 卷内有 %d 份同内容副本但都不可用（%s）: %w",
		len(cands), strings.Join(skipped, "；"), ErrNoVolumeCopy)
}

// ErrNoVolumeCopy 表示「卷内没有可用作修复源的同内容副本」。
//
// 语义是**不适用**（不是失败）：换一次重试也不会长出新副本 ⇒ 调用方应转人工/换源。
var ErrNoVolumeCopy = fmt.Errorf("secretdata: 卷内无可用的同内容副本")

// fileWholeSHA256 取整文件明文 sha256（热字段优先，不加载冷结构 meta）。
func (s *SecretdataFS) fileWholeSHA256(ctx context.Context, rel string) (string, error) {
	s.mu.RLock()
	e, ok := s.index[rel]
	s.mu.RUnlock()
	if !ok {
		return "", fmt.Errorf("secretdata: 修复分块失败（文件不在索引）: %s: %w", rel, fs.ErrNotExist)
	}
	if ck := e.hotOrigSHA256(); ck != "" {
		return ck, nil
	}
	if merr := s.ensureEntryMeta(ctx, e); merr != nil {
		return "", fmt.Errorf("secretdata: 修复分块失败（元信息不可读）: %s: %w", rel, merr)
	}
	s.mu.RLock()
	ck := e.hotOrigSHA256()
	s.mu.RUnlock()
	if ck == "" {
		return "", fmt.Errorf("secretdata: 修复分块失败（meta 无整文件摘要）: %s", rel)
	}
	return ck, nil
}

// volumeCopyUsable 判定候选副本能否作为源：它自己**一个分块都不能缺**。
func (s *SecretdataFS) volumeCopyUsable(ctx context.Context, rel string) (bool, error) {
	m, container, _, _, _, cerr := s.repairContext(ctx, rel)
	if cerr != nil {
		return false, cerr
	}
	missing, merr := s.missingChunkIdx(ctx, container, m)
	if merr != nil {
		return false, merr
	}
	return len(missing) == 0, nil
}

// sortCandidatesByName 让「同 basename」的候选排在前面，其余按字典序（选择可复现）。
func sortCandidatesByName(cands []string, wantRel string) {
	base := wantRel
	if i := strings.LastIndex(wantRel, "/"); i >= 0 {
		base = wantRel[i+1:]
	}
	for i := 1; i < len(cands); i++ {
		for j := i; j > 0; j-- {
			if lessCandidate(cands[j], cands[j-1], base) {
				cands[j], cands[j-1] = cands[j-1], cands[j]
				continue
			}
			break
		}
	}
}

// lessCandidate 排序判据：basename 与目标相同者优先，其次 rel 更短者优先，最后字典序。
func lessCandidate(a, b, base string) bool {
	ab, bb := baseOfRel(a), baseOfRel(b)
	if (ab == base) != (bb == base) {
		return ab == base
	}
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

func baseOfRel(rel string) string {
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		return rel[i+1:]
	}
	return rel
}
