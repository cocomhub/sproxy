// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdavcore_test

import (
	"encoding/xml"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/gateway/webdav/webdavcore"
	"github.com/cocomhub/sproxy/pkg/gateway/webdav/webdavtest"
)

func TestWebDAVHandler_PropfindGetPut(t *testing.T) {
	t.Parallel()
	fs := webdavtest.NewMemFS()
	handler := webdavcore.NewHandler(fs)
	if handler == nil {
		t.Fatal("NewHandler 不应返回 nil")
	}

	// 1. PUT /hello.txt
	webdavPut(t, handler, "/hello.txt", []byte("world"))
	// 2. GET /hello.txt
	webdavGet(t, handler, "/hello.txt", "world")

	// 3. PROPFIND /（Depth:1）应含 hello.txt
	webdavPropfindRoot(t, handler)

	// 4. MKCOL /dir + 5. 子目录内 PUT/GET 确认内容
	webdavMkcolPutGet(t, handler)

	// 6. MOVE /dir/file.txt → /moved.txt
	webdavMoveFile(t, handler)

	// 7. DELETE /moved.txt
	webdavDeleteFile(t, handler)
}

// webdavPut 断言 PUT 创建文件成功（201/204）。
func webdavPut(t *testing.T, handler http.Handler, urlPath string, body []byte) {
	t.Helper()
	resp := webdavtest.DoRequest(t, handler, "PUT", urlPath, body, nil)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT %s 应 201/204, got %d", urlPath, resp.StatusCode)
	}
	resp.Body.Close()
}

// webdavGet 断言 GET 返回 200 且 body 精确匹配。
func webdavGet(t *testing.T, handler http.Handler, urlPath, want string) {
	t.Helper()
	resp := webdavtest.DoRequest(t, handler, "GET", urlPath, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s 应 200, got %d", urlPath, resp.StatusCode)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != want {
		t.Fatalf("GET %s body = %q, want %q", urlPath, got, want)
	}
}

// webdavPropfindRoot 断言 Depth:1 PROPFIND 根目录返回 207 且含 hello.txt。
func webdavPropfindRoot(t *testing.T, handler http.Handler) {
	t.Helper()
	resp := webdavtest.DoRequest(t, handler, "PROPFIND", "/", nil, map[string]string{"Depth": "1"})
	if resp.StatusCode != http.StatusMultiStatus {
		t.Fatalf("PROPFIND / 应 207, got %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "hello.txt") {
		t.Fatalf("PROPFIND / 应含 hello.txt, body=%s", body)
	}
}

// webdavMkcolPutGet 建 /dir 目录并验证子目录内 PUT→GET 往返。
func webdavMkcolPutGet(t *testing.T, handler http.Handler) {
	t.Helper()
	resp := webdavtest.DoRequest(t, handler, "MKCOL", "/dir", nil, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("MKCOL /dir 应 201, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	webdavPut(t, handler, "/dir/file.txt", []byte("in-dir"))
	webdavGet(t, handler, "/dir/file.txt", "in-dir")
}

// webdavMoveFile 断言 MOVE 文件到新路径并验证内容迁移。
func webdavMoveFile(t *testing.T, handler http.Handler) {
	t.Helper()
	resp := webdavtest.DoRequest(t, handler, "MOVE", "/dir/file.txt", nil, map[string]string{"Destination": "/moved.txt"})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("MOVE 应 201/204, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	webdavGet(t, handler, "/moved.txt", "in-dir")
}

// webdavDeleteFile 断言 DELETE 删除文件且随后 GET 返回 404。
func webdavDeleteFile(t *testing.T, handler http.Handler) {
	t.Helper()
	resp := webdavtest.DoRequest(t, handler, "DELETE", "/moved.txt", nil, nil)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE /moved.txt 应 204, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = webdavtest.DoRequest(t, handler, "GET", "/moved.txt", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("DELETE 后 GET /moved.txt 应 404, got %d", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestWebDAVHandler_StatMissing 验证不存在的文件 GET 返回 404。
func TestWebDAVHandler_StatMissing(t *testing.T) {
	t.Parallel()
	fs := webdavtest.NewMemFS()
	handler := webdavcore.NewHandler(fs)

	resp := webdavtest.DoRequest(t, handler, "GET", "/nope.txt", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("GET /nope.txt 应 404, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	// PROPFIND 不存在也 404。
	resp = webdavtest.DoRequest(t, handler, "PROPFIND", "/nope.txt", nil, nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("PROPFIND /nope.txt 应 404, got %d", resp.StatusCode)
	}
	resp.Body.Close()
}

// TestWebDAVHandler_PutCreatesParentDirs 验证 PUT 到不存在的父目录自动建目录。
func TestWebDAVHandler_PutCreatesParentDirs(t *testing.T) {
	t.Parallel()
	fs := webdavtest.NewMemFS()
	handler := webdavcore.NewHandler(fs)

	resp := webdavtest.DoRequest(t, handler, "PUT", "/a/b/c.txt", []byte("deep"), nil)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT /a/b/c.txt 应 201/204, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = webdavtest.DoRequest(t, handler, "GET", "/a/b/c.txt", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /a/b/c.txt 应 200, got %d", resp.StatusCode)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != "deep" {
		t.Fatalf("a/b/c.txt = %q, want %q", got, "deep")
	}
}

// TestWebDAVHandler_OverwriteExisting 验证 PUT 覆盖已有文件。
func TestWebDAVHandler_OverwriteExisting(t *testing.T) {
	t.Parallel()
	fs := webdavtest.NewMemFS()
	handler := webdavcore.NewHandler(fs)

	webdavtest.DoRequest(t, handler, "PUT", "/f.txt", []byte("v1"), nil)
	resp := webdavtest.DoRequest(t, handler, "PUT", "/f.txt", []byte("v2-longer"), nil)
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("PUT 覆盖应 201/204, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = webdavtest.DoRequest(t, handler, "GET", "/f.txt", nil, nil)
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != "v2-longer" {
		t.Fatalf("覆盖后 = %q, want %q", got, "v2-longer")
	}
}

// TestWebDAVHandler_Copy 验证 COPY 到新位置。
func TestWebDAVHandler_Copy(t *testing.T) {
	t.Parallel()
	fs := webdavtest.NewMemFS()
	handler := webdavcore.NewHandler(fs)

	webdavtest.DoRequest(t, handler, "PUT", "/src.txt", []byte("copy-me"), nil)
	resp := webdavtest.DoRequest(t, handler, "COPY", "/src.txt", nil, map[string]string{"Destination": "/dst.txt"})
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("COPY 应 201/204, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	// 源仍在、目标存在且内容一致。
	resp = webdavtest.DoRequest(t, handler, "GET", "/src.txt", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("COPY 后源应保留, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = webdavtest.DoRequest(t, handler, "GET", "/dst.txt", nil, nil)
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(got) != "copy-me" {
		t.Fatalf("dst.txt = %q, want %q", got, "copy-me")
	}
}

// TestWebDAVHandler_MkcolExists 验证重复 MKCOL 返回 405（已存在）。
func TestWebDAVHandler_MkcolExists(t *testing.T) {
	t.Parallel()
	fs := webdavtest.NewMemFS()
	handler := webdavcore.NewHandler(fs)

	resp := webdavtest.DoRequest(t, handler, "MKCOL", "/existing", nil, nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("首次 MKCOL 应 201, got %d", resp.StatusCode)
	}
	resp.Body.Close()
	resp = webdavtest.DoRequest(t, handler, "MKCOL", "/existing", nil, nil)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("重复 MKCOL 应 405, got %d", resp.StatusCode)
	}
	resp.Body.Close()
}

// xmlMultiStatus 用于解析 PROPFIND 响应确认 XML 结构合法。
var _ = xml.Name{} // 保留 xml import（断言 207 响应是合法 XML）

// TestWebDAVHandler_PropfindXMLValid 验证 PROPFIND 响应是可解析的 Multi-Status XML。
func TestWebDAVHandler_PropfindXMLValid(t *testing.T) {
	t.Parallel()
	fs := webdavtest.NewMemFS()
	handler := webdavcore.NewHandler(fs)
	webdavtest.DoRequest(t, handler, "PUT", "/x.txt", []byte("x"), nil)

	resp := webdavtest.DoRequest(t, handler, "PROPFIND", "/", nil, map[string]string{"Depth": "1"})
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var ms struct {
		XMLName xml.Name `xml:"multistatus"`
	}
	if err := xml.Unmarshal(body, &ms); err != nil {
		t.Fatalf("PROPFIND 响应不是合法 Multi-Status XML: %v", err)
	}
}
