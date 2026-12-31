// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/notify"
)

// ctxProbeNotifier 记录 Send 时收到的 ctx 状态（测试放行后才检查，确保取消发生在 Send 前）。
type ctxProbeNotifier struct {
	proceed chan struct{}
	done    chan struct{}
	once    sync.Once

	mu     sync.Mutex
	ctxErr error
}

func (n *ctxProbeNotifier) Name() string { return "probe" }
func (n *ctxProbeNotifier) Send(ctx context.Context, _ notify.NotifyMessage) error {
	<-n.proceed
	err := ctx.Err()
	n.mu.Lock()
	n.ctxErr = err
	n.mu.Unlock()
	n.once.Do(func() { close(n.done) })
	return err
}
func (n *ctxProbeNotifier) err() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ctxErr
}

// TestRecordAudit_NotifyDispatchSurvivesRequestCancel 锁定审计→异步通知不得继承请求取消：
// RecordAudit 在 handler 内调用后请求立即返回并取消 ctx；若把请求 ctx 直接交给异步
// goroutine，渠道 Send（NewRequestWithContext）必报 context canceled，审计通知全部丢失。
func TestRecordAudit_NotifyDispatchSurvivesRequestCancel(t *testing.T) {
	t.Parallel()
	probe := &ctxProbeNotifier{proceed: make(chan struct{}), done: make(chan struct{})}
	nc := notify.NewNotifyCenter(config.NotifyConfig{
		Retry: 1,
		Rules: []config.NotifyRule{{Action: "*", Channels: []string{"probe"}}},
	}, slog.New(slog.DiscardHandler))
	nc.Register(probe)
	h := &Handlers{notifyCenter: nc, auditLogger: slog.New(slog.DiscardHandler)}

	ctx, cancel := context.WithCancel(context.Background())
	h.RecordAudit(ctx, AuditEvent{Action: "file.delete", ObjectType: "file", Object: "a.txt", Result: AuditResultSuccess})
	cancel() // 模拟 handler 返回后 net/http 取消请求 ctx
	close(probe.proceed)

	select {
	case <-probe.done:
	case <-time.After(2 * time.Second):
		t.Fatal("通知发送未在预期时间内执行（异步 dispatch 被取消阻塞）")
	}
	if got := probe.err(); got != nil {
		t.Fatalf("Send 收到已取消 ctx（err=%v）：审计异步通知不得继承请求取消", got)
	}
	nc.Close()
}
