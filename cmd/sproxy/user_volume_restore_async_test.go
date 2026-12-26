// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	"github.com/cocomhub/sproxy/pkg/testutil"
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

// TestRestoreUserVolumesAsync_RetriesFailedVolume 锁启动恢复失败后的后台退避自动重试：
// 首次构造失败 → failed 回调 + 卷未注册；后续重试成功 → 卷进卷集 + ok 回调。
func TestRestoreUserVolumesAsync_RetriesFailedVolume(t *testing.T) {
	t.Parallel()
	const typ = "user-vol-restore-retry-flaky"
	var attempts atomic.Int32
	registry.RegisterBackend(typ, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
		if attempts.Add(1) == 1 {
			return nil, errors.New("injected transient startup failure")
		}
		return &fakeUVRestoreBackend{}, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })
	store := uservolume.New(t.TempDir())
	if err := store.Create("alice", uservolume.Volume{Name: "flaky", Type: typ}); err != nil {
		t.Fatalf("store.Create: %v", err)
	}
	set := registry.NewSet([]volume.Volume{}, nil, map[string]registry.ExternalBackend{}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	var failedSeen, okSeen atomic.Int32
	restore, err := restoreUserVolumesAsync(ctx, nil, set, store, discardLoggerMain(), restoreObserver{
		retryBase: 5 * time.Millisecond,
		retryMax:  10 * time.Millisecond,
		failed: func(owner, name, reason string) {
			if owner == "alice" && name == "flaky" {
				failedSeen.Add(1)
			}
		},
		ok: func(owner, name string) {
			if owner == "alice" && name == "flaky" {
				okSeen.Add(1)
			}
		},
	})
	if err != nil {
		t.Fatalf("restoreUserVolumesAsync: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		restore.waitShutdown(discardLoggerMain())
	})
	select {
	case <-restore.done:
	case <-time.After(3 * time.Second):
		t.Fatal("首次恢复未在期限内完成")
	}
	if failedSeen.Load() < 1 {
		t.Fatal("首次失败应回调 failed")
	}
	testutil.WaitFor(t, 3*time.Second, func() bool { return set.External("flaky") != nil }, "后台重试未在期限内恢复卷（attempts=%d）", attempts.Load())
	if attempts.Load() < 2 {
		t.Fatalf("应至少重试一次（attempts=%d）", attempts.Load())
	}
	if okSeen.Load() < 1 {
		t.Fatal("重试成功应回调 ok")
	}
}

// TestRestoreUserVolumesAsync_StopsRetryWhenRecordDeleted 锁重试不自动复活已删除记录：
// 首次失败后 store 删除卷，后续重试见记录不存在即退出，不再尝试构造。
func TestRestoreUserVolumesAsync_StopsRetryWhenRecordDeleted(t *testing.T) {
	t.Parallel()
	const typ = "user-vol-restore-retry-deleted"
	var attempts atomic.Int32
	secondAttempt := make(chan struct{}, 1)
	registry.RegisterBackend(typ, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
		if attempts.Add(1) > 1 {
			select {
			case secondAttempt <- struct{}{}:
			default:
			}
		}
		return nil, errors.New("always fail")
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })
	store := uservolume.New(t.TempDir())
	if err := store.Create("alice", uservolume.Volume{Name: "gone", Type: typ}); err != nil {
		t.Fatalf("store.Create: %v", err)
	}
	set := registry.NewSet([]volume.Volume{}, nil, map[string]registry.ExternalBackend{}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	restore, err := restoreUserVolumesAsync(ctx, nil, set, store, discardLoggerMain(), restoreObserver{
		retryBase: 40 * time.Millisecond,
		retryMax:  80 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("restoreUserVolumesAsync: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		restore.waitShutdown(discardLoggerMain())
	})
	select {
	case <-restore.done:
	case <-time.After(3 * time.Second):
		t.Fatal("首次恢复未在期限内完成")
	}
	if err := store.Delete("alice", "gone"); err != nil {
		t.Fatalf("store.Delete: %v", err)
	}
	select {
	case <-secondAttempt:
		t.Fatal("记录已删除后不得再重试构造")
	case <-time.After(120 * time.Millisecond):
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("记录已删除后不得再重试构造（attempts=%d，期望 1）", got)
	}
	if set.External("gone") != nil {
		t.Fatal("已删除记录不得被恢复注册")
	}
}

// TestRestoreUserVolumesAsync_RetryStartsWhileOtherVolumeStillScanning 锁失败卷的自动重试
// 不等待其它慢卷初始扫描结束：慢卷阻塞期间，失败卷已开始退避重试并成功恢复。
func TestRestoreUserVolumesAsync_RetryStartsWhileOtherVolumeStillScanning(t *testing.T) {
	t.Parallel()
	const slowType = "user-vol-retry-now-slow"
	const flakyType = "user-vol-retry-now-flaky"
	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce sync.Once
	var flakyAttempts atomic.Int32
	registry.RegisterBackend(slowType, func(ctx context.Context, _ volume.Volume) (registry.ExternalBackend, error) {
		enterOnce.Do(func() { close(entered) })
		select {
		case <-release:
			return &fakeUVRestoreBackend{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	registry.RegisterBackend(flakyType, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
		if flakyAttempts.Add(1) == 1 {
			return nil, errors.New("injected transient failure")
		}
		return &fakeUVRestoreBackend{}, nil
	})
	t.Cleanup(func() {
		registry.UnregisterBackendForTest(slowType)
		registry.UnregisterBackendForTest(flakyType)
	})
	store := uservolume.New(t.TempDir())
	for _, v := range []uservolume.Volume{
		{Name: "a-slow", Type: slowType},
		{Name: "b-flaky", Type: flakyType},
	} {
		if err := store.Create("alice", v); err != nil {
			t.Fatalf("store.Create(%s): %v", v.Name, err)
		}
	}
	set := registry.NewSet([]volume.Volume{}, nil, map[string]registry.ExternalBackend{}, nil, "")
	t.Cleanup(func() { _ = set.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	restore, err := restoreUserVolumesAsync(ctx, nil, set, store, discardLoggerMain(), restoreObserver{
		retryBase: 5 * time.Millisecond,
		retryMax:  10 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("restoreUserVolumesAsync: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		restore.waitShutdown(discardLoggerMain())
	})
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("慢卷未开始扫描")
	}
	testutil.WaitFor(t, 2*time.Second, func() bool { return set.External("b-flaky") != nil },
		"慢卷扫描期间失败卷重试未独立开始（attempts=%d）", flakyAttempts.Load())
	if set.External("a-slow") != nil {
		t.Fatal("慢卷未释放前不应已完成注册")
	}
	close(release)
	select {
	case <-restore.done:
	case <-time.After(3 * time.Second):
		t.Fatal("全部恢复完成后 done 应关闭")
	}
}

func TestNextRestoreRetryDelay(t *testing.T) {
	t.Parallel()
	if got := nextRestoreRetryDelay(0, 30*time.Second, 10*time.Minute); got != 30*time.Second {
		t.Fatalf("attempt0=%v，want 30s", got)
	}
	if got := nextRestoreRetryDelay(1, 30*time.Second, 10*time.Minute); got != 60*time.Second {
		t.Fatalf("attempt1=%v，want 60s", got)
	}
	if got := nextRestoreRetryDelay(10, 30*time.Second, 10*time.Minute); got != 10*time.Minute {
		t.Fatalf("封顶=%v，want 10m", got)
	}
}
