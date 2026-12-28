// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// ---- 重命名族域操作（rename）----
//
// 命名说明：域操作 RenameFile，HTTP 处理器 Rename（批量族 BatchRename 在 P2-c 收敛到本方法）。

// RenameFileInput 是重命名的领域入参。**不含任何 HTTP 类型**。
type RenameFileInput struct {
	// Owner 是操作主体（空 → anonymous，本方法内归一）。
	Owner string
	// From / To 是用户可见相对路径（原始值；本方法内校验，非法 → 400）。
	From string
	To   string
	// ExpectedChecksum 是客户端声明的源文件 SHA-256（**文件必填**，不符即拒绝；
	// **目录重命名不需要**——目录没有单一校验和，其安全由「目标不存在 409 + 原子改名」承担）。
	ExpectedChecksum string
	// SkipChecksumVerify 为 true 时不要求也不比对 ExpectedChecksum（协议面 MOVE 无 checksum 语义；
	// 安全由「同 rel 文件锁 + 目标不存在门禁 + 原子改名」承担）。
	SkipChecksumVerify bool
	// ExplicitVol 是 `?volume=` 显式卷（空 = 按 owner 卷视图定位源）。
	ExplicitVol string
	// Origin 是调用来源标记（"" = 单条 API；auditOriginBatch = 批量族），只影响审计行的
	// 来源标记，不改变任何响应语义。
	Origin string
	// Force=true 显式允许**覆盖已存在的目标**（`mv -f`，默认 false ⇒ 目标存在 409）。
	//
	// 覆盖前会清理目标 rel 上属于**旧文件**的衍生数据：tags（`meta/user/<rel>.tags`）与
	// version（`version/<owner>/<rel>/`）都按 rel 键存储，否则会被新文件"继承"（看起来像
	// 复制来的文件带着上一个文件的标签与历史版本）。checksum 台账 / meta sidecar 随 rename
	// 自然刷新，无需单独处理。
	Force bool
}

// RenameFileResult 是重命名的领域结果。
type RenameFileResult struct {
	// From / To 是**校验后**的用户可见路径（调用方据此组文案）。
	From string
	To   string
	// Checksum 是成功时回显的客户端 checksum；「同源同目标」分支留空（历史契约：该分支不携带 checksum）。
	Checksum string
	// Message 是面向客户端的成功文案（由域侧给出，两条成功路径文案不同）。
	Message string
	// NoOp 表示「源与目标相同，无需移动」的短路成功：此时 Message 即历史专属文案，
	// 调用方应**原样透传**（批量族也不再改写为「重命名成功」）。
	NoOp bool
	// Outcome 是机器可判定的结果：`renamed`（真的改名了）/ `unchanged`（源=目标，什么都没做）。
	//
	// 为什么必须有（2026-12-04，与 upload/mkdir 同一类）：此前只有中文 Message 区分这两种
	// 成功，客户端/UI 只能解析文案。**注意**：`force=true` 覆盖已存在目标这一情形目前仍为
	// `renamed`（未细分为 replaced）—— 不提供没被区分出来的值。
	Outcome string
}

// 重命名结果语义（机器可判定）。
const (
	RenameOutcomeRenamed   = "renamed"
	RenameOutcomeUnchanged = "unchanged"
)

// RenameFile 在源文件所在 home 卷内完成重命名（同卷移动；跨卷移动走 move API）。
//
// 执行顺序（与既有处理器逐字一致，勿重排——顺序本身是不变量）：
//  1. 路径校验（空 from/to → 400；pathguard 非法 → 400）
//  2. 同源同目标 → 直接成功（**在校验 checksum 之前**短路，且不回显 checksum）
//  3. checksum 头缺失 → 400
//  4. 租户 / UserRel 解析失败 → 400
//  5. 跨卷定位 home：显式卷未命中 / 默认卷被 ACL 排除 → 404（fail-closed，AD-6）
//  6. AD-4 唯一性：目标 rel 已在其它卷存在 → 409
//  7. renameInHome：源存在 → 目标不存在 → checksum 门禁 → 建父目录 → 配额转移 → 原子改名
//
// 失败一律以 *HTTPError 表达（状态码与文案即对外契约）。
func (s *Service) RenameFile(ctx context.Context, input RenameFileInput) (RenameFileResult, error) {
	logger := s.rt.logger()

	from, to, err := validateRenamePaths(input.From, input.To)
	if err != nil {
		return RenameFileResult{}, err
	}
	if from == to {
		return RenameFileResult{From: from, To: to, Message: "源与目标相同，无需移动", NoOp: true,
			Outcome: RenameOutcomeUnchanged}, nil
	}
	owner := normalizeOwner(input.Owner)
	fromRel, toRel, tnt, ok := s.resolveRenamePaths(owner, from, to)
	if !ok || tnt == nil || tnt.Root() == nil {
		return RenameFileResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath, Reason: reasonPathInvalid}
	}

	// 文件级互斥（与单次上传 / 删除 / 跨卷 move / 分块 complete 共用同一 rel 锁池）：
	// 「目标不存在检查 → 原子改名」是两步，中间是 TOCTOU 窗口——并发写入者可在窗口内创建
	// 目标，随后 `Rename` 会**静默覆盖**它（POSIX 替换语义）⇒ 数据丢失，且「目标路径已存在」
	// 的 409 门禁被绕过。同理源侧被持锁（该路径正在上传）时改名会搬走半成品。
	// 两把锁均**非阻塞**取（Acquire）⇒ 与其它单锁路径无死锁风险；归一化后 from/to 键相同
	// 时只取一把（避免自冲突）。
	release, locked := s.acquireRenameLocks(ctx, logger, owner, fromRel, toRel, from, to)
	if !locked {
		return RenameFileResult{}, &HTTPError{Status: http.StatusConflict, Message: errMsgRenameBusy}
	}
	defer release()

	// 跨卷定位源 home（任务 5）：文件可能因换卷落在非默认卷，rename 在 home 卷内完成
	// （同卷；跨卷移动走 T6 move API）。带显式 ?volume= 只在指定卷定位源（不在 → 404）。
	// 全视图未命中仅当默认卷对 owner 授权才回落默认租户；默认卷被 ACL 排除时不得回落
	// （ACL bypass，AD-6）。语义见 resolveRenameHome。
	home, rerr := s.resolveRenameTarget(ctx, owner, from, to, fromRel, toRel, input, tnt)
	if rerr != nil {
		return RenameFileResult{}, rerr
	}
	if home.done {
		return home.res, nil // 目录改名或外部卷改名已裁决
	}
	homeVol, root := home.volName, home.root

	// **目录重命名**：目录没有单一 checksum，且允许同名目录跨卷并存（与 rmdir 同口径）
	// ⇒ 不走 checksum 门禁与 AD-4 唯一性，改走 renameDirInHome（整棵子树 + meta 子树 +
	// 台账前缀）。判定放在 checksum 门禁之前，避免目录被「缺少 X-File-Checksum」拒绝。
	if s.isDirAt(root, fromRel) {
		return s.renameDirectory(ctx, owner, homeVol, root, from, to, fromRel, toRel, input.Origin)
	}

	// 文件：checksum 门禁（目录分支已在上方返回）。
	if !input.SkipChecksumVerify && input.ExpectedChecksum == "" {
		return RenameFileResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgMissingChecksum, Reason: reasonChecksumMissing}
	}

	if input.ExplicitVol == "" {
		if aerr := s.rejectAmbiguousVolumeTarget(ctx, owner, fromRel, from); aerr != nil {
			return RenameFileResult{}, aerr
		}
	}

	if dstErr := s.rejectRenameDestOnOtherVolume(owner, toRel, homeVol); dstErr != nil {
		return RenameFileResult{}, dstErr
	}
	return s.renameFileInHome(ctx, renameHomeArgs{
		owner:            owner,
		root:             root,
		volName:          homeVol,
		fromRel:          fromRel,
		toRel:            toRel,
		from:             from,
		to:               to,
		expectedChecksum: input.ExpectedChecksum,
		skipChecksum:     input.SkipChecksumVerify,
		explicitVol:      input.ExplicitVol,
		origin:           input.Origin,
		force:            input.Force,
		logger:           logger,
	})
}

// renameFileInHome 执行文件重命名（RenameFile 的文件分支尾段，独立成函数控制复杂度）。
func (s *Service) renameFileInHome(ctx context.Context, a renameHomeArgs) (RenameFileResult, error) {
	input := RenameFileInput{
		ExpectedChecksum: a.expectedChecksum, Origin: a.origin,
		SkipChecksumVerify: a.skipChecksum, ExplicitVol: a.explicitVol, Force: a.force,
	}
	owner := a.owner
	from, to := a.from, a.to
	logger := a.logger
	if renErr := s.renameInHome(ctx, a); renErr != nil {
		// **外部卷兜底（2026-10-27 修复）**：无显式卷时 resolveRenameHome 会**回落默认租户**
		// （err=nil）而不是报 404 ⇒ 外部卷文件走 renameInHome（本地）恒「源文件不存在」，
		// **永远到不了 renameExternalVolume**（单条带 ?volume= 才能命中，因为 explicitVol≠""
		// 时 resolveRenameHome 才返回 404 → locErr → 转外部）。批量族（batch/rename，无 volume）
		// 因此对 secretdata/网盘等外部卷恒失败。此处对齐删除路径的兜底口径：
		// **本地重命名失败 → 若外部卷候选存在，转外部接缝再试**（幂等：外部仍无则原错误上抛）。
		if handled, res, extErr := s.renameExternalVolume(ctx, owner, from, to, input); handled || extErr != nil {
			return res, extErr
		}
		return RenameFileResult{}, renErr
	}

	s.rt.recordFileAudit(ctx, "rename", from, auditResultSuccess, "to="+to)
	logger.InfoContext(ctx, "文件已重命名", "from", from, "to", to, "checksum", input.ExpectedChecksum)
	// 文件变更事件：rename 成功（rel = to 目标路径；from 由事件内容表达）。
	s.rt.publishFileEvent(EventRename, normalizeOwner(owner), to, 0)
	return RenameFileResult{
		From:     from,
		To:       to,
		Checksum: input.ExpectedChecksum,
		Outcome:  RenameOutcomeRenamed,
		Message:  fmt.Sprintf("文件已重命名: %s -> %s", from, to),
	}, nil
}

// externalDirRenamer 是外部卷目录改名的可选能力接口（externalops.Service 实现）；
// 未实现时保持旧行为（外部卷目录 rename → 400 缺 checksum）。
type externalDirRenamer interface {
	ExternalRenameDir(ctx context.Context, owner, volName, fromRemote, toRemote string) (bool, error)
}

// renameExternalDir 尝试把外部卷上的目录改名（源不是目录/未装配 ⇒ false 回落既有流程）。
func (s *Service) renameExternalDir(ctx context.Context, owner, from, to string,
	input RenameFileInput) (bool, RenameFileResult, error) {
	ops := s.rt.externalVolOps()
	if ops == nil {
		return false, RenameFileResult{}, nil
	}
	dr, ok := ops.(externalDirRenamer)
	if !ok {
		return false, RenameFileResult{}, nil
	}
	for _, name := range s.externalCandidateVolumes(owner, input.ExplicitVol) {
		handled, err := dr.ExternalRenameDir(ctx, owner, name, from, to)
		if !handled {
			continue
		}
		if err != nil {
			return true, RenameFileResult{}, err
		}
		s.auditRename(ctx, from, to, input.Origin, auditResultSuccess, "目录已重命名（外部卷="+name+"）")
		s.rt.publishFileEvent(EventRename, owner, to, 0)
		s.rt.logger().InfoContext(ctx, "外部卷目录已重命名", "volume", name, "from", from, "to", to)
		return true, RenameFileResult{From: from, To: to, Outcome: RenameOutcomeRenamed,
			Message: fmt.Sprintf("目录已重命名: %s -> %s", from, to)}, nil
	}
	return false, RenameFileResult{}, nil
}

// renameExternalVolume 在**外部卷内**完成重命名（本地定位未命中时调用；同卷语义）。
// 返回 handled=true 表示已由外部卷分支裁决（成功或失败都算），调用方不再走本地路径；
// handled=false 表示无外部候选/候选都未命中 → 调用方回落既有 404 语义。
//
// 与 deleteExternalVolume 同款：显式 ?volume= 只试该卷；未指定则遍历 owner 可见外部卷，
// 命中即终结（避免为每次本地重命名触达远端）。
func (s *Service) renameExternalVolume(ctx context.Context, owner, from, to string, input RenameFileInput) (bool, RenameFileResult, error) {
	ops := s.rt.externalVolOps()
	if ops == nil {
		return false, RenameFileResult{}, nil // 未装配接缝：零回归
	}
	vols := s.externalCandidateVolumes(owner, input.ExplicitVol)
	if len(vols) == 0 {
		return false, RenameFileResult{}, nil // 非外部卷 / 未授权 → 交本地流程
	}
	for _, name := range vols {
		// 改名可能**改变物理足迹**：secretdata 改名只重写 meta blob（文件名只在 meta 内），而 meta
		// pad 随机（[base, 2·base)，默认 1–2MB）⇒ 每次改名物理 ±1MB。故按**前后实测差**调整配额
		// （源释放 + 目标结算 + 卷池差分），否则账本与磁盘漂移（少记 = 幽灵占用/假 507）。
		before, hasBefore := s.physChargeFor(name, owner, from)
		toRes, resErr := s.reserveExternalRenameTarget(ctx, ops, owner, name, from, to)
		if resErr != nil {
			return true, RenameFileResult{}, resErr
		}
		renamed, rerr := callExternalRename(ops, ctx, owner, name, from, to, input.ExpectedChecksum, input.Force)
		if rerr != nil {
			releaseReservation(toRes)
			return true, RenameFileResult{}, rerr
		}
		if !renamed {
			releaseReservation(toRes)
			continue
		}
		s.settleExternalRenameQuota(owner, name, from, to, before, hasBefore, toRes)
		s.rt.recordFileAudit(ctx, "rename", from, auditResultSuccess, "to="+to+" 外部卷="+name)
		s.rt.publishFileEvent(EventRename, owner, to, 0)
		s.rt.logger().InfoContext(ctx, "外部卷文件已重命名", "volume", name, "from", from, "to", to)
		return true, RenameFileResult{
			From: from, To: to, Checksum: input.ExpectedChecksum,
			Outcome: RenameOutcomeRenamed,
			Message: fmt.Sprintf("文件已重命名: %s -> %s", from, to),
		}, nil
	}
	if input.ExplicitVol == "" {
		return false, RenameFileResult{}, nil // 未指定卷且候选都未命中 → 回落本地兜底语义
	}
	return true, RenameFileResult{}, &HTTPError{Status: http.StatusNotFound, Message: errMsgSrcNotExist}
}

// callExternalRename 优先使用可选 force 能力（供外部卷 mv -f 覆盖目标）；未实现时回落普通改名。
func callExternalRename(ops ExternalVolumeOps, ctx context.Context, owner, name, from, to, checksum string, force bool) (bool, error) {
	if force {
		if rf, ok := ops.(interface {
			ExternalRenameForce(context.Context, string, string, string, string, string, bool) (bool, error)
		}); ok {
			return rf.ExternalRenameForce(ctx, owner, name, from, to, checksum, true)
		}
	}
	return ops.ExternalRename(ctx, owner, name, from, to, checksum)
}

// reserveExternalRenameTarget 为外部卷改名**预占目标配额**（按逻辑大小的物理上界；结算按改名后
// 实测收敛，多预留自动归还）。无能力/无配额/取不到逻辑大小 ⇒ nil（零回归）。
func (s *Service) reserveExternalRenameTarget(ctx context.Context, ops ExternalVolumeOps, owner, volName, from, to string) (*quota.Reservation, error) {
	if s.rt.phys == nil || ops == nil {
		return nil, nil
	}
	logical, _, serr := ops.ExternalStat(ctx, owner, volName, from)
	if serr != nil || logical <= 0 {
		return nil, nil
	}
	toRel, ok := s.renameRel(owner, to)
	if !ok {
		return nil, nil
	}
	sc := s.rt.quotaScope(owner, toRel)
	if sc == nil {
		return nil, nil
	}
	res, rerr := sc.WaitReserve(ctx, s.rt.phys.PhysBound(owner, volName, logical), s.rt.waitTimeout())
	if rerr != nil {
		return nil, &HTTPError{Status: http.StatusInsufficientStorage, Message: errMsgStorageQuotaExceeded}
	}
	return res, nil
}

// settleExternalRenameQuota 按改名**前后实测足迹**调整配额：目标按改名后实测结算（预留转正，多退），
// 源按改名前进账释放，卷池按差分调整（同一对象的物理变化必须双向反映）。
// 实测不可用（能力缺失/对象已不可见）⇒ 保持既有行为（不动账），避免半程记账。
func (s *Service) settleExternalRenameQuota(owner, volName, from, to string, before int64, hasBefore bool, toRes *quota.Reservation) {
	after, hasAfter := s.physChargeFor(volName, owner, to)
	if !hasBefore || !hasAfter {
		releaseReservation(toRes)
		return
	}
	if toRes != nil {
		toRes.Commit(after)
	}
	if fromRel, ok := s.renameRel(owner, from); ok {
		if sc := s.rt.quotaScope(owner, fromRel); sc != nil {
			sc.ReleaseUsage(before)
		}
	}
	if s.rt.volSet() != nil && volName != "" {
		if pool := s.volPool(owner, volName); pool != nil && after != before {
			pool.Adjust(before, after)
		}
	}
}

// renameRel 把用户可见路径映射为配额键（owner 桶相对 rel）。
func (s *Service) renameRel(owner, remotePath string) (string, bool) {
	tnt := s.rt.tenantOf(owner)
	if tnt == nil {
		return "", false
	}
	return tnt.UserRel(remotePath)
}

// releaseReservation 归还预留（nil 安全；Commit/Release 二选一，Reservation 原子至多一次）。
func releaseReservation(res *quota.Reservation) {
	if res != nil {
		res.Release()
	}
}

// validateRenamePaths 校验 from/to 并返回**校验后**的路径（失败以 *HTTPError{400} 表达）。
// 三类文案与既有 parseRenameParams 逐字一致。
func validateRenamePaths(from, to string) (string, string, error) {
	if from == "" || to == "" {
		return "", "", &HTTPError{Status: http.StatusBadRequest, Message: "from 和 to 都不能为空"}
	}
	vFrom, err := pathguard.ValidateFilePath(from)
	if err != nil {
		return "", "", &HTTPError{Status: http.StatusBadRequest, Message: "无效的源路径"}
	}
	vTo, err := pathguard.ValidateFilePath(to)
	if err != nil {
		return "", "", &HTTPError{Status: http.StatusBadRequest, Message: "无效的目标路径"}
	}
	return vFrom, vTo, nil
}

// resolveRenamePaths 计算 from 和 to 在指定 owner 租户 user 桶下的相对路径。
// from 与 to 必须落在同一租户内（UserRel 保证 user/ 桶内）。返回租户与两条 rel。
func (s *Service) resolveRenamePaths(owner, from, to string) (fromRel, toRel string, tnt *storage.Tenant, ok bool) {
	tnt = s.rt.tenantOf(owner)
	if tnt == nil {
		return "", "", nil, false
	}
	var fok, tok bool
	fromRel, fok = tnt.UserRel(from)
	toRel, tok = tnt.UserRel(to)
	if !fok || !tok {
		return "", "", nil, false
	}
	return fromRel, toRel, tnt, true
}

// acquireRenameLocks 对 from/to 两个 rel 非阻塞取文件级互斥（归一化后相同时只取一把），
// 返回合并 release 与 locked。任一冲突已记日志并返回 (nil, false)——调用方按 409 处理。
// 释放顺序与既有双 defer 一致（先 to 后 from，LIFO）。
func (s *Service) acquireRenameLocks(ctx context.Context, logger *slog.Logger, owner, fromRel, toRel, from, to string) (func(), bool) {
	releaseFrom, locked := s.rt.fileLocks().Acquire(owner, fromRel)
	if !locked {
		logger.WarnContext(ctx, "文件正在移动/上传中，拒绝重命名", "from", from, "to", to)
		return nil, false
	}
	if toRel != fromRel {
		releaseTo, toLocked := s.rt.fileLocks().Acquire(owner, toRel)
		if !toLocked {
			releaseFrom()
			logger.WarnContext(ctx, "目标路径正在移动/上传中，拒绝重命名", "from", from, "to", to)
			return nil, false
		}
		return func() {
			releaseTo()
			releaseFrom()
		}, true
	}
	return releaseFrom, true
}

// resolveRenameHome 跨卷定位源 home 卷根（RenameFile 步骤 5）：locateForRead 命中 → 该卷
// 租户根；显式卷未命中 / 默认卷被 ACL 排除 → 404（fail-closed，AD-6）；否则回落默认租户。
func (s *Service) resolveRenameHome(ctx context.Context, owner, fromRel, explicitVol string, tnt *storage.Tenant) (string, *storage.Root, error) {
	loc, found := s.locateForRead(owner, fromRel, explicitVol)
	switch {
	case found && loc.Tenant != nil:
		return loc.VolumeName, loc.Tenant.Root(), nil
	case explicitVol != "":
		return "", nil, &HTTPError{Status: http.StatusNotFound, Message: errMsgSrcNotExist}
	case !s.defaultVolumeAllows(owner):
		return "", nil, &HTTPError{Status: http.StatusNotFound, Message: errMsgSrcNotExist}
	default:
		return "", tnt.Root(), nil
	}
}

// rejectRenameDestOnOtherVolume AD-4 唯一性：目标 rel 已在 owner 视图其它卷存在 → 409
// （目标已在同一 home 卷由 renameInHome 的 Stat 捕获）。单卷/无卷语义时 homeVol 空 → 跳过。
func (s *Service) rejectRenameDestOnOtherVolume(owner, toRel, homeVol string) error {
	if homeVol != "" && s.rt.volSet() != nil {
		if dstLoc, dstFound := s.rt.locateOwnerFile(owner, toRel); dstFound && dstLoc.VolumeName != homeVol {
			return &HTTPError{Status: http.StatusConflict, Message: errMsgDestExists}
		}
	}
	return nil
}

// releaseChargeFor 返回某对象**释放**时应扣减的字节——与结算**同源**（口径契约，见 `settleSize`/
// `prevCharge` 的注释）：**卷自报实测足迹优先**，回落调用方给出的物理尺寸。
//
// 为什么释放侧不能直接用 `Stat`/`ReadDir` 尺寸：对 **secretdata** 这类封装卷，它们只看到
// **内容容器**（不含 XOR parity、不含 pad 到 [base,2·base) 的 meta blob）⇒ 结算按足迹、释放按
// Stat ⇒ 每次操作泄漏 `(足迹 − Stat)` 的**幽灵占用**（假 507）；反向（多释放）则配额虚低 ⇒
// 超限写入通过。两条都是静默错，故统一收口到本函数。
func (s *Service) releaseChargeFor(volName, owner, remotePath string, fallback int64) int64 {
	if n, ok := s.physChargeFor(volName, owner, remotePath); ok {
		return n
	}
	return fallback
}

// renameTarget 是 resolveRenameTarget 的结果：done=true 表示已由目录/外部卷分支裁决完成。
type renameTarget struct {
	volName string
	root    *storage.Root
	done    bool
	res     RenameFileResult
}

// resolveRenameTarget 定位重命名的源（home 卷 root），并在定位失败时按序尝试：
// ① 目录（无 checksum，先在显式卷/默认卷找）→ 直接完成目录改名；② 缺 checksum → 400（参数
// 校验先于存在性）；③ 外部卷接缝；④ 原定位错误。
func (s *Service) resolveRenameTarget(ctx context.Context, owner, from, to, fromRel, toRel string,
	input RenameFileInput, tnt *storage.Tenant) (renameTarget, error) {
	homeVol, root, locErr := s.resolveRenameHome(ctx, owner, fromRel, input.ExplicitVol, tnt)
	if locErr == nil {
		return renameTarget{volName: homeVol, root: root}, nil
	}
	if dr, dv, isDir := s.resolveDirRoot(owner, fromRel, input.ExplicitVol, tnt); isDir {
		res, err := s.renameDirectory(ctx, owner, dv, dr, from, to, fromRel, toRel, input.Origin)
		return renameTarget{done: true, res: res}, err
	}
	if input.ExpectedChecksum == "" {
		if handled, res, derr := s.renameExternalDir(ctx, owner, from, to, input); handled {
			return renameTarget{done: true, res: res}, derr
		}
		return renameTarget{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgMissingChecksum, Reason: reasonChecksumMissing}
	}
	if handled, res, extErr := s.renameExternalVolume(ctx, owner, from, to, input); handled || extErr != nil {
		return renameTarget{done: true, res: res}, extErr
	}
	return renameTarget{}, locErr
}

// resolveDirRoot 在「跨卷定位未命中」时寻找**目录**所在的 root（目录改名不要求文件存在性）。
// 显式卷优先；否则用调用方已解析的默认租户。命中返回 (root, 卷名, true)。
func (s *Service) resolveDirRoot(owner, fromRel, explicitVol string, tnt *storage.Tenant) (*storage.Root, string, bool) {
	if explicitVol != "" {
		if t := s.rt.volumeTenant(explicitVol, owner); t != nil && t.Root() != nil && s.isDirAt(t.Root(), fromRel) {
			return t.Root(), explicitVol, true
		}
		return nil, "", false
	}
	if tnt != nil && s.isDirAt(tnt.Root(), fromRel) {
		return tnt.Root(), volumeNameForTenant(s.rt.volSet(), tnt), true
	}
	return nil, "", false
}

// renameDirectory 执行一次目录重命名并产出领域结果（RenameFile 的目录分支，独立成函数
// 以控制 RenameFile 的认知复杂度）。
func (s *Service) renameDirectory(ctx context.Context, owner, volName string, root *storage.Root,
	from, to, fromRel, toRel, origin string) (RenameFileResult, error) {
	logger := s.rt.logger()
	a := renameHomeArgs{
		owner: owner, root: root, volName: volName,
		fromRel: fromRel, toRel: toRel, from: from, to: to,
		origin: origin, logger: logger,
	}
	if err := s.renameDirInHome(ctx, a); err != nil {
		return RenameFileResult{}, err
	}
	s.auditRename(ctx, from, to, origin, auditResultSuccess, "目录已重命名")
	s.rt.publishFileEvent(EventRename, owner, to, 0)
	return RenameFileResult{From: from, To: to, Outcome: RenameOutcomeRenamed,
		Message: fmt.Sprintf("目录已重命名: %s -> %s", from, to)}, nil
}

// isDirAt 报告 rel 在给定 root 内是否为目录（不存在/错误一律 false，不改变既有错误语义）。
func (s *Service) isDirAt(root *storage.Root, rel string) bool {
	if root == nil {
		return false
	}
	info, err := root.Lstat(rel)
	return err == nil && info.IsDir()
}

// renameDirInHome 在 home 卷租户内重命名**目录**（整棵子树一起搬）。
//
// 与文件重命名的差异（都来自「目录不是单文件」这一事实）：
//   - **无 checksum 门禁**：目录没有单一 SHA-256；
//   - **不做 AD-4 跨卷唯一性**：目录允许在多个卷同名并存（rmdir 同口径），目标只要求
//     「同一 home 卷内不存在」；
//   - **必须联动**：meta sidecar 子树（`meta/<from>` → `meta/<to>`）与 checksum 台账前缀
//     （`user/<from>/` → `user/<to>/`）——否则改名后所有 sidecar 成孤儿、列表 checksum 全丢，
//     用户后续删除/分享等依赖校验和的操作恒失败；
//   - **配额按子树结算**：跨子目录改名时把子树内所有文件的占用从源 Scope 转移到目标 Scope。
func (s *Service) renameDirInHome(ctx context.Context, a renameHomeArgs) error {
	a.logger.InfoContext(ctx, "开始目录重命名", "from", a.fromRel, "to", a.toRel)
	if _, err := a.root.Lstat(a.fromRel); os.IsNotExist(err) {
		s.auditRename(ctx, a.from, "", a.origin, auditResultError, errMsgSrcNotExist)
		return &HTTPError{Status: http.StatusNotFound, Message: errMsgSrcNotExist}
	}
	if renameTargetInsideSourceDir(a.fromRel, a.toRel) {
		s.auditRename(ctx, a.from, a.to, a.origin, auditResultDenied, "不能将目录移动到自身子目录")
		return &HTTPError{Status: http.StatusBadRequest, Message: "不能将目录移动到自身子目录"}
	}
	if _, err := a.root.Lstat(a.toRel); err == nil {
		s.auditRename(ctx, a.from, a.to, a.origin, auditResultDenied, errMsgDestExists)
		return &HTTPError{Status: http.StatusConflict, Message: errMsgDestExists}
	}
	if err := a.root.MkdirAll(filepath.Dir(a.toRel), 0o755); err != nil {
		s.auditRename(ctx, a.from, a.to, a.origin, auditResultError, "创建父目录失败")
		return &HTTPError{Status: http.StatusInternalServerError, Message: errMsgCreateParentDirFailed, Reason: reasonMkdirFailed}
	}

	// 子树文件清单（配额转移按每文件**同一口径**计算；与 rmdir 释放同源）。
	var files []rmdirFileStat
	sumRootDirFiles(a.root, a.fromRel, &files)

	if err := atomicRenameRoot(a.root, a.fromRel, a.toRel); err != nil {
		s.auditRename(ctx, a.from, a.to, a.origin, auditResultError, "重命名失败")
		return &HTTPError{Status: http.StatusInternalServerError, Message: "重命名失败"}
	}

	s.renameDirMetaSubtree(a)
	s.renameDirChecksumPrefix(a, files)
	// 标签按 rel 哈希存储（无法整目录搬）⇒ 用改名前的子树清单逐文件迁移。
	s.renameDirTagFiles(a, files)
	// 目录改名同样要搬版本子树：`version/<owner>/<dirRel>/<file>/<id>` 整棵随
	// `version/<owner>/<dirRel>` 一起改名（与文件改名同一实现）。
	s.renameVersionDirs(a)
	s.transferDirQuota(ctx, a, files)
	return nil
}

// renameTargetInsideSourceDir 报告目标是否位于源目录自身子树内（目录移入自身会成环，
// 且 POSIX/远端 Rename 前的 MkdirAll 会在源目录内部留下脏父目录）。
func renameTargetInsideSourceDir(fromRel, toRel string) bool {
	from := path.Clean(strings.TrimPrefix(fromRel, "/"))
	to := path.Clean(strings.TrimPrefix(toRel, "/"))
	if from == "" || from == "." || to == from {
		return false
	}
	return strings.HasPrefix(to, from+"/")
}

// renameDirMetaSubtree 整棵搬 meta sidecar 子树（可信卷；未启用 meta 时 no-op）。
// 失败只记 Warn（不阻断主改名——与文件重命名的 meta 联动同款取舍）。
func (s *Service) renameDirMetaSubtree(a renameHomeArgs) {
	if !s.rt.fileMetaEnabled() || a.root == nil {
		return
	}
	fromMeta := meta.MetaDirPath(a.fromRel)
	toMeta := meta.MetaDirPath(a.toRel)
	if err := a.root.MkdirAll(filepath.Dir(toMeta), 0o755); err != nil {
		a.logger.Warn("目录重命名创建 meta 目标父目录失败", "meta", toMeta, "error", err)
		return
	}
	if err := a.root.Rename(fromMeta, toMeta); err != nil {
		a.logger.Warn("目录重命名联动 meta 子树失败", "from", fromMeta, "to", toMeta, "error", err)
	}
}

// renameDirChecksumPrefix 把子树内每个文件的 checksum 台账键换前缀（卷维度优先）。
func (s *Service) renameDirChecksumPrefix(a renameHomeArgs, files []rmdirFileStat) {
	cs := s.rt.checksumStore(a.owner)
	if cs == nil {
		return
	}
	fromPrefix := "user/" + a.from + "/"
	toPrefix := "user/" + a.to + "/"
	if pr, ok := cs.(checksum.PrefixRenamer); ok && a.volName != "" {
		pr.RenamePrefixInVolume(a.volName, fromPrefix, toPrefix)
		return
	}
	// 回落：旧无卷键实现（测试替身/未升级后端）→ 逐条 Rename。
	for _, f := range files {
		rel := strings.TrimPrefix(f.rel, "user/")
		checksumRename(cs, a.volName, "user/"+rel, "user/"+strings.TrimPrefix(a.to, "/")+strings.TrimPrefix(rel, a.from))
	}
}

// transferDirQuota 把子树内文件占用从源目录 Scope 转移到目标目录 Scope（同 Scope 零操作）。
// 失败只记 Error（改名已完成，配额差分由后续对账收敛）——与 rmdir 的释放口径一致。
func (s *Service) transferDirQuota(ctx context.Context, a renameHomeArgs, files []rmdirFileStat) {
	if len(files) == 0 {
		return
	}
	var total int64
	for _, f := range files {
		rel := strings.TrimPrefix(f.rel, "user/")
		total += s.releaseChargeFor(a.volName, a.owner, rel, f.size)
	}
	if total <= 0 {
		return
	}
	fromScope := s.rt.quotaScope(a.owner, a.fromRel)
	toScope := s.rt.quotaScope(a.owner, a.toRel)
	if fromScope == nil || toScope == nil || fromScope == toScope {
		return
	}
	res, err := toScope.WaitReserve(ctx, total, s.rt.waitTimeout())
	if err != nil {
		a.logger.WarnContext(ctx, "目录重命名目标配额不足（预留失败，建立对账偏差）",
			"from", a.fromRel, "to", a.toRel, "size", total, "error", err)
		return
	}
	res.Commit(total)
	fromScope.ReleaseUsage(total)
}

// renameHomeArgs 是 renameInHome 的参数集合（go:S107：参数过多时收敛为结构体）。
// 只放**领域**入参——不含 http.ResponseWriter（域方法不写响应，失败以 *HTTPError 表达）。
type renameHomeArgs struct {
	owner            string
	root             *storage.Root
	volName          string
	fromRel          string
	toRel            string
	from             string
	to               string
	expectedChecksum string
	skipChecksum     bool
	explicitVol      string
	// origin 是调用来源标记（"" = 单条 API；auditOriginBatch = 批量 API），**只**影响审计行
	// Detail 的来源标记，便于从审计里区分是哪一族触发的（历史行为：批量族带 (batch) 标记）。
	origin string
	// force 见 RenameFileInput.Force（覆盖已存在目标 + 清理目标旧衍生数据）。
	force  bool
	logger *slog.Logger
}

// auditOriginBatch 是批量族的调用来源标记（审计 Detail 里显示为「（batch）」）。
const auditOriginBatch = "batch"

// renameAuditDetail 组装重命名族审计 Detail：`base` [+「（batch）」] [+「: to=<to>」]。
//
// P2-c 归一化（原先两族各写一套、信息量不一致）：统一为「<base>[（batch）]: to=<to>」——
// 单条与批量都能看出目标路径，且仍能区分来源。`to == ""` 时不追加目标段。
func renameAuditDetail(base, to, origin string) string {
	detail := base
	if origin == auditOriginBatch {
		detail += "（batch）"
	}
	if to != "" {
		detail += ": to=" + to
	}
	return detail
}

// auditRename 是重命名族审计的**唯一出口**（文件与目录共用）。
// 为什么收口：R35-a 棘轮只减不增，重命名分支多且语义一致（都是「某路径改名被允许/拒绝/失败」），
// 每加一个分支就多一处散点会持续顶高基线。统一走本方法后，新增分支不再增加审计调用点。
func (s *Service) auditRename(ctx context.Context, from, to, origin, result, base string) {
	s.rt.recordFileAudit(ctx, "rename", from, result, renameAuditDetail(base, to, origin))
}

// clearOverwrittenDerived 清理被覆盖目标 rel 上属于**旧文件**的衍生数据（`mv -f` 专用）。
//
// 只需处理两个按 **rel 键**存储、否则会被新文件"继承"的桶：
//   - 用户标签：`meta/user/<rel>.tags`（复用 removeTagsByRel —— 标签清理唯一实现）；
//   - 版本目录：`version/<owner>/<rel>/`（不清则旧历史变成新文件的历史）。
//
// checksum 台账与 meta sidecar 随本次 rename 自然刷新（`checksumRename` / `renameFileMeta`
// 写的正是目标 rel），故不在此处理。失败只 Warn（best-effort：最坏退化为"旧标签残留"，
// 不丢文件内容——与全仓衍生数据迁移的取舍一致）。
func (s *Service) clearOverwrittenDerived(owner, toRel string, logger *slog.Logger) {
	userRel := strings.TrimPrefix(toRel, "user/")
	s.removeTagsByRel(owner, userRel)
	for _, loc := range s.versionDirLocations(owner, userRel) {
		if loc == nil || loc.Tenant == nil || loc.Tenant.Root() == nil {
			continue
		}
		verDir, ok := loc.Tenant.FeatureRel("version", userRel)
		if !ok {
			continue
		}
		if err := loc.Tenant.Root().RemoveAll(verDir); err != nil {
			logger.Warn("覆盖写：清理目标旧版本目录失败（可能残留）",
				"owner", owner, "rel", userRel, "dir", verDir, "error", err.Error())
		}
	}
}

// renameInHome 在给定 home 卷租户内完成一次重命名（含跨子目录配额对称转移）。
//
// 返回 nil 表示成功；失败返回 *HTTPError（状态码与文案即对外契约，由调用方写响应）。
// 除响应外的副作用一律保留：审计、业务日志、checksum 台账改名、配额对称转移。
func (s *Service) renameInHome(ctx context.Context, a renameHomeArgs) error {
	a.logger.InfoContext(ctx, "开始重命名", "from", a.fromRel, "to", a.toRel)
	if _, err := a.root.Stat(a.fromRel); os.IsNotExist(err) {
		s.auditRename(ctx, a.from, "", a.origin, auditResultError, errMsgSrcNotExist)
		return &HTTPError{Status: http.StatusNotFound, Message: errMsgSrcNotExist}
	}
	// 目标不存在检查（409 门禁）。**本 Stat 与下方 Rename 之间已不是 TOCTOU 窗口**：
	// 调用方 RenameFile 在进入本函数前已对 from/to 两个 rel 取锁（FileLocks，与上传/删除/
	// 分块 complete 共用锁池），同 rel 的并发操作会先在锁上 409；本检查即锁内的权威判定。
	if _, err := a.root.Stat(a.toRel); err == nil {
		if !a.force {
			s.rt.recordFileAudit(ctx, "rename", a.from, auditResultDenied, renameAuditDetail(errMsgDestExists, a.to, a.origin))
			// 审查 I-1：必须返回非 nil 错误——原 `return err`（err 恰为 nil）让调用方误判
			// 成功并追加一条假的 success 审计行（被拒绝的 rename 记为成功，破坏审计可信度）。
			return &HTTPError{Status: http.StatusConflict, Message: errMsgDestExists}
		}
		// force（`mv -f`）：先清理目标 rel 上属于**旧文件**的衍生数据，再让
		// atomicRename 按 POSIX 替换语义覆盖。见 RenameFileInput.Force 的说明。
		s.clearOverwrittenDerived(a.owner, a.to, a.logger)
	}
	if !a.skipChecksum && !verifyFileWithChecksumRoot(a.root, a.fromRel, a.expectedChecksum) {
		s.rt.recordFileAudit(ctx, "rename", a.from, auditResultDenied, renameAuditDetail("checksum 不匹配", a.to, a.origin))
		a.logger.WarnContext(ctx, "rename checksum 校验失败", "from", a.from)
		return &HTTPError{Status: http.StatusBadRequest, Message: errMsgSrcChecksumFailed}
	}
	if err := a.root.MkdirAll(filepath.Dir(a.toRel), 0755); err != nil {
		s.rt.recordFileAudit(ctx, "rename", a.from, auditResultError, renameAuditDetail("创建父目录失败", a.to, a.origin))
		a.logger.ErrorContext(ctx, errMsgCreateParentDirFailed, "to", a.to, "error", err.Error())
		return &HTTPError{Status: http.StatusInternalServerError, Message: errMsgCreateParentDirFailed, Reason: reasonMkdirFailed}
	}
	// 配额：rename 在 user 桶内移动字节（总量不变，桶/租户级天然正确）。但跨 bucket_limits
	// 子目录时 committed 归属需对称转移——源目录键释放、目标目录键入账（子目录配额对 rename
	// 同样封顶，防止"先传受限目录外再 rename 进来"绕过）。非跨键（同目录/同键）零操作。
	// 两键相同时无需记账（释放+入账互相抵消）；装配层配额未装配（QuotaScopeFor 返回 nil）
	// 时退化为无配额记账（旧行为，仅总量正确）。
	if handled, err := s.renameWithQuotaTransfer(ctx, a); handled {
		return err
	}
	// 无配额记账路径（同键/未装配配额/源 stat 失败）：直接原子改名 + 台账/索引收尾。
	if err := atomicRenameRoot(a.root, a.fromRel, a.toRel); err != nil {
		s.rt.recordFileAudit(ctx, "rename", a.from, auditResultError, renameAuditDetail("重命名失败", a.to, a.origin))
		a.logger.ErrorContext(ctx, "重命名失败", "from", a.from, "to", a.to, "error", err.Error())
		return &HTTPError{Status: http.StatusInternalServerError, Message: "重命名失败"}
	}
	s.renameChecksumIndex(a)
	return nil
}

// renameWithQuotaTransfer 跨子目录配额对称转移路径的重命名（renameInHome 子集）：
// 源/目标 Scope 均存在且不同时，先 TryReserve 目标配额 → 原子 Rename → 目标入账 +
// 源释放。返回 (handled, err)：非跨键/未装配配额/源 stat 失败时返回 handled=false，
// 调用方走无配额原链路；handled=true 表示配额路径已完成（err 即结果错误）。
func (s *Service) renameWithQuotaTransfer(ctx context.Context, a renameHomeArgs) (bool, error) {
	fromScope := s.rt.quotaScope(a.owner, a.fromRel)
	if fromScope == nil {
		return false, nil
	}
	toScope := s.rt.quotaScope(a.owner, a.toRel)
	if toScope == nil || fromScope == toScope {
		return false, nil
	}
	srcInfo, statErr := a.root.Stat(a.fromRel)
	if statErr != nil {
		return false, nil // 源文件 stat 失败（理论不可达）：不记账，继续原链路。
	}
	size := s.releaseChargeFor(a.volName, a.owner, a.from, srcInfo.Size())
	// 目标键先 TryReserve（子目录/租户/全局逐级检查，配额不足拒绝移动避免超限），
	// 成功后再原子 Rename，最后源键 ReleaseUsage。若 Rename 失败则 Release 归还目标预留。
	toRes, err := toScope.WaitReserve(ctx, size, s.rt.waitTimeout())
	if err != nil {
		s.rt.recordFileAudit(ctx, "rename", a.from, auditResultDenied, renameAuditDetail("目标目录配额不足", a.to, a.origin))
		a.logger.WarnContext(ctx, "rename 目标目录配额不足", "from", a.fromRel, "to", a.toRel, "size", size)
		return true, &HTTPError{Status: http.StatusInsufficientStorage, Message: "目标目录配额不足"}
	}
	if err := atomicRenameRoot(a.root, a.fromRel, a.toRel); err != nil {
		toRes.Release() // Rename 失败归还目标预留（源键未动）。
		s.rt.recordFileAudit(ctx, "rename", a.from, auditResultError, renameAuditDetail("重命名失败", a.to, a.origin))
		a.logger.ErrorContext(ctx, "重命名失败", "from", a.from, "to", a.to, "error", err.Error())
		return true, &HTTPError{Status: http.StatusInternalServerError, Message: "重命名失败"}
	}
	// size 已按**与结算同源**的口径算好（卷自报足迹优先；见 releaseChargeFor）⇒
	// 预留/结算/释放三者天然同口径，不再折算。
	toRes.Commit(size)
	fromScope.ReleaseUsage(size)
	s.renameChecksumIndex(a)
	return true, nil
}

// renameChecksumIndex 重命名成功后的台账与索引改名（checksum store + 搜索索引）。
func (s *Service) renameChecksumIndex(a renameHomeArgs) {
	if cs := s.rt.checksumStore(a.owner); cs != nil {
		checksumRename(cs, a.volName, a.fromRel, a.toRel)
	}
	// 搜索索引由 Root 事件维护（`MutationRename` + `IsDir` → `applyDirRename`：删源前缀 +
	// 按磁盘重建目标子树，设计 2026-10-30 D2）——此处不再显式搬移。
	s.renameFileMeta(a)
	// 用户标签（`meta/user/<rel>.tags`，路径派生）随主文件改名（与 meta 同族），
	// 否则新名查不到标签、旧文件成孤儿（2026-12 一致性核对实测）。
	s.renameTagFile(a.root, a.logger, a.from, a.to)
	// 版本桶（`version/<owner>/<rel>/`）同样按**路径**存储 ⇒ 必须随主文件改名，
	// 否则新路径查不到历史版本（用户以为版本丢了）、旧路径版本成为孤儿（只能等
	// `versioning.retention` 按龄清理）。对**目录**改名时，本函数把整个版本子树一起搬走。
	s.renameVersionDirs(a)
}

// renameFileMeta 把可信卷的配套 `.meta` sidecar 迁到新路径（best-effort）。
//
// M4 修复：搬 meta 前先确保 meta 目标父目录存在（rename 到新目录时 meta/<新dir>
// 不存在 → 裸 Rename 失败被吞 → 孤儿 + 目标无 sidecar）；失败记 Warn（非阻断）。
// 抽成独立函数是为了让 `rel_derived_stores.tsv` 门禁能按函数名核对「登记了就必须迁移」。
func (s *Service) renameFileMeta(a renameHomeArgs) {
	if !s.rt.fileMetaEnabled() || a.root == nil {
		return
	}
	fromMeta := meta.MetaPath(a.fromRel)
	toMeta := meta.MetaPath(a.toRel)
	if dir := path.Dir(toMeta); dir != "." && dir != "" {
		if mkErr := a.root.MkdirAll(dir, 0o755); mkErr != nil {
			a.logger.Warn("重命名创建 meta 目标父目录失败", "meta", toMeta, "error", mkErr)
			return
		}
	}
	if rerr := a.root.Rename(fromMeta, toMeta); rerr != nil {
		a.logger.Warn("重命名联动 meta 失败", "from", fromMeta, "to", toMeta, "error", rerr)
	}
}

// renameTagFile 把单个文件的标签文件从旧 rel 迁到新 rel（best-effort）。
//
// 存储路径 `meta/user/<rel>.tags` 为**路径派生** ⇒ 改名只需整文件改名（与 meta 同族）。
// 先 Stat 探测：绝大多数文件未打标，探测不到即返回（不产生写放大）。
func (s *Service) renameTagFile(root *storage.Root, logger *slog.Logger, from, to string) {
	if root == nil || from == to {
		return
	}
	s.invalidateTagReadByRel(from)
	s.invalidateTagReadByRel(to)
	src := tagsStoreRel(from)
	if _, err := root.Stat(src); err != nil {
		return // 该 rel 无标签（常见路径）
	}
	dst := tagsStoreRel(to)
	if dir := filepath.Dir(dst); dir != "." && dir != "" {
		if mkErr := root.MkdirAll(dir, 0o755); mkErr != nil {
			logger.Warn("标签迁移：创建目标父目录失败", "dir", dir, "error", mkErr)
			return
		}
	}
	if rerr := root.Rename(src, dst); rerr != nil {
		logger.Warn("标签迁移失败（保留旧路径标签，不影响改名）", "from", src, "to", dst, "error", rerr)
	}
}

// renameDirTagFiles 迁移目录改名后**子树内每个文件**的标签（标签按 rel 哈希 ⇒ 不能整目录搬）。
func (s *Service) renameDirTagFiles(a renameHomeArgs, files []rmdirFileStat) {
	if len(files) == 0 {
		return
	}
	toBase := strings.TrimPrefix(a.to, "/")
	fromBase := strings.TrimPrefix(a.from, "/")
	for _, f := range files {
		rel := strings.TrimPrefix(f.rel, "user/")
		newRel := toBase + strings.TrimPrefix(rel, fromBase)
		s.renameTagFile(a.root, a.logger, rel, newRel)
	}
}

// renameVersionDirs 把旧路径的版本目录改名到新路径（best-effort）。
//
// 只在**同一租户根**内改名（`versionDirLocations` 已按 owner 视图定位；版本字节不跨卷
// 迁移——跨卷 move 保持同 rel，故版本仍可在原卷按 rel 命中）。失败只 Warn 不阻断改名：
// 最坏情况退回"版本留在旧路径"（与修复前行为一致，无新增数据丢失）。
func (s *Service) renameVersionDirs(a renameHomeArgs) {
	for _, loc := range s.versionDirLocations(a.owner, a.from) {
		s.renameOneVersionDir(loc, a)
	}
}

// renameOneVersionDir 迁移**单个卷**上的版本目录（拆出以控制认知复杂度）。
func (s *Service) renameOneVersionDir(loc *VersionLocation, a renameHomeArgs) {
	if loc == nil || loc.Tenant == nil || loc.Tenant.Root() == nil {
		return
	}
	fromVer, ok := loc.Tenant.FeatureRel("version", a.from)
	if !ok {
		return
	}
	toVer, ok := loc.Tenant.FeatureRel("version", a.to)
	if !ok {
		return
	}
	root := loc.Tenant.Root()
	if dir := path.Dir(toVer); dir != "." && dir != "" {
		if mkErr := root.MkdirAll(dir, 0o755); mkErr != nil {
			a.logger.Warn("版本目录迁移：创建目标父目录失败", "dir", dir, "error", mkErr)
			return
		}
	}
	if rerr := root.Rename(fromVer, toVer); rerr != nil {
		a.logger.Warn("版本目录迁移失败（保留旧路径版本，不影响改名）",
			"volume", loc.VolumeName, "from", fromVer, "to", toVer, "error", rerr)
	}
}
