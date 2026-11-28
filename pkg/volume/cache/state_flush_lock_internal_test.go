// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// state_flush_lock_internal_test.go 锁定 P1 审查要求的锁纪律与快照一致性：
//
//   - Flush 的「取快照（排序 + 克隆）」必须在**读锁**下完成，读者持 RLock 时仍能推进；
//     否则大池淘汰末尾的同步 Flush 会独占整池，把本 PR 消除的读抖动挪到 flush 阶段。
//   - 多文件快照的写序为 local_only 侧文件 → 分片 → 清单；旧侧文件不得覆盖新分片。
//   - 清单分片名必须是 `<base>.s<整数>.json`，防止池名互为前缀时跨池加载。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestStore_FlushSnapshotDoesNotNeedWriteLock 用「读者持 RLock + Flush 快照阶段钩子」做
// 确定性断言：Flush 构造快照不需要写锁。
//
// 变异判据：若把 snapshotForFlushRLocked 改回写锁内执行，本用例在持有 RLock 时永远等不到
// flushSnapshotHook（Flush 卡在 Lock），2s 后红。
func TestStore_FlushSnapshotDoesNotNeedWriteLock(t *testing.T) {
	t.Parallel()
	s := openStoreForTest(t, filepath.Join(t.TempDir(), "state.json"))
	if err := s.Put(Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 1,
		State: StateClean, Storage: 0}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	hooked := make(chan struct{})
	s.flushSnapshotHook = func() { close(hooked) }

	s.mu.RLock()
	done := make(chan error, 1)
	go func() { done <- s.Flush() }()
	select {
	case <-hooked:
		// 快照阶段在读者持 RLock 期间完成 ⇒ 未取写锁。
	case <-time.After(2 * time.Second):
		s.mu.RUnlock()
		t.Fatal("Flush 的快照阶段需要写锁（读者持 RLock 时无法推进）")
	}
	s.mu.RUnlock()
	if err := <-done; err != nil {
		t.Fatalf("Flush: %v", err)
	}
}

// TestFlush_LargePoolReadPeakBounded 锁定「大池 + 真实 Flush」期间读路径峰值有界：
// 5 万条目落真实快照时，Lookup（状态库读锁 + 盘面 Lstat）不应被长时间独占。
func TestFlush_LargePoolReadPeakBounded(t *testing.T) {
	// 该用例要真实写入 5 万条目快照，属 IO 密集回归证据；串行避免并行放大磁盘抖动。
	// sproxy:serial: 需要真实落盘 5 万条目快照，占用较大磁盘带宽
	p, store, _ := newPerfPool(t, 0)
	_ = p
	const n = 50_000
	for i := range n {
		e := Entry{Owner: "o", Volume: "v", Path: "o/user/f-" + strconvItoa(i),
			Size: 1, State: StateClean, Storage: 0, AccessAt: int64(i)}
		if err := p.Commit(e); err != nil {
			t.Fatalf("Commit(%d): %v", i, err)
		}
	}
	hot := EntryRef{Owner: "o", Volume: "v", Path: "o/user/hot"}
	writeInternalClean(t, p, hot, "x")

	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		maxNS int64
		stop  = make(chan struct{})
		ready = make(chan struct{})
	)
	wg.Go(func() {
		close(ready)
		for {
			select {
			case <-stop:
				return
			default:
			}
			start := time.Now()
			_, _ = p.Lookup(hot)
			d := time.Since(start).Nanoseconds()
			mu.Lock()
			if d > maxNS {
				maxNS = d
			}
			mu.Unlock()
		}
	})
	<-ready
	if err := store.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	close(stop)
	wg.Wait()
	peak := time.Duration(maxNS)
	t.Logf("5 万条目真实 Flush 期间 Lookup 峰值 %v", peak)
	if peak > 100*time.Millisecond {
		t.Fatalf("Flush 期间读路径峰值 %v 超过 100ms（快照构造可能又在写锁内）", peak)
	}
}

// TestStore_RejectsForeignShardName 锁定分片名必须是**本池分片子目录**下的
// `<base>.d/<N>.json`：平铺旧形态（`p.s0.json` 是兄弟池 `p.s0` 的主文件名）与其它池的
// 子目录/多级路径一律拒绝（阻断 parser differential 与跨池污染）。
func TestStore_RejectsForeignShardName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "p.json")
	entry := Entry{Owner: "o", Volume: "v", Path: "o/user/a", Size: 1, State: StateClean, Storage: 0}
	data, err := json.Marshal(snapshotFile{Version: stateSnapshotVersion, Gen: 1, Entries: []Entry{entry}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	writeManifest := func(shards ...string) {
		t.Helper()
		man, merr := json.Marshal(stateManifest{Version: stateSnapshotVersion, Gen: 1, Shards: shards})
		if merr != nil {
			t.Fatalf("marshal manifest: %v", merr)
		}
		if werr := os.WriteFile(path, man, 0o600); werr != nil {
			t.Fatalf("写清单: %v", werr)
		}
	}
	for _, foreign := range []string{
		"p.s0.json",     // 旧平铺形态（兄弟池 p.s0 的主文件）
		"p.s0.s1.json",  // 更早的平铺形态
		"q.d/0.json",    // 其它池的分片子目录
		"p.d/0.s1.json", // 非规范数字段
		"p.d/0/1.json",  // 多级路径
		"../p.d/0.json", // 路径穿越
	} {
		// 写入同名文件内容：只有「名校验」拦住它，本用例才真正覆盖 parser differential；
		// 路径穿越用例不落地文件（拒绝与否都由名校验决定）。
		if !strings.Contains(foreign, "..") {
			target := filepath.Join(dir, filepath.FromSlash(foreign))
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				t.Fatalf("MkdirAll(%q): %v", foreign, err)
			}
			if werr := os.WriteFile(target, data, 0o600); werr != nil {
				t.Fatalf("写外来分片 %q: %v", foreign, werr)
			}
		}
		writeManifest(foreign)
		if got := openStoreForTest(t, path).Len(); got != 0 {
			t.Fatalf("外来分片名 %q 必须被拒绝：Len=%d, want 0", foreign, got)
		}
	}

	// 合法数字分片名仍可加载（防过窄拒绝）。
	valid := "p.d/0.json"
	if err := os.MkdirAll(filepath.Join(dir, "p.d"), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if werr := os.WriteFile(filepath.Join(dir, valid), data, 0o600); werr != nil {
		t.Fatalf("写合法分片: %v", werr)
	}
	writeManifest(valid)
	if got := openStoreForTest(t, path).Len(); got != 1 {
		t.Fatalf("合法分片名必须可加载：Len=%d, want 1", got)
	}
}

// strconvItoa 是测试内的小整数格式化（避免额外 import 与 fmt 开销）。
func strconvItoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}
