// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package chunkrepair 是「缺失数据分块」事项的**自动修复决策与执行**（server 作用域）。
//
// 背景：`blob_chunk_missing` 曾恒为 needs_human（「没有源就没有数据」）。现在有两条不依赖人工的
// 自愈路径（erasure parity / meta.source_url 解析），配了 `repair_auto_backup_dir` 的部署可以让
// 引擎自动收敛，失败再转人工（与其它 kind 同一套重试/退避/审计）。
//
// 为什么单独成包：装配根（`pkg/server`）有 R78 规模棘轮，执行器需要「卷集合 + 配置」等装配态，
// 但**不需要 Handlers 本身** ⇒ 用窄依赖（两个取数函数）即可，逻辑放进子包。
package chunkrepair

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// Deps 是本包需要的装配态（窄依赖，不持有 Handlers）。
type Deps struct {
	// VolSet 返回卷集合（nil = 未装配）。
	VolSet func() *registry.Set
	// Cfg 返回当前配置（nil = 未装配）。
	Cfg func() *config.Config
}

// Enabled 报告该卷的缺失分块是否**可被自动修复**：部署配置了备份目录，且卷后端支持自愈。
//
// 注意：卷级「真能不能修」（未启用 erasure 且未开来源解析）由 Execute 返回
// `issues.ErrNotApplicable` 处理 ⇒ 引擎立即转人工、不消耗重试额度。
func Enabled(d Deps, volumeName string) bool {
	if d.Cfg == nil || d.VolSet == nil || volumeName == "" {
		return false
	}
	c := d.Cfg()
	if c == nil || c.RepairAutoBackupDir == "" {
		return false
	}
	be := externalBackend(d, volumeName)
	if pr, ok := any(be).(registry.ChunkParityRepairer); ok && pr != nil {
		return true
	}
	_, ok := any(be).(registry.ChunkMetaSourceRepairer)
	return ok
}

// Execute 执行一次缺失分块修复（事项执行器入口）。
//
// 源优先级：① erasure parity（无需外部源）② `meta.source_url` 经解析器换直链（需
// `repair_resolve_source`）。都不可用 ⇒ `issues.ErrNotApplicable`（立即转人工、不耗额度）。
func Execute(ctx context.Context, d Deps, volumeName, rel string) error {
	if d.Cfg == nil || d.VolSet == nil {
		return fmt.Errorf("%w: 执行器未装配（缺卷集合或配置）", issues.ErrNotApplicable)
	}
	c := d.Cfg()
	if c == nil || c.RepairAutoBackupDir == "" {
		return fmt.Errorf("%w: 未配置 repair_auto_backup_dir（自动修复需先指定备份目录）", issues.ErrNotApplicable)
	}
	be := externalBackend(d, volumeName)
	backup := c.RepairAutoBackupDir
	if pr, ok := any(be).(registry.ChunkParityRepairer); ok && pr != nil {
		if err := repairAndCheck(ctx, pr, rel, backup); err == nil {
			slog.Info("缺失分块已自动修复（parity）", "volume", volumeName, "rel", rel)
			return nil
		} else if !c.RepairResolveSource {
			return err
		}
	}
	if !c.RepairResolveSource {
		return fmt.Errorf("%w: 该卷未启用 parity 自愈，且未配置 repair_resolve_source", issues.ErrNotApplicable)
	}
	mr, ok := any(be).(registry.ChunkMetaSourceRepairer)
	if !ok || mr == nil {
		return fmt.Errorf("%w: 卷 %q 的后端不支持按 meta 来源修复", issues.ErrNotApplicable, volumeName)
	}
	return classifyRepairErr(repairViaMetaSource(ctx, mr, rel, backup))
}

// classifyRepairErr 把修复错误分流：目标已不存在（改名/移动/删除）⇒ 事项**失效**（自动闭环），
// 其余原样返回（失败/不适用由上层继续按哨兵分类）。
func classifyRepairErr(err error) error {
	if err != nil && errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: 目标文件已不存在（改名/移动/删除）: %w", issues.ErrObsolete, err)
	}
	return err
}

// externalBackend 取外部卷后端（nil 安全）；非外部卷 ⇒ nil。
func externalBackend(d Deps, volumeName string) registry.ExternalBackend {
	if d.VolSet == nil {
		// 未装配卷集合（测试/降级路径）⇒ 无后端。不加这一层会直接调用 nil 函数 panic。
		return nil
	}
	set := d.VolSet()
	if set == nil {
		return nil
	}
	var _ volume.Volume // 保持 volume 依赖（VolSet 返回 *registry.Set，无需额外断言）
	return set.External(volumeName)
}
