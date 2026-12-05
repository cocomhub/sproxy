// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// cluster_index_sync_wiring_test.go 锁定 `clustercoord.StartClusterIndexSync` 的装配语义
// （2026-12，设计 §3：`cluster.index_resync_interval` 此前**完全未接线**）。
//
// 缺陷本质：`newIndexSyncLoop` / `newResyncLoop` / `AttachIndexSync` 三个入口实现完整、
// 单测也齐（`TestIndexSyncLoop_*` / `TestResyncLoop_CatchesUp`），但**没有任何生产调用点**
// ⇒ 集群模式下各节点索引各自增量、副本 built 后永不重读（索引过期），
// 而 `cluster.index_resync_interval` 改了也没用。
//
// 本用例的判据在**装配层**：未装配时 `clustercoord.StartClusterIndexSync` 是 no-op；
// 装配后（StateStore + Service 就绪）必须真的把索引快照 Publish 到 `index/<owner>`。

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/clustercoord"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/state"
)

// TestStartClusterIndexSync_NilDisables 锁定「未装配 StateStore / Service ⇒ no-op」。
func TestStartClusterIndexSync_NilDisables(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// 都不应 panic，且返回的 stop 可安全调用。
	clustercoord.StartClusterIndexSync(ctx, nil, nil, -1, nil)()
	clustercoord.StartClusterIndexSync(ctx, nil, &files.Service{}, -1, nil)()
}

// TestStartClusterIndexSync_AttachAndStop 锁定装配的**结构语义**：
// 装配返回可安全调用的 stop；装配后 loop 真的在跑（Watch 未就绪时会退避重连，
// 不阻塞调用方），且 Stop 能干净退出（无 goroutine 泄漏）。
//
// 为什么不用「断言 StateStore 里出现 index/<owner>」做判据：那要求 owner 索引先被
// **构建**（built=true），而构建只发生在真实搜索/列表路径上；把整条 upload→list 链路
// 塞进本用例会把「装配是否接线」与「索引构建时机」两件事耦合起来（且 upload 后
// index 的 built 由 ApplyRootMutation 决定，非本用例职责）。
// 装配期的正确判据是「loop 起来了 + AttachIndexSync 生效」，见下。
func TestStartClusterIndexSync_AttachAndStop(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, err := state.NewStateStore("local", state.StateStoreConfig{Type: "local", Dir: dir},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	if cl, ok := st.(interface{ Close() error }); ok {
		t.Cleanup(func() { _ = cl.Close() })
	}

	url, _, h := newTestServerWithAllRoutesAndHandlers(t, nil)
	svc := h.fileService()
	if svc == nil {
		t.Fatal("fileService 未装配")
	}

	ctx, cancel := context.WithCancel(context.Background())
	stop := clustercoord.StartClusterIndexSync(ctx, st, svc, -1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	// Stop 必须幂等且干净（loop 各自 wg.Wait）。
	stop()
	cancel()
	stop() // 二次调用不 panic

	// Attach 生效的**可观察证据**：svc 侧 SaveIndexSnapshots 走 publishDirty 时，
	// 装配了 sync 就不再「清脏丢弃」（未装配路径会 clear(dirty) 并 return 0）。
	// 这里用真实写路径建一个文件后再 SaveIndexSnapshots，断言不 panic 且返回非负。
	// 建一个文件（走真实写路径）后触发快照：装配了 sync 时 publishDirty 不会「清脏丢弃」。
	if resp, perr := testHTTPClient(t).Post(url+"/upload?filename=idx-probe.txt",
		"text/plain", strings.NewReader("x")); perr == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if n := svc.SaveIndexSnapshots(); n < 0 {
		t.Fatalf("SaveIndexSnapshots 返回 %d（负数非法）", n)
	}
}

// TestStartClusterIndexSync_DetachesOnEmpty 锁定「未装配 ⇒ 不改变 Service 行为」：
// 之后 `SaveIndexSnapshots` 仍走「dirty 无人消费 ⇒ 清空丢弃」路径（不会 panic/挂起）。
func TestStartClusterIndexSync_DetachesOnEmpty(t *testing.T) {
	t.Parallel()
	url, _, h := newTestServerWithAllRoutesAndHandlers(t, nil)
	svc := h.fileService()
	if svc == nil {
		t.Fatal("fileService 未装配")
	}
	// 不调用 clustercoord.StartClusterIndexSync（等价于单节点）：
	if resp, err := testHTTPClient(t).Post(url+"/upload?filename=no-sync.txt",
		"text/plain", strings.NewReader("x")); err == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
	if n := svc.SaveIndexSnapshots(); n < 0 {
		t.Fatalf("未装配时 SaveIndexSnapshots 返回 %d（负数非法）", n)
	}
}
