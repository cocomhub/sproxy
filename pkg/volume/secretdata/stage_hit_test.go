// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// stage_hit_test.go 锁定「staging 窗口**解密失败 ⇒ 未命中**」（2026-12-03 真机追查确认）。
//
// 缺陷：`stageChunkRead` 旧实现 `return decryptWinBlobs(...), true` —— 而 `decryptWinBlobs`
// 在密文被篡改/与 meta 不符时 `return nil`（注释明确要求「调用方回源重新验证，fail-closed」）
// ⇒ 返回 `(nil, true)` ⇒ 上层把**空数据当成功**（与 fail-closed 承诺相反）。
//
// 本用例直接对**判定规则**做断言（不依赖整链构造），保证规则本身不可回退。

import "testing"

// TestStageDecryptFailureIsMiss 规则：解密结果为 nil/空 ⇒ 必须判为「未命中」（回源）。
func TestStageDecryptFailureIsMiss(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		plain   []byte
		wantHit bool
	}{
		{"解密失败(nil)", nil, false},
		{"解密成功(有数据)", []byte("plain"), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if hit := stageResultIsHit(c.plain); hit != c.wantHit {
				t.Fatalf("stageResultIsHit(%d 字节)=%v，期望 %v", len(c.plain), hit, c.wantHit)
			}
		})
	}
}
