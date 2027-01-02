// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestS3WriteEndpoints_RejectMissingAuthBeforeReadingBody 锁定未认证请求必须在读请求体
// 之前拒绝：否则匿名客户端可用大 body / 慢流在鉴权前消耗内存与连接（s3ReadBody 上限仍有
// 64MiB/配置上限），且错误响应会从 401 变成「读取请求体失败」400。
func TestS3WriteEndpoints_RejectMissingAuthBeforeReadingBody(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		method string
		target string
	}{
		{name: "put object", method: http.MethodPut, target: "/s3/EXAMPLE-body.bin"},
		{name: "upload part", method: http.MethodPut, target: "/s3/EXAMPLE-body.bin?partNumber=1&uploadId=sess"},
		{name: "complete multipart", method: http.MethodPost, target: "/s3/EXAMPLE-body.bin?uploadId=sess"},
		{name: "delete objects", method: http.MethodPost, target: "/s3?delete"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := httptest.NewRequest(tc.method, tc.target, errReader{})
			rec := httptest.NewRecorder()
			(&Service{}).Handler(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("未认证 %s %s 应 401（不得先读 body），得到 %d body=%s", tc.method, tc.target, rec.Code, rec.Body.String())
			}
		})
	}
}
