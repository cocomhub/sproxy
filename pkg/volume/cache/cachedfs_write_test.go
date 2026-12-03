// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

// cachedfs_write_test.go 钉住同步写穿（tee 双写）与 `WriteIfAbsent` 的对外语义（设计 §8.3/§8.4）：
//
//  1. 成功路径：上传与本地落盘同时消费输入，远端成功且本地完整 ⇒ 本地转正为 clean 条目；
//  2. 本地侧失败（写满单条目上限即 ENOSPC 的等价形态）：**不中断**远端流，远端成功即返回
//     nil，不产生缓存条目；
//  3. 远端失败但本地已完整 ⇒ 保留 awaiting_upload（可读、供补传），原样返回远端错误；
//  4. 一旦开始消费输入，失败后**绝不**回退直传（内层只被调用一次）；
//  5. 内层「只读一部分就返回成功」的异常实现不得把截断内容落成缓存条目；
//  6. fail-open 只发生在尚未消费输入时（策略 nocache / 容量预检失败）；
//  7. `WriteIfAbsent` 先探测能力：底层未实现 ⇒ ErrUnsupported 且**不消费 reader**；
//     已存在 ⇒ (false, nil) 且本地副本以远端为准转 clean；
//  8. `WriteFromStagedPath` 复制已暂存文件并写穿，维持 staging 文件只读契约；
//  9. 覆盖写成功后同一路径读到新内容（旧条目已失效）。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	stdfs "io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// writeRecordingFS 在 fakeFS 之上记录写调用次数与最后一次收到的完整内容；writeErr 非空时
// 在**读完全部输入之后**返回该错误（模拟「远端收完才失败」）。
type writeRecordingFS struct {
	*fakeFS
	wmu      sync.Mutex
	calls    int
	last     []byte
	writeErr error
}

func (f *writeRecordingFS) WriteFile(_ context.Context, _ syncpkg.LogicalKey, p string, r io.Reader, _, _ int64) error {
	data, rerr := io.ReadAll(r)
	f.wmu.Lock()
	f.calls++
	f.last = data
	f.wmu.Unlock()
	if rerr != nil {
		return rerr
	}
	if f.writeErr != nil {
		return f.writeErr
	}
	f.mu.Lock()
	f.files[p] = data
	f.mu.Unlock()
	return nil
}

// snapshot 返回写调用次数与最后一次收到的内容（字符串便于断言）。
func (f *writeRecordingFS) snapshot() (int, string) {
	f.wmu.Lock()
	defer f.wmu.Unlock()
	return f.calls, string(f.last)
}

// errRemoteWriteFailed 是测试用的远端写失败哨兵（inner 返回它，断言错误原样透传）。
var errRemoteWriteFailed = errors.New("远端写失败")

// absentCapableFS 在 fakeFS 之上实现 sync.WriteIfAbsent（记录调用与内容，可配置已存在）。
type absentCapableFS struct {
	*writeRecordingFS
	am        sync.Mutex
	absentHit int
	exists    bool
	// noConsume 为真时**不读输入流**就返回已存在（模拟目标检查在消费前完成的实现）。
	noConsume bool
}

func (f *absentCapableFS) WriteIfAbsent(_ context.Context, p string, r io.Reader, _, _ int64) (bool, error) {
	if f.noConsume {
		f.am.Lock()
		f.absentHit++
		f.am.Unlock()
		return false, nil
	}
	data, rerr := io.ReadAll(r)
	f.am.Lock()
	f.absentHit++
	f.am.Unlock()
	if rerr != nil {
		return false, rerr
	}
	if f.exists {
		return false, nil
	}
	f.mu.Lock()
	f.files[p] = data
	f.mu.Unlock()
	return true, nil
}

func (f *absentCapableFS) absentCalls() int {
	f.am.Lock()
	defer f.am.Unlock()
	return f.absentHit
}

// stagedCapableFS 在 fakeFS 之上实现 sync.StagedPathReuse（记录 stagedPath 是否保持可读）。
type stagedCapableFS struct {
	*fakeFS
	stagedPath     string
	stagedReadable bool
	writeErr       error
	received       string
}

func (f *stagedCapableFS) WriteFromStagedPath(_ context.Context, relPath, stagedPath string, _, _ int64) error {
	data, err := os.ReadFile(stagedPath)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.files[relPath] = data
	f.mu.Unlock()
	f.stagedPath = stagedPath
	f.stagedReadable = true
	f.received = string(data)
	return f.writeErr
}

// sha256HexStr 返回字符串的 sha256 hex（与实现同口径，供 hash 断言）。
func sha256HexStr(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// entriesOf 取 pool 中某路径的完整条目（ok=false 表示不存在）。
func entriesOf(t *testing.T, pool *cache.Pool, p string) (cache.Entry, bool) {
	t.Helper()
	return pool.Lookup(wholeRef(p))
}

// loopbackRSTError 在 127.0.0.1 上制造一次**真实 TCP RST**，返回客户端观察到的错误。
//
// 为什么必须用真实 socket 错误做测试输入：Windows 的 Go syscall 把 `ECONNRESET` 映射成伪值
// （536870935），真实 RST 的 errno 是 `WSAECONNRESET`=10054 —— 「包裹 syscall.ECONNRESET」
// 的测试在 Windows 上是**假绿**（分类函数按平台真实 errno 判定）。本助手在 Windows/Linux
// 都产生平台真实错误（服务端 `SetLinger(0)` 后 close ⇒ 内核发 RST）。
//
// 返回的错误必须是 errno（而非超时）：否则用例会走 `net.Error.Timeout()` 分支，测不到平台
// errno 判定。若某平台无法在限定轮次内观察到 RST，用例失败并提示平台局限（不静默跳过）。
//
// 平台差异：Linux 上服务端 Accept 后立即 `SetLinger(0)`+`Close`，可能在三次握手刚完成时就发出
// RST，导致**客户端 `net.Dial` 本身**即失败（`connection reset by peer`）。该错误仍携带平台
// errno，正是被测的瞬时网络错误输入，按正常路径返回；并非环境故障（只有监听失败才是环境问题）。
func loopbackRSTError(t *testing.T) error {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("监听 loopback: %v", err)
	}
	defer func() { _ = ln.Close() }()
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		c, aerr := ln.Accept()
		if aerr != nil {
			return
		}
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetLinger(0) // close 时发 RST 而不是 FIN
		}
		_ = c.Close()
	}()
	conn, derr := net.Dial("tcp", ln.Addr().String())
	if derr != nil {
		// Linux 上 dial 本身可能拿到 RST（见函数注释）：该 errno 同样是平台真实的瞬时网络
		// 错误，正是被测输入。先关监听解除 Accept 阻塞、等 goroutine 收尾，再交给统一断言。
		_ = ln.Close()
		<-accepted
		return assertRSTError(t, derr)
	}
	defer func() { _ = conn.Close() }()
	<-accepted
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	for range 64 {
		if _, werr := conn.Write([]byte("x")); werr != nil {
			return assertRSTError(t, werr)
		}
		if _, rerr := conn.Read(make([]byte, 1)); rerr != nil {
			return assertRSTError(t, rerr)
		}
	}
	t.Fatal("未能在限定轮次内观察到 loopback RST（平台局限：请确认该平台会对 SetLinger(0)+close 发 RST）")
	return nil
}

// assertRSTError 断言 err 是平台真实的「连接重置」errno（而非超时/取消），并返回它。
func assertRSTError(t *testing.T, err error) error {
	t.Helper()
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatalf("观察到的是超时而非 RST（测不到平台 errno 判定）：%v", err)
	}
	if _, ok := errors.AsType[syscall.Errno](err); !ok {
		t.Fatalf("loopback RST 错误不含 errno（无法验证平台判定）：%v", err)
	}
	return err
}

// storeEntry 直接在一次写事务里落一条指定状态的完整条目（构造 awaiting_upload 等前置状态）。
func storeEntry(t *testing.T, pool *cache.Pool, p string, data []byte, state cache.State) {
	t.Helper()
	storeEntryRef(t, pool, wholeRef(p), data, state)
}

// storeEntryRef 是 storeEntry 的任意身份版本（部分条目前置状态用）。
func storeEntryRef(t *testing.T, pool *cache.Pool, ref cache.EntryRef, data []byte, state cache.State) {
	t.Helper()
	h, err := pool.BeginWrite(ref, int64(len(data)))
	if err != nil {
		t.Fatalf("BeginWrite(%q): %v", ref.LocalName(), err)
	}
	if _, werr := h.Write(data); werr != nil {
		t.Fatalf("Write(%q): %v", ref.LocalName(), werr)
	}
	if cerr := h.Commit(int64(len(data)), state); cerr != nil {
		t.Fatalf("Commit(%q): %v", ref.LocalName(), cerr)
	}
}

// assertNoStagingFiles 断言盘根下没有残留的 write-transaction 中间文件
// （`.sproxy-staging/` 目录本身可能留下，但其中不得再有 `.sproxy-staging.<nonce>.tmp`）。
func assertNoStagingFiles(t *testing.T, pool *cache.Pool) {
	t.Helper()
	root := pool.Root(0)
	if root == "" {
		t.Fatal("测试池缺少盘 0")
	}
	var leftovers []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, werr error) error {
		if werr != nil {
			return nil // 目录被并发清理：忽略
		}
		if !d.IsDir() && strings.Contains(d.Name(), ".sproxy-staging.") {
			leftovers = append(leftovers, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("遍历缓存盘 %q: %v", root, err)
	}
	if len(leftovers) > 0 {
		t.Fatalf("staging 中间文件残留: %v", leftovers)
	}
}

// TestWriteFile_TeeProducesCleanEntry 锁定正常写穿：远端与本地同时消费同一输入，成功后转 clean。
func TestWriteFile_TeeProducesCleanEntry(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	calls, got := inner.snapshot()
	if calls != 1 || got != "payload" {
		t.Fatalf("inner 收到 calls=%d data=%q", calls, got)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateClean || e.Size != 7 {
		t.Fatalf("写穿成功后应落 clean 条目：%+v ok=%v", e, ok)
	}
	// 远端内容与缓存一致：读命中本地（不再回源）。
	if s := readAll(t, f, p); s != "payload" {
		t.Fatalf("读 = %q", s)
	}
}

// TestWriteFile_LocalFails_RemoteStillCompletes 锁定容错 tee：本地写失败（这里用超单条目上限
// 触发 ENOSPC 等价的本地拒绝）不中断远端，返回值 nil，且不产生缓存条目。
func TestWriteFile_LocalFails_RemoteStillCompletes(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	body := strings.Repeat("x", 64)
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})}
	// 派生的声明大小恰好通过预检，但实际写入量超过「声明大小 + 盘剩余额度」的硬上限 ⇒
	// WriteHandle.Write 中途返回 ErrEntryTooLarge（本地盘拒绝，与 ENOSPC 同一失败形态）。
	pool := newCachePool(t, 8)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader(body), 4, 0)
	if err != nil {
		t.Fatalf("本地失败不得中断远端，got %v", err)
	}
	calls, got := inner.snapshot()
	if calls != 1 || got != body {
		t.Fatalf("远端应收到完整内容：calls=%d len=%d", calls, len(got))
	}
	if _, ok := entriesOf(t, pool, p); ok {
		t.Fatal("本地未完整时不得留下缓存条目")
	}
}

// TestWriteFile_RemoteFails_LocalCompleteBecomesAwaitingUpload 锁定：远端失败但本地完整 ⇒
// awaiting_upload（可读、供补传），原样返回远端错误。远端错误用**真实 loopback RST**（不是包裹
// 同一 errno 常量），确保平台判定链（Windows WSAECONNRESET / Unix ECONNRESET）真的被走到。
func TestWriteFile_RemoteFails_LocalCompleteBecomesAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	rst := loopbackRSTError(t)
	inner := &writeRecordingFS{
		fakeFS:   newFakeFS(map[string][]byte{}),
		writeErr: rst,
	}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0)
	if err != rst {
		t.Fatalf("应原样返回远端错误，got %v", err)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("远端失败且本地完整应交待补传：%+v ok=%v", e, ok)
	}
	// 本节点仍需可见（Stat 合成），且读得到本地副本。
	if s := readAll(t, f, p); s != "payload" {
		t.Fatalf("awaiting_upload 应可读，got %q", s)
	}
}

// TestWriteFile_NoFallbackAfterConsumed 锁定：远端中途失败后**不得**把已消费的 reader 再交给
// inner（回退只会写出截断内容），且本地不完整时不留下条目。
func TestWriteFile_NoFallbackAfterConsumed(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &partialReadFailFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0)
	if !errors.Is(err, errRemoteWriteFailed) {
		t.Fatalf("应返回远端错误，got %v", err)
	}
	if n := inner.writeCalls(); n != 1 {
		t.Fatalf("已消费输入后不得回退直传：inner.WriteFile 调用次数 = %d", n)
	}
	if _, ok := entriesOf(t, pool, p); ok {
		t.Fatal("本地未完整（源仅被部分消费）时不得留下条目")
	}
}

// partialReadFailFS 只读一小段源就返回错误（模拟远端中途失败）。
type partialReadFailFS struct {
	*fakeFS
	n atomic.Int64
}

func (f *partialReadFailFS) WriteFile(_ context.Context, _ syncpkg.LogicalKey, _ string, r io.Reader, _, _ int64) error {
	f.n.Add(1)
	if _, err := io.ReadFull(r, make([]byte, 2)); err != nil {
		return err
	}
	return errRemoteWriteFailed
}

func (f *partialReadFailFS) writeCalls() int { return int(f.n.Load()) }

// TestWriteFile_ShortReaderDoesNotCommit 锁定：inner 只读一部分就返回成功（异常实现）时，
// 不得把截断内容落成 clean 条目（本地未读到 EOF / 未写满声明大小 ⇒ 不完整）。
func TestWriteFile_ShortReaderDoesNotCommit(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &shortConsumeFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, ok := entriesOf(t, pool, p); ok {
		t.Fatal("源未被读到底时不得提交缓存条目（防截断内容被当作完整副本）")
	}
}

// shortConsumeFS 只读 2 字节即返回成功（远端失责），用于验证本地完整性判据。
type shortConsumeFS struct{ *fakeFS }

func (f *shortConsumeFS) WriteFile(_ context.Context, _ syncpkg.LogicalKey, _ string, r io.Reader, _, _ int64) error {
	_, _ = io.ReadFull(r, make([]byte, 2))
	return nil
}

// TestWriteFile_PolicyNoCachePassesThrough 锁定 fail-open：策略 nocache 时不进入写穿（不消费
// 本地），直传 inner 且不产生条目。
func TestWriteFile_PolicyNoCachePassesThrough(t *testing.T) {
	t.Parallel()
	const p = "alice/meta/docs/a.txt" // 非 user 桶 ⇒ 内置规则排除
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if calls, got := inner.snapshot(); calls != 1 || got != "payload" {
		t.Fatalf("nocache 应直传：calls=%d data=%q", calls, got)
	}
	if _, ok := entriesOf(t, pool, p); ok {
		t.Fatal("nocache 路径不得产生缓存条目")
	}
}

// TestWriteIfAbsent_Unsupported_DoesNotConsumeReader 锁定能力探测顺序：底层未实现时立即
// 返回 ErrUnsupported，且不得消费 reader（否则回落分支拿到已耗尽的流）。
func TestWriteIfAbsent_Unsupported_DoesNotConsumeReader(t *testing.T) {
	t.Parallel()
	inner := newFakeFS(nil) // 未实现 WriteIfAbsent
	f := mustCachedFS(t, inner, newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
	pr := &probeReader{}
	written, err := f.WriteIfAbsent(t.Context(), "alice/user/a", pr, 3, 0)
	if !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("应返回 ErrUnsupported，got %v", err)
	}
	if written {
		t.Fatal("未实现时不得报告已写入")
	}
	if pr.read {
		t.Fatal("未实现 WriteIfAbsent 时不得消费 reader")
	}
}

// TestWriteIfAbsent_TeeProducesCleanEntry 锁定已实现能力的写穿：内层喂完整内容，本地转 clean。
func TestWriteIfAbsent_TeeProducesCleanEntry(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &absentCapableFS{writeRecordingFS: &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})}}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	written, err := f.WriteIfAbsent(t.Context(), p, strings.NewReader("payload"), 7, 0)
	if err != nil || !written {
		t.Fatalf("WriteIfAbsent = (%v,%v)", written, err)
	}
	if inner.absentCalls() != 1 {
		t.Fatalf("内层 WriteIfAbsent 应被调用一次：%d", inner.absentCalls())
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateClean || e.Size != 7 {
		t.Fatalf("应落 clean 条目：%+v ok=%v", e, ok)
	}
}

// TestWriteIfAbsent_ExistsDoesNotPoisonCache 锁定 C1 缓存投毒闭口：inner 返回 (false,nil)
// （目标已存在）时**不得**把「调用方本次要写的字节」转正为本地 clean——`pkg/cloud` 的
// `idempotentMatch` 会读回目标卷，命中该条目就会把真实冲突误判为已交付成功（W1/W3 保护绕过）。
func TestWriteIfAbsent_ExistsDoesNotPoisonCache(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &absentCapableFS{
		writeRecordingFS: &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})},
		exists:           true,
	}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	written, err := f.WriteIfAbsent(t.Context(), p, strings.NewReader("payload"), 7, 0)
	if err != nil || written {
		t.Fatalf("已存在应返回 (false,nil)，got (%v,%v)", written, err)
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("目标已存在时不得转正本地副本（缓存投毒）：%+v", e)
	}
}

// TestWriteIfAbsent_ExistsNoConsumeClearsStaging 锁定 C1 另一形态：inner 未消费输入就返回
// 已存在 ⇒ 不留条目、不留 staging 中间文件。
func TestWriteIfAbsent_ExistsNoConsumeClearsStaging(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &absentCapableFS{
		writeRecordingFS: &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})},
		noConsume:        true,
	}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	written, err := f.WriteIfAbsent(t.Context(), p, strings.NewReader("payload"), 7, 0)
	if err != nil || written {
		t.Fatalf("WriteIfAbsent = (%v,%v)", written, err)
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("不得留下条目：%+v", e)
	}
	assertNoStagingFiles(t, pool)
}

// TestWriteIfAbsent_UnsupportedKeepsExistingEntry 锁定：未实现能力时即使调用方传了
// reader，缓存也不被改动（不得因探测失败而失效既有条目）。
func TestWriteIfAbsent_UnsupportedKeepsExistingEntry(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("old")})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	if got := readAll(t, f, p); got != "old" {
		t.Fatalf("前置读取 = %q", got)
	}
	if _, err := f.WriteIfAbsent(t.Context(), p, &probeReader{}, 1, 0); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("应返回 ErrUnsupported，got %v", err)
	}
	if _, ok := entriesOf(t, pool, p); !ok {
		t.Fatal("能力探测失败不得失效既有缓存条目")
	}
}

// TestWriteFromStagedPath_TeeCopiesAndCleans 锁定 staged 写穿：复制 staged 文件进缓存并写穿，
// 远端成功转 clean，且 staging 文件保持可读（只读契约）。
func TestWriteFromStagedPath_TeeCopiesAndCleans(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	stagedPath := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(stagedPath, []byte("payload"), 0o600); err != nil {
		t.Fatalf("写 staging: %v", err)
	}
	inner := &stagedCapableFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if err := f.WriteFromStagedPath(t.Context(), p, stagedPath, 7, 0); err != nil {
		t.Fatalf("WriteFromStagedPath: %v", err)
	}
	if !inner.stagedReadable || inner.stagedPath != stagedPath {
		t.Fatalf("inner 应收到同一 stagedPath：%q", inner.stagedPath)
	}
	if _, err := os.Stat(stagedPath); err != nil {
		t.Fatalf("staging 文件应仍然存在（只读契约）：%v", err)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateClean || e.Size != 7 {
		t.Fatalf("staged 写穿成功后应落 clean 条目：%+v ok=%v", e, ok)
	}
	// I1（任务 15 审查）：staged 通道必须把内容**回填进缓存**（不只是登记记录）——
	// 读侧命中时拿到的就是这次写入的字节。
	if got, rerr := readLocal(t, pool, cache.EntryRef{Owner: "alice", Volume: "v", Path: p}); rerr != nil || got != "payload" {
		t.Fatalf("staged 写穿必须回填缓存内容：got=%q err=%v", got, rerr)
	}
}

// TestWriteFile_ContextCanceledAborts 锁定 I1：ctx 取消不是远端故障 ⇒ 不落 awaiting_upload。
func TestWriteFile_ContextCanceledAborts(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{}), writeErr: context.Canceled}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("应返回 ctx 取消，got %v", err)
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("ctx 取消不得留下 awaiting_upload 幽灵条目：%+v", e)
	}
	assertNoStagingFiles(t, pool)
}

// TestWriteFile_PermanentErrorAborts 锁定 I1：权限/配额等永久拒绝不得转 awaiting_upload。
func TestWriteFile_PermanentErrorAborts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
	}{
		{"permission", stdfs.ErrPermission},
		{"quota", errors.New("quota exceeded")},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			const p = "alice/user/docs/a.txt"
			inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{}), writeErr: c.err}
			pool := newCachePool(t, 1<<20)
			f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

			if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0); !errors.Is(err, c.err) {
				t.Fatalf("应原样返回错误，got %v", err)
			}
			if e, ok := entriesOf(t, pool, p); ok {
				t.Fatalf("永久错误不得留下 awaiting_upload 幽灵条目：%+v", e)
			}
			assertNoStagingFiles(t, pool)
		})
	}
}

// TestWriteFile_TransientNetworkErrorKeepsAwaitingUpload 锁定 I1 的正向分支的**包装形态**：
// 真实 loopback RST 被上层 `fmt.Errorf` 包装后仍应被识别为瞬时（`errors.As` 链穿透包装），
// 完整本地副本保留为 awaiting_upload。
func TestWriteFile_TransientNetworkErrorKeepsAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &writeRecordingFS{
		fakeFS:   newFakeFS(map[string][]byte{}),
		writeErr: fmt.Errorf("远端库写入失败: %w", loopbackRSTError(t)),
	}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0); err == nil {
		t.Fatal("应返回错误")
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("传输瞬时失败且本地完整应交待补传：%+v ok=%v", e, ok)
	}
}

// TestWriteFile_CanceledAfterTransientErrAborts 锁定第 2 轮 Minor：即使观察到的错误本身是
// 瞬时 errno，只要请求的 ctx 已取消（取消引发的连接关闭不是远端故障），就不得保留 awaiting_upload
// ——否则用户取消会留下幽灵文件。
func TestWriteFile_CanceledAfterTransientErrAborts(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	rst := loopbackRSTError(t)
	ctx, cancel := context.WithCancel(t.Context())
	interrupted := make(chan struct{})
	inner := &cancelThenFailFS{fakeFS: newFakeFS(map[string][]byte{}), cancel: cancel, rst: rst, fired: interrupted}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	err := f.WriteFile(ctx, syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0)
	<-interrupted
	if err == nil {
		t.Fatal("应返回远端错误")
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("ctx 取消后不得保留 awaiting_upload：%+v", e)
	}
	assertNoStagingFiles(t, pool)
}

// cancelThenFailFS 读完全部输入后取消请求 ctx 并返回（平台真实的）RST 错误。
type cancelThenFailFS struct {
	*fakeFS
	cancel func()
	rst    error
	fired  chan struct{}
}

func (f *cancelThenFailFS) WriteFile(_ context.Context, _ syncpkg.LogicalKey, _ string, r io.Reader, _, _ int64) error {
	if _, err := io.ReadAll(r); err != nil {
		return err
	}
	f.cancel()
	close(f.fired)
	return f.rst
}

// TestWriteFile_OverwriteReplacesAwaitingUploadOnSuccess 锁定（第 2 轮 Minor/M3 修订）：覆盖写**成功**
// 时，同路径的旧 awaiting_upload 被同一 ref 的新 clean 条目原地替换——留下的是完整新内容，不是陈旧副本。
func TestWriteFile_OverwriteReplacesAwaitingUploadOnSuccess(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})}, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("old"), cache.StateAwaitingUpload)

	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("new!"), 4, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateClean || e.Size != 4 {
		t.Fatalf("覆盖写成功后旧 awaiting_upload 应被新 clean 条目替换：%+v ok=%v", e, ok)
	}
}

// TestWriteFile_OverwriteKeepsAwaitingUploadOnPermanentFailure 锁定（第 2 轮 Minor/M3 修订）：覆盖写
// **失败**（永久错误）时不得销毁同路径既有的 awaiting_upload——它是补传的唯一副本，同路径被覆盖并
// 不意味着旧副本已失效（本次写入没成功）。
func TestWriteFile_OverwriteKeepsAwaitingUploadOnPermanentFailure(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{}), writeErr: stdfs.ErrPermission}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("old"), cache.StateAwaitingUpload)

	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("new!"), 4, 0); !errors.Is(err, stdfs.ErrPermission) {
		t.Fatalf("应原样返回永久错误，got %v", err)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateAwaitingUpload || e.Size != 3 {
		t.Fatalf("失败覆盖写不得销毁既有 awaiting_upload：%+v ok=%v", e, ok)
	}
}

// TestWriteFile_RemoteSuccessLocalIncompleteInvalidatesOldAwaitingUpload 锁定第 3 轮 Important：
// 「远端成功 + 本地不完整」时远端已被本次写入替换 ⇒ 该对象的旧 awaiting_upload 必须强清。
// 否则 ①读侧返回旧内容；②补传扫描会把远端的最新成功写入静默回滚。
func TestWriteFile_RemoteSuccessLocalIncompleteInvalidatesOldAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	body := strings.Repeat("n", 64)
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 8)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("old"), cache.StateAwaitingUpload)

	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader(body), 4, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if calls, got := inner.snapshot(); calls != 1 || got != body {
		t.Fatalf("远端应已换成新内容：calls=%d len=%d", calls, len(got))
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("远端成功但本地不完整时必须清除旧 awaiting_upload：%+v", e)
	}
	// 读侧必须反映远端新内容（不是旧副本）。
	if got := readAll(t, f, p); got != body {
		t.Fatalf("读侧应反映远端新内容，got len=%d", len(got))
	}
}

// TestWriteFromStagedPath_RemoteSuccessLocalIncompleteInvalidatesOldAwaitingUpload 同上，锁定
// staged 写穿的同一分支。
func TestWriteFromStagedPath_RemoteSuccessLocalIncompleteInvalidatesOldAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	body := strings.Repeat("s", 64)
	stagedPath := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(stagedPath, []byte(body), 0o600); err != nil {
		t.Fatalf("写 staging: %v", err)
	}
	inner := &stagedCapableFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 8)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("old"), cache.StateAwaitingUpload)

	if err := f.WriteFromStagedPath(t.Context(), p, stagedPath, 4, 0); err != nil {
		t.Fatalf("WriteFromStagedPath: %v", err)
	}
	if inner.received != body {
		t.Fatalf("远端应收到完整 staged 内容，got len=%d", len(inner.received))
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("远端成功但本地不完整时必须清除旧 awaiting_upload：%+v", e)
	}
	if got := readAll(t, f, p); got != body {
		t.Fatalf("读侧应反映远端新内容，got len=%d", len(got))
	}
}

// TestWriteIfAbsent_ExistsClearsSameRefAwaitingUpload 锁定第 3 轮安全 MEDIUM：`(false,nil)` 时
// 同 ref 的 awaiting_upload（及其窗口部分条目）描述的是**被远端拒绝的本次字节**，必须强清——否则
// `pkg/cloud` 的 idempotentMatch 读回会命中它 ⇒ 真实冲突仍被误判为已交付。
//
// 对象精确语义的边界：同前缀但**不同路径段**的条目（`a.txt-sibling`）不得被误伤。
func TestWriteIfAbsent_ExistsClearsSameRefAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	const sibling = p + "-sibling.txt"
	inner := &absentCapableFS{
		writeRecordingFS: &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{p: []byte("remote!")})},
		exists:           true,
	}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	partRef := cache.EntryRef{
		Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20},
	}
	storeEntry(t, pool, p, []byte("old"), cache.StateAwaitingUpload)
	storeEntryRef(t, pool, partRef, []byte("old"), cache.StateAwaitingUpload)
	storeEntry(t, pool, sibling, []byte("sib"), cache.StateClean)

	if written, err := f.WriteIfAbsent(t.Context(), p, strings.NewReader("payload"), 7, 0); err != nil || written {
		t.Fatalf("WriteIfAbsent = (%v,%v)", written, err)
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("目标已存在时同 ref 的 awaiting_upload 必须清除（否则冲突保护被绕过）：%+v", e)
	}
	if _, ok := pool.Lookup(partRef); ok {
		t.Fatal("同 ref 的窗口部分条目也必须一并清除")
	}
	if _, ok := entriesOf(t, pool, sibling); !ok {
		t.Fatal("精确失效不得误伤同前缀但不同路径段的条目")
	}
	// 读回走远端（而不是「本次被拒绝的字节」）。
	if got := readAll(t, f, p); got != "remote!" {
		t.Fatalf("读回应来自远端，got %q", got)
	}
}

// TestDelete_KeepsAwaitingUpload 锁定 I2：删除路径不得抹掉待补传的唯一本地副本。
func TestDelete_KeepsAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/local.bin"
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, newFakeFS(map[string][]byte{}), pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("data"), cache.StateAwaitingUpload)

	if err := f.Delete(t.Context(), p); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("删除路径不得清除 awaiting_upload 唯一副本：%+v ok=%v", e, ok)
	}
}

// TestDelete_ClearsCleanEntry 对照：删除路径照常清除 clean 缓存副本。
func TestDelete_ClearsCleanEntry(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.bin"
	inner := newFakeFS(map[string][]byte{p: []byte("data")})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	if got := readAll(t, f, p); got != "data" {
		t.Fatalf("前置读取 = %q", got)
	}
	if err := f.Delete(t.Context(), p); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := entriesOf(t, pool, p); ok {
		t.Fatal("删除成功后应清除 clean 缓存副本")
	}
}

// TestInvalidate_ForcePurgesAwaitingUpload 锁定 force purge 语义：显式 Invalidate 仍清 awaiting_upload
// （用户显式清理优先于补传保护）。
func TestInvalidate_ForcePurgesAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/local.bin"
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, newFakeFS(map[string][]byte{}), pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("data"), cache.StateAwaitingUpload)

	if err := f.Invalidate(p); err != nil {
		t.Fatalf("Invalidate: %v", err)
	}
	if _, ok := entriesOf(t, pool, p); ok {
		t.Fatal("显式 Invalidate 应清除 awaiting_upload（force purge）")
	}
}

// TestWriteFromStagedPath_RemoteFailsKeepsAwaitingUpload 锁定 staged 写穿的失败分支：远端失败但
// 本地副本完整 ⇒ 转 awaiting_upload（不丢唯一本地副本），原样返回错误。
func TestWriteFromStagedPath_RemoteFailsKeepsAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	stagedPath := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(stagedPath, []byte("payload"), 0o600); err != nil {
		t.Fatalf("写 staging: %v", err)
	}
	inner := &stagedCapableFS{fakeFS: newFakeFS(map[string][]byte{}), writeErr: loopbackRSTError(t)}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if err := f.WriteFromStagedPath(t.Context(), p, stagedPath, 7, 0); err == nil {
		t.Fatal("应返回远端错误")
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("远端失败且本地完整应交待补传：%+v ok=%v", e, ok)
	}
}

// TestWriteFile_OverwriteInvalidatesOldEntry 锁定覆盖写：成功后同一路径读到新内容；同路径
// 的旧**窗口部分条目**也被失效（否则新文件变小后，Range 读会命中旧窗口的陈旧字节）。
//
// 关于 awaiting_upload（第 2 轮修订）：覆盖写的前置失效只清 clean/unverified，**保留**同路径的
// `awaiting_upload`——成功时它被同一 ref 的新 clean 条目原地替换（不会留下陈旧内容），失败时它正是
// 要保住的唯一副本（见 TestWriteFile_OverwriteReplacesAwaitingUploadOnSuccess /
// ...KeepsAwaitingUploadOnPermanentFailure）。
func TestWriteFile_OverwriteInvalidatesOldEntry(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{p: []byte("old")})}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if got := readAll(t, f, p); got != "old" {
		t.Fatalf("首次读取 = %q", got)
	}
	// 造一条同路径的窗口部分条目（等价于先前 Range 读回填的旧窗口）。
	partRef := cache.EntryRef{
		Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20},
	}
	storeEntryRef(t, pool, partRef, []byte("old"), cache.StateClean)

	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("new!"), 4, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.Size != 4 {
		t.Fatalf("覆盖写后条目应以新内容为准：%+v ok=%v", e, ok)
	}
	if _, stale := pool.Lookup(partRef); stale {
		t.Fatal("覆盖写后同路径的旧窗口部分条目必须失效")
	}
	if got := readAll(t, f, p); got != "new!" {
		t.Fatalf("覆盖写后读取 = %q", got)
	}
}

// TestWriteFile_InvalidPathPassesThrough 锁定 fail-open：不可安全落盘的路径（含缓存保留前缀）
// 不进入写穿，直传 inner 且不产生条目。
func TestWriteFile_InvalidPathPassesThrough(t *testing.T) {
	t.Parallel()
	const p = "alice/.sproxy-parts/docs/a.txt"
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})}
	f := mustCachedFS(t, inner, newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})

	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if calls, got := inner.snapshot(); calls != 1 || got != "payload" {
		t.Fatalf("非法路径应直传：calls=%d data=%q", calls, got)
	}
}

// TestWriteFile_ReserveFailurePassesThrough 锁定 fail-open：容量预检失败（超过池单条目上限）
// 时尚未消费输入，直传 inner 且不产生条目。
func TestWriteFile_ReserveFailurePassesThrough(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 8)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 32, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if calls, got := inner.snapshot(); calls != 1 || got != "payload" {
		t.Fatalf("预检失败应直传：calls=%d data=%q", calls, got)
	}
	if _, ok := entriesOf(t, pool, p); ok {
		t.Fatal("预检失败不得产生条目")
	}
}

// TestWriteFile_AwaitingUploadRecordsHashAndRemoteExisted 锁定任务 14 修复：写穿转 awaiting_upload 时
// 必须记录内容 hash（供补传内容校验）与「远端是否已存在」（幽灵保护判据）。
func TestWriteFile_AwaitingUploadRecordsHashAndRemoteExisted(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	rst := loopbackRSTError(t)
	// 远端 Stat 明确不存在 ⇒ RemoteExisted=false。
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{}), writeErr: rst}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0); err != rst {
		t.Fatalf("应原样返回远端错误，got %v", err)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("应为 awaiting_upload：%+v ok=%v", e, ok)
	}
	if e.LocalHash != sha256HexStr("payload") {
		t.Fatalf("LocalHash = %q，want %q", e.LocalHash, sha256HexStr("payload"))
	}
	if e.RemoteExisted {
		t.Fatal("远端 Stat 明确不存在时 RemoteExisted 必须为 false")
	}

	// 远端已存在同名对象（Stat 成功）⇒ RemoteExisted=true。
	inner2 := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{p: []byte("old")}), writeErr: rst}
	pool2 := newCachePool(t, 1<<20)
	f2 := mustCachedFS(t, inner2, pool2, cache.FSOptions{Volume: "v"})
	if err := f2.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0); err != rst {
		t.Fatalf("应原样返回远端错误，got %v", err)
	}
	e2, ok := entriesOf(t, pool2, p)
	if !ok || e2.State != cache.StateAwaitingUpload || !e2.RemoteExisted {
		t.Fatalf("远端已存在时 RemoteExisted 必须为 true：%+v ok=%v", e2, ok)
	}
}

// TestWriteFile_AwaitingUploadStatErrorCountsAsRemoteExisted 远端 Stat 真错误（无法证明不存在）⇒
// 按「可能已存在」保守记录，补传在远端缺失时不回写。
func TestWriteFile_AwaitingUploadStatErrorCountsAsRemoteExisted(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	rst := loopbackRSTError(t)
	fake := newFakeFS(map[string][]byte{})
	fake.statErr = errors.New("stat 不可用")
	inner := &writeRecordingFS{fakeFS: fake, writeErr: rst}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("payload"), 7, 0); err != rst {
		t.Fatalf("应原样返回远端错误，got %v", err)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateAwaitingUpload || !e.RemoteExisted {
		t.Fatalf("Stat 错误时应保守记 RemoteExisted=true：%+v ok=%v", e, ok)
	}
}

// TestWriteFromStagedPath_AwaitingUploadRecordsMetadata staged 写穿失败同样记录 hash/RemoteExisted。
func TestWriteFromStagedPath_AwaitingUploadRecordsMetadata(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	rst := loopbackRSTError(t)
	stagedPath := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(stagedPath, []byte("payload"), 0o600); err != nil {
		t.Fatalf("写 staging: %v", err)
	}
	inner := &stagedCapableFS{fakeFS: newFakeFS(map[string][]byte{}), writeErr: rst}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	if err := f.WriteFromStagedPath(t.Context(), p, stagedPath, 7, 0); !errors.Is(err, rst) {
		t.Fatalf("应原样返回远端错误，got %v", err)
	}
	e, ok := entriesOf(t, pool, p)
	if !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("应为 awaiting_upload：%+v ok=%v", e, ok)
	}
	if e.LocalHash != sha256HexStr("payload") {
		t.Fatalf("LocalHash = %q，want %q", e.LocalHash, sha256HexStr("payload"))
	}
	if !e.RemoteExisted {
		t.Fatal("远端写失败后对象已存在（staged 实现先写后报错）⇒ RemoteExisted 必须为 true")
	}
}

// TestWriteFile_FailOpenPassthroughDropsStaleAwaitingUpload 锁定：fail-open 直传（容量预检失败、
// 本次写入未进写穿）**成功**后，同路径描述旧内容的 `awaiting_upload` 必须被清除。
//
// 为什么必须清（与「事务内远端失败时保留 awaiting_upload」相反）：本次内容已在**远端成功**，
// 该对象此刻的内容由本次字节决定；留着旧 `awaiting_upload` 会让 ① 读侧命中被覆盖的旧字节、
// ② 补传把远端最新成功写入静默回滚、③ `Stat` 继续合成旧大小 ⇒ 外层 `trusted` 的写后交叉
// 校验判「主文件与 meta 不一致」并删掉刚落的 sidecar（见
// `pkg/volume/trusted/cache_meta_verify_test.go` 端到端回归）。
func TestWriteFile_FailOpenPassthroughDropsStaleAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 8) // 单条目上限 8B ⇒ 32B 写入预检失败 ⇒ 直传
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("old"), cache.StateAwaitingUpload)

	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("new-content"), 32, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("直传成功后旧的 awaiting_upload 必须清除（否则读侧返回被覆盖的旧字节）：%+v", e)
	}
	// 读侧必须回源拿到新内容，而不是命中旧副本。
	if got := readAll(t, f, p); got != "new-content" {
		t.Fatalf("读 = %q，want 新内容（不得命中被覆盖的旧 awaiting_upload）", got)
	}
	// 对象精确语义：同前缀的其它对象不受影响（`a.txt` 与 `a.txt/b` 是不同对象）。
	sub := wholeRef(p + "/b")
	storeEntry(t, pool, p+"/b", []byte("keep"), cache.StateAwaitingUpload)
	if err := f.WriteFile(t.Context(), syncpkg.LogicalKey{}, p, strings.NewReader("new-content"), 32, 0); err != nil {
		t.Fatalf("WriteFile(2): %v", err)
	}
	if e, ok := entriesOf(t, pool, sub.Path); !ok || e.State != cache.StateAwaitingUpload {
		t.Fatalf("直传失效必须对象精确，不得误伤 `%s`：%+v ok=%v", sub.Path, e, ok)
	}
}

// TestWriteIfAbsent_FailOpenPassthroughDropsStaleAwaitingUpload 同口径覆盖 WriteIfAbsent 的
// fail-open 分支（直传成功=远端本次确实写入 ⇒ 旧 awaiting_upload 描述被替换的内容）。
func TestWriteIfAbsent_FailOpenPassthroughDropsStaleAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := &absentCapableFS{writeRecordingFS: &writeRecordingFS{fakeFS: newFakeFS(map[string][]byte{})}}
	pool := newCachePool(t, 8)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("old"), cache.StateAwaitingUpload)

	written, err := f.WriteIfAbsent(t.Context(), p, strings.NewReader("new-content"), 32, 0)
	if err != nil || !written {
		t.Fatalf("WriteIfAbsent = (%v,%v)，want (true,nil)", written, err)
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("直传成功后旧的 awaiting_upload 必须清除：%+v", e)
	}
}

// TestWriteFromStagedPath_FailOpenPassthroughDropsStaleAwaitingUpload 同口径覆盖 staged 复用写。
func TestWriteFromStagedPath_FailOpenPassthroughDropsStaleAwaitingUpload(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	stagedPath := filepath.Join(t.TempDir(), "staged.bin")
	if err := os.WriteFile(stagedPath, []byte("new-content"), 0o600); err != nil {
		t.Fatalf("写 staging: %v", err)
	}
	inner := &stagedCapableFS{fakeFS: newFakeFS(map[string][]byte{})}
	pool := newCachePool(t, 8)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("old"), cache.StateAwaitingUpload)

	if err := f.WriteFromStagedPath(t.Context(), p, stagedPath, 32, 0); err != nil {
		t.Fatalf("WriteFromStagedPath: %v", err)
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("直传成功后旧的 awaiting_upload 必须清除：%+v", e)
	}
	if inner.received != "new-content" {
		t.Fatalf("staged 内容应交给 inner，got %q", inner.received)
	}
}

// TestWriteFromStagedPath_StatFailurePassthroughStillInvalidates 锁定审查 P2：stagedPath 的
// `os.Stat` 失败时本层提前直传（不消费输入），但直传**成功**时仍必须清掉被覆盖的旧
// `awaiting_upload`——否则重演「Stat 合成 ⇒ trusted 删 sidecar」的同类缺陷。
//
// 窗口：`os.Stat` 与 inner 读同一路径之间（权限错判、并发出现、挂载瞬断）。
func TestWriteFromStagedPath_StatFailurePassthroughStillInvalidates(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.bin"
	pool := newCachePool(t, 1<<20)
	inner := &stagedPathlessFS{fakeFS: newFakeFS(map[string][]byte{}), content: "fresh-content"}
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})
	storeEntry(t, pool, p, []byte("old"), cache.StateAwaitingUpload)

	// 不存在的 stagedPath ⇒ os.Stat 失败 ⇒ 走「提前直传」分支；inner 仍按契约自行读取。
	if err := f.WriteFromStagedPath(t.Context(), p, filepath.Join(t.TempDir(), "absent.bin"), 13, 0); err != nil {
		t.Fatalf("WriteFromStagedPath（stat 失败直传）: %v", err)
	}
	if e, ok := entriesOf(t, pool, p); ok {
		t.Fatalf("stat 失败但直传成功时，被覆盖的旧 awaiting_upload 必须清除：%+v", e)
	}
	if inner.received() != "fresh-content" {
		t.Fatalf("inner 应收到本次内容，got %q", inner.received())
	}
}

// stagedPathlessFS 实现 StagedPathReuse 但**不读 stagedPath**（模拟「stat 失败但 inner 仍能
// 交付」的实现，如自身有重试/缓存）；用于覆盖 CachedFS 的 stat-失败早退分支。
type stagedPathlessFS struct {
	*fakeFS
	content string
	rmu     sync.Mutex
	got     string
}

func (f *stagedPathlessFS) WriteFromStagedPath(_ context.Context, relPath, _ string, _, _ int64) error {
	f.rmu.Lock()
	f.got = f.content
	f.rmu.Unlock()
	f.mu.Lock()
	f.files[relPath] = []byte(f.content)
	f.mu.Unlock()
	return nil
}

func (f *stagedPathlessFS) received() string {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	return f.got
}
