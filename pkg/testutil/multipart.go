// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package testutil

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"testing"
)

// UploadMultipart 构造 `multipart/form-data`（字段名 `file`）POST 到 `<baseURL>/upload`，
// 返回状态码与响应体。headers 为附加请求头（如 `X-File-Checksum`）。
//
// 为什么收敛（2026-12-09）：这个 multipart 构造 + POST 在 `pkg/server`（进程内 httptest）
// 与 `test/`（真实子进程 E2E）各写了一份**逐字相同**的 `uploadFile`（相似度 0.87），
// 唯一差别是用的 http.Client（前者临时构造、后者带签名 RoundTripper）。协议细节
// （字段名、Content-Type、错误文案）属于**同一份契约**，应由一处维护。
//
// client 由调用方提供（带认证/签名的传输必须由调用方决定），null ⇒ 用默认客户端。
func UploadMultipart(t *testing.T, client *http.Client, baseURL, filename string, body []byte, headers map[string]string) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, werr := part.Write(body); werr != nil {
		t.Fatalf("write part: %v", werr)
	}
	if cerr := mw.Close(); cerr != nil {
		t.Fatalf("close multipart writer: %v", cerr)
	}

	req, err := http.NewRequest(http.MethodPost, baseURL+"/upload", &buf)
	if err != nil {
		t.Fatalf("new upload request: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("upload request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, rerr := io.ReadAll(resp.Body)
	if rerr != nil {
		t.Fatalf("read upload response: %v", rerr)
	}
	return resp.StatusCode, respBody
}
