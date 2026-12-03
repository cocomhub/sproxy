// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal/mockkdf"
	"github.com/cocomhub/sproxy/pkg/server/config"
)

// TestReconcileScanPresets_BaseVolumeSupported 锁定「能力作用域」：只有实现了
// ReconcileCapable 的卷类型（目前是 baidupcs）才能作为扫描执行卷。
func TestReconcileScanPresets_BaseVolumeSupported(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Volumes: []config.VolumeConfig{
		{Name: "mydisk", Type: "baidupcs", Extra: map[string]any{"reconcile_scan_prefix": "s/root"}},
	}}
	got, _ := reconcileScanPresetsWithProblems(cfg, "mydisk")
	if len(got) != 1 {
		t.Fatalf("应返回 1 条执行计划，实际 %d：%+v", len(got), got)
	}
	if got[0].Volume != "mydisk" || got[0].Prefix != "s/root" || got[0].Via != "mydisk" {
		t.Fatalf("计划不符：%+v", got[0])
	}
}

// TestReconcileScanPresets_WrapperTranslatedToBase 锁定 P2 核心：`reconcile_scan_prefix`
// 配在**包装卷**（secretdata，target: "<基础卷>/<子路径>"）上时，自动翻译为
//
//	基础卷 + (子路径 / 前缀)，事项归属仍显示**基础卷**（物理 blob 属于基础卷）。
//
// 2026-12-02 实测坑：配在 secretdata 卷上时装配层从不注册其内层 baidupcs.Storage
// ⇒ 扫描被静默跳过（日志「未发现不可靠对象」count=0）。
func TestReconcileScanPresets_WrapperTranslatedToBase(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Volumes: []config.VolumeConfig{
		{Name: "mydisk", Type: "baidupcs"},
		{Name: "vault", Type: "secretdata", Extra: map[string]any{
			"algorithm":             mockkdf.MockAlgorithmName, // R66：卷声明须显式定档（本用例不构造后端）
			"target":                "mydisk/s",
			"reconcile_scan_prefix": "ctr0",
		}},
	}}
	got, _ := reconcileScanPresetsWithProblems(cfg, "")
	if len(got) != 1 {
		t.Fatalf("应翻译成 1 条执行计划，实际 %d：%+v", len(got), got)
	}
	if got[0].Volume != "mydisk" || got[0].Prefix != "s/ctr0" || got[0].Via != "vault" {
		t.Fatalf("翻译结果不符（应 Volume=mydisk Prefix=s/ctr0 Via=vault）：%+v", got[0])
	}
}

// TestReconcileScanPresets_DedupesSamePrefix 锁定「同一物理扫描不重复」：
// 基础卷已显式配置同一前缀 ⇒ 包装卷翻译出相同 (Volume, Prefix) 时**只保留一条**。
func TestReconcileScanPresets_DedupesSamePrefix(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Volumes: []config.VolumeConfig{
		{Name: "mydisk", Type: "baidupcs", Extra: map[string]any{"reconcile_scan_prefix": "s/ctr0"}},
		{Name: "vault", Type: "secretdata", Extra: map[string]any{
			"algorithm":             mockkdf.MockAlgorithmName, // R66：卷声明须显式定档（本用例不构造后端）
			"target":                "mydisk/s",
			"reconcile_scan_prefix": "ctr0",
		}},
	}}
	got, _ := reconcileScanPresetsWithProblems(cfg, "")
	if len(got) != 1 {
		t.Fatalf("相同 (卷,前缀) 必须去重，实际 %d 条：%+v", len(got), got)
	}
	if got[0].Prefix != "s/ctr0" {
		t.Fatalf("前缀不符：%+v", got[0])
	}
}

// TestReconcileScanPresets_UnsupportedTypeHasHint 锁定 P0「消除静默陷阱」：
// 配在**无该能力**的卷类型（local/s3/secretdata 无 target 等）上 ⇒ 返回配置问题，
// 并指出「该能力只作用于实现 ReconcileCapable 的底层存储卷」。
func TestReconcileScanPresets_UnsupportedTypeHasHint(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Volumes: []config.VolumeConfig{
		{Name: "main", Type: "local", Extra: map[string]any{"reconcile_scan_prefix": "jav"}},
	}}
	_, probs := reconcileScanPresetsWithProblems(cfg, "")
	if len(probs) != 1 {
		t.Fatalf("应报 1 条配置问题，实际 %d：%+v", len(probs), probs)
	}
	msg := probs[0].Error()
	if !strings.Contains(msg, "main") || !strings.Contains(msg, "reconcile_scan_prefix") {
		t.Fatalf("提示须含卷名与配置键：%s", msg)
	}
	if !strings.Contains(msg, "baidupcs") {
		t.Fatalf("提示须指明能力所属的卷类型（baidupcs）：%s", msg)
	}
}

// TestReconcileScanPresets_WrapperMissingSubpath 锁定「target 无子路径」的歧义：
// `target: "mydisk"`（没有 /子路径）无法把逻辑前缀映射到物理位置 ⇒ 明确报错而非猜。
func TestReconcileScanPresets_WrapperMissingSubpath(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Volumes: []config.VolumeConfig{
		{Name: "mydisk", Type: "baidupcs"},
		{Name: "vault", Type: "secretdata", Extra: map[string]any{
			"algorithm":             mockkdf.MockAlgorithmName, // R66：卷声明须显式定档（本用例不构造后端）
			"target":                "mydisk",
			"reconcile_scan_prefix": "ctr0",
		}},
	}}
	_, probs := reconcileScanPresetsWithProblems(cfg, "")
	if len(probs) != 1 || !strings.Contains(probs[0].Error(), "子路径") {
		t.Fatalf("应报「缺子路径」问题，实际：%+v", probs)
	}
}
