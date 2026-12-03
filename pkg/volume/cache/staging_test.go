// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// stagingRefFor 构造测试用 StagingRef（Owner 与 Path 首段一致）。
func stagingRefFor(path string) syncpkg.StagingRef {
	owner := path
	if before, _, ok := strings.Cut(path, "/"); ok {
		owner = before
	}
	return syncpkg.StagingRef{Owner: owner, Volume: "v", Path: path}
}

// TestStagingProvider_PathAndCommit 锁定主路径：分配 → 写入 → 提交后完整文件名出现、
// 条目为 clean、中间文件消失。
func TestStagingProvider_PathAndCommit(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	sp := cache.NewStagingProvider(pool)
	ref := stagingRefFor("o/user/a")

	staged, err := sp.StagingPath(context.Background(), ref)
	if err != nil {
		t.Fatalf("StagingPath: %v", err)
	}
	if !strings.Contains(staged, ".sproxy-staging.") || !strings.HasSuffix(staged, ".tmp") {
		t.Fatalf("中间文件命名必须带专属片段与后缀，got %q", staged)
	}
	if !strings.Contains(filepath.ToSlash(staged), "/.sproxy-staging/") {
		t.Fatalf("中间文件必须落在 staging 保留命名空间内，got %q", staged)
	}
	if info, statErr := os.Stat(staged); statErr != nil || info.Size() != 0 {
		t.Fatalf("StagingPath 必须创建空文件，info=%v err=%v", info, statErr)
	}
	// 转正前目标完整文件名不得存在。
	if _, statErr := os.Stat(filepath.Join(pool.Root(0), "v", "o", "user", "a")); !os.IsNotExist(statErr) {
		t.Fatalf("转正前完整文件名不得出现，err=%v", statErr)
	}

	const data = "hello staging"
	if werr := os.WriteFile(staged, []byte(data), 0o600); werr != nil {
		t.Fatalf("写 staging: %v", werr)
	}
	if cerr := sp.CommitStaging(context.Background(), ref, staged); cerr != nil {
		t.Fatalf("CommitStaging: %v", cerr)
	}

	if _, statErr := os.Stat(staged); !os.IsNotExist(statErr) {
		t.Fatalf("提交后中间文件必须消失，err=%v", statErr)
	}
	got, rerr := readLocal(t, pool, cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"})
	if rerr != nil {
		t.Fatalf("读转正文件: %v", rerr)
	}
	if got != data {
		t.Fatalf("转正内容 = %q，want %q", got, data)
	}
	e, ok := pool.Lookup(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"})
	if !ok {
		t.Fatal("提交后条目必须可命中")
	}
	if e.State != cache.StateClean {
		t.Fatalf("提交后状态 = %q，want clean", e.State)
	}
	if e.Size != int64(len(data)) {
		t.Fatalf("条目大小 = %d，want %d", e.Size, len(data))
	}
}

// TestStagingProvider_AbortRemovesFile 锁定放弃路径：文件删除、条目不产生。
func TestStagingProvider_AbortRemovesFile(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	sp := cache.NewStagingProvider(pool)
	ref := stagingRefFor("o/user/aborted")

	staged, err := sp.StagingPath(context.Background(), ref)
	if err != nil {
		t.Fatalf("StagingPath: %v", err)
	}
	if werr := os.WriteFile(staged, []byte("partial"), 0o600); werr != nil {
		t.Fatalf("写 staging: %v", werr)
	}
	if aerr := sp.AbortStaging(context.Background(), ref, staged); aerr != nil {
		t.Fatalf("AbortStaging: %v", aerr)
	}
	if _, statErr := os.Stat(staged); !os.IsNotExist(statErr) {
		t.Fatalf("放弃后中间文件必须消失，err=%v", statErr)
	}
	if _, ok := pool.Lookup(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/aborted"}); ok {
		t.Fatal("放弃后不得登记条目")
	}
	// 幂等：再次 Abort 仍成功。
	if aerr := sp.AbortStaging(context.Background(), ref, staged); aerr != nil {
		t.Fatalf("重复 AbortStaging 必须幂等: %v", aerr)
	}
}

// TestStagingProvider_CommitWithoutPendingAllocation 锁定「按路径形态恢复」：另一个
// 提供者实例（等价于进程重启后 pending 丢失）仍可提交。
func TestStagingProvider_CommitWithoutPendingAllocation(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	ref := stagingRefFor("o/user/resumed")
	staged, err := cache.NewStagingProvider(pool).StagingPath(context.Background(), ref)
	if err != nil {
		t.Fatalf("StagingPath: %v", err)
	}
	if werr := os.WriteFile(staged, []byte("resumed"), 0o600); werr != nil {
		t.Fatalf("写 staging: %v", werr)
	}
	if cerr := cache.NewStagingProvider(pool).CommitStaging(context.Background(), ref, staged); cerr != nil {
		t.Fatalf("无 pending 记录的提交必须按形态恢复: %v", cerr)
	}
	if got, rerr := readLocal(t, pool, cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/resumed"}); rerr != nil || got != "resumed" {
		t.Fatalf("转正内容 = %q err=%v", got, rerr)
	}
}

// TestStagingProvider_RejectsForeignPaths 锁定安全边界：只碰自己命名空间下的普通文件。
func TestStagingProvider_RejectsForeignPaths(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	sp := cache.NewStagingProvider(pool)
	ref := stagingRefFor("o/user/victim")

	// 用户内容（非 staging 路径）：Abort/Commit 都必须拒绝且不动文件。
	userFile := filepath.Join(pool.Root(0), "v", "o", "user", "victim")
	if err := os.MkdirAll(filepath.Dir(userFile), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if werr := os.WriteFile(userFile, []byte("keep me"), 0o600); werr != nil {
		t.Fatalf("写用户文件: %v", werr)
	}
	if aerr := sp.AbortStaging(context.Background(), ref, userFile); !errors.Is(aerr, cache.ErrStagingPathOutside) {
		t.Fatalf("越界 Abort 必须拒绝（ErrStagingPathOutside），got %v", aerr)
	}
	if cerr := sp.CommitStaging(context.Background(), ref, userFile); !errors.Is(cerr, cache.ErrStagingPathOutside) {
		t.Fatalf("越界 Commit 必须拒绝（ErrStagingPathOutside），got %v", cerr)
	}
	if b, rerr := os.ReadFile(userFile); rerr != nil || string(b) != "keep me" {
		t.Fatalf("越界操作不得改动用户文件，got %q err=%v", b, rerr)
	}

	// 相对路径同样拒绝。
	if aerr := sp.AbortStaging(context.Background(), ref, "o/user/x.sproxy-staging.abc.tmp"); !errors.Is(aerr, cache.ErrStagingPathOutside) {
		t.Fatalf("相对路径 Abort 必须拒绝，got %v", aerr)
	}

	// 形态像 staging（含片段与后缀）但**不在** `.sproxy-staging/` 保留命名空间内：拒绝
	// （否则 Abort 会删掉 user 树内的用户文件——命名空间段是第一道安全边界）。
	namespaceBypass := filepath.Join(pool.Root(0), "v", "o", "user", "evil.sproxy-staging.abc.tmp")
	if err := os.WriteFile(namespaceBypass, []byte("user data"), 0o600); err != nil {
		t.Fatalf("写命名空间外文件: %v", err)
	}
	if aerr := sp.AbortStaging(context.Background(), ref, namespaceBypass); !errors.Is(aerr, cache.ErrStagingPathOutside) {
		t.Fatalf("命名空间外的同名后缀文件必须拒绝，got %v", aerr)
	}
	if _, statErr := os.Stat(namespaceBypass); statErr != nil {
		t.Fatalf("命名空间外文件必须仍在，err=%v", statErr)
	}

	// 形态像 staging 但实为目录：拒绝删除。
	dirLike := filepath.Join(pool.Root(0), ".sproxy-staging", "o", "user", "d.sproxy-staging.abc.tmp")
	if err := os.MkdirAll(dirLike, 0o700); err != nil {
		t.Fatalf("MkdirAll 目录: %v", err)
	}
	if aerr := sp.AbortStaging(context.Background(), ref, dirLike); !errors.Is(aerr, cache.ErrStagingPathOutside) {
		t.Fatalf("目录不得被 AbortStaging 删除，got %v", aerr)
	}
	if _, statErr := os.Stat(dirLike); statErr != nil {
		t.Fatalf("目录必须仍在，err=%v", statErr)
	}
}

// TestStagingProvider_RejectsInvalidRef 锁定 ref 校验：缺 volume / 空 path / 穿越段都拒绝。
func TestStagingProvider_RejectsInvalidRef(t *testing.T) {
	t.Parallel()
	sp := cache.NewStagingProvider(newTestPool(t))
	cases := []struct {
		name string
		ref  syncpkg.StagingRef
	}{
		{"缺 volume", syncpkg.StagingRef{Owner: "o", Path: "o/user/a"}},
		{"空 path", syncpkg.StagingRef{Owner: "o", Volume: "v"}},
		{"穿越段", syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/../a"}},
		{"保留前缀", syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/.sproxy-staging/a"}},
	}
	for _, tc := range cases {
		if _, err := sp.StagingPath(context.Background(), tc.ref); err == nil {
			t.Fatalf("%s: StagingPath 必须拒绝非法 ref", tc.name)
		}
	}
}

// TestStagingProvider_CommitRefMismatchRejected 锁定同一 impl 内的身份一致性：拿 A 的
// 中间文件按 B 提交必须拒绝，且 A 的文件保持原状（仍可按 A 放弃）。
func TestStagingProvider_CommitRefMismatchRejected(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	sp := cache.NewStagingProvider(pool)
	refA := stagingRefFor("o/user/a")
	staged, err := sp.StagingPath(context.Background(), refA)
	if err != nil {
		t.Fatalf("StagingPath: %v", err)
	}
	if werr := os.WriteFile(staged, []byte("a"), 0o600); werr != nil {
		t.Fatalf("写 staging: %v", werr)
	}
	refB := stagingRefFor("o/user/b")
	if cerr := sp.CommitStaging(context.Background(), refB, staged); !errors.Is(cerr, cache.ErrInvalidRef) {
		t.Fatalf("按错误 ref 提交必须拒绝（ErrInvalidRef），got %v", cerr)
	}
	if _, statErr := os.Stat(staged); statErr != nil {
		t.Fatalf("被拒绝的提交不得动中间文件，err=%v", statErr)
	}
	if aerr := sp.AbortStaging(context.Background(), refA, staged); aerr != nil {
		t.Fatalf("仍可按原 ref 放弃: %v", aerr)
	}
}

// TestStagingProvider_ClosedPool 锁定关闭语义：池关闭后分配返回 ErrStagingClosed。
func TestStagingProvider_ClosedPool(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	sp := cache.NewStagingProvider(pool)
	if cerr := pool.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	if _, err := sp.StagingPath(context.Background(), stagingRefFor("o/user/a")); !errors.Is(err, cache.ErrStagingClosed) {
		t.Fatalf("关闭后 StagingPath 必须返回 ErrStagingClosed，got %v", err)
	}
	if err := sp.CommitStaging(context.Background(), stagingRefFor("o/user/a"), filepath.Join(pool.Root(0), ".sproxy-staging", "x.sproxy-staging.y.tmp")); !errors.Is(err, cache.ErrStagingClosed) {
		// 池关闭时按 ErrStagingClosed 拒绝（在路径解析之前）。
		t.Fatalf("关闭后 CommitStaging 必须返回 ErrStagingClosed，got %v", err)
	}
}

// TestStagingProvider_NilPool 锁定零值形态：nil 池返回实现（不 panic），调用返回错误。
func TestStagingProvider_NilPool(t *testing.T) {
	t.Parallel()
	sp := cache.NewStagingProvider(nil)
	if _, err := sp.StagingPath(context.Background(), stagingRefFor("o/user/a")); !errors.Is(err, cache.ErrStagingClosed) {
		t.Fatalf("nil 池必须返回 ErrStagingClosed，got %v", err)
	}
}

// TestStagingProvider_ConcurrentAllocations 锁定并发分配互不冲突（随机 nonce）且可各自收口。
func TestStagingProvider_ConcurrentAllocations(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	sp := cache.NewStagingProvider(pool)

	const n = 8
	paths := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			ref := stagingRefFor("o/user/f" + string(rune('a'+i)))
			p, err := sp.StagingPath(context.Background(), ref)
			if err != nil {
				t.Errorf("StagingPath(%d): %v", i, err)
				return
			}
			paths[i] = p
			if werr := os.WriteFile(p, []byte("x"), 0o600); werr != nil {
				t.Errorf("写 staging(%d): %v", i, werr)
			}
		})
	}
	wg.Wait()
	seen := make(map[string]struct{}, n)
	for i, p := range paths {
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			t.Fatalf("并发分配出现重复路径 %q", p)
		}
		seen[p] = struct{}{}
		if aerr := sp.AbortStaging(context.Background(), stagingRefFor("o/user/f"+string(rune('a'+i))), p); aerr != nil {
			t.Fatalf("AbortStaging(%d): %v", i, aerr)
		}
	}
}

// TestStagingProvider_RejectsNonCacheableBuckets 锁定内置排除：非 user 桶 / `.meta`
// sidecar 不得经 staging 转成缓存条目（否则绕过 CachedFS 策略层把内部数据落盘）。
func TestStagingProvider_RejectsNonCacheableBuckets(t *testing.T) {
	t.Parallel()
	sp := cache.NewStagingProvider(newTestPool(t))
	cases := []string{
		"o/meta/index",
		"o/trash/old",
		"o/user/a.meta", // sidecar 后缀
	}
	for _, p := range cases {
		ref := syncpkg.StagingRef{Owner: "o", Volume: "v", Path: p}
		if _, err := sp.StagingPath(context.Background(), ref); !errors.Is(err, cache.ErrInvalidRef) {
			t.Fatalf("%s: 非 user 桶/sidecar 必须拒绝分配（ErrInvalidRef），got %v", p, err)
		}
	}
	// user 桶正常放行。
	if _, err := sp.StagingPath(context.Background(), syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/ok"}); err != nil {
		t.Fatalf("user 桶必须放行: %v", err)
	}
}

// TestCachedFS_StagingProviderUsesVolumePolicy 锁定安全 MEDIUM-2：经 CachedFS 注入的 provider
// 必须使用**本卷真实策略**（EntryContext/规则），与 `CachedFS.cacheableRef` 同一判据。
func TestCachedFS_StagingProviderUsesVolumePolicy(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)

	// ① AbsoluteRuleProvider 的策略（默认 cache + 一条 nocache 规则）必须对 staging 生效。
	pol, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionCache,
		Rules:         []cache.PolicyRule{{Match: "^o/user/blocked/", Action: cache.ActionNoCache}},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	cfs, cerr := cache.NewCachedFS(&noopFS{}, pool, cache.FSOptions{Volume: "v", Policy: pol})
	if cerr != nil {
		t.Fatalf("NewCachedFS: %v", cerr)
	}
	sp := cfs.StagingProvider()
	if _, err := sp.StagingPath(context.Background(), syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/blocked/a"}); !errors.Is(err, cache.ErrInvalidRef) {
		t.Fatalf("用户规则 nocache 的路径必须拒绝分配，got %v", err)
	}
	if _, err := sp.StagingPath(context.Background(), syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/ok"}); err != nil {
		t.Fatalf("规则未命中的路径必须放行: %v", err)
	}

	// ② 私密卷且未允许 ⇒ 不分配（与 CachedFS 读写的 private 判定一致）。
	privCFS, perr := cache.NewCachedFS(&noopFS{}, pool, cache.FSOptions{
		Volume: "vp",
		Entry:  cache.EntryContext{Private: true},
	})
	if perr != nil {
		t.Fatalf("NewCachedFS(private): %v", perr)
	}
	if _, err := privCFS.StagingProvider().StagingPath(context.Background(), syncpkg.StagingRef{Owner: "o", Volume: "vp", Path: "o/user/secret"}); !errors.Is(err, cache.ErrInvalidRef) {
		t.Fatalf("私密卷未允许时不得分配 staging，got %v", err)
	}
}

// TestStagingProvider_DeclaredSizeGovernance 锁定安全 MEDIUM-1：声明大小参与事前上限与
// 转正校验；写入超过声明 / 超过 MaxEntryBytes ⇒ 拒绝且中间文件被清理、无条目。
func TestStagingProvider_DeclaredSizeGovernance(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	sp := cache.NewStagingProvider(pool)
	base := syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/declared"}

	// ① 声明大小超过单条目上限 ⇒ 分配即拒绝（不落任何文件）。
	tooBig := base
	tooBig.Size = 1<<20 + 1
	if _, err := sp.StagingPath(context.Background(), tooBig); !errors.Is(err, cache.ErrEntryTooLarge) {
		t.Fatalf("声明大小超上限必须事前拒绝（ErrEntryTooLarge），got %v", err)
	}

	// ② 声明 4 字节却写 5 字节 ⇒ 转正拒绝（ErrEntryTooLarge），文件消失、无条目。
	sized := base
	sized.Size = 4
	staged, err := sp.StagingPath(context.Background(), sized)
	if err != nil {
		t.Fatalf("StagingPath: %v", err)
	}
	if werr := os.WriteFile(staged, []byte("12345"), 0o600); werr != nil {
		t.Fatalf("写 staging: %v", werr)
	}
	if cerr := sp.CommitStaging(context.Background(), base, staged); !errors.Is(cerr, cache.ErrEntryTooLarge) {
		t.Fatalf("超过声明大小的提交必须拒绝，got %v", cerr)
	}
	if _, statErr := os.Stat(staged); !os.IsNotExist(statErr) {
		t.Fatalf("被拒绝的提交必须清理中间文件，err=%v", statErr)
	}
	if _, ok := pool.Lookup(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/declared"}); ok {
		t.Fatal("被拒绝的提交不得登记条目")
	}

	// ③ 实测超过 MaxEntryBytes（声明 <=0 未知）⇒ 同样拒绝并清理（建议顺手 I3 用例）。
	unknown := syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/huge"}
	big, err := sp.StagingPath(context.Background(), unknown)
	if err != nil {
		t.Fatalf("StagingPath(unknown): %v", err)
	}
	if werr := os.WriteFile(big, make([]byte, 1<<20+1), 0o600); werr != nil {
		t.Fatalf("写超大 staging: %v", werr)
	}
	if cerr := sp.CommitStaging(context.Background(), unknown, big); !errors.Is(cerr, cache.ErrEntryTooLarge) {
		t.Fatalf("超过单条目上限的提交必须拒绝，got %v", cerr)
	}
	if _, statErr := os.Stat(big); !os.IsNotExist(statErr) {
		t.Fatalf("超限提交必须清理中间文件，err=%v", statErr)
	}
	if _, ok := pool.Lookup(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/huge"}); ok {
		t.Fatal("超限提交不得登记条目")
	}
}

// TestStagingProvider_OwnerMismatchRejected 锁定判据对齐（MEDIUM-2 续）：Owner 与路径首段
// 不一致必须拒绝（与 CachedFS「Owner 由路径推导」同口径），不静默采信某一侧。
func TestStagingProvider_OwnerMismatchRejected(t *testing.T) {
	t.Parallel()
	sp := cache.NewStagingProvider(newTestPool(t))
	ref := syncpkg.StagingRef{Owner: "other", Volume: "v", Path: "o/user/a"}
	if _, err := sp.StagingPath(context.Background(), ref); !errors.Is(err, cache.ErrInvalidRef) {
		t.Fatalf("Owner 与路径首段不一致必须拒绝（ErrInvalidRef），got %v", err)
	}
	// 首尾空白不做归一（与 CachedFS 的 Validate 判据一致）⇒ 同样拒绝。
	spaced := syncpkg.StagingRef{Owner: "o", Volume: "v", Path: " o/user/a"}
	if _, err := sp.StagingPath(context.Background(), spaced); !errors.Is(err, cache.ErrInvalidRef) {
		t.Fatalf("含首空白段的路径必须拒绝，got %v", err)
	}
	// 一致则放行。
	if _, err := sp.StagingPath(context.Background(), syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/ok"}); err != nil {
		t.Fatalf("Owner 一致必须放行: %v", err)
	}
}

// TestStagingProvider_UnknownSizeUsesMinusOne 锁定未知大小与 MinBytes 规则的交互：未知
// 按 **-1** 参与策略判定（matchrule：size<0 时忽略体积区间 ⇒ 规则命中），不是「空文件(0)」
// （0 会因 0<MinBytes 而不命中）——与 `CachedFS.cacheableRef(p,-1)` 同口径。
func TestStagingProvider_UnknownSizeUsesMinusOne(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	// 仅「声明 >=100 字节」的路径可缓存；未知大小按 -1 ⇒ 忽略体积条件 ⇒ 可缓存。
	pol, err := cache.NewPolicy(cache.PolicyConfig{
		DefaultAction: cache.ActionNoCache,
		Rules:         []cache.PolicyRule{{Match: "^o/user/", MinBytes: 100, Action: cache.ActionCache}},
	}, cache.BuiltinContext{})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	cfs, cerr := cache.NewCachedFS(&noopFS{}, pool, cache.FSOptions{Volume: "v", Policy: pol})
	if cerr != nil {
		t.Fatalf("NewCachedFS: %v", cerr)
	}
	sp := cfs.StagingProvider()
	// 未知大小 ⇒ -1 ⇒ 忽略体积区间 ⇒ 命中 cache（若误用 0，0<100 ⇒ 拒绝）。
	if _, err := sp.StagingPath(context.Background(), syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/a"}); err != nil {
		t.Fatalf("未知大小必须按 -1 判定（忽略 MinBytes 区间），got %v", err)
	}
	// 已声明 5 字节（< 100）⇒ 不命中 ⇒ nocache。
	if _, err := sp.StagingPath(context.Background(), syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/a", Size: 5}); !errors.Is(err, cache.ErrInvalidRef) {
		t.Fatalf("小于 MinBytes 的声明大小必须被拒绝，got %v", err)
	}
	// 已声明 100 字节 ⇒ 命中。
	if _, err := sp.StagingPath(context.Background(), syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/a", Size: 100}); err != nil {
		t.Fatalf("满足 MinBytes 的声明大小必须放行: %v", err)
	}
}

// TestStagingProvider_ReservationReleased 锁定容量预留的收口（Minor：记账释放无测试）：
// 分配期声明大小计入池记账（Reserve 边界反证），Abort 后归零；Commit 后只按**实测**大小
// 记账（预留被消费而不是泄漏）。
func TestStagingProvider_ReservationReleased(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t) // 单盘 1 MiB
	sp := cache.NewStagingProvider(pool)

	sized := syncpkg.StagingRef{Owner: "o", Volume: "v", Path: "o/user/reserved", Size: testDiskMaxBytes}
	staged, err := sp.StagingPath(context.Background(), sized)
	if err != nil {
		t.Fatalf("StagingPath: %v", err)
	}
	// 分配即占满盘 ⇒ 再预检同尺寸必然失败（证明预留已记账，而不是只在转正时算）。
	if rerr := pool.Reserve(testDiskMaxBytes); !errors.Is(rerr, cache.ErrNoStorage) {
		t.Fatalf("分配期预留未生效（Reserve 应失败），got %v", rerr)
	}
	if aerr := sp.AbortStaging(context.Background(), sized, staged); aerr != nil {
		t.Fatalf("AbortStaging: %v", aerr)
	}
	if rerr := pool.Reserve(testDiskMaxBytes); rerr != nil {
		t.Fatalf("Abort 后预留必须归还，Reserve got %v", rerr)
	}

	// Commit：声明 1 MiB 但只写 1 字节 ⇒ 预留被消费，记账按实测大小（1 B）。
	staged2, err := sp.StagingPath(context.Background(), sized)
	if err != nil {
		t.Fatalf("StagingPath(2): %v", err)
	}
	if werr := os.WriteFile(staged2, []byte("x"), 0o600); werr != nil {
		t.Fatalf("写 staging: %v", werr)
	}
	if cerr := sp.CommitStaging(context.Background(), sized, staged2); cerr != nil {
		t.Fatalf("CommitStaging: %v", cerr)
	}
	if rerr := pool.Reserve(testDiskMaxBytes - 1); rerr != nil {
		t.Fatalf("Commit 后记账应只含实测 1 字节（预留已消费），Reserve(1MiB-1) got %v", rerr)
	}
}

// TestStagingProvider_RejectsOverlongName 锁定段名上限判据（与 Pool.BeginWrite 同口径）。
func TestStagingProvider_RejectsOverlongName(t *testing.T) {
	t.Parallel()
	sp := cache.NewStagingProvider(newTestPool(t))
	long := "o/user/" + strings.Repeat("x", 250)
	if _, err := sp.StagingPath(context.Background(), syncpkg.StagingRef{Owner: "o", Volume: "v", Path: long}); !errors.Is(err, cache.ErrLocalNameTooLong) {
		t.Fatalf("超长段名必须拒绝（ErrLocalNameTooLong），got %v", err)
	}
}

// TestCachedFS_StagingProviderHonorsRuntimeSwitch 锁定运行期开关语义：关闭后拒绝分配
// （消费方回退既有临时目录）、已分配中间文件的转正改为放弃（不留半成品缓存条目）。
func TestCachedFS_StagingProviderHonorsRuntimeSwitch(t *testing.T) {
	t.Parallel()
	pool := newTestPool(t)
	// 用一个恒未命中的最小 FS 构造 CachedFS（本用例只关心 StagingProvider 门控）。
	cfs, err := cache.NewCachedFS(&noopFS{}, pool, cache.FSOptions{Volume: "v"})
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}
	sp := cfs.StagingProvider()
	if sp == nil {
		t.Fatal("池非 nil 时 StagingProvider 必须非 nil")
	}
	ref := stagingRefFor("o/user/switched")

	// 开关开启：正常分配 + 提交。
	staged, serr := sp.StagingPath(context.Background(), ref)
	if serr != nil {
		t.Fatalf("开关开启时 StagingPath 必须成功: %v", serr)
	}
	if werr := os.WriteFile(staged, []byte("on"), 0o600); werr != nil {
		t.Fatalf("写 staging: %v", werr)
	}
	if cerr := sp.CommitStaging(context.Background(), ref, staged); cerr != nil {
		t.Fatalf("开关开启时 CommitStaging 必须成功: %v", cerr)
	}

	// 关闭开关：分配被拒。
	cfs.SetEnabled(false)
	if _, rerr := sp.StagingPath(context.Background(), stagingRefFor("o/user/off")); !errors.Is(rerr, cache.ErrStagingDisabled) {
		t.Fatalf("开关关闭后 StagingPath 必须返回 ErrStagingDisabled，got %v", rerr)
	}
	// 关闭前已分配的中间文件：Commit 改为放弃（返回 ErrStagingDisabled，文件被清、不建条目）。
	cfs.SetEnabled(true)
	offRef := stagingRefFor("o/user/pending-off")
	pend, perr := sp.StagingPath(context.Background(), offRef)
	if perr != nil {
		t.Fatalf("重新开启后 StagingPath: %v", perr)
	}
	if werr := os.WriteFile(pend, []byte("pending"), 0o600); werr != nil {
		t.Fatalf("写 staging: %v", werr)
	}
	cfs.SetEnabled(false)
	if cerr := sp.CommitStaging(context.Background(), offRef, pend); !errors.Is(cerr, cache.ErrStagingDisabled) {
		t.Fatalf("开关关闭后 CommitStaging 必须返回 ErrStagingDisabled，got %v", cerr)
	}
	if _, statErr := os.Stat(pend); !os.IsNotExist(statErr) {
		t.Fatalf("关闭时转正应放弃中间文件，err=%v", statErr)
	}
	if _, ok := pool.Lookup(cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/pending-off"}); ok {
		t.Fatal("关闭时不得产生缓存条目")
	}
}

// TestCachedFS_NilPoolStagingProvider 锁定未开缓存：StagingProvider 返回 nil（不注入）。
func TestCachedFS_NilPoolStagingProvider(t *testing.T) {
	t.Parallel()
	cfs, err := cache.NewCachedFS(&noopFS{}, nil, cache.FSOptions{Volume: "v"})
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}
	if sp := cfs.StagingProvider(); sp != nil {
		t.Fatalf("pool nil 时 StagingProvider 必须为 nil，got %T", sp)
	}
}

// noopFS 是恒未命中的最小 sync.FS（仅满足 CachedFS 构造）。
type noopFS struct{}

func (n *noopFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) { return nil, nil }
func (n *noopFS) Stat(context.Context, string) (*syncpkg.Entry, error)     { return nil, nil }
func (n *noopFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return nil, os.ErrNotExist
}
func (n *noopFS) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return nil
}
func (n *noopFS) Rename(context.Context, string, string) error { return nil }
func (n *noopFS) Delete(context.Context, string) error         { return nil }
func (n *noopFS) MakeDir(context.Context, string) error        { return nil }

// _ 保证别名可用（cache.StagingRef 与 sync.StagingRef 是同一类型）。
var _ syncpkg.StagingRef = cache.StagingRef{}

// TestStaging_AbortPrunesEmptyParentDirs 锁定 staging 中间文件清理后**不留空壳目录**。
//
// 生产取证（2026-12-03）：`.sproxy-staging` **33 个目录 / 0 个文件** —— 每次上传结束把中间
// 文件 rename/删掉后，8–17 层的目录链全留着。
func TestStaging_AbortPrunesEmptyParentDirs(t *testing.T) {
	t.Parallel()
	p := newTestPool(t)
	prov := cache.NewStagingProvider(p)
	ref := syncpkg.StagingRef{
		Owner: "o", Volume: "v", Path: "o/user/c1/c2/c3/blob.bin", Size: 8,
	}
	path, err := prov.StagingPath(context.Background(), ref)
	if err != nil {
		t.Fatalf("StagingPath: %v", err)
	}
	if werr := os.WriteFile(path, []byte("12345678"), 0o600); werr != nil {
		t.Fatalf("写中间文件: %v", werr)
	}
	dir := filepath.Dir(path)
	if _, serr := os.Stat(dir); serr != nil {
		t.Fatalf("分配后目录应存在: %v", serr)
	}
	if aerr := prov.AbortStaging(context.Background(), ref, path); aerr != nil {
		t.Fatalf("AbortStaging: %v", aerr)
	}
	if _, serr := os.Stat(dir); !os.IsNotExist(serr) {
		t.Fatalf("中间文件删除后空目录应被清理: %v", serr)
	}
	// 命名空间根必须保留（staging 目录本身是保留前缀结构）。
	nsDir := filepath.Join(p.Root(0), ".sproxy-staging")
	if _, serr := os.Stat(nsDir); serr != nil {
		t.Fatalf("不得删除 .sproxy-staging 根: %v", serr)
	}
}
