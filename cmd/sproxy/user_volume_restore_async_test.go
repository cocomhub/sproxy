// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestRestoreUserVolumesAsync_ReturnsImmediatelyAndMarksScanning 锁启动恢复不阻塞：
// 同步阶段只标记 scanning；远程扫描在后台进行；扫描完成前卷不进入卷集（数据面不可用）；
// 完成后 ok 回调+卷可见。
func TestRestoreUserVolumesAsync_ReturnsImmediatelyAndMarksScanning(t *testing.T) {
	t.Parallel()
	const typ = "user-vol-restore-async-test"
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce atomic.Bool
	registry.RegisterBackend(typ, func(ctx context.Context, _ volume.Volume) (registry.ExternalBackend, error) {
		if enterOnce.CompareAndSwap(false, true) {
			close(entered)
		}
		select {
		case <-release:
			return &fakeUVRestoreBackend{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })

	store := uservolume.New(t.TempDir())
	if err := store.Create("alice", uservolume.Volume{Name: "slow", Type: typ}); err != nil {
		t.Fatalf("store.Create: %v", err)
	}
	set := registry.NewSet([]volume.Volume{}, nil, map[string]registry.ExternalBackend{}, nil, "")
	t.Cleanup(func() { _ = set.Close() })

	var scanningSeen, okSeen atomic.Bool
	start := time.Now()
	restore, err := restoreUserVolumesAsync(context.Background(), nil, set, store, discardLoggerMain(),
		restoreObserver{
			scanning: func(owner, name string) {
				if owner == "alice" && name == "slow" {
					scanningSeen.Store(true)
				}
			},
			ok: func(owner, name string) {
				if owner == "alice" && name == "slow" {
					okSeen.Store(true)
				}
			},
		})
	if err != nil {
		t.Fatalf("restoreUserVolumesAsync: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("启动恢复不得阻塞（同步阶段耗时 %v）", elapsed)
	}
	if !scanningSeen.Load() {
		t.Fatal("同步阶段必须标记 scanning（API/UI 提示扫描中）")
	}
	if okSeen.Load() {
		t.Fatal("扫描未完成前不得回调 ok")
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("后台扫描未启动")
	}
	if set.External("slow") != nil {
		t.Fatal("扫描完成前不得注册进卷集（数据面 fail-closed）")
	}
	close(release)
	select {
	case <-restore.done:
	case <-time.After(3 * time.Second):
		t.Fatal("后台恢复未在期限内完成")
	}
	if !okSeen.Load() {
		t.Fatal("扫描完成后必须回调 ok（清除 scanning 状态）")
	}
	if set.External("slow") == nil {
		t.Fatal("扫描完成后必须注册进卷集")
	}
}

// TestRestoreUserVolumesAsync_FastVolumeNotBlockedBySlow 锁并发恢复 + 按卷完成门：
// 一个慢扫描卷不得阻塞同一轮其它健康卷的恢复与等待门关闭。
func TestRestoreUserVolumesAsync_FastVolumeNotBlockedBySlow(t *testing.T) {
	t.Parallel()
	const slowType = "user-vol-restore-parallel-slow"
	const fastType = "user-vol-restore-parallel-fast"
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	registry.RegisterBackend(slowType, func(ctx context.Context, _ volume.Volume) (registry.ExternalBackend, error) {
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return &fakeUVRestoreBackend{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	registry.RegisterBackend(fastType, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
		return &fakeUVRestoreBackend{}, nil
	})
	t.Cleanup(func() {
		registry.UnregisterBackendForTest(slowType)
		registry.UnregisterBackendForTest(fastType)
	})
	store := uservolume.New(t.TempDir())
	for _, v := range []uservolume.Volume{
		{Name: "a-slow", Type: slowType},
		{Name: "z-fast", Type: fastType},
	} {
		if err := store.Create("alice", v); err != nil {
			t.Fatalf("store.Create(%s): %v", v.Name, err)
		}
	}
	set := registry.NewSet([]volume.Volume{}, nil, map[string]registry.ExternalBackend{}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	restore, err := restoreUserVolumesAsync(context.Background(), nil, set, store, discardLoggerMain())
	if err != nil {
		t.Fatalf("restoreUserVolumesAsync: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("慢卷后台恢复未启动")
	}
	fastGate := restore.wait("alice", "z-fast")
	if fastGate == nil {
		t.Fatal("fast 卷应有独立完成门")
	}
	select {
	case <-fastGate:
	case <-time.After(2 * time.Second):
		t.Fatal("慢卷阻塞了 fast 卷恢复（应按有界并发同时推进）")
	}
	if set.External("z-fast") == nil {
		t.Fatal("fast 完成后应已注册进卷集")
	}
	slowGate := restore.wait("alice", "a-slow")
	if slowGate == nil {
		t.Fatal("slow 卷应有独立完成门")
	}
	select {
	case <-slowGate:
		t.Fatal("slow 卷未释放前完成门不得关闭")
	default:
	}
	close(release)
	select {
	case <-slowGate:
	case <-time.After(3 * time.Second):
		t.Fatal("慢卷释放后应完成恢复")
	}
	select {
	case <-restore.done:
	case <-time.After(3 * time.Second):
		t.Fatal("全部恢复完成后 done 应关闭")
	}
}
