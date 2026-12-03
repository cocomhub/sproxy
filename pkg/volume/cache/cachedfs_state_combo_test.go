// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// cachedfs_state_combo_test.go 补状态机组合的测试盲区（C-1）：
//
//   - unverified 条目被覆盖写（WriteFile / WriteFromStagedPath）时必须被前置失效清掉，
//     新条目为 clean（否则写穿成功后仍会命中旧 unverified 副本）；
//   - unverified 条目走 WriteIfAbsent 的「已存在」分支时必须连同 awaiting_upload 一起被对象
//     精确失效清掉（本次字节被远端拒绝，旧副本描述的是另一份内容）；
//   - Stat 对任何读路径可命中的本地副本（awaiting_upload / unverified，含非 Rebuilt 的代数
//     回滚降级条目）都合成元信息（C-3）；PurgePrefix 无 awaiting_upload 时不得误报 409 的用例
//     在 purge_test.go，多卷核对按卷路由的用例在 verify_test.go（C-1.6）。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// TestWriteFile_ReplacesUnverifiedEntry 锁定 C-1.1（WriteFile 分支）：覆盖写同路径的
// unverified 条目时，前置失效必须清掉它，写穿成功后只留新 clean 条目。
func TestWriteFile_ReplacesUnverifiedEntry(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.bin"
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	// 前置：启动重建遗留的 unverified 副本（旧内容、旧大小）。
	storeEntry(t, pool, p, []byte("stale-data"), cache.StateUnverified)
	if e, ok := entriesOf(t, pool, p); !ok || e.State != cache.StateUnverified {
		t.Fatalf("前置：应为 unverified 条目，got %+v ok=%v", e, ok)
	}

	if err := f.WriteFile(context.Background(), syncpkg.LogicalKey{}, p, strings.NewReader("fresh"), 5, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateClean || e.Size != 5 {
		t.Fatalf("覆盖写后条目应为新 clean：%+v ok=%v", e, ok)
	}
	if got := readAll(t, f, p); got != "fresh" {
		t.Fatalf("覆盖写后读取 = %q，期望新内容", got)
	}
}

// TestWriteFromStagedPath_ReplacesUnverifiedEntry 锁定 C-1.1（staged 分支）：与 WriteFile
// 同一前置失效语义。
func TestWriteFromStagedPath_ReplacesUnverifiedEntry(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.bin"
	inner := &stagedCapableFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("stale-data"), cache.StateUnverified)
	staged := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(staged, []byte("fresh"), 0o600); err != nil {
		t.Fatalf("写 staged 文件: %v", err)
	}

	if err := f.WriteFromStagedPath(context.Background(), p, staged, 5, 0); err != nil {
		t.Fatalf("WriteFromStagedPath: %v", err)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateClean || e.Size != 5 {
		t.Fatalf("staged 写穿后条目应为新 clean：%+v ok=%v", e, ok)
	}
}

// TestStat_UnverifiedRebuiltSynthesized 锁定 C-3：启动重建登记的 `unverified && Rebuilt`
// 条目在 Stat 上必须和 awaiting_upload 同口径合成元信息——否则会出现「Stat 报不存在、OpenRead
// 却能读到内容」的矛盾；`Rebuilt` 条目的远端通常确实没有该内容（写穿失败的 awaiting_upload 在
// 状态库丢失后被重建登记）。
//
// 选择「Stat 合成」而非「OpenRead 回源」：回源会让重建后的每个 unverified 读都付一次远端
// 往返（正是缓存要消除的成本），且远端真相仍由后台核对收敛，不会被掩盖。
func TestStat_UnverifiedRebuiltSynthesized(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/rebuilt.bin"
	inner := newFakeFS(nil) // 远端暂无该对象
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("localdata"), cache.StateUnverified)
	if err := pool.Commit(cache.Entry{Owner: "alice", Volume: "v", Path: p, Size: 9,
		State: cache.StateUnverified, Storage: 0, Rebuilt: true}); err != nil {
		t.Fatalf("标记 Rebuilt: %v", err)
	}

	e, err := f.Stat(context.Background(), p)
	if err != nil || e == nil {
		t.Fatalf("unverified && Rebuilt 必须合成元信息：Stat = %+v, %v", e, err)
	}
	if e.Size != 9 || e.IsDir {
		t.Fatalf("合成元信息 = %+v，期望 size=9", e)
	}
	if opens, stats, _, _ := inner.counts(); opens != 0 || stats != 0 {
		t.Fatalf("合成路径不得访问远端：opens=%d stats=%d", opens, stats)
	}
}

// TestStat_UnverifiedNotRebuiltPassesThrough 锁定 C-3 的**已知边界**（安全优先裁定）：
// 非 `Rebuilt` 的 unverified（side/清单代数不一致时的回滚降级态）Stat 仍透传远端。
//
// 为什么不合成：Stat 被存在性门消费（presign complete、配额 prev-size、备份预检）；这类
// 条目的远端通常从未有过该内容，合成本地存在性会让存在性门误判「远端有文件」，造成数据面
// 错误。矛盾只影响极罕见的回滚降级态，且会被后台核对（ttl_verify）按远端事实收敛。
func TestStat_UnverifiedNotRebuiltPassesThrough(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/downgraded.bin"
	inner := newFakeFS(nil)
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("localdata"), cache.StateUnverified)

	e, err := f.Stat(context.Background(), p)
	if err != nil || e != nil {
		t.Fatalf("非 Rebuilt 的 unverified 必须透传远端（此处不存在）：Stat = %+v, %v", e, err)
	}
	if _, stats, _, _ := inner.counts(); stats != 1 {
		t.Fatalf("透传路径应恰好访问远端一次：stats=%d", stats)
	}
}

// TestStat_CleanPassesThrough 锁定 C-3 的边界：`clean` 条目已由核对证明与远端一致，Stat
// 仍透传远端（不合成），避免把缓存元信息伪装成远端事实。
func TestStat_CleanPassesThrough(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/clean.bin"
	inner := newFakeFS(nil)
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("localdata"), cache.StateClean)

	e, err := f.Stat(context.Background(), p)
	if err != nil || e != nil {
		t.Fatalf("clean 必须透传远端（此处不存在）：Stat = %+v, %v", e, err)
	}
	if _, stats, _, _ := inner.counts(); stats != 1 {
		t.Fatalf("透传路径应恰好访问远端一次：stats=%d", stats)
	}
}

// TestStat_SynthesisRespectsPolicy 锁定复审安全 MEDIUM：只有策略**仍允许**缓存的路径才合成
// 元信息。否则一个「曾经缓存、现在被策略排除」的 awaiting_upload/Rebuilt 条目会让 Stat 报告本层
// 已不再服务的本地副本，存在性门（presign complete / 配额 / 备份预检）据此刻误判远端有文件。
func TestStat_SynthesisRespectsPolicy(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/blocked.bin"
	inner := newFakeFS(nil)
	pol := newPolicy(t, cache.PolicyRule{Match: "blocked", Action: cache.ActionNoCache, Priority: 10})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", Policy: pol})
	storeEntry(t, pool, p, []byte("localdata"), cache.StateUnverified)
	if err := pool.Commit(cache.Entry{Owner: "alice", Volume: "v", Path: p, Size: 9,
		State: cache.StateUnverified, Storage: 0, Rebuilt: true}); err != nil {
		t.Fatalf("标记 Rebuilt: %v", err)
	}

	e, err := f.Stat(context.Background(), p)
	if err != nil || e != nil {
		t.Fatalf("策略排除的路径不得合成存在性（必须透传远端）：Stat = %+v, %v", e, err)
	}
	if _, stats, _, _ := inner.counts(); stats != 1 {
		t.Fatalf("透传路径应恰好访问远端一次：stats=%d", stats)
	}
}

// 「已存在」时，同对象上的 unverified（前置失效）与 awaiting_upload（对象精确失效）都必须被
// 清掉——远端内容是另一份，任何本地副本都不能继续代表该对象。
func TestWriteIfAbsent_ExistsClearsUnverifiedAndAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.bin"
	inner := &absentCapableFS{
		writeRecordingFS: &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})},
		exists:           true,
	}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("unverified"), cache.StateUnverified)
	partRef := cache.EntryRef{Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 0, Off: 0, End: testWindow}}
	storeEntryRef(t, pool, partRef, []byte("pending"), cache.StateAwaitingUpload)

	written, err := f.WriteIfAbsent(context.Background(), p, strings.NewReader("payload"), 7, 0)
	if err != nil || written {
		t.Fatalf("WriteIfAbsent = (%v,%v)，期望 (false,nil)", written, err)
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("已存在分支必须清掉 unverified 条目：%+v", e)
	}
	if _, ok := pool.Lookup(partRef); ok {
		t.Fatal("已存在分支必须清掉同对象的 awaiting_upload 部分条目")
	}
	partPath := filepath.Join(pool.Root(0), filepath.FromSlash(partRef.LocalName()))
	if _, lerr := os.Lstat(partPath); !os.IsNotExist(lerr) {
		t.Fatalf("对象精确失效必须删除 awaiting_upload 物理文件：%v", lerr)
	}
}
