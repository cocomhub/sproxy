// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// multipart_test.go 包内白盒锁定 S3 multipart 上传（multipart.go + part_ledger.go）：
//   - init/part/complete/abort 四个阶段与在途 part 双账本（Reserve→Commit→Release）；
//   - complete 净额结算（parts → 目标，不双计）与失败路径的记账保留/半截目标清理；
//   - SweepStaleMultipart 只清过期会话（含旧格式 meta 不误扣他人账）。

import (
	"bytes"
	"crypto/md5" //nolint:gosec // G501: S3 复合 ETag 协议要求 MD5（测试参照实现）
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/internal/size"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// initiate 经 Handler 发起分块会话（POST ?uploads），返回 uploadId。
func (f *testFixture) initiate(key string) string {
	f.t.Helper()
	rec := f.do(http.MethodPost, "/s3/"+key+"?uploads", nil, true)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("init %q = %d body=%q", key, rec.Code, rec.Body.String())
	}
	var res struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.UploadID == "" {
		f.t.Fatalf("init 响应解析失败: %v body=%q", err, rec.Body.String())
	}
	return res.UploadID
}

// putPart 经 Handler 上传一个 part。
func (f *testFixture) putPart(key, uploadID string, num int, data []byte) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.do(http.MethodPut, fmt.Sprintf("/s3/%s?partNumber=%d&uploadId=%s", key, num, uploadID), data, true)
}

// completePartsXML 生成 CompleteMultipartUpload 请求体。
func completePartsXML(parts []CompletePart) []byte {
	var b strings.Builder
	b.WriteString("<CompleteMultipartUpload>")
	for _, p := range parts {
		fmt.Fprintf(&b, "<Part><PartNumber>%d</PartNumber><ETag>%s</ETag></Part>", p.PartNumber, p.ETag)
	}
	b.WriteString("</CompleteMultipartUpload>")
	return []byte(b.String())
}

// complete 经 Handler 完成分块上传。
func (f *testFixture) complete(key, uploadID string, parts []CompletePart) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.do(http.MethodPost, "/s3/"+key+"?uploadId="+uploadID, completePartsXML(parts), true)
}

// abortSession 经 Handler 中止分块上传。
func (f *testFixture) abortSession(key, uploadID string) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.do(http.MethodDelete, "/s3/"+key+"?uploadId="+uploadID, nil, true)
}

// TestMultipartInitiate_WritesSessionMetaAndResponse init 落 `owner\nkey` 会话 meta 并回 UploadId。
func TestMultipartInitiate_WritesSessionMetaAndResponse(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	uploadID := f.initiate("dir/EXAMPLE-mp.bin")

	if len(uploadID) != 32 {
		t.Fatalf("uploadId 长度=%d, want 32（16 字节 hex）: %q", len(uploadID), uploadID)
	}
	owner, key, err := ReadMultipartMeta(f.root, uploadID)
	if err != nil {
		t.Fatalf("ReadMultipartMeta: %v", err)
	}
	if owner != testS3Owner || key != "dir/EXAMPLE-mp.bin" {
		t.Fatalf("会话 meta=(%q,%q), want (%q,%q)", owner, key, testS3Owner, "dir/EXAMPLE-mp.bin")
	}
}

// TestMultipartInitiate_AuthAndTenantFailClosed 无签名 401 / 错签名 403 / 卷不可用 400。
func TestMultipartInitiate_AuthAndTenantFailClosed(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	if rec := f.do(http.MethodPost, "/s3/EXAMPLE-mp.bin?uploads", nil, false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("无签名 init = %d, want 401", rec.Code)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/s3/EXAMPLE-mp.bin?uploads", nil)
	signRequest(req, nil, time.Now(), strings.Repeat("00", 32))
	f.svc.s3InitiateMultipart(rec, req, "EXAMPLE-mp.bin")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("错签名 init = %d, want 403", rec.Code)
	}

	// 卷不可用（TenantFor 返回 nil）：400，且不落会话 meta。
	bare := New(Deps{
		Logger:      f.svc.d.Logger,
		Credentials: f.ring,
		TenantFor:   func(string) *storage.Tenant { return nil },
	})
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/s3/EXAMPLE-mp.bin?uploads", nil)
	signRequest(req2, nil, time.Now(), testS3SKHex())
	bare.s3InitiateMultipart(rec2, req2, "EXAMPLE-mp.bin")
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("卷不可用 init = %d, want 400", rec2.Code)
	}
}

// TestMultipartUploadPart_RecordsLedgerAndReuploadNet 上传即入双账本；同 partNumber 重传按差分释放。
func TestMultipartUploadPart_RecordsLedgerAndReuploadNet(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "EXAMPLE-mp.bin"
	uploadID := f.initiate(key)

	part1 := []byte("abc")
	rec := f.putPart(key, uploadID, 1, part1)
	if rec.Code != http.StatusOK {
		t.Fatalf("part1 = %d body=%q", rec.Code, rec.Body.String())
	}
	if want := `"` + md5Hex(part1) + `"`; rec.Header().Get("ETag") != want {
		t.Fatalf("part1 ETag=%q, want %q", rec.Header().Get("ETag"), want)
	}
	if got := f.chunks().Usage(); got != int64(len(part1)) {
		t.Fatalf("part1 后 chunk 桶记账=%d, want %d", got, len(part1))
	}
	if got := f.volPool.Usage(); got != int64(len(part1)) {
		t.Fatalf("part1 后卷池记账=%d, want %d", got, len(part1))
	}

	// 同 partNumber 重传（更大）：净账 = 新 part 大小，不叠加。
	bigger := []byte("abcdef")
	if rec := f.putPart(key, uploadID, 1, bigger); rec.Code != http.StatusOK {
		t.Fatalf("part1 重传 = %d body=%q", rec.Code, rec.Body.String())
	}
	if got := f.chunks().Usage(); got != int64(len(bigger)) {
		t.Fatalf("重传后 chunk 桶记账=%d, want %d（净账）", got, len(bigger))
	}
	if got := f.volPool.Usage(); got != int64(len(bigger)) {
		t.Fatalf("重传后卷池记账=%d, want %d（净账）", got, len(bigger))
	}
	if st, err := f.root.Stat(f.partRel(uploadID, 1)); err != nil || st.Size() != int64(len(bigger)) {
		t.Fatalf("part 文件大小/存在性不符: st=%v err=%v", st, err)
	}
}

// TestMultipartUploadPart_RejectsInvalidRequests 缺参/非法 partNumber/越权/超额 507。
func TestMultipartUploadPart_RejectsInvalidRequests(t *testing.T) {
	t.Parallel()

	t.Run("非法 partNumber", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		key := "EXAMPLE-mp.bin"
		uploadID := f.initiate(key)
		for _, bad := range []string{"0", "-1", "10001", "abc"} {
			rec := f.do(http.MethodPut, "/s3/"+key+"?partNumber="+bad+"&uploadId="+uploadID, []byte("x"), true)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("partNumber=%q = %d, want 400", bad, rec.Code)
			}
		}
		if got := f.chunks().Usage(); got != 0 {
			t.Fatalf("非法 partNumber 不应入账, usage=%d", got)
		}
	})

	t.Run("缺 uploadId/partNumber", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		req := httptest.NewRequest(http.MethodPut, "/s3/EXAMPLE-mp.bin", bytes.NewReader([]byte("x")))
		signRequest(req, []byte("x"), time.Now(), testS3SKHex())
		rec := httptest.NewRecorder()
		f.svc.s3UploadPart(rec, req, "EXAMPLE-mp.bin")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("缺 uploadId/partNumber = %d, want 400", rec.Code)
		}
	})

	t.Run("无签名与错签名", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		key := "EXAMPLE-mp.bin"
		uploadID := f.initiate(key)
		if rec := f.do(http.MethodPut, "/s3/"+key+"?partNumber=1&uploadId="+uploadID, []byte("x"), false); rec.Code != http.StatusUnauthorized {
			t.Fatalf("无签名 part = %d, want 401", rec.Code)
		}
		req := httptest.NewRequest(http.MethodPut, "/s3/"+key+"?partNumber=1&uploadId="+uploadID, bytes.NewReader([]byte("x")))
		signRequest(req, []byte("x"), time.Now(), strings.Repeat("00", 32))
		rec := httptest.NewRecorder()
		f.svc.s3UploadPart(rec, req, key)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("错签名 part = %d, want 403", rec.Code)
		}
	})

	t.Run("超 owner 配额 507 且不落盘", func(t *testing.T) {
		t.Parallel()
		f := newTestFixtureWith(t, func(_ *config.Config, lim *testLimits) { lim.chunk = 4 })
		key := "EXAMPLE-mp.bin"
		uploadID := f.initiate(key)
		if rec := f.putPart(key, uploadID, 1, []byte("abc")); rec.Code != http.StatusOK {
			t.Fatalf("part1 = %d body=%q", rec.Code, rec.Body.String())
		}
		if rec := f.putPart(key, uploadID, 2, []byte("abcde")); rec.Code != http.StatusInsufficientStorage {
			t.Fatalf("超额 part2 = %d, want 507", rec.Code)
		}
		if f.exists(f.partRel(uploadID, 2)) {
			t.Fatal("超额 part 不应落盘")
		}
		if got := f.chunks().Usage(); got != 3 {
			t.Fatalf("超额后记账=%d, want 3（仅保留 part1）", got)
		}
	})

	t.Run("part 写入失败 500", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		key := "EXAMPLE-mp.bin"
		uploadID := f.initiate(key)
		// 把目标 part 路径占成一个目录 ⇒ 后续 part 无法落盘（RootWriteFile 失败）。
		if err := f.root.MkdirAll(f.partRel(uploadID, 1), 0o755); err != nil {
			t.Fatalf("MkdirAll(part 占位): %v", err)
		}
		if rec := f.putPart(key, uploadID, 1, []byte("abc")); rec.Code != http.StatusInternalServerError {
			t.Fatalf("写盘失败 part = %d, want 500", rec.Code)
		}
	})
}

// TestMultipartComplete_SettlesNet 成功完成：目标内容拼接、复合 ETag、parts/meta 清理、
// 记账净额 = 目标大小（chunk 桶归零，目标账本 = 文件大小，不双计）。
func TestMultipartComplete_SettlesNet(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "dir/EXAMPLE-mp.bin"
	uploadID := f.initiate(key)

	parts := map[int][]byte{1: []byte("hello "), 2: []byte("world")}
	etags := map[int]string{}
	for _, num := range []int{1, 2} {
		rec := f.putPart(key, uploadID, num, parts[num])
		if rec.Code != http.StatusOK {
			t.Fatalf("part%d = %d body=%q", num, rec.Code, rec.Body.String())
		}
		etags[num] = NormalizeETag(rec.Header().Get("ETag"))
	}
	if got := f.chunks().Usage(); got != 11 {
		t.Fatalf("complete 前 chunk 桶记账=%d, want 11", got)
	}

	rec := f.complete(key, uploadID, []CompletePart{
		{PartNumber: 1, ETag: `"` + etags[1] + `"`},
		{PartNumber: 2, ETag: etags[2]},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("complete = %d body=%q", rec.Code, rec.Body.String())
	}
	wantETag := md5Hex(append([]byte(mustMD5Bytes(t, parts[1])), mustMD5Bytes(t, parts[2])...)) + "-2"
	if body := rec.Body.String(); !strings.Contains(body, "<ETag>"+wantETag+"</ETag>") {
		t.Fatalf("complete 响应缺复合 ETag %q: %q", wantETag, body)
	}

	// 目标内容 = parts 顺序拼接。
	fh, err := f.root.Open("user/" + key)
	if err != nil {
		t.Fatalf("目标文件不存在: %v", err)
	}
	var got bytes.Buffer
	if _, cerr := got.ReadFrom(fh); cerr != nil {
		t.Fatalf("读目标文件: %v", cerr)
	}
	_ = fh.Close()
	if got.String() != "hello world" {
		t.Fatalf("目标内容=%q, want %q", got.String(), "hello world")
	}

	// parts 与 meta 清理；chunk 桶记账归零；目标账本 = 文件大小；ingest meta 已写。
	for _, num := range []int{1, 2} {
		if f.exists(f.partRel(uploadID, num)) {
			t.Fatalf("part%d 完成后应删除", num)
		}
	}
	if f.exists(f.metaRel(uploadID)) {
		t.Fatal("会话 meta 完成后应删除")
	}
	if got := f.chunks().Usage(); got != 0 {
		t.Fatalf("完成后 chunk 桶记账=%d, want 0", got)
	}
	if got := f.userScope().Usage(); got != 11 {
		t.Fatalf("完成后目标账本=%d, want 11（净额）", got)
	}
	if got := f.volPool.Usage(); got != 11 {
		t.Fatalf("完成后卷池记账=%d, want 11（净额）", got)
	}
	f.meta.mu.Lock()
	defer f.meta.mu.Unlock()
	if f.meta.writeCalls != 1 || f.meta.lastRel != "user/"+key || f.meta.lastOwner != testS3Owner {
		t.Fatalf("写后 meta 调用=%d owner=%q rel=%q", f.meta.writeCalls, f.meta.lastOwner, f.meta.lastRel)
	}
}

// mustMD5Bytes 返回 data 的 MD5 原始 16 字节（复合 ETag 参照）。
func mustMD5Bytes(t *testing.T, data []byte) []byte {
	t.Helper()
	sum := md5.Sum(data) //nolint:gosec // G401: S3 复合 ETag 协议要求 MD5（测试参照实现）
	return sum[:]
}

// TestMultipartComplete_RejectsBadRequests 各校验失败分支（400/409）与不变式。
func TestMultipartComplete_RejectsBadRequests(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		setup func(t *testing.T, f *testFixture) (key, uploadID string, body []byte, want int)
	}{
		{
			name: "body 非 XML",
			setup: func(t *testing.T, f *testFixture) (string, string, []byte, int) {
				t.Helper()
				return "EXAMPLE-mp.bin", f.initiate("EXAMPLE-mp.bin"), []byte("<not-xml"), http.StatusBadRequest
			},
		},
		{
			name: "无 part",
			setup: func(t *testing.T, f *testFixture) (string, string, []byte, int) {
				t.Helper()
				return "EXAMPLE-mp.bin", f.initiate("EXAMPLE-mp.bin"), []byte("<CompleteMultipartUpload></CompleteMultipartUpload>"), http.StatusBadRequest
			},
		},
		{
			name: "重复 PartNumber",
			setup: func(t *testing.T, f *testFixture) (string, string, []byte, int) {
				t.Helper()
				up := f.initiate("EXAMPLE-mp.bin")
				return "EXAMPLE-mp.bin", up, completePartsXML([]CompletePart{{PartNumber: 1}, {PartNumber: 1}}), http.StatusBadRequest
			},
		},
		{
			name: "PartNumber 越界",
			setup: func(t *testing.T, f *testFixture) (string, string, []byte, int) {
				t.Helper()
				up := f.initiate("EXAMPLE-mp.bin")
				return "EXAMPLE-mp.bin", up, completePartsXML([]CompletePart{{PartNumber: 0}}), http.StatusBadRequest
			},
		},
		{
			name: "会话 key 不匹配",
			setup: func(t *testing.T, f *testFixture) (string, string, []byte, int) {
				t.Helper()
				up := f.initiate("EXAMPLE-a.bin")
				return "EXAMPLE-b.bin", up, completePartsXML([]CompletePart{{PartNumber: 1}}), http.StatusConflict
			},
		},
		{
			name: "会话 meta 缺失",
			setup: func(t *testing.T, _ *testFixture) (string, string, []byte, int) {
				t.Helper()
				return "EXAMPLE-mp.bin", "ffffffffffffffffffffffffffffffff", completePartsXML([]CompletePart{{PartNumber: 1}}), http.StatusConflict
			},
		},
		{
			name: "part 缺失",
			setup: func(t *testing.T, f *testFixture) (string, string, []byte, int) {
				t.Helper()
				return "EXAMPLE-mp.bin", f.initiate("EXAMPLE-mp.bin"), completePartsXML([]CompletePart{{PartNumber: 1}}), http.StatusBadRequest
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newTestFixture(t)
			key, uploadID, body, want := tc.setup(t, f)
			rec := f.do(http.MethodPost, "/s3/"+key+"?uploadId="+uploadID, body, true)
			if rec.Code != want {
				t.Fatalf("%s = %d, want %d body=%q", tc.name, rec.Code, want, rec.Body.String())
			}
		})
	}

	t.Run("缺 uploadId", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		body := completePartsXML([]CompletePart{{PartNumber: 1}})
		req := httptest.NewRequest(http.MethodPost, "/s3/EXAMPLE-mp.bin", bytes.NewReader(body))
		signRequest(req, body, time.Now(), testS3SKHex())
		rec := httptest.NewRecorder()
		f.svc.s3CompleteMultipart(rec, req, "EXAMPLE-mp.bin")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("缺 uploadId = %d, want 400", rec.Code)
		}
	})

	t.Run("卷不可用", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		body := completePartsXML([]CompletePart{{PartNumber: 1}})
		bare := New(Deps{Logger: f.svc.d.Logger, Credentials: f.ring, TenantFor: func(string) *storage.Tenant { return nil }})
		req := httptest.NewRequest(http.MethodPost, "/s3/EXAMPLE-mp.bin?uploadId=abc", bytes.NewReader(body))
		signRequest(req, body, time.Now(), testS3SKHex())
		rec := httptest.NewRecorder()
		bare.s3CompleteMultipart(rec, req, "EXAMPLE-mp.bin")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("卷不可用 complete = %d, want 400", rec.Code)
		}
	})
}

// TestMultipartComplete_ETagMismatchKeepsParts part ETag 不符：400，**既有目标原样保留**
// （S3 语义：失败的 CompleteMultipartUpload 不得破坏替换前已存在的对象），parts 与记账保留。
func TestMultipartComplete_ETagMismatchKeepsParts(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "EXAMPLE-mp.bin"
	uploadID := f.initiate(key)
	data := []byte("abc")
	rec := f.putPart(key, uploadID, 1, data)
	if rec.Code != http.StatusOK {
		t.Fatalf("part1 = %d", rec.Code)
	}
	f.writeUserFile(key, []byte("stale-content"))

	bad := f.complete(key, uploadID, []CompletePart{{PartNumber: 1, ETag: md5Hex([]byte("other"))}})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("ETag 不符 complete = %d, want 400 body=%q", bad.Code, bad.Body.String())
	}
	if got := f.readUserFile(t, key); got != "stale-content" {
		t.Fatalf("失败的 complete 必须保留既有目标内容, got %q", got)
	}
	if !f.exists(f.partRel(uploadID, 1)) {
		t.Fatal("失败重试语义：part 必须保留")
	}
	if got := f.chunks().Usage(); got != int64(len(data)) {
		t.Fatalf("失败后 part 记账=%d, want %d（保留）", got, len(data))
	}
}

// TestMultipartComplete_OverwriteAtomic 失败的 complete（ETag 不符）不得破坏既有 S3 对象，
// 成功的 complete 用新内容原子替换；临时拼接文件不得残留。
func TestMultipartComplete_OverwriteAtomic(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "overwrite-atomic.bin"
	put := f.do(http.MethodPut, "/s3/"+key, []byte("OLD-OBJECT"), true)
	if put.Code != http.StatusCreated {
		t.Fatalf("PUT old = %d body=%q", put.Code, put.Body.String())
	}
	// 失败路径：错误 ETag ⇒ 400，旧对象内容仍在。
	up1 := f.initiate(key)
	if rec := f.putPart(key, up1, 1, []byte("NEW-PART")); rec.Code != http.StatusOK {
		t.Fatalf("part = %d", rec.Code)
	}
	if rec := f.complete(key, up1, []CompletePart{{PartNumber: 1, ETag: `"wrong"`}}); rec.Code != http.StatusBadRequest {
		t.Fatalf("错误 ETag complete = %d, want 400", rec.Code)
	}
	if got := f.do(http.MethodGet, "/s3/"+key, nil, true); got.Code != http.StatusOK || got.Body.String() != "OLD-OBJECT" {
		t.Fatalf("失败 complete 不得破坏既有对象: status=%d body=%q", got.Code, got.Body.String())
	}
	// 成功路径：同一会话用正确 ETag 重试 ⇒ 200，目标替换为 part 内容，临时文件无残留。
	etag := md5Hex([]byte("NEW-PART"))
	if rec := f.complete(key, up1, []CompletePart{{PartNumber: 1, ETag: etag}}); rec.Code != http.StatusOK {
		t.Fatalf("正确 ETag complete = %d body=%q", rec.Code, rec.Body.String())
	}
	if got := f.do(http.MethodGet, "/s3/"+key, nil, true); got.Code != http.StatusOK || got.Body.String() != "NEW-PART" {
		t.Fatalf("成功 complete 应替换目标: status=%d body=%q", got.Code, got.Body.String())
	}
	if entries, err := f.root.ReadDir("chunk"); err == nil {
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), S3CompleteTempPrefix) {
				t.Fatalf("临时拼接文件残留: %s", e.Name())
			}
		}
	}
}

// TestMultipartAbort_ClearsSessionAndLedger abort 清 parts+meta 并逐个释放记账。
func TestMultipartAbort_ClearsSessionAndLedger(t *testing.T) {
	t.Parallel()

	t.Run("正常 abort", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		key := "EXAMPLE-mp.bin"
		uploadID := f.initiate(key)
		for num, data := range map[int][]byte{1: []byte("abc"), 2: []byte("de")} {
			if rec := f.putPart(key, uploadID, num, data); rec.Code != http.StatusOK {
				t.Fatalf("part%d = %d", num, rec.Code)
			}
		}
		if rec := f.abortSession(key, uploadID); rec.Code != http.StatusNoContent {
			t.Fatalf("abort = %d, want 204 body=%q", rec.Code, rec.Body.String())
		}
		for num := range map[int]struct{}{1: {}, 2: {}} {
			if f.exists(f.partRel(uploadID, num)) {
				t.Fatalf("abort 后 part%d 应删除", num)
			}
		}
		if f.exists(f.metaRel(uploadID)) {
			t.Fatal("abort 后会话 meta 应删除")
		}
		if got := f.chunks().Usage(); got != 0 {
			t.Fatalf("abort 后记账=%d, want 0", got)
		}
	})

	t.Run("缺 uploadId", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		req := httptest.NewRequest(http.MethodDelete, "/s3/EXAMPLE-mp.bin", nil)
		signRequest(req, nil, time.Now(), testS3SKHex())
		rec := httptest.NewRecorder()
		f.svc.s3AbortMultipart(rec, req, "EXAMPLE-mp.bin")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("缺 uploadId abort = %d, want 400", rec.Code)
		}
	})

	t.Run("无签名", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		if rec := f.do(http.MethodDelete, "/s3/EXAMPLE-mp.bin?uploadId=abc", nil, false); rec.Code != http.StatusUnauthorized {
			t.Fatalf("无签名 abort = %d, want 401", rec.Code)
		}
	})

	t.Run("卷不可用", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		bare := New(Deps{Logger: f.svc.d.Logger, Credentials: f.ring, TenantFor: func(string) *storage.Tenant { return nil }})
		req := httptest.NewRequest(http.MethodDelete, "/s3/EXAMPLE-mp.bin?uploadId=abc", nil)
		signRequest(req, nil, time.Now(), testS3SKHex())
		rec := httptest.NewRecorder()
		bare.s3AbortMultipart(rec, req, "EXAMPLE-mp.bin")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("卷不可用 abort = %d, want 400", rec.Code)
		}
	})
}

// TestMultipartAbort_RequiresOwnerAndMatchingKey abort 必须校验会话归属与 key：
// 否则任意 owner 凭 uploadID 可删除他人会话的 parts/meta（越权破坏），且用自己账本
// 释放他人背书的分块记账（配额失真）。不存在/不匹配一律 404 且不得触碰会话数据。
func TestMultipartAbort_RequiresOwnerAndMatchingKey(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "EXAMPLE-mp.bin"
	uploadID := f.initiate(key)
	if rec := f.putPart(key, uploadID, 1, []byte("abc")); rec.Code != http.StatusOK {
		t.Fatalf("putPart = %d", rec.Code)
	}
	assertIntact := func(tag string) {
		t.Helper()
		if !f.exists(f.partRel(uploadID, 1)) {
			t.Fatalf("%s 后 part 仍应存在（不得越权删除）", tag)
		}
		if !f.exists(f.metaRel(uploadID)) {
			t.Fatalf("%s 后会话 meta 仍应存在", tag)
		}
	}

	// 1) 键不匹配：同一 owner 用其它 key 的 DELETE 不得删除会话。
	if rec := f.abortSession("EXAMPLE-other.bin", uploadID); rec.Code != http.StatusNotFound {
		t.Fatalf("key 不匹配 abort = %d, want 404 body=%q", rec.Code, rec.Body.String())
	}
	assertIntact("key 不匹配 abort")

	// 2) 跨 owner：另一个 AK（不同 owner）凭同一 uploadID abort 必须 404。
	const bobAK = "EXAMPLEACCESSKEY0002"
	const bobOwner = "EXAMPLE-bob-owner"
	bobSK := bytes.Repeat([]byte{0x3b}, 32)
	if err := f.ring.UpsertAK(bobAK, bobOwner); err != nil {
		t.Fatalf("UpsertAK bob: %v", err)
	}
	if _, err := f.ring.AddKey(bobAK, bobSK); err != nil {
		t.Fatalf("AddKey bob: %v", err)
	}
	req := httptest.NewRequest(http.MethodDelete, "/s3/"+key+"?uploadId="+uploadID, nil)
	req.Host = testS3Host
	now := time.Now()
	req.Header.Set("x-amz-date", now.UTC().Format("20060102T150405Z"))
	req.Header.Set("x-amz-content-sha256", hex.EncodeToString(sha256Bytes(nil)))
	req.Header.Set("Authorization", sigV4Sign(bobAK, hex.EncodeToString(bobSK),
		req.Method, req.URL.EscapedPath(), req.URL.RawQuery, nil, now))
	rec := httptest.NewRecorder()
	f.svc.Handler(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("跨 owner abort = %d, want 404 body=%q", rec.Code, rec.Body.String())
	}
	assertIntact("跨 owner abort")

	// 合法 owner+key 仍可正常 abort。
	if rec := f.abortSession(key, uploadID); rec.Code != http.StatusNoContent {
		t.Fatalf("合法 abort = %d, want 204", rec.Code)
	}
	if f.exists(f.partRel(uploadID, 1)) || f.exists(f.metaRel(uploadID)) {
		t.Fatal("合法 abort 后会话数据应清除")
	}
}

// TestCompleteMultipart_RejectsOtherOwner complete 必须校验会话 meta 的 owner：
// 只比 metaKey 时任意已认证 owner 凭 uploadId+key 可完成/窃取他人会话对象并删除其 parts。
func TestCompleteMultipart_RejectsOtherOwner(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "EXAMPLE-complete-owner.bin"
	uploadID := f.initiate(key)
	recPart := f.putPart(key, uploadID, 1, []byte("abc"))
	if recPart.Code != http.StatusOK {
		t.Fatalf("putPart = %d", recPart.Code)
	}
	body := completePartsXML([]CompletePart{{PartNumber: 1, ETag: NormalizeETag(recPart.Header().Get("ETag"))}})

	const bobAK = "EXAMPLEACCESSKEY0002"
	const bobOwner = "EXAMPLE-bob-owner"
	bobSK := bytes.Repeat([]byte{0x3b}, 32)
	if err := f.ring.UpsertAK(bobAK, bobOwner); err != nil {
		t.Fatalf("UpsertAK bob: %v", err)
	}
	if _, err := f.ring.AddKey(bobAK, bobSK); err != nil {
		t.Fatalf("AddKey bob: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/s3/"+key+"?uploadId="+uploadID, bytes.NewReader(body))
	signRequestAs(req, body, time.Now(), bobAK, hex.EncodeToString(bobSK))
	rec := httptest.NewRecorder()
	f.svc.Handler(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("跨 owner complete = %d, want 409 body=%q", rec.Code, rec.Body.String())
	}
	if !f.exists(f.partRel(uploadID, 1)) || !f.exists(f.metaRel(uploadID)) {
		t.Fatal("跨 owner complete 不得删除原会话 part/meta")
	}
	if f.exists("user/" + key) {
		t.Fatal("跨 owner complete 不得生成目标对象")
	}

	// 会话仍完好：合法 owner 随后可正常 complete。
	if rec := f.complete(key, uploadID, []CompletePart{{PartNumber: 1, ETag: NormalizeETag(recPart.Header().Get("ETag"))}}); rec.Code != http.StatusOK {
		t.Fatalf("合法 complete = %d body=%q", rec.Code, rec.Body.String())
	}
	if !f.exists("user/" + key) {
		t.Fatal("合法 complete 后应生成对象")
	}
}

// TestS3CompleteReadBody_ReadError complete 请求体读失败按 400（不是 413）。
func TestS3CompleteReadBody_ReadError(t *testing.T) {
	t.Parallel()
	req := httptest.NewRequest(http.MethodPost, "/s3/EXAMPLE-mp.bin?uploadId=abc", nil)
	req.Body = io.NopCloser(brokenReader{})
	rec := httptest.NewRecorder()
	if _, ok := s3CompleteReadBody(rec, req); ok {
		t.Fatal("读失败应返回 ok=false")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("读失败 = %d, want 400 body=%q", rec.Code, rec.Body.String())
	}
}

// TestSweepStaleMultipart_OnlyExpiredSessions 只清过期会话；旧格式 meta（无 owner）
// 只清文件、不释放记账（不误扣他人账本）。
func TestSweepStaleMultipart_OnlyExpiredSessions(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	staleKey := "EXAMPLE-stale.bin"
	staleID := f.initiate(staleKey)
	if rec := f.putPart(staleKey, staleID, 1, []byte("abc")); rec.Code != http.StatusOK {
		t.Fatalf("stale part = %d", rec.Code)
	}
	legacyKey := "EXAMPLE-legacy.bin"
	legacyID := f.initiate(legacyKey)
	if rec := f.putPart(legacyKey, legacyID, 1, []byte("abcde")); rec.Code != http.StatusOK {
		t.Fatalf("legacy part = %d", rec.Code)
	}
	freshKey := "EXAMPLE-fresh.bin"
	freshID := f.initiate(freshKey)
	if rec := f.putPart(freshKey, freshID, 1, []byte("abcdefg")); rec.Code != http.StatusOK {
		t.Fatalf("fresh part = %d", rec.Code)
	}
	if got := f.chunks().Usage(); got != 15 {
		t.Fatalf("清扫前记账=%d, want 15", got)
	}

	// 把 legacy 会话 meta 改写为旧格式（单行 key，无 owner），并把两个会话都回拨到过期。
	f.writeRaw(f.metaRel(legacyID), []byte(legacyKey))
	for _, id := range []string{staleID, legacyID} {
		f.ageFile(f.metaRel(id), 25*time.Hour)
	}

	if swept := f.svc.SweepStaleMultipart(f.root); swept != 2 {
		t.Fatalf("清扫会话数=%d, want 2", swept)
	}
	for _, id := range []string{staleID, legacyID} {
		if f.exists(f.partRel(id, 1)) {
			t.Fatalf("过期会话 %s 的 part 应删除", id)
		}
		if f.exists(f.metaRel(id)) {
			t.Fatalf("过期会话 %s 的 meta 应删除", id)
		}
	}
	if !f.exists(f.metaRel(freshID)) || !f.exists(f.partRel(freshID, 1)) {
		t.Fatal("在途（未过期）会话不得被清理")
	}
	// stale: 3 字节释放；legacy: owner 未知 ⇒ 5 字节保留；fresh: 7 字节保留。
	if got := f.chunks().Usage(); got != 12 {
		t.Fatalf("清扫后记账=%d, want 12（legacy+fresh 保留）", got)
	}
	if swept := f.svc.SweepStaleMultipart(f.root); swept != 0 {
		t.Fatalf("再次清扫=%d, want 0（无可清理会话）", swept)
	}
}

// TestSweepStaleMultipart_NoChunkBucket chunk 桶不存在时静默返回 0。
func TestSweepStaleMultipart_NoChunkBucket(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	if swept := f.svc.SweepStaleMultipart(f.root); swept != 0 {
		t.Fatalf("无 chunk 桶时清扫=%d, want 0", swept)
	}
}

// TestStaleMultipartSession 会话 meta 判定：前缀/后缀/过期/空 ID。
func TestStaleMultipartSession(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	files := map[string]time.Duration{
		"s3mp-EXAMPLE1.meta":   25 * time.Hour,
		"s3mp-EXAMPLE2.meta":   0,
		"s3mp-EXAMPLE3.part.1": 25 * time.Hour,
		"other.meta":           25 * time.Hour,
		"s3mp-.meta":           25 * time.Hour,
	}
	old := time.Now().Add(-30 * time.Hour)
	for name, age := range files {
		abs := filepath.Join(dir, name)
		if err := os.WriteFile(abs, []byte("x"), 0o644); err != nil {
			t.Fatalf("写 %s: %v", name, err)
		}
		if age > 0 {
			if err := os.Chtimes(abs, old, old); err != nil {
				t.Fatalf("Chtimes %s: %v", name, err)
			}
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	want := map[string]struct {
		uploadID string
		stale    bool
	}{
		"s3mp-EXAMPLE1.meta":   {uploadID: "EXAMPLE1", stale: true},
		"s3mp-EXAMPLE2.meta":   {},
		"s3mp-EXAMPLE3.part.1": {},
		"other.meta":           {},
		"s3mp-.meta":           {},
	}
	for _, e := range entries {
		uploadID, stale := staleMultipartSession(e, time.Now())
		exp := want[e.Name()]
		if uploadID != exp.uploadID || stale != exp.stale {
			t.Fatalf("staleMultipartSession(%s)=(%q,%v), want (%q,%v)",
				e.Name(), uploadID, stale, exp.uploadID, exp.stale)
		}
	}
}

// TestReadMultipartMeta 新旧格式与缺失/不可读。
func TestReadMultipartMeta(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	f.writeRaw(f.metaRel("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"), []byte(testS3Owner+"\n"+"EXAMPLE-k.bin"))
	if owner, key, err := ReadMultipartMeta(f.root, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err != nil ||
		owner != testS3Owner || key != "EXAMPLE-k.bin" {
		t.Fatalf("新格式解读=(%q,%q,%v)", owner, key, err)
	}

	f.writeRaw(f.metaRel("bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"), []byte("EXAMPLE-legacy.bin"))
	if owner, key, err := ReadMultipartMeta(f.root, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"); err != nil ||
		owner != "" || key != "EXAMPLE-legacy.bin" {
		t.Fatalf("旧格式解读=(%q,%q,%v)", owner, key, err)
	}

	if _, _, err := ReadMultipartMeta(f.root, "cccccccccccccccccccccccccccccccc"); err == nil {
		t.Fatal("缺失会话 meta 应报错")
	}
}

// TestS3PartTotalSize 合计 parts 大小；缺失 part 报错。
func TestS3PartTotalSize(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	id := "dddddddddddddddddddddddddddddddd"
	f.writeRaw(f.partRel(id, 1), []byte("ab"))
	f.writeRaw(f.partRel(id, 2), []byte("cde"))

	total, err := s3PartTotalSize(f.root, id, []CompletePart{{PartNumber: 1}, {PartNumber: 2}})
	if err != nil || total != 5 {
		t.Fatalf("合计=(%d,%v), want (5,nil)", total, err)
	}
	if _, err := s3PartTotalSize(f.root, id, []CompletePart{{PartNumber: 3}}); err == nil {
		t.Fatal("缺失 part 应报错")
	}
}

// TestPartLedger_RemoveHelpers 删除即释放；删除失败不释放；空会话只删本会话 parts。
func TestPartLedger_RemoveHelpers(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	led := f.svc.newS3PartLedger(testS3Owner, f.tenant)
	resv := led.Reserve(4)
	if resv == nil {
		t.Fatal("预留应成功")
	}
	resv.Commit(led, 4)

	f.writeRaw(f.partRel("eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", 1), []byte("abcd"))
	if !led.removePartReleasing(f.root, f.partRel("eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", 1)) {
		t.Fatal("删除存在的 part 应成功")
	}
	if got := f.chunks().Usage(); got != 0 {
		t.Fatalf("删除后记账=%d, want 0", got)
	}
	if led.removePartReleasing(f.root, f.partRel("eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee", 1)) {
		t.Fatal("重复删除应返回 false")
	}

	// removeSessionParts：只删本会话前缀，其他文件保留。
	sessionID := "ffffffffffffffffffffffffffffffff"
	for num, data := range map[int][]byte{1: []byte("ab"), 2: []byte("cde")} {
		f.writeRaw(f.partRel(sessionID, num), data)
	}
	f.writeRaw("chunk/other.bin", []byte("keep"))
	resv2 := led.Reserve(5)
	resv2.Commit(led, 5)
	entries, err := f.root.ReadDir("chunk")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	n, bytes, failed := led.removeSessionParts(f.root, entries, sessionID)
	if n != 2 || bytes != 5 || failed != 0 {
		t.Fatalf("removeSessionParts=(%d,%d,failed=%d), want (2,5,0)", n, bytes, failed)
	}
	if got := f.chunks().Usage(); got != 0 {
		t.Fatalf("会话清理后记账=%d, want 0", got)
	}
	if !f.exists("chunk/other.bin") {
		t.Fatal("非本会话文件不得删除")
	}
}

// TestPartLedger_ReserveRollbackAndNilSafety 两侧预留失败回滚、Release/Commit 的 nil 与 no-op 语义。
func TestPartLedger_ReserveRollbackAndNilSafety(t *testing.T) {
	t.Parallel()
	scopePool := quota.NewPool(10)
	volPool := quota.NewPool(2)
	led := &PartLedger{Scope: scopePool.Scope("chunk", 10), Pool: volPool}

	if resv := led.Reserve(4); resv != nil {
		t.Fatal("卷池仅 2 字节，4 字节双预留应整体失败")
	}
	if got := scopePool.Reserved(); got != 0 {
		t.Fatalf("失败后 scope 预留=%d, want 0（已回滚）", got)
	}
	if got := scopePool.Usage(); got != 0 {
		t.Fatalf("失败后 scope 已确认=%d, want 0", got)
	}

	// 成功预留后 Release：两侧预留归零。
	led2 := &PartLedger{Scope: scopePool.Scope("chunk", 10), Pool: quota.NewPool(10)}
	resv := led2.Reserve(3)
	if resv == nil {
		t.Fatal("预留应成功")
	}
	resv.Release()
	if got := scopePool.Reserved(); got != 0 {
		t.Fatalf("Release 后 scope 预留=%d, want 0", got)
	}

	// nil / 空句柄安全。
	var nilRes *PartReservation
	nilRes.Release()
	nilRes.Commit(led2, 3)
	var nilLed *PartLedger
	if nilLed.Active() {
		t.Fatal("nil ledger 不应 Active")
	}
	if got := nilLed.Reserve(1); got == nil {
		t.Fatal("nil ledger 的 Reserve 应返回空句柄（no-op），而非 nil")
	}
	nilLed.ReleaseCommitted(5)
	if got := led2.Reserve(0); got == nil {
		t.Fatal("size<=0 应返回空句柄")
	}

	// owner 为空 ⇒ no-op 句柄。
	if got := fNoopLedger(t); got.Active() {
		t.Fatal("owner 为空时应为 no-op 账本")
	}
}

// fNoopLedger 返回 owner 未知时 newS3PartLedger 的产物（no-op）。
func fNoopLedger(t *testing.T) *PartLedger {
	t.Helper()
	f := newTestFixture(t)
	return f.svc.newS3PartLedger("", f.tenant)
}

// TestCompleteSettlement_CommitTarget 目标结算按落盘真值（stat）差分；nil/负值/缺失回落 fallback。
func TestCompleteSettlement_CommitTarget(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	var nilSettle *CompleteSettlement
	nilSettle.CommitTarget(f.root, "user/EXAMPLE-none.bin", 3) // 不 panic

	f.writeUserFile("EXAMPLE-target.bin", []byte("abcd"))
	scope := f.userScope()
	settle := &CompleteSettlement{Scope: scope, Pool: f.volPool, Prev: 0}
	settle.CommitTarget(f.root, "user/EXAMPLE-target.bin", 10) // 落盘 4 字节 ⇒ 按 stat 计
	if got := scope.Usage(); got != 4 {
		t.Fatalf("scope 记账=%d, want 4（按落盘真值）", got)
	}
	if got := f.volPool.Usage(); got != 4 {
		t.Fatalf("卷池记账=%d, want 4", got)
	}

	// 目标不存在 ⇒ 回落 parts 合计。
	missing := &CompleteSettlement{Scope: scope, Pool: f.volPool, Prev: 4}
	missing.CommitTarget(f.root, "user/EXAMPLE-missing.bin", 6)
	if got := scope.Usage(); got != 6 {
		t.Fatalf("缺失目标回落 fallback 后 scope=%d, want 6", got)
	}
	if got := f.volPool.Usage(); got != 6 {
		t.Fatalf("缺失目标回落 fallback 后卷池=%d, want 6", got)
	}

	// 负值 no-op。
	neg := &CompleteSettlement{Scope: scope, Prev: 6}
	neg.CommitTarget(f.root, "user/EXAMPLE-missing.bin", -1)
	if got := scope.Usage(); got != 6 {
		t.Fatalf("负 total 应为 no-op, scope=%d", got)
	}
}

// TestMultipartInitiate_MetaWriteFailure 会话 meta 落盘失败 → 500（不返回 UploadId）。
func TestMultipartInitiate_MetaWriteFailure(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	// chunk 桶位置被普通文件占据 ⇒ meta 无法落盘。
	f.writeRaw("chunk", []byte("occupied"))
	rec := f.do(http.MethodPost, "/s3/EXAMPLE-mp.bin?uploads", nil, true)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("meta 落盘失败 init = %d, want 500 body=%q", rec.Code, rec.Body.String())
	}
}

// TestMultipartUploadPart_TenantAndBodyFailures 卷不可用 400 / 请求体读失败 400。
func TestMultipartUploadPart_TenantAndBodyFailures(t *testing.T) {
	t.Parallel()

	t.Run("卷不可用", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		bare := New(Deps{Logger: f.svc.d.Logger, Credentials: f.ring, TenantFor: func(string) *storage.Tenant { return nil }})
		req := httptest.NewRequest(http.MethodPut, "/s3/EXAMPLE-mp.bin?partNumber=1&uploadId=abc", bytes.NewReader([]byte("x")))
		signRequest(req, []byte("x"), time.Now(), testS3SKHex())
		rec := httptest.NewRecorder()
		bare.s3UploadPart(rec, req, "EXAMPLE-mp.bin")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("卷不可用 part = %d, want 400", rec.Code)
		}
	})

	t.Run("请求体读失败", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		req := httptest.NewRequest(http.MethodPut, "/s3/EXAMPLE-mp.bin?partNumber=1&uploadId=abc", nil)
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=x") // 通过认证头预检，专门验证读体失败分支
		req.Body = io.NopCloser(brokenReader{})
		rec := httptest.NewRecorder()
		f.svc.s3UploadPart(rec, req, "EXAMPLE-mp.bin")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("读体失败 part = %d, want 400 body=%q", rec.Code, rec.Body.String())
		}
	})
}

// TestMultipartComplete_FailurePaths 完成阶段的失败分支：验签、非法 key、目标创建失败、
// part 拼接失败、写后 meta 失败（不阻断）、body 读失败。
func TestMultipartComplete_FailurePaths(t *testing.T) {
	t.Parallel()

	t.Run("无签名 401", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		body := completePartsXML([]CompletePart{{PartNumber: 1}})
		req := httptest.NewRequest(http.MethodPost, "/s3/EXAMPLE-mp.bin?uploadId=abc", bytes.NewReader(body))
		rec := httptest.NewRecorder()
		f.svc.s3CompleteMultipart(rec, req, "EXAMPLE-mp.bin")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("无签名 complete = %d, want 401", rec.Code)
		}
	})

	t.Run("错签名 403", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		body := completePartsXML([]CompletePart{{PartNumber: 1}})
		req := httptest.NewRequest(http.MethodPost, "/s3/EXAMPLE-mp.bin?uploadId=abc", bytes.NewReader(body))
		signRequest(req, body, time.Now(), strings.Repeat("00", 32))
		rec := httptest.NewRecorder()
		f.svc.s3CompleteMultipart(rec, req, "EXAMPLE-mp.bin")
		if rec.Code != http.StatusForbidden {
			t.Fatalf("错签名 complete = %d, want 403", rec.Code)
		}
	})

	t.Run("请求体读失败 400", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		req := httptest.NewRequest(http.MethodPost, "/s3/EXAMPLE-mp.bin?uploadId=abc", nil)
		req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential=x") // 通过认证头预检，专门验证读体失败分支
		req.Body = io.NopCloser(brokenReader{})
		rec := httptest.NewRecorder()
		f.svc.s3CompleteMultipart(rec, req, "EXAMPLE-mp.bin")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("读体失败 complete = %d, want 400", rec.Code)
		}
	})

	t.Run("目标 key 非法 400", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		// 会话 meta 的 key 就是非法路径（会话归属校验先过，再由 UserRel 拒绝）。
		id := "11111111111111111111111111111111"
		f.writeRaw(f.metaRel(id), []byte(testS3Owner+"\n"+"../EXAMPLE-x.bin"))
		f.writeRaw(f.partRel(id, 1), []byte("abc"))
		body := completePartsXML([]CompletePart{{PartNumber: 1, ETag: md5Hex([]byte("abc"))}})
		rec := f.do(http.MethodPost, "/s3/../EXAMPLE-x.bin?uploadId="+id, body, true)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("非法 key complete = %d, want 400 body=%q", rec.Code, rec.Body.String())
		}
	})

	t.Run("目标创建失败 500", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		key := "blocked/EXAMPLE-mp.bin"
		uploadID := f.initiate(key)
		f.writeRaw("user/blocked", []byte("occupied")) // 目标父路径被文件占据 ⇒ 无法建目标
		if rec := f.putPart(key, uploadID, 1, []byte("abc")); rec.Code != http.StatusOK {
			t.Fatalf("part = %d", rec.Code)
		}
		rec := f.complete(key, uploadID, []CompletePart{{PartNumber: 1, ETag: md5Hex([]byte("abc"))}})
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("目标创建失败 complete = %d, want 500 body=%q", rec.Code, rec.Body.String())
		}
	})

	t.Run("part 拼接失败 500 且清理半截目标", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		key := "EXAMPLE-mp.bin"
		uploadID := f.initiate(key)
		// part 路径占成目录：measure 的 Open+Stat 通过，拷贝时底层读错。
		if err := f.root.MkdirAll(f.partRel(uploadID, 1), 0o755); err != nil {
			t.Fatalf("MkdirAll(part 占位): %v", err)
		}
		rec := f.complete(key, uploadID, []CompletePart{{PartNumber: 1, ETag: md5Hex([]byte("abc"))}})
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("拼接失败 complete = %d, want 500 body=%q", rec.Code, rec.Body.String())
		}
		if f.exists("user/" + key) {
			t.Fatal("失败后不应留下半截目标文件")
		}
	})

	t.Run("写后 meta 失败不阻断成功", func(t *testing.T) {
		t.Parallel()
		f := newTestFixture(t)
		f.meta.writeErr = errors.New("sidecar 落盘失败")
		key := "EXAMPLE-mp.bin"
		uploadID := f.initiate(key)
		if rec := f.putPart(key, uploadID, 1, []byte("abc")); rec.Code != http.StatusOK {
			t.Fatalf("part = %d", rec.Code)
		}
		rec := f.complete(key, uploadID, []CompletePart{{PartNumber: 1, ETag: md5Hex([]byte("abc"))}})
		if rec.Code != http.StatusOK {
			t.Fatalf("meta 失败不应阻断成功, got %d body=%q", rec.Code, rec.Body.String())
		}
		if !f.exists("user/" + key) {
			t.Fatal("目标应已落盘")
		}
	})
}

// TestSweepStaleMultipart_MetaRemoveFailure meta 删除失败只记 Warn（best-effort），
// 不影响本次清扫计数与其它会话。
func TestSweepStaleMultipart_MetaRemoveFailure(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	id := "22222222222222222222222222222222"
	// meta 位置是非空目录 ⇒ root.Remove 失败（ENOTEMPTY）。
	if err := f.root.MkdirAll(f.metaRel(id), 0o755); err != nil {
		t.Fatalf("MkdirAll(meta 目录): %v", err)
	}
	f.writeRaw(f.metaRel(id)+"/child", []byte("x"))
	f.ageFile(f.metaRel(id), 25*time.Hour)

	if swept := f.svc.SweepStaleMultipart(f.root); swept != 1 {
		t.Fatalf("清扫会话数=%d, want 1", swept)
	}
	if !f.exists(f.metaRel(id)) {
		t.Fatal("删除失败的 meta 应保留（best-effort，不掩盖）")
	}
}

// TestReadMultipartMeta_ReadError meta 不可读（目录）时返回错误。
func TestReadMultipartMeta_ReadError(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	id := "33333333333333333333333333333333"
	if err := f.root.MkdirAll(f.metaRel(id), 0o755); err != nil {
		t.Fatalf("MkdirAll(meta 目录): %v", err)
	}
	if _, _, err := ReadMultipartMeta(f.root, id); err == nil {
		t.Fatal("meta 不可读时应报错")
	}
}

// TestPartLedger_RemoveFailureKeepsAccounting 删除失败（非空目录）不得释放记账
// ——「删成功才释放」不变量在 abort/清扫同源实现上的一致性。
func TestPartLedger_RemoveFailureKeepsAccounting(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	led := f.svc.newS3PartLedger(testS3Owner, f.tenant)
	resv := led.Reserve(4)
	if resv == nil {
		t.Fatal("预留应成功")
	}
	resv.Commit(led, 4)

	id := "44444444444444444444444444444444"
	// part 位置是非空目录 ⇒ root.Remove 失败。
	if err := f.root.MkdirAll(f.partRel(id, 1), 0o755); err != nil {
		t.Fatalf("MkdirAll(part 目录): %v", err)
	}
	f.writeRaw(f.partRel(id, 1)+"/child", []byte("x"))

	if led.removePartReleasing(f.root, f.partRel(id, 1)) {
		t.Fatal("删除非空目录应失败")
	}
	entries, err := f.root.ReadDir("chunk")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if n, bytes, failed := led.removeSessionParts(f.root, entries, id); n != 0 || bytes != 0 || failed != 1 {
		t.Fatalf("removeSessionParts=(%d,%d,failed=%d), want (0,0,1)", n, bytes, failed)
	}
	if got := f.chunks().Usage(); got != 4 {
		t.Fatalf("删除失败后记账=%d, want 4（不释放）", got)
	}
}

// TestMultipartBodyLimit_413 part 与 complete 的请求体上限（size.DefaultChunkBodyLimit）
// 必须 fail-closed：超限 413 且不落盘（OOM DoS 防护）。
//
// 单条 64MiB 请求体（上限 +1 字节）；两个子步骤串行复用同一缓冲区，避免并行放大内存峰值。
func TestMultipartBodyLimit_413(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("64MiB 请求体在 -short 下跳过")
	}
	f := newTestFixture(t)
	body := make([]byte, size.DefaultChunkBodyLimit+1)

	recPart := f.do(http.MethodPut, "/s3/EXAMPLE-mp.bin?partNumber=1&uploadId=abc", body, true)
	if recPart.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限 part = %d, want 413 body=%q", recPart.Code, recPart.Body.String())
	}
	recComplete := f.do(http.MethodPost, "/s3/EXAMPLE-mp.bin?uploadId=abc", body, true)
	if recComplete.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限 complete = %d, want 413 body=%q", recComplete.Code, recComplete.Body.String())
	}
	if got := f.chunks().Usage(); got != 0 {
		t.Fatalf("超限请求不得入账, usage=%d", got)
	}
}

// TestSweepStaleMultipart_RemovesStaleCompleteTemp 崩溃残留的 complete 临时文件超过 TTL 被清扫；
// 新鲜临时文件保留（可能正在 complete）。
func TestSweepStaleMultipart_RemovesStaleCompleteTemp(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	stale := storage.ChunkPrefix + S3CompleteTempPrefix + "stale.tmp"
	fresh := storage.ChunkPrefix + S3CompleteTempPrefix + "fresh.tmp"
	f.writeRaw(stale, []byte("x"))
	f.writeRaw(fresh, []byte("y"))
	f.ageFile(stale, 25*time.Hour)
	f.svc.SweepStaleMultipart(f.root)
	if f.exists(stale) {
		t.Fatal("过期 complete 临时文件应被清扫")
	}
	if !f.exists(fresh) {
		t.Fatal("未过期 complete 临时文件不得删除")
	}
}

// TestMultipartComplete_LaterPartMismatchKeepsAllPartsAndRetries 锁定多 part complete 的
// ETag 校验必须在**删除任何 part 之前**全部完成：
// 旧实现边拷贝边删 part ⇒ part2 ETag 错时 part1 已被删除，客户端修正 part2 ETag 后重试
// complete 仍报「part 1 缺失」，必须重传 part1（上传浪费）；正确语义：校验失败不动任何 part，
// 修正后直接重试成功。
func TestMultipartComplete_LaterPartMismatchKeepsAllPartsAndRetries(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	key := "retry-multi.bin"
	uploadID := f.initiate(key)
	for _, p := range []struct {
		num  int
		data []byte
	}{{1, []byte("part-one-")}, {2, []byte("part-two")}} {
		rec := f.putPart(key, uploadID, p.num, p.data)
		if rec.Code != http.StatusOK {
			t.Fatalf("part%d = %d", p.num, rec.Code)
		}
	}
	before := f.chunks().Usage()
	bad := f.complete(key, uploadID, []CompletePart{
		{PartNumber: 1, ETag: md5Hex([]byte("part-one-"))},
		{PartNumber: 2, ETag: md5Hex([]byte("WRONG"))},
	})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("part2 ETag 错 complete = %d want 400 body=%q", bad.Code, bad.Body.String())
	}
	for _, num := range []int{1, 2} {
		if !f.exists(f.partRel(uploadID, num)) {
			t.Fatalf("ETag 校验失败不得删除 part%d（否则重试必须重传）", num)
		}
	}
	if got := f.chunks().Usage(); got != before {
		t.Fatalf("失败后 chunk 记账=%d want %d（全部保留）", got, before)
	}
	// 修正 part2 ETag 直接重试完整列表（不重传任何 part）。
	ok := f.complete(key, uploadID, []CompletePart{
		{PartNumber: 1, ETag: md5Hex([]byte("part-one-"))},
		{PartNumber: 2, ETag: md5Hex([]byte("part-two"))},
	})
	if ok.Code != http.StatusOK {
		t.Fatalf("修正后重试 complete = %d body=%q", ok.Code, ok.Body.String())
	}
	if got := f.readUserFile(t, key); got != "part-one-part-two" {
		t.Fatalf("目标内容=%q", got)
	}
}

// TestStoreS3Part_WriteFailureReleasesReservation RootWriteFile 失败（如目标路径被目录占据）
// 必须释放已取得的 chunk Scope/卷池预留；旧实现直接 500 返回 ⇒ reserved 永久泄漏（后续上传假 507）。
func TestStoreS3Part_WriteFailureReleasesReservation(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	uploadID := f.initiate("leak.bin")
	// 让 part 目标路径成为目录 ⇒ RootWriteFile 打开失败。
	if err := f.root.MkdirAll(f.partRel(uploadID, 1), 0o755); err != nil {
		t.Fatalf("MkdirAll partRel: %v", err)
	}
	rec := f.putPart("leak.bin", uploadID, 1, []byte("abcd"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("写入失败应 500, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := f.chunks().Reserved(); got != 0 {
		t.Fatalf("失败后 chunk Scope 预留泄漏 reserved=%d, want 0", got)
	}
	if got := f.volPool.Reserved(); got != 0 {
		t.Fatalf("失败后卷池预留泄漏 reserved=%d, want 0", got)
	}
}

// TestStoreS3Part_ReuploadSamePartUsesNetDelta 配额恰好等于 part 大小时，同大小重传同一
// part 必须成功（净增量 0，旧实现按全量 len(body) 预留 ⇒ 已无可用额度被误 507）。
func TestStoreS3Part_ReuploadSamePartUsesNetDelta(t *testing.T) {
	t.Parallel()
	f := newTestFixtureWith(t, func(_ *config.Config, lim *testLimits) {
		lim.chunk = 4
		lim.volume = 4
	})
	uploadID := f.initiate("net.bin")
	body := []byte("abcd")
	if rec := f.putPart("net.bin", uploadID, 1, body); rec.Code != http.StatusOK {
		t.Fatalf("首次 part 上传应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := f.chunks().Usage(); got != 4 {
		t.Fatalf("前置：chunk usage=%d want 4", got)
	}
	// 同 part 同大小覆盖：净增量 0，不应因「无可用额度」误拒。
	if rec := f.putPart("net.bin", uploadID, 1, body); rec.Code != http.StatusOK {
		t.Fatalf("同大小重传 part 应 200（按净增量预留）, got %d: %s", rec.Code, rec.Body.String())
	}
	if got := f.chunks().Usage(); got != 4 {
		t.Fatalf("重传后 chunk usage=%d want 4（不得双计）", got)
	}
	if got := f.volPool.Usage(); got != 4 {
		t.Fatalf("重传后卷池 usage=%d want 4", got)
	}
}
