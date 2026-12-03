// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

// deferverify_hint_test.go 钉住「`PutHints.DeferVerify` 真正生效」（2026-12 收敛）。
//
// 背景：该字段自 2026-11-04 引入，但**从未被读取**——只有「暂存路径 + `PutDeferred`」
// 双断言组合才跳过即时复核，内存直传即使设了也照旧复核。百度新目录树的远端可见性延迟
// 5–10 分钟 ⇒ 即时 ETag 复核必然 `远端 ETag=` 空 ⇒ 重试 3 次 ⇒ 上层 500
// （实测：`更新 meta 上传失败: … 上传后内容复核不匹配超过 3 次（远端 ETag=）`）。
//
// 契约：设置该 hint 的调用方**必须**随后用 `VerifyMany` 统一校验（见 PutHints 注释）。

import (
	"context"
	"testing"
)

// TestPutCheckAfterUpload_DeferVerifyShortCircuits 要求 `deferVerify` 时**不触碰后端**：
// 本用例的 Storage 没有 adapter —— 一旦走到 Stat/列举就会 panic，从而证明"确实没复核"。
func TestPutCheckAfterUpload_DeferVerifyShortCircuits(t *testing.T) {
	t.Parallel()
	s := &Storage{}
	st := &stagedUpload{md5: "deadbeef", size: 42, deferVerify: true}

	meta, done, err := s.putCheckAfterUpload(context.Background(), "some/key", st, 1)
	if err != nil {
		t.Fatalf("延迟校验不应报错: %v", err)
	}
	if !done || meta == nil {
		t.Fatalf("延迟校验应按已上传返回 (done=true, meta!=nil), got done=%v meta=%v", done, meta)
	}
	if meta.Size != 42 || meta.ETag != "deadbeef" {
		t.Fatalf("应回填本地 md5/size, got %+v", meta)
	}
}

// TestStageUploadFromHints_PropagatesDeferVerify 要求 hint 透传到 stagedUpload
// （否则复核点拿不到标记，等于没接线）。
func TestStageUploadFromHints_PropagatesDeferVerify(t *testing.T) {
	t.Parallel()
	s := &Storage{}
	st, err := s.stageUploadFromHints("x", &PutHints{
		Md5: "abc", Size: 1, SliceMD5: "s", BlockMD5s: []string{"b"}, DeferVerify: true,
	})
	if err != nil {
		t.Fatalf("stageUploadFromHints: %v", err)
	}
	if !st.deferVerify {
		t.Fatal("PutHints.DeferVerify 必须透传到 stagedUpload.deferVerify")
	}
}

// TestStageUploadFromHints_DefaultKeepsVerification 反证：未设 hint ⇒ 仍走即时复核
// （数据 blob 的内容一致性红线不得被放宽）。
func TestStageUploadFromHints_DefaultKeepsVerification(t *testing.T) {
	t.Parallel()
	s := &Storage{}
	st, err := s.stageUploadFromHints("x", &PutHints{
		Md5: "abc", Size: 1, SliceMD5: "s", BlockMD5s: []string{"b"},
	})
	if err != nil {
		t.Fatalf("stageUploadFromHints: %v", err)
	}
	if st.deferVerify {
		t.Fatal("未设 DeferVerify 时必须保持即时复核")
	}
}
