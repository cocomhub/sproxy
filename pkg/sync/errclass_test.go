// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"
)

// TestClassifyError 钉住失败分类（决定「整批失败是否可重试」的**唯一判据**）。
//
// 背景（2026-12-03）：分类此前靠 `strings.Contains(errText, "connection refused")` 之类文本特征，
// 文案一改就静默失灵。现在在「还有 error」时算好存进 FileResult.ErrClass。
func TestClassifyError(t *testing.T) {
	t.Parallel()
	dialErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"context 超时", context.DeadlineExceeded, ErrClassNetwork},
		{"context 取消（重试无用）", context.Canceled, ErrClassFatal},
		{"net.OpError", dialErr, ErrClassNetwork},
		{"包装后的 net.OpError", fmt.Errorf("写入目标失败: %w", dialErr), ErrClassNetwork},
		{"DNS", &net.DNSError{Err: "no such host"}, ErrClassNetwork},
		{"ECONNREFUSED", fmt.Errorf("包装: %w", syscall.ECONNREFUSED), ErrClassNetwork},
		{"EPIPE", syscall.EPIPE, ErrClassNetwork},
		{"文件不存在", os.ErrNotExist, ErrClassFatal},
		{"权限", os.ErrPermission, ErrClassFatal},
		{"普通错误", errors.New("checksum mismatch"), ErrClassFatal},
	}
	for _, c := range cases {
		if got := ClassifyError(c.err); got != c.want {
			t.Fatalf("%s: ClassifyError = %q，want %q（err=%v）", c.name, got, c.want, c.err)
		}
	}
}

// TestFailResult_CarriesClass 钉住「失败结果自带分类」。
func TestFailResult_CarriesClass(t *testing.T) {
	t.Parallel()
	netErr := &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	r := failResult("a.txt", "写入目标失败", netErr)
	if r.Action != ActionError || r.ErrClass != ErrClassNetwork {
		t.Fatalf("网络失败应标 network，got action=%v class=%q", r.Action, r.ErrClass)
	}
	if r.Error != "写入目标失败: "+netErr.Error() {
		t.Fatalf("文案应保留原格式，got %q", r.Error)
	}
	if got := failResult("a.txt", "拒绝用文件覆盖同名目录", nil); got.ErrClass != ErrClassFatal || got.Error != "拒绝用文件覆盖同名目录" {
		t.Fatalf("无 error 的失败应是 fatal 且文案不带后缀，got %+v", got)
	}
}
