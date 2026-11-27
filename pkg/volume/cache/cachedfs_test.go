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

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// testWindow 是部分条目的对齐窗口（与实现常量一致，测试用于构造期望的 Part 身份）。
const testWindow int64 = 4 << 20

// fakeFS 是内存 FS：可统计 OpenRead/Stat 次数，用于断言「命中本地后不再回源」。
type fakeFS struct {
	mu        sync.Mutex
	files     map[string][]byte
	openCount int
	statCount int
}

func newFakeFS(files map[string][]byte) *fakeFS {
	return &fakeFS{files: files}
}

func (f *fakeFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) { return nil, nil }

func (f *fakeFS) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statCount++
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

func (f *fakeFS) MakeDir(context.Context, string) error { return nil }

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
	f := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v"})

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
	f := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v"})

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
	f := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v"})

	if got := readAll(t, f, p); got != "payload" {
		t.Fatalf("首次读取 = %q", got)
	}
	// 模拟物理文件被外部清理：Lookup 自愈为未命中，读路径必须回源（fail-open）。
	if err := os.Remove(filepath.Join(pool.Root(0), filepath.FromSlash(p))); err != nil {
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
	f := cache.NewCachedFS(newFakeFS(nil), newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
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
			f := cache.NewCachedFS(inner, pool, tc.opts(t))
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
			f := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v", Entry: tc.entry})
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
	f := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v"})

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
	f := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v"})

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
	f := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v"})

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
	f := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v"})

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
	f := cache.NewCachedFS(inner, newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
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
	if _, err := f.OpenRangeRead(ctx, p, 8, 5); err == nil {
		t.Fatal("offset+size 越出文件大小必须报错")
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

func TestStat_LocalOnlySynthesized(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/local.txt"
	inner := newFakeFS(nil) // 远端没有该对象
	pool := newCachePool(t, 1<<20)
	f := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v"})

	h, err := pool.BeginWrite(wholeRef(p), 9)
	if err != nil {
		t.Fatalf("BeginWrite: %v", err)
	}
	if _, werr := h.Write([]byte("localdata")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h.Commit(9, cache.StateLocalOnly); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}

	e, err := f.Stat(context.Background(), p)
	if err != nil || e == nil {
		t.Fatalf("Stat = %+v, %v", e, err)
	}
	if e.Size != 9 || e.IsDir {
		t.Fatalf("local_only 合成元信息 = %+v", e)
	}
	if e.MTime == 0 {
		t.Fatal("local_only 合成元信息应包含 mtime")
	}
}

func TestWriteDeleteInvalidate(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newFakeFS(map[string][]byte{p: []byte("old")})
	pool := newCachePool(t, 1<<20)
	f := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v"})

	if got := readAll(t, f, p); got != "old" {
		t.Fatalf("首次读取 = %q", got)
	}
	if err := f.WriteFile(context.Background(), syncpkg.LogicalKey{}, p, strings.NewReader("new"), 3, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, ok := pool.Lookup(wholeRef(p)); ok {
		t.Fatal("覆盖写成功后应失效旧条目")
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
	f := cache.NewCachedFS(inner, newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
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
	f := cache.NewCachedFS(newFakeFS(nil), newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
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
	f := cache.NewCachedFS(inner, newCachePool(t, 1<<20), cache.FSOptions{Volume: "v"})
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
	f := cache.NewCachedFS(inner, pool, cache.FSOptions{Volume: "v"})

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
