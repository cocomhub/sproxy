// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

// verify_reason_test.go 锁定「校验成功也必须给出判据」（2026-12-03）。
//
// 为什么：写后校验的判据日志直接取 `VerifyResult.Reason`；若成功时 Reason 为空，
// 线上无法区分「比了 md5」与「只比了 size（降级判据）」——而这正是用户要求
// 「校验是 baidupcs 的 md5 一致性」能否被证明的关键。

import (
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestVerifySmallObject_OKReasonNamesJudge 小对象 md5 一致时 Reason 必须点明「md5」。
func TestVerifySmallObject_OKReasonNamesJudge(t *testing.T) {
	t.Parallel()
	s := &Storage{}
	const md5hex = "d41d8cd98f00b204e9800998ecf8427e"
	res := s.verifySmallObject(t.Context(),
		syncpkg.VerifyItem{Key: "a.bin", MD5: md5hex, Size: 10},
		syncpkg.VerifyResult{}, &ObjectMeta{ETag: strings.ToUpper(md5hex), Size: 10})
	if res.State != syncpkg.VerifyOK {
		t.Fatalf("md5 一致应 OK：%+v", res)
	}
	if !strings.Contains(res.Reason, "md5") {
		t.Fatalf("Reason 必须点明 md5 判据（否则无法证明不是只比大小）：%q", res.Reason)
	}
}

// TestVerifySmallObject_SizeOnlyReasonSaysDegraded 无 md5 可比时 Reason 必须声明「降级」。
func TestVerifySmallObject_SizeOnlyReasonSaysDegraded(t *testing.T) {
	t.Parallel()
	s := &Storage{}
	res := s.verifySmallObject(t.Context(),
		syncpkg.VerifyItem{Key: "a.bin", Size: 10},
		syncpkg.VerifyResult{}, &ObjectMeta{Size: 10})
	if res.State != syncpkg.VerifyOK {
		t.Fatalf("size 近似应 OK：%+v", res)
	}
	if !strings.Contains(res.Reason, "size") || !strings.Contains(res.Reason, "降级") {
		t.Fatalf("无 md5 时必须显式声明「降级判据」：%q", res.Reason)
	}
}
