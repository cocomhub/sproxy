// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	stdfs "io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// testWindow 是部分条目的对齐窗口（与实现常量一致，测试用于构造期望的 Part 身份）。
const testWindow int64 = 4 << 20

// fakeFS 是内存 FS：可统计 OpenRead/Stat/ListDir/MakeDir 次数，用于断言「命中本地后不再回源」。
type fakeFS struct {
	mu        sync.Mutex
	files     map[string][]byte
	openCount int
	statCount int
	listCount int
	dirCount  int
	statErr   error
}

func newFakeFS(files map[string][]byte) *fakeFS {
	return &fakeFS{files: files}
}

func (f *fakeFS) ListDir(_ context.Context, dir string) ([]syncpkg.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listCount++
	prefix := dir + "/"
	var out []syncpkg.Entry
	for p, data := range f.files {
		if dir == "" {
			if strings.Contains(p, "/") {
				continue
			}
		} else if !strings.HasPrefix(p, prefix) {
			continue
		}
		out = append(out, syncpkg.Entry{Name: filepath.Base(p), Path: p, Size: int64(len(data)), MTime: 1})
	}
	return out, nil
}

func (f *fakeFS) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statCount++
	if f.statErr != nil {
		return nil, f.statErr
	}
	data, ok := f.files[p]
	if !ok {
		return nil, nil
	}
	return &syncpkg.Entry{Name: filepath.Base(p), Path: p, Size: int64(len(data)), MTime: 1}, nil
}

func (f *fakeFS) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	f.mu.Lock()
	f.openCount++
	data, ok := f.files[p]
	f.mu.Unlock()
	if !ok {
		return nil, &stdfs.PathError{Op: "open", Path: p, Err: stdfs.ErrNotExist}
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

func (f *fakeFS) WriteFile(_ context.Context, _ syncpkg.LogicalKey, p string, r io.Reader, _, _ int64) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.files[p] = b
	f.mu.Unlock()
	return nil
}

func (f *fakeFS) Rename(_ context.Context, from, to string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, ok := f.files[from]
	if !ok {
		return &stdfs.PathError{Op: "rename", Path: from, Err: stdfs.ErrNotExist}
	}
	f.files[to] = data
	delete(f.files, from)
	return nil
}

func (f *fakeFS) Delete(_ context.Context, p string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, p)
	return nil
}

func (f *fakeFS) MakeDir(_ context.Context, _ string) error {
	f.mu.Lock()
	f.dirCount++
	f.mu.Unlock()
	return nil
}

func (f *fakeFS) counts() (opens, stats, lists, dirs int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.openCount, f.statCount, f.listCount, f.dirCount
}

func (f *fakeFS) setStatErr(err error) {
	f.mu.Lock()
	f.statErr = err
	f.mu.Unlock()
}

func (f *fakeFS) opens() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.openCount
}

// rangeCall 是一次 RangeReader 调用的参数。
type rangeCall struct{ off, size int64 }

// rangeFakeFS 在 fakeFS 之上实现 RangeReader（记录每次窗口读参数）。
type rangeFakeFS struct {
	*fakeFS
	rmu   sync.Mutex
	calls []rangeCall
}

func (f *rangeFakeFS) OpenRangeRead(_ context.Context, p string, off, size int64) (io.ReadCloser, error) {
	f.rmu.Lock()
	f.calls = append(f.calls, rangeCall{off: off, size: size})
	f.rmu.Unlock()
	f.mu.Lock()
	data, ok := f.files[p]
	f.mu.Unlock()
	if !ok {
		return nil, &stdfs.PathError{Op: "range", Path: p, Err: stdfs.ErrNotExist}
	}
	if off < 0 || size < 0 || off+size > int64(len(data)) {
		return nil, errors.New("fake range: 区间越界")
	}
	return io.NopCloser(bytes.NewReader(data[off : off+size])), nil
}

func (f *rangeFakeFS) rangeCalls() []rangeCall {
	f.rmu.Lock()
	defer f.rmu.Unlock()
	return append([]rangeCall(nil), f.calls...)
}

// newCachePool 构造可容纳 maxBytes 条目的单盘测试池（独立临时目录与状态库）。
func newCachePool(t *testing.T, maxBytes int64) *cache.Pool {
	t.Helper()
	store, err := cache.OpenStore(filepath.Join(t.TempDir(), "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := cache.Open(cache.Config{
		Storages:      []cache.Storage{{Index: 0, Root: filepath.Join(t.TempDir(), "disk"), MaxBytes: maxBytes}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: maxBytes,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() {
		if cerr := p.Close(); cerr != nil {
			t.Errorf("Close: %v", cerr)
		}
	})
	return p
}

// mustCachedFS 构造被测装饰器（构造失败直接终止用例）。
func mustCachedFS(t *testing.T, inner syncpkg.FS, pool *cache.Pool, opts cache.FSOptions) *cache.CachedFS {
	t.Helper()
	f, err := cache.NewCachedFS(inner, pool, opts)
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}
	return f
}

// readAll 经 OpenRead 读完整文件（读到 EOF 触发缓存提交）。
func readAll(t *testing.T, f syncpkg.FS, p string) string {
	t.Helper()
	rc, err := f.OpenRead(context.Background(), p)
	if err != nil {
		t.Fatalf("OpenRead(%q): %v", p, err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll(%q): %v", p, err)
	}
	return string(b)
}

// readRange 经 OpenRangeRead 读区间。
func readRange(t *testing.T, f syncpkg.FS, p string, off, size int64) []byte {
	t.Helper()
	rr, ok := f.(syncpkg.RangeReader)
	if !ok {
		t.Fatal("被测 FS 未实现 RangeReader")
	}
	rc, err := rr.OpenRangeRead(context.Background(), p, off, size)
	if err != nil {
		t.Fatalf("OpenRangeRead(%q,%d,%d): %v", p, off, size, err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll(%q): %v", p, err)
	}
	return b
}

func wholeRef(p string) cache.EntryRef {
	return cache.EntryRef{Owner: strings.SplitN(p, "/", 2)[0], Volume: "v", Path: p}
}

func TestOpenRead_MissThenHit(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("payload")})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if got := readAll(t, f, p); got != "payload" {
		t.Fatalf("首次读取 = %q", got)
	}
	if n := inner.opens(); n != 1 {
		t.Fatalf("首次未命中应回源一次：opens=%d", n)
	}
	e, ok := pool.Lookup(wholeRef(p))
	if !ok || e.State != cache.StateClean || e.Size != int64(len("payload")) {
		t.Fatalf("缓存条目 = %+v ok=%v", e, ok)
	}
	if got := readAll(t, f, p); got != "payload" {
		t.Fatalf("二次读取 = %q", got)
	}
	if n := inner.opens(); n != 1 {
		t.Fatalf("命中本地不应回源：opens=%d", n)
	}
}

func TestOpenRead_EarlyCloseAborts(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("payload")})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	rc, err := f.OpenRead(context.Background(), p)
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	if _, rerr := io.ReadFull(rc, make([]byte, 3)); rerr != nil {
		t.Fatalf("部分读取: %v", rerr)
	}
	if cerr := rc.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	if _, ok := pool.Lookup(wholeRef(p)); ok {
		t.Fatal("调用方提前 Close 不应提交缓存条目")
	}
	if got := readAll(t, f, p); got != "payload" {
		t.Fatalf("重新读取 = %q", got)
	}
	if n := inner.opens(); n != 2 {
		t.Fatalf("提前关闭后应重新回源：opens=%d", n)
	}
}

func TestOpenRead_LocalFileMissingFallsBack(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("payload")})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if got := readAll(t, f, p); got != "payload" {
		t.Fatalf("首次读取 = %q", got)
	}
	// 模拟物理文件被外部清理：Lookup 自愈为未命中，读路径必须回源（fail-open）。
	if err := os.Remove(filepath.Join(pool.Root(0), "v", filepath.FromSlash(p))); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if got := readAll(t, f, p); got != "payload" {
		t.Fatalf("回源读取 = %q", got)
	}
	if n := inner.opens(); n != 2 {
		t.Fatalf("本地缺失应回源：opens=%d", n)
	}
}

func TestOpenRead_NotExistPropagates(t *testing.T) {
	t.Parallel()
	f := mustCachedFS(t, newFakeFS(nil), newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
	_, err := f.OpenRead(context.Background(), "alice/user/docs/missing.txt")
	if !errors.Is(err, stdfs.ErrNotExist) {
		t.Fatalf("not-exist 语义应透传 inner：%v", err)
	}
}

func TestOpenRead_PolicyExcludes(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	cases := []struct {
		name string
		opts func(t *testing.T) cache.FSOptions
		path string
	}{
		{
			name: "默认 nocache",
			opts: func(t *testing.T) cache.FSOptions {
				t.Helper()
				pol := mustPolicy(t, cache.PolicyConfig{DefaultAction: cache.ActionNoCache})
				return cache.FSOptions{Volume: "v", Policy: pol}
			},
			path: p,
		},
		{
			name: "私密卷默认排除",
			opts: func(t *testing.T) cache.FSOptions {
				t.Helper()
				pol := mustPolicy(t, cache.PolicyConfig{DefaultAction: cache.ActionCache})
				return cache.FSOptions{Volume: "v", Policy: pol, Entry: cache.EntryContext{Private: true}}
			},
			path: p,
		},
		{
			name: "非 user 桶",
			opts: func(t *testing.T) cache.FSOptions {
				t.Helper()
				return cache.FSOptions{Volume: "v", Policy: mustPolicy(t, cache.PolicyConfig{DefaultAction: cache.ActionCache})}
			},
			path: "alice/meta/docs/a.txt",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inner := newFakeFS(map[string][]byte{tc.path: []byte("payload")})
			pool := newCachePool(t, 1<<20)
			f := mustCachedFS(t, inner, pool, tc.opts(t))
			if got := readAll(t, f, tc.path); got != "payload" {
				t.Fatalf("读取 = %q", got)
			}
			if got := readAll(t, f, tc.path); got != "payload" {
				t.Fatalf("二次读取 = %q", got)
			}
			if n := inner.opens(); n != 2 {
				t.Fatalf("策略排除应每次回源：opens=%d", n)
			}
			if _, ok := pool.Lookup(wholeRef(tc.path)); ok {
				t.Fatal("策略排除不应产生缓存条目")
			}
		})
	}
}

// TestOpenRead_FallbackPolicyKeepsBuiltinExclusions 锁定「未注入策略 ≠ 什么都缓存」：
// 内置排除（非 user 桶 / 私密卷）在 nil 策略下仍然生效。
func TestOpenRead_FallbackPolicyKeepsBuiltinExclusions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		path  string
		entry cache.EntryContext
	}{
		{"非 user 桶", "alice/meta/docs/a.txt", cache.EntryContext{}},
		{"私密卷", "alice/user/docs/a.txt", cache.EntryContext{Private: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inner := newFakeFS(map[string][]byte{tc.path: []byte("payload")})
			pool := newCachePool(t, 1<<20)
			f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", Entry: tc.entry})
			readAll(t, f, tc.path)
			readAll(t, f, tc.path)
			if n := inner.opens(); n != 2 {
				t.Fatalf("内置排除应每次回源：opens=%d", n)
			}
			if _, ok := pool.Lookup(wholeRef(tc.path)); ok {
				t.Fatal("内置排除不应产生缓存条目")
			}
		})
	}
}

// mustPolicy 构造测试策略（非法配置直接失败）。
func mustPolicy(t *testing.T, cfg cache.PolicyConfig) *cache.Policy {
	t.Helper()
	pol, err := cache.NewPolicy(cfg, cache.BuiltinContext{})
	if err != nil {
		t.Fatalf("NewPolicy: %v", err)
	}
	return pol
}

func TestOpenRangeRead_AlignsToWindow(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/a.bin"
	// 文件 = 一个完整窗口 + 200 字节 ⇒ 请求落在窗口 1，回源窗口被文件尾裁剪到 200 字节。
	data := bytes.Repeat([]byte{0xAB}, int(testWindow)+200)
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	pool := newCachePool(t, 2*testWindow)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	off, size := testWindow+50, int64(100)
	got := readRange(t, f, p, off, size)
	if !bytes.Equal(got, data[off:off+size]) {
		t.Fatal("区间内容与源不一致")
	}
	calls := inner.rangeCalls()
	if len(calls) != 1 {
		t.Fatalf("应回源一个窗口：calls=%+v", calls)
	}
	if calls[0].off != testWindow || calls[0].size != 200 {
		t.Fatalf("回源窗口 = %+v，期望 {off:%d size:200}", calls[0], testWindow)
	}
	partRef := cache.EntryRef{Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 1, Off: testWindow, End: 2 * testWindow}}
	e, ok := pool.Lookup(partRef)
	if !ok || e.Size != 200 {
		t.Fatalf("窗口部分条目 = %+v ok=%v", e, ok)
	}
}

func TestOpenRangeRead_FirstWindowIsZeroAligned(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	data := []byte("0123456789abcdef")
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	got := readRange(t, f, p, 5, 4)
	if string(got) != "5678" {
		t.Fatalf("区间内容 = %q", got)
	}
	partRef := cache.EntryRef{Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 0, Off: 0, End: testWindow}}
	if _, ok := pool.Lookup(partRef); !ok {
		t.Fatal("首个请求应落在窗口 W0(0,4MiB)")
	}
	if calls := inner.rangeCalls(); len(calls) != 1 || calls[0].off != 0 || calls[0].size != int64(len(data)) {
		t.Fatalf("回源窗口 = %+v", calls)
	}
}

func TestOpenRangeRead_HitSkipsInner(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/a.bin"
	data := bytes.Repeat([]byte{0x5A}, int(testWindow)+100)
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	pool := newCachePool(t, 2*testWindow)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	first := readRange(t, f, p, testWindow+10, 40)
	second := readRange(t, f, p, testWindow+20, 20)
	if !bytes.Equal(first, data[testWindow+10:testWindow+50]) {
		t.Fatal("首次区间内容错误")
	}
	if !bytes.Equal(second, data[testWindow+20:testWindow+40]) {
		t.Fatal("二次区间内容错误")
	}
	if calls := inner.rangeCalls(); len(calls) != 1 {
		t.Fatalf("同窗口二次读应命中本地：calls=%d", len(calls))
	}
}

func TestOpenRangeRead_WholeReadFallback(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/a.bin"
	data := []byte("0123456789")
	// fakeFS 未实现 RangeReader ⇒ 整文件读该段。
	inner := newFakeFS(map[string][]byte{p: data})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	got := readRange(t, f, p, 3, 4)
	if string(got) != "3456" {
		t.Fatalf("区间内容 = %q", got)
	}
	if n := inner.opens(); n != 1 {
		t.Fatalf("未实现 RangeReader 应整文件读一次：opens=%d", n)
	}
	if _, ok := pool.Lookup(cache.EntryRef{Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 0, Off: 0, End: testWindow}}); !ok {
		t.Fatal("整文件回退同样应落窗口部分条目")
	}
}

func TestOpenRangeRead_EmptyAndInvalid(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("0123456789")})
	f := mustCachedFS(t, inner, newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
	ctx := context.Background()

	rc, err := f.OpenRangeRead(ctx, p, 5, 0)
	if err != nil {
		t.Fatalf("size=0 应为空区间成功: %v", err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if len(b) != 0 {
		t.Fatalf("空区间应返回空流：%q", b)
	}
	if n := inner.opens(); n != 0 {
		t.Fatalf("空区间不得读取底层：opens=%d", n)
	}
	// 越界不再是**缓存制造**的错误（远端大小可能滞后）：fail-open 直读，真实越界由 inner 决定。
	rcOut, oerr := f.OpenRangeRead(ctx, p, 8, 5)
	if oerr != nil && strings.Contains(oerr.Error(), "cache: 区间") {
		t.Fatalf("越界应由 inner 决定，不能由缓存报错: %v", oerr)
	}
	if oerr == nil {
		if b, _ := io.ReadAll(rcOut); len(b) != 0 {
			t.Fatalf("越界读不应返回字节，got %d", len(b))
		}
		_ = rcOut.Close()
	}
	if _, err := f.OpenRangeRead(ctx, p, -1, 1); err == nil {
		t.Fatal("负 offset 必须报错")
	}
	if _, err := f.OpenRangeRead(ctx, p, 0, -1); err == nil {
		t.Fatal("负 size 必须报错")
	}
	if _, err := f.OpenRangeRead(ctx, "alice/user/docs/missing.txt", 0, 1); err == nil {
		t.Fatal("不存在的文件必须报错")
	}
}

func TestStat_AwaitingUploadSynthesized(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/local.txt"
	inner := newFakeFS(nil) // 远端没有该对象
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	h, err := pool.BeginWrite(wholeRef(p), 9)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write([]byte("localdata")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(9, cache.StateAwaitingUpload); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}

	e, err := f.Stat(context.Background(), p)
	if err != nil || e == nil {
		t.Fatalf("Stat = %+v, %v", e, err)
	}
	if e.Size != 9 || e.IsDir {
		t.Fatalf("awaiting_upload 合成元信息 = %+v", e)
	}
	if e.MTime == 0 {
		t.Fatal("awaiting_upload 合成元信息应包含 mtime")
	}
}

func TestWriteDeleteInvalidate(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("old")})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if got := readAll(t, f, p); got != "old" {
		t.Fatalf("首次读取 = %q", got)
	}
	if err := f.WriteFile(context.Background(), syncpkg.LogicalKey{}, p, strings.NewReader("new"), 3, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	// 写穿：覆盖写成功后本地条目更新为**新内容**（旧条目先失效，再由写穿事务转正）。
	if e, ok := pool.Lookup(wholeRef(p)); !ok || e.State != cache.StateClean || e.Size != 3 {
		t.Fatalf("覆盖写成功后条目应为新内容：%+v ok=%v", e, ok)
	}
	if got := readAll(t, f, p); got != "new" {
		t.Fatalf("写后读取 = %q", got)
	}
	if err := f.Delete(context.Background(), p); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := pool.Lookup(wholeRef(p)); ok {
		t.Fatal("删除成功后应失效本地条目")
	}
}

func TestInner_DelegatesToRaw(t *testing.T) {
	t.Parallel()
	inner := newFakeFS(nil)
	f := mustCachedFS(t, inner, newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
	if got := f.Inner(); got != syncpkg.FS(inner) {
		t.Fatalf("Inner() = %T", got)
	}
	if got := syncpkg.Innermost(f); got != syncpkg.FS(inner) {
		t.Fatalf("Innermost = %T（Inner 链断裂）", got)
	}
}

// probeReader 记录是否被消费（不得在「未实现」判定前消费输入流）。
type probeReader struct{ read bool }

func (p *probeReader) Read(b []byte) (int, error) {
	p.read = true
	return copy(b, "x"), io.EOF
}

func TestCachedFS_UnsupportedCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := mustCachedFS(t, newFakeFS(nil), newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
	const p = "alice/user/docs/a.txt"

	pr := &probeReader{}
	if _, err := f.WriteIfAbsent(ctx, p, pr, 1, 0); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("WriteIfAbsent err = %v", err)
	}
	if pr.read {
		t.Fatal("未实现 WriteIfAbsent 时不得消费 reader")
	}

	cases := []struct {
		name string
		call func() error
	}{
		{"ReserveSpace", func() error { return f.ReserveSpace(ctx, p, 1) }},
		{"Move", func() error { return f.Move(ctx, p, p+".bak") }},
		{"Copy", func() error { return f.Copy(ctx, p, p+".bak") }},
		{"Link", func() error { return f.Link(ctx, p, p+".bak") }},
		{"WriteFromStagedPath", func() error { return f.WriteFromStagedPath(ctx, p, "/tmp/x", 1, 0) }},
		{"DirectURL", func() error { _, _, err := f.DirectURL(ctx, p); return err }},
		{"UpdateMetaExtra", func() error { return f.UpdateMetaExtra(ctx, p, nil) }},
		{"RegisterMeta", func() error { return f.RegisterMeta(ctx, p, 1, "sha", 0, nil) }},
		{"RapidRefresh", func() error { _, err := f.RapidRefresh(ctx, syncpkg.VerifyItem{Key: p}); return err }},
		{"FileMeta", func() error { _, err := f.FileMeta(ctx, p); return err }},
		{"ChecksumAndSize", func() error { _, _, err := f.ChecksumAndSize(ctx, p); return err }},
		{"Trace", func() error { _, err := f.Trace(ctx, p, syncpkg.InspectIndex); return err }},
		{"Explain", func() error { _, err := f.Explain(ctx, p, syncpkg.InspectIndex); return err }},
		{"TraceTree", func() error { _, err := f.TraceTree(ctx, p, 1, syncpkg.InspectIndex); return err }},
		{"CleanupStaleDirMeta", func() error { _, err := f.CleanupStaleDirMeta(ctx, p); return err }},
		{"OrphanChunks", func() error { _, err := f.OrphanChunks(ctx); return err }},
		{"AuditMeta", func() error { _, err := f.AuditMeta(ctx); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := tc.call(); !errors.Is(err, syncpkg.ErrUnsupported) {
				t.Fatalf("%s err = %v，期望 ErrUnsupported", tc.name, err)
			}
		})
	}

	if got := f.VerifyMany(ctx, nil); got != nil {
		t.Fatalf("未实现批量校验应返回 nil：%+v", got)
	}
	if got := f.LookupByChecksum("x"); got != nil {
		t.Fatalf("未实现内容反查应返回 nil：%+v", got)
	}
	if f.IsLocalVolume() {
		t.Fatal("未实现本地性自述应按外部卷处理")
	}
	if f.ExemptStagingQuota() {
		t.Fatal("未实现 staging 豁免应按不豁免处理")
	}
	f.WithStagingQuota(nil) // 不得 panic
	if names, err := f.ListDirNames(ctx, p); err != nil || names != nil {
		t.Fatalf("未实现轻量列举应回落 ListDir：%+v %v", names, err)
	}
}

// capFakeFS 在 fakeFS 之上提供少量可选能力，用于验证转发而非仅返回 ErrUnsupported。
type capFakeFS struct {
	*fakeFS
	reserved int64
}

func (c *capFakeFS) ReserveSpace(_ context.Context, _ string, size int64) error {
	c.reserved = size
	return nil
}

func (c *capFakeFS) DirectURL(_ context.Context, p string) (string, bool, error) {
	return "https://example.com/" + p, true, nil
}

func (c *capFakeFS) IsLocalVolume() bool { return false }

func TestCachedFS_ForwardsSupportedCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	inner := &capFakeFS{fakeFS: newFakeFS(nil)}
	f := mustCachedFS(t, inner, newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
	const p = "alice/user/docs/a.txt"

	if err := f.ReserveSpace(ctx, p, 42); err != nil {
		t.Fatalf("ReserveSpace: %v", err)
	}
	if inner.reserved != 42 {
		t.Fatalf("ReserveSpace 未转发：%d", inner.reserved)
	}
	url, ok, err := f.DirectURL(ctx, p)
	if err != nil || !ok || !strings.Contains(url, p) {
		t.Fatalf("DirectURL = %q %v %v", url, ok, err)
	}
}

func TestOpenRead_ConcurrentMissSingleFlight(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("payload")})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	const n = 5
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			rc, err := f.OpenRead(context.Background(), p)
			if err != nil {
				errs <- err
				return
			}
			defer func() { _ = rc.Close() }()
			b, rerr := io.ReadAll(rc)
			if rerr != nil {
				errs <- rerr
				return
			}
			if string(b) != "payload" {
				errs <- errors.New("内容不符：" + string(b))
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if got := inner.opens(); got != 1 {
		t.Fatalf("并发 miss 应只回源一次：opens=%d", got)
	}
}

// shortFS 的 Stat 声明的远端大小大于实际可读字节（模拟后端不校验长度的截断源）。
type shortFS struct {
	*fakeFS
	declared int64
}

func (s *shortFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	e, err := s.fakeFS.Stat(ctx, p)
	if err == nil && e != nil {
		e.Size = s.declared
	}
	return e, err
}

// TestOpenRead_ShortSourceDoesNotCommitTruncated 锁定 I2：源提前 EOF（实际字节 < 声明大小）
// 时不得把截断内容持久化为 clean，重读仍回源。
func TestOpenRead_ShortSourceDoesNotCommitTruncated(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/short.txt"
	inner := &shortFS{fakeFS: newFakeFS(map[string][]byte{p: []byte("abcd")}), declared: 10}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if got := readAll(t, f, p); got != "abcd" {
		t.Fatalf("首次读取 = %q", got)
	}
	if _, ok := pool.Lookup(wholeRef(p)); ok {
		t.Fatal("短流不得提交 clean 条目（截断内容会污染后续命中）")
	}
	if got := readAll(t, f, p); got != "abcd" {
		t.Fatalf("重读 = %q", got)
	}
	if opens, _, _, _ := inner.counts(); opens != 2 {
		t.Fatalf("短流后重读应重新回源：opens=%d", opens)
	}
}

// TestOpenRangeRead_LocalHitAvoidsRemoteStat 锁定 I1：
//   - 整文件条目覆盖请求区间时**不**调远端 Stat（记录的 Size 就是文件大小上界）；
//   - 只有窗口部分条目时，满窗条目不能证明文件当前仍有那么大（I1：文件可能被外部截短），
//     故区间读需要**一次**远端大小确认；该确认失败（瞬时错误）时按本地已完整覆盖
//     fail-open，读取仍成功——元信息探测失败不得把可读的本地数据变成读失败。
func TestOpenRangeRead_LocalHitAvoidsRemoteStat(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	data := []byte("0123456789")
	inner := newFakeFS(map[string][]byte{p: data})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	// 整文件命中：先缓存，再让 Stat 报错并清零计数，区间读应完全走本地。
	readAll(t, f, p)
	inner.setStatErr(errors.New("远端 Stat 瞬时失败"))
	inner.mu.Lock()
	inner.statCount = 0
	inner.mu.Unlock()
	if got := readRange(t, f, p, 2, 4); string(got) != "2345" {
		t.Fatalf("整文件命中区间内容 = %q", got)
	}
	if _, statsAfter, _, _ := inner.counts(); statsAfter != 0 {
		t.Fatalf("整文件命中不应新增远端 Stat：stats=%d", statsAfter)
	}

	// 部分窗口命中（**末端窗口**）：size 由文件尾裁剪而来 ⇒ 它就是文件上界，无需远端 Stat。
	const p2 = "alice/user/docs/b.txt"
	inner2 := newFakeFS(map[string][]byte{p2: data})
	f2 := mustCachedFS(t, inner2, newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
	if got := readRange(t, f2, p2, 1, 2); string(got) != "12" {
		t.Fatalf("窗口填充区间内容 = %q", got)
	}
	inner2.setStatErr(errors.New("远端 Stat 瞬时失败"))
	inner2.mu.Lock()
	inner2.statCount = 0
	inner2.mu.Unlock()
	if got := readRange(t, f2, p2, 3, 3); string(got) != "345" {
		t.Fatalf("窗口命中区间内容 = %q（Stat 失败不应影响本地命中）", got)
	}
	if _, statsAfter, _, _ := inner2.counts(); statsAfter != 0 {
		t.Fatalf("末端窗口命中不应触远端 Stat：stats=%d", statsAfter)
	}

	// 部分窗口命中（**满窗**）：满窗条目只证明下界，必须一次远端大小确认（I1 的陈旧
	// 截短反例），确认失败时 fail-open 用本地数据仍可读。
	const p3 = "alice/user/videos/c.bin"
	bigData := bytes.Repeat([]byte{0x11}, int(testWindow)+300)
	inner3 := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p3: bigData})}
	// 关闭大小 TTL 缓存：本段要逐次观测远端确认（缓存语义由专门用例锁定）。
	f3 := mustCachedFS(t, inner3, newCachePool(t, 2*testWindow),
		cache.FSOptions{Volume: "v", SizeCacheTTL: -1})
	if got := readRange(t, f3, p3, 0, 10); !bytes.Equal(got, bigData[:10]) {
		t.Fatalf("满窗填充区间内容不符")
	}
	inner3.setStatErr(errors.New("远端 Stat 瞬时失败"))
	inner3.mu.Lock()
	inner3.statCount = 0
	inner3.mu.Unlock()
	if got := readRange(t, f3, p3, 5, 4); !bytes.Equal(got, bigData[5:9]) {
		t.Fatalf("满窗命中区间内容不符（Stat 失败应 fail-open）")
	}
	if _, statsAfter, _, _ := inner3.counts(); statsAfter != 1 {
		t.Fatalf("满窗命中应恰好一次远端大小确认：stats=%d", statsAfter)
	}
}

// TestOpenRangeRead_StatErrorNotFakedAsNotExist 锁定 I1：非「不存在」的 Stat 错误必须原样
// 透传（不得伪装成 os.ErrNotExist）；真正的缺失仍表达为 ErrNotExist。
func TestOpenRangeRead_StatErrorNotFakedAsNotExist(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("0123456789")})
	f := mustCachedFS(t, inner, newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})

	boom := errors.New("网络中断")
	inner.setStatErr(boom)
	_, err := f.OpenRangeRead(context.Background(), p, 0, 1)
	if err == nil {
		t.Fatal("Stat 错误必须透传")
	}
	if errors.Is(err, stdfs.ErrNotExist) {
		t.Fatalf("真错误被伪装成不存在：%v", err)
	}
	if !errors.Is(err, boom) {
		t.Fatalf("应保留原始错误：%v", err)
	}

	inner.setStatErr(nil)
	if _, err := f.OpenRangeRead(context.Background(), "alice/user/docs/missing.txt", 0, 1); !errors.Is(err, stdfs.ErrNotExist) {
		t.Fatalf("缺失文件应表达为 ErrNotExist：%v", err)
	}
}

// TestOpenRead_FlightLeaderAbortFollowerTakesOver 锁定 I3：leader 放弃（提前 Close）后，
// 排队中的 follower 必须成为新的回源者并提交缓存（不会永久阻塞）。
func TestOpenRead_FlightLeaderAbortFollowerTakesOver(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("payload")})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	leader, err := f.OpenRead(context.Background(), p)
	if err != nil {
		t.Fatalf("leader OpenRead: %v", err)
	}
	if _, rerr := io.ReadFull(leader, make([]byte, 2)); rerr != nil {
		t.Fatalf("leader 部分读取: %v", rerr)
	}
	done := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		rc, oerr := f.OpenRead(context.Background(), p)
		if oerr != nil {
			errCh <- oerr
			return
		}
		defer func() { _ = rc.Close() }()
		b, rerr := io.ReadAll(rc)
		if rerr != nil {
			errCh <- rerr
			return
		}
		done <- string(b)
	}()
	if cerr := leader.Close(); cerr != nil { // leader 放弃 ⇒ 释放单飞名额
		t.Fatalf("leader Close: %v", cerr)
	}
	select {
	case got := <-done:
		if got != "payload" {
			t.Fatalf("follower 读取 = %q", got)
		}
	case ferr := <-errCh:
		t.Fatalf("follower 失败: %v", ferr)
	case <-time.After(10 * time.Second):
		t.Fatal("leader 放弃后 follower 未接管（单飞阻塞）")
	}
	if opens, _, _, _ := inner.counts(); opens != 2 {
		t.Fatalf("leader 放弃后 follower 应重新回源：opens=%d", opens)
	}
	if e, ok := pool.Lookup(wholeRef(p)); !ok || e.State != cache.StateClean {
		t.Fatalf("follower 应提交 clean 条目：%+v ok=%v", e, ok)
	}
}

// TestCachedFS_StructurePassthrough 锁定 ListDir/Stat(非 awaiting_upload)/MakeDir 透传。
func TestCachedFS_StructurePassthrough(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("payload")})
	f := mustCachedFS(t, inner, newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})

	if entries, err := f.ListDir(ctx, "alice/user/docs"); err != nil || len(entries) != 1 || entries[0].Path != p {
		t.Fatalf("ListDir = %+v, %v", entries, err)
	}
	if e, err := f.Stat(ctx, p); err != nil || e == nil || e.Size != 7 {
		t.Fatalf("Stat = %+v, %v", e, err)
	}
	if err := f.MakeDir(ctx, "alice/user/newdir"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	_, stats, lists, dirs := inner.counts()
	if stats != 1 || lists != 1 || dirs != 1 {
		t.Fatalf("结构面未透传：stats=%d lists=%d dirs=%d", stats, lists, dirs)
	}
}

// TestRenameInvalidates 锁定改名失效：目标前缀先失效、源前缀成功后失效。
func TestRenameInvalidates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const from = "alice/user/docs/a.txt"
	const to = "alice/user/docs/b.txt"
	inner := newFakeFS(map[string][]byte{from: []byte("old-a"), to: []byte("old-b")})
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	readAll(t, f, from)
	readAll(t, f, to)
	if err := f.Rename(ctx, from, to); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if _, ok := pool.Lookup(wholeRef(from)); ok {
		t.Fatal("改名成功后源前缀应失效")
	}
	if _, ok := pool.Lookup(wholeRef(to)); ok {
		t.Fatal("改名目标前缀应失效（先失效 + 成功后复核）")
	}
	if got := readAll(t, f, to); got != "old-a" {
		t.Fatalf("改名后读取 = %q，期望新内容", got)
	}
}

// TestDirectURL_AwaitingUploadRejected 锁定 awaiting_upload 时拒绝直链（ok=false 回落本地服务）。
func TestDirectURL_AwaitingUploadRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const p = "alice/user/docs/local.txt"
	inner := &capFakeFS{fakeFS: newFakeFS(nil)}
	pool := newCachePool(t, 1<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	h, err := pool.BeginWrite(wholeRef(p), 4)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write([]byte("data")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(4, cache.StateAwaitingUpload); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}
	if url, ok, derr := f.DirectURL(ctx, p); derr != nil || ok || url != "" {
		t.Fatalf("awaiting_upload 应拒绝直链：url=%q ok=%v err=%v", url, ok, derr)
	}
	if _, ok, derr := f.DirectURL(ctx, "alice/user/docs/remote.txt"); derr != nil || !ok {
		t.Fatalf("普通路径应转发直链：ok=%v err=%v", ok, derr)
	}
}

// TestOpenRangeRead_CrossWindow 锁定跨窗口区间读：逐窗口回源并落盘，内容连续正确。
func TestOpenRangeRead_CrossWindow(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/a.bin"
	data := bytes.Repeat([]byte{0x3C}, int(testWindow)+100)
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	f := mustCachedFS(t, inner, newCachePool(t, 2*testWindow), cache.FSOptions{Volume: "v"})

	off, size := testWindow-5, int64(10)
	got := readRange(t, f, p, off, size)
	if !bytes.Equal(got, data[off:off+size]) {
		t.Fatal("跨窗口区间内容与源不一致")
	}
	calls := inner.rangeCalls()
	if len(calls) != 2 {
		t.Fatalf("跨窗口应回源两个窗口：%+v", calls)
	}
	if calls[0].off != 0 || calls[0].size != testWindow || calls[1].off != testWindow || calls[1].size != 100 {
		t.Fatalf("窗口回源参数 = %+v", calls)
	}
}

// TestOpenRangeRead_StaleTailPartBeyondNewEOFRejected 锁定 I1：窗口部分条目只能证明某段
// 前缀曾被缓存，**不能**证明文件当前仍有那么大。文件被外部截短后，请求落在已不存在的
// 尾部区间必须按远端大小拒绝（`end > fileSize`），而不是把陈旧的窗口字节当成功返回。
func TestOpenRangeRead_StaleTailPartBeyondNewEOFRejected(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/tail.bin"
	data := bytes.Repeat([]byte{0x7E}, int(2*testWindow)) // 8 MiB = 两个对齐窗口
	inner := &rangeFakeFS{fakeFS: newFakeFS(map[string][]byte{p: data})}
	pool := newCachePool(t, 3*testWindow)
	// 关闭远端大小短 TTL 缓存：本用例必须逐次观测到远端真实大小（缓存的 TTL 语义由
	// cachedfs_sizes_internal_test.go 单独锁定）。
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v", SizeCacheTTL: -1})

	// 预热：尾部窗口（W1）落成部分条目。
	if got := readRange(t, f, p, testWindow, testWindow); !bytes.Equal(got, data[testWindow:2*testWindow]) {
		t.Fatal("预热区间内容与源不一致")
	}
	partRef := cache.EntryRef{Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 1, Off: testWindow, End: 2 * testWindow}}
	if _, ok := pool.Lookup(partRef); !ok {
		t.Fatal("前置：尾部窗口部分条目应已落盘")
	}

	// 远端被外部截短到 2 MiB（缓存条目仍是旧的 8 MiB 视图）。
	inner.mu.Lock()
	inner.files[p] = append([]byte(nil), data[:2<<20]...)
	inner.mu.Unlock()

	if _, err := f.OpenRangeRead(context.Background(), p, testWindow, testWindow); err == nil {
		t.Fatal("文件截短后读取旧尾部区间必须报越界错误，而不是返回陈旧字节")
	}
}

// TestOpenRead_BeginWriteFailsOpen 锁定缓存池拒绝（超单条目上限）时直连 inner（fail-open）。
func TestOpenRead_BeginWriteFailsOpen(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("0123456789")})
	pool := newCachePool(t, 4) // 单条目/盘上限 4 字节 ⇒ 10 字节文件不可缓存
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	if got := readAll(t, f, p); got != "0123456789" {
		t.Fatalf("读取 = %q", got)
	}
	if _, ok := pool.Lookup(wholeRef(p)); ok {
		t.Fatal("超上限不得产生缓存条目")
	}
	if got := readRange(t, f, p, 2, 6); string(got) != "234567" {
		t.Fatalf("区间读取 = %q", got)
	}
	if _, ok := pool.Lookup(cache.EntryRef{Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 0, Off: 0, End: testWindow}}); ok {
		t.Fatal("超上限不得产生部分条目")
	}
}

// TestNewCachedFS_ValidatesOptions 锁定构造期 fail-closed（M12）。
func TestNewCachedFS_ValidatesOptions(t *testing.T) {
	t.Parallel()
	inner := newFakeFS(nil)
	pool := newCachePool(t, 1<<20)
	if _, err := cache.NewCachedFS(nil, pool, cache.FSOptions{Volume: "v"}); err == nil {
		t.Fatal("nil inner 必须报错")
	}
	if _, err := cache.NewCachedFS(inner, pool, cache.FSOptions{}); err == nil {
		t.Fatal("空卷名必须报错")
	}
	if _, err := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "../x"}); err == nil {
		t.Fatal("非法卷名必须报错")
	}
	f, err := cache.NewCachedFS(inner, nil, cache.FSOptions{Volume: "v"})
	if err != nil || f == nil {
		t.Fatalf("未启用缓存（pool=nil）应允许构造：%v", err)
	}
}

// refillFS 在 Rename/Move **内部**（前置失效之后、调用返回之前）回调注入一次缓存回填，
// 复现「并发读者把旧 to 内容重新写回 clean 条目」的 TOCTOU 序列。
type refillFS struct {
	*fakeFS
	onChange func()
}

func (f *refillFS) Rename(ctx context.Context, from, to string) error {
	if err := f.fakeFS.Rename(ctx, from, to); err != nil {
		return err
	}
	if f.onChange != nil {
		f.onChange()
	}
	return nil
}

func (f *refillFS) Move(ctx context.Context, from, to string) error { return f.Rename(ctx, from, to) }

// TestRenameMovePostInvalidateClosesRefillWindow 锁定安全审查 MEDIUM：前置失效后、底层改名
// 完成前被并发回填的 to 缓存，必须在成功分支被**后置失效**清掉；否则改名后仍命中陈旧内容。
func TestRenameMovePostInvalidateClosesRefillWindow(t *testing.T) {
	t.Parallel()
	const from = "alice/user/docs/a.txt"
	const to = "alice/user/docs/b.txt"

	cases := []struct {
		name string
		op   func(ctx context.Context, f *cache.CachedFS, from, to string) error
	}{
		{name: "Rename", op: func(ctx context.Context, f *cache.CachedFS, from, to string) error {
			return f.Rename(ctx, from, to)
		}},
		{name: "Move", op: func(ctx context.Context, f *cache.CachedFS, from, to string) error {
			return f.Move(ctx, from, to)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := newCachePool(t, 1<<20)
			inner := &refillFS{fakeFS: newFakeFS(map[string][]byte{from: []byte("old-a"), to: []byte("old-b")})}
			// 在底层变更内部回填 to 的旧内容（模拟前置失效后、改名完成前的并发读者）。
			inner.onChange = func() {
				h, err := pool.BeginWrite(wholeRef(to), 5)
				if err != nil {
					t.Errorf("回填 BeginWrite: %v", err)
					return
				}
				if _, werr := h.Write([]byte("stale")); werr != nil {
					t.Errorf("回填 Write: %v", werr)
				}
				if cerr := h.Commit(5, cache.StateClean); cerr != nil {
					t.Errorf("回填 Commit: %v", cerr)
				}
			}
			f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

			if err := tc.op(ctx, f, from, to); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if e, ok := pool.Lookup(wholeRef(to)); ok {
				t.Fatalf("%s 成功后 to 仍残留回填条目：%+v", tc.name, e)
			}
			if got := readAll(t, f, to); got != "old-a" {
				t.Fatalf("%s 后读取 to = %q，期望改名后的新内容（陈旧内容未被清除）", tc.name, got)
			}
		})
	}
}

// TestOpenRangeRead_ShortWindowFallsBackToExactRange 锁定两条**区间读**不变量：
//
//  1. **fail-open**：远端 Stat 声明的大小偏大（实际只有 100 字节，声明 1 MiB）时，
//     按窗口放大的回源会短读；此时必须降级为「按请求区间精确回源」——本来可读的读
//     绝不能被缓存层的窗口放大变成失败（无缓存路径能读到，加了缓存读不到 = 回归）。
//  2. **不落截断**：短读内容绝不落成 clean 窗口条目（否则后续同窗口读命中截断数据，
//     是静默数据损坏）。
//
// 整文件读早有同口径保护（`teeReadCloser.finish` 比较 written 与 expected）；
// 窗口读在 2026-12-02 之前**没有**，实测会把可读区间变成
// `cache: 区间读 ... 未读满 1048576 字节: unexpected EOF`。
func TestOpenRangeRead_ShortWindowFallsBackToExactRange(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/short-range.txt"
	inner := &shortRangeFS{
		fakeFS:   newFakeFS(map[string][]byte{p: bytes.Repeat([]byte{0x5A}, 100)}),
		declared: 1 << 20,
	}
	pool := newCachePool(t, 2<<20)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	got := readRange(t, f, p, 0, 64) // 落在声明范围内、实际可读范围内
	if !bytes.Equal(got, bytes.Repeat([]byte{0x5A}, 64)) {
		t.Fatalf("降级精确回源后内容错误：len=%d", len(got))
	}
	if _, ok := pool.Lookup(cache.EntryRef{Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 0, Off: 0, End: testWindow}}); ok {
		t.Fatal("短读不得把截断内容落成 clean 窗口条目（会污染后续命中）")
	}
}

// shortRangeFS 声明远大于实际可读的远端大小，并实现 RangeReader（返回不足字节）。
type shortRangeFS struct {
	*fakeFS
	declared int64
}

func (s *shortRangeFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	e, err := s.fakeFS.Stat(ctx, p)
	if err == nil && e != nil {
		e.Size = s.declared
	}
	return e, err
}

func (s *shortRangeFS) OpenRangeRead(ctx context.Context, p string, off, size int64) (io.ReadCloser, error) {
	s.mu.Lock()
	data, ok := s.files[p]
	s.mu.Unlock()
	if !ok {
		return nil, &stdfs.PathError{Op: "range", Path: p, Err: stdfs.ErrNotExist}
	}
	// 故意「短读」：只返回实际拥有的字节（模拟不校验长度的后端）。
	stop := min(off+size, int64(len(data)))
	if off >= stop {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	return io.NopCloser(bytes.NewReader(data[off:stop])), nil
}

// TestOpenRangeRead_NoRangeInnerCachesOnlyRequestedSpan 锁定「底层无区间能力」时的落盘
// 语义：窗口回源必须**按需截取**后落盘，绝不能把整文件读的全部字节当成窗口条目。
//
// 缺陷场景（2026-12-02）：inner 未实现 RangeReader 时 fetchSegment 整文件读并跳过前缀，
// 若调用方拿到远超窗口的字节而不裁剪，`storePart` 会把整份内容（可能几百 MiB）记为
// 一个 4 MiB 窗口的 clean 条目 ⇒ 记账/淘汰/配额全部失真，且窗口读命中会读到越界数据。
func TestOpenRangeRead_NoRangeInnerCachesOnlyRequestedSpan(t *testing.T) {
	t.Parallel()
	const p = "alice/user/videos/a.bin"
	// 3 个窗口 + 100 字节：请求落在 W1，验证落盘窗口条目大小 = 窗口跨度而非整文件。
	data := bytes.Repeat([]byte{0x33}, int(3*testWindow+100))
	inner := newFakeFS(map[string][]byte{p: data}) // 未实现 RangeReader
	pool := newCachePool(t, 8*testWindow)
	f := mustCachedFS(t, inner, pool, cache.FSOptions{Volume: "v"})

	got := readRange(t, f, p, testWindow+10, 32)
	if !bytes.Equal(got, data[testWindow+10:testWindow+42]) {
		t.Fatal("区间内容与源不一致")
	}
	partRef := cache.EntryRef{Owner: "alice", Volume: "v", Path: p,
		Part: &cache.Part{Window: 1, Off: testWindow, End: 2 * testWindow}}
	e, ok := pool.Lookup(partRef)
	if !ok {
		t.Fatal("应落 W1 窗口条目")
	}
	if e.Size != testWindow {
		t.Fatalf("窗口条目大小 = %d，期望恰好一个窗口 %d（整文件字节被当成窗口 ⇒ 记账失真）",
			e.Size, testWindow)
	}
	// 窗口条目内容必须是该窗口的原字节（越界数据不得进入缓存）。
	gotAll, rerr := readLocal(t, pool, partRef)
	if rerr != nil {
		t.Fatalf("读窗口条目物理内容: %v", rerr)
	}
	if int64(len(gotAll)) != testWindow || gotAll[0] != data[testWindow] {
		t.Fatalf("窗口条目内容错误：len=%d", len(gotAll))
	}
}
