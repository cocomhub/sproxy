// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

// validate_source_ctx_test.go 锁定「分享源可读性探测**用请求上下文**」。
//
// 缺陷（2026-12-13 修）：`validateSourceFile` 里是 `src.OpenRead(context.Background())`
// —— 外部卷上一次 OpenRead 可能就是一次网络往返，客户端已断开却仍占着 goroutine 与
// 后端配额，且无法被请求超时/取消中断。
//
// 回归守卫：把请求 ctx 传下去后，FS 侧必须能观察到「ctx 已取消」。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// openRecorderFS 记录 OpenRead 拿到的 ctx（其余 FS 方法由嵌入的接口占位）。
type openRecorderFS struct {
	syncpkg.FS
	gotCtx context.Context
}

func (f *openRecorderFS) OpenRead(ctx context.Context, _ string) (io.ReadCloser, error) {
	f.gotCtx = ctx
	if err := ctx.Err(); err != nil {
		return nil, err // 取消时返回 ctx 错误（真实后端行为）
	}
	// ctx 未取消 ⇒ 打开成功：让「传错上下文」的回归**由断言报出**，而不是 nil panic。
	return io.NopCloser(strings.NewReader("")), nil
}

// TestValidateSourceFile_PropagatesRequestContext 取消的请求 ctx 必须传到 OpenRead。
func TestValidateSourceFile_PropagatesRequestContext(t *testing.T) {
	t.Parallel()
	fs := &openRecorderFS{}
	src := &sourceview.Source{Volume: "v", Rel: "user/f.bin", FS: fs, Key: "user/f.bin", Size: 1}
	s := &Service{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // 客户端已断开
	rec := httptest.NewRecorder()
	if s.validateSourceFile(ctx, rec, src) {
		t.Fatal("打开失败（ctx 取消）时不得返回 true")
	}
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("可读性探测失败应 500，got %d（%s）", rec.Code, rec.Body.String())
	}
	if fs.gotCtx == nil {
		t.Fatal("OpenRead 未被调用")
	}
	if fs.gotCtx.Err() == nil {
		t.Fatal("必须把**请求 ctx** 传给 OpenRead（旧实现传 Background ⇒ 取消失效）")
	}
	if _, ok := fs.gotCtx.Deadline(); ok && fs.gotCtx.Err() == nil {
		t.Fatal("不应自行包一层与请求无关的上下文")
	}
}
