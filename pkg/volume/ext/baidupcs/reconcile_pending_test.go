// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testReporter 记录上报（用于断言参数与次数）。
type testReporter struct {
	rels   []string
	copies []string
}

func (r *testReporter) ReportBlobMD5Pending(rel, localCopy string) {
	r.rels = append(r.rels, rel)
	r.copies = append(r.copies, localCopy)
}

// newFinishStagedStorage 造一个仅用于 finishStaged 的 Storage（不触网）。
func newFinishStagedStorage(t *testing.T, rep ReconcileReporter) *Storage {
	t.Helper()
	return &Storage{
		temp:      t.TempDir(),
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		reconcile: rep,
	}
}

// mkStage 造一个 stage-* 目录 + 副本文件，返回 stagedUpload。
func mkStage(t *testing.T, s *Storage, key string, content string) (*stagedUpload, string) {
	t.Helper()
	// 用 os.MkdirAll 构造 stage-* 形态的目录（不裸调 os.MkdirTemp：archcheck 的
	// TempDirGate 要求测试改用 testutil.MkdirTemp/t.TempDir；此处需**位于 s.temp 之下**
	// 才能被 finishStaged 的 pending 逻辑覆盖）。目录名确定性派生，避免并发用例互相干扰。
	dir := filepath.Join(s.temp, "stage-"+strings.NewReplacer("/", "_", "\\", "_").Replace(key))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	p := filepath.Join(dir, filepath.Base(key))
	if werr := os.WriteFile(p, []byte(content), 0o600); werr != nil {
		t.Fatalf("WriteFile: %v", werr)
	}
	return &stagedUpload{tmpPath: p, md5: strings.Repeat("a", 32), blockMD5s: []string{strings.Repeat("a", 32)}}, dir
}

// TestFinishStaged_RemovesWhenNotFlagged（零回归） 锁定既有行为：未标记保留 ⇒ 临时目录必须被删除。
func TestFinishStaged_RemovesWhenNotFlagged(t *testing.T) {
	t.Parallel()
	rep := &testReporter{}
	s := newFinishStagedStorage(t, rep)
	st, dir := mkStage(t, s, "a/b.bin", "hello")
	s.finishStaged("a/b.bin", st)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("未置位时临时目录应被删除，仍存在: %v", err)
	}
	if len(rep.rels) != 0 {
		t.Fatalf("未置位时不得上报，actual=%v", rep.rels)
	}
}

// TestFinishStaged_KeepsCopyAndReportsWhenFlagged 锁定 ④ 的核心：内容已在云端但 md5 未权威 ⇒
// **保留副本**（重传源）+ **上报事项**（rel/localCopy 必须逐参正确——错位会导致重传打错目标）。
func TestFinishStaged_KeepsCopyAndReportsWhenFlagged(t *testing.T) {
	t.Parallel()
	rep := &testReporter{}
	s := newFinishStagedStorage(t, rep)
	st, dir := mkStage(t, s, "jav/a/b.bin", "payload")
	st.retainForReconcile = true
	s.finishStaged("jav/a/b.bin", st)

	// ① 上报参数正确
	if len(rep.rels) != 1 || rep.rels[0] != "jav/a/b.bin" {
		t.Fatalf("上报 rel 错误: %v", rep.rels)
	}
	copyPath := rep.copies[0]
	// ② 副本在 pending 根下且内容保留
	if !strings.HasPrefix(copyPath, s.pendingRoot()) {
		t.Fatalf("副本应在 pending 根下，actual=%s root=%s", copyPath, s.pendingRoot())
	}
	raw, err := os.ReadFile(copyPath)
	if err != nil || string(raw) != "payload" {
		t.Fatalf("副本内容应保留: err=%v raw=%q", err, raw)
	}
	// ③ 原 stage-* 目录已清理（不重复占盘）
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("原临时目录应被清理，仍存在: %v", err)
	}
	// ④ 启动兜底扫描能复原 key
	pend := s.PendingReconcile()
	if len(pend) != 1 || pend[0].Key != "jav/a/b.bin" || pend[0].LocalCopy != copyPath {
		t.Fatalf("PendingReconcile 复原错误: %+v", pend)
	}
	// ⑤ 终态删除可用，且**只删 pending 根下的目录**
	if rerr := s.RemovePendingReconcile(copyPath); rerr != nil {
		t.Fatalf("RemovePendingReconcile: %v", rerr)
	}
	if len(s.PendingReconcile()) != 0 {
		t.Fatalf("删除后不应再有待复查项")
	}
}

// TestFinishStaged_KeepsCopyWithoutReporter 锁定降级行为：reporter 为 nil ⇒
// **仍必须保留副本**（不丢重传源）+ 不 panic（仅少一次自动重试）。
func TestFinishStaged_KeepsCopyWithoutReporter(t *testing.T) {
	t.Parallel()
	s := newFinishStagedStorage(t, nil)
	st, _ := mkStage(t, s, "k.bin", "x")
	st.retainForReconcile = true
	s.finishStaged("k.bin", st)
	if len(s.PendingReconcile()) != 1 {
		t.Fatalf("未注入上报口时也必须保留副本（重传源不得丢失）")
	}
}

// TestRemovePendingReconcile_RejectsOutOfScopeDelete 锁定安全边界：只允许删 pending 根下的目录，
// 防路径穿越/误传导致删除任意目录。
func TestRemovePendingReconcile_RejectsOutOfScopeDelete(t *testing.T) {
	t.Parallel()
	s := newFinishStagedStorage(t, nil)
	outside := filepath.Join(t.TempDir(), "victim")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.RemovePendingReconcile(filepath.Join(outside, "f.bin")); err == nil {
		t.Fatal("越界路径必须被拒绝")
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("越界目录不得被删除: %v", err)
	}
}

// TestRetryBlobMD5Reconcile_CleansCopyAfterConverge 锁定重试动作的核心契约：
//   - 从**保留的本地副本**重传后复查；远端 md5 已权威（fake adapter 的 ETag=内容 md5）⇒ 返回 nil
//     且**清理保留副本**（终态，防副本堆积）；
//   - 参数缺失/副本不存在 ⇒ **返回错误**（转人工），不得静默成功；
//   - 必须走 `PutFromStagedPath`（只读副本）——若误用 `Put`，会在"未收敛"时**再保留一份副本**
//     ⇒ 副本无限增殖（本用例以"重试后 pending 数量不增加"间接锁定）。
func TestRetryBlobMD5Reconcile_CleansCopyAfterConverge(t *testing.T) {
	t.Parallel()
	ad := newFakeStorageAdapter()
	s := newTestStorage(t, ad)

	// 造一份"保留中"的副本（模拟上传后判定 md5 未权威时的保留动作）
	rep := &testReporter{}
	s.reconcile = rep
	st, _ := mkStage(t, s, "jav/x/y.bin", "retry-payload")
	st.retainForReconcile = true
	s.finishStaged("jav/x/y.bin", st)
	if len(s.PendingReconcile()) != 1 {
		t.Fatalf("前置：应有 1 个保留副本")
	}
	copyPath := rep.copies[0]

	// 重试：fake adapter 的 Meta 返回 ETag=内容 md5（权威）⇒ 收敛
	if err := s.RetryBlobMD5Reconcile(t.Context(), "jav/x/y.bin", copyPath); err != nil {
		t.Fatalf("收敛场景应返回 nil，得到 %v", err)
	}
	if n := len(s.PendingReconcile()); n != 0 {
		t.Fatalf("收敛后应清理保留副本，仍有 %d 个", n)
	}
}

// TestRetryBlobMD5Reconcile_MissingArgsOrCopyFails 锁定 fail-closed（绝静默成功）。
func TestRetryBlobMD5Reconcile_MissingArgsOrCopyFails(t *testing.T) {
	t.Parallel()
	s := newTestStorage(t, newFakeStorageAdapter())
	if err := s.RetryBlobMD5Reconcile(t.Context(), "", "/tmp/x"); err == nil {
		t.Error("缺 key 必须报错")
	}
	if err := s.RetryBlobMD5Reconcile(t.Context(), "k", ""); err == nil {
		t.Error("缺副本路径必须报错")
	}
	missing := filepath.Join(t.TempDir(), "not-exist.bin")
	if err := s.RetryBlobMD5Reconcile(t.Context(), "k", missing); err == nil {
		t.Error("副本不存在必须报错（无源可传 ⇒ 转人工）")
	}
}

// fakeQuota 记录预留/释放（实现 syncpkg.StagingQuotaTracker）。
type fakeQuota struct {
	reserved []int64
	released []int64
	failWith error
}

func (f *fakeQuota) ReserveUsage(_ context.Context, size int64) error {
	if f.failWith != nil {
		return f.failWith
	}
	f.reserved = append(f.reserved, size)
	return nil
}
func (f *fakeQuota) ReleaseUsage(size int64) { f.released = append(f.released, size) }

// TestFinishStaged_ChargesBytesAndReleasesOnCleanup 锁定方案 A 的配额契约：
//   - 保留 ⇒ `ReserveUsage(副本字节数)`（否则保留期占用不受配额约束）；
//   - 清理 ⇒ `ReleaseUsage(同一字节数)`，且该值**从 pending.json 读回** ⇒ 进程重启后仍正确释放
//     （避免额度泄漏）；
//   - 未注入配额 ⇒ 仍保留副本（不 panic，仅不记账）。
func TestFinishStaged_ChargesBytesAndReleasesOnCleanup(t *testing.T) {
	t.Parallel()
	fq := &fakeQuota{}
	s := newFinishStagedStorage(t, nil)
	s.SetStagingQuota(fq)

	st, _ := mkStage(t, s, "k.bin", "0123456789") // 10 字节
	st.retainForReconcile = true
	s.finishStaged("k.bin", st)

	if len(fq.reserved) != 1 || fq.reserved[0] != 10 {
		t.Fatalf("保留时未按字节预留：%v", fq.reserved)
	}
	pend := s.PendingReconcile()
	if len(pend) != 1 {
		t.Fatalf("应保留 1 个副本")
	}
	if err := s.RemovePendingReconcile(pend[0].LocalCopy); err != nil {
		t.Fatalf("清理: %v", err)
	}
	if len(fq.released) != 1 || fq.released[0] != 10 {
		t.Fatalf("清理时未释放同一字节数：%v", fq.released)
	}
}

// TestFinishStaged_KeepsCopyOnQuotaExceeded 锁定**行为变更**（用户裁定 2026-12-01）：
// 「**未处理的内容绝对不能过期或删除**」⇒ 磁盘将满时**不得**删掉待复查副本。
//
// 旧行为（已废弃）：配额不足 ⇒ `os.RemoveAll(dst)` 删副本 + 上报 localCopy="" ⇒
//
//	重传源永久丢失，事项只能转人工却**无源可传**（功能空转）。
//
// 新行为：副本保留 + pending.json 落盘 ⇒ `PendingReconcile` 可发现 ⇒ 事项可继续重试/人工介入；
//
//	配额账本不记账（如实 Warn 请运维扩配额）。上传仍成功（内容已在云端）。
func TestFinishStaged_KeepsCopyOnQuotaExceeded(t *testing.T) {
	t.Parallel()
	fq := &fakeQuota{failWith: syncpkgErrNoSpace{}}
	rep := &testReporter{}
	s := newFinishStagedStorage(t, rep)
	s.SetStagingQuota(fq)

	st, _ := mkStage(t, s, "k.bin", "payload")
	st.retainForReconcile = true
	s.finishStaged("k.bin", st) // 不得 panic、不得阻塞

	pending := s.PendingReconcile()
	if len(pending) != 1 {
		t.Fatalf("配额不足时**必须**保留副本（绝不删除未处理内容），实际 %d 个", len(pending))
	}
	if pending[0].Key != "k.bin" {
		t.Fatalf("保留副本的 key 应为 k.bin，实际 %q", pending[0].Key)
	}
	if _, err := os.Stat(pending[0].LocalCopy); err != nil {
		t.Fatalf("保留副本文件必须存在: %v", err)
	}
	if len(rep.rels) != 1 || rep.rels[0] != "k.bin" {
		t.Fatalf("配额不足时仍需上报事项，实际 %+v", rep.rels)
	}
	if rep.copies[0] == "" {
		t.Fatal("上报必须带有效副本路径（旧实现留空 ⇒ 重试无源可传）")
	}
}

// syncpkgErrNoSpace 模拟配额实现返回的"无空间"错误（任意非 nil 即可）。
type syncpkgErrNoSpace struct{}

func (syncpkgErrNoSpace) Error() string { return "no space" }

// fakeSample 造一个 sampleReader 替身（返回固定字节或错误）。
func fakeSample(data []byte, err error) func(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return func(context.Context, string, int64, int64) (io.ReadCloser, error) {
		if err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(data)), nil
	}
}

// TestSampleReadback_DecidesConsistency 锁定 P0-1 缓解的核心：
//   - 读回块的 md5 与本地分块 md5 相等 ⇒ (ok=true, decidable=true)；
//   - **不相等** ⇒ (ok=false, decidable=true) —— 这是"远端 block_list 一致但内容损坏"的唯一拦截点；
//   - 取不到（无直链/读失败）⇒ (false,false) **不判定**（不得据此判失败）。
func TestSampleReadback_DecidesConsistency(t *testing.T) {
	t.Parallel()
	payload := []byte("0123456789abcdef")
	want := md5HexOf(payload) // 本地分块 md5（测试内计算）
	mkSt := func() *stagedUpload {
		return &stagedUpload{size: int64(len(payload)), blockMD5s: []string{want}}
	}
	mkS := func(fn func(context.Context, string, int64, int64) (io.ReadCloser, error)) *Storage {
		s := newFinishStagedStorage(t, nil)
		s.sampleReader = fn
		return s
	}

	// ① 一致
	if ok, dec := mkS(fakeSample(payload, nil)).sampleReadback(context.Background(), "k", mkSt()); !dec || !ok {
		t.Fatalf("一致时应 (ok=true, decidable=true)，实际 ok=%v dec=%v", ok, dec)
	}
	// ② 不一致 ⇒ 必须判定（供重传）
	bad := append([]byte(nil), payload...)
	bad[0] ^= 0xFF
	if ok, dec := mkS(fakeSample(bad, nil)).sampleReadback(context.Background(), "k", mkSt()); !dec || ok {
		t.Fatalf("不一致时应 (ok=false, decidable=true)，实际 ok=%v dec=%v", ok, dec)
	}
	// ③ 取不到 ⇒ 不可判定
	if _, dec := mkS(fakeSample(nil, errors.New("no dlink"))).sampleReadback(context.Background(), "k", mkSt()); dec {
		t.Fatal("取不到样本时必须判不可判定")
	}
	// ④ 未完整装配（无 dlinkCache）⇒ 不可判定且**不 panic**
	s := newFinishStagedStorage(t, nil)
	if _, dec := s.sampleReadback(context.Background(), "k", mkSt()); dec {
		t.Fatal("未完整装配时应判不可判定")
	}
}

// TestAfterUploadByBlockList_MismatchRequiresReupload 锁定**接线**：block_list 一致但 md5 未权威时，
// 若抽样读回不一致 ⇒ 必须返回 (done=false, decided=true)（走重传），而不是放行。
func TestAfterUploadByBlockList_MismatchRequiresReupload(t *testing.T) {
	t.Parallel()
	a := strings.Repeat("a", 32)
	payload := []byte("payload-bytes")
	// 本地分块 md5 与读回内容**不符** ⇒ 抽样失败
	s := newFinishStagedStorage(t, nil)
	s.sampleReader = fakeSample([]byte("different-content"), nil)
	st := &stagedUpload{md5: strings.Repeat("f", 32), size: int64(len(payload)), blockMD5s: []string{a}}
	// meta: block_list 与本地一致；md5 未权威（ETag 为空 ⇒ md5Converged=false）⇒ 触发抽样
	done, decided := s.afterUploadByBlockList(context.Background(), "k", &ObjectMeta{BlockList: []string{a}}, st)
	if !decided || done {
		t.Fatalf("抽样不一致应判重传 (done=false, decided=true)，实际 done=%v decided=%v", done, decided)
	}
}

// md5HexOf 计算字节的 md5 hex（测试助手）。
func md5HexOf(b []byte) string {
	h := md5.New() //nolint:gosec // 测试用途
	_, _ = h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// TestAfterUploadByBlockList_UnreliableMD5MustBePending 锁定（2026-12-01 用户要求）：
// **内容一致（block_list 逐块相同）但远端 md5 仍非权威** 时，必须置位 `retainForReconcile`
// ⇒ 由 `finishStaged` 保留本地副本并上报 `blob_md5_unconverged` 事项（→ 后台连续上传 2 次
// 触发秒传刷新，使 md5 变权威）。
//
// 为什么必须（实测事故）：旧实现在 block_list 一致时**直接 `return true, true`**，
// 完全不看 `meta.MD5Unreliable` ⇒ 百度侧标「(可能不正确)」的 blob 被当成"上传完成"
// ⇒ 反复上传仍没一致（实测 267 个 blob、291 条事项 attempts=0）。
func TestAfterUploadByBlockList_UnreliableMD5MustBePending(t *testing.T) {
	t.Parallel()
	blk := strings.Repeat("a", 32)
	s := newFinishStagedStorage(t, nil)
	st := &stagedUpload{
		md5:       blk,
		blockMD5s: []string{blk},
		size:      16,
	}
	metaOK := &ObjectMeta{
		ETag:          blk, // 摘要值本身与本地一致（但百度声明不可信）
		BlockList:     []string{strings.ToUpper(blk)},
		MD5Unreliable: true,
		Size:          16,
	}
	// 抽样读回：本地内容与"远端"一致 ⇒ ok=true, decidable=true（不触发重传）
	s.sampleReader = func(context.Context, string, int64, int64) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader([]byte("0123456789abcdef"))), nil
	}
	sample := st.blockMD5s[0]
	if got := md5HexOf([]byte("0123456789abcdef")); !strings.EqualFold(got, sample) {
		// 让抽样内容与本地分块 md5 严格对齐（避免测试自身不一致）
		s.sampleReader = func(context.Context, string, int64, int64) (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader([]byte("0123456789abcdef"))), nil
		}
		st.blockMD5s = []string{got}
		st.md5 = got
		metaOK.ETag = got
		metaOK.BlockList = []string{strings.ToUpper(got)}
	}

	done, decided := s.afterUploadByBlockList(context.Background(), "k", metaOK, st)
	if !decided || !done {
		t.Fatalf("内容一致（block_list 逐块相同 + 抽样读回一致）⇒ 必须 done=true,decided=true；got done=%v decided=%v", done, decided)
	}
	if !st.retainForReconcile {
		t.Fatal("md5 未权威（MD5Unreliable=true）⇒ 必须 retainForReconcile=true（保留副本 + 上报待复查），否则 md5 永远不会刷新")
	}
}

// TestAfterUploadByBlockList_ConvergedMD5NotPending 锁定零回归：
// md5 已权威（MD5Unreliable=false 且 ETag==本地 md5）⇒ **不得**保留副本（快路径零开销）。
func TestAfterUploadByBlockList_ConvergedMD5NotPending(t *testing.T) {
	t.Parallel()
	blk := strings.Repeat("a", 32)
	s := newFinishStagedStorage(t, nil)
	payload := []byte("0123456789abcdef")
	got := md5HexOf(payload)
	st := &stagedUpload{md5: got, blockMD5s: []string{got}, size: int64(len(payload))}
	meta := &ObjectMeta{ETag: got, BlockList: []string{strings.ToUpper(got)}, Size: int64(len(payload))}
	if done, decided := s.afterUploadByBlockList(context.Background(), "k", meta, st); !decided || !done {
		t.Fatalf("md5 权威 + 内容一致 ⇒ done/decided 应为 true；got %v/%v", done, decided)
	}
	if st.retainForReconcile {
		t.Fatal("md5 已权威 ⇒ 不得保留副本（不得置位 retainForReconcile）")
	}
	_ = blk
}

// denyQuota 是一个永远拒绝的 StagingQuotaTracker（模拟磁盘将满）。
type denyQuota struct{ released int64 }

func (d *denyQuota) ReserveUsage(context.Context, int64) error {
	return errors.New("quota denied (test)")
}
func (d *denyQuota) ReleaseUsage(n int64) { d.released += n }

// TestMoveToPending_QuotaExceededNeverDeletesCopy 锁定（2026-12-01 用户要求）：
// **未处理的内容绝对不能过期或删除**。配额不足时**不得**删除待复查副本——否则重传源永久丢失，
// 事项只剩"需人工"却无源可传（实测旧实现 `_ = os.RemoveAll(dst)` 直接删）。
// 正确行为：副本保留、pending.json 写好、仍可被 PendingReconcile 发现（⇒ 事项可继续重试/人工介入）。
func TestMoveToPending_QuotaExceededNeverDeletesCopy(t *testing.T) {
	t.Parallel()
	s := newFinishStagedStorage(t, nil)
	s.pendingQuota = &denyQuota{}
	st, _ := mkStage(t, s, "k/deny", "payload-quota")
	st.retainForReconcile = true

	got, err := s.moveToPending("k/deny", st.tmpPath)
	if err == nil {
		t.Fatal("配额不足应返回错误（供调用方记录/告警）")
	}
	if got == "" {
		t.Fatal("配额不足也必须返回副本路径（不得丢重传源）")
	}
	if _, statErr := os.Stat(got); statErr != nil {
		t.Fatalf("未处理内容绝对不能删除：副本应仍存在（%s）：%v", got, statErr)
	}
	// 必须能被兜底扫描发现（否则事项永远无法自动/人工收敛）
	found := false
	for _, it := range s.PendingReconcile() {
		if it.Key == "k/deny" && it.LocalCopy == got {
			found = true
		}
	}
	if !found {
		t.Fatalf("配额不足时保留的副本必须可被 PendingReconcile 发现；实际=%+v", s.PendingReconcile())
	}
}

// TestPendingReconcile_ExposesOrphanCopies 锁定：pending 目录存在但 `pending.json` 缺失/损坏时，
// **不得静默跳过**（否则副本永不清理、事项永不登记 ⇒ 静默泄露）。
// 正确行为：以空 Key 暴露出来（调用方据此告警/转人工），且**不删除**。
func TestPendingReconcile_ExposesOrphanCopies(t *testing.T) {
	t.Parallel()
	s := newFinishStagedStorage(t, nil)
	root := s.pendingRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("建 pending 根: %v", err)
	}
	orphanDir := filepath.Join(root, "p-orphan")
	if err := os.MkdirAll(orphanDir, 0o700); err != nil {
		t.Fatalf("建孤儿目录: %v", err)
	}
	copyPath := filepath.Join(orphanDir, "blobcopy")
	if err := os.WriteFile(copyPath, []byte("x"), 0o600); err != nil {
		t.Fatalf("写副本: %v", err)
	}

	found := false
	for _, it := range s.PendingReconcile() {
		if it.LocalCopy == copyPath {
			found = true
			if it.Key != "" {
				t.Fatalf("孤儿副本（无 pending.json）Key 应为空串，实际 %q", it.Key)
			}
		}
	}
	if !found {
		t.Fatalf("孤儿副本必须被暴露（不得静默跳过）；实际=%+v", s.PendingReconcile())
	}
	if _, err := os.Stat(copyPath); err != nil {
		t.Fatalf("孤儿副本不得被删除：%v", err)
	}
}
