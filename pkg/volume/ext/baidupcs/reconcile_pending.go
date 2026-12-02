// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

// reconcile_pending.go —— ④「副本保留」：`block_list` 一致但远端 md5 未权威时，
// **保留上传用的本地副本**（重传源），等待「连续上传 2 次 + 复查」把 md5 收敛。
//
// 为什么需要（设计依据 `docs/designs/2026-11-13-blocklist-reconcile-and-deferred-delete.md` §3.3/§7.8）：
//   - `Put` 原先 `defer os.RemoveAll(临时目录)` **无条件删除**副本；重试任务将**无源可传**
//     （只会一路退避到 `needs_human`）⇒ 必须在判定「待复查」时保留。
//   - 保留必须**有落点且可被再次找到**：副本从 `stage-*`（短命临时目录）**移动**到
//     `<TempDir>/sproxy-reconcile-pending/<rand>/`，并写下 `pending.json`（含卷内 key），
//     以便 ① 重试任务定位 ② **启动兜底扫描**补登记（不依赖 issues 持久化是否成功）。
//   - 该目录**不在** `pkg/tempclean` 的已知前缀内（它只清 `sproxy-secretdata*`/`sproxy-client*`/
//     `multipart-*`），故不会被按龄误清 ⇒ 天然获得保护期；由重试任务在收敛/转人工后清理。
import (
	"context"
	"crypto/md5" //nolint:gosec // 与百度 block_list 比对（协议哈希），非安全用途
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// ErrPendingQuotaExceeded 是「待复查副本配额不足」的**哨兵错误**（方案 A）：
// 表示**未保留副本**（副本已删）⇒ 由上报方写明"需人工/稍后重试"，且**不影响**上传成功语义。
var ErrPendingQuotaExceeded = errors.New("待复查副本配额不足")

// reconcilePendingDirName 是保留副本的固定父目录名（位于 StorageConfig.TempDir 下）。
const reconcilePendingDirName = "sproxy-reconcile-pending"

// reconcilePendingMetaFile 是每个保留副本旁的元数据文件名（记录卷内 key）。
const reconcilePendingMetaFile = "pending.json"

// StagingQuotaSettable 是**可选能力**：装配层在 `Handlers` 就绪后（此时才能拿到
// per-owner staging tracker）把**「待复查副本」专用配额作用域**注入本后端。
//
// 为什么必须"事后注入"而不是构造参数（实测约束）：`h.StagingQuotaTrackerFor` 只在
// `RegisterRoutes` 之后可用，而 `baidupcs.Storage` 在**卷装配期**构造 ⇒ 构造时拿不到。
// 又：tracker 是**按 owner** 的，而 Storage 是**按卷**的（不感知 owner）⇒ 方案 A 用
// **卷级专用作用域**（装配层以保留名 owner 构造，见 cmd/sproxy），与"用户上传在途"分账。
type StagingQuotaSettable interface {
	SetStagingQuota(t syncpkg.StagingQuotaTracker)
}

// SetStagingQuota 注入「待复查副本」配额记账器（nil ⇒ 不记账，仅告警）。
// 幂等：装配层只调用一次；不做并发保护（启动期单线程注入，之后只读）。
func (s *Storage) SetStagingQuota(t syncpkg.StagingQuotaTracker) { s.pendingQuota = t }

var _ StagingQuotaSettable = (*Storage)(nil)

// AssertStagingQuotaSettable 断言对象是否可注入「待复查副本」配额记账器。
func AssertStagingQuotaSettable(v any) (StagingQuotaSettable, bool) {
	sq, ok := v.(StagingQuotaSettable)
	return sq, ok
}

// sampleReadback 是**抽样读回**（P0-1 缓解）：用**既有** `Storage.GetRange`
// （`syncfs_range.go`，即 `pkg/sync.RangeReader` 在 baidupcs 的唯一实现）读回第 0 块，
// 与本地分块 md5 比对——防止"远端 `block_list` 报一致、实际内容却损坏"的**假一致**。
//
// **不新增任何区间读实现**（用户明示 2026-11-13：确认已有随机读机制、避免多套实现）：
// 直接调 `GetRange`；测试可经 `sampleReader`（结构体字段）注入替身。
//
// 采样策略：**仅在"内容一致但 md5 未权威"时采样**（这正是我们唯一无法用 md5 自证的情形）
// ⇒ **快路径（md5 已权威）零成本**；该情形本身罕见（见设计文档 §7.9）。
//
// 返回 (ok, decidable)：decidable=false 表示**取不到样本**（无直链/区间错）⇒ 调用方维持原判定，
// **不得**据此判失败。
func (s *Storage) sampleReadback(ctx context.Context, key string, st *stagedUpload) (ok, decidable bool) {
	if st == nil || len(st.blockMD5s) == 0 {
		return false, false
	}
	want := st.blockMD5s[0]
	size := int64(uploadBlockSize)
	if st.size > 0 && st.size < size {
		size = st.size
	}
	if size <= 0 {
		return false, false
	}
	open := s.sampleReader
	if open == nil {
		// **防御**：抽样是"额外防线"，绝不能让上传崩溃。走默认 `GetRange` 时，未完整装配
		// （无 adapter / 无直链缓存）会失败甚至 panic（实测 nil dlinkCache）⇒ 判"不可判定"。
		if s.adapter == nil || s.dlinkCache == nil {
			return false, false
		}
		open = s.GetRange
	}
	rc, err := open(ctx, key, 0, size)
	if err != nil {
		s.log.Debug("抽样读回：取区间失败（按不可判定处理）", "key", key, "error", err)
		return false, false
	}
	defer rc.Close()
	data, rerr := io.ReadAll(io.LimitReader(rc, size))
	if rerr != nil || int64(len(data)) == 0 {
		s.log.Debug("抽样读回：读取失败或空（按不可判定处理）", "key", key, "error", rerr)
		return false, false
	}
	if !blockMD5Matches(data, want) {
		s.log.Warn("抽样读回**不一致**（远端 block_list 一致但内容不符）⇒ 重传",
			"key", key, "got_len", len(data))
		return false, true
	}
	s.log.Debug("抽样读回一致（远端内容与本地分块 md5 相符）", "key", key, "bytes", len(data))
	return true, true
}

// blockMD5Matches 判断数据块的 md5 是否等于期望值（大小写不敏感）。
func blockMD5Matches(data []byte, wantMD5 string) bool {
	if wantMD5 == "" {
		return false
	}
	h := md5.New() //nolint:gosec // 与百度 block_list 比对，非安全用途
	_, _ = h.Write(data)
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), wantMD5)
}

// ReconcileReporter 是**窄接口**：上报「内容已在云端但 md5 未收敛」的待复查项。
//
// 由装配层实现并注入（可闭包卷名，故本接口只需 rel 与本地副本路径）——
// `baidupcs` **不反向依赖** `pkg/server`（R6/R7 分层要求）。
type ReconcileReporter interface {
	// ReportBlobMD5Pending 上报一个待复查项：rel=卷内相对路径，localCopy=保留的本地副本路径。
	ReportBlobMD5Pending(rel, localCopy string)
}

// PendingReconcile 是一个待复查项（供装配层启动扫描补登记）。
type PendingReconcile struct {
	// Key 是卷内相对路径（`Storage` 的 key 口径，即 rel）。
	Key string
	// LocalCopy 是保留的本地副本的绝对路径（重传源）。
	LocalCopy string
}

// pendingRoot 返回保留副本的父目录（`<TempDir>/sproxy-reconcile-pending`）。
func (s *Storage) pendingRoot() string {
	return filepath.Join(s.temp, reconcilePendingDirName)
}

// finishStaged 收尾一次 staged 上传：
//   - 默认（未置位 retainForReconcile）⇒ 删除临时目录（既有行为，零回归）；
//   - 置位（「内容一致但 md5 未权威」）⇒ **移动副本到 pending 目录** + 上报事项；
//     移动失败时**保留原目录**并如实上报（宁可不删，也不丢重传源）。
func (s *Storage) finishStaged(key string, st *stagedUpload) {
	if st == nil || st.tmpPath == "" {
		return
	}
	stageDir := filepath.Dir(st.tmpPath)
	if !st.retainForReconcile {
		_ = os.RemoveAll(stageDir)
		return
	}
	localCopy, err := s.moveToPending(key, st.tmpPath)
	switch {
	case errors.Is(err, ErrPendingQuotaExceeded):
		// ★ 配额不足但**副本已保留**（moveToPending 不再删）：仍上报事项（localCopy 有效），
		//   仅配额账本未记 ⇒ 打 Warn 请运维扩配额/清理已收敛项。**绝不**因配额而丢重传源。
		s.log.Warn("待复查副本配额不足（副本已保留、未记账）——运维需扩配额或处理积压",
			"key", key, "local_copy", localCopy, "error", err)
	case err != nil:
		// 其它移动失败：**不删**（保重传源），按原路径上报；重试任务读不到会转 needs_human。
		s.log.Warn("保留待复查副本时移动失败（保持原目录不删，仍上报）",
			"key", key, "stage_dir", stageDir, "error", err)
		localCopy = st.tmpPath
	default:
		s.log.Info("已保留本地副本待 md5 复查（内容已确认在云端）",
			"key", key, "local_copy", localCopy)
	}
	if s.reconcile == nil {
		s.log.Warn("未注入 ReconcileReporter ⇒ 无法登记待复查项（副本保留但不会被自动重试）", "key", key)
		return
	}
	s.reconcile.ReportBlobMD5Pending(key, localCopy)
}

// writeFileSynced 写入文件并 **fsync 文件 + 父目录**（2026-12-01 用户要求「绝对不丢」）。
//
// 为什么必须：`pending.json` 记着副本对应的卷内 key——它是「副本 ⇒ 可重传目标」的唯一线索。
// 旧实现用 `os.WriteFile`（无 fsync）⇒ 断电/崩溃后可能留下**空/半截** json ⇒
// `PendingReconcile` 读不到 key ⇒ 副本变**孤儿**（永不处理、永不清理）。
// 目录 fsync 保证 rename/create 本身已落盘（Windows 上目录 Sync 会失败 ⇒ 容错忽略）。
func writeFileSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, werr := f.Write(data); werr != nil {
		_ = f.Close()
		return werr
	}
	if serr := f.Sync(); serr != nil {
		_ = f.Close()
		return serr
	}
	if cerr := f.Close(); cerr != nil {
		return cerr
	}
	if d, derr := os.Open(filepath.Dir(path)); derr == nil {
		_ = d.Sync() // 目录 fsync（Unix 有效；Windows 返回错误 ⇒ 忽略）
		_ = d.Close()
	}
	return nil
}

// warnIfPendingInVolatileTemp 在「待复查副本落在系统临时目录」时告警（2026-12-01 用户要求
// 「未处理的内容绝对不能过期或删除」）。
//
// 为什么：`pendingRoot()` = `<StorageConfig.TempDir>/sproxy-reconcile-pending`，
// 而 `TempDir` 为空时退化为 `os.TempDir()`（Linux `/tmp`、容器内常为 tmpfs）——
// **重启/系统清理**会把未处理的副本连同 pending.json 一起清掉 ⇒ 事项无源可传（静默丢失）。
// 这里**不自动改路径**（避免破坏既有部署），只显式 Warn 提示运维把 TempDir 配到持久盘。
func (s *Storage) warnIfPendingInVolatileTemp() {
	root := filepath.Clean(s.temp)
	if root == "" {
		return
	}
	if filepath.Clean(root) != filepath.Clean(os.TempDir()) {
		return
	}
	s.log.Warn("待复查副本位于系统临时目录（重启可能丢失未处理内容）——建议把卷 TempDir 配到持久盘",
		"pending_root", s.pendingRoot(), "os_temp", os.TempDir())
}

// moveToPending 把 staged 文件移动到 `<TempDir>/sproxy-reconcile-pending/<rand>/`，
// 并在同目录写入 `pending.json`（记录 key）。返回副本新路径。
func (s *Storage) moveToPending(key, tmpPath string) (string, error) {
	if err := os.MkdirAll(s.pendingRoot(), 0o700); err != nil {
		return "", fmt.Errorf("建 pending 根目录: %w", err)
	}
	dst, err := os.MkdirTemp(s.pendingRoot(), "p-")
	if err != nil {
		return "", fmt.Errorf("建 pending 子目录: %w", err)
	}
	target := filepath.Join(dst, filepath.Base(tmpPath))
	if mvErr := os.Rename(tmpPath, target); mvErr != nil {
		_ = os.RemoveAll(dst)
		return "", fmt.Errorf("移动副本: %w", mvErr)
	}
	// **配额记账（方案 A）**：保留期为副本预留额度（按字节）。
	// ★ 配额不足时**绝不删除副本**（2026-12-01 用户要求「未处理的内容绝对不能过期或删除」）：
	//   旧实现 `_ = os.RemoveAll(dst)` 直接删 ⇒ **重传源永久丢失**，事项只能转人工却无源可传。
	//   现在：保留副本 + 写好 pending.json（可被 PendingReconcile 兼底扫描发现）⇒ 事项可继续重试/人工介入；
	//   配额账本不记账（如实返回 ErrPendingQuotaExceeded 让调用方告警，由运维扩配额/清理已收敛项）。
	if s.pendingQuota != nil {
		sz := sizeOf(target)
		if rerr := s.pendingQuota.ReserveUsage(context.Background(), sz); rerr != nil {
			meta, _ := json.Marshal(pendingRecord{Key: key, Size: sz})
			if werr := writeFileSynced(filepath.Join(dst, reconcilePendingMetaFile), meta); werr != nil {
				return target, fmt.Errorf("%w（%d 字节）: %v；写 pending.json 失败: %w", ErrPendingQuotaExceeded, sz, rerr, werr)
			}
			return target, fmt.Errorf("%w（%d 字节）: %v", ErrPendingQuotaExceeded, sz, rerr)
		}
	}
	meta, _ := json.Marshal(pendingRecord{Key: key, Size: sizeOf(target)})
	if werr := writeFileSynced(filepath.Join(dst, reconcilePendingMetaFile), meta); werr != nil {
		// 元数据写失败 ⇒ 副本仍在但无法被扫描复原 key；保留文件并如实报错。
		return target, fmt.Errorf("写 pending.json: %w", werr)
	}
	// 清理原临时目录（其中只剩已被移走文件的外壳）。
	_ = os.RemoveAll(filepath.Dir(tmpPath))
	return target, nil
}

// PendingReconcile 列举当前保留的待复查副本（**启动兜底扫描**用：把因进程重启而
// 未登记/登记丢失的孤儿副本重新纳入处理，不依赖 issues 持久化是否成功）。
func (s *Storage) PendingReconcile() []PendingReconcile {
	s.warnIfPendingInVolatileTemp()
	entries, err := os.ReadDir(s.pendingRoot())
	if err != nil {
		return nil // 目录不存在 = 无待复查项
	}
	var out []PendingReconcile
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(s.pendingRoot(), e.Name())
		key := readPending(dir).Key
		// 副本文件 = 目录内除 pending.json 外的常规文件（本实现只保留一个）。
		for _, f := range listFiles(dir) {
			if strings.HasSuffix(f, reconcilePendingMetaFile) {
				continue
			}
			out = append(out, PendingReconcile{Key: key, LocalCopy: f})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LocalCopy < out[j].LocalCopy })
	return out
}

// RemovePendingReconcile 删除一个已收敛/转人工的待复查副本（重试任务在终态调用）。
func (s *Storage) RemovePendingReconcile(localCopy string) error {
	if localCopy == "" {
		return nil
	}
	dir := filepath.Dir(localCopy)
	// 只删 pending 根下的目录，防越界删除（路径穿越/误传）。
	if filepath.Dir(dir) != s.pendingRoot() {
		return fmt.Errorf("拒绝删除非待复查目录: %s", dir)
	}
	rec := readPending(dir)
	if rerr := os.RemoveAll(dir); rerr != nil {
		return rerr
	}
	// 释放配额（读盘上的 size ⇒ 重启后也能正确释放，避免额度泄漏）。
	if s.pendingQuota != nil && rec.Size > 0 {
		s.pendingQuota.ReleaseUsage(rec.Size)
	}
	return nil
}

// pendingRecord 是 `pending.json` 的内容（**key 用于定位，size 用于配额释放**；
// 落盘 size 使进程重启后仍能正确 ReleaseUsage，避免额度泄漏）。
type pendingRecord struct {
	Key  string `json:"key"`
	Size int64  `json:"size"`
}

// readPending 读取 pending.json（读不到返回零值——调用方须按"无法定位"处理）。
func readPending(dir string) pendingRecord {
	raw, err := os.ReadFile(filepath.Join(dir, reconcilePendingMetaFile))
	if err != nil {
		return pendingRecord{}
	}
	var r pendingRecord
	if json.Unmarshal(raw, &r) != nil {
		return pendingRecord{}
	}
	return r
}

// sizeOf 返回文件字节数（失败/目录 ⇒ 0）。
func sizeOf(p string) int64 {
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return 0
	}
	return fi.Size()
}

// listFiles 返回目录内的常规文件绝对路径（忽略错误项）。
func listFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.Type().IsRegular() {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out
}

// retryUploadTimes 是「blob md5 未收敛」重试的**连续上传次数**（用户口径 2026-11-13：
// 不一致时连续上传 2 次——第 2 次几近必为**秒传命中**，触发 md5 刷新；实测 5min 后再查大概率收敛）。
const retryUploadTimes = 2

// RetryBlobMD5Reconcile 执行一次「blob md5 未收敛」重试（供 issues 执行器调用）：
// 从**保留的本地副本**连续上传 `retryUploadTimes` 次，然后复查远端 md5 是否已权威。
//
// 收敛 ⇒ 删除保留副本并返回 nil（`RunDue` 会 markResolved）；
// 仍不收敛 ⇒ 返回错误（由 issues 退避重试，达上限转 needs_human）。
//
// ⚠️ 用 `PutFromStagedPath`（**只读** staged 路径、不移动/不删除）而不是 `Put`：
// 后者会在"仍未收敛"时再次保留副本 ⇒ **副本无限增殖**。
func (s *Storage) RetryBlobMD5Reconcile(ctx context.Context, key, localCopy string) error {
	if key == "" || localCopy == "" {
		return fmt.Errorf("缺少 key 或本地副本路径，无法执行（需人工处理）")
	}
	fi, statErr := os.Stat(localCopy)
	if statErr != nil {
		// 副本已不在（被清理/进程重启丢失）⇒ 无源可传，交人工。
		return fmt.Errorf("保留的本地副本不存在（%s），无法重传（需人工处理）: %w", localCopy, statErr)
	}
	for i := range retryUploadTimes {
		f, oErr := os.Open(localCopy)
		if oErr != nil {
			return fmt.Errorf("打开本地副本: %w", oErr)
		}
		_, perr := s.PutFromStagedPath(ctx, key, localCopy, fi.Size(), nil)
		_ = f.Close()
		if perr != nil {
			return fmt.Errorf("第 %d/%d 次重传失败: %w", i+1, retryUploadTimes, perr)
		}
	}
	// 复查：远端 md5 是否已权威（`MD5Unreliable=false` 且 ETag 与本地 md5 一致）。
	meta, serr := s.Stat(ctx, key)
	if serr != nil {
		return fmt.Errorf("重传后复查 Stat: %w", serr)
	}
	if meta == nil {
		return fmt.Errorf("重传后复查未见远端对象（需人工处理）")
	}
	if meta.MD5Unreliable {
		return fmt.Errorf("重传 %d 次后远端 md5 仍未权威（待下次退避重试）", retryUploadTimes)
	}
	// 权威 ⇒ 收敛：清理保留副本。
	if rerr := s.RemovePendingReconcile(localCopy); rerr != nil {
		// 副本删除失败不影响"已收敛"的结论（下次启动扫描会再登记一次，属可自愈噪声）。
		s.log.Warn("md5 已收敛但保留副本删除失败（下轮兜底扫描会再登记）", "local_copy", localCopy, "error", rerr)
	}
	s.log.Info("blob md5 已收敛，保留副本已清理", "key", key, "local_copy", localCopy)
	return nil
}

// ReconcileCapable 是**可选能力**：装配层用它把 issues 重试执行器接到本后端的
// 「blob md5 未收敛」动作（重传 + 复查 + 终态清理）。未实现者装配层按"无此能力"处理。
type ReconcileCapable interface {
	// RetryBlobMD5Reconcile 执行一次重传 + 复查（收敛 ⇒ nil；否则 error 由 issues 退避）。
	RetryBlobMD5Reconcile(ctx context.Context, key, localCopy string) error
	// PendingReconcile 列举待复查副本（**启动兜底扫描**用）。
	PendingReconcile() []PendingReconcile
	// RemovePendingReconcile 清理已收敛/转人工的副本。
	RemovePendingReconcile(localCopy string) error
	// ScanUnreliableMD5 扫描存量「远端 md5 不可靠」对象并返回其 key（**只扫描不修**）。
	//
	// 用途（2026-12-02）：存量 blob 没有本地副本，无法走 RetryBlobMD5Reconcile 的
	// 「保留副本 → 重传」链路。改为**先扫描登记为事项**（issues 的 blob_md5_unconverged），
	// 由执行器逐条调 RepairOne（自带读回 + 同名覆盖 + 复验）⇒ 自动收敛。
	//
	// 实现走 `ListWithMD5`（`ls -l` 一次，实测全卷 8.5 分钟 / 3 万 blob），
	// 不做 per-file meta（那是 20+ 分钟且跑不完）。
	ScanUnreliableMD5(ctx context.Context, prefix string) ([]string, error)
}

// AssertReconcileCapable 断言对象是否具备 blob md5 重试能力。
func AssertReconcileCapable(v any) (ReconcileCapable, bool) {
	c, ok := v.(ReconcileCapable)
	return c, ok
}

var _ ReconcileCapable = (*Storage)(nil)
