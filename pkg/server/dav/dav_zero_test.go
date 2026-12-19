// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package dav

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
)

// TestHandler_WebDAVZeroByteFile 锁定 WebDAV 挂载面的 0 字节文件常规功能：
// PUT(0B) → HEAD/GET/PROPFIND → 覆盖非空 → 覆盖回 0B → COPY/MOVE → DELETE，sidecar 同步。
func TestHandler_WebDAVZeroByteFile(t *testing.T) {
	t.Parallel()
	f := newHandlerFixture(t, "alice", testMetaPolicy{})
	if rec := doDavRequest(t, f.svc, "MKCOL", "/dav/docs", "", nil); rec.Code != http.StatusCreated {
		t.Fatalf("MKCOL = %d body=%q", rec.Code, rec.Body.String())
	}
	putRec := doDavRequest(t, f.svc, http.MethodPut, "/dav/docs/zero.bin", "", nil)
	if putRec.Code != http.StatusCreated {
		t.Fatalf("PUT 0B = %d body=%q", putRec.Code, putRec.Body.String())
	}
	if _, err := f.tenant.Root().Stat(meta.MetaPath("user/docs/zero.bin")); err != nil {
		t.Fatalf("PUT 0B 后应有 sidecar: %v", err)
	}
	if rec := doDavRequest(t, f.svc, http.MethodHead, "/dav/docs/zero.bin", "", nil); rec.Code != http.StatusOK {
		t.Fatalf("HEAD 0B = %d body=%q", rec.Code, rec.Body.String())
	}
	getRec := doDavRequest(t, f.svc, http.MethodGet, "/dav/docs/zero.bin", "", nil)
	if getRec.Code != http.StatusOK || getRec.Body.Len() != 0 {
		t.Fatalf("GET 0B = %d len=%d", getRec.Code, getRec.Body.Len())
	}
	propRec := doDavRequest(t, f.svc, "PROPFIND", "/dav/docs", "", map[string]string{"Depth": "1"})
	if propRec.Code != http.StatusMultiStatus || !strings.Contains(propRec.Body.String(), "zero.bin") {
		t.Fatalf("PROPFIND 0B = %d body=%q", propRec.Code, propRec.Body.String())
	}

	// 覆盖写：0 → 非空 → 0（当前 Service PUT 覆盖也返回 201，保持一致）。
	if rec := doDavRequest(t, f.svc, http.MethodPut, "/dav/docs/zero.bin", "hello", nil); rec.Code != http.StatusCreated {
		t.Fatalf("PUT 覆盖非空 = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := doDavRequest(t, f.svc, http.MethodGet, "/dav/docs/zero.bin", "", nil); rec.Code != http.StatusOK || rec.Body.String() != "hello" {
		t.Fatalf("GET 覆盖后 = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := doDavRequest(t, f.svc, http.MethodPut, "/dav/docs/zero.bin", "", nil); rec.Code != http.StatusCreated {
		t.Fatalf("PUT 覆盖回 0B = %d body=%q", rec.Code, rec.Body.String())
	}
	getRec2 := doDavRequest(t, f.svc, http.MethodGet, "/dav/docs/zero.bin", "", nil)
	if getRec2.Code != http.StatusOK || getRec2.Body.Len() != 0 {
		t.Fatalf("GET 覆盖回 0B = %d len=%d", getRec2.Code, getRec2.Body.Len())
	}

	// COPY / MOVE / DELETE（含 sidecar 联动）。
	host := "http://example.com"
	if rec := doDavRequest(t, f.svc, "COPY", "/dav/docs/zero.bin", "", map[string]string{"Destination": host + "/docs/zero-copy.bin"}); rec.Code != http.StatusCreated {
		t.Fatalf("COPY 0B = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := doDavRequest(t, f.svc, http.MethodGet, "/dav/docs/zero-copy.bin", "", nil); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("GET COPY 0B = %d len=%d", rec.Code, rec.Body.Len())
	}
	if rec := doDavRequest(t, f.svc, "MOVE", "/dav/docs/zero-copy.bin", "", map[string]string{"Destination": host + "/docs/zero-moved.bin"}); rec.Code != http.StatusCreated {
		t.Fatalf("MOVE 0B = %d body=%q", rec.Code, rec.Body.String())
	}
	if rec := doDavRequest(t, f.svc, http.MethodGet, "/dav/docs/zero-moved.bin", "", nil); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("GET MOVE 0B = %d len=%d", rec.Code, rec.Body.Len())
	}
	if rec := doDavRequest(t, f.svc, http.MethodDelete, "/dav/docs/zero-moved.bin", "", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE 0B = %d body=%q", rec.Code, rec.Body.String())
	}
	if _, err := f.tenant.Root().Stat(meta.MetaPath("user/docs/zero-moved.bin")); err == nil {
		t.Fatal("DELETE 后 sidecar 应清扫")
	}
}
