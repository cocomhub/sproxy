// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ftp

// ftp_parse_strict_test.go 锁定 FTP 协议解析的 **fail-closed**：
//
// 缺陷（2026-12-31 扫描发现）：两处 `strconv` 的**错误被丢弃**，解析失败变成 0：
//   - `parsePASV` 的 `p1`/`p2` ⇒ 端口立刻变成 `p1*256+p2`（如 0）—— 反向数据连接拨到
//     错误端口（或本机端口 0），不是报错；
//   - `Stat` 的 `SIZE` 回包 ⇒ `Size == 0` —— 一个「未知大小」被谎报成「空文件」，
//     同步/覆盖判定会据此跳过或误判。
// 协议字段解析错误必须报错，不能默认成 0。

import (
	"context"
	"strings"
	"testing"
)

// TestParsePASV_RejectsNonNumericPort：p1/p2 非数字 / 越界 ⇒ 必须报错。
func TestParsePASV_RejectsNonNumericPort(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		msg  string
	}{
		{"p1 非数字", "227 Entering Passive Mode (127,0,0,1,abc,10)"},
		{"p2 非数字", "227 Entering Passive Mode (127,0,0,1,4,xyz)"},
		{"p1 越界 256", "227 Entering Passive Mode (127,0,0,1,256,1)"},
		{"p2 越界 256", "227 Entering Passive Mode (127,0,0,1,4,256)"},
		{"p1 负数", "227 Entering Passive Mode (127,0,0,1,-1,10)"},
	}
	for _, c := range cases {
		if _, port, err := parsePASV(c.msg); err == nil {
			t.Fatalf("%s：应报错（不得默认成 0 造成连错端口），got port=%d", c.name, port)
		}
	}
	// 合法响应仍要正确解析（防止修过头）。
	host, port, err := parsePASV("227 Entering Passive Mode (127,0,0,1,4,2)")
	if err != nil || host != "127.0.0.1" || port != 4*256+2 {
		t.Fatalf("合法 PASV 解析错误: host=%q port=%d err=%v", host, port, err)
	}
}

// TestStat_SizeBodyNotNumeric_FailClosed：SIZE 213 回包体非数字 ⇒ 必须报错（不得 Size=0）。
func TestStat_SizeBodyNotNumeric_FailClosed(t *testing.T) {
	t.Parallel()
	fs := newTestFTPFSWithSizeOverride(t, func(string) (int, string) {
		return 213, "not-a-number"
	})
	e, serr := fs.Stat(context.Background(), "exists.txt")
	if serr == nil {
		t.Fatalf("SIZE 回包不可解析必须报错（否则未知大小被谎报成 0），got %+v", e)
	}
	if !strings.Contains(serr.Error(), "SIZE") && !strings.Contains(serr.Error(), "大小") {
		t.Fatalf("错误应能归因到 SIZE 解析，got %v", serr)
	}
}

// TestStat_SizeBodyNegative_FailClosed：负数大小同样不可信 ⇒ 报错。
func TestStat_SizeBodyNegative_FailClosed(t *testing.T) {
	t.Parallel()
	fs := newTestFTPFSWithSizeOverride(t, func(string) (int, string) {
		return 213, "-5"
	})
	if e, serr := fs.Stat(context.Background(), "exists.txt"); serr == nil {
		t.Fatalf("负 SIZE 必须报错，got %+v", e)
	}
}
