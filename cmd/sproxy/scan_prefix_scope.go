// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/config"
	serverenclosure "github.com/cocomhub/sproxy/pkg/server/enclosure"
)

// reconcileScanPrefixKey 是「存量 md5 不可靠扫描」的配置键（卷 `extra` 内）。
const reconcileScanPrefixKey = "reconcile_scan_prefix"

// reconcileScanPlan 是一条扫描执行计划：在**哪个卷**上、按**哪个前缀**、由**哪个卷的配置**驱动。
//
// Volume 恒为**物理执行卷**（提供 `ReconcileCapable` 的底层存储卷，如 baidupcs 卷）；
// Via 是配置来源卷（通常等于 Volume；配在包装卷如 secretdata 上时 = 包装卷名，便于排障与展示）。
type reconcileScanPlan struct {
	Volume string
	Prefix string
	Via    string
}

// nodeCount 返回 (卷, 前缀, 来源) 三元组用于去重。
func (p reconcileScanPlan) dedupKey() string {
	return p.Volume + "\x00" + p.Prefix + "\x00" + p.Via
}

// reconcileScanPresets 返回按卷聚合的扫描前缀（供 `startReconcileUnreliableScan` 使用）。
//
// 兼容旧签名语义：只列出前缀非空的计划，按 (卷, 前缀) 去重。
func reconcileScanPresets(cfg *config.Config, onlyVolume string) []reconcileScanPlan {
	plans, _ := reconcileScanPresetsWithProblems(cfg, onlyVolume)
	return plans
}

// reconcileScanPresetsWithProblems 解析各卷的 `extra.reconcile_scan_prefix`，返回
// 扫描执行计划 + **配置问题**（用户配在了不支持该能力的卷上等）。
//
// 两类卷的差异（这是本函数存在的全部理由）：
//
//  1. **底层存储卷**（`baidupcs` 等实现 `ReconcileCapable` 的类型）：前缀直接就是卷内相对 key。
//     「md5 可能不正确」是百度 PCS 对分片上传对象的**后端特有标记**，修复动作作用于**物理 blob**，
//     因此能力的坐标系天然是底层卷。
//
//  2. **包装卷**（`secretdata`，`target: "<基础卷>/<子路径>"`）：其内层 `baidupcs.Storage`
//     **不在装配层注册**到 reconcile 能力表（只注册了直接声明 `type: baidupcs` 的卷），
//     所以直接配在包装卷上会被静默跳过。这里做**翻译**：把逻辑前缀映射到基础卷的物理前缀
//     `子路径/前缀`，事项归属仍记**基础卷**（物理 blob 属于它），`Via` 保留来源便于展示。
//
// 不支持的卷类型（local / s3 / webdav / ...）：**返回明确问题**而不是静默忽略
// （2026-12-02 实测坑：静默跳过 ⇒ 用户以为在修，实际一条没修）。
func reconcileScanPresetsWithProblems(cfg *config.Config, onlyVolume string) ([]reconcileScanPlan, []error) {
	if cfg == nil {
		return nil, nil
	}
	byName := make(map[string]config.VolumeConfig, len(cfg.Volumes))
	for _, v := range cfg.Volumes {
		byName[v.Name] = v
	}
	var plans []reconcileScanPlan
	var probs []error
	seen := map[string]bool{}
	viaSeen := map[string]bool{}

	for _, v := range cfg.Volumes {
		raw := volumeExtraString(v, reconcileScanPrefixKey)
		if raw == "" {
			continue
		}
		if onlyVolume != "" && v.Name != onlyVolume {
			continue
		}
		if plan, prob := resolveScanPrefixForVolume(v, raw, byName); prob != nil {
			probs = append(probs, prob)
		} else if !seen[plan.Volume+"\x00"+plan.Prefix] {
			seen[plan.Volume+"\x00"+plan.Prefix] = true
			viaSeen[plan.dedupKey()] = true
			plans = append(plans, plan)
		}
	}
	sort.SliceStable(plans, func(i, j int) bool {
		if plans[i].Volume != plans[j].Volume {
			return plans[i].Volume < plans[j].Volume
		}
		return plans[i].Prefix < plans[j].Prefix
	})
	return plans, probs
}

// resolveScanPrefixForVolume 把「某卷配置的前缀」解析为执行计划（或给出配置问题）。
func resolveScanPrefixForVolume(v config.VolumeConfig, raw string,
	byName map[string]config.VolumeConfig) (reconcileScanPlan, error) {
	if supportsScanUnreliable(volumeTypeOf(v)) {
		return reconcileScanPlan{Volume: v.Name, Prefix: raw, Via: v.Name}, nil
	}
	// 包装卷：target: "<基础卷>/<子路径>" ⇒ 翻译到基础卷物理前缀
	base, sub, ok := serverenclosure.ParseNestedTarget(volumeExtraString(v, "target"))
	if !ok {
		return reconcileScanPlan{}, fmt.Errorf(
			"卷 %q（type=%s）不支持 %s：该能力作用于实现 ReconcileCapable 的底层存储卷"+
				"（如 baidupcs），请配在那类卷上；若是包装卷（secretdata 等），需 target: \"<基础卷>/<子路径>\"",
			v.Name, volumeTypeOf(v), reconcileScanPrefixKey)
	}
	baseVol, exists := byName[base]
	if !exists {
		return reconcileScanPlan{}, fmt.Errorf(
			"卷 %q 的 %s 无法翻译：target 指向的基础卷 %q 不存在",
			v.Name, reconcileScanPrefixKey, base)
	}
	if !supportsScanUnreliable(volumeTypeOf(baseVol)) {
		return reconcileScanPlan{}, fmt.Errorf(
			"卷 %q 的 %s 无法翻译：target 基础卷 %q（type=%s）不支持该能力（需 baidupcs 等实现 ReconcileCapable 的卷）",
			v.Name, reconcileScanPrefixKey, base, volumeTypeOf(baseVol))
	}
	if strings.TrimSpace(sub) == "" {
		return reconcileScanPlan{}, fmt.Errorf(
			"卷 %q 的 %s 无法翻译：target=%q 缺少子路径（无法把逻辑前缀映射到物理位置）",
			v.Name, reconcileScanPrefixKey, volumeExtraString(v, "target"))
	}
	return reconcileScanPlan{Volume: base, Prefix: sub + "/" + raw, Via: v.Name}, nil
}

// supportsScanUnreliable 报告某卷类型是否实现「存量 md5 扫描/修复」能力。
//
// 目前只有 `baidupcs`：`(可能不正确)` 是百度 PCS 对分片上传对象的特有标记，
// local 自算 sha256、s3 有自己的 ETag、webdav/ftp 无此概念。
func supportsScanUnreliable(volType string) bool {
	return volType == "baidupcs"
}

// volumeTypeOf 返回卷的规范化类型（空串 ⇒ "local"，与 VolumeConfig 语义一致）。
func volumeTypeOf(v config.VolumeConfig) string {
	if strings.TrimSpace(v.Type) == "" {
		return "local"
	}
	return v.Type
}

// volumeExtraString 读取卷 `extra.<key>` 的字符串值（去空白；非字符串/缺失 ⇒ ""）。
func volumeExtraString(v config.VolumeConfig, key string) string {
	if v.Extra == nil {
		return ""
	}
	s, _ := v.Extra[key].(string)
	return strings.TrimSpace(s)
}

// parseNestedTarget 已由 `pkg/server/enclosure.ParseNestedTarget` 提供（不重复实现）。
