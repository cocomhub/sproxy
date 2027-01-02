// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestRedactVolumeExtra_CamelCaseCredentials 驼峰写法（无分隔符）同样必须脱敏：
// 列表/详情回显不得因键名风格绕过凭据剔除。
func TestRedactVolumeExtra_CamelCaseCredentials(t *testing.T) {
	t.Parallel()
	for _, k := range []string{
		"privateKey", "PRIVATEKEY", "accessKey", "accessKeyId",
		"clientSecret", "apiKey", "sessionToken", "dbPassword",
	} {
		if !isSensitiveVolumeKey(k) {
			t.Fatalf("驼峰凭据键 %q 必须判为敏感（不得原样回显）", k)
		}
	}
	const secretValue = "CAMEL-PRIVATE-KEY-SECRET-001"
	in := map[string]any{
		"privateKey": secretValue,
		"nested":     map[string]any{"accessKey": secretValue},
		"root":       "/data",
	}
	b, err := json.Marshal(redactVolumeExtra(in))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(b), secretValue) {
		t.Fatalf("序列化结果不得包含凭据值，got %s", b)
	}
	if !strings.Contains(string(b), "/data") {
		t.Fatalf("配置键 root 必须保留，got %s", b)
	}
}
