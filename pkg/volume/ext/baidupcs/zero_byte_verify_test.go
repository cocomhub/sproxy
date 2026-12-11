// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

import (
	"strings"
	"testing"
)

// TestVerifyAfterUpload_ZeroByte 锁定**0 字节文件上传后的复核**：
// 百度对空对象不返回 ETag、也无 block_list，且「size 容差」分支因 `st.size > 0` 不成立而被跳过
// ⇒ 此前判定不一致 → 重传 3 次 → 500「保存文件失败」（真机 2026-12-11）。
//
// 空文件的内容唯一确定：远端大小为 0 即等价内容一致；远端非 0 才是真不一致。
func TestVerifyAfterUpload_ZeroByte(t *testing.T) {
	t.Parallel()
	s := newReconcileTestStorage(t)
	st := &stagedUpload{md5: "d41d8cd98f00b204e9800998ecf8427e", size: 0}
	// 远端 size=0（正常）：判定通过。
	if _, done, err := s.verifyAfterUpload(t.Context(), "k", st.md5, &ObjectMeta{Size: 0}, st, 1); err != nil || !done {
		t.Fatalf("空文件远端 size=0 应判定通过：done=%v err=%v", done, err)
	}
	// 远端 size 非 0：内容不一致，必须重传（不得放行）。
	if _, done, err := s.verifyAfterUpload(t.Context(), "k", st.md5, &ObjectMeta{Size: 128}, st, 1); err != nil || done {
		t.Fatalf("空文件远端 size 非 0 应判定不一致：done=%v err=%v", done, err)
	}
	// 非空文件行为不变（ETag 为空 + size 超容差 ⇒ 重传）。
	st2 := &stagedUpload{md5: strings.Repeat("a", 32), size: 1 << 20}
	if _, done, _ := s.verifyAfterUpload(t.Context(), "k", st2.md5, &ObjectMeta{Size: 2 << 20}, st2, 1); done {
		t.Fatal("非空文件 size 超容差应判不一致")
	}
}
