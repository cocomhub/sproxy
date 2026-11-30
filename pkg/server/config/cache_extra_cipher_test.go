// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import "testing"

// TestCacheExtra_CipherPrefixes 锁定显式密文前缀的解析与**结构化校验**（fail-closed）。
func TestCacheExtra_CipherPrefixes(t *testing.T) {
	t.Parallel()
	ok := VolumeConfig{Name: "mydisk", Extra: map[string]any{"cache": map[string]any{
		"pool":            "p1",
		"cipher_prefixes": []any{"s", "s/sub/"},
	}}}
	ex, declared, err := ok.CacheExtra()
	if err != nil || !declared {
		t.Fatalf("合法配置应解析成功: declared=%v err=%v", declared, err)
	}
	if len(ex.CipherPrefixes) != 2 || ex.CipherPrefixes[0] != "s" || ex.CipherPrefixes[1] != "s/sub" {
		t.Fatalf("前缀解析/归一不符: %v", ex.CipherPrefixes)
	}

	bad := map[string]any{
		"空串":      []any{""},
		"仅斜杠":     []any{"//"},
		"上级目录":    []any{"s/../x"},
		"当前目录":    []any{"s/./x"},
		"预留命名空间":  []any{".sproxy-parts/s"},
		"sidecar": []any{"s/x.meta"},
		"元素非字符串":  []any{1},
		"类型不是列表":  "s",
	}
	for name, val := range bad {
		vc := VolumeConfig{Name: "mydisk", Extra: map[string]any{"cache": map[string]any{
			"pool": "p1", "cipher_prefixes": val,
		}}}
		if _, _, cerr := vc.CacheExtra(); cerr == nil {
			t.Fatalf("%s：应报错（fail-closed）", name)
		}
	}
	// 未声明 ⇒ nil（零值语义）
	none := VolumeConfig{Name: "v", Extra: map[string]any{"cache": map[string]any{"pool": "p1"}}}
	if ex2, _, err2 := none.CacheExtra(); err2 != nil || ex2.CipherPrefixes != nil {
		t.Fatalf("未声明应为 nil: %v err=%v", ex2.CipherPrefixes, err2)
	}
}
