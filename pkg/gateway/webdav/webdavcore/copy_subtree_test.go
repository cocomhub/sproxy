// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdavcore

import (
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/gateway/webdav/webdavtest"
)

// TestWebDAV_CopyMoveDirectoryIntoOwnSubtree 锁定 COPY/MOVE 集合到自身子树必须 403 拒绝：
// 上游 x/net copyFiles 有 TODO（未防护 infinite-depth COPY /A 到 /A/B 会递归自复制），
// 不预检会递归到 errRecursionTooDeep（500）并在源目录内留下多层脏目录。
func TestWebDAV_CopyMoveDirectoryIntoOwnSubtree(t *testing.T) {
	t.Parallel()
	fs := webdavtest.NewMemFS()
	h := NewHandler(fs)

	resp := webdavtest.DoRequest(t, h, "MKCOL", "/src", nil, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("MKCOL /src = %d want 201", resp.StatusCode)
	}
	resp = webdavtest.DoRequest(t, h, http.MethodPut, "/src/a.txt", []byte("payload"), nil)
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		t.Fatalf("PUT /src/a.txt = %d want 2xx", resp.StatusCode)
	}

	for _, method := range []string{"COPY", "MOVE"} {
		dst := "/src/sub-" + method
		resp = webdavtest.DoRequest(t, h, method, "/src", nil, map[string]string{
			"Destination": dst,
			"Depth":       "infinity",
			"Overwrite":   "T",
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s /src -> %s 应 403, got %d", method, dst, resp.StatusCode)
		}
		probe := webdavtest.DoRequest(t, h, "PROPFIND", dst, nil, map[string]string{"Depth": "0"})
		probe.Body.Close()
		if probe.StatusCode != http.StatusNotFound {
			t.Fatalf("%s 失败后目标 %s 不得存在, PROPFIND=%d", method, dst, probe.StatusCode)
		}
		resp = webdavtest.DoRequest(t, h, http.MethodGet, "/src/a.txt", nil, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s 失败后源文件应仍在, GET=%d", method, resp.StatusCode)
		}
	}

	// 正常目录 COPY 不受影响。
	resp = webdavtest.DoRequest(t, h, "COPY", "/src", nil, map[string]string{
		"Destination": "/dst",
		"Depth":       "infinity",
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("正常目录 COPY 应 201/204, got %d", resp.StatusCode)
	}
	get := webdavtest.DoRequest(t, h, http.MethodGet, "/dst/a.txt", nil, nil)
	get.Body.Close()
	if get.StatusCode != http.StatusOK {
		t.Fatalf("正常 COPY 后 /dst/a.txt 应 200, got %d", get.StatusCode)
	}
}
