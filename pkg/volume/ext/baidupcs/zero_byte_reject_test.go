// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

import (
	"errors"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestStageUploadFromPath_RejectsZeroByte 锁定 **0 字节前置拒绝**（真机 2026-12-11）：
// 百度上传 0 字节对象后不创建/不可见 ⇒ 复核阶段等可见性超时 → 重传 3 次 → 500「保存文件失败」。
// 现在在准备阶段就按「卷能力边界」上报（上层映射 400），与 secretdata 一致。
func TestStageUploadFromPath_RejectsZeroByte(t *testing.T) {
	t.Parallel()
	s := newReconcileTestStorage(t)
	_, err := s.stageUploadFromPath(t.Context(), "x", "k", 0, nil)
	if err == nil {
		t.Fatal("0 字节应被拒绝")
	}
	if !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("应为能力边界错误（ErrUnsupported），实际：%v", err)
	}
}
