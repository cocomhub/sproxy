// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// ---- 删除族域操作（delete）----

// DeleteFileInput 是单文件删除的领域入参。**不含任何 HTTP 类型**。
//
// 注意与 `RemoveDir` 的分工：本方法删**单个文件**（checksum 门禁 + 幂等由调用方决定语义），
// `RemoveDir` 删**目录子树**（无 checksum，逐卷删除）。
type DeleteFileInput struct {
	// Owner 是操作主体（空 → anonymous，本方法内归一）。
	Owner string
	// RemotePath 是用户可见相对路径（原始值；本方法内校验，非法 → 400）。
	RemotePath string
	// ExpectedChecksum 是客户端声明的 SHA-256（**必填**且必须匹配，不符即拒绝删除）。
	ExpectedChecksum string
	// SkipChecksumVerify 为 true 时不要求也不比对 ExpectedChecksum（协议面：S3 的 DeleteObject
	// 无 checksum 语义；此类删除的安全由「同 rel 文件锁 + （本地卷）quarantine 原子改名」承担）。
	// **单条 HTTP API / 批量族必须留 false**——它们是「先 stat 拿 checksum 再删」的语义。
	SkipChecksumVerify bool
	// ExplicitVol 是 `?volume=` 显式卷（空 = 按 owner 卷视图定位）。
	ExplicitVol string
	// AllowMissing 为 true 时「文件不存在（含默认卷被 ACL 排除而对 owner 不可见）」按**幂等
	// 成功**返回（Idempotent=true），false 时返回 404。批量族用 true（重放安全），单条 API 用 false。
	AllowMissing bool
	// chargedHint 是**内部**字段（同包使用，不对外）：删除**前**捕获的记账金额（与结算同源）。
	// 为什么必须提前捕获：删除流程先把文件 rename 到 quarantine（原路径不可测），而卷自报足迹
	// （secretdata 的 meta pad/parity）只能由**卷能力**按原路径给出 ⇒ 改名后就只剩测量值（少释放
	// ⇒ 幽灵占用）。非 0 时优先于测量值。
	chargedHint int64
	// SoftDelete 为 true 时软删：checksum 校验成功后移到 trash 桶（回收站，roadmap P2）
	// 而非删除；不释放配额（可恢复）。默认 false 零回归。
	SoftDelete bool
	// SkipFileLock 为 true 时**不取**文件级互斥。**只**给批量族用：批量语义是「逐条立即给结果、
	// 不因并发上传把整批变成 409」（历史行为，逐字保留；单条 API 必须留 false）。
	// 现状（P2-c 审计结论，2026-09-14）：**rename 族**已统一取锁——RenameFile 对 from/to
	// 两个 rel 非阻塞取锁，冲突即该条 409，批量重命名按逐条结果聚合，无需新语义；删除族仍保留本
	// 开关（批量删除继续"逐条立即给结果"）。若将来批量删除也要统一取锁，须先定 409 聚合语义。
	SkipFileLock bool
}

// DeleteFileResult 是单文件删除的领域结果。
type DeleteFileResult struct {
	// RemotePath 是**校验后**的用户可见路径。
	RemotePath string
	// Message 是面向客户端的成功文案（由域侧给出，避免调用方各自拼文案）。
	Message string
	// Idempotent 表示「文件不存在、按幂等成功返回」（仅 AllowMissing=true 时可能为 true）。
	Idempotent bool
	// Outcome 是机器可判定的删除结果：`deleted`（真的删了）/ `absent`（本来就不存在）。
	// 与 Idempotent 同源（后者保留给既有调用方），供 UI/CLI 不解析中文即可给出结论。
	Outcome string
}

// 删除结果语义（机器可判定）。
const (
	DeleteOutcomeDeleted = "deleted"
	DeleteOutcomeAbsent  = "absent"
)

// DeleteFile 删除单个文件（含 checksum 门禁、文件级互斥、跨卷定位、配额/卷池/台账释放）。
//
// 执行顺序（与既有处理器逐字一致，勿重排——顺序本身是不变量）：
//  1. 路径校验（空 / pathguard / UserRel）→ 400
//  2. checksum 头缺失 → 400（**触盘前**拒绝）
//  3. 文件级互斥（与上传/move/restore/分块 complete 共用同 rel 锁）→ 409
//  4. 跨卷定位 home 卷 → 404（显式卷未命中 / 默认卷被 ACL 排除，fail-closed）
//  5. 开 fd → Stat → checksum 校验（不符 400，**保留文件**）→ 关闭 → 删除
//  6. 释放配额占用 + 卷容量池 + checksum 台账 + 计量 + 审计
//
// 失败一律以 *HTTPError 表达（状态码与文案即对外契约）。
func (s *Service) DeleteFile(ctx context.Context, input DeleteFileInput) (DeleteFileResult, error) {
	logger := s.rt.logger()

	filename := input.RemotePath
	if filename == "" {
		return DeleteFileResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgEmptyFilename}
	}
	// owner 归一后再解析租户：与 rename / mkdir 同一键（空 owner → anonymous）。
	owner := normalizeOwner(input.Owner)
	remotePath, vErr := pathguard.ValidateFilePath(filename)
	if vErr != nil {
		return DeleteFileResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidFilename, Reason: reasonPathInvalid}
	}
	tnt0 := s.rt.tenantOf(owner)
	if tnt0 == nil {
		return DeleteFileResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidFilename, Reason: reasonPathInvalid}
	}
	rel, relOK := tnt0.UserRel(remotePath)
	if !relOK {
		return DeleteFileResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidFilename, Reason: reasonPathInvalid}
	}

	expectedChecksum := input.ExpectedChecksum
	if expectedChecksum == "" && !input.SkipChecksumVerify {
		logger.WarnContext(ctx, "X-File-Checksum 为空", "file_name", remotePath)
		return DeleteFileResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgMissingChecksum, Reason: reasonChecksumMissing}
	}

	// 跨卷定位（任务 5）：文件可能因换卷落在非默认卷。带显式 ?volume= 只在指定卷定位
	// （不在视图/卷上无此文件 → 404，fail-closed）。全视图未命中仅当默认卷对 owner 授权才
	// 回落默认租户（由 Open 产出 404/500，与单卷既有错误语义一致）；默认卷被 ACL 排除时不得
	// 回落——否则 owner 可经默认租户 Open 删除默认卷自身路径的遗留文件（ACL bypass，AD-6）。

	// 文件级互斥 + 歧义拒绝（预检失败不取锁）。
	release, derr := s.prepareDeleteExecution(ctx, input, owner, rel, remotePath)
	if derr != nil {
		return DeleteFileResult{}, derr
	}
	defer release()

	// **外部卷硬删（评审 F1）**：外部卷没有 *storage.Root，`locateDeleteTarget`/`volumeFileExists`
	// 恒未命中 ⇒ 其对象此前无任何用户可见删除入口（卷写满后一切写入恒 507 = 功能死路）。
	// 命中即在此终结（经装配层可信链：主文件 + 联动 sidecar + 卷级计数释放）。
	if handled, res, extErr := s.deleteViaExternalVolume(ctx, owner, rel, remotePath, input); handled {
		return res, extErr
	}

	homeVol, root, handled, res, locErr := s.locateDeleteTarget(ctx, owner, rel, input)
	if handled {
		return res, locErr
	}

	// ---- TOCTOU 加固（2026-09-17）：rename-to-quarantine ----
	// 原实现「基于 fd 校验 checksum → 关闭 → root.Remove(rel)」存在窗口：校验与删除之间
	// 并发写者可把 rel 替换为新文件，删除会**静默作用于替换后的新对象**（校验的是旧对象）。
	// 现改为：先把 rel 原子重命名到独立中间路径（rel + ".deleting.<nano>"），校验 quarantine
	// 内容匹配才删除——窗口内的路径替换只影响原 rel，不影响被校验/被删除的对象。
	// 与 rename 面 #259 的 quarantine 手法同源（先锁定路径归属，再校验，再动手）。
	//
	// 选择依据：atomicRenameRoot 是替换语义且重试有界（storage.Rename），quarantine 名带
	// 纳秒时间戳与同 rel 并发删除者天然隔离（两者都会先 rename，后到者 rename 失败返回错误）。
	// 删除前捕获**记账金额**（与结算同源，见 DeleteFileInput.chargedHint）：quarantine 改名之后
	// 原路径不可测，而卷自报足迹（secretdata 的 meta pad/parity）只能由卷能力按原路径给出
	// ⇒ 不改名前的这一刻是唯一能取到「与结算同额」的时机（否则释放只能回落测量值 ⇒ 少释放
	// ⇒ owner 配额与卷池永久虚高，对账矩阵实测：3MB 足迹卷硬删后仍留 ≈3MB）。
	if n, ok := s.physChargeFor(homeVol, owner, remotePath); ok {
		input.chargedHint = n
	}
	quarRel, handled, res, qErr := s.renameToDeleteQuarantine(ctx, root, rel, remotePath, input, logger)
	if handled {
		return res, qErr
	}

	// 测试接缝（仅 TOCTOU 用例注入；生产恒 nil）。hook 内按需重算路径。
	if s.deleteBeforeRemoveHook != nil {
		s.deleteBeforeRemoveHook()
	}

	// 基于 fd 校验 quarantine 内容（打开失败 → 恢复 rel 并 500）。
	info, cs, qErr := s.verifyDeleteQuarantine(ctx, root, quarRel, rel, expectedChecksum, remotePath)
	if qErr != nil {
		return DeleteFileResult{}, qErr
	}

	// checksum 匹配：删除 quarantine（原子；此时原 rel 已被并发写者占据也不受影响）。
	// 内容寻址去重（dedup.enabled）：先摘除引用计数——还有其它引用时只摘引用（inode 保留，
	// 配额不减），引用归零才真正删除 inode + 释放配额。
	f := &fileOp{ctx: ctx, root: root, owner: owner, remotePath: remotePath, logger: logger}
	return s.deleteQuarantinedFile(f, homeVol, rel, quarRel, info, cs, input)
}

// prepareDeleteExecution：未指定卷的歧义目标 fail-closed；随后按需取文件级互斥锁。
func (s *Service) prepareDeleteExecution(ctx context.Context, input DeleteFileInput, owner, rel, remotePath string) (func(), error) {
	if input.ExplicitVol == "" {
		if aerr := s.rejectAmbiguousVolumeTarget(ctx, owner, rel, remotePath); aerr != nil {
			return nil, aerr
		}
	}
	if input.SkipFileLock {
		return func() {}, nil
	}
	release, locked := s.acquireDeleteLock(ctx, owner, rel, remotePath)
	if !locked {
		return nil, &HTTPError{Status: http.StatusConflict, Message: "文件正在移动/上传中，请稍后重试"}
	}
	return release, nil
}

// acquireDeleteLock 对删除目标 rel 非阻塞取文件级互斥（与单次上传 / 跨卷 move / 版本
// restore / 分块 complete 共用同 rel 锁）。已记录冲突审计；返回 release 与 locked。
func (s *Service) acquireDeleteLock(ctx context.Context, owner, rel, remotePath string) (func(), bool) {
	release, locked := s.rt.fileLocks().Acquire(owner, rel)
	if !locked {
		s.rt.recordFileAudit(ctx, "delete", remotePath, auditResultDenied, "文件正在移动/上传中")
		return nil, false
	}
	return release, true
}

// renameToDeleteQuarantine 把 rel 原子重命名到独立 quarantine 路径（TOCTOU 加固：
// 先锁定路径归属，再校验，再动手）。原 rel 不存在时按 AllowMissing 幂等成功 / 404；
// rename 其它失败 500。返回 (quarRel, handled, result, err)——handled=true 表示已产出
// 最终结果（调用方直接返回）。
func (s *Service) renameToDeleteQuarantine(ctx context.Context, root *storage.Root, rel, remotePath string, input DeleteFileInput, logger *slog.Logger) (string, bool, DeleteFileResult, error) {
	quarRel := rel + ".deleting." + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := atomicRenameRoot(root, rel, quarRel); err != nil {
		// errors.Is 而非 os.IsNotExist：atomicRenameRoot 返回的是 fmt.Errorf 包装错误，
		// os.IsNotExist 不解包 %w 链（实测对包装错误恒 false），必须用 errors.Is。
		if errors.Is(err, os.ErrNotExist) {
			if input.AllowMissing {
				res, missErr := s.idempotentMissingDelete(ctx, remotePath)
				return "", true, res, missErr
			}
			s.rt.recordFileAudit(ctx, "delete", remotePath, auditResultError, "文件不存在")
			return "", true, DeleteFileResult{}, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
		}
		s.rt.recordFileAudit(ctx, "delete", remotePath, auditResultError, errMsgDeleteFile)
		logger.ErrorContext(ctx, errMsgDeleteFile, "file_name", remotePath, "error", err.Error())
		return "", true, DeleteFileResult{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgDeleteFile, Reason: reasonRemoveFailed}
	}
	return quarRel, false, DeleteFileResult{}, nil
}

// idempotentMissingDelete 返回「文件不存在」的**幂等成功**结果（批量族语义），并留审计行。
//
// 批量族的历史语义：删一个不存在的文件视为成功（重放安全），且**不**计删除计量（无实际删除）。
// 留审计行是 P2-c 的补充：原先批量族在这条路径上完全不写审计（单条族会写 error 行）⇒ 留白。
func (s *Service) idempotentMissingDelete(ctx context.Context, remotePath string) (DeleteFileResult, error) {
	s.rt.logger().WarnContext(ctx, "删除：文件不存在（幂等删除）", "file_name", remotePath)
	s.rt.recordFileAudit(ctx, "delete", remotePath, auditResultSuccess, "文件不存在（幂等删除）")
	return DeleteFileResult{RemotePath: remotePath, Message: "文件不存在（幂等删除）", Idempotent: true,
		Outcome: DeleteOutcomeAbsent}, nil
}

// locateDeleteTarget 跨卷定位删除目标（任务 5）：locateForRead 命中 → 用该卷租户根；
// 未命中时仅当默认卷对 owner 授权才回落默认租户（显式卷未命中 / 默认卷被 ACL 排除 →
// AllowMissing ? 幂等成功 : 404，fail-closed，AD-6）。返回 handled=true 表示已产出结果。
// deleteExternalVolume 在**外部卷**上执行硬删（评审 F1）。返回 handled=true 表示请求已被外部卷
// 分支终结（成功 / 404 / 幂等 / 错误）。
//
// 语义：
//   - 显式卷（`?volume=`）指向外部卷 → 由本分支终结（命中删、未命中 404/幂等）；
//   - 未指定卷 → 遍历 owner 视图内的外部卷，**删到才终结**；都未删到则回落本地流程
//     （默认卷可能仍有该文件，不能在此武断 404）。
//
// 「外部卷」判据 = 该卷无本地 Root（与 `volumeFileExists` 的判据同源，非类型名硬编码）。
func (s *Service) deleteExternalVolume(ctx context.Context, owner, rel, remotePath string, input DeleteFileInput) (bool, DeleteFileResult, error) {
	ops := s.rt.externalVolOps()
	if ops == nil {
		return false, DeleteFileResult{}, nil // 未装配接缝：零回归（外部卷无删除入口）
	}
	vols := s.externalCandidateVolumes(owner, input.ExplicitVol)
	if len(vols) == 0 {
		return false, DeleteFileResult{}, nil // 非外部卷 / 未授权 → 交本地流程
	}
	// **软删不得静默降级**（本项目硬规则：安全/破坏性语义要么明确支持，要么明确拒绝，禁止
	// 「条件不满足就悄悄换成另一种语义」）。回收站（trash 桶）落在**本地租户根**，外部卷（加密/
	// 远端）当前没有对应实现 ⇒ 若此处继续走硬删，用户**显式**请求 `?soft=true`（可恢复删除）却
	// 得到**不可恢复删除** = 静默数据丢失。故 fail-closed：明确拒绝并提示改硬删，**不动数据**。
	// （外部卷回收站 = 独立排期项，见 docs/designs；届时在本分支实现而不是偷偷降级。）
	if input.SoftDelete {
		// **拒绝判据必须是「该文件在外部卷上」，而不是「存在外部卷」**（2026-12-14 真机）：
		// 多卷部署（只要配了一个 baidu/加密卷）下，默认卷里的普通文件也会被无条件拒绝软删，
		// 而回收站只依赖**本地租户根** ⇒ 本地文件本可正常软删。未指定卷时先只读探测候选卷：
		// 都不持有该 rel ⇒ 交本地流程裁决（本地软删 / 404 / 幂等）。显式指向外部卷仍直接拒绝。
		if input.ExplicitVol == "" && !s.externalVolumesHoldRel(ctx, owner, vols, remotePath) {
			return false, DeleteFileResult{}, nil
		}
		return true, DeleteFileResult{}, &HTTPError{
			Status:  http.StatusBadRequest,
			Message: "外部卷暂不支持回收站删除（soft=true）：请改用硬删（不带 soft=true）",
		}
	}
	for _, name := range vols {
		deleted, derr := s.deleteExternalObject(ctx, owner, name, rel, remotePath, input.ExpectedChecksum)
		if derr != nil {
			return true, DeleteFileResult{}, derr
		}
		if !deleted {
			continue
		}
		s.rt.recordFileAudit(ctx, "delete", remotePath, auditResultSuccess, "外部卷硬删 volume="+name)
		return true, DeleteFileResult{RemotePath: remotePath, Outcome: DeleteOutcomeDeleted,
			Message: fmt.Sprintf("文件删除成功: %s", remotePath)}, nil
	}
	// 候选外部卷都未命中。
	if input.ExplicitVol == "" {
		return false, DeleteFileResult{}, nil // 未指定卷：回落本地流程兜底（幂等/404 由它裁决）
	}
	if input.AllowMissing {
		res, err := s.idempotentMissingDelete(ctx, input.RemotePath)
		return true, res, err
	}
	return true, DeleteFileResult{}, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
}

// deleteExternalObject 在外部卷 volName 上硬删 owner 的 remotePath（经装配层接缝），**成功删除
// 后**归还配额（owner 全局 Scope + 委托子池，见 releaseExternalDeleteQuota）。返回 deleted=false
// 表示对象不存在（未删除 ⇒ 不释放）。
//
// **这是「外部卷删对象」的单一实现**：delete 链路（deleteExternalVolume 遍历候选卷）与跨卷
// move 的删源（deleteMovedSource，源为外部卷）共用——两条链路删的是同一类对象，释放口径必须
// 只有一套，否则任一路径独立演化就会漏释放（幽灵占用/假 507）或重复释放（少计 ⇒ 过度准入）。
//
// charge 必须在**删除前**测量（对象删除后已不可测量）：① 卷自报实测足迹优先（secretdata 的
// parity + meta pad 无法由逻辑长度推出）；② 无足迹能力（多数外部卷：s3/webdav/baidupcs、
// 以及键空间不经足迹索引的嵌套封装卷）→ 回落实测逻辑大小——与写入侧 `settleSize` 的 ②③ 档
// 同源（无能力时写入按 written/PhysicalSize 记账），保证「释放量 == 提交量」。
//
// rel 是**用户桶相对路径**（`user/<name>`，与 owner 全局 Scope 的键空间一致）；remotePath 是
// 用户可见路径（外部卷键解析用）。两者在 delete 链路里分别来自 Tenant.UserRel 与校验后入参，
// 在 move 链路里由调用方同源派生。
func (s *Service) deleteExternalObject(ctx context.Context, owner, volName, rel, remotePath, expectedChecksum string) (bool, error) {
	ops := s.rt.externalVolOps()
	if ops == nil {
		return false, nil // 未装配接缝：未删除（调用方按「外部卷无入口」处理）
	}
	charge := int64(0)
	if n, ok := s.physChargeFor(volName, owner, remotePath); ok {
		charge = n
	} else if n, _, serr := ops.ExternalStat(ctx, owner, volName, remotePath); serr == nil && n > 0 {
		charge = n
	}
	deleted, derr := ops.ExternalDelete(ctx, owner, volName, remotePath, expectedChecksum)
	if derr != nil {
		return false, derr
	}
	if !deleted {
		return false, nil
	}
	// 释放配额（与写入侧同口径：`settleSize` 记的就是这个量）。此前外部卷删除**完全不释放**
	// ⇒ owner 配额与卷池随每次删除永久虚高（幽灵占用/假 507）。
	s.releaseExternalDeleteQuota(owner, rel, volName, charge)
	return true, nil
}

// releaseExternalDeleteQuota 释放外部卷删除后的 owner 配额。charge 是**删除前**实测/折算出的
// 记账字节，与写入侧 `settleSize` 同源（0 = 无可测字节 ⇒ 不释放）。
//
// **卷容量池不在此释放**（阶段 2 迁移）：外部卷（含封装卷）的池由 FS 层 `CapacityFS` 计数器
// 在删除时自行扣减（路由探测预留早已释放、从未提交）⇒ 域层再扣一次就是**重复释放**（把同池
// 其它文件的占用一并抹掉 ⇒ 少计 ⇒ 过度准入）。此前「委托子 Scope」需要域层例外归还，是因为其
// 占用由装配层路由提交；迁移到 `quota.NewPoolWithParent` 继承池后，封装卷池也是 FS 层计数器
// 记账，与普通外部卷同型 ⇒ 例外随之消失。
func (s *Service) releaseExternalDeleteQuota(owner, rel, _ string, charge int64) {
	if charge <= 0 {
		return
	}
	if scope := s.rt.quotaScope(owner, rel); scope != nil {
		scope.ReleaseUsage(charge)
	}
}

// deleteViaExternalVolume 是删除链路的外部卷前置：软删（隐式卷）先看本地命中——文件在本地卷
// 就直接交本地软删，**不探测外部卷**（远端 stat 可能是秒级；外部卷回收站缺失与本地文件无关）。
// 未命中/显式卷/硬删才走 deleteExternalVolume。返回 handled=true 表示已产出最终结果。
func (s *Service) deleteViaExternalVolume(ctx context.Context, owner, rel, remotePath string, input DeleteFileInput) (bool, DeleteFileResult, error) {
	if input.SoftDelete && input.ExplicitVol == "" {
		if loc, found := s.locateForRead(owner, rel, ""); found && loc.Tenant != nil {
			return false, DeleteFileResult{}, nil
		}
	}
	return s.deleteExternalVolume(ctx, owner, rel, remotePath, input)
}

// externalVolumesHoldRel 只读探测候选外部卷是否持有 remotePath（软删守卫专用，不改数据）。
//
// 大小 >= 0 且无错误 = 命中（0 字节文件是合法命中）；探测错误/不可用按未命中继续
// （软删不触远端数据，未知时最多落到本地 404，不会静默删除）。
func (s *Service) externalVolumesHoldRel(ctx context.Context, owner string, vols []string, remotePath string) bool {
	ops := s.rt.externalVolOps()
	if ops == nil {
		return false
	}
	for _, name := range vols {
		if n, _, err := ops.ExternalStat(ctx, owner, name, remotePath); err == nil && n >= 0 {
			return true
		}
	}
	return false
}

// externalCandidateVolumes 返回 owner 可见的**外部卷**名（无本地 Root ⇒ 外部）。
// explicitVol 非空时只返回该卷（非外部卷/未授权 → 空 = 交本地流程）。
func (s *Service) externalCandidateVolumes(owner, explicitVol string) []string {
	vs := s.rt.volSet()
	if vs == nil {
		return nil
	}
	if explicitVol != "" {
		v, ok := s.volByName(owner, explicitVol)
		if !ok || !v.Authorize(owner) || s.volHasLocalRoot(owner, explicitVol) {
			return nil
		}
		return []string{explicitVol}
	}
	var out []string
	for _, v := range vs.All() {
		if !v.Authorize(owner) || s.volHasLocalRoot(v.Owner, v.Name) {
			continue
		}
		out = append(out, v.Name)
	}
	return out
}

func (s *Service) locateDeleteTarget(ctx context.Context, owner, rel string, input DeleteFileInput) (homeVol string, root *storage.Root, handled bool, result DeleteFileResult, err error) {
	loc, found := s.locateForRead(owner, rel, input.ExplicitVol)
	if found && loc.Tenant != nil {
		return loc.VolumeName, loc.Tenant.Root(), false, DeleteFileResult{}, nil
	}
	// 未命中（locate 失败/未在视图）时：与旧实现一致，只有默认卷在 owner 视图内才回落
	// 默认租户（locate 的 stat 失败 → 由后续 rename 的 IsNotExist 裁决幂等/404）。
	if input.ExplicitVol != "" {
		if input.AllowMissing {
			res, err := s.idempotentMissingDelete(ctx, input.RemotePath)
			return "", nil, true, res, err
		}
		return "", nil, true, DeleteFileResult{}, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
	}
	if !s.defaultVolumeAllows(owner) {
		if input.AllowMissing {
			res, err := s.idempotentMissingDelete(ctx, input.RemotePath)
			return "", nil, true, res, err
		}
		return "", nil, true, DeleteFileResult{}, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
	}
	tnt := s.rt.tenantOf(owner)
	if tnt == nil || tnt.Root() == nil {
		return "", nil, true, DeleteFileResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	return "", tnt.Root(), false, DeleteFileResult{}, nil
}

// restoreQuarantine 把 quarantine 文件尽力还原到原 rel（删除失败/校验失败路径的回滚）。
//
// 评审 R14 C8：此前五处 `_ = atomicRenameRoot(...)` **静默吞错** ⇒ 回滚失败时用户视角「文件
// 消失」，只剩一个 `.deleting.<nano>` 的怪名文件，且无任何日志/指标可查。现在失败记 Error
// （带 quarRel，便于人工改名恢复），成功保持静默（正常路径不产生噪声）。
func (s *Service) restoreQuarantine(ctx context.Context, root *storage.Root, quarRel, rel, remotePath string) {
	if rerr := atomicRenameRoot(root, quarRel, rel); rerr != nil {
		s.rt.logger().ErrorContext(ctx, "删除回滚失败：文件停留在 quarantine 名（需人工恢复）",
			"file_name", remotePath, "rel", rel, "quarantine_rel", quarRel, "error", rerr.Error())
	}
}

// verifyDeleteQuarantine 基于 fd 校验 quarantine 内容（打开失败 → 恢复 rel 并 500）。
// `expectedChecksum` 为空表示「无客户端期望值」（协议面 SkipChecksumVerify）→ 只算不比对。
// 返回文件元信息与实际 checksum；任一失败已尽力恢复原 rel 并返回 *HTTPError。
func (s *Service) verifyDeleteQuarantine(ctx context.Context, root *storage.Root, quarRel, rel, expectedChecksum, remotePath string) (os.FileInfo, string, error) {
	qf, qErr := root.OpenDecrypted(quarRel)
	if qErr != nil {
		s.restoreQuarantine(ctx, root, quarRel, rel, remotePath) // 尽力恢复：quarantine 已在手，rel 必可回写
		s.rt.recordFileAudit(ctx, "delete", remotePath, auditResultError, errMsgOpenFileFailed)
		s.rt.logger().ErrorContext(ctx, errMsgOpenFileFailed, "file_name", remotePath, "error", qErr.Error())
		return nil, "", &HTTPError{Status: http.StatusInternalServerError, Message: errMsgOpenFileFailed}
	}
	stater, ok := qf.(interface{ Stat() (os.FileInfo, error) })
	if !ok {
		qf.Close()
		s.restoreQuarantine(ctx, root, quarRel, rel, remotePath)
		return nil, "", &HTTPError{Status: http.StatusInternalServerError, Message: "stat 失败"}
	}
	info, qErr := stater.Stat()
	if qErr != nil {
		qf.Close()
		s.restoreQuarantine(ctx, root, quarRel, rel, remotePath)
		s.rt.recordFileAudit(ctx, "delete", remotePath, auditResultError, "stat 失败")
		s.rt.logger().ErrorContext(ctx, "stat 文件失败", "file_name", remotePath, "error", qErr.Error())
		return nil, "", &HTTPError{Status: http.StatusInternalServerError, Message: "stat 失败"}
	}
	cs, qErr := checksumReader(qf)
	qf.Close()
	if qErr != nil {
		s.restoreQuarantine(ctx, root, quarRel, rel, remotePath)
		s.rt.recordFileAudit(ctx, "delete", remotePath, auditResultError, "计算 checksum 失败")
		s.rt.logger().ErrorContext(ctx, "计算文件 checksum 失败", "file_name", remotePath, "error", qErr.Error())
		return nil, "", &HTTPError{Status: http.StatusInternalServerError, Message: errMsgFileChecksum}
	}
	// 空 expectedChecksum = 无「客户端期望值」可比（协议面 SkipChecksumVerify：S3 DeleteObject
	// 无 checksum 语义）→ 跳过比对；仍需打开/stat/算 checksum（审计与去重台账释放要用）。
	if expectedChecksum != "" && !checksum.Equal(cs, expectedChecksum) {
		// 恢复原路径：用户数据必须保留（不丢不删），并返回拒绝。
		s.restoreQuarantine(ctx, root, quarRel, rel, remotePath)
		s.rt.recordFileAudit(ctx, "delete", remotePath, auditResultDenied, "checksum 不匹配")
		s.rt.logger().WarnContext(ctx, errMsgFileChecksum, "file_name", remotePath)
		return nil, "", &HTTPError{Status: http.StatusBadRequest, Message: errMsgFileChecksum}
	}
	return info, cs, nil
}

// deleteQuarantinedFile 处理已通过 checksum 校验的 quarantine 文件：内容寻址去重先摘除
// 引用计数（仍有其它引用时只 unlink，配额不减）；引用归零 → 软删到回收站 / 硬删 +
// 配额与卷池释放；再统一收尾（checksum 台账 / 索引 / 计量 / 审计 / 事件）。
func (s *Service) deleteQuarantinedFile(f *fileOp, homeVol, rel, quarRel string, info os.FileInfo, cs string, input DeleteFileInput) (DeleteFileResult, error) {
	// 可信卷：**删除成功后**联动删除配套 .meta（C-MINOR-3 修复：主文件删除失败/软删
	// 时 meta 保留——先在成功路径统一删；此处只删当次 rel 的 sidecar，防止软删可恢复
	// 场景丢失校验凭证）。
	refCount := 0
	if ds := s.rt.dedupStore(f.owner); s.rt.dedupEnabled() && ds != nil {
		refCount = ds.RemoveRef(rel, homeVol, cs)
	}
	// C-MAJOR-2 修复：dedup 硬链引用（refCount>0）时主文件被**硬 unlink**（无论 SoftDelete
	// 都不进 trash、不可恢复）——meta 无保留意义，须随删（下方 removeFileMeta 的
	// `!input.SoftDelete` 门控只对"软删可恢复"场景成立）。unlinked 标记硬删已完成。
	unlinked := false
	// B-M5 修复：摘除目录项（unlink）失败 → 主文件仍在卷上，**不得删 meta**——
	// 否则主文件失去校验凭证（读侧不校验；可信卷承诺"每文件必有隐藏 meta"
	// 被打破）。unlink 失败记错误后返回失败（主文件保留，不继续收尾）。
	if refCount > 0 {
		// 仍有其它引用：unlink 本 rel 目录项（inode 链接数-1，其余引用仍指向同一 inode），
		// 配额不减。硬链接下 Remove(quarRel) 即 unlink——另一引用（b.txt）的 inode 保留。
		if err := f.root.Remove(quarRel); err != nil {
			f.logger.ErrorContext(f.ctx, "摘除去重引用失败", "file_name", f.remotePath, "error", err.Error())
			return DeleteFileResult{}, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgDeleteFile}
		}
		unlinked = true
	} else if refCount == 0 {
		// 引用归零：真正删除 inode + 释放配额（软删则移到回收站）。
		// C-MAJOR-1 修复：软删（handled=true）也走统一后台收尾（checksum 台账/索引/
		// 计量/事件）——原实现直接 return 跳过后台收尾，软删后 search 仍命中、台账仍
		// 含该 rel（残留到再次写入）。这里改为软删成功后**不 return**，落入下方统一收尾
		// （软删保留 meta 供恢复由 `if !input.SoftDelete` 门控——recovered 后仍可恢复）。
		if res, handled, rmErr := s.removeOrSoftDelete(f, homeVol, rel, quarRel, info, input); handled && rmErr != nil {
			return res, rmErr
		}
	}
	if csStore := s.rt.checksumStore(f.owner); csStore != nil {
		// 卷维度键（§15.1.1）：按文件**实际所在卷**删除，避免残留（旧键由 helper 兜底）。
		checksumDelete(csStore, homeVol, rel)
	}
	// 索引由 Root 事件维护（`MutationRemove` → `remove`，唯一入口）。
	if s.rt.metricsRecorder() != nil {
		s.rt.metricsRecorder().RecordDelete()
	}
	// 可信卷：**删除成功收尾**联动删除配套 .meta（服务端内部文件随主文件一起删，
	// 防残留；此时主文件已确认删除/软删成功——软删场景保留 meta 供恢复，见下）。
	// C1 修复：删除 meta 时按实际大小释放其 meta 桶配额（写侧 WriteMeta 已 Commit，
	// 删除须对称 ReleaseUsage——否则 owner meta 桶 Scope 随删除永久虚高/假 507）。
	// C5 修复：不闸 fileMetaEnabled——disable 只停新建不停清理（enable 期写入的存量
	// sidecar 在 disable 后删除主文件仍须清理；内部按存在性判断，无 meta no-op）。
	// C-MAJOR-2 修复：`!input.SoftDelete || unlinked`——软删可恢复场景保留 meta 供恢复；
	// dedup 硬链已硬 unlink（不可恢复）的 rel 也删 meta（否则孤儿 + meta 桶配额永不释放）。
	if s.metaShouldClean(input, unlinked) {
		s.removeFileMeta(f, rel)
		// 标签同样按 rel 派生存储（`meta/tags/<sha256(rel)>.json`）⇒ 硬删必须清理，
		// 否则永久孤儿（存储泄漏 + 用户已删文件但打标行为仍在）。
		s.removeTags(f, rel)
	}
	// C-MAJOR-1 修复：audit/logger 对软删跳过（removeOrSoftDelete 内已记「软删到回收站」）——
	// 仅硬删在统一收尾记录，防重复审计行。
	if !input.SoftDelete {
		s.rt.recordFileAudit(f.ctx, "delete", f.remotePath, auditResultSuccess, "")
		f.logger.InfoContext(f.ctx, "文件已删除", "file_name", f.remotePath)
	}
	// 文件变更事件：delete 成功（幂等删除不推送——无实际变更）。
	s.rt.publishFileEvent(EventDelete, f.owner, rel, 0)
	if input.SoftDelete {
		return DeleteFileResult{RemotePath: f.remotePath, Outcome: DeleteOutcomeDeleted,
			Message: "文件已移入回收站"}, nil
	}
	return DeleteFileResult{RemotePath: f.remotePath, Outcome: DeleteOutcomeDeleted,
		Message: fmt.Sprintf("文件删除成功: %s", f.remotePath)}, nil
}

// metaShouldClean 判定删除收尾是否清理 meta sidecar（C-MAJOR-2/gocognit 抽离）：
// 软删可恢复场景保留 meta 供恢复（!SoftDelete 才删）；dedup 硬链已硬 unlink 的 rel
// 无论 SoftDelete 都删（不可恢复，孤儿 + meta 桶配额永不释放）。
func (s *Service) metaShouldClean(input DeleteFileInput, unlinked bool) bool {
	return !input.SoftDelete || unlinked
}

// removeOrSoftDelete 引用归零后的真正删除：软删（quarantine → trash 桶，保留原 rel 供
// 恢复）或硬删 + 配额与卷容量池释放。返回 handled=true 表示已产出最终结果（软删/硬删失败
// 时 err 非 nil）。
func (s *Service) removeOrSoftDelete(f *fileOp, homeVol, rel, quarRel string, info os.FileInfo, input DeleteFileInput) (DeleteFileResult, bool, error) {
	if input.SoftDelete {
		// 软删：quarantine → trash 桶（保留原 rel 供恢复）。
		trashRel, terr := s.softDeleteToTrash(f.ctx, f.root, quarRel, rel, info)
		if terr != nil {
			f.logger.ErrorContext(f.ctx, "软删失败", "file_name", f.remotePath, "error", terr.Error())
			// NEW-1（R14）：软删失败**必须回滚**到原 rel —— 此前直接 500 而文件仍停在
			// quarantine 名 ⇒ 用户视角文件消失（比 C8 更差：连 500 之后的原路径都没有）。
			s.restoreQuarantine(f.ctx, f.root, quarRel, rel, f.remotePath)
			s.rt.recordFileAudit(f.ctx, "delete", f.remotePath, auditResultError, "软删失败（已回滚）")
			return DeleteFileResult{}, true, &HTTPError{Status: 500, Message: "软删失败"}
		}
		s.rt.recordFileAudit(f.ctx, "delete", f.remotePath, auditResultSuccess, "软删到回收站")
		f.logger.InfoContext(f.ctx, "文件已软删到回收站", "file_name", f.remotePath, "trash", trashRel)
		return DeleteFileResult{RemotePath: f.remotePath, Outcome: DeleteOutcomeDeleted,
			Message: "文件已移入回收站"}, true, nil
	}
	// **删除前**取记账字节：卷自报实测足迹（secretdata 的 parity/meta pad 只能实测）优先，
	// 否则回落「解密视图逻辑长度 → 所在卷物理」折算。删除后索引已无该对象 ⇒ 必须在此取。
	// 释放金额必须与**结算同源**（见 prevCharge 注释）：卷自报足迹优先——secretdata 的 meta pad
	// 与 parity 无法由测量值推出，用测量值（逻辑/折算）释放会**少释放** ⇒ owner 配额与卷池永久
	// 虚高（幽灵占用 / 假 507）。此处仍在删除前（对象存在 ⇒ 足迹可测）。
	charge := physicalCharge(f.root, info.Size())
	switch {
	case input.chargedHint > 0:
		// 删除前已捕获（与结算同源，见 DeleteFileInput.chargedHint）：**首选**——此刻原路径已被
		// rename 到 quarantine，卷能力按原路径取不到足迹。
		//
		// 此处**不得**再追加一次 `physChargeFor` 兜底：那会无条件覆盖本分支（2026-10-17 审核
		// 实测：序列化假能力下释放量被改写为删除中间态的二次查询值 ⇒ 释放量错误）。
		// 释放不足 = 幽灵占用/假 507；释放过多 = 配额虚低 ⇒ 超限写入通过。
		charge = input.chargedHint
	default:
		if n, ok := s.physChargeFor(homeVol, f.owner, f.remotePath); ok {
			charge = n
		}
	}
	if err := f.root.Remove(quarRel); err != nil {
		// 审查 M-4：Detail 不含 err.Error()（os.Remove 错误含绝对路径，暴露服务端
		// 文件系统布局）；错误详情记业务日志，审计行用固定文案。
		f.logger.ErrorContext(f.ctx, errMsgDeleteFile, "file_name", f.remotePath, "error", err.Error())
		s.rt.recordFileAudit(f.ctx, "delete", f.remotePath, auditResultError, errMsgDeleteFile)
		return DeleteFileResult{}, true, &HTTPError{Status: http.StatusInternalServerError, Message: errMsgDeleteFile, Reason: reasonRemoveFailed}
	}
	// P4 配额对账：删除即释放已确认占用（按删除前 stat 的文件大小）；按文件实际 rel
	// 解析子 Scope（与写入同一键，父链聚合释放到子目录/user/租户各层）。
	// **单位陷阱（实测）**：info 来自 `verifyDeleteQuarantine` 的 `root.OpenDecrypted(...).Stat()`
	// ⇒ 加密卷上是**解密视图** ⇒ `info.Size()` 是**逻辑**长度（而 `root.Stat()` 才是物理）⇒
	// 必须按所在卷折算为物理，否则每 64KiB 块少释放 32B ⇒ 幽灵占用/假 507（见 phys_size.go 不变式）。
	if scope := s.rt.quotaScope(f.owner, rel); scope != nil {
		scope.ReleaseUsage(charge)
	}
	// 卷容量池双 Release（AD-7）：写入经双账本预留/提交，删除须释放文件所在卷池，否则卷池
	// Usage 虚高（路由/换卷误判），依赖 reconcile 才自愈。homeVol 空（无卷语义旧装配）跳过。
	// 用 ReleaseCommitted 原子扣减（PR-C 终审 Minor：替代「读 Usage 两次 + Adjust」非原子序列）。
	if homeVol != "" && s.rt.volSet() != nil {
		if pool := s.rt.volSet().Pool(homeVol); pool != nil {
			pool.ReleaseCommitted(charge)
		}
	}
	return DeleteFileResult{}, false, nil
}
