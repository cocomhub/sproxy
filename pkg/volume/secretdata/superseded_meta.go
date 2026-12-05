// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// superseded_meta.go：「同 rel 多 meta」的可审计收敛（2026-12-05）。
//
// 场景：覆盖写/删除的旧 meta 若物理删除失败，重启后会与存活 meta 同 rel 碰撞。
// 加载期已按 `BaseVersion` 保留较新者（`resolveSameRelConflict`），但**落选 blob 仍留在盘上**：
//   - 占用空间；
//   - 每次重启都会重复告警（`同路径 meta 同版本重复落盘`）；
//   - 若落选者是**同版本但内容不同**（两个写者），属真冲突 ⇒ 绝不能自动删。
//
// 本文件提供**幂等、可中断续跑**的收敛：
//   - 加载期把落选 meta 记录到 `supersededMetaGroups`；
//   - `CleanupSupersededMetas` 逐条**重新校验**后再删（保留者仍在 + 落选者版本更低或内容相同），
//     单条失败只记录并继续；重复执行安全（已删的会因不存在而视为已完成）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"strings"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// supersededMetaGroup 是「同 rel 落选 meta」的一条记录。
type supersededMetaGroup struct {
	Rel       string
	Container string
	KeepName  string
	LoserName string
	KeepVer   int64
	LoserVer  int64
}

// recordSupersededMetaLocked 记录落选 meta（调用方持 s.mu）。
func (s *SecretdataFS) recordSupersededMetaLocked(rel, container string, prev *metaEntry, loserName string, loser *shardseal.Meta) {
	if prev == nil || loserName == "" || loserName == prev.metaName {
		return
	}
	s.supersededMetaGroups = append(s.supersededMetaGroups, supersededMetaGroup{
		Rel: rel, Container: container,
		KeepName: prev.metaName, LoserName: loserName,
		KeepVer: prev.baseVersion, LoserVer: loser.BaseVersion,
	})
}

// SupersededMetaReport 是收敛结果（API/工具直接序列化）。
type SupersededMetaReport struct {
	Groups  int      `json:"groups"`
	Removed int      `json:"removed"`
	Skipped int      `json:"skipped"` // 内容不同（真冲突）⇒ 需人工
	Failed  int      `json:"failed"`  // 本轮失败（可重跑续跑）
	DryRun  bool     `json:"dry_run"`
	Details []string `json:"details,omitempty"`
}

// CleanupSupersededMetas 收敛「同 rel 落选 meta」：**先复核再删**，单条失败不中止（可续跑）。
//
// 安全判据（任一不满足即跳过，绝不删）：
//  1. 保留 meta 仍在（按名 Stat）；
//  2. 落选版本**严格更低**（同版本 ⇒ 比内容：明文 SHA-256 相同才删，不同 ⇒ 真冲突跳过并告警）。
func (s *SecretdataFS) CleanupSupersededMetas(ctx context.Context, dryRun bool) (SupersededMetaReport, error) {
	rep := SupersededMetaReport{DryRun: dryRun}
	s.mu.RLock()
	groups := make([]supersededMetaGroup, len(s.supersededMetaGroups))
	copy(groups, s.supersededMetaGroups)
	s.mu.RUnlock()
	rep.Groups = len(groups)
	for _, g := range groups {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		switch s.cleanupOneSupersededMeta(ctx, g, dryRun) {
		case supersededRemoved:
			rep.Removed++
		case supersededSkippedConflict:
			rep.Skipped++
			rep.Details = append(rep.Details, "内容不同（真冲突，需人工）: "+g.Rel+" loser="+g.LoserName)
			s.reportStorageIssue(issueKindSupersededMetaConflict, g.Rel,
				"同 rel 存在**同版本但内容不同**的 meta（两个写者）：keep="+g.KeepName+" loser="+g.LoserName+
					"；禁止自动删除，需人工确认哪份为准", false)
		case supersededFailed:
			rep.Failed++
			rep.Details = append(rep.Details, "本轮失败（可重跑）: "+g.Rel+" loser="+g.LoserName)
		}
	}
	return rep, nil
}

type supersededOutcome int

const (
	supersededRemoved supersededOutcome = iota
	supersededSkippedConflict
	supersededFailed
	supersededAlreadyGone
)

// cleanupOneSupersededMeta 处理单条（复核 → 删）。
func (s *SecretdataFS) cleanupOneSupersededMeta(ctx context.Context, g supersededMetaGroup, dryRun bool) supersededOutcome {
	keepPath := path.Join(g.Container, g.KeepName)
	keepExists, kerr := s.innerStatExists(ctx, keepPath)
	if kerr != nil || !keepExists {
		slog.Warn("secretdata: 跳过落选 meta 清理（保留者在盘上不可见，避免误删唯一副本）",
			"rel", g.Rel, "keep", g.KeepName, "exists", keepExists, "error", kerr)
		return supersededFailed
	}
	loserPath := path.Join(g.Container, g.LoserName)
	loserExists, lerr := s.innerStatExists(ctx, loserPath)
	if lerr != nil {
		return supersededFailed
	}
	if !loserExists {
		return supersededAlreadyGone // 已删（幂等续跑）
	}
	if g.LoserVer >= g.KeepVer {
		// 同版本：必须内容相同才删（否则真冲突，交人工）。
		same, cerr := s.metaBlobsEqual(ctx, keepPath, loserPath)
		if cerr != nil {
			return supersededFailed
		}
		if !same {
			return supersededSkippedConflict
		}
	}
	if dryRun {
		return supersededRemoved
	}
	if derr := s.inner.Delete(ctx, loserPath); derr != nil {
		slog.Warn("secretdata: 落选 meta 删除失败（可重跑续跑）",
			"rel", g.Rel, "loser", g.LoserName, "error", derr)
		return supersededFailed
	}
	// **审计留痕**（用户要求：清理动作可追溯）。
	slog.Info("secretdata: 已清理落选 meta（收敛同 rel 多 meta）",
		"rel", g.Rel, "keep", g.KeepName, "loser", g.LoserName,
		"keep_ver", g.KeepVer, "loser_ver", g.LoserVer)
	return supersededRemoved
}

// innerStatExists 判定路径是否存在（把「后端返回 (nil,nil)」也视为不存在，保持幂等）。
func (s *SecretdataFS) innerStatExists(ctx context.Context, p string) (bool, error) {
	e, err := s.inner.Stat(ctx, p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return e != nil, nil
}

// metaBlobsEqual 比较两个 meta blob 的**明文**摘要（解密后比）。
func (s *SecretdataFS) metaBlobsEqual(ctx context.Context, a, b string) (bool, error) {
	ha, err := s.metaPlainHash(ctx, a)
	if err != nil {
		return false, err
	}
	hb, err := s.metaPlainHash(ctx, b)
	if err != nil {
		return false, err
	}
	return strings.EqualFold(ha, hb), nil
}

// metaPlainHash 读 blob → 解密 → 明文 SHA-256（hex）。
func (s *SecretdataFS) metaPlainHash(ctx context.Context, p string) (string, error) {
	rc, err := s.inner.OpenRead(ctx, p)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	blob, rerr := io.ReadAll(rc)
	if rerr != nil {
		return "", rerr
	}
	// 解密：内嵌盐 → 本卷算法派生；失败回落 standalone 全版本尝试。
	// 不直接用 `decryptBlob`：它依赖 `keyCache`（构造期初始化），本路径也要能被轻量 FS 复用。
	salt, serr := shardseal.MetaBlobSalt(blob)
	if serr != nil {
		return "", serr
	}
	plain, derr := []byte(nil), error(nil)
	if key, kerr := shardseal.DeriveKey(s.secret, salt, s.algoVer); kerr == nil {
		plain, derr = shardseal.DecryptMetaJSON(key, blob)
	}
	if derr != nil {
		plain, derr = shardseal.DecryptMetaStandalone(s.secret, blob)
	}
	if derr != nil {
		return "", derr
	}
	sum := sha256.Sum256(plain)
	return hex.EncodeToString(sum[:]), nil
}
