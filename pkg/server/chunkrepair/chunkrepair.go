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
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/issues"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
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
	if be := externalBackend(d, volumeName); backendSupportsRepair(be) {
		return true
	}
	set := d.VolSet()
	if set == nil {
		return false
	}
	for _, v := range volume.VolumesByName(set.All(), volumeName) {
		if be := set.ExternalFor(v.Owner, volumeName); backendSupportsRepair(be) {
			return true
		}
	}
	return false
}

func backendSupportsRepair(be registry.ExternalBackend) bool {
	if pr, ok := any(be).(registry.ChunkParityRepairer); ok && pr != nil {
		return true
	}
	if cr, ok := any(be).(registry.ChunkVolumeCopyRepairer); ok && cr != nil {
		return true
	}
	_, ok := any(be).(registry.ChunkMetaSourceRepairer)
	return ok
}

// Execute 执行一次缺失分块修复（事项执行器入口）。
//
// 源优先级（按成本）：① erasure parity ② 卷内同内容副本（都是零外部依赖）③ `meta.source_url`
// 经解析器换直链（需 `repair_resolve_source`）。都不可用 ⇒ `issues.ErrNotApplicable`
// （立即转人工、不耗额度）。
func Execute(ctx context.Context, d Deps, volumeName, rel string) error {
	if d.Cfg == nil || d.VolSet == nil {
		return fmt.Errorf("%w: 执行器未装配（缺卷集合或配置）", issues.ErrNotApplicable)
	}
	c := d.Cfg()
	if c == nil || c.RepairAutoBackupDir == "" {
		return fmt.Errorf("%w: 未配置 repair_auto_backup_dir（自动修复需先指定备份目录）", issues.ErrNotApplicable)
	}
	be := externalBackendForOwner(d, ownerFromRelPath(rel), volumeName)
	backup := c.RepairAutoBackupDir
	if done, serr := repairSelfContained(ctx, be, rel, backup); done {
		slog.Info("缺失分块已自动修复（本地自愈）", "volume", volumeName, "rel", rel)
		return nil
	} else if serr != nil {
		return classifyRepairErr(serr)
	}
	if !c.RepairResolveSource {
		return fmt.Errorf("%w: 该卷无 parity/卷内副本可用，且未配置 repair_resolve_source", issues.ErrNotApplicable)
	}
	mr, ok := any(be).(registry.ChunkMetaSourceRepairer)
	if !ok || mr == nil {
		return fmt.Errorf("%w: 卷 %q 的后端不支持按 meta 来源修复", issues.ErrNotApplicable, volumeName)
	}
	return classifyRepairErr(repairViaMetaSource(ctx, mr, rel, backup))
}

// errNoVolumeCopySource 表示「卷内没有可用副本」（内部哨兵：只用于判断是否继续尝试下一来源）。
var errNoVolumeCopySource = errors.New("chunkrepair: 卷内无同内容副本")

// repairViaVolumeCopyIfAny 尝试卷内同内容副本修复；无该能力/无副本 ⇒ errNoVolumeCopySource。
func repairViaVolumeCopyIfAny(ctx context.Context, be registry.ExternalBackend, rel, backup string) error {
	cr, ok := any(be).(registry.ChunkVolumeCopyRepairer)
	if !ok || cr == nil {
		return errNoVolumeCopySource
	}
	rep, err := cr.RepairChunksFromVolumeCopy(ctx, rel, backup, false)
	if err != nil {
		if errors.Is(err, secretdata.ErrNoVolumeCopy) {
			return errNoVolumeCopySource
		}
		return err
	}
	return outcomeErr(rep)
}

// repairSelfContained 尝试**零外部依赖**的两条自愈路径：① erasure parity ② 卷内同内容副本。
//
// 返回 (是否已完成, err)：done=true ⇒ 已修好；done=false 且 err!=nil ⇒ 真失败（退避重试有意义）；
// done=false 且 err==nil ⇒ 两条路都不可用（是否转人工由调用方按 `repair_resolve_source` 决定）。
// parity 失败不立刻短路：副本可能能修好（真机 2026-12-08 最后一条缺块就是 parity 不可用、副本可用）。
func repairSelfContained(ctx context.Context, be registry.ExternalBackend, rel, backup string) (bool, error) {
	var parityErr error
	if pr, ok := any(be).(registry.ChunkParityRepairer); ok && pr != nil {
		if err := repairAndCheck(ctx, pr, rel, backup); err == nil {
			return true, nil
		} else { //nolint:revive // 保留 parity 错误：副本也不可用时按"失败"退避（原语义）
			parityErr = err
		}
	}
	if err := repairViaVolumeCopyIfAny(ctx, be, rel, backup); err == nil {
		return true, nil
	} else if !errors.Is(err, errNoVolumeCopySource) {
		return false, err
	}
	return false, parityErr
}

// ownerFromRelPath 从索引键 rel（`<owner>/user/...`）提取 owner；非该形态 ⇒ ""。
func ownerFromRelPath(rel string) string {
	owner, rest, ok := strings.Cut(rel, "/")
	if !ok || owner == "" || !storage.ValidSegmentName(owner) {
		return ""
	}
	if rest == "user" || strings.HasPrefix(rest, "user/") {
		return owner
	}
	return ""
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
	if be := set.ExternalFor("", volumeName); be != nil {
		return be
	}
	v, ok := volume.FindUniqueVolumeByName(set.All(), volumeName)
	if ok {
		return set.ExternalFor(v.Owner, volumeName)
	}
	return nil
}

// externalBackendForOwner 优先按 owner 解析（用户卷同名隔离），缺省回落兼容唯一路径。
func externalBackendForOwner(d Deps, owner, volumeName string) registry.ExternalBackend {
	if owner != "" && d.VolSet != nil {
		if set := d.VolSet(); set != nil {
			if be := set.ExternalFor(owner, volumeName); be != nil {
				return be
			}
		}
	}
	return externalBackend(d, volumeName)
}
