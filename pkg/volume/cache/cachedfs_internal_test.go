// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"bytes"
	"context"
	"io"
	stdfs "io/fs"
	"path/filepath"
	"sync"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// stubFS 是包内测试用的最小内存 FS（只实现读路径真正会用到的方法）。
type stubFS struct {
	mu    sync.Mutex
	data  map[string]string
	opens int
}

func newStubFS(data map[string]string) *stubFS { return &stubFS{data: data} }

func (s *stubFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) { return nil, nil }

func (s *stubFS) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data[p]
	if !ok {
		return nil, nil
	}
	return &syncpkg.Entry{Name: filepath.Base(p), Path: p, Size: int64(len(d))}, nil
}

func (s *stubFS) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	s.mu.Lock()
	s.opens++
	d, ok := s.data[p]
	s.mu.Unlock()
	if !ok {
		return nil, &stdfs.PathError{Op: "open", Path: p, Err: stdfs.ErrNotExist}
	}
	return io.NopCloser(bytes.NewReader([]byte(d))), nil
}

func (s *stubFS) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return nil
}
func (s *stubFS) Rename(context.Context, string, string) error { return nil }
func (s *stubFS) Delete(context.Context, string) error         { return nil }
func (s *stubFS) MakeDir(context.Context, string) error        { return nil }

func (s *stubFS) openCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opens
}

// openTestCachedFS 用独立临时目录的状态库与单盘池构造被测装饰器（包内版本，便于注入单飞参数）。
func openTestCachedFS(t *testing.T, inner syncpkg.FS, volume string) *CachedFS {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(filepath.Join(dir, "snapshot.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pool, err := Open(Config{
		Storages:      []Storage{{Index: 0, Root: filepath.Join(dir, "disk"), MaxBytes: 1 << 20}},
		Store:         store,
		Watermark:     1,
		MaxEntryBytes: 1 << 20,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	f, ferr := NewCachedFS(inner, pool, FSOptions{Volume: volume})
	if ferr != nil {
		t.Fatalf("NewCachedFS: %v", ferr)
	}
	return f
}

// TestFlights_WaitTimeoutFailsOpen 锁定 I3 的超时分支：leader 长期持有单飞名额（句柄泄漏）
// 时，follower 必须在等待上限后**放弃去重自行回源**，既不阻塞也不报错。
func TestFlights_WaitTimeoutFailsOpen(t *testing.T) {
	t.Parallel()
	const p = "alice/user/docs/a.txt"
	inner := newStubFS(map[string]string{p: "payload"})
	f := openTestCachedFS(t, inner, "v")

	leader, err := f.OpenRead(context.Background(), p)
	if err != nil {
		t.Fatalf("leader OpenRead: %v", err)
	}
	t.Cleanup(func() { _ = leader.Close() }) // 用例结束时释放（模拟长持有期间）
	if _, rerr := io.ReadFull(leader, make([]byte, 2)); rerr != nil {
		t.Fatalf("leader 部分读取: %v", rerr)
	}

	f.flights.wait = 30 * time.Millisecond // 注入短等待上限（生产默认 1min）

	start := time.Now()
	got := make(chan string, 1)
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
		got <- string(b)
	}()
	select {
	case v := <-got:
		if v != "payload" {
			t.Fatalf("follower 读取 = %q", v)
		}
	case e := <-errCh:
		t.Fatalf("follower 应超时后 fail-open 回源而不是报错：%v", e)
	case <-time.After(10 * time.Second):
		t.Fatal("follower 在单飞等待上限后仍阻塞")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("follower 回源耗时 %v，未按注入的等待上限超时", elapsed)
	}
	if n := inner.openCount(); n != 2 {
		t.Fatalf("leader + follower 应各回源一次：opens=%d", n)
	}
	if _, ok := f.currentPool().Lookup(EntryRef{Owner: "alice", Volume: "v", Path: p}); !ok {
		t.Fatal("follower 回源后应提交缓存条目")
	}
}

// TestFlights_EnterReleasesOnAbort 锁定 abort 路径释放名额（follower 之后能立即拿到）。
func TestFlights_EnterReleasesOnAbort(t *testing.T) {
	t.Parallel()
	f := openTestCachedFS(t, newStubFS(nil), "v")
	key := "v\x00alice/user/docs/a.txt"

	first := f.flights.enter(context.Background(), key)
	released := make(chan func(), 1)
	go func() {
		released <- f.flights.enter(context.Background(), key)
	}()
	select {
	case <-released:
		t.Fatal("名额未释放时不得立即获取")
	case <-time.After(50 * time.Millisecond):
	}
	first()
	select {
	case second := <-released:
		second()
	case <-time.After(10 * time.Second):
		t.Fatal("名额释放后等待者未被唤醒")
	}
	f.flights.mu.Lock()
	defer f.flights.mu.Unlock()
	if len(f.flights.res) != 0 {
		t.Fatalf("引用归零后单飞表应清空：%d", len(f.flights.res))
	}
}
