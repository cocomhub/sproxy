// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// recover_test.go 钉住任务 14：`awaiting_upload` 补传与崩溃恢复。
//
// 语义锚点（设计 §7「崩溃恢复」+ 任务 11.5 裁决、任务 13 义务）：
//   - awaiting_upload 是**唯一的本地副本**，恢复时经注入的 uploader 反向上传远端，成功后转 clean；
//   - 上传前先远端 Stat 做幂等去重：一致 ⇒ 直接 clean（**不写**）；不一致 ⇒ 不覆盖；
//   - 「一致」必须同时满足大小相等 **且** 远端 hash 可算且与本地 hash 相等（否则保留 awaiting_upload）；
//   - salvage 产生的 awaiting_upload（`Rebuilt`）与写穿时远端已存在过的副本（`RemoteExisted`）
//     在远端缺失时**保守跳过**——否则会把用户带外删除的数据复活（幽灵回写）；
//   - 单条失败不中断其它条目；ctx 取消即停；池关闭/重建中拒绝。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// sha256Hex 返回测试数据的 sha256 hex（与实现同口径：小写）。
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// setEntry 读出条目、用 mutate 改写后回写（构造 RemoteExisted / LocalHash 等前置状态）。
func setEntry(t *testing.T, store *cache.Store, ref cache.EntryRef, mutate func(*cache.Entry)) {
	t.Helper()
	e, ok := store.Get(ref)
	if !ok {
		t.Fatalf("条目应存在: %+v", ref)
	}
	mutate(&e)
	if perr := store.Put(e); perr != nil {
		t.Fatalf("Put: %v", perr)
	}
}

// openRecoverPool 构造带独立状态库句柄的测试池（保留 store 以注入 `Rebuilt` 等前置状态）。
func openRecoverPool(t *testing.T) (*cache.Pool, *cache.Store) {
	t.Helper()
	store, err := cache.OpenStore(filepath.Join(t.TempDir(), "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: filepath.Join(t.TempDir(), "disk"), MaxBytes: testDiskMaxBytes}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: testEntryMaxBytes,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	return p, store
}

// recoverRef 按远端相对路径构造条目身份（Owner = 路径首段）。
func recoverRef(path string) cache.EntryRef {
	owner, _, _ := strings.Cut(path, "/")
	return cache.EntryRef{Owner: owner, Volume: "v", Path: path}
}

// commitAwaitingUpload 经写入事务落一条 awaiting_upload 条目（补传的输入形态）。
func commitAwaitingUpload(t *testing.T, p *cache.Pool, path, data string) cache.EntryRef {
	t.Helper()
	return commitAwaitingUploadVolume(t, p, "v", path, data)
}

// commitAwaitingUploadVolume 是带卷名的变体（跨卷补传路由用例）。
func commitAwaitingUploadVolume(t *testing.T, p *cache.Pool, volume, path, data string) cache.EntryRef {
	t.Helper()
	ref := recoverRef(path)
	ref.Volume = volume
	h, err := p.BeginWrite(ref, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite(%s): %v", path, err)
	}
	t.Cleanup(h.Abort)
	if _, werr := h.Write([]byte(data)); werr != nil {
		t.Fatalf("Write(%s): %v", path, werr)
	}
	if cerr := h.Commit(int64(len(data)), cache.StateAwaitingUpload); cerr != nil {
		t.Fatalf("Commit(%s): %v", path, cerr)
	}
	return ref
}

// lookupState 返回条目当前状态（不存在时 ok=false）。
func lookupState(p *cache.Pool, ref cache.EntryRef) (cache.State, bool) {
	e, ok := p.Lookup(ref)
	if !ok {
		return "", false
	}
	return e.State, true
}

// TestRecover_AwaitingUploadUploadsViaCompleteChain 是任务简报的原样用例：
// 注入的 uploader 被调用一次，成功后条目转 clean。
func TestRecover_AwaitingUploadUploadsViaCompleteChain(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	var uploaded string
	mgr := cache.NewRecoverManager(pool, func(_ context.Context, ref cache.EntryRef, _ string) error {
		uploaded = ref.Path
		return nil
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 1 || uploaded != "o/user/a" {
		t.Fatalf("n=%d up=%q err=%v", n, uploaded, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateClean {
		t.Fatalf("补传成功后应为 clean，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_UploaderSeesLocalFileContent 锁定传给 uploader 的本地路径可用且内容完整。
func TestRecover_UploaderSeesLocalFileContent(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	var gotPath, gotContent string
	mgr := cache.NewRecoverManager(pool, func(_ context.Context, _ cache.EntryRef, localPath string) error {
		gotPath = localPath
		b, err := os.ReadFile(localPath)
		if err != nil {
			return err
		}
		gotContent = string(b)
		return nil
	})
	commitAwaitingUpload(t, pool, "o/user/b", "hello-补传")
	if _, err := mgr.Recover(t.Context()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if !filepath.IsAbs(gotPath) {
		t.Fatalf("uploader 应收到绝对路径，got %q", gotPath)
	}
	if gotContent != "hello-补传" {
		t.Fatalf("本地内容 = %q", gotContent)
	}
}

// TestRecover_RemoteAlreadyInSyncPromotesWithoutWrite 幂等：远端大小一致 ⇒ 直接 clean，不写。
func TestRecover_RemoteAlreadyInSyncPromotesWithoutWrite(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(_ context.Context, _ cache.EntryRef, _ string) error {
		uploads++
		return nil
	})
	const data = "payload"
	const remoteMTime = int64(1_700_000_000_000_000_000)
	mgr.SetStatFunc(func(_ context.Context, volume, rel string) (int64, int64, error) {
		if volume != "v" || rel != "o/user/a" {
			t.Fatalf("Stat 路由错误 volume=%q rel=%q", volume, rel)
		}
		return int64(len(data)), remoteMTime, nil
	})
	mgr.SetRemoteHashFunc(func(_ context.Context, volume, rel string) (string, error) {
		return sha256Hex(data), nil
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", data)
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 1 || uploads != 0 {
		t.Fatalf("n=%d uploads=%d err=%v", n, uploads, err)
	}
	e, ok := pool.Lookup(ref)
	if !ok || e.State != cache.StateClean {
		t.Fatalf("远端一致应转 clean，got state=%q ok=%v", e.State, ok)
	}
	if e.RemoteMTime != remoteMTime || e.LastVerifyAt == 0 {
		t.Fatalf("应记录远端 mtime 基线与核对时间：remoteMTime=%d lastVerifyAt=%d", e.RemoteMTime, e.LastVerifyAt)
	}
}

// TestRecover_RemoteDiffersKeepsAwaitingUpload 远端已有同名对象但大小不同 ⇒ 不覆盖、保持 awaiting_upload。
func TestRecover_RemoteDiffersKeepsAwaitingUpload(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(_ context.Context, _ cache.EntryRef, _ string) error {
		uploads++
		return nil
	})
	mgr.SetStatFunc(func(_ context.Context, volume, rel string) (int64, int64, error) {
		if volume != "v" || rel != "o/user/a" {
			t.Fatalf("Stat 路由错误 volume=%q rel=%q", volume, rel)
		}
		return 999, 0, nil
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 0 || uploads != 0 {
		t.Fatalf("n=%d uploads=%d err=%v（不得覆盖远端已有内容）", n, uploads, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateAwaitingUpload {
		t.Fatalf("冲突时应保持 awaiting_upload，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_RebuiltAwaitingUploadNotResurrected 锁定幽灵保护：salvage 产出的 awaiting_upload
// （`Rebuilt`）在远端缺失时**不得**补传——远端已被用户带外删除，回写等于复活。
func TestRecover_RebuiltAwaitingUploadNotResurrected(t *testing.T) {
	t.Parallel()
	pool, store := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(_ context.Context, _ cache.EntryRef, _ string) error {
		uploads++
		return nil
	})
	mgr.SetStatFunc(func(context.Context, string, string) (int64, int64, error) {
		return 0, 0, fs.ErrNotExist
	})
	ref := commitAwaitingUpload(t, pool, "o/user/ghost", "payload")
	e, ok := store.Get(ref)
	if !ok {
		t.Fatal("条目应存在")
	}
	e.Rebuilt = true // 模拟重建/salvage 来源
	if perr := store.Put(e); perr != nil {
		t.Fatalf("Put: %v", perr)
	}
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 0 || uploads != 0 {
		t.Fatalf("n=%d uploads=%d err=%v（重建来源不得无脑补传）", n, uploads, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateAwaitingUpload {
		t.Fatalf("保守跳过后应保持 awaiting_upload，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_UploadErrorKeepsAwaitingUploadAndReports 单条上传失败：保持 awaiting_upload 并上报错误。
func TestRecover_UploadErrorKeepsAwaitingUploadAndReports(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	boom := errors.New("远端仍不可用")
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		return boom
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	n, err := mgr.Recover(t.Context())
	if n != 0 || !errors.Is(err, boom) {
		t.Fatalf("n=%d err=%v，want 0 + %v", n, err, boom)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateAwaitingUpload {
		t.Fatalf("上传失败应保持 awaiting_upload，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_StatErrorSkipsAndReports 远端 Stat 真错误：不判定、不删除、上报错误。
func TestRecover_StatErrorSkipsAndReports(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	statErr := errors.New("远端超时")
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		uploads++
		return nil
	})
	mgr.SetStatFunc(func(context.Context, string, string) (int64, int64, error) {
		return 0, 0, statErr
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	n, err := mgr.Recover(t.Context())
	if n != 0 || !errors.Is(err, statErr) || uploads != 0 {
		t.Fatalf("n=%d uploads=%d err=%v", n, uploads, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateAwaitingUpload {
		t.Fatalf("Stat 失败应保持 awaiting_upload，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_SkipsNonAwaitingUploadAndPartEntries 只处理完整条目的 awaiting_upload：
// clean 条目与窗口部分条目一律不动（部分条目不可补传）。
func TestRecover_SkipsNonAwaitingUploadAndPartEntries(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	var calls int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		calls++
		return nil
	})
	mgr.SetStatFunc(func(context.Context, string, string) (int64, int64, error) {
		t.Fatal("clean/部分条目不应触发远端 Stat")
		return 0, 0, nil
	})
	cleanRef := recoverRef("o/user/clean")
	writeEntry(t, pool, cleanRef, "clean-data")
	partRef := recoverRef("o/user/part")
	partRef.Part = &cache.Part{Window: 0, Off: 0, End: 4}
	h, err := pool.BeginWrite(partRef, 4)
	if err != nil {
		t.Fatalf("BeginWrite(part): %v", err)
	}
	t.Cleanup(h.Abort)
	if _, werr := h.Write([]byte("part")); werr != nil {
		t.Fatalf("Write(part): %v", werr)
	}
	if cerr := h.Commit(4, cache.StateAwaitingUpload); cerr != nil {
		t.Fatalf("Commit(part): %v", cerr)
	}

	n, err := mgr.Recover(t.Context())
	if err != nil || n != 0 || calls != 0 {
		t.Fatalf("n=%d calls=%d err=%v", n, calls, err)
	}
	if st, _ := lookupState(pool, cleanRef); st != cache.StateClean {
		t.Fatalf("clean 条目不得改变，got %q", st)
	}
	if st, ok := lookupState(pool, partRef); !ok || st != cache.StateAwaitingUpload {
		t.Fatalf("部分条目应保持不变，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_MissingLocalFileKeepsRecord 记录在但物理文件已丢失：无法补传、记录保留并告警
// （设计：损坏的 awaiting_upload 标记不可恢复，不删）。
func TestRecover_MissingLocalFileKeepsRecord(t *testing.T) {
	t.Parallel()
	pool, store := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		uploads++
		return nil
	})
	ref := recoverRef("o/user/missing")
	if perr := store.Put(cache.Entry{
		Owner: ref.Owner, Volume: ref.Volume, Path: ref.Path,
		Size: 7, State: cache.StateAwaitingUpload, Storage: 0,
	}); perr != nil {
		t.Fatalf("Put: %v", perr)
	}
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 0 || uploads != 0 {
		t.Fatalf("n=%d uploads=%d err=%v", n, uploads, err)
	}
	e, ok := store.Get(ref)
	if !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("记录应保留为 awaiting_upload，got ok=%v state=%q", ok, e.State)
	}
}

// TestRecover_LocalSizeMismatchSkips 记录大小与物理文件不符（外部篡改/损坏）⇒ 不补传。
func TestRecover_LocalSizeMismatchSkips(t *testing.T) {
	t.Parallel()
	pool, store := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		uploads++
		return nil
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	e, ok := store.Get(ref)
	if !ok {
		t.Fatal("条目应存在")
	}
	e.Size += 100 // 记录大小与物理事实不符
	if perr := store.Put(e); perr != nil {
		t.Fatalf("Put: %v", perr)
	}
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 0 || uploads != 0 {
		t.Fatalf("n=%d uploads=%d err=%v（大小不符不得补传）", n, uploads, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateAwaitingUpload {
		t.Fatalf("应保持 awaiting_upload，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_ContextCanceledStops 取消即停（不再发起新的 Stat/上传并上报 ctx 错误）。
func TestRecover_ContextCanceledStops(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	var calls int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		calls++
		return nil
	})
	commitAwaitingUpload(t, pool, "o/user/a", "payload")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	n, err := mgr.Recover(ctx)
	if n != 0 || !errors.Is(err, context.Canceled) || calls != 0 {
		t.Fatalf("n=%d calls=%d err=%v", n, calls, err)
	}
}

// TestRecover_ClosedPoolRejected 池已关闭 ⇒ 拒绝（ErrPoolClosed）。
func TestRecover_ClosedPoolRejected(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error { return nil })
	if err := pool.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := mgr.Recover(t.Context()); !errors.Is(err, cache.ErrPoolClosed) {
		t.Fatalf("关闭后 Recover 应返回 ErrPoolClosed，got %v", err)
	}
}

// TestRecover_NilDependencies 装配错误（nil 池/回调）不得静默成功。
func TestRecover_NilDependencies(t *testing.T) {
	t.Parallel()
	var (
		nilMgr *cache.RecoverManager
		noUp   = cache.NewRecoverManager(nil, func(context.Context, cache.EntryRef, string) error { return nil })
	)
	if _, err := nilMgr.Recover(t.Context()); err == nil {
		t.Fatal("nil manager 应返回错误")
	}
	if _, err := noUp.Recover(t.Context()); err == nil {
		t.Fatal("nil 池应返回错误")
	}
}

// TestRecover_RebuiltButRemoteInSyncPromotes 重建来源条目在**远端已存在同尺寸对象**时
// 收敛为 clean（仍不写），与「远端缺失时保守跳过」构成完整判定顺序：
// 幂等判定先于幽灵保护。
func TestRecover_RebuiltButRemoteInSyncPromotes(t *testing.T) {
	t.Parallel()
	pool, store := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		uploads++
		return nil
	})
	mgr.SetStatFunc(func(context.Context, string, string) (int64, int64, error) {
		return int64(len("payload")), 0, nil
	})
	mgr.SetRemoteHashFunc(func(context.Context, string, string) (string, error) {
		return sha256Hex("payload"), nil
	})
	ref := commitAwaitingUpload(t, pool, "o/user/ghost", "payload")
	e, _ := store.Get(ref)
	e.Rebuilt = true
	if perr := store.Put(e); perr != nil {
		t.Fatalf("Put: %v", perr)
	}
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 1 || uploads != 0 {
		t.Fatalf("n=%d uploads=%d err=%v（远端已有一致对象应直接收敛，不重传）", n, uploads, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateClean {
		t.Fatalf("应转 clean，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_NoStatFuncUploadsDirectly 未注入 Stat（无法判定）时，写穿来源条目直接补传
// （幂等由远端写入语义兜底；重建来源仍受幽灵保护）。
func TestRecover_NoStatFuncUploadsDirectly(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		uploads++
		return nil
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 1 || uploads != 1 {
		t.Fatalf("n=%d uploads=%d err=%v", n, uploads, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateClean {
		t.Fatalf("应转 clean，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_RemoteExistedNotResurrected 锁定 Important-3：写穿时远端**已存在过**该对象
// （`RemoteExisted`）而此刻远端缺失 ⇒ 不得补传（用户可能已带外删除，回写等于复活）。
func TestRecover_RemoteExistedNotResurrected(t *testing.T) {
	t.Parallel()
	pool, store := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		uploads++
		return nil
	})
	mgr.SetStatFunc(func(context.Context, string, string) (int64, int64, error) {
		return 0, 0, fs.ErrNotExist
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	setEntry(t, store, ref, func(e *cache.Entry) { e.RemoteExisted = true })
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 0 || uploads != 0 {
		t.Fatalf("n=%d uploads=%d err=%v（RemoteExisted 副本不得复活）", n, uploads, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateAwaitingUpload {
		t.Fatalf("应保持 awaiting_upload，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_NeverExistedUploads 反证：`RemoteExisted=false` 且非重建来源 ⇒ 远端缺失时
// 正常补传（这是写穿首次失败的重试路径，必须保持可用）。
func TestRecover_NeverExistedUploads(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		uploads++
		return nil
	})
	mgr.SetStatFunc(func(context.Context, string, string) (int64, int64, error) {
		return 0, 0, fs.ErrNotExist
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 1 || uploads != 1 {
		t.Fatalf("n=%d uploads=%d err=%v", n, uploads, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateClean {
		t.Fatalf("应转 clean，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_RemoteInSyncWithoutHashKeepsAwaitingUpload 锁定 Important-2：大小一致但**无法取得
// 远端 hash** ⇒ 不 promote（不得把旧内容标 clean）。
func TestRecover_RemoteInSyncWithoutHashKeepsAwaitingUpload(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		uploads++
		return nil
	})
	mgr.SetStatFunc(func(context.Context, string, string) (int64, int64, error) {
		return int64(len("payload")), 0, nil
	})
	// 未注入 RemoteHashFunc ⇒ 无法判定内容。
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 0 || uploads != 0 {
		t.Fatalf("n=%d uploads=%d err=%v（hash 不可得时不得 promote）", n, uploads, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateAwaitingUpload {
		t.Fatalf("应保持 awaiting_upload，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_RemoteHashMismatchKeepsAwaitingUpload 远端大小一致但内容 hash 不同 ⇒ 不 promote。
func TestRecover_RemoteHashMismatchKeepsAwaitingUpload(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		uploads++
		return nil
	})
	mgr.SetStatFunc(func(context.Context, string, string) (int64, int64, error) {
		return int64(len("payload")), 0, nil
	})
	mgr.SetRemoteHashFunc(func(context.Context, string, string) (string, error) {
		return sha256Hex("other!!"), nil
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 0 || uploads != 0 {
		t.Fatalf("n=%d uploads=%d err=%v（hash 不同不得 promote）", n, uploads, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateAwaitingUpload {
		t.Fatalf("应保持 awaiting_upload，got state=%q ok=%v", st, ok)
	}
}

// TestRecover_FillsLocalHashOnUpload 旧记录缺 LocalHash（历史 awaiting_upload）⇒ 补传时计算并
// 填充（成功后条目带正确 hash）。
func TestRecover_FillsLocalHashOnUpload(t *testing.T) {
	t.Parallel()
	pool, store := openRecoverPool(t)
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		return nil
	})
	mgr.SetStatFunc(func(context.Context, string, string) (int64, int64, error) {
		return 0, 0, fs.ErrNotExist
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	setEntry(t, store, ref, func(e *cache.Entry) { e.LocalHash = "" }) // 模拟历史记录
	if _, err := mgr.Recover(t.Context()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	e, ok := store.Get(ref)
	if !ok || e.State != cache.StateClean {
		t.Fatalf("应转 clean，got ok=%v state=%q", ok, e.State)
	}
	if e.LocalHash != sha256Hex("payload") {
		t.Fatalf("LocalHash = %q，want %q", e.LocalHash, sha256Hex("payload"))
	}
}

// TestRecover_CorruptLocalHashSkips 记录 hash 与本地内容不符（外部篡改/损坏）⇒ 不补传、不转正。
func TestRecover_CorruptLocalHashSkips(t *testing.T) {
	t.Parallel()
	pool, store := openRecoverPool(t)
	var uploads int
	mgr := cache.NewRecoverManager(pool, func(context.Context, cache.EntryRef, string) error {
		uploads++
		return nil
	})
	mgr.SetStatFunc(func(context.Context, string, string) (int64, int64, error) {
		return 0, 0, fs.ErrNotExist
	})
	ref := commitAwaitingUpload(t, pool, "o/user/a", "payload")
	setEntry(t, store, ref, func(e *cache.Entry) { e.LocalHash = sha256Hex("tampered") })
	n, err := mgr.Recover(t.Context())
	if err != nil || n != 0 || uploads != 0 {
		t.Fatalf("n=%d uploads=%d err=%v（内容 hash 不符不得补传）", n, uploads, err)
	}
	if st, ok := lookupState(pool, ref); !ok || st != cache.StateAwaitingUpload {
		t.Fatalf("应保持 awaiting_upload，got state=%q ok=%v", st, ok)
	}
}

// TestRecoverVolume_OnlyTargetVolume 卷维度触发只处理目标卷（晚装配卷补传入口）。
func TestRecoverVolume_OnlyTargetVolume(t *testing.T) {
	t.Parallel()
	pool, _ := openRecoverPool(t)
	var uploaded []string
	mgr := cache.NewRecoverManager(pool, func(_ context.Context, ref cache.EntryRef, _ string) error {
		uploaded = append(uploaded, ref.Path)
		return nil
	})
	mgr.SetStatFunc(func(context.Context, string, string) (int64, int64, error) {
		return 0, 0, fs.ErrNotExist
	})
	refA := commitAwaitingUploadVolume(t, pool, "v", "o/user/a", "payload")
	refB := commitAwaitingUploadVolume(t, pool, "other", "o/user/b", "payload")
	if n, err := mgr.RecoverVolume(t.Context(), "v"); err != nil || n != 1 || len(uploaded) != 1 || uploaded[0] != "o/user/a" {
		t.Fatalf("n=%d uploaded=%v err=%v", n, uploaded, err)
	}
	if st, ok := lookupState(pool, refA); !ok || st != cache.StateClean {
		t.Fatalf("目标卷条目应转 clean，got state=%q ok=%v", st, ok)
	}
	if st, ok := lookupState(pool, refB); !ok || st != cache.StateAwaitingUpload {
		t.Fatalf("非目标卷条目应保持不变，got state=%q ok=%v", st, ok)
	}
	if _, err := mgr.RecoverVolume(t.Context(), ""); err == nil {
		t.Fatal("空卷名应报错")
	}
}
