// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// handlers_lifecycle_race_test.go 钉住「停服不写 `h.volSet` / `h.globalRoot`」。
//
// 为什么：这两个字段**构造后只读**，被 200+ 处请求路径读取（如 `auditVolumeFallback`）。
// 停服时若把它们置 nil，就与仍在收尾的在途请求构成 **field 级数据竞态**（CI `-race` 实测：
// remote-read 的 handler goroutine 在 Tunnel.Serve 返回后仍在处理请求，此时 `Close()` 已把
// `volSet` 置 nil ⇒ `WARNING: DATA RACE` + 一串无关测试连带红）。同一教训在
// `stopRemainingServices` 的 `auditJournal` 注释里已有记载。
//
// 「只关一次」的语义由 `closeRootsOnce` 单飞承担，不依赖置 nil。

import (
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestHandlers_CloseDoesNotNilVolumeFields 钉住停服后卷字段仍可安全读取。
// 变异验证：在 closeStorageRoots 里恢复 `h.volSet = nil` / `h.globalRoot = nil` ⇒ 本用例红
// （nil 断言必红；并发部分在 -race 下同时命中竞态）。
func TestHandlers_CloseDoesNotNilVolumeFields(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeSvc()
	if h.volSet == nil {
		t.Fatal("测试夹具应有卷集合")
	}

	// 模拟在途请求：持续做「读 volSet」的审计兜底（生产里由 handler goroutine 调用）。
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					_ = h.auditVolumeFallback(AuditEvent{ObjectType: "file", Action: "probe"})
				}
			}
		})
	}
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	close(stop)
	wg.Wait()

	if h.volSet == nil {
		t.Fatal("停服不应把 volSet 置 nil：字段构造后只读，写入会与在途请求构成数据竞态（-race 必捕）")
	}
	if h.globalRoot == nil {
		t.Fatal("停服不应把 globalRoot 置 nil：同上")
	}
}

// TestHandlers_CloseTwiceIsSafe 钉住「只关一次」由单飞承担（不靠置 nil 表达幂等）。
func TestHandlers_CloseTwiceIsSafe(t *testing.T) {
	t.Parallel()
	cfg := Default()
	cfg.StorageRoot = t.TempDir()
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: cfg.StorageRoot}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("cfg.Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.wireUserVolumeSvc()
	if err := h.Close(); err != nil {
		t.Fatalf("首次 Close: %v", err)
	}
	if err := h.Close(); err != nil {
		t.Fatalf("二次 Close 应幂等: %v", err)
	}
}

// TestClose_WaitsForRegisteredLoops 锁定 Phase 5 / P5-A 的核心契约：
// `Handlers.Close()` 返回时，**经 lifecycle.Group 登记的后台循环必须已退出**。
//
// 为什么必须钉：这些循环（镜像 / 索引快照 / 冷热分层 / 保留期 / 凭据轮换）在退出前
// 会写盘；若 Close 只发停止信号而不等待，进程/测试在「关闭后」仍会看到迟到写
// （生产：优雅停服丢最后一次落盘；测试：TempDir 清理报 "directory is not empty"）。
// 这类缺陷只在关机瞬间出现，常规用例抓不到。
func TestClose_WaitsForRegisteredLoops(t *testing.T) {
	t.Parallel()
	h := &Handlers{}
	entered := make(chan struct{})
	release := make(chan struct{})
	exited := make(chan struct{})
	h.loops.Go("probe", func(stop <-chan struct{}) {
		<-stop
		close(entered)
		<-release // 收尾（模拟写盘）在测试放行后完成
		close(exited)
	})

	closeReturned := make(chan error, 1)
	go func() { closeReturned <- h.Close() }()
	// 有界等待：`Close` 若根本没调用 `StopAndWait`，这里必须**快速失败**而不是挂到包超时。
	select {
	case <-entered:
	case <-time.After(testutil.ScaleTimeout(2 * time.Second)):
		t.Fatal("Close 未向登记循环发出停止信号（loops.StopAndWait 未被调用）")
	}
	select {
	case <-closeReturned:
		t.Fatal("Close 在循环收尾完成前就返回了（未等待退出）")
	default:
	}
	close(release)
	if err := <-closeReturned; err != nil {
		t.Fatalf("Close: %v", err)
	}
	select {
	case <-exited:
	default:
		t.Fatal("Close 返回时后台循环仍在运行（未等待退出）")
	}
}
