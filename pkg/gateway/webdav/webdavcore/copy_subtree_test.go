// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package webdavcore

import (
	"io"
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

// TestWebDAV_CopyMoveDestinationAncestorOfSource 锁定「目标为源所在路径的祖先」必须 403 且
// **不得删除源**：
//
// 上游 moveFiles/copyFiles 在 Overwrite=T（缺省）时会先 RemoveAll(dst)——dst 是源的祖先
// （如 MOVE /a/b → /a，或 MOVE /a/keep.txt → /a，或 Destination: /）⇒ 先把源所在集合整棵删掉，
// 随后 Rename/Open 源失败（403）——响应看似"拒绝"，但源数据已被删除（数据丢失）。
// 必须在预检阶段拒绝（与「目标在源集合子树内」同一类校验，统一走 copyMoveTargetRejected）。
func TestWebDAV_CopyMoveDestinationAncestorOfSource(t *testing.T) {
	t.Parallel()
	fs := webdavtest.NewMemFS()
	h := NewHandler(fs)
	for _, dir := range []string{"/a", "/a/b"} {
		resp := webdavtest.DoRequest(t, h, "MKCOL", dir, nil, nil)
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("MKCOL %s = %d want 201", dir, resp.StatusCode)
		}
	}
	for _, f := range [][2]string{{"/a/b/c.txt", "src"}, {"/a/keep.txt", "keep"}} {
		resp := webdavtest.DoRequest(t, h, http.MethodPut, f[0], []byte(f[1]), nil)
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			t.Fatalf("PUT %s = %d", f[0], resp.StatusCode)
		}
	}
	// 三种祖先目标：目录→父集合、文件→父集合、任意源→根。
	cases := []struct {
		method, src, dst string
	}{
		{"COPY", "/a/b", "/a"},
		{"MOVE", "/a/b", "/a"},
		{"MOVE", "/a/keep.txt", "/a"},
		{"MOVE", "/a/keep.txt", "/"},
	}
	for _, c := range cases {
		resp := webdavtest.DoRequest(t, h, c.method, c.src, nil, map[string]string{
			"Destination": c.dst,
			"Depth":       "infinity",
		})
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("%s %s -> %s 应 403, got %d", c.method, c.src, c.dst, resp.StatusCode)
		}
		// 源与同集合其它数据必须完好（旧实现会先 RemoveAll(dst) 把源一起删掉）。
		for path, want := range map[string]string{"/a/b/c.txt": "src", "/a/keep.txt": "keep"} {
			get := webdavtest.DoRequest(t, h, http.MethodGet, path, nil, nil)
			b, _ := io.ReadAll(get.Body)
			get.Body.Close()
			if get.StatusCode != http.StatusOK || string(b) != want {
				t.Fatalf("%s %s -> %s 被拒后 %s 必须完好: status=%d body=%q",
					c.method, c.src, c.dst, path, get.StatusCode, b)
			}
		}
	}
}

// TestWebDAV_CopyMoveSiblingPrefixAllowed 锁定前缀兄弟（`/src` → `/src2`）不得被误拒：
// 子树判据必须按路径段（`src/`）而非裸 `HasPrefix("src")`。
func TestWebDAV_CopyMoveSiblingPrefixAllowed(t *testing.T) {
	t.Parallel()
	fs := webdavtest.NewMemFS()
	h := NewHandler(fs)
	resp := webdavtest.DoRequest(t, h, "MKCOL", "/src", nil, nil)
	resp.Body.Close()
	resp = webdavtest.DoRequest(t, h, http.MethodPut, "/src/a.txt", []byte("x"), nil)
	resp.Body.Close()
	resp = webdavtest.DoRequest(t, h, "COPY", "/src", nil, map[string]string{
		"Destination": "/src2",
		"Depth":       "infinity",
	})
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		t.Fatalf("前缀兄弟 /src2 应允许 COPY, got %d", resp.StatusCode)
	}
	get := webdavtest.DoRequest(t, h, http.MethodGet, "/src2/a.txt", nil, nil)
	get.Body.Close()
	if get.StatusCode != http.StatusOK {
		t.Fatalf("COPY 后 /src2/a.txt 应 200, got %d", get.StatusCode)
	}
}
