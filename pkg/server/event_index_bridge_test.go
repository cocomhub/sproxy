// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"log/slog"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/eventbus"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestEventBridge_ReloadOnFileChange 验证事件总线 → 副本索引失效桥接。
func TestEventBridge_ReloadOnFileChange(t *testing.T) {
	t.Parallel()
	bus := eventbus.NewEventBus()
	svc := &fakeIndexService{applyRev: true}
	b := newEventIndexBridge(bus, svc, slog.Default())
	b.Start()
	defer b.Stop()
	// 发布 upload 事件（ownerA/rel）→ 桥接应触发 InvalidateIndex。
	bus.OnFileEvent(files.EventUpload, "ownerA", "a.txt", 10)
	// **条件等待**（零固定等待）：fake 在一次加锁内同时更新计数与 owner，
	// 因此一次观察即可断言两者一致（见 server_test_common_test.go 的说明）。
	testutil.WaitFor(t, testutil.ScaleTimeout(3*time.Second), func() bool {
		return svc.invalidatedCount() > 0
	}, func() string { return "事件发布后 InvalidateIndex 未被调用" })
	if got := svc.invalidatedOwner(); got != "ownerA" {
		t.Fatalf("owner = %s, want ownerA", got)
	}
}

// TestEventBridge_OnlyFileActions 验证非文件事件（读面）不触发。
func TestEventBridge_OnlyFileActions(t *testing.T) {
	t.Parallel()
	bus := eventbus.NewEventBus()
	svc := &fakeIndexService{applyRev: true}
	b := newEventIndexBridge(bus, svc, slog.Default())
	b.Start()
	defer b.Stop()
	bus.OnFileEvent("unknown.action", "ownerA", "x.txt", 1)
	// **确定性屏障**（替代「睡 200ms 再断言没发生」）：桥接是 100ms 轮询 + 一次 drain 取走
	// 全部待处理事件（顺序保持）⇒ 紧接着发一条**文件**事件，等「失效计数 > 0」即可确认
	// 前面那条非法事件也已被处理过。断言「只有文件事件产生了失效」才有意义。
	bus.OnFileEvent(files.EventUpload, "ownerA", "barrier.txt", 1)
	testutil.WaitFor(t, testutil.ScaleTimeout(3*time.Second), func() bool {
		return svc.invalidatedCount() > 0
	}, func() string { return "屏障文件事件未被处理" })
	if got := svc.invalidatedCount(); got != 1 {
		t.Fatalf("非文件事件不应触发失效，实际失效次数 = %d", got)
	}
}
