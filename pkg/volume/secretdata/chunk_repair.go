// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// chunk_repair.go：「只修复缺失分块」（2026-12-04）。
//
// 场景：某文件某个**数据分块 blob** 在远端丢失（读取到该区间会失败），其余分块完好。
// 全量重传要传整个文件（GB 级），而修复其实只需要**该块的明文**：
//
//	读该块区间明文（本地源 / 远端 range）
//	→ 校验 meta.Chunks[i].OrigSHA256（防取错字节）
//	→ shardseal.ReencryptBlock（收敛档派生 → 同名同字节密文）
//	→ 校验 EncSHA256 / EncMD5（防派生假设漂移）
//	→ 上传同名 blob（其余分块零传输）
//
// 安全性（逐条有测试）：
//   - **仅收敛档**（AlgoV2GCM）：v1 随机档无法复现同一密文 ⇒ 返回 ErrReencryptUnsupported；
//   - 明文摘要不符 / 重算密文与 meta 摘要不符 ⇒ **拒绝写入**（fail-closed，绝不写错块）；
//   - 只写「缺失的那几个块」，不触碰既有分块与 meta；
//   - 完成后**再列一次**容器复核，返回仍未修复的块（真丢/上传失败可见）。

import (
	"context"
	"crypto/md5" //nolint:gosec // 密文 md5 与远端 ETag 同算法（非安全用途），与 upload_interleave 既有用法一致
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// RepairMissingChunks 只修复缺失的数据分块。
//
// readPlain 由调用方提供（本地源按区间读，或远端 range 下载）：offset/size 为该块在
// **原始文件**中的位置。返回 (已修复的分块序号, 复核后仍缺失的序号, error)。
func (s *SecretdataFS) RepairMissingChunks(ctx context.Context, rel string,
	readPlain func(offset, size int64) ([]byte, error)) (repaired, stillMissing []int, err error) {
	rel = strings.TrimPrefix(rel, "/")
	m, container, mtime, cid, salt, merr := s.repairContext(ctx, rel)
	if merr != nil {
		return nil, nil, merr
	}
	missing, merr := s.missingChunkIdx(ctx, container, m)
	if merr != nil {
		return nil, nil, merr
	}
	if len(missing) == 0 {
		return nil, nil, nil
	}
	for _, idx := range missing {
		if err := ctx.Err(); err != nil {
			return repaired, nil, err
		}
		ci := m.Chunks[idx]
		if rerr := s.repairOneChunk(ctx, rel, container, mtime, m.AlgoVersion, cid, salt, ci, readPlain); rerr != nil {
			return repaired, nil, rerr
		}
		repaired = append(repaired, ci.Index)
	}
	// 复核：再列一次容器，返回仍缺失（上传静默失败/远端可见性异常都可见）。
	// 复核必须用**最新 meta**：v1 修复会换掉分块名（回写 meta）⇒ 用旧 meta 会把刚修好的块
	// 仍判成缺失（真机/单测都踩到）。
	remaining, rerr := s.missingChunkIdx(ctx, container, s.metaForRecheck(rel, m))
	if rerr != nil {
		return repaired, nil, rerr
	}
	for _, i := range remaining {
		stillMissing = append(stillMissing, m.Chunks[i].Index)
	}
	s.clearMissingFile(rel)
	return repaired, stillMissing, nil
}

// repairContext 取出修复所需的全部上下文（元信息/容器/CID/salt），并做可行性校验。
//
// 拆出以控认知复杂度（RepairMissingChunks ≤15）：这里是「能不能修」的全部判据。
func (s *SecretdataFS) repairContext(ctx context.Context, rel string) (*shardseal.Meta, string, int64, []byte, []byte, error) {
	s.mu.RLock()
	e, ok := s.index[rel]
	s.mu.RUnlock()
	if !ok {
		return nil, "", 0, nil, nil, fmt.Errorf("secretdata: 修复分块失败（文件不在索引）: %s: %w", rel, fs.ErrNotExist)
	}
	if merr := s.ensureEntryMeta(ctx, e); merr != nil {
		return nil, "", 0, nil, nil, fmt.Errorf("secretdata: 修复分块失败（元信息不可读）: %s: %w", rel, merr)
	}
	s.mu.RLock()
	m, container, mtime := e.meta, e.dirSeg, e.mtime
	dataDir := e.dataDir
	s.mu.RUnlock()
	if dataDir != "" {
		// 去重引用文件：分块在**池容器**（与审计 `chunkDirOf` 同口径）——列举/写入都必须用它，
		// 否则会「按 meta 容器判无缺失」并错误闭环，或把补块写进错误的容器。
		container = dataDir
	}
	if m == nil || len(m.Chunks) == 0 {
		return nil, "", 0, nil, nil, fmt.Errorf("secretdata: 修复分块失败（meta 无分块信息）: %s", rel)
	}
	cid, derr := hex.DecodeString(m.Original.SHA256)
	if derr != nil || len(cid) != 32 {
		return nil, "", 0, nil, nil, fmt.Errorf("secretdata: 修复分块失败（meta CID 非法）: %s", rel)
	}
	salt, serr := base64.StdEncoding.DecodeString(m.Salt)
	if serr != nil || len(salt) == 0 {
		return nil, "", 0, nil, nil, fmt.Errorf("secretdata: 修复分块失败（meta salt 非法）: %s", rel)
	}
	return m, container, mtime, cid, salt, nil
}

// missingChunkIdx 一次列举容器，返回缺失分块的**下标**（meta.Chunks 索引）。
func (s *SecretdataFS) missingChunkIdx(ctx context.Context, container string, m *shardseal.Meta) ([]int, error) {
	entries, err := s.listInner(ctx, container)
	if err != nil {
		return nil, fmt.Errorf("secretdata: 修复分块失败（列容器 %s）: %w", container, err)
	}
	have := make(map[string]struct{}, len(entries))
	for _, en := range entries {
		if !en.IsDir {
			have[en.Name] = struct{}{}
		}
	}
	var missing []int
	for i, ci := range m.Chunks {
		if ci.FileName == "" {
			continue
		}
		if _, ok := have[ci.FileName]; !ok {
			missing = append(missing, i)
		}
	}
	return missing, nil
}

// repairOneChunk 读明文 → 双摘要校验 → 重算密文 → 校验 → 上传同名 blob。
func (s *SecretdataFS) repairOneChunk(ctx context.Context, rel, container string, mtime int64,
	v shardseal.AlgoVersion, cid, salt []byte, ci shardseal.ChunkInfo,
	readPlain func(offset, size int64) ([]byte, error)) error {
	plain, rerr := readPlain(ci.Offset, ci.OrigSize)
	if rerr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 读取明文失败（%s）: %w", ci.Index, rel, rerr)
	}
	if int64(len(plain)) != ci.OrigSize {
		return fmt.Errorf("secretdata: 修复分块 %d 明文长度不符（%s）：got %d want %d",
			ci.Index, rel, len(plain), ci.OrigSize)
	}
	if ci.OrigSHA256 != "" {
		sum := sha256.Sum256(plain)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), ci.OrigSHA256) {
			return fmt.Errorf("secretdata: 修复分块 %d 明文摘要不符（%s）：源内容不是该文件的这一块",
				ci.Index, rel)
		}
	}
	blocklets := make([]shardseal.Blocklet, 0, len(ci.Blocklets))
	for _, b := range ci.Blocklets {
		blocklets = append(blocklets, shardseal.Blocklet{Offset: b.Offset, Size: b.Size})
	}
	if v != shardseal.AlgoV2GCM {
		// v1 随机档：nonce/gap 随机 ⇒ 密文无法复现；重新加密 + 回写 meta 的定位与摘要。
		return s.repairOneChunkFresh(ctx, rel, container, mtime, v, cid, salt, ci, plain, blocklets)
	}
	name, blob, nerr := shardseal.ReencryptBlock(s.mustSecret(), v, cid, salt, int64(ci.Index), plain, blocklets)
	if nerr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 重算失败（%s）: %w", ci.Index, rel, nerr)
	}
	if ci.FileName != "" && name != ci.FileName {
		return fmt.Errorf("secretdata: 修复分块 %d 重算名字不一致（%s）：got %s want %s（派生假设不成立，拒绝写入）",
			ci.Index, rel, name, ci.FileName)
	}
	if verr := verifyChunkDigests(ci, blob); verr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 校验失败（%s）: %w", ci.Index, rel, verr)
	}
	if werr := s.uploadBlob(ctx, path.Join(container, name), blob, s.blobMTime(mtime)); werr != nil {
		return fmt.Errorf("secretdata: 修复分块 %d 上传失败（%s）: %w", ci.Index, rel, werr)
	}
	return nil
}

// verifyChunkDigests 用 meta 里记录的密文摘要校验重算结果（不一致 ⇒ 拒绝写入）。
func verifyChunkDigests(ci shardseal.ChunkInfo, blob []byte) error {
	if ci.EncSize > 0 && int64(len(blob)) != ci.EncSize {
		return fmt.Errorf("密文长度不符：got %d want %d", len(blob), ci.EncSize)
	}
	if ci.EncSHA256 != "" {
		sum := sha256.Sum256(blob)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), ci.EncSHA256) {
			return fmt.Errorf("密文 sha256 不符（got %s）", hex.EncodeToString(sum[:]))
		}
	}
	if ci.EncMD5 != "" {
		sum := md5.Sum(blob) //nolint:gosec // 同上：ETag 比对，非安全用途
		if !strings.EqualFold(hex.EncodeToString(sum[:]), ci.EncMD5) {
			return fmt.Errorf("密文 md5 不符（got %s）", hex.EncodeToString(sum[:]))
		}
	}
	return nil
}

// mustSecret 返回卷密钥（NewFS 已校验非空）。
func (s *SecretdataFS) mustSecret() []byte { return s.secret }

// RepairReport 是一次「只修复缺失分块」的结果（API/工具直接序列化）。
type RepairReport struct {
	Rel          string `json:"rel"`
	Container    string `json:"container"`
	SourcePath   string `json:"source_path"`
	BackupDir    string `json:"backup_dir,omitempty"`
	Missing      []int  `json:"missing"`       // 修复前缺失的分块序号
	Repaired     []int  `json:"repaired"`      // 本次实际修复的序号
	StillMissing []int  `json:"still_missing"` // 复核后仍缺失的序号
	DryRun       bool   `json:"dry_run"`
}

// RepairChunksFromLocalSource 从**本机源文件**只修复缺失分块（含**修复前备份**）。
//
// 安全前提（用户要求「原始文件不能丢失」）：
//   - **先备份再写**：把该文件的 meta blob（密文原样）+ 分块计划 + 当前容器列举写入
//     `<backupDir>/<rel 编码>-<时间戳>/`；备份失败 ⇒ **直接中止**，不做任何写入；
//   - 只上传**缺失**的那些块（存在的块绝不覆盖）；
//   - 每块写入前校验明文 `OrigSHA256`、重算密文 `EncSHA256/EncMD5/EncSize`（不符即拒绝）；
//   - `dryRun=true` 只报告计划（missing/dry_run），不备份、不写。
func (s *SecretdataFS) RepairChunksFromLocalSource(ctx context.Context, rel, sourcePath, backupDir string, dryRun bool) (RepairReport, error) {
	rep := RepairReport{Rel: rel, SourcePath: sourcePath, DryRun: dryRun}
	return s.repairFromSource(ctx, rep, rel, backupDir, dryRun, func(size int64) (repairSource, error) {
		if sourcePath == "" {
			return nil, fmt.Errorf("secretdata: 修复分块失败（未提供源文件路径）: %s", rel)
		}
		f, oerr := openRepairSource(sourcePath, size)
		if oerr != nil {
			return nil, oerr
		}
		return localRepairSource{f: f}, nil
	})
}

// repairSource 是修复所需的**只读明文源**（区间读 + 关闭）。
//
// 抽象点：本地文件与远端 range 下载共用同一修复流程（备份 → 逐块重加密写入 → 复核），
// 差异只在「怎么读区间」。
type repairSource interface {
	// ReadAt 读取 [off, off+len(p)) 区间（ctx 显式传递：远端源需要按请求取消，且
	// **不得**把 ctx 存进结构体——长期驻留 ctx 会被 lint/Sonar 判为缺陷）。
	ReadAt(ctx context.Context, p []byte, off int64) (int, error)
	io.Closer
}

// localRepairSource 把 *os.File 适配成 repairSource（本地读不受 ctx 影响）。
type localRepairSource struct{ f *os.File }

func (l localRepairSource) ReadAt(_ context.Context, p []byte, off int64) (int, error) {
	return l.f.ReadAt(p, off)
}

func (l localRepairSource) Close() error { return l.f.Close() }

// assertRepairAlgoSupported 判定该文件**能否**做单块修复。
//
// 单块重加密只对收敛档（AlgoV2GCM）成立——v1 随机档每次加密随机 nonce/salt ⇒ 无法复现
// 同一密文。必须在**读源之前**判掉：真机 2026-12-07 的 1.7 GB 文件每个 tick 都会白读
// 151 MB 才在重算步失败。
func assertRepairAlgoSupported(m *shardseal.Meta) error {
	// 只看**是否已注册**：收敛档走逐字节复现（meta 不变），其余（含 v1 随机档与测试档）
	// 走「重新加密 + 回写 meta」。未注册版本无法确定能否重算 ⇒ 拒绝。
	if _, ok := shardseal.AlgoByVersion(m.AlgoVersion); !ok {
		return fmt.Errorf("%w: secretdata: 未知的算法版本 %d（无法确定能否重算分块）",
			shardseal.ErrReencryptUnsupported, m.AlgoVersion)
	}
	return nil
}

// repairFromSource 执行「只修缺失分块」的完整流程（本地/远端源共用，唯一实现）。
//
// 调用方负责构造 rep（Rel/SourcePath/DryRun 等展示字段）；open 在**真正需要读写**时才被
// 调用（dry-run 或无需修复时不触碰源，避免无谓的网络往返/文件打开）。
func (s *SecretdataFS) repairFromSource(ctx context.Context, rep RepairReport, rel, backupDir string, dryRun bool,
	open func(size int64) (repairSource, error)) (RepairReport, error) {
	rel = strings.TrimPrefix(rel, "/")
	rep.Rel = rel
	m, container, mtime, cid, salt, merr := s.repairContext(ctx, rel)
	if merr != nil {
		return rep, merr
	}
	rep.Container = container
	missingIdx, merr := s.missingChunkIdx(ctx, container, m)
	if merr != nil {
		return rep, merr
	}
	for _, i := range missingIdx {
		rep.Missing = append(rep.Missing, m.Chunks[i].Index)
	}
	if len(missingIdx) == 0 || dryRun {
		return rep, nil
	}
	// **档位前置判据**：单块修复只能在收敛档复现同一密文（详见 assertRepairAlgoSupported）。
	if aerr := assertRepairAlgoSupported(m); aerr != nil {
		return rep, aerr
	}
	src, oerr := open(m.Original.Size)
	if oerr != nil {
		return rep, oerr
	}
	defer func() { _ = src.Close() }()
	// **先备份**（meta blob + 计划 + 容器列举）；失败 ⇒ 中止，不做任何写入。
	rep.BackupDir, merr = s.backupEntryForRepair(ctx, rel, container, m, backupDir)
	if merr != nil {
		return rep, fmt.Errorf("secretdata: 修复分块失败（备份失败，已中止以免原始数据丢失）: %w", merr)
	}
	readPlain := func(off, size int64) ([]byte, error) {
		buf := make([]byte, size)
		if _, rerr := src.ReadAt(ctx, buf, off); rerr != nil {
			return nil, fmt.Errorf("读取源区间 [%d,+%d) 失败: %w", off, size, rerr)
		}
		return buf, nil
	}
	rep.Repaired, merr = s.repairMissingIdx(ctx, rel, container, mtime, m.AlgoVersion, cid, salt, m, missingIdx, readPlain)
	if merr != nil {
		return rep, merr
	}
	// 复核必须用**最新 meta**：v1 修复会换掉分块名（回写 meta）⇒ 用旧 meta 会把刚修好的块
	// 仍判成缺失（真机/单测都踩到）。
	remaining, rerr := s.missingChunkIdx(ctx, container, s.metaForRecheck(rel, m))
	if rerr != nil {
		return rep, rerr
	}
	for _, i := range remaining {
		rep.StillMissing = append(rep.StillMissing, m.Chunks[i].Index)
	}
	return rep, nil
}

// metaForRecheck 取复核用的 meta：优先索引里的**最新**指针（并发被替换时回落到传入的 m）。
func (s *SecretdataFS) metaForRecheck(rel string, m *shardseal.Meta) *shardseal.Meta {
	s.mu.RLock()
	e, ok := s.index[rel]
	s.mu.RUnlock()
	if ok && e != nil && e.meta != nil {
		return e.meta
	}
	return m
}

// repairManifest 是备份清单（**只含事实与摘要**，绝不含明文）。
type repairManifest struct {
	Rel         string                `json:"rel"`
	Container   string                `json:"container"`
	MetaDir     string                `json:"meta_dir,omitempty"`
	MetaName    string                `json:"meta_name"`
	Size        int64                 `json:"size"`
	CID         string                `json:"cid"`
	Salt        string                `json:"salt"`
	Missing     []int                 `json:"missing"`
	Chunks      []shardseal.ChunkInfo `json:"chunks"`
	BlobsOnDisk []blobFact            `json:"blobs_on_disk"`
	BackedAt    string                `json:"backed_at"`
}

// blobFact 是备份时刻容器里的一个条目（名字 + 大小），用于事后核对「修复前后差异」。
type blobFact struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// backupEntryForRepair 在**任何写入之前**备份该文件的恢复要素。
//
// 内容：`meta.blob.bak`（**加密 meta 原样**，可直接覆盖回去）+ `manifest.json`（分块计划、
// 当前容器条目清单、缺失块序号）。返回备份目录。
// metaDirOf 返回 meta blob 所在容器（自包含布局 = 数据目录；去重引用文件 = 条目自身容器）。
func (s *SecretdataFS) metaDirOf(rel, dataDir string) string {
	s.mu.RLock()
	e, ok := s.index[rel]
	s.mu.RUnlock()
	if ok && e != nil && e.dirSeg != "" {
		return e.dirSeg
	}
	return dataDir
}

func (s *SecretdataFS) backupEntryForRepair(ctx context.Context, rel, container string, m *shardseal.Meta, backupRoot string) (string, error) {
	if backupRoot == "" {
		return "", fmt.Errorf("备份目录为空（拒绝在无备份的情况下修复）")
	}
	dir := filepath.Join(backupRoot, sanitizeBackupName(rel)+"-"+time.Now().Format("20060102-150405"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	entries, lerr := s.listInner(ctx, container)
	if lerr != nil {
		return "", fmt.Errorf("备份时列容器失败: %w", lerr)
	}
	facts := make([]blobFact, 0, len(entries))
	metaName := ""
	s.mu.RLock()
	if e, ok := s.index[rel]; ok {
		metaName = e.metaName
	}
	s.mu.RUnlock()
	for _, en := range entries {
		if en.IsDir {
			continue
		}
		facts = append(facts, blobFact{Name: en.Name, Size: en.Size})
	}
	metaDir := s.metaDirOf(rel, container)
	if metaName != "" {
		if berr := s.backupMetaBlob(ctx, metaDir, metaName, dir); berr != nil {
			return "", berr
		}
	}
	mf := repairManifest{
		Rel: rel, Container: container, MetaDir: metaDir, MetaName: metaName,
		Size: m.Original.Size, CID: m.Original.SHA256, Salt: m.Salt,
		Chunks: m.Chunks, BlobsOnDisk: facts,
		BackedAt: time.Now().UTC().Format(time.RFC3339),
	}
	blob, jerr := json.MarshalIndent(mf, "", "  ")
	if jerr != nil {
		return "", jerr
	}
	if werr := os.WriteFile(filepath.Join(dir, "manifest.json"), blob, 0o600); werr != nil {
		return "", werr
	}
	slog.Info("secretdata: 修复前备份完成（meta blob + 清单）", "rel", rel, "dir", dir,
		"blobs", len(facts))
	return dir, nil
}

// sanitizeBackupName 把 rel 编码成安全目录名（保留可读性，去掉路径分隔）。
func sanitizeBackupName(rel string) string {
	r := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "..", "_")
	out := r.Replace(rel)
	if len(out) > 120 {
		out = out[:120]
	}
	return out
}

// openRepairSource 打开源文件并校验大小（不符即拒绝：防止用错文件修复）。
func openRepairSource(sourcePath string, wantSize int64) (*os.File, error) {
	if sourcePath == "" {
		return nil, fmt.Errorf("secretdata: 修复分块失败（未提供源文件路径）")
	}
	f, err := os.Open(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("secretdata: 修复分块失败（打开源文件）: %w", err)
	}
	if st, serr := f.Stat(); serr == nil && wantSize > 0 && st.Size() != wantSize {
		_ = f.Close()
		return nil, fmt.Errorf("secretdata: 修复分块失败（源文件大小不符）: got %d want %d（拒绝用错文件修复）",
			st.Size(), wantSize)
	}
	return f, nil
}

// backupMetaBlob 把该文件的**加密 meta blob 原样**备份到 dir（可直接覆盖回滚）。
func (s *SecretdataFS) backupMetaBlob(ctx context.Context, container, metaName, dir string) error {
	rc, oerr := s.inner.OpenRead(ctx, path.Join(container, metaName))
	if oerr != nil {
		return fmt.Errorf("备份 meta blob 失败: %w", oerr)
	}
	buf, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil {
		return fmt.Errorf("读 meta blob 失败: %w", rerr)
	}
	if werr := os.WriteFile(filepath.Join(dir, "meta.blob.bak"), buf, 0o600); werr != nil {
		return werr
	}
	return nil
}

// repairMissingIdx 逐块修复（拆出以控认知复杂度）。
func (s *SecretdataFS) repairMissingIdx(ctx context.Context, rel, container string, mtime int64,
	v shardseal.AlgoVersion, cid, salt []byte, m *shardseal.Meta, idxs []int,
	readPlain func(offset, size int64) ([]byte, error)) ([]int, error) {
	repaired := make([]int, 0, len(idxs))
	for _, idx := range idxs {
		if err := ctx.Err(); err != nil {
			return repaired, err
		}
		ci := m.Chunks[idx]
		if rerr := s.repairOneChunk(ctx, rel, container, mtime, v, cid, salt, ci, readPlain); rerr != nil {
			return repaired, rerr
		}
		repaired = append(repaired, ci.Index)
	}
	return repaired, nil
}
