// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotefs

// remote_block_test.go 锁定块级写面（`POST /remote/block/{open,write,close}`）的
// **参数解析 fail-closed**。
//
// 缺陷（2026-12-31 扫描发现）：`serveBlock` 用 `strconv.ParseInt(...)` 但**丢弃错误**：
//
//	size, _ := strconv.ParseInt(r.URL.Query().Get("size"), 10, 64)
//	offset, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
//
// 解析失败不是报错而是**变成 0**：
//   - `size` 缺失/畸形 ⇒ 会话大小 0 ⇒ close 时把目标文件**截成 0 字节**（数据丢失）；
//   - `offset` 缺失/畸形 ⇒ 当成 0 ⇒ 块数据**覆盖块首**（静默损坏）。
//
// 参数错误必须 400（fail-closed），不得「默认 0 继续」。

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
)

// TestRemoteBlock_OpenRejectsUnparsableSize：缺/非数字/负数 size 一律 400，且目标文件原样保留。
func TestRemoteBlock_OpenRejectsUnparsableSize(t *testing.T) {
	t.Parallel()
	h, cfg, _ := newRemoteWriteFixture(t, testReaderFP, volume.MeshScopeRW)
	userDir := filepath.Join(cfg.StorageRoot, testReaderOwner, "user")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	const keep = "keep-me"
	if err := os.WriteFile(filepath.Join(userDir, "keep.txt"), []byte(keep), 0o600); err != nil {
		t.Fatalf("写夹具: %v", err)
	}

	cases := []struct {
		name   string
		target string
	}{
		{"缺 size", "/remote/block/open?volume=main&path=keep.txt"},
		{"size 非数字", "/remote/block/open?volume=main&path=keep.txt&size=abc"},
		{"size 负数", "/remote/block/open?volume=main&path=keep.txt&size=-1"},
		{"mtime 非数字", "/remote/block/open?volume=main&path=keep.txt&size=5&mtime=abc"},
	}
	for _, c := range cases {
		rec := doRemoteWrite(t, h, http.MethodPost, c.target, nil, "")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s：应 400（不得把解析失败当 0 继续），got %d body=%q", c.name, rec.Code, rec.Body.String())
		}
	}
	if got, ok := diskUserFile(t, cfg, testReaderOwner, "keep.txt"); !ok || got != keep {
		t.Fatalf("拒绝后目标文件必须原样保留: ok=%v got=%q", ok, got)
	}
}

// TestRemoteBlock_WriteRejectsUnparsableOffset：offset 缺失/畸形 ⇒ 400，且**不得**覆盖块首。
func TestRemoteBlock_WriteRejectsUnparsableOffset(t *testing.T) {
	t.Parallel()
	h, cfg, _ := newRemoteWriteFixture(t, testReaderFP, volume.MeshScopeRW)
	rec := doRemoteWrite(t, h, http.MethodPost, "/remote/block/open?volume=main&path=blk.bin&size=8", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("合法 open 应 200，got %d body=%q", rec.Code, rec.Body.String())
	}
	var open map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &open); err != nil {
		t.Fatalf("open 回包 JSON: %v", err)
	}
	id := open["block_id"]
	if id == "" {
		t.Fatalf("open 未返回 block_id: %s", rec.Body.String())
	}
	// 正确定位写 4 字节。
	if r := doRemoteWrite(t, h, http.MethodPost, "/remote/block/write?volume=main&path=blk.bin&id="+id+"&offset=4", []byte("WXYZ"), ""); r.Code != http.StatusOK {
		t.Fatalf("合法块写应 200，got %d body=%q", r.Code, r.Body.String())
	}
	// offset 解析失败必须 400（旧实现当 0 ⇒ 覆盖块首）。
	for _, target := range []string{
		"/remote/block/write?volume=main&path=blk.bin&id=" + id + "&offset=abc",
		"/remote/block/write?volume=main&path=blk.bin&id=" + id,
		"/remote/block/write?volume=main&path=blk.bin&id=" + id + "&offset=-2",
	} {
		if r := doRemoteWrite(t, h, http.MethodPost, target, []byte("BAD!"), ""); r.Code != http.StatusBadRequest {
			t.Fatalf("%s：应 400，got %d body=%q", target, r.Code, r.Body.String())
		}
	}
	rec = doRemoteWrite(t, h, http.MethodPost, "/remote/block/close?volume=main&path=blk.bin&id="+id, nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("close 应 200，got %d body=%q", rec.Code, rec.Body.String())
	}
	got, ok := diskUserFile(t, cfg, testReaderOwner, "blk.bin")
	if !ok {
		t.Fatal("块写文件未落盘")
	}
	want := "\x00\x00\x00\x00WXYZ"
	if got != want {
		t.Fatalf("块内容 = %q，want %q（块首不得被畸形 offset 的块写覆盖）", got, want)
	}
}
