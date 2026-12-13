// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

import (
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
	volenclosure "github.com/cocomhub/sproxy/pkg/volume/enclosure"
)

// --- 补充覆盖 ---

// TestTranslateNestedDecl_NonWrapperPassthrough 锁定非封装类型原样返回（幂等）。
//
// 判据：`local` 与任何非封装处理层类型都**不进嵌套语义** —— 它们没有
// source 概念，翻译会让它们变成不存在的形态。
func TestTranslateNestedDecl_NonWrapperPassthrough(t *testing.T) {
	t.Parallel()
	extra := map[string]any{"target": "mydisk/s"}
	for _, typ := range []string{"", volume.TypeLocal, "webdav", "no-such-wrapper"} {
		gotTyp, gotExtra, ok := TranslateNestedDecl(typ, extra, 0)
		if ok {
			t.Errorf("%q 不应进嵌套语义", typ)
		}
		if gotTyp != typ {
			t.Errorf("%q 类型被改成 %q", typ, gotTyp)
		}
		if gotExtra["target"] != "mydisk/s" {
			t.Errorf("%q 的 extra 被改动: %v", typ, gotExtra)
		}
	}
}

// TestTranslateNestedDecl_WrapperProducesSource 锁定封装类型 + 合法 target ⇒ 产出 source。
//
// 判据：
//   - 产出 `extra.source`（装配词汇），**保留原 target**（用户面回显/审计/本地性判定用）；
//   - **不写 `extra.wrapper`**（2026-10-15 用户裁定：wrapper 恒等于卷类型，冗余键会造双事实源）；
//   - 卷级 capacity ⇒ `extra.max_bytes`（自身上限）。
func TestTranslateNestedDecl_WrapperProducesSource(t *testing.T) {
	t.Parallel()
	// 用**本包已注册的翻译测试 wrapper**（`nested_test.go` 的同名幂等注册器）。
	//
	// 此前这里是「找不到已注册 wrapper 就 t.Skip」：而生产 wrapper 由 `cmd/sproxy` 装配
	// 注册，本包测试**永远**找不到 ⇒ 该用例恒跳过 = 从未执行过。改用测试注册器后，
	// 「wrapper 声明 ⇒ 翻译出 source 且 Type 不变」这条契约才真正被守住。
	const wrapperTyp = "translate-decl-wrap"
	registerTranslateWrapper(wrapperTyp)
	extra := map[string]any{"target": "mydisk/s", volenclosure.WrapperKey: "stale"}
	gotTyp, gotExtra, ok := TranslateNestedDecl(wrapperTyp, extra, 4096)
	if !ok {
		t.Fatalf("%q + 合法 target 应翻译成功", wrapperTyp)
	}
	if gotTyp != wrapperTyp {
		t.Fatalf("对外身份应恒为 wrapper 类型, got %q", gotTyp)
	}
	if gotExtra[volenclosure.SourceKey] != "mydisk:s" {
		t.Fatalf("source = %v, want \"mydisk:s\"", gotExtra[volenclosure.SourceKey])
	}
	if gotExtra["target"] != "mydisk/s" {
		t.Fatal("原始 target 必须保留（回显/审计/本地性判定依赖它）")
	}
	if _, has := gotExtra[volenclosure.WrapperKey]; has {
		t.Fatal("不得书写 extra.wrapper（冗余键 ⇒ 双事实源）")
	}
	if gotExtra["max_bytes"] != int64(4096) && gotExtra["max_bytes"] != 4096 {
		t.Fatalf("capacity 应落到 max_bytes, got %v", gotExtra["max_bytes"])
	}
	// 显式 max_bytes 优先（不覆盖）。
	e2 := map[string]any{"target": "mydisk/s", "max_bytes": int64(1)}
	if _, out, _ := TranslateNestedDecl(wrapperTyp, e2, 4096); out["max_bytes"] != int64(1) {
		t.Fatalf("显式 max_bytes 不应被 capacity 覆盖, got %v", out["max_bytes"])
	}
}
