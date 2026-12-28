// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// batch_delete_test.go 钉住 S3 **DeleteObjects**（`POST /s3/<bucket>?delete`）的语义：
//
//   - 批量删除成功 ⇒ 200 + `<DeleteResult>` 逐键 `<Deleted>`；
//   - **不存在的键也算成功**（S3 DeleteObject 幂等）——不得出现在 `<Error>` 里；
//   - 单个键非法（空键/路径穿越）⇒ 该键进 `<Error>`，**其它键照常删除**（部分成功是合法结果）；
//   - `Quiet=true` ⇒ 成功项不回 `<Deleted>`；
//   - 空列表 / 超 1000 键 ⇒ 400（整个请求不合法）。
//
// 为什么必须有：`aws s3 rm --recursive`、`rclone purge`、`mc rm --recursive` 都依赖该接口。

import (
	"encoding/xml"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// deleteResultXML 是 `<DeleteResult>` 的最小解析结构（只用测试断言的字段）。
type deleteResultXML struct {
	Deleted []struct {
		Key string `xml:"Key"`
	} `xml:"Deleted"`
	Errors []struct {
		Key  string `xml:"Key"`
		Code string `xml:"Code"`
	} `xml:"Error"`
}

func parseDeleteResult(t *testing.T, body string) deleteResultXML {
	t.Helper()
	var out deleteResultXML
	if err := xml.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("DeleteResult 不是合法 XML（%v）: %q", err, body)
	}
	return out
}

// TestDeleteObjects_DeletesAndIsIdempotent 正常删除 + 重复删除（幂等）都算成功。
func TestDeleteObjects_DeletesAndIsIdempotent(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("a.txt", []byte("a"))
	f.writeUserFile("b.txt", []byte("b"))

	req := `<Delete><Object><Key>a.txt</Key></Object><Object><Key>b.txt</Key></Object><Object><Key>missing.txt</Key></Object></Delete>`
	rec := f.do(http.MethodPost, "/s3/?delete", []byte(req), true)
	if rec.Code != http.StatusOK {
		t.Fatalf("DeleteObjects 应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	got := parseDeleteResult(t, rec.Body.String())
	if len(got.Errors) != 0 {
		t.Fatalf("不该有错误项（不存在的键也算成功）: %+v", got.Errors)
	}
	if len(got.Deleted) != 3 {
		t.Fatalf("Deleted 项数 = %d, want 3（含幂等删除的 missing.txt）", len(got.Deleted))
	}
	if f.exists("a.txt") || f.exists("b.txt") {
		t.Fatal("对象应已删除")
	}
}

// TestDeleteObjects_QuietOmitsDeleted Quiet=true 时成功项不回包，错误项照常回。
func TestDeleteObjects_QuietOmitsDeleted(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("q.txt", []byte("q"))

	req := `<Delete><Quiet>true</Quiet><Object><Key>q.txt</Key></Object></Delete>`
	rec := f.do(http.MethodPost, "/s3/?delete", []byte(req), true)
	if rec.Code != http.StatusOK {
		t.Fatalf("应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	got := parseDeleteResult(t, rec.Body.String())
	if len(got.Deleted) != 0 {
		t.Fatalf("Quiet 模式不得回 Deleted, got %+v", got.Deleted)
	}
	if f.exists("q.txt") {
		t.Fatal("对象仍存在（Quiet 不应影响删除本身）")
	}
}

// TestDeleteObjects_PartialFailureKeepsGoing 单键非法不影响其它键（部分成功）。
func TestDeleteObjects_PartialFailureKeepsGoing(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("keep-going.txt", []byte("x"))

	req := `<Delete><Object><Key></Key></Object><Object><Key>../escape</Key></Object><Object><Key>keep-going.txt</Key></Object></Delete>`
	rec := f.do(http.MethodPost, "/s3/?delete", []byte(req), true)
	if rec.Code != http.StatusOK {
		t.Fatalf("部分失败仍应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	got := parseDeleteResult(t, rec.Body.String())
	if len(got.Errors) != 2 {
		t.Fatalf("应有 2 个错误项（空键 + 越界路径）, got %+v", got.Errors)
	}
	if len(got.Deleted) != 1 {
		t.Fatalf("合法键仍应被删除, got %+v", got.Deleted)
	}
	if f.exists("keep-going.txt") {
		t.Fatal("合法键应已删除")
	}
}

// TestDeleteObjects_RejectsBadRequest 空列表 / 超上限 ⇒ 400（整个请求不合法）。
func TestDeleteObjects_RejectsBadRequest(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)

	cases := map[string]string{
		"空列表":   `<Delete></Delete>`,
		"畸形XML": `<Delete><Object>`,
	}
	for name, body := range cases {
		rec := f.do(http.MethodPost, "/s3/?delete", []byte(body), true)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s 应 400, got %d: %s", name, rec.Code, rec.Body.String())
		}
	}

	// 1001 个键 ⇒ 400。
	var sb strings.Builder
	sb.WriteString(`<Delete>`)
	for i := range maxDeleteObjectsKeys + 1 {
		sb.WriteString(`<Object><Key>k`)
		sb.WriteString(strconv.Itoa(i))
		sb.WriteString(`</Key></Object>`)
	}
	sb.WriteString(`</Delete>`)
	rec := f.do(http.MethodPost, "/s3/?delete", []byte(sb.String()), true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("超 1000 键应 400, got %d", rec.Code)
	}

	// 未签名 ⇒ 401（验签在业务之前）。
	rec = f.do(http.MethodPost, "/s3/?delete", []byte(`<Delete><Object><Key>a</Key></Object></Delete>`), false)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未签名应 401, got %d", rec.Code)
	}
}

// TestDeleteObjects_DirectoryPrefixIsNotObject 锁定 DeleteObjects 与单删一致的 S3 扁平键空间：
// 目录前缀键（有对象 dir/... 时路径 dir）不是对象 ⇒ 批量删除按幂等成功（<Deleted>，无 <Error>）
// 且绝不删除目录内容。旧 deleteOneS3Object 直接调 DeleteFile，目录键会落入 500/错误项。
func TestDeleteObjects_DirectoryPrefixIsNotObject(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("dir/inside.bin", []byte("keep-me"))
	req := `<Delete><Object><Key>dir</Key></Object><Object><Key>dir/missing</Key></Object></Delete>`
	rec := f.do(http.MethodPost, "/s3/?delete", []byte(req), true)
	if rec.Code != http.StatusOK {
		t.Fatalf("DeleteObjects 应 200, got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, "<Deleted><Key>dir</Key></Deleted>") {
		t.Fatalf("目录前缀键应按幂等成功返回 Deleted，body=%s", body)
	}
	if strings.Contains(body, "<Error>") {
		t.Fatalf("目录前缀/缺失键不得返回 Error，body=%s", body)
	}
	if got := f.readUserFile(t, "dir/inside.bin"); got != "keep-me" {
		t.Fatalf("DeleteObjects 目录前缀不得删除目录内容, got %q", got)
	}
}
