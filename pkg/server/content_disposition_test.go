// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// content_disposition_test.go 钉住 Content-Disposition 的**协议正确性**（2026-12-04 实测）。
//
// 缺陷：非 ASCII 文件名同时传 `filename` 与 `filename*` 时，`mime.FormatMediaType` 会把
// 不可编码的 `filename` **改名成第二个 `filename*`** ⇒ 重复参数：
//
//	attachment; filename*=utf-8''%E4%B8%AD%E6%96%87.txt; filename*=UTF-8''%E4%B8%AD%E6%96%87.txt
//
// RFC 6266 只允许一个 `filename*`；各客户端「取首 / 取尾 / 整头拒绝」不一 ⇒ 中文/日文文件名的
// 下载名不可预测（本仓文件名以中/日文为主，影响面很大）。

import (
	"mime"
	"strings"
	"testing"
)

// countDispositionParam 统计头里指定参数名出现的次数（大小写不敏感）。
func countDispositionParam(header, param string) int {
	n := 0
	for _, part := range strings.Split(header, ";") {
		kv := strings.TrimSpace(part)
		if kv == "" {
			continue
		}
		key, _, ok := strings.Cut(kv, "=")
		if ok && strings.EqualFold(strings.TrimSpace(key), param) {
			n++
		}
	}
	return n
}

// TestFormatContentDisposition 非 ASCII 只发一个 filename*；ASCII 同时给传统参数。
func TestFormatContentDisposition(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		wantLegacy  bool
		wantEncoded string
	}{
		{"plain.txt", true, "plain.txt"},
		{"a b.txt", true, "a%20b.txt"},
		{"中文.txt", false, "%E4%B8%AD%E6%96%87.txt"},
		{"日本語 name.bin", false, "%E6%97%A5%E6%9C%AC%E8%AA%9E%20name.bin"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := formatContentDisposition(c.name)
			if got := countDispositionParam(h, "filename*"); got != 1 {
				t.Fatalf("filename* 出现 %d 次（必须恰好 1 次）: %q", got, h)
			}
			legacy := countDispositionParam(h, "filename")
			if c.wantLegacy && legacy != 1 {
				t.Fatalf("ASCII 名应带一个传统 filename, got %d: %q", legacy, h)
			}
			if !c.wantLegacy && legacy != 0 {
				t.Fatalf("非 ASCII 名不得带传统 filename（会与 filename* 重复）, got %d: %q", legacy, h)
			}
			if !strings.Contains(h, c.wantEncoded) {
				t.Fatalf("编码值缺失 %q: %q", c.wantEncoded, h)
			}
			// 必须能被标准库解析回单个 filename*（协议自洽）。
			mt, params, err := mimeParseMediaType(h)
			if err != nil {
				t.Fatalf("自产生成头无法解析: %v (%q)", err, h)
			}
			if mt != "attachment" {
				t.Fatalf("mediatype = %q, want attachment", mt)
			}
			// `mime.ParseMediaType` 会把 `filename*`（RFC 2231 编码）**折叠回 `filename`**
			// ⇒ 判据是「解码后等于原名」，这才是客户端实际拿到的文件名。
			if got := params["filename"]; got != c.name {
				t.Fatalf("解析后文件名 = %q, want %q（全部参数: %v）", got, c.name, params)
			}
			// 头值必须能被 http 写出（不得含裸控制字符）。
			if strings.ContainsAny(h, "\r\n") {
				t.Fatalf("头值不得含换行: %q", h)
			}
		})
	}

	// 空文件名 ⇒ 纯 attachment（无参数）。
	if got := formatContentDisposition(""); got != "attachment" {
		t.Fatalf("空文件名 => %q, want attachment", got)
	}
}

// mimeParseMediaType 复用标准库解析（保证「自产头可被标准库读回」）。
func mimeParseMediaType(v string) (string, map[string]string, error) {
	return mime.ParseMediaType(v)
}
