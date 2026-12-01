// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context" //nolint:gosec // 密文块 md5（baidupcs ETag 复核/秒传基准），非安全用途
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// normalizeOneRel 处理单个逻辑目录的容器名规范化（拆出以控认知复杂度）。
// 返回 (本次移动数, 本次跳过数, error)；同时更新 newSegs[rel]。
func (s *SecretdataFS) normalizeOneRel(ctx context.Context, rel string, segs, newSegs map[string]string,
	blocked map[string]bool, dryRun bool) (int, int, error) {
	if blocked[rel] {
		return 0, 1, nil
	}
	pc := segmentOf(segs, newSegs, parentDirOf(rel))
	want, derr := s.targetContainerPath(pc, rel)
	if derr != nil {
		return 0, 0, derr
	}
	// **当前实际路径必须用「父的当前路径 + 自身 basename」拼接**（2026-11-07 实测缺陷）：
	// 父在本次迁移中可能已改名，而 `segs[rel]` 记录的是**扫描时**的完整旧路径 ⇒ 直接用它会
	// 指向已不存在的旧父下的路径（实测报 `not found: file does not exist`）。
	cur := path.Join(pc, path.Base(segs[rel]))
	switch {
	case segs[rel] == "":
		return 0, 0, nil // 该逻辑路径无容器（异常态）⇒ 跳过
	case cur == want:
		newSegs[rel] = want
		return 0, 1, nil
	case dryRun:
		slog.Info("[dry-run] 规范化容器名", "rel", rel, "from", cur, "to", want)
		newSegs[rel] = want
		return 1, 0, nil
	}
	didMove, rerr := s.moveContainerIdempotent(ctx, rel, cur, want)
	if rerr != nil {
		return 0, 0, rerr
	}
	// **同步索引条目的容器路径**（批次 16 P1-1）：容器已物理改名（含「由对端完成」的情形），
	// 而索引条目的 `e.dirSeg` 是 blob 定位依据 ⇒ 不同步会让同进程内的读/删指向已不存在的旧
	// 路径（读失败），并让 GC 的引用标记全部落空（退化为逐容器解密重读）。
	// 深度升序保证父先于子 ⇒ 每次 rebase 只影响「本容器及其尚未迁移的后代」，语义正确。
	s.rebaseAfterContainerMove(cur, want)
	newSegs[rel] = want
	if didMove {
		return 1, 0, nil
	}
	return 0, 1, nil
}

// moveContainerIdempotent 把容器从 cur 移到 want；**目标已存在视为已完成**（幂等续跑）。
// 返回 (是否真的移动, error)。
// defaultNormalizeMoveInterval 是相邻容器 rename 的默认最小间隔（限速，防外部限流）。
const defaultNormalizeMoveInterval = 250 * time.Millisecond

// maxContainerMoveBackoff 是容器改名失败退避的**上限**（指数放大后封顶）。
const maxContainerMoveBackoff = 30 * time.Second

// ErrContainerVanished 表示容器改名失败后**源与目标都不存在**（既没改成、也无落点）：
// 属**异常态**，必须向上暴露交人工处理——**不得**当作"已完成"而掩盖（2026-11-08 用户裁定）。
var ErrContainerVanished = errors.New("secretdata: 容器改名失败且源/目标均不存在")

// containerMoveRetryInterval 是容器改名失败后的**基础退避**（逐轮指数放大，见 moveContainerIdempotent）。
// 迁移会连续做数百次 rename，易触发外部限流（百度 31034）⇒ 必须退避重试而非直接放弃。
const containerMoveRetryInterval = 2 * time.Second

// moveContainerIdempotent 把容器从 cur 移到 want；**目标已存在视为已完成**（幂等续跑）；
// 失败时**退避重试**（限流是暂时的）。
// 返回 (是否真的移动, error)。
func (s *SecretdataFS) moveContainerIdempotent(ctx context.Context, rel, cur, want string) (bool, error) {
	// **指数退避**（批次 16 P2-4）：外部限流（实测百度 31034）持续时间远长于线性 3 次（≈6s）
	// 的总退避 ⇒ 提为 5 次、2s→4s→8s→16s（封顶 maxContainerMoveBackoff），提高限流下收敛率。
	const maxAttempts = 5
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if rerr := s.inner.Rename(ctx, cur, want); rerr == nil {
			return true, nil
		} else {
			lastErr = rerr
		}
		switch st := s.peerMoveState(ctx, cur, want); st {
		case peerMoveDone:
			slog.Info("secretdata: 容器名已是目标（幂等跳过，可能由另一卷实例完成）", "rel", rel, "target", want)
			return false, nil
		case peerMoveVanished:
			// **异常态必须暴露**：源与目标都不在 ⇒ 既没改成、也找不到落点。
			// 不重试、不当成功（2026-11-08 用户裁定：不能掩盖问题）。
			return false, fmt.Errorf("%w（rel=%s, from=%s, to=%s）", ErrContainerVanished, rel, cur, want)
		}
		// **不对「非瞬时」错误盲目重试**（实测：move 返回值可靠、单次 0.3–0.5s；
		// 早期实现每次失败都补一次列举并重试 5 轮 ⇒ 单容器最多 11 次 API，制造"限流"假象）。
		// 重试策略（2026-11-08 实测定论）：**仅对非「不存在」类错误**退避重试；
		// 「不存在」类已由上面的列举判定给出结论（完成 / 异常上报），反复重试只会把
		// 单容器 API 调用量从 1–2 次放大到 6–11 次（实测曾据此误判为"限流"）。
		// 判据用项目通用约定 `os.ErrNotExist`（baidupcs 的 ErrNotFound 亦映射到它，
		// 见 pkg/volume/ext/baidupcs/errors.go:54）⇒ 不引入对具体后端的依赖。
		if errors.Is(lastErr, os.ErrNotExist) {
			break
		}
		if attempt == maxAttempts {
			break
		}
		base := s.opts.ContainerMoveRetryBase
		if base <= 0 {
			base = containerMoveRetryInterval
		}
		delay := min(time.Duration(1<<(attempt-1))*base, maxContainerMoveBackoff)
		slog.Warn("secretdata: 容器改名失败，退避后重试（可能外部限流）",
			"rel", rel, "attempt", attempt, "max_attempts", maxAttempts, "delay", delay, "error", lastErr)
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(delay):
		}
	}
	return false, fmt.Errorf("secretdata: 规范化容器名失败（%s → %s）: %w", cur, want, lastErr)
}

// peerMoveState 是「rename 失败后」的**列举判定**结论（用父目录列举，实测 0.33–0.38s 稳定可用；
// 而 `Stat/Meta` 的可见性偶发延迟，实测同结构出现过 ≥60s 不可见 ⇒ 不作判据）。
type peerMoveState int

const (
	// peerMoveUnknown：列举本身失败（网络/限流）⇒ 无法判定 ⇒ 调用方可退避重试。
	peerMoveUnknown peerMoveState = iota
	// peerMoveDone：**源已不在 + 目标在** ⇒ 移动实际已完成（幂等续跑的正常情形）。
	peerMoveDone
	// peerMoveNotDone：源仍在 ⇒ 本次确实没改成（可重试）。
	peerMoveNotDone
	// peerMoveVanished：**源与目标都不在** ⇒ **异常态，必须暴露**（不得当作完成而掩盖）。
	peerMoveVanished
)

// peerMoveState 判定「本次 rename 失败」属于哪种情形（依据 = **父目录列举**）。
//
// 为什么不用 `Stat(want)==nil` 单独判定：底层 `Stat` 对目录语义宽松、且 **Meta 可见性偶发延迟**
// （2026-11-07/08 实测）⇒ 会把「从未执行的改名」误判为「目标已存在」。
//
// **为什么必须有 peerMoveVanished**（2026-11-08 用户裁定）：早前把「源已消失」一律当完成，
// 等于**把异常掩盖成成功**；正确语义是「源不在 **且** 目标在」才算完成，
// 「源不在且目标不在」必须作为**异常**上报，交由人工/上层处理。
func (s *SecretdataFS) peerMoveState(ctx context.Context, cur, want string) peerMoveState {
	parent := parentDirOf(cur)
	if parentDirOf(want) != parent {
		return peerMoveNotDone // 父不同 ⇒ 不是「同一名字的幂等」情形
	}
	ents, err := s.listInner(ctx, parent)
	if err != nil {
		return peerMoveUnknown
	}
	var hasCur, hasWant bool
	curBase, wantBase := path.Base(cur), path.Base(want)
	for _, e := range ents {
		if !e.IsDir {
			continue
		}
		switch e.Name {
		case curBase:
			hasCur = true
		case wantBase:
			hasWant = true
		}
	}
	switch {
	case hasCur:
		return peerMoveNotDone
	case hasWant:
		return peerMoveDone
	default:
		return peerMoveVanished
	}
}

// normalizeAllRels 遍历逻辑目录执行改名（分批上限 + 限速；拆出以控认知复杂度）。
func (s *SecretdataFS) normalizeAllRels(ctx context.Context, rels []string, segs, newSegs map[string]string,
	blocked map[string]bool, dryRun bool) (moved, skipped int, err error) {
	limit := s.opts.NormalizeMaxMoves
	interval := s.opts.NormalizeMoveInterval
	if interval <= 0 {
		interval = defaultNormalizeMoveInterval
	}
	var failed []string
	for _, rel := range rels {
		// **分批上限**（2026-11-07）：迁移需数百次 rename，易触发外部限流 ⇒ 单次装配只迁 N 个，
		// 多次重启收敛（幂等）。达到上限即收口（已改名部分仍会失效快照）。
		if limit > 0 && moved >= limit {
			slog.Info("secretdata: 达到单次迁移上限，剩余容器留待下次启动续跑",
				"moved", moved, "limit", limit)
			return moved, skipped, nil
		}
		m, sk, rerr := s.normalizeOneRel(ctx, rel, segs, newSegs, blocked, dryRun)
		moved += m
		skipped += sk
		if rerr != nil {
			// **单容器失败不中止整轮**（2026-11-07 实测）：迁移是幂等的、可续跑；在受限流/最终一致的
			// 外部存储上，**一个**容器失败若中止整轮，会让其后成百个容器永远排不上（实测：每轮只
			// 迁成 1 个就中止）。这里降级为「跳过 + 累计失败」，整轮跑完后再上报（已完成部分照常提交）。
			failed = append(failed, rel)
			slog.Warn("secretdata: 容器名规范化：该目录本轮跳过（可重跑续跑）",
				"rel", rel, "error", rerr)
		}
		if m > 0 && !dryRun {
			// **限速**：相邻 rename 之间留间隔，降低触发外部限流的概率。
			select {
			case <-ctx.Done():
				return moved, skipped, ctx.Err()
			case <-time.After(interval):
			}
		}
	}
	if len(failed) > 0 {
		return moved, skipped, fmt.Errorf("secretdata: %d 个目录本轮未能迁移（已跳过，可重跑续跑；例：%s）",
			len(failed), strings.Join(failed[:min(3, len(failed))], ", "))
	}
	return moved, skipped, nil
}

// rebaseAfterContainerMove 在容器改名后同步 `dirSegs` 与**索引条目的 `e.dirSeg`**。
//
// **为什么必须**（批次 16 P1-1）：索引条目持有容器路径（blob 定位依据），只更新 `dirSegs` 会让
// 文件读/删指向已搬走的旧路径 ⇒ 读失败；GC 的 `gcMarkIndex` 也会按陈旧路径登记引用 ⇒ 新容器下
// 所有 blob 都"不在索引" ⇒ GC 退化为逐容器解密重读（写锁内、scrypt、分钟级）。
// 既有 `rebaseContainerPathsLocked` 的注释恰好记录了同一故障模式（目录移动未 rebase ⇒ 读失败）。
func (s *SecretdataFS) rebaseAfterContainerMove(oldC, newC string) {
	if oldC == "" || newC == "" || oldC == newC {
		return
	}
	s.mu.Lock()
	s.rebaseContainerPathsLocked(oldC, newC)
	s.mu.Unlock()
}

// commitPartialMoves 写回**已完成的**部分迁移并失效快照（失败/中断/达上限路径统一收口）。
func (s *SecretdataFS) commitPartialMoves(newSegs map[string]string) {
	if len(newSegs) == 0 {
		return
	}
	s.mu.Lock()
	maps.Copy(s.dirSegs, newSegs)
	s.mu.Unlock()
	s.invalidateSnapshotAfterPartialMove()
}

// invalidateSnapshotAfterPartialMove 在**迁移中途失败**时也须使快照失效（2026-11-07 实测
// 缺陷）：迁移已改名部分容器（物理已变），若因失败提前 return 而不失效快照，下次启动会命中
// **陈旧快照**（记录迁移前的 dirSegs）⇒ 采样校验恒报漂移、甚至读到已不存在的路径。
func (s *SecretdataFS) invalidateSnapshotAfterPartialMove() {
	s.invalidateIndexSnapshot()
}

// normalizeBlockedRels 返回因「重复容器争议内容」需跳过规范化的逻辑路径集合。
func (s *SecretdataFS) normalizeBlockedRels(ctx context.Context) (map[string]bool, error) {
	conflicts, err := s.AuditDuplicateContainers(ctx)
	if err != nil {
		return nil, err
	}
	blocked := make(map[string]bool, len(conflicts))
	for _, c := range conflicts {
		if !c.Conflicted {
			continue
		}
		blocked[c.Rel] = true
		slog.Warn("secretdata: 重复容器组存在**争议内容**，跳过该组的容器名规范化（等人工确认）",
			"rel", c.Rel, "canonical", c.Canonical, "others", c.Others, "details", c.Details)
	}
	return blocked, nil
}

// sortedRelsByDepth 按逻辑深度升序（父先）返回非根 rel（同深度按字典序，确定性）。
func sortedRelsByDepth(segs map[string]string) []string {
	rels := make([]string, 0, len(segs))
	for rel := range segs {
		if rel != "" {
			rels = append(rels, rel)
		}
	}
	sort.Slice(rels, func(i, j int) bool {
		di, dj := strings.Count(rels[i], "/"), strings.Count(rels[j], "/")
		if di != dj {
			return di < dj
		}
		return rels[i] < rels[j]
	})
	return rels
}

// segmentOf 返回 rel 的当前容器路径：优先已迁移的新路径，否则原路径。
func segmentOf(segs, newSegs map[string]string, rel string) string {
	if np, ok := newSegs[rel]; ok {
		return np
	}
	return segs[rel]
}

// targetContainerPath 计算 rel 在父容器 pc 下的**确定性**目标容器路径。
func (s *SecretdataFS) targetContainerPath(pc, rel string) (string, error) {
	base, err := shardseal.DirNameFor(s.secret, dirNameOf(rel))
	if err != nil {
		return "", err
	}
	return path.Join(pc, base), nil
}

// DupContainerConflict 是一条**重复容器**的审计结论（供人工确认，然后才允许迁移/清理）。
type DupContainerConflict struct {
	// Rel 是逻辑目录路径。
	Rel string
	// Canonical 是权威容器（当前已登记并加载其文件）。
	Canonical string
	// Others 是落选容器（数据保留、未加载）。
	Others []string
	// Conflicted=true 表示**落选容器存在权威容器没有的内容**（有争议）⇒ 禁止自动迁移/清理，
	// 必须人工核对后再处理。
	Conflicted bool
	// CanonicalItems / OtherItems 是各容器的直接物理条目名（目录项 + blob 项，排序）。
	// 供人工比对定位差异。
	CanonicalItems []string
	OtherItems     map[string][]string
	// Details 是人类可读的差异说明（谁多出哪些条目）。
	Details []string
}

// dupGroupsSnapshot 返回重复容器组的快照（测试/审计用；只读）。
func (s *SecretdataFS) dupGroupsSnapshot() []dupContainerGroup {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]dupContainerGroup, len(s.dupGroups))
	for i, g := range s.dupGroups {
		g.others = append([]string(nil), g.others...) // 深拷贝：避免调用方误改污染内部状态
		out[i] = g
	}
	return out
}

// AuditDuplicateContainers 审计全部重复容器组：列出各候选容器的**直接物理条目**并标注差异。
//
// **为什么必须先审计**（用户要求 2026-11-06）：落选容器**数据保留但未加载**，无法从索引判断
// 它是否含权威容器没有的内容（可能是在途/旧版本写入）。若直接迁移/清理可能丢数据
// ⇒ 有争议的组**只记录、等人工确认**。
//
// 判据（**保守但按逻辑内容**，批次 16 P1-5 修正）：落选容器子树内存在权威容器子树**没有的
// **逻辑文件名**（解密 meta 取 `Original.Name`）⇒ Conflicted=true。
//
// 为什么不能按**物理条目名**比对：历史子容器名是**随机**的（正是本机制要治理的问题本身）⇒
// 用物理名比对时「含 ≥2 个子容器的重复组」必然判争议 ⇒ **最需要迁移的嵌套重复组被永久跳过**，
// 与设计目标相悖。物理条目名仍保留在 `CanonicalItems`/`OtherItems` 供人工排查，但**不参与判据**。
//
// 取舍：不区分「同名文件的版本差异」（落选容器的数据始终保留、不被删除，版本差异不阻断迁移）。
func (s *SecretdataFS) AuditDuplicateContainers(ctx context.Context) ([]DupContainerConflict, error) {
	s.mu.RLock()
	groups := make([]dupContainerGroup, len(s.dupGroups))
	copy(groups, s.dupGroups)
	s.mu.RUnlock()
	if len(groups) == 0 {
		return nil, nil
	}
	out := make([]DupContainerConflict, 0, len(groups))
	for _, g := range groups {
		c, err := s.auditOneGroup(ctx, g)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// auditOneGroup 审计单个重复容器组（拆出以控认知复杂度）。
func (s *SecretdataFS) auditOneGroup(ctx context.Context, g dupContainerGroup) (DupContainerConflict, error) {
	c := DupContainerConflict{
		Rel: g.rel, Canonical: g.canonical, Others: g.others,
		OtherItems: make(map[string][]string, len(g.others)),
	}
	items, err := s.containerEntries(ctx, g.canonical)
	if err != nil {
		return c, fmt.Errorf("secretdata: 审计权威容器 %s 失败: %w", g.canonical, err)
	}
	c.CanonicalItems = items
	have, herr := s.containerLogicalFiles(ctx, g.canonical)
	if herr != nil {
		// 权威容器自身不可读 ⇒ 无法比对 ⇒ 保守判争议（不静默放过）
		c.Conflicted = true
		c.Details = append(c.Details, fmt.Sprintf("权威容器 %s 内容不可读（无法比对）: %v", g.canonical, herr))
	}
	for _, o := range g.others {
		oitems, oerr := s.containerEntries(ctx, o)
		if oerr != nil {
			return c, fmt.Errorf("secretdata: 审计落选容器 %s 失败: %w", o, oerr)
		}
		c.OtherItems[o] = oitems
		files, ferr := s.containerLogicalFiles(ctx, o)
		if ferr != nil {
			c.Conflicted = true
			c.Details = append(c.Details, fmt.Sprintf("落选容器 %s 内容不可读（无法比对，需人工确认）: %v", o, ferr))
			continue
		}
		extra := missingFrom(have, keysOf(files))
		if len(extra) > 0 {
			c.Conflicted = true
			c.Details = append(c.Details, fmt.Sprintf("落选容器 %s 含权威容器没有的**文件** %d 项: %v",
				o, len(extra), trimList(extra, 5)))
		}
		// 物理条目差异只作**人工排查参考**（不参与判据；子容器名随机属正常）
		c.Details = append(c.Details, fmt.Sprintf(
			"落选容器 %s 物理条目 %d 项（权威 %d 项；子容器名随机属正常，仅供排查）",
			o, len(oitems), len(items)))
	}
	return c, nil
}

// keysOf 返回集合的键（用于差集比对；顺序由调用方排序/截断）。
func keysOf(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// containerLogicalFiles 递归收集容器子树内全部文件的**逻辑路径**（相对容器根）集合：
// 目录段取自各子容器 dir meta 的 `Name`，文件名取自文件 meta 的 `Original.Name`。
//
// 为什么用「逻辑路径」而不是「物理条目名」（批次 16 P1-5）：历史**子容器名是随机**的（正是本
// 机制要治理的问题本身）⇒ 按物理名比对时「含 ≥2 子容器的重复组」必然判争议、永久跳过迁移。
// 为什么还要带**目录段**（修复轮 F5）：只用 basename 时「不同子目录下的同名文件」会互相掩盖
// ⇒ 漏报真实的内容差异。
func (s *SecretdataFS) containerLogicalFiles(ctx context.Context, root string) (map[string]struct{}, error) {
	return s.collectLogicalFiles(ctx, root, "", 0)
}

// collectLogicalFiles 递归收集逻辑路径集合（logicalPrefix = 当前容器的逻辑路径前缀）。
func (s *SecretdataFS) collectLogicalFiles(ctx context.Context, container, logicalPrefix string, depth int) (map[string]struct{}, error) {
	if depth > maxContainerDepth {
		return nil, fmt.Errorf("secretdata: 容器树递归超过深度上限 %d（容器 %q）", maxContainerDepth, container)
	}
	ents, err := s.listInner(ctx, container)
	if err != nil {
		return nil, fmt.Errorf("列举容器 %q 失败: %w", container, err)
	}
	out, subs, cerr := s.collectContainerLocalFiles(ctx, container, ents, logicalPrefix)
	if cerr != nil {
		return nil, cerr
	}
	for _, sub := range subs {
		subFiles, serr := s.collectSubContainerLogicalFiles(ctx, container, sub, logicalPrefix, depth)
		if serr != nil {
			return nil, serr
		}
		for k := range subFiles {
			out[k] = struct{}{}
		}
	}
	return out, nil
}

// collectContainerLocalFiles 处理**单个容器自身**的条目：返回「逻辑文件路径集合」与「子容器名列表」。
func (s *SecretdataFS) collectContainerLocalFiles(ctx context.Context, container string,
	ents []syncpkg.Entry, logicalPrefix string) (map[string]struct{}, []string, error) {
	out := map[string]struct{}{}
	var subs []string
	for _, e := range ents {
		if e.IsDir {
			subs = append(subs, e.Name)
			continue
		}
		if shardseal.ClassifyName(e.Name) != shardseal.KindFileMeta {
			continue
		}
		name, merr := s.logicalFileName(ctx, path.Join(container, e.Name))
		if merr != nil {
			return nil, nil, merr
		}
		if name != "" {
			out[path.Join(logicalPrefix, name)] = struct{}{}
		}
	}
	return out, subs, nil
}

// logicalFileName 解密单个文件 meta 并返回其**逻辑文件名**（不可读 ⇒ error）。
func (s *SecretdataFS) logicalFileName(ctx context.Context, blobKey string) (string, error) {
	mm, _, merr := s.readFileMetaFast(ctx, blobKey)
	if merr != nil {
		return "", fmt.Errorf("解密文件 meta %q 失败: %w", blobKey, merr)
	}
	if mm == nil {
		return "", nil
	}
	return mm.Original.Name, nil
}

// collectSubContainerLogicalFiles 读取子容器的**目录 meta 逻辑名**后递归收集其逻辑文件路径。
func (s *SecretdataFS) collectSubContainerLogicalFiles(ctx context.Context, parentContainer, sub,
	logicalPrefix string, depth int) (map[string]struct{}, error) {
	subC := path.Join(parentContainer, sub)
	dm, _, _, found, derr := s.scanContainerDirMeta(ctx, subC)
	if derr != nil {
		return nil, fmt.Errorf("读取子容器 %q 目录 meta 失败: %w", subC, derr)
	}
	if !found || dm == nil {
		return nil, fmt.Errorf("子容器 %q 缺少可解密的目录 meta", subC)
	}
	return s.collectLogicalFiles(ctx, subC, path.Join(logicalPrefix, dm.Name), depth+1)
}

// missingFrom 返回 items 中不在 have 里的元素（顺序保持）。
func missingFrom(have map[string]struct{}, items []string) []string {
	var extra []string
	for _, it := range items {
		if _, ok := have[it]; !ok {
			extra = append(extra, it)
		}
	}
	return extra
}

// containerEntries 列出容器目录的直接条目名（排序；不含子项内部）。
func (s *SecretdataFS) containerEntries(ctx context.Context, container string) ([]string, error) {
	ents, err := s.inner.ListDir(ctx, container)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		name := e.Name
		if name == "" {
			name = path.Base(strings.TrimSuffix(e.Path, "/"))
		}
		if name != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// trimList 截断列表用于日志（避免超长输出）。
func trimList(in []string, n int) []string {
	if len(in) <= n {
		return in
	}
	return append(append([]string{}, in[:n]...), fmt.Sprintf("…共 %d 项", len(in)))
}

// pickCanonicalContainer 在同一逻辑路径的多个容器中确定**权威者**（确定性，可复现）。
//
// 判据优先级（2026-11-06 实测校准）：
//  1. **子容器数量多**——数据更全，这是最强判据：实测「写子目录**不会**更新父容器 meta」
//     ⇒ 父 meta 的 mtime 在重复容器场景下**常常相同**（复制/并发创建），仅靠 mtime 会
//     选错 ⇒ 选到子容器不在其下的那个 ⇒ 子容器校验失败 ⇒ 卷仍然起不来；
//  2. 目录 meta mtime 新者优先（同子容器数时）；
//  3. DirID 字典序（稳定，避免扫描顺序影响结果）。
func pickCanonicalContainer(scans []dirScan, idxs []int) int {
	subs := subContainerCounts(scans)
	best := idxs[0]
	for _, i := range idxs[1:] {
		if containerScoreOf(scans, subs, i).betterThan(containerScoreOf(scans, subs, best)) {
			best = i
		}
	}
	return best
}

// containerScore 是权威性排序键（逐项比较，越大越权威）。
type containerScore struct {
	subs     int   // 物理子容器数（数据完整性代理指标）
	hasFiles bool  // **含文件 meta**（2026-11-07 新增：空容器 vs 有数据容器，必须后者胜）
	mtime    int64 // 目录 meta mtime（纳秒）
	dirID    string
}

// betterThan 报告 a 是否比 b 更权威（子容器数 → **有文件** → mtime → DirID）。
//
// **`hasFiles` 必须在 mtime 之前**（2026-11-07 实测缺陷）：重复容器常由「复制目录 meta」形成，
// 两者的 mtime 与 DirID **完全相同**（同一个 meta），仅靠它们会按扫描顺序任选 ⇒ 可能选中
// **空容器**为权威、把**有数据的容器**当落选（数据虽保留不删，但**不加载** ⇒ 用户看不到文件）。
func (a containerScore) betterThan(b containerScore) bool {
	if a.subs != b.subs {
		return a.subs > b.subs
	}
	if a.hasFiles != b.hasFiles {
		return a.hasFiles
	}
	if a.mtime != b.mtime {
		return a.mtime > b.mtime
	}
	return a.dirID < b.dirID
}

// containerScoreOf 计算单个候选的排序键。
func containerScoreOf(scans []dirScan, subs map[string]int, i int) containerScore {
	return containerScore{
		subs:     subs[scans[i].container],
		hasFiles: scans[i].hasFiles,
		mtime:    dirMetaMTime(scans[i].dm.MTime),
		dirID:    scans[i].dm.DirID,
	}
}

// subContainerCounts 统计每个容器物理直接子项（容器）数量。
func subContainerCounts(scans []dirScan) map[string]int {
	counts := make(map[string]int, len(scans))
	for i := range scans {
		counts[parentDirOf(scans[i].container)]++
	}
	return counts
}

// loadAllFileMetas Phase 3：各容器文件 meta 并行解密登记索引。
func loadAllFileMetas(ctx context.Context, s *SecretdataFS, res []dirRes) error {
	var wg sync.WaitGroup
	errs := make([]error, len(res))
	for i, r := range res {
		if !r.ok {
			continue
		}
		wg.Add(1)
		go func(i int, r dirRes) {
			defer wg.Done()
			errs[i] = s.loadContainerFileMetas(ctx, r.container, r.rel)
		}(i, r)
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// scanContainerDirMeta 定位容器目录 meta 并解密（旧格式 fail-closed）。返回
// (dirMeta, 容器是否含文件 meta, 是否找到可解析目录 meta)。目录 meta 缺失/损坏/旧格式
// → dm=nil；含文件 meta 时记日志（fail-closed：不压平到根，避免跨容器同名遮蔽，F-1）。
func (s *SecretdataFS) scanContainerDirMeta(ctx context.Context, container string) (*dirMeta, int64, bool, bool, error) {
	inner, err := s.listInner(ctx, container)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, os.ErrNotExist) {
			// 容器在扫描与列目录之间消失（并发删除/GC）⇒ 视为不存在，不算"不完整视图"。
			return nil, 0, false, false, nil
		}
		// **容器级列目录失败必须 fail-closed**（独立审核 P2，2026-10-18）：此前静默 return ⇒
		// 该容器**全部文件**不进索引（用户看到"文件消失"）且**零日志**；更危险的是 GC 复用内存
		// 索引（gcMarkIndex）⇒ 会把缺失的 meta 当孤儿**清扫**（数据丢失），另有 BaseVersion 只
		// 基于残余索引 ⇒ 重启后 resolveSameRelConflict 可能把新上传内容换回旧内容（内容回滚）。
		// 与本文件既有原则一致：「挂载失败比静默空视图安全」（见 loadIndex 首层 ListDir 注释）。
		return nil, 0, false, false,
			fmt.Errorf("secretdata: 列容器 %q 失败（拒绝不完整视图挂载）: %w", container, err)
	}
	hasFiles := hasFileMeta(inner)
	if dm, blobLen, found := scanContainerDirMetaBlob(ctx, s, container, inner, hasFiles); found {
		return dm, blobLen, hasFiles, true, nil
	}
	if hasFiles {
		slog.Warn("secretdata: 容器缺少可解析目录 meta，跳过恢复其中文件（fail-closed）",
			"container", container)
	}
	return nil, 0, hasFiles, false, nil
}

// scanContainerDirMetaBlob 定位并解密容器内目录 meta（旧格式 fail-closed 判定明确并专用
// 日志，不落通用缺 meta 日志——M-6 双日志噪点）。返回 (dirMeta, 是否找到可解析目录 meta)。
// dirMetaCand 是容器内的一个**可解密**目录 meta 候选（多候选取最新时间，见 scanContainerDirMetaBlob）。
type dirMetaCand struct {
	dm    *dirMeta
	name  string
	size  int64
	mtime int64
}
