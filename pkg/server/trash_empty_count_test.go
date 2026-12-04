// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// trash_empty_count_test.go 钉住「清空回收站」的**数量契约**（2026-12-04 成功契约）。
//
// 缺陷：`/api/trash/empty` 无论删了 0 条还是 300 条都回「回收站已清空」⇒ 用户无法判断
// 「本来就没有」还是「清了但没生效」；机器侧也没有任何字段可判定。
// 判据：响应带 `removed`（本次真正删除的条目数），0 条时文案不得声称「已清空」。

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

type trashEmptyBody struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Removed int    `json:"removed"`
}

// emptyTrashBody 清空并解析响应体（与 emptyTrashSigned 同请求形状）。
func emptyTrashBody(t *testing.T, cl *http.Client, baseURL string, all bool) (int, trashEmptyBody) {
	t.Helper()
	target := baseURL + "/api/trash/empty"
	if all {
		target += "?all=1"
	}
	req, _ := http.NewRequest(http.MethodPost, target, nil)
	signRequest(req, testAccessKey, testAccessSecret)
	resp, err := cl.Do(req)
	if err != nil {
		t.Fatalf("empty trash: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var body trashEmptyBody
	if uerr := json.Unmarshal(raw, &body); uerr != nil {
		t.Fatalf("unmarshal empty response: %v (%s)", uerr, raw)
	}
	return resp.StatusCode, body
}

// TestTrashEmpty_ReportsRemovedCountAndDoesNotLieWhenEmpty 删除 0 条时不得声称「已清空」。
func TestTrashEmpty_ReportsRemovedCountAndDoesNotLieWhenEmpty(t *testing.T) {
	dir1, dir2 := t.TempDir(), t.TempDir()
	url, _, _ := newTestServerCreds(t, func(c *Config) {
		c.StorageRoot = dir1
		c.Volumes = []VolumeConfig{
			{Name: "default", Root: dir1},
			{Name: "v2", Root: dir2},
		}
	})
	cl := &http.Client{Transport: netutil.IsolatedTransport()}

	b1 := []byte("trash-count-a")
	b2 := []byte("trash-count-b")
	if st := uploadFileSignedTo(t, url, "a.txt", b1, ""); st != 200 {
		t.Fatalf("upload a = %d", st)
	}
	if st := uploadFileSignedTo(t, url, "b.txt", b2, "v2"); st != 200 {
		t.Fatalf("upload b = %d", st)
	}
	if st := softDeleteSigned(t, cl, url, "a.txt", "", sha256hex(b1)); st != 200 {
		t.Fatalf("soft delete a = %d", st)
	}
	if st := softDeleteSigned(t, cl, url, "b.txt", "v2", sha256hex(b2)); st != 200 {
		t.Fatalf("soft delete b = %d", st)
	}

	// ① 清全部卷：两条都删 ⇒ removed=2（机器可判定），文案带数量。
	st, body := emptyTrashBody(t, cl, url, true)
	if st != 200 || !body.Success {
		t.Fatalf("empty all = %d %+v", st, body)
	}
	if body.Removed != 2 {
		t.Fatalf("清空全部卷应删除 2 条，got %d（%q）", body.Removed, body.Message)
	}

	// ② 再清一次：本来就是空的 ⇒ removed=0，且**不得**声称「已清空」。
	st, body = emptyTrashBody(t, cl, url, true)
	if st != 200 || !body.Success {
		t.Fatalf("empty all(2nd) = %d %+v", st, body)
	}
	if body.Removed != 0 {
		t.Fatalf("空回收站应删除 0 条，got %d", body.Removed)
	}
	if body.Message != "回收站本来就是空的" {
		t.Fatalf("空回收站文案不得声称已清空: %q", body.Message)
	}
}
