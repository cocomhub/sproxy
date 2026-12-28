// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// redact_extra_test.go 覆盖卷 Extra 的**凭据脱敏**（`redactVolumeExtra` /
// `isSensitiveVolumeKey` 此前 0%）。
//
// 这是防御纵深：即使 store 未启用加密（旧装配 / masterKey 为 nil），列表与详情接口也
// **不得**把凭据回传给客户端。判据是「键名形态」而非固定清单：
//   - 精确命中：bduss / stoken / ptoken / cookies / access_key_secret / secret_key /
//     access_key / client_secret / password / token；
//   - 子串命中：含 secret / password / bduss / stoken / access_key 的任意键（覆盖后端
//     自定义字段，如 `my_access_key`、`baidu_bduss_v2`）；
//   - 大小写不敏感（`BDUSS` / `Access-Key` 同样必须剔除）；
//   - **配置键必须保留**（root / local_root / binary_path / capacity…）：过度脱敏会让
//     建卷表单回填不出参数，用户以为配置丢了。

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestRedactVolumeExtra_RemovesCredentials：凭据类键全部剔除，配置键全部保留。
func TestRedactVolumeExtra_RemovesCredentials(t *testing.T) {
	t.Parallel()
	in := map[string]any{
		"bduss":             "should-be-removed",
		"stoken":            "x",
		"cookies":           "y",
		"access_key_secret": "z",
		"client_secret":     "w",
		"password":          "p",
		"token":             "t",
		"own_secret_field":  "s",                           // 子串命中
		"my_access_key":     "k",                           // 子串命中
		"baidu_bduss_v2":    "b",                           // 子串命中
		"root":              "/data",                       // 配置键：保留
		"local_root":        "/local",                      // 配置键：保留
		"binary_path":       "/usr/bin/x",                  // 配置键：保留
		"capacity":          int64(1024),                   // 配置键：保留
		"erasure":           true,                          // 配置键：保留
		"secret_url":        "secrets://default-secrets/k", // 引用地址：保留（非密钥值）
	}
	out := redactVolumeExtra(in)

	for _, k := range []string{"bduss", "stoken", "cookies", "access_key_secret",
		"client_secret", "password", "token", "own_secret_field", "my_access_key", "baidu_bduss_v2"} {
		if _, leaked := out[k]; leaked {
			t.Fatalf("凭据键 %q 必须被剔除（回显即泄露）", k)
		}
	}
	for _, k := range []string{"root", "local_root", "binary_path", "capacity", "erasure", "secret_url"} {
		if _, kept := out[k]; !kept {
			t.Fatalf("配置键 %q 必须保留（否则表单回填不出参数）", k)
		}
	}
	// 原 map 不得被就地修改（调用方可能还要用它做别的判断）。
	if _, still := in["bduss"]; !still {
		t.Fatal("脱敏不得就地修改入参 map")
	}
}

// TestRedactVolumeExtra_EmptyPassThrough：空 / nil ⇒ 原样返回（不额外分配）。
func TestRedactVolumeExtra_EmptyPassThrough(t *testing.T) {
	t.Parallel()
	if got := redactVolumeExtra(nil); got != nil {
		t.Fatalf("nil 应原样返回 nil，got %v", got)
	}
	empty := map[string]any{}
	if got := redactVolumeExtra(empty); len(got) != 0 {
		t.Fatalf("空 map 应原样返回，got %v", got)
	}
}

// TestIsSensitiveVolumeKey_CaseInsensitive：大小写 / 分隔符变体都必须判为敏感。
func TestIsSensitiveVolumeKey_CaseInsensitive(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"BDUSS", "Access-Key", "ACCESS_KEY_SECRET", "Client-Secret",
		"PassWord", "TOKEN", "xSTOKENx", "baidu.bduss", "access key"} {
		if !isSensitiveVolumeKey(k) {
			t.Fatalf("%q 必须判为敏感（大小写/分隔符不得绕过）", k)
		}
	}
	for _, k := range []string{"root", "local_root", "binary_path", "capacity", "erasure",
		"upload_core", "chunk_size", "secret_url"} {
		if isSensitiveVolumeKey(k) {
			t.Fatalf("%q 是配置键，不得判为敏感（否则表单回填不出参数）", k)
		}
	}
}

// TestRedactVolumeExtra_JSONNeverCarriesSecret：整条回包序列化后**不得出现**凭据值。
//
// 这是最终判据：即使有人新增了敏感键但忘了加清单，只要键名含 secret/password/access_key
// 也会被剔除；该用例守住「序列化后看不到凭据值」这一可观测事实。
func TestRedactVolumeExtra_JSONNeverCarriesSecret(t *testing.T) {
	t.Parallel()
	const secretValue = "SUPER-SECRET-VALUE-001"
	in := map[string]any{
		"bduss":            secretValue,
		"nested_secret":    secretValue,
		"client_password":  secretValue,
		"third_access_key": secretValue,
		"root":             "/data",
	}
	b, err := json.Marshal(redactVolumeExtra(in))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(b), secretValue) {
		t.Fatalf("序列化结果不得包含凭据值，got %s", b)
	}
	if !strings.Contains(string(b), "/data") {
		t.Fatalf("配置值必须仍在回包里，got %s", b)
	}
}

// TestIsSensitiveVolumeKey_SecretUrlStillRejectsSecretValues：允许 secret_url 引用地址，
// 但任何承载密钥值的键（secret_key / secret_url_password 等）仍必须脱敏。
func TestIsSensitiveVolumeKey_SecretUrlStillRejectsSecretValues(t *testing.T) {
	t.Parallel()
	if isSensitiveVolumeKey("secret_url") {
		t.Fatal("secret_url 是引用地址，应允许回显")
	}
	for _, k := range []string{"secret_url_password", "secret_key", "my_secret_url"} {
		if !isSensitiveVolumeKey(k) {
			t.Fatalf("%q 仍含密钥语义，必须脱敏", k)
		}
	}
}

// TestIsSensitiveVolumeKey_TokenAndKeyVariants 锁定「token/api_key/private_key/passwd 形态的
// 键名变体」也必须脱敏：精确清单只认单词 token/api_key，refresh_token / x_auth_token / api-key
// 等实际凭据键名此前不在子串判据内 ⇒ 列表接口会原样回显凭据值。
func TestIsSensitiveVolumeKey_TokenAndKeyVariants(t *testing.T) {
	t.Parallel()
	for _, k := range []string{
		"refresh_token", "auth_token", "x_auth_token", "session-token",
		"api_key", "API-KEY", "apikey", "private_key", "ssh_private_key",
		"passwd", "db_passwd", "credential", "user_credentials", "authorization",
	} {
		if !isSensitiveVolumeKey(k) {
			t.Fatalf("凭据形态键 %q 必须判为敏感（不得原样回显）", k)
		}
	}
	for _, k := range []string{"root", "local_root", "binary_path", "capacity", "erasure",
		"upload_core", "chunk_size", "secret_url", "username", "url"} {
		if isSensitiveVolumeKey(k) {
			t.Fatalf("配置键 %q 不得判为敏感（否则表单回填不出参数）", k)
		}
	}
}

// TestRedactVolumeExtra_RecursiveNestedMaps 嵌套配置对象/数组中的凭据键同样必须剔除
// （JSON extra 可含任意嵌套 map/slice；只过滤顶层 key 会把内层 password/token 回显给浏览器）。
func TestRedactVolumeExtra_RecursiveNestedMaps(t *testing.T) {
	t.Parallel()
	in := map[string]any{
		"root": "/data",
		"client": map[string]any{
			"username": "alice",
			"password": "NESTED-PASSWORD-001",
			"tokens":   []any{"TOKEN-001", map[string]any{"secret_key": "NESTED-SECRET-002", "name": "k"}},
		},
		"headers": []any{
			map[string]any{"Authorization": "Bearer SECRET-003", "X-Trace": "ok"},
		},
	}
	out := redactVolumeExtra(in)
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	for _, leak := range []string{"NESTED-PASSWORD-001", "NESTED-SECRET-002", "SECRET-003"} {
		if strings.Contains(string(b), leak) {
			t.Fatalf("嵌套凭据值 %q 不得回显: %s", leak, b)
		}
	}
	if !strings.Contains(string(b), "/data") || !strings.Contains(string(b), "alice") || !strings.Contains(string(b), "ok") {
		t.Fatalf("非敏感配置必须保留: %s", b)
	}
	// 原 map 不得被就地修改。
	client := in["client"].(map[string]any)
	if client["password"] != "NESTED-PASSWORD-001" {
		t.Fatal("不得就地修改入参嵌套 map")
	}
}
