// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package eventbus

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/authn"
)

// TestHandleEvents_OwnerCrossAccess 认证 actor 订阅其他 owner 的 SSE 事件流必须 403
// （admin / 匿名隧道桥接除外），不得仅凭 ?owner= 参数读取他人文件事件（路径/大小）。
func TestHandleEvents_OwnerCrossAccess(t *testing.T) {
	t.Parallel()
	requestFor := func(actor, owner, role string) *sseRecorder {
		ctx, cancel := context.WithCancel(context.Background())
		cancel() // 允许请求快速返回（避免长连接阻塞测试）
		ctx = authn.WithActor(ctx, actor)
		if role != "" {
			ctx = authn.WithPrincipal(ctx, &authn.Principal{Owner: actor, Role: role})
		}
		req := httptest.NewRequest(http.MethodGet, "/api/events?owner="+owner, nil).WithContext(ctx)
		rec := newSSERecorder()
		(&Service{}).HandleEvents(rec, req)
		return rec
	}
	if rec := requestFor("alice", "bob", ""); rec.status != http.StatusForbidden {
		t.Fatalf("alice 订阅 bob 事件流必须 403，got %d body=%s", rec.status, rec.snapshot())
	} else if !strings.Contains(rec.snapshot(), "无权") {
		t.Fatalf("403 文案应说明无权，got %q", rec.snapshot())
	}
	if rec := requestFor("alice", "alice", ""); rec.status == http.StatusForbidden {
		t.Fatalf("alice 订阅自己事件流不得 403，got %d", rec.status)
	}
	if rec := requestFor("alice", "bob", string(accesskey.RoleAdmin)); rec.status == http.StatusForbidden {
		t.Fatalf("admin 允许订阅任意 owner，got 403")
	}
	// 隧道内层/匿名桥接 actor 为空时允许显式 owner（既有文档语义）。
	if rec := requestFor("", "alice", ""); rec.status == http.StatusForbidden {
		t.Fatalf("匿名/隧道桥接不得被 403，got %d", rec.status)
	}
	if rec := requestFor("", "alice", ""); !strings.Contains(rec.snapshot(), ": connected") {
		t.Fatalf("匿名/隧道桥接仍应建流，got %q", rec.snapshot())
	}
}
