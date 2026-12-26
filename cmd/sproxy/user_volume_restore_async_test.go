// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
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
	done, err := restoreUserVolumesAsync(context.Background(), nil, set, store, discardLoggerMain(),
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
	case <-done:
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
