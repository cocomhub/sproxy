// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package auditview

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// shortRangeFS 让冷段区间读提前 EOF（返回字节少于请求长度），验证 handler 不以 200 下发短读。
type shortRangeFS struct{ syncpkg.FS }

func (shortRangeFS) OpenRangeRead(context.Context, string, int64, int64) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("x")), nil
}

// TestHandleColdSegment_ShortReadIs500NotPartial200 冷段区间读短读必须 500（不得先写
// 200+Content-Length=N 再只下发 1 字节；也不得带着错误 Content-Type/Content-Length 回 500）。
func TestHandleColdSegment_ShortReadIs500NotPartial200(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rel := writeColdSeg(t, dir, 3)
	fsys := syncpkg.NewLocalFS(dir, nil)
	s := New(Deps{
		ReadAllowed: avAllow,
		ColdFS:      func() syncpkg.FS { return shortRangeFS{fsys} },
	})
	rec := httptest.NewRecorder()
	s.HandleColdSegment(rec, avReq("/api/audit/cold/seg?path="+rel+"&offset=0&length=16"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("短读必须 500，got %d body=%q", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); strings.Contains(ct, "ndjson") {
		t.Fatalf("失败响应不应保留 x-ndjson Content-Type，got %q", ct)
	}
	if cl := rec.Header().Get("Content-Length"); cl != "" {
		t.Fatalf("失败响应不应带区间 Content-Length，got %q", cl)
	}
}
