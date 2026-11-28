// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// volume_cache_recover_test.go 钉住任务 14 的装配接线：
//   - 无池/无卷视图/nil wiring ⇒ 不注册恢复入口（不空转）；
//   - `local_only` 条目经**卷视图**反向上传（这里以 stub 视图代表完整用户视图）；
//   - 补传幂等 Stat 必须**绕过** `CachedFS.Stat` 的 local_only 元信息合成
//     （否则判定恒「远端一致」⇒ 永不真正上传）。

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// recoverViewsStub 是 cacheVerifyViews 的替身（固定返回同一卷视图，忽略卷名）。
type recoverViewsStub struct{ fs syncpkg.FS }

func (s recoverViewsStub) VolumeView(string, registry.ViewUse) (syncpkg.FS, bool) {
	if s.fs == nil {
		return nil, false
	}
	return s.fs, true
}

var _ cacheVerifyViews = recoverViewsStub{}

// TestCacheRecoverLegacies_NilSafe 无池/无视图 ⇒ nil（装配层不注册空恢复入口）。
func TestCacheRecoverLegacies_NilSafe(t *testing.T) {
	t.Parallel()
	var nilWiring *cacheWiring
	if got := nilWiring.cacheRecoverLegacies(recoverViewsStub{fs: &extFS{files: map[string]string{}}}); got != nil {
		t.Fatalf("nil wiring 应返回 nil，got %d 项", len(got))
	}
	w := newCacheWiringFixture(t, nil)
	if got := w.cacheRecoverLegacies(nil); got != nil {
		t.Fatalf("无卷视图应返回 nil，got %d 项", len(got))
	}
}

// TestCacheRecoverLegacy_UploadsLocalOnlyThroughView 待补传条目经视图写回远端并转 clean。
func TestCacheRecoverLegacy_UploadsLocalOnlyThroughView(t *testing.T) {
	t.Parallel()
	w := newCacheWiringFixture(t, nil)
	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	const path = "alice/user/a.bin"
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: path}
	storeCacheLocalOnly(t, pool, ref, []byte("payload"))

	raw := &extFS{files: map[string]string{}}
	legacies := w.cacheRecoverLegacies(recoverViewsStub{fs: raw})
	if len(legacies) != 1 || legacies[0].Kind != "cache" {
		t.Fatalf("应注册唯一的 cache 恢复入口，got %+v", legacies)
	}
	n, err := legacies[0].Recover(t.Context())
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if raw.files[path] != "payload" {
		t.Fatalf("远端内容 = %q，want payload", raw.files[path])
	}
	if e, ok := pool.Lookup(ref); !ok || e.State != cache.StateClean {
		t.Fatalf("补传成功后应转 clean，got state=%q ok=%v", e.State, ok)
	}
}

// TestCacheRecoverStat_BypassesLocalOnlySynthesis 补传幂等 Stat 必须看远端真实事实。
//
// `CachedFS.Stat` 对 local_only 返回本地大小（本节点可见性合成）；若补传 Stat 走它，
// 「远端已一致」判定恒真 ⇒ 永不真正上传（数据只留在本地）。这里同时断言两个事实：
// 装饰器确实会合成，而 cacheRecoverStat 下探到原始远端后判定为不存在。
func TestCacheRecoverStat_BypassesLocalOnlySynthesis(t *testing.T) {
	t.Parallel()
	w, cfs := newCacheOpsFixture(t, nil)
	pool := w.pool(cacheWiringTestPool)
	if pool == nil {
		t.Fatal("缓存池未打开")
	}
	const path = "alice/user/only-local.bin"
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: path}
	storeCacheLocalOnly(t, pool, ref, []byte("locals"))

	if e, err := cfs.Stat(t.Context(), path); err != nil || e == nil || e.Size != int64(len("locals")) {
		t.Fatalf("前置：CachedFS.Stat 应合成 local_only 元信息，e=%+v err=%v", e, err)
	}
	stat := cacheRecoverStat(cfs)
	if _, _, err := stat(t.Context(), "ext", path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("补传 Stat 必须绕过缓存合成并判定远端不存在，got %v", err)
	}
}

// TestCloseAtSizeReader_ClosesAtDeclaredSize 锁定句柄提前关闭：读满声明字节即关闭
// （Windows 上装饰链转正需要目标无打开句柄，见 volume_cache_recover.go 文件头）。
func TestCloseAtSizeReader_ClosesAtDeclaredSize(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "src.bin")
	if err := os.WriteFile(path, []byte("abcdef"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := &closeAtSizeReader{f: f, remaining: 4}
	buf := make([]byte, 8)
	n, rerr := io.ReadFull(r, buf[:4])
	if n != 4 || rerr != nil {
		t.Fatalf("读前 4 字节 n=%d err=%v", n, rerr)
	}
	if !r.closed {
		t.Fatal("读满声明大小后应立即关闭句柄")
	}
	// 关闭后继续读返回 EOF（不把剩余 2 字节交给 inner——声明大小是远端对象应有的长度）。
	if _, eof := r.Read(buf); !errors.Is(eof, io.EOF) {
		t.Fatalf("关闭后应返回 EOF，got %v", eof)
	}
	if cerr := r.Close(); cerr != nil {
		t.Fatalf("重复 Close 应幂等，got %v", cerr)
	}
}

// TestCloseAtSizeReader_EOFCloses 源提前 EOF 也关闭句柄（不泄漏）。
func TestCloseAtSizeReader_EOFCloses(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "short.bin")
	if err := os.WriteFile(path, []byte("ab"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := &closeAtSizeReader{f: f, remaining: 10}
	buf := make([]byte, 8)
	// os.File 的短读即 EOF 信号（返回 n=2 且 err=nil）；句柄必须随之关闭。
	n, rerr := r.Read(buf)
	if n != 2 || rerr != nil {
		t.Fatalf("短读应返回 n=2 err=nil，got n=%d err=%v", n, rerr)
	}
	if !r.closed {
		t.Fatal("短读（EOF 前兆）后应立即关闭句柄")
	}
	if _, eof := r.Read(buf); !errors.Is(eof, io.EOF) {
		t.Fatalf("关闭后应返回 EOF，got %v", eof)
	}
}

// TestCloseAtSizeReader_EmptyFileEOFsWithoutSpin 空文件（声明大小 0）必须返回 EOF 而不是
// (0,nil)——后者会让 io.Copy 空转（永远无进展）。
func TestCloseAtSizeReader_EmptyFileEOFsWithoutSpin(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "empty.bin")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := &closeAtSizeReader{f: f, remaining: 0}
	if n, rerr := r.Read(make([]byte, 4)); n != 0 || !errors.Is(rerr, io.EOF) {
		t.Fatalf("声明大小 0 应立即 EOF，got n=%d err=%v", n, rerr)
	}
	if !r.closed {
		t.Fatal("空文件读后应关闭句柄")
	}
}
