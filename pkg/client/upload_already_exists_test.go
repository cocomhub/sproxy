// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// TestUpload_409MapsToAlreadyExists 锁定「目标已存在（同名不同内容）」的哨兵：
// `sclient upload --skip-existing` 靠 `errors.Is(err, ErrAlreadyExists)` 判定跳过。
func TestUpload_409MapsToAlreadyExists(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"success":false,"message":"同名文件已存在但 checksum 不匹配"}`))
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))

	dir := t.TempDir()
	local := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(local, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := c.Upload(context.Background(), local, "a.txt")
	if !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("409 已存在应映射 ErrAlreadyExists：%v", err)
	}

	// 其它 409（不含「已存在」）不得误判。
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"success":false,"message":"other conflict"}`))
	}))
	t.Cleanup(srv2.Close)
	c2 := NewFileClient(srv2.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))
	if _, err := c2.Upload(context.Background(), local, "a.txt"); errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("非同名冲突不应映射：%v", err)
	}
}

// TestUpload_AlreadyExistsErrorPrefix 锁定**用户可见文案**：错误必须以原服务端文案开头
// （哨兵放最后），否则 CLI 会打出 `already exists: 上传失败 (HTTP 409)…`。
func TestUpload_AlreadyExistsErrorPrefix(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"success":false,"message":"同名文件已存在但 checksum 不匹配"}`))
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))
	dir := t.TempDir()
	local := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(local, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := c.Upload(context.Background(), local, "a.txt")
	if err == nil {
		t.Fatal("应报错")
	}
	if !strings.HasPrefix(err.Error(), "上传失败") {
		t.Fatalf("错误文案应以原错误开头：%q", err.Error())
	}
	if !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("仍需可判定哨兵：%v", err)
	}
}

// TestConflictHint_DoesNotAssumeDifferentContent 锁定 409 提示**不断言「内容不同」**。
//
// 真机实测（2026-12-11）：同名且内容**完全相同**的重传同样返回 409「已存在同名文件」。
// 旧文案「目标路径已有不同内容的文件」会误导用户去排查不存在的内容差异。
func TestConflictHint_DoesNotAssumeDifferentContent(t *testing.T) {
	t.Parallel()
	hint := conflictHint(http.StatusConflict, `{"message":"目标卷 \"v\" 已存在同名文件"}`)
	if hint == "" {
		t.Fatal("已存在的 409 应有指路")
	}
	for _, banned := range []string{"不同内容", "内容不同"} {
		if strings.Contains(hint, banned) {
			t.Fatalf("提示不得断言内容不同（真机相同内容也 409）：%s", hint)
		}
	}
	if !strings.Contains(hint, "skip-existing") {
		t.Fatalf("应指路 --skip-existing：%s", hint)
	}
	// 其它 409（非「已存在」）不给误导性指路。
	if h := conflictHint(http.StatusConflict, `{"message":"other"}`); h != "" {
		t.Fatalf("非已存在的 409 不应给上传冲突提示：%s", h)
	}
}

// TestUpload_PlainConflictHintPresent 锁定**普通上传**路径也带指路文案（与分块 init 同一份实现）。
//
// 真机（2026-12-11）：409 只在分块 init 路径拼了 conflictHint，普通上传只给服务端原文
// + `already exists` ⇒ 用户不知道可以 `--skip-existing` 跳过。
func TestUpload_PlainConflictHintPresent(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"success":false,"message":"目标卷 \"v\" 已存在同名文件"}`))
	}))
	t.Cleanup(srv.Close)
	c := NewFileClient(srv.URL, WithHTTPClient(&http.Client{Transport: netutil.IsolatedTransport()}))
	dir := t.TempDir()
	local := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(local, []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	_, err := c.Upload(context.Background(), local, "a.txt")
	if err == nil {
		t.Fatal("应报错")
	}
	if !strings.Contains(err.Error(), "skip-existing") {
		t.Fatalf("普通上传的 409 也应指路 --skip-existing：%v", err)
	}
	if !errors.Is(err, ErrAlreadyExists) {
		t.Fatalf("仍需可判定哨兵：%v", err)
	}
}
