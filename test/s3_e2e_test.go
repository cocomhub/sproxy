// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package sproxy_test

// s3_e2e_test.go —— **真实二进制**的 S3 网关端到端（2026-12-04）。
//
// 为什么要有它：本轮 S3 面补了大量协议语义（Range/ETag/条件请求/递归列表/delimiter/
// CopyObject/DeleteObjects/分块列举），此前只有 `pkg/server/s3` 的**包内**用例（直调
// Handler，绕过了 mux、认证中间件、真实 net/http 头处理与**装配层注入**）。装配漏注入
// （如 `Deps.MetaETag` 为 nil）在包内用例里看不出来，只有真二进制能暴露。
//
// 覆盖（一条链路跑完，减少起停成本）：
//  1. PUT 对象 ⇒ 201 + ETag；HEAD ⇒ 同 ETag + Last-Modified + Accept-Ranges；
//  2. GET `Range: bytes=2-5` ⇒ 206 + Content-Range + 正确切片；越界 ⇒ 416；
//  3. GET `If-None-Match: <etag>` ⇒ 304；`If-Match` 过期 ⇒ 412（PUT）；
//  4. `GET ?list-type=2` ⇒ 递归含子目录键；`&delimiter=/` ⇒ CommonPrefixes；
//  5. CopyObject（`x-amz-copy-source`）⇒ 目标存在、源保留；
//  6. 分块：init → part → ListParts（ETag 与上传时一致）→ ListMultipartUploads；
//  7. DeleteObjects ⇒ 逐键结果，不存在的键也算成功。

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/netutil"
)

// s3E2EClient 是带 SigV4 签名的最小 S3 客户端（只用标准库）。
type s3E2EClient struct {
	t       *testing.T
	baseURL string // http://127.0.0.1:port
	http    *http.Client
}

func newS3E2EClient(t *testing.T, baseURL string) *s3E2EClient {
	t.Helper()
	// 每实例独立连接池（R19：不得共享 DefaultTransport；也不得裸构造 http.Transport 字面量
	// —— 那会丢默认调校，archcheck 的 http_transport_gate 会红；注：该门禁按**文本**扫描，
	// 连注释里出现该字面量也会被判红，故此处不写出）。
	return &s3E2EClient{t: t, baseURL: baseURL, http: &http.Client{Transport: netutil.IsolatedTransport(), Timeout: 20 * time.Second}}
}

// do 发一次签名请求。query 为已排序的 `k=v` 片段（必须与服务端 canonicalRequest 用的
// RawQuery 完全一致——服务端直接取 r.URL.RawQuery）。
func (c *s3E2EClient) do(method, path string, query []string, body []byte, hdr map[string]string) *http.Response {
	c.t.Helper()
	rawQuery := strings.Join(query, "&")
	u := c.baseURL + path
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	var rdr io.Reader
	if body != nil {
		rdr = strings.NewReader(string(body))
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		c.t.Fatalf("构造请求 %s %s: %v", method, u, err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	s3E2ESign(req, body)
	resp, derr := c.http.Do(req)
	if derr != nil {
		c.t.Fatalf("%s %s: %v", method, u, derr)
	}
	return resp
}

func (c *s3E2EClient) mustDo(method, path string, query []string, body []byte, hdr map[string]string, want int) (*http.Response, string) {
	c.t.Helper()
	resp := c.do(method, path, query, body, hdr)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		c.t.Fatalf("%s %s => %d, want %d (body=%q)", method, path, resp.StatusCode, want, string(b))
	}
	return resp, string(b)
}

// s3E2ESign 给请求加 SigV4 头（签名面与服务端 pkg/server/s3 的 canonicalRequest 一致）。
func s3E2ESign(req *http.Request, body []byte) {
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	sum := sha256.Sum256(body)
	payloadHash := hex.EncodeToString(sum[:])
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)

	canonicalHeaders := "host:" + req.URL.Host + "\nx-amz-content-sha256:" + payloadHash + "\nx-amz-date:" + amzDate + "\n"
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"
	cr := strings.Join([]string{
		req.Method, req.URL.EscapedPath(), req.URL.RawQuery,
		canonicalHeaders, signedHeaders, payloadHash,
	}, "\n")
	crHash := sha256.Sum256([]byte(cr))
	scope := dateStamp + "/us-east-1/s3/aws4_request"
	sts := strings.Join([]string{"AWS4-HMAC-SHA256", amzDate, scope, hex.EncodeToString(crHash[:])}, "\n")

	kDate := s3E2EHMAC([]byte("AWS4"+e2eTestSK), dateStamp)
	kRegion := s3E2EHMAC(kDate, "us-east-1")
	kService := s3E2EHMAC(kRegion, "s3")
	kSigning := s3E2EHMAC(kService, "aws4_request")
	sig := hex.EncodeToString(s3E2EHMAC(kSigning, sts))

	req.Header.Set("Authorization", fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		e2eTestAK, scope, signedHeaders, sig))
}

func s3E2EHMAC(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// sortedQuery 归一 query（服务端用 RawQuery 原样参与签名，客户端必须按序拼）。
func sortedQuery(kv map[string]string) []string {
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+url.QueryEscape(kv[k]))
	}
	return out
}

// TestS3E2E_ProtocolSurface 真实二进制上的 S3 协议面（详见文件头覆盖清单）。
func TestS3E2E_ProtocolSurface(t *testing.T) {
	// sproxy:serial: 起真实 sproxy 子进程 + 固定端口，不能与其它 E2E 并发。
	baseURL, _, cleanup := startSPROXYImpl(t, "")
	defer cleanup()
	c := newS3E2EClient(t, baseURL)

	// ① PUT + ETag。
	putResp, _ := c.mustDo(http.MethodPut, "/s3/demo/range.bin", nil, []byte("0123456789"), nil, http.StatusCreated)
	putETag := putResp.Header.Get("ETag")
	if putETag == "" {
		t.Fatal("PUT 必须返回 ETag")
	}

	// ② HEAD：ETag 一致 + Last-Modified + Accept-Ranges。
	headResp, _ := c.mustDo(http.MethodHead, "/s3/demo/range.bin", nil, nil, nil, http.StatusOK)
	if got := headResp.Header.Get("ETag"); got != putETag {
		t.Fatalf("HEAD ETag = %q, want %q（必须与 PUT 一致）", got, putETag)
	}
	if headResp.Header.Get("Last-Modified") == "" {
		t.Fatal("HEAD 缺 Last-Modified（同步工具无法判定）")
	}
	if got := headResp.Header.Get("Accept-Ranges"); got != "bytes" {
		t.Fatalf("HEAD Accept-Ranges = %q", got)
	}

	// ③ Range ⇒ 206 + Content-Range + 切片。
	_, body := c.mustDo(http.MethodGet, "/s3/demo/range.bin", nil, nil,
		map[string]string{"Range": "bytes=2-5"}, http.StatusPartialContent)
	if body != "2345" {
		t.Fatalf("Range 内容 = %q, want 2345", body)
	}
	// 越界 ⇒ 416。
	c.mustDo(http.MethodGet, "/s3/demo/range.bin", nil, nil,
		map[string]string{"Range": "bytes=99-"}, http.StatusRequestedRangeNotSatisfiable)

	// ④ 条件请求：If-None-Match 命中 ⇒ 304；PUT 的 If-None-Match:* ⇒ 412。
	c.mustDo(http.MethodGet, "/s3/demo/range.bin", nil, nil,
		map[string]string{"If-None-Match": putETag}, http.StatusNotModified)
	c.mustDo(http.MethodPut, "/s3/demo/range.bin", nil, []byte("x"),
		map[string]string{"If-None-Match": "*"}, http.StatusPreconditionFailed)
	c.mustDo(http.MethodPut, "/s3/demo/range.bin", nil, []byte("x"),
		map[string]string{"If-Match": `"stale"`}, http.StatusPreconditionFailed)

	// ⑤ 列表：递归（子目录键可见）+ delimiter 聚合成 CommonPrefixes。
	c.mustDo(http.MethodPut, "/s3/demo/sub/inner.bin", nil, []byte("zz"), nil, http.StatusCreated)
	_, listBody := c.mustDo(http.MethodGet, "/s3/", sortedQuery(map[string]string{"list-type": "2"}), nil, nil, http.StatusOK)
	if !strings.Contains(listBody, "<Key>demo/range.bin</Key>") || !strings.Contains(listBody, "<Key>demo/sub/inner.bin</Key>") {
		t.Fatalf("无 delimiter 时应递归列出全部键: %q", listBody)
	}
	_, delimBody := c.mustDo(http.MethodGet, "/s3/",
		sortedQuery(map[string]string{"list-type": "2", "delimiter": "/"}), nil, nil, http.StatusOK)
	if !strings.Contains(delimBody, "<CommonPrefixes><Prefix>demo/</Prefix></CommonPrefixes>") {
		t.Fatalf("delimiter=/ 应聚合为 CommonPrefixes: %q", delimBody)
	}

	// ⑥ CopyObject：源保留。
	c.mustDo(http.MethodPut, "/s3/demo/copy-dst.bin", nil, nil,
		map[string]string{"x-amz-copy-source": "/demo/range.bin"}, http.StatusOK)
	_, copied := c.mustDo(http.MethodGet, "/s3/demo/copy-dst.bin", nil, nil, nil, http.StatusOK)
	if copied != "0123456789" {
		t.Fatalf("复制内容 = %q, want 0123456789", copied)
	}

	// ⑦ 分块：init → part → ListParts（ETag 与上传时一致）→ ListMultipartUploads。
	// 注意：**uploadId 由服务端生成**（客户端传入会被忽略），必须从 init 响应里取。
	_, initBody := c.mustDo(http.MethodPost, "/s3/demo/mp.bin",
		sortedQuery(map[string]string{"uploads": ""}), nil, nil, http.StatusOK)
	var initRes struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal([]byte(initBody), &initRes); err != nil || initRes.UploadID == "" {
		t.Fatalf("init 响应缺 UploadId: %v (%q)", err, initBody)
	}
	uploadID := initRes.UploadID

	// 未知会话的 part 上传必须 404（否则产生无法回收的孤儿 part）。
	c.mustDo(http.MethodPut, "/s3/demo/mp.bin",
		sortedQuery(map[string]string{"partNumber": "1", "uploadId": "never-inited"}), []byte("x"), nil, http.StatusNotFound)
	partResp, _ := c.mustDo(http.MethodPut, "/s3/demo/mp.bin",
		sortedQuery(map[string]string{"partNumber": "1", "uploadId": uploadID}), []byte("hello"), nil, http.StatusOK)
	partETag := strings.Trim(partResp.Header.Get("ETag"), `"`)
	_, partsBody := c.mustDo(http.MethodGet, "/s3/demo/mp.bin",
		sortedQuery(map[string]string{"uploadId": uploadID}), nil, nil, http.StatusOK)
	if !strings.Contains(partsBody, "<ETag>&quot;"+partETag+"&quot;</ETag>") {
		t.Fatalf("ListParts 的 ETag 必须与上传时一致（want %s）: %q", partETag, partsBody)
	}
	_, uploadsBody := c.mustDo(http.MethodGet, "/s3/", sortedQuery(map[string]string{"uploads": ""}), nil, nil, http.StatusOK)
	if !strings.Contains(uploadsBody, uploadID) {
		t.Fatalf("ListMultipartUploads 应列出在途会话: %q", uploadsBody)
	}

	// ⑧ DeleteObjects：不存在的键也算成功（S3 幂等语义）。
	delBody := []byte(`<Delete><Object><Key>demo/range.bin</Key></Object><Object><Key>demo/absent.bin</Key></Object></Delete>`)
	_, delRespBody := c.mustDo(http.MethodPost, "/s3/", sortedQuery(map[string]string{"delete": ""}), delBody, nil, http.StatusOK)
	var del struct {
		Deleted []struct {
			Key string `xml:"Key"`
		} `xml:"Deleted"`
		Errors []struct {
			Key string `xml:"Key"`
		} `xml:"Error"`
	}
	if err := xml.Unmarshal([]byte(delRespBody), &del); err != nil {
		t.Fatalf("DeleteResult 解析失败: %v (%q)", err, delRespBody)
	}
	if len(del.Errors) != 0 || len(del.Deleted) != 2 {
		t.Fatalf("DeleteObjects 应 2 个成功 0 个错误, got %+v", del)
	}
	c.mustDo(http.MethodHead, "/s3/demo/range.bin", nil, nil, nil, http.StatusNotFound)
}
