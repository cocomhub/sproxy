// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

// wrapper_validate_test.go 覆盖封装卷建卷的**防环与越权判定**（此前 0% 覆盖）。
//
// 为什么这些判定必须逐条锁：它们全部是 fail-closed 的安全/可用性边界，而写错方向
// **不会报错**：
//   - 允许自指/长环 ⇒ 装配期递归到底（进程栈溢出或启动挂死）；
//   - target 校验用的文案区分「不存在」与「无权限」⇒ **可枚举他人私有卷名**；
//   - 忽略 `AllowWrapper=false` ⇒ 链可以无限套封装（每一层都要解一遍密钥/meta）；
//   - 链深无上限 ⇒ 恶意超长链耗尽 CPU。
//
// 全部为纯函数，无需 HTTP 栈即可驱动。

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// wv 构造一个封装卷（Extra.target 指向底层卷）。
func wv(name, target string) volume.Volume {
	return volume.Volume{Name: name, Type: "secretdata", Extra: map[string]any{"target": target}}
}

// leaf 构造一个非封装卷（无 target）。
func leaf(name string) volume.Volume {
	return volume.Volume{Name: name, Type: volume.TypeLocal}
}

// TestVolumeInSet：集合成员判定（含空集合 / 前缀相同但不同名）。
func TestVolumeInSet(t *testing.T) {
	t.Parallel()
	vols := []volume.Volume{leaf("main"), leaf("main2")}
	if !volumeInSet(vols, "main") || !volumeInSet(vols, "main2") {
		t.Fatal("集合内卷名必须命中")
	}
	if volumeInSet(vols, "mai") {
		t.Fatal("前缀相同不算命中（精确匹配）")
	}
	if volumeInSet(nil, "main") {
		t.Fatal("空集合不得命中")
	}
}

// TestWrapperTargetOfSet：只对「集合内且声明了 target」的卷返回链上节点。
func TestWrapperTargetOfSet(t *testing.T) {
	t.Parallel()
	vols := []volume.Volume{
		wv("w1", "base"),
		wv("w-nested", "base/sub/dir"), // 嵌套形态归一为卷名段
		{Name: "w-empty", Type: "secretdata", Extra: map[string]any{"target": "  "}},
		{Name: "w-nontarget", Type: "secretdata"},
		leaf("base"),
	}
	cases := []struct {
		name   string
		want   string
		wantOK bool
	}{
		{"w1", "base", true},
		{"w-nested", "base", true},
		{"w-empty", "", false},
		{"w-nontarget", "", false},
		{"base", "", false},    // 叶子卷：链终止
		{"missing", "", false}, // 不在集合（他人私有卷不可见）
	}
	for _, tc := range cases {
		got, ok := wrapperTargetOfSet(vols, tc.name)
		if ok != tc.wantOK || got != tc.want {
			t.Fatalf("wrapperTargetOfSet(%q) = (%q,%v), want (%q,%v)", tc.name, got, ok, tc.want, tc.wantOK)
		}
	}
}

// TestDetectWrapperCycle：自指 / 二跳环 / 长环全部拒绝；链终止于叶子放行。
func TestDetectWrapperCycle(t *testing.T) {
	t.Parallel()
	t.Run("自指", func(t *testing.T) {
		t.Parallel()
		// 新卷新卷名 a，target 也是 a（已存在同名时）。
		vols := []volume.Volume{wv("a", "a")}
		if err := detectWrapperCycle("a", "a", vols); !errors.Is(err, errVolumeCycle) {
			t.Fatalf("自指必须判环: %v", err)
		}
	})
	t.Run("二跳环", func(t *testing.T) {
		t.Parallel()
		// a → b → a
		vols := []volume.Volume{wv("a", "b"), wv("b", "a")}
		if err := detectWrapperCycle("a", "b", vols); !errors.Is(err, errVolumeCycle) {
			t.Fatalf("二跳环必须判环: %v", err)
		}
	})
	t.Run("三段环", func(t *testing.T) {
		t.Parallel()
		vols := []volume.Volume{wv("a", "b"), wv("b", "c"), wv("c", "b")}
		if err := detectWrapperCycle("a", "b", vols); !errors.Is(err, errVolumeCycle) {
			t.Fatalf("链上回路必须判环: %v", err)
		}
	})
	t.Run("链终止于叶子放行", func(t *testing.T) {
		t.Parallel()
		vols := []volume.Volume{wv("w2", "w1"), wv("w1", "base"), leaf("base")}
		if err := detectWrapperCycle("w3", "w2", vols); err != nil {
			t.Fatalf("正常链不得判环: %v", err)
		}
	})
	t.Run("不在集合的节点视为链终止", func(t *testing.T) {
		t.Parallel()
		// w1 的 target 指向他人私有卷 other（不在 owner 可用集合中）⇒ 链终止，不判环。
		vols := []volume.Volume{wv("w1", "other")}
		if err := detectWrapperCycle("w2", "w1", vols); err != nil {
			t.Fatalf("不可见节点应视为链终止: %v", err)
		}
	})
	t.Run("超长链按环处理", func(t *testing.T) {
		t.Parallel()
		// 造 1001 个线性节点：不构成环，但超过链深防御上限 ⇒ 同样 fail-closed。
		vols := make([]volume.Volume, 0, 1002)
		for i := range 1002 {
			vols = append(vols, wv("n"+itoa(i), "n"+itoa(i+1)))
		}
		vols = append(vols, leaf("n1002"))
		if err := detectWrapperCycle("new", "n0", vols); !errors.Is(err, errVolumeCycle) {
			t.Fatalf("超过链深上限必须 fail-closed: %v", err)
		}
	})
}

// TestValidateWrapperTarget_Required：target 缺失/空白 ⇒ 明确报「必填」。
func TestValidateWrapperTarget_Required(t *testing.T) {
	t.Parallel()
	f := registryField("target", true)
	for _, extra := range []map[string]any{nil, {}, {"target": ""}, {"target": "   "}, {"target": 42}} {
		err := validateWrapperTarget("w", f, extra, []volume.Volume{leaf("base")})
		if err == nil || !strings.Contains(err.Error(), "必填") {
			t.Fatalf("extra=%v 应报必填，got %v", extra, err)
		}
	}
}

// TestValidateWrapperTarget_UnifiedMessagePreventsEnumeration：
// 「不存在」与「无权限」必须同文案（否则可枚举他人私有卷名）。
func TestValidateWrapperTarget_UnifiedMessagePreventsEnumeration(t *testing.T) {
	t.Parallel()
	f := registryField("target", true)
	allowed := []volume.Volume{leaf("mine")} // other-private 不在集合内（无权限）
	missingErr := validateWrapperTarget("w", f, map[string]any{"target": "does-not-exist"}, allowed)
	forbiddenErr := validateWrapperTarget("w", f, map[string]any{"target": "other-private"}, allowed)
	if missingErr == nil || forbiddenErr == nil {
		t.Fatalf("两种情形都必须拒绝: missing=%v forbidden=%v", missingErr, forbiddenErr)
	}
	// 文案里会回显用户自己输入的卷名（那不是信息泄露），所以比较**模板**：把卷名替换掉后必须一致。
	norm := func(err error, name string) string {
		return strings.ReplaceAll(err.Error(), `"`+name+`"`, `"<name>"`)
	}
	if norm(missingErr, "does-not-exist") != norm(forbiddenErr, "other-private") {
		t.Fatalf("文案模板必须一致（防枚举）: %q vs %q", missingErr, forbiddenErr)
	}
	if !strings.Contains(missingErr.Error(), "不存在或无权访问") {
		t.Fatalf("统一文案应包含「不存在或无权访问」: %q", missingErr)
	}
}

// TestValidateWrapperTarget_AllowWrapperConstraint：AllowWrapper=false 时目标不得再是封装卷。
func TestValidateWrapperTarget_AllowWrapperConstraint(t *testing.T) {
	t.Parallel()
	allowed := []volume.Volume{wv("w1", "base"), leaf("base")}

	deny := registryField("target", false)
	if err := validateWrapperTarget("w2", deny, map[string]any{"target": "w1"}, allowed); err == nil ||
		!strings.Contains(err.Error(), "不允许再套封装卷") {
		t.Fatalf("AllowWrapper=false 时必须拒绝封装目标，got %v", err)
	}
	// 叶子目标照常通过。
	if err := validateWrapperTarget("w2", deny, map[string]any{"target": "base"}, allowed); err != nil {
		t.Fatalf("叶子目标应通过: %v", err)
	}
	allow := registryField("target", true)
	if err := validateWrapperTarget("w2", allow, map[string]any{"target": "w1"}, allowed); err != nil {
		t.Fatalf("AllowWrapper=true 时应允许封装目标: %v", err)
	}
}

// TestValidateWrapperTarget_NestedFormUsesVolumeSegment：
// 嵌套形态 `卷/子目录` 以**卷名段**参与存在性与防环判定。
func TestValidateWrapperTarget_NestedFormUsesVolumeSegment(t *testing.T) {
	t.Parallel()
	allowed := []volume.Volume{leaf("main")}
	f := registryField("target", true)
	if err := validateWrapperTarget("w", f, map[string]any{"target": "main/videos"}, allowed); err != nil {
		t.Fatalf("嵌套形态应取卷名段校验并通过: %v", err)
	}
	// 卷名段不存在 ⇒ 拒绝（子目录不能凭空当卷名）。
	if err := validateWrapperTarget("w", f, map[string]any{"target": "nope/videos"}, allowed); err == nil {
		t.Fatal("嵌套形态的卷名段不存在时必须拒绝")
	}
}

// TestValidateWrapperFields_IgnoresNonRequiredAndNonVolumeSelect：
// 只校验 volume-select 且 Required 的字段（其余字段由别处校验，不在此重复）。
func TestValidateWrapperFields_IgnoresNonRequiredAndNonVolumeSelect(t *testing.T) {
	t.Parallel()
	allowed := []volume.Volume{leaf("base")}
	fields := []registry.FieldSchema{
		{Key: "note", Type: "text", Required: true},
		{Key: "target", Type: "volume-select", Required: false},
	}
	if err := validateWrapperFields("w", fields, map[string]any{}, allowed); err != nil {
		t.Fatalf("非 volume-select / 非必填字段不应在此校验: %v", err)
	}
	fields = append(fields, registryField("target", true))
	if err := validateWrapperFields("w", fields, map[string]any{}, allowed); err == nil {
		t.Fatal("必填 volume-select 缺失时必须拒绝")
	}
}

// registryField 构造 volume-select 字段（Required / AllowWrapper 可指定）。
func registryField(key string, allowWrapper bool) registry.FieldSchema {
	return registry.FieldSchema{Key: key, Type: "volume-select", Required: true, AllowWrapper: allowWrapper}
}

// itoa 是 strconv.Itoa 的本地别名（避免为一行引入 import）。
func itoa(i int) string { return strconv.Itoa(i) }
