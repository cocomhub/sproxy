// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// list_objects_test.go 钉住 **ListObjectsV2** 的语义（2026-12-04 重写）：
//
// 旧实现只 `ReadDir("user")` 顶层 + `IsTruncated` 恒 false + 忽略 delimiter/max-keys/
// continuation-token ⇒ **子目录对象完全不可见**（`rclone lsf`/`aws s3 ls` 看到「桶几乎是空的」）。
//
// 判据：键空间扁平且递归；delimiter 聚合 CommonPrefixes；分页用 continuation-token 续页；
// 每页 `KeyCount` 与 `IsTruncated` 必须说真话。

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// TestListObjectsV2_RecursiveWithoutDelimiter 无 delimiter ⇒ 递归列出全部键（含子目录）。
func TestListObjectsV2_RecursiveWithoutDelimiter(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("root.txt", []byte("a"))
	f.writeUserFile("dir1/a.txt", []byte("bb"))
	f.writeUserFile("dir1/dir2/b.txt", []byte("ccc"))

	body := f.do(http.MethodGet, "/s3/?list-type=2", nil, true).Body.String()
	for _, want := range []string{"<Key>root.txt</Key>", "<Key>dir1/a.txt</Key>", "<Key>dir1/dir2/b.txt</Key>"} {
		if !strings.Contains(body, want) {
			t.Fatalf("递归列表缺 %q: %q", want, body)
		}
	}
	if !strings.Contains(body, "<KeyCount>3</KeyCount>") {
		t.Fatalf("KeyCount 应为 3: %q", body)
	}
}

// TestListObjectsV2_DelimiterPrefixes delimiter=/ ⇒ 子目录聚合成 CommonPrefixes。
func TestListObjectsV2_DelimiterPrefixes(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("top.txt", []byte("a"))
	f.writeUserFile("dir1/a.txt", []byte("b"))
	f.writeUserFile("dir1/nested/c.txt", []byte("d"))

	body := f.do(http.MethodGet, "/s3/?list-type=2&delimiter=/", nil, true).Body.String()
	if !strings.Contains(body, "<Key>top.txt</Key>") {
		t.Fatalf("顶层键应出现: %q", body)
	}
	if !strings.Contains(body, "<CommonPrefixes><Prefix>dir1/</Prefix></CommonPrefixes>") {
		t.Fatalf("dir1/ 应聚合为 CommonPrefixes: %q", body)
	}
	if strings.Contains(body, "<Key>dir1/a.txt</Key>") || strings.Contains(body, "<Key>dir1/nested/c.txt</Key>") {
		t.Fatalf("被聚合的键不得再逐个列出: %q", body)
	}
	if !strings.Contains(body, "<KeyCount>2</KeyCount>") {
		t.Fatalf("KeyCount = 1 键 + 1 前缀 = 2: %q", body)
	}

	// 进一层：prefix=dir1/ + delimiter=/ ⇒ 只剩 nested/ 前缀 + dir1/a.txt。
	body = f.do(http.MethodGet, "/s3/?list-type=2&prefix=dir1/&delimiter=/", nil, true).Body.String()
	if !strings.Contains(body, "<Key>dir1/a.txt</Key>") || !strings.Contains(body, "<Prefix>dir1/nested/</Prefix>") {
		t.Fatalf("prefix+delimiter 组合不符: %q", body)
	}
}

// TestListObjectsV2_Pagination 分页：max-keys 截断 + continuation-token 续页，最后一页不截断。
func TestListObjectsV2_Pagination(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	const total = 5
	for i := range total {
		f.writeUserFile(fmt.Sprintf("k%d.txt", i), []byte("x"))
	}

	// 第一页：max-keys=2 ⇒ IsTruncated=true + NextContinuationToken。
	body := f.do(http.MethodGet, "/s3/?list-type=2&max-keys=2", nil, true).Body.String()
	if !strings.Contains(body, "<IsTruncated>true</IsTruncated>") {
		t.Fatalf("有更多结果时 IsTruncated 必须 true: %q", body)
	}
	token := extractXMLTag(t, body, "NextContinuationToken")
	if token == "" {
		t.Fatalf("截断时必须给 NextContinuationToken: %q", body)
	}

	// 续页：从 token 之后继续，不得重复上一页的键。
	seen := map[string]bool{"k0.txt": true, "k1.txt": true}
	page := 0
	for token != "" {
		page++
		if page > total+1 {
			t.Fatalf("分页未收敛（疑似 token 不前进）: %q", token)
		}
		body = f.do(http.MethodGet, "/s3/?list-type=2&max-keys=2&continuation-token="+token, nil, true).Body.String()
		for k := range seen {
			if strings.Contains(body, "<Key>"+k+"</Key>") {
				t.Fatalf("续页重复了上一页的键 %q: %q", k, body)
			}
		}
		for i := range total {
			key := fmt.Sprintf("k%d.txt", i)
			if strings.Contains(body, "<Key>"+key+"</Key>") {
				seen[key] = true
			}
		}
		if strings.Contains(body, "<IsTruncated>true</IsTruncated>") {
			token = extractXMLTag(t, body, "NextContinuationToken")
		} else {
			token = ""
		}
	}
	if len(seen) != total {
		t.Fatalf("分页应覆盖全部 %d 个键, got %d (%v)", total, len(seen), seen)
	}
}

// TestListObjectsV2_PrefixFilter prefix 只返回匹配前缀的键（且不含其它键）。
func TestListObjectsV2_PrefixFilter(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("logs/a.log", []byte("1"))
	f.writeUserFile("logs/b.log", []byte("2"))
	f.writeUserFile("data/c.bin", []byte("3"))

	body := f.do(http.MethodGet, "/s3/?list-type=2&prefix=logs/", nil, true).Body.String()
	if !strings.Contains(body, "<Key>logs/a.log</Key>") || !strings.Contains(body, "<Key>logs/b.log</Key>") {
		t.Fatalf("prefix 过滤缺键: %q", body)
	}
	if strings.Contains(body, "data/c.bin") {
		t.Fatalf("prefix 过滤不得包含非匹配键: %q", body)
	}
	if !strings.Contains(body, "<Prefix>logs/</Prefix>") {
		t.Fatalf("响应应回显 Prefix: %q", body)
	}
}

// TestListObjectsV2_StartAfter start-after 与 S3 语义一致（严格大于该键）。
func TestListObjectsV2_StartAfter(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("a.txt", []byte("1"))
	f.writeUserFile("b.txt", []byte("2"))
	f.writeUserFile("c.txt", []byte("3"))

	body := f.do(http.MethodGet, "/s3/?list-type=2&start-after=b.txt", nil, true).Body.String()
	if strings.Contains(body, "<Key>b.txt</Key>") || strings.Contains(body, "<Key>a.txt</Key>") {
		t.Fatalf("start-after 应跳过 <= b.txt 的键: %q", body)
	}
	if !strings.Contains(body, "<Key>c.txt</Key>") {
		t.Fatalf("start-after 之后的键应返回: %q", body)
	}
}

// extractXMLTag 取第一个 `<tag>value</tag>` 的 value（测试断言用，够用即可）。
func extractXMLTag(t *testing.T, body, tag string) string {
	t.Helper()
	open, close := "<"+tag+">", "</"+tag+">"
	_, after, ok := strings.Cut(body, open)
	if !ok {
		return ""
	}
	rest := after
	before0, _, ok0 := strings.Cut(rest, close)
	if !ok0 {
		return ""
	}
	return before0
}

// TestListObjectsV2_EncodingTypeURL `encoding-type=url` 时必须 URL 编码键/前缀。
//
// 缺陷：忽略该参数会把键**原样**返回，而 aws-cli 等客户端默认带该参数并会做一次 URL 解码
// ⇒ 键里本来就有 `%20` 的对象会被解码成空格，**键被篡改**（后续 GET 404）。
func TestListObjectsV2_EncodingTypeURL(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("a%20b.txt", []byte("x"))
	f.writeUserFile("dir c/plain.txt", []byte("y"))

	body := f.do(http.MethodGet, "/s3/?list-type=2&encoding-type=url&delimiter=/", nil, true).Body.String()
	if !strings.Contains(body, "<EncodingType>url</EncodingType>") {
		t.Fatalf("应回显 EncodingType: %q", body)
	}
	// 键 `a%20b.txt` ⇒ 百分号本身编码成 %2520；前缀 `dir c/` ⇒ `dir%20c/`（S3 保留 `/`，空格用 %20）。
	if !strings.Contains(body, "<Key>a%2520b.txt</Key>") {
		t.Fatalf("键应按 URL 编码: %q", body)
	}
	if !strings.Contains(body, "<Prefix>dir%20c/</Prefix>") {
		t.Fatalf("公共前缀应按 URL 编码: %q", body)
	}
	// 不带该参数 ⇒ 原样返回（零回归）。
	body = f.do(http.MethodGet, "/s3/?list-type=2&delimiter=/", nil, true).Body.String()
	if !strings.Contains(body, "<Key>a%20b.txt</Key>") || strings.Contains(body, "EncodingType") {
		t.Fatalf("无 encoding-type 时应原样返回且不回显: %q", body)
	}
}

// TestListObjectsV1_MarkerPagination 锁定 ListObjects v1（无 list-type）的 marker 翻页：
// 旧实现忽略 marker 且不回 NextMarker（v1 客户端翻页恒拿到第一页/死循环）。
func TestListObjectsV1_MarkerPagination(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	for _, key := range []string{"a.txt", "dir/x.bin", "dir/y.bin", "z.txt"} {
		f.writeUserFile(key, []byte("v-"+key))
	}
	v1List := func(target string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		signRequest(req, nil, time.Now(), testS3SKHex())
		rec := httptest.NewRecorder()
		f.svc.s3ListObjectsV2(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("v1 GET %s = %d body=%q", target, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// 第 1 页：delimiter=/ + max-keys=2 ⇒ a.txt + 公共前缀 dir/，截断并给 NextMarker。
	body1 := v1List("/s3/?delimiter=/&max-keys=2")
	if !strings.Contains(body1, "<Key>a.txt</Key>") || !strings.Contains(body1, "<Prefix>dir/</Prefix>") {
		t.Fatalf("第 1 页应含 a.txt 与前缀 dir/: %q", body1)
	}
	if strings.Contains(body1, "<Key>z.txt</Key>") {
		t.Fatalf("第 1 页不应含 z.txt: %q", body1)
	}
	if !strings.Contains(body1, "<IsTruncated>true</IsTruncated>") {
		t.Fatalf("第 1 页应截断: %q", body1)
	}
	next := extractXMLTag(t, body1, "NextMarker")
	if next != "dir/" {
		t.Fatalf("v1 NextMarker=%q want dir/ body=%q", next, body1)
	}
	if !strings.Contains(body1, "<Marker></Marker>") {
		t.Fatalf("v1 应回空 Marker 字段: %q", body1)
	}
	if strings.Contains(body1, "<ContinuationToken>") || strings.Contains(body1, "<NextContinuationToken>") {
		t.Fatalf("v1 不应混入 v2 continuation token 字段: %q", body1)
	}

	// 第 2 页：marker=dir/ ⇒ 只剩 z.txt 且不再截断。
	body2 := v1List("/s3/?delimiter=/&max-keys=2&marker=dir/")
	if !strings.Contains(body2, "<Key>z.txt</Key>") ||
		strings.Contains(body2, "<Key>a.txt</Key>") || strings.Contains(body2, "<Prefix>dir/</Prefix>") {
		t.Fatalf("marker 续页应只含 z.txt: %q", body2)
	}
	if !strings.Contains(body2, "<Marker>dir/</Marker>") {
		t.Fatalf("v1 续页应回显 Marker=dir/: %q", body2)
	}
	if !strings.Contains(body2, "<IsTruncated>false</IsTruncated>") {
		t.Fatalf("第 2 页不应截断: %q", body2)
	}
}

// TestListObjectsV1_EncodingTypeURLMarker 锁定 v1 + `encoding-type=url` 时
// `<Marker>` / `<NextMarker>` 必须与 Key/Prefix 一样 URL 编码（S3 口径）：
// boto3/aws-cli v1 paginator 会 `unquote` NextMarker 再回传；若服务器返回原始键
// （含字面 `%20`），客户端解码一次后变成空格 ⇒ marker 错位、翻页重复/漏项。
func TestListObjectsV1_EncodingTypeURLMarker(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	f.writeUserFile("a%20b.txt", []byte("1"))
	f.writeUserFile("b%20c.txt", []byte("2"))
	v1List := func(target string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, target, nil)
		signRequest(req, nil, time.Now(), testS3SKHex())
		rec := httptest.NewRecorder()
		f.svc.s3ListObjectsV2(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("v1 GET %s = %d body=%q", target, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// 第 1 页（max-keys=1）：Key 编码为 a%2520b.txt；NextMarker 必须同口径编码。
	body1 := v1List("/s3/?max-keys=1&encoding-type=url")
	if !strings.Contains(body1, "<Key>a%2520b.txt</Key>") {
		t.Fatalf("第 1 页 Key 应 URL 编码: %q", body1)
	}
	if next := extractXMLTag(t, body1, "NextMarker"); next != "a%2520b.txt" {
		t.Fatalf("NextMarker 应 URL 编码 = a%%2520b.txt，得 %q（原始键会让客户端解码错位）: %q", next, body1)
	}

	// 第 2 页：marker 原始值 a%20b.txt（query 中编码为 a%2520b.txt）；回显 Marker 也须编码。
	body2 := v1List("/s3/?max-keys=1&encoding-type=url&marker=a%2520b.txt")
	if !strings.Contains(body2, "<Key>b%2520c.txt</Key>") || strings.Contains(body2, "<Key>a%2520b.txt</Key>") {
		t.Fatalf("marker 续页应只含 b%%20c.txt: %q", body2)
	}
	if echo := extractXMLTag(t, body2, "Marker"); echo != "a%2520b.txt" {
		t.Fatalf("Marker 回显应 URL 编码 = a%%2520b.txt，得 %q: %q", echo, body2)
	}
}
