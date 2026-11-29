// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache

// storage_health_internal_test.go 钉住 Important-6：动态盘不因「没有 MaxBytes」而永不淘汰；
// 本地盘级写错误（ENOSPC）把盘回标不可用，选盘器跳过，探测恢复后重新可用。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestIsStorageUnavailableErr 锁定磁盘级错误的平台判定口径：磁盘满/只读/IO 错误 ⇒ 整盘
// 不可用；权限/路径类错误只是局部失败，不得把整盘禁用。
func TestIsStorageUnavailableErr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"ENOSPC", syscall.ENOSPC, true},
		{"permission", errLocalPermission, false},
		{"wrapped ENOSPC", wrapLocalErr(syscall.ENOSPC), true},
		{"wrapped permission", wrapLocalErr(errLocalPermission), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isStorageUnavailableErr(tc.err); got != tc.want {
				t.Fatalf("isStorageUnavailableErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// TestEvictWorker_DynamicDiskTriggersOnLowAvailable 锁定动态盘的派生淘汰：Available 跌破
// ReserveMin 时按缺口超额淘汰（以 Used 为基准），而不是像修复前那样永远 known=false。
func TestEvictWorker_DynamicDiskTriggersOnLowAvailable(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	store, err := OpenStore(filepath.Join(base, "meta", "pool.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	p, err := Open(Config{
		Storages: []Storage{{Index: 0, Root: filepath.Join(base, "disk"), MaxBytes: 0,
			Available: 1000, AvailableKnown: true}},
		Store:         store,
		Watermark:     1,
		ReserveMin:    100,
		MaxEntryBytes: 1 << 20,
		Volumes:       []string{"v"},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	for i := range 5 {
		ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/f" + string(rune('a'+i))}
		h, berr := p.BeginWrite(ref, 100)
		if berr != nil {
			t.Fatalf("BeginWrite(%d): %v", i, berr)
		}
		if _, werr := h.Write(make([]byte, 100)); werr != nil {
			t.Fatalf("Write(%d): %v", i, werr)
		}
		if cerr := h.Commit(100, StateClean); cerr != nil {
			t.Fatalf("Commit(%d): %v", i, cerr)
		}
	}
	// 物理可用量跌破 ReserveMin：缺口 = 100-10 = 90 ⇒ target = 500-90 = 410 ⇒ 淘汰一组。
	if serr := p.SetAvailable(0, 10); serr != nil {
		t.Fatalf("SetAvailable: %v", serr)
	}
	target, known := p.sel.EvictTarget(0)
	if !known || target != 410 {
		t.Fatalf("动态盘淘汰目标 = (%d, %v), want (410, true)", target, known)
	}
	w := p.NewEvictWorker(time.Hour)
	w.RunOnce(context.Background())
	if got := len(p.Entries()); got != 4 {
		t.Fatalf("动态盘应触发一轮超额淘汰（500→400）：entries=%d, want 4", got)
	}
}

// TestMarkStorageUnavailable_SkipThenRecover 锁定 ENOSPC 回标与恢复：标记后选盘器跳过该盘
// （写入 fail-open 为 ErrNoStorage），一次成功的容量探测（SetAvailable>=0）后重新可用。
func TestMarkStorageUnavailable_SkipThenRecover(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t, "v")
	if err := p.MarkStorageUnavailable(0); err != nil {
		t.Fatalf("MarkStorageUnavailable: %v", err)
	}
	if !p.StorageUsage()[0].Unavailable {
		t.Fatal("标记后盘必须显示不可用")
	}
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	if _, err := p.BeginWrite(ref, 10); !errors.Is(err, ErrNoStorage) {
		t.Fatalf("不可用盘不得被选中（fail-open）：%v", err)
	}
	if err := p.MarkStorageUnavailable(42); err == nil {
		t.Fatal("未知盘索引必须返回错误")
	}

	if err := p.SetAvailable(0, 1000); err != nil {
		t.Fatalf("SetAvailable: %v", err)
	}
	if p.StorageUsage()[0].Unavailable {
		t.Fatal("成功探测后必须清除不可用标记（恢复）")
	}
	h, err := p.BeginWrite(ref, 10)
	if err != nil {
		t.Fatalf("恢复后应可写：%v", err)
	}
	h.Abort()
}

// TestTee_LocalENOSPMarksStorageUnavailable 锁定写穿 tee 的磁盘级错误回标：本地写返回
// ENOSPC ⇒ 该盘标记不可用（后续写入不再撞坏盘），且本地副本被放弃（不产生条目）。
func TestTee_LocalENOSPMarksStorageUnavailable(t *testing.T) {
	t.Parallel()
	p, store, _, _ := newInternalRebuildPool(t, "v")
	cfs, err := NewCachedFS(nopReadFS{}, p, FSOptions{Volume: "v"})
	if err != nil {
		t.Fatalf("NewCachedFS: %v", err)
	}
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h, berr := p.BeginWrite(ref, 4)
	if berr != nil {
		t.Fatalf("BeginWrite: %v", berr)
	}
	t.Cleanup(h.Abort)
	h.writeFn = func([]byte) (int, error) { return 0, syscall.ENOSPC }

	tee := &writethroughTee{src: bytes.NewReader([]byte("data")), h: h, pool: p,
		localErr: func(err error) { cfs.markLocalFailure(h, err) }}
	if _, rerr := io.Copy(io.Discard, tee); rerr != nil {
		t.Fatalf("tee 不得把本地错误传播给源消费方：%v", rerr)
	}
	if !p.StorageUsage()[0].Unavailable {
		t.Fatal("ENOSPC 必须把该盘回标为不可用")
	}
	if got := p.Stats().TeeFail; got != 1 {
		t.Fatalf("TeeFail = %d, want 1", got)
	}
	h.Abort()
	if _, ok := store.Get(ref); ok {
		t.Fatal("本地写失败不得产生条目")
	}
}

// TestTeeRead_LocalFailureCountsAndMarks 锁定读回填 tee 的本地写失败也计入 TeeFail 并回标
// 磁盘级错误（Minor 修复：此前只有写穿 tee 计数）。
func TestTeeRead_LocalFailureCountsAndMarks(t *testing.T) {
	t.Parallel()
	p, _, _, _ := newInternalRebuildPool(t, "v")
	ref := EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	h, berr := p.BeginWrite(ref, 4)
	if berr != nil {
		t.Fatalf("BeginWrite: %v", berr)
	}
	t.Cleanup(h.Abort)
	h.writeFn = func([]byte) (int, error) { return 0, syscall.ENOSPC }
	tee := &teeReadCloser{src: io.NopCloser(bytes.NewReader([]byte("data"))), handle: h, expected: 4}
	if _, rerr := io.ReadAll(tee); rerr != nil {
		t.Fatalf("读 path 的本地失败不得传播：%v", rerr)
	}
	if got := p.Stats().TeeFail; got != 1 {
		t.Fatalf("TeeFail = %d, want 1（读回填路径必须计数）", got)
	}
	if !p.StorageUsage()[0].Unavailable {
		t.Fatal("ENOSPC 必须把该盘回标为不可用")
	}
}
