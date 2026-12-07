// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import (
	"context"
	"errors"
	"net/http"

	"github.com/cocomhub/sproxy/internal/httpx"
)

// resume.go 收敛「恢复」类端点（任务 / 组）的 HTTP 骨架（唯一实现）。
//
// 为什么收敛（2026-12-05）：`ResumeTask` 与 `ResumeGroup` 的骨架逐字相同——
// 解析请求体 → **读尽并校验 body**（SproxySig EOF 哈希）→ 调域方法 → 按**哨兵**把
// 「不存在」映射成 404（不按文案）→ 回 `{"status":"resumed"}`。差别只有域方法与哨兵。
//
// 抽出来之后，两条入口共享同一份「错误分类」：分叉的后果是同一个 `force` 语义在两个
// 端点上返回不同状态码，且改一处忘另一处时测试只覆盖到其中一个。

// resumeCall 是「恢复」的域操作（force 透传用户意图）。
type resumeCall func(ctx context.Context, force bool) error

// handleResume 执行「恢复」端点的完整 HTTP 骨架。
//
// 参数语义：
//   - notFound：该域「对象不存在」的哨兵（任务用 cloud.ErrTaskNotFound，组用
//     cloud.ErrGroupNotFound）；命中 ⇒ 404，其余错误 ⇒ 400。
//   - call：真正执行恢复的域方法（已绑定 id/owner）。
func (s *Service) handleResume(w http.ResponseWriter, r *http.Request, notFound error, call resumeCall) {
	_, req := parseResumeRequest(w, r) // 解析失败使用默认 force=false
	if err := httpx.DrainAndVerifyBody(r); err != nil {
		s.writeJSON(w, uploadResponse{Success: false, Message: msgBadRequest}, http.StatusBadRequest)
		return
	}
	if err := call(r.Context(), req.Force); err != nil {
		status := http.StatusBadRequest
		// **按哨兵判定，不按文案**（文案一改（如本地化）就会静默退化成 400）。
		if errors.Is(err, notFound) {
			status = http.StatusNotFound
		}
		s.writeJSON(w, map[string]string{"error": err.Error()}, status)
		return
	}
	s.writeJSON(w, map[string]string{"status": "resumed"}, http.StatusOK)
}
