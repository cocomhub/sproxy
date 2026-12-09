// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

import "strings"

// 本文件收敛「卷声明 `extra` 映射的类型安全读取」——此前在 5 处各写一份
// （`pkg/server/volumes.go` 的 vcExtraBool/vcExtraStr、`pkg/server/backends`、
// `pkg/server/volumecache`、`cmd/sproxy/secret_register.go`），语义完全一致。
//
// 放在 `pkg/volume`：`Extra map[string]any` 是该类型自己的字段，读取语义与它同源；
// 三处消费方（装配根 / 子包 / 二进制）都能 import，不再各自复制。

// ExtraBool 读取 extra[key] 的布尔值（缺省 / 类型不符 ⇒ false）。
func ExtraBool(extra map[string]any, key string) bool {
	if extra == nil {
		return false
	}
	b, ok := extra[key].(bool)
	return ok && b
}

// ExtraStr 读取 extra[key] 的字符串值（缺省 / 类型不符 ⇒ 空串）。
func ExtraStr(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	s, _ := extra[key].(string)
	return s
}

// ExtraStrings 读取 extra[key] 的字符串切片（缺省 / 类型不符 ⇒ nil）。
//
// 同时接受 `[]string` 与 `[]any`（YAML/JSON 反序列化路径给出的是后者）。
func ExtraStrings(extra map[string]any, key string) []string {
	if extra == nil {
		return nil
	}
	switch v := extra[key].(type) {
	case []string:
		out := make([]string, 0, len(v))
		for _, s := range v {
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(v))
		for _, e := range v {
			if s, ok := e.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// RemoteAbs 把 FS 相对路径映射为远端绝对路径（`/` + root + rel）。
//
// FTP 与 SFTP 后端此前各写一份完全相同的实现（含「root 为空 ⇒ 相对根」与
// 「rel 为空 ⇒ 根自身」两条边界）；统一到此处避免边界行为漂移。
func RemoteAbs(root, rel string) string {
	rel = strings.TrimPrefix(rel, "/")
	if root == "" {
		return "/" + rel
	}
	if rel == "" {
		return "/" + root
	}
	return "/" + root + "/" + rel
}
