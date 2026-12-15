// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// ---- 目录族域操作（mkdir / rmdir）----
//
// 命名说明：域操作用 MakeDir / RemoveDir（与 sync.FS.MakeDir 同词），HTTP 处理器仍叫
// Mkdir / Rmdir——前者是领域动作，后者是 HTTP 面，两者同名会互相遮蔽（且无法同时存在）。

// MakeDirResult 是建目录的领域结果。
type MakeDirResult struct {
	// RemotePath 是校验后的用户可见相对路径（调用方据此组文案/回包）。
	RemotePath string
	// Outcome 是机器可判定的结果：created（本次真的建了）/ unchanged（目录已存在，MkdirAll 幂等）。
	//
	// 为什么必须有（2026-12-04）：`MkdirAll` 对已存在目录**静默成功** ⇒ 此前一律回
	// 「目录已创建」，用户点「新建目录」用一个已有名字时，界面声称「创建了」而实际什么都没发生
	// （与上传的 `outcome` 同一类缺陷）。判据只读本字段，不解析文案。
	Outcome string
}

// MakeDir 在 owner 视图内**首个卷**（默认卷优先）创建目录树。
//
// 错误语义（*HTTPError）：400 = dirname 为空 / 路径非法 / 租户不可用；500 = 创建失败。
//
//nolint:gocognit // S3776: 写面 MakeDir 装配流程（含过渡层占用写保护分支，2026-10-06）；阶段 2 迁 enclosure 后拆分
func (s *Service) MakeDir(ctx context.Context, owner, dirname, volName string) (MakeDirResult, error) { // NOSONAR: S3776 — 同理由
	// **owner 必须先归一**（匿名 = "anonymous"）：显式卷分支里的 `v.Authorize(owner)` 走 ACL
	// 判定，拿未归一的空串去比会把「anonymous 自己建的卷」判成无权 ⇒ 404「文件不存在」
	// （部署实测 2026-12-03：`POST /mkdir?dirname=dd&volume=deadx` 对 owner-only 卷恒 404，
	//  而 `GET /api/files?volume=deadx` 正常 —— 两条路径对 owner 的归一顺序不一致）。
	owner = normalizeOwner(owner)
	if dirname == "" {
		return MakeDirResult{}, &HTTPError{Status: http.StatusBadRequest, Message: "dirname 不能为空"}
	}
	remotePath, err := pathguard.ValidateFilePath(dirname)
	if err != nil {
		return MakeDirResult{}, &HTTPError{Status: http.StatusBadRequest, Message: "无效的目录名: " + err.Error()}
	}
	// **显式卷**（`?volume=` / CLI 卷 URI / 工作目录所在卷）：
	//   - 外部卷（加密/远端）：目录必须建在**该卷**里（经接缝；此前静默落到本地卷）；
	//   - 本地卷：经 volumeTenant 定位到该卷租户（此前恒落 primary 视图卷——与 upload 的
	//     `--volume` 语义不一致）。
	if volName != "" {
		if res, handled, mkErr := s.makeDirExplicitVolume(ctx, owner, remotePath, remotePath, volName); handled {
			return res, mkErr
		}
	}
	// 路径映射与卷无关（user/<path> 相对各卷租户根），用默认租户做纯路径校验；
	// 实际落盘目录选 owner 视图内首个卷（默认卷优先——默认卷开放时即默认租户，零回归；
	// 默认卷被 ACL 排除时落到视图卷，绝不经默认租户直写默认卷遗留，AD-6 闭合）。
	tnt0 := s.rt.tenantOf(owner)
	if tnt0 == nil || tnt0.Root() == nil {
		return MakeDirResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidDirPath}
	}
	rel, ok := tnt0.UserRel(remotePath)
	if !ok {
		return MakeDirResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidDirPath}
	}
	target := s.primaryViewTenant(owner)
	if volName != "" {
		target = s.rt.volumeTenant(volName, owner)
	}
	if target == nil || target.Root() == nil {
		return MakeDirResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidDirPath}
	}
	// 目录足迹预留/结算（配额模型 v3）：secretdata 的 dir meta blob pad 到 1–2MB/级，且 MkdirAll
	// 会**递归创建祖先链** ⇒ 预留物理上界，成功后按链差分结算（多预留自动归还）；无能力 ⇒ 零回归。
	mkVol := s.volumeNameForRoot(target.Root())
	// 是否「本来就是这个目录」：MkdirAll 幂等，不探测就无法区分 created / unchanged。
	existed := dirExistsAt(target.Root(), rel)
	if mkErr := s.mkdirLocalWithCharge(ctx, owner, rel, remotePath, mkVol, target.Root()); mkErr != nil {
		return MakeDirResult{}, mkErr
	}
	// 索引由 Root 事件维护（`MutationMkdir` → `ApplyRootMutation`，唯一入口）。
	s.rt.logger().Info("目录已创建", "dir", remotePath, "existed", existed)
	// 文件变更事件：mkdir 成功。
	s.rt.publishFileEvent(EventMkdir, owner, rel, 0)
	// 审计（域层 ⇒ 覆盖 HTTP/DAV/S3/CLI）：本地默认路径建目录成功
	// （显式卷分支在 makeDirExplicitVolume 内单独记，两分支互斥不重复）。
	s.rt.recordFileAudit(ctx, "mkdir", remotePath, auditResultSuccess, "volume="+volName)
	outcome := UploadOutcomeCreated
	if existed {
		outcome = UploadOutcomeUnchanged
	}
	return MakeDirResult{RemotePath: remotePath, Outcome: outcome}, nil
}

// dirExistsAt 报告该 rel 是否已是目录（仅本层判据：存在且是目录）。
// 读错误 ⇒ 视为不存在（随后 MkdirAll 会给出真正的错误，方向安全）。
func dirExistsAt(root *storage.Root, rel string) bool {
	fi, err := root.Lstat(rel)
	return err == nil && fi.IsDir()
}

// mkdirLocalWithCharge 在本地卷上建目录并按**目录足迹**记账（预留 → MkdirAll → 结算）。
// 失败路径归还预留（Commit/Release 二选一）。记账口径见 dir_charge.go。
func (s *Service) mkdirLocalWithCharge(ctx context.Context, owner, rel, remotePath, volName string, root *storage.Root) error {
	dirCharge, dcErr := s.reserveDirCharge(ctx, owner, rel, remotePath, volName)
	if dcErr != nil {
		return dcErr
	}
	if mkErr := root.MkdirAll(rel, 0755); mkErr != nil {
		dirCharge.release()
		s.rt.logger().Error(errMsgCreateDirFailed, "dir", remotePath, "error", mkErr)
		// **路径已被同名文件占用 ⇒ 409（状态冲突），不是 500**。
		// 部署实测（2026-12-03）：`POST /mkdir?dirname=<已存在的文件名>` 返回
		// `500 {"message":"创建目录失败"}` —— 客户端什么都没做错（参数合法），
		// 500 既让界面显示「服务端内部错误」，也让监控把用户误操作算成服务端故障。
		// 封印（封装卷占用的源区间）与「被同名文件占用」都是**语义冲突 409**，
		// 只有其余 IO 错误才是 500（部署实测 2026-12-04：封印路径 mkdir 返回 500 且丢了原因）。
		if errors.Is(mkErr, storage.ErrSealed) {
			return &HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接写入"}
		}
		// 权限拒绝 / 只读文件系统：仍是 500（服务端存储配置），但**必须点明原因类别**——
		// 部署实测（2026-12-04）只读卷上 mkdir 只回「创建目录失败」，运维无从下手。
		if IsTargetUnwritable(mkErr) {
			return &HTTPError{Status: http.StatusInternalServerError, Message: "目标不可写（权限拒绝或只读文件系统）"}
		}
		if fi, serr := root.Lstat(rel); serr == nil && !fi.IsDir() {
			return &HTTPError{Status: http.StatusConflict, Message: "目标路径已被同名文件占用"}
		}
		return &HTTPError{Status: http.StatusInternalServerError, Message: errMsgCreateDirFailed}
	}
	s.settleDirCharge(dirCharge)
	return nil
}

// makeDirExplicitVolume 处理「显式指定卷」的 mkdir：外部卷经接缝创建；本地卷返回
// handled=false 让调用方走本地流程（本函数只在**外部卷**上终结）。
//
// 返回 (res, true, err) = 已由外部卷分支裁决（成功或失败）；(_, false, nil) = 非外部卷/未授权。
func (s *Service) makeDirExplicitVolume(ctx context.Context, owner, remotePath, _ string, volName string) (MakeDirResult, bool, error) {
	ops := s.rt.externalVolOps()
	if ops == nil {
		return MakeDirResult{}, false, nil // 未装配接缝：零回归（回落本地流程）
	}
	if s.rt.volSet() != nil {
		if v, ok := s.volByName(owner, volName); !ok || !v.Authorize(owner) {
			return MakeDirResult{}, true, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
		} else if s.volHasLocalRoot(owner, volName) {
			return MakeDirResult{}, false, nil // 本地卷 → 交本地流程
		}
	}
	// 目录足迹预留/结算（同本地分支；外部卷尤其需要——secretdata 的 dir meta 1–2MB/级）。
	// **配额键必须是 owner 作用域 rel**（`user/<rel>`）：`quotaScopeFor` 要求首段是功能桶，
	// 传用户可见路径会解析到 nil Scope ⇒ **静默不记账**（实测「递归 mkdir 配额增量=0」）。
	dirRel := remotePath
	if tnt := s.rt.tenantOf(owner); tnt != nil {
		if r, ok := tnt.UserRel(remotePath); ok {
			dirRel = r
		}
	}
	dirCharge, dcErr := s.reserveDirCharge(ctx, owner, dirRel, remotePath, volName)
	if dcErr != nil {
		return MakeDirResult{}, true, dcErr
	}
	// 外部卷同口径探测（契约：size<0 = 不存在）。读错误按「不存在」处理，方向安全。
	existed := false
	if sz, _, serr := ops.ExternalStat(ctx, owner, volName, remotePath); serr == nil && sz >= 0 {
		existed = true
	}
	created, err := ops.ExternalMkdir(ctx, owner, volName, remotePath)
	if err != nil {
		dirCharge.release()
		return MakeDirResult{}, true, asVolumeBusyHTTPError(err)
	}
	if !created {
		dirCharge.release()
		return MakeDirResult{}, false, nil
	}
	s.settleDirCharge(dirCharge)
	s.rt.logger().Info("目录已创建（外部卷）", "dir", remotePath, "volume", volName)
	s.rt.publishFileEvent(EventMkdir, owner, remotePath, 0)
	// 审计（**服务层** ⇒ 覆盖 HTTP/DAV/S3/CLI 全部写面）：目录创建成功。
	s.rt.recordFileAudit(ctx, "mkdir", remotePath, auditResultSuccess, "volume="+volName)
	outcome := UploadOutcomeCreated
	if existed {
		outcome = UploadOutcomeUnchanged
	}
	return MakeDirResult{RemotePath: remotePath, Outcome: outcome}, true, nil
}

// RemoveDirResult 是删目录的领域结果。
type RemoveDirResult struct {
	// RemotePath 是校验后的用户可见相对路径。
	RemotePath string
}

// RemoveDir 递归删除目录树（owner 视图内**每一个**存在该目录的卷都删）。
//
// 多卷语义：同一子目录可能因换卷在多个卷上并存（目录非文件，不受 AD-4 唯一性约束），
// 故逐卷定位、逐卷删除；文件级配额按 per-file rel 释放（跨卷合计正确），卷容量池按卷释放。
//
// 错误语义（*HTTPError）：
//   - 400：dirname 为空 / 路径非法 / 租户不可用 / 目标不是目录 / 目标为符号链接 / 未带 force
//   - 404：目录不存在（任何卷上都没有）
//   - 500：访问目录失败 / 删除失败
//
//nolint:gocognit // S3776: 写面 RemoveDir 装配流程（含过渡层占用写保护分支，2026-10-06）；阶段 2 迁 enclosure 后拆分
func (s *Service) RemoveDir(ctx context.Context, owner, dirname, volName string, force bool) (RemoveDirResult, error) { // NOSONAR: S3776 — 同理由
	if dirname == "" {
		return RemoveDirResult{}, &HTTPError{Status: http.StatusBadRequest, Message: "dirname 不能为空"}
	}
	remotePath, err := pathguard.ValidateFilePath(dirname)
	if err != nil {
		return RemoveDirResult{}, &HTTPError{Status: http.StatusBadRequest, Message: "无效的目录名: " + err.Error()}
	}
	// 归一 owner（空 → anonymous）：目录探测/删除与列表/写路径同键，未认证请求归属 anonymous。
	owner = normalizeOwner(owner)
	// **显式卷**（`?volume=` / CLI 卷 URI / 工作目录所在卷）：
	//   - 外部/加密卷：目录必须从**该卷自己的键空间**删（经接缝递归删，先子后父）；
	//   - 本地卷：交下方逐卷定位（显式卷不改变多卷语义）。
	// 不能省：否则 `rmdir --volume <加密卷> ...` 会落到本地卷同名目录（删错对象）。
	if volName != "" {
		if res, handled, rmErr := s.removeDirExplicitVolume(ctx, owner, remotePath, volName, force); handled {
			return res, rmErr
		}
	}
	tnt0 := s.rt.tenantOf(owner)
	if tnt0 == nil || tnt0.Root() == nil {
		return RemoveDirResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidDirPath}
	}
	rel, ok := tnt0.UserRel(remotePath)
	if !ok {
		return RemoveDirResult{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidDirPath}
	}

	// 收集 owner 视图内存在该目录的卷租户（默认卷优先；目录不存在于任何卷 → 404）。
	targets := s.collectRmdirTargets(owner, rel, tnt0)
	if len(targets) == 0 {
		return RemoveDirResult{}, &HTTPError{Status: http.StatusNotFound, Message: "目录不存在"}
	}

	// 符号链接 / 非目录检查与 TOCTOU 二次检查：在首个命中卷（默认卷优先）执行，错误语义与
	// 单卷一致（目录不存在 404 / 符号链接或非目录 400）。
	primary := targets[0]
	if pErr := rmdirPrimaryCheck(primary.tnt.Root(), rel); pErr != nil {
		return RemoveDirResult{}, pErr
	}

	// force 必须为 true 才执行删除（避免误删）
	if !force {
		return RemoveDirResult{}, &HTTPError{Status: http.StatusBadRequest, Message: "请使用 ?force=true 确认删除"}
	}

	// 逐卷删除存在该目录的子树；每卷删除前收集树内文件 {rel,size}（per-file 分键释放 owner
	// 全局 Scope——跨卷合计语义正确，文件 rel 唯一故不双计），并按所在卷释放卷容量池。
	var allFiles []rmdirFileStat
	for _, tg := range targets {
		// 目录自身足迹：**删除前**取链基准（删除后 dir meta 已不在卷上 ⇒ 无法再测）。
		dirBefore, dirOK := s.dirChainBefore(owner, remotePath, tg.volName)
		dirFiles, rmErr := s.removeDirOnVolume(owner, tg, rel, remotePath)
		if rmErr != nil {
			return RemoveDirResult{}, rmErr
		}
		// 删除成功后按链差分释放（与写入侧同口径：少释放 = 幽灵占用/假 507）。
		s.releaseDirChainDiff(owner, rel, remotePath, tg.volName, dirBefore, dirOK)
		allFiles = append(allFiles, dirFiles...)
	}

	// 删除成功后收尾：per-file 配额释放 + checksum 台账子树清理 + 搜索索引子树删除
	// （语义见 cleanupRemovedDir）。
	s.cleanupRemovedDir(owner, rel, allFiles)

	s.rt.logger().Info("目录已删除", "dir", remotePath)
	// 文件变更事件：rmdir 成功。
	s.rt.publishFileEvent(EventRmdir, owner, rel, 0)
	// 审计（**服务层** ⇒ 覆盖 HTTP/DAV/S3/CLI 全部写面）：目录删除成功（破坏性操作必须可追溯）。
	s.rt.recordFileAudit(ctx, "rmdir", remotePath, auditResultSuccess,
		"volume="+volName+" force="+fmt.Sprintf("%t", force))
	return RemoveDirResult{RemotePath: remotePath}, nil
}

// removeDirExplicitVolume 处理「显式指定卷」的 rmdir：外部/加密卷经 ExternalRemoveDir 接缝
// 递归删除（卷自己的键空间）；本地卷或未装配接缝 → handled=false（交本地逐卷流程，零回归）。
//
// 与 makeDirExplicitVolume 同构：未授权卷 → 404（不泄卷存在性）；force 语义与本地 rmdir 一致
// （必须显式 force=true 才删，绝不静默递归删）。
func (s *Service) removeDirExplicitVolume(ctx context.Context, owner, remotePath, volName string, force bool) (RemoveDirResult, bool, error) {
	ops := s.rt.externalVolOps()
	if ops == nil {
		return RemoveDirResult{}, false, nil // 未装配接缝：零回归
	}
	if s.rt.volSet() != nil {
		if v, ok := s.volByName(owner, volName); !ok || !v.Authorize(owner) {
			return RemoveDirResult{}, true, &HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
		} else if s.volHasLocalRoot(owner, volName) {
			return RemoveDirResult{}, false, nil // 本地卷 → 交本地流程
		}
	}
	// 目录足迹释放（外部卷尤其需要——secretdata 的 dir meta 1–2MB/级）：**删除前**取链基准，
	// 删除后按差分释放（与 mkdir/写入侧同口径）。配额键必须是 owner 作用域 rel（首段功能桶），
	// 否则 `quotaScopeFor` 返回 nil ⇒ 静默不记账。
	dirRel := remotePath
	if tnt := s.rt.tenantOf(owner); tnt != nil {
		if r, ok := tnt.UserRel(remotePath); ok {
			dirRel = r
		}
	}
	dirBefore, dirOK := s.dirChainBefore(owner, remotePath, volName)
	removed, err := ops.ExternalRemoveDir(ctx, owner, volName, remotePath, force)
	if err != nil {
		return RemoveDirResult{}, true, err
	}
	if !removed {
		return RemoveDirResult{}, false, nil
	}
	s.releaseDirChainDiff(owner, dirRel, remotePath, volName, dirBefore, dirOK)
	s.rt.logger().Info("目录已删除（外部卷）", "dir", remotePath, "volume", volName)
	s.rt.publishFileEvent(EventRmdir, owner, remotePath, 0)
	// 审计：显式卷路径删目录成功（本地路径在 RemoveDir 内单独记，两分支互斥不重复）。
	s.rt.recordFileAudit(ctx, "rmdir", remotePath, auditResultSuccess,
		"volume="+volName+" force="+fmt.Sprintf("%t", force))
	return RemoveDirResult{RemotePath: remotePath}, true, nil
}

// cleanupRemovedDir 目录删除成功后的收尾：按各文件实际子 Scope（按 rel 解析）释放配额
// 占用（per-file 分键释放 owner 全局 Scope，跨卷合计语义正确）；清理 per-tenant checksum
// store 中该目录下所有文件的记录（key = rel，无 owner 前缀，"/" 分隔符与 ChecksumStore
// 约定一致）；搜索索引同步删除子树（rmdir 后子树不可见）。
func (s *Service) cleanupRemovedDir(owner, rel string, allFiles []rmdirFileStat) {
	for _, f := range allFiles {
		if scope := s.rt.quotaScope(owner, f.rel); scope != nil {
			// 口径与写入侧一致（卷自报足迹优先；见 releaseChargeFor）——`f.size` 来自
			// ReadDir Info()，对 secretdata 只含内容容器（不含 parity/meta pad）⇒ 直接用它
			// 会**少释放**（幽灵占用/假 507）。
			scope.ReleaseUsage(s.releaseChargeFor(f.volName, owner, strings.TrimPrefix(f.rel, "user/"), f.size))
		}
	}
	// C2 修复：rmdir 删除 user 子树后联动删除各文件 meta sidecar（meta 功能桶）并
	// 释放其 meta 桶配额——否则 meta/<rel>.meta 成孤儿、meta 桶 Scope 永久虚高。
	// 软删（trash）场景保留 meta 供恢复（DeleteFile SoftDelete 分支不删 meta）。
	// C5 修复：删除联动不闸 fileMetaEnabled——disable 只停新建不停清理（enable 期写入的
	// 存量 sidecar 在 disable 后删除主文件仍须清理，否则孤儿+配额永久泄漏）。内部按
	// sidecar 是否存在判断，无 meta 时 no-op（一次多余 stat，可接受）。
	s.cleanupRemovedDirMeta(owner, allFiles)
	if cs := s.rt.checksumStore(owner); cs != nil {
		// 按卷清理（§15.1.1）：rmdir 子树的文件可能分布在不同卷——逐卷删前缀 + 目录自身。
		seen := make(map[string]struct{}, len(allFiles)+1)
		for _, f := range allFiles {
			if _, ok := seen[f.volName]; ok {
				continue
			}
			seen[f.volName] = struct{}{}
			checksumDeletePrefix(cs, f.volName, rel+"/")
			checksumDelete(cs, f.volName, rel)
		}
	}
	// 索引由 Root 事件维护（`MutationRemoveAll` → `removePrefix`，唯一入口）。
}

// cleanupRemovedDirMeta 删除目录内各文件 meta sidecar 并释放其 meta 桶配额
// （rmdir 联动；与写侧 WriteMeta 的 Commit 对称——防 meta 桶 Scope 虚高/孤儿）。
func (s *Service) cleanupRemovedDirMeta(owner string, allFiles []rmdirFileStat) {
	for _, f := range allFiles {
		if f.root == nil {
			continue
		}
		mrel := meta.MetaPath(f.rel)
		metaSize := int64(0)
		if e, serr := f.root.Stat(mrel); serr == nil && e != nil {
			metaSize = e.Size()
		}
		if rerr := f.root.Remove(mrel); rerr != nil && !os.IsNotExist(rerr) {
			// 删除失败 ⇒ meta 仍在盘上，绝不能释放配额（否则账本少算、卷容量虚高）。
			s.rt.logger().Warn("删除目录内文件 meta 失败（保留配额占用）", "path", mrel, "error", rerr)
			continue
		}
		if metaSize > 0 {
			if scope := s.rt.quotaScope(owner, mrel); scope != nil {
				scope.ReleaseUsage(metaSize) // metaSize 来自 Stat ⇒ 已是物理长度
			}
		}
	}
}

// removeFileMeta 删除单文件配套 .meta sidecar 并释放其 meta 桶配额（删除联动；
// 与写侧 WriteMeta Commit 对称）。主文件已确认删除/软删成功才调用（软删保留）。
// m4 修复：删除时一并清理同目录旧 meta tmp 孤儿（崩溃残留 `.tmp.<nano>`——原只在
// 下次同 rel 写时 sweep，文件删除后孤儿常驻 + 配额/磁盘漂移）。
// removeTags 清理该 rel 的用户标签文件（硬删 / 去重硬链 unlink 收尾）。
//
// 标签存 `meta/tags/<sha256(纯rel)>.json` —— rel 派生但**不随主文件自动删除**，
// 不清理即永久孤儿：存储泄漏 + 用户已删文件但标签/打标行为仍在。
// 软删场景由调用方（`metaShouldClean`）排除，保留标签供恢复。
//
// **两处口径必须与写入同源**（实测踩坑）：
//   - 根：必须 `tagsTenant(owner)`（默认卷租户根），**不能**用删除路径的 `f.root`
//     （后者可能是非默认卷租户根 ⇒ removeat 失败、标签静默残留）；
//   - 键：标签按**纯用户 rel**（`a.txt`）哈希，而删除路径的 `rel` 带桶前缀
//     （`user/a.txt`）⇒ 必须 `TrimPrefix(rel, "user/")`，否则哈希不符（实测两个 hash
//     `18b7cb09`(a.txt) vs `f2aeaaa1`(user/a.txt) 完全对不上）。与 `renameDirTagFiles`
//     的既有先例一致。
//
// 配额：标签写入走 `Root.OpenFileEncrypted` 裸写（未经配额 Commit）⇒ 删除**不**释放
// 配额，与写入侧对称（对比 meta：写侧 WriteMeta 记账 ⇒ removeFileMeta 显式 ReleaseUsage）。
//
// 已知边界：回收站**永久清空**时标签仍会残留（trash 用扁平化 rel，与标签键的原 rel 不同源）。
// 该路径依赖 trash 元数据回填原 rel 才能清理，属独立演进项，不在本函数覆盖范围。
func (s *Service) removeTags(f *fileOp, rel string) { s.removeTagsByRel(f.owner, rel) }

// removeTagsByRel 按 owner + rel（可带 `user/` 前缀）清理标签文件——**标签清理的唯一实现**。
// 供 delete 收尾（`removeTags`）与回收站永久删除（`purgeTrashAt`）共用，避免出现第二份实现。
func (s *Service) removeTagsByRel(owner, rel string) {
	s.invalidateTagRead(owner, rel)
	tnt := s.tagsTenant(owner)
	if tnt == nil || tnt.Root() == nil {
		return
	}
	root := tnt.Root()
	storeRel := tagsStoreRel(strings.TrimPrefix(rel, "user/"))
	_ = root.Remove(storeRel + ".tmp") // 上次写中断的 tmp 残留
	if rerr := root.Remove(storeRel); rerr != nil && !os.IsNotExist(rerr) {
		s.rt.logger().Warn("删除标签文件失败（保留，不影响主操作）",
			"owner", owner, "rel", rel, "store", storeRel, "error", rerr.Error())
	}
}

func (s *Service) removeFileMeta(f *fileOp, rel string) {
	mrel := meta.MetaPath(rel)
	s.rt.sweepMetaTmp(f.root, mrel)
	metaSize := int64(0)
	if e, serr := f.root.Stat(mrel); serr == nil && e != nil {
		metaSize = e.Size()
	}
	if rerr := f.root.Remove(mrel); rerr != nil && !os.IsNotExist(rerr) {
		// C-MAJOR-5 修复：删除失败（IO 瞬时/独占）→ **不释放配额**（磁盘 meta 仍在，
		// 配额保留与磁盘一致；下次删除/重写时再对账）。记 Error 供运维可见。
		f.logger.ErrorContext(f.ctx, "删除 meta sidecar 失败（配额保留）",
			"file_name", f.remotePath, "meta", mrel, "error", rerr.Error())
		return
	}
	if metaSize > 0 {
		if scope := s.rt.quotaScope(f.owner, mrel); scope != nil {
			scope.ReleaseUsage(metaSize) // metaSize 来自 Stat ⇒ 已是物理长度
		}
	}
}

// rmTarget 是删除目录的目标卷（卷名 + 该卷上 owner 租户）。
type rmTarget struct {
	volName string
	tnt     *storage.Tenant
}

// collectRmdirTargets 收集 owner 视图内存在该目录的卷租户（默认卷优先）；目录在
// 任何卷上都不存在 → 返回空（调用方按 404）。
func (s *Service) collectRmdirTargets(owner, rel string, tnt0 *storage.Tenant) []rmTarget {
	var targets []rmTarget
	if s.rt.volSet() == nil {
		targets = append(targets, rmTarget{volName: "", tnt: tnt0})
	} else {
		view := volume.AllowedVolumes(s.rt.volSet().All(), owner)
		// 逐卷 Stat 探测改为**有界并行**（真机 404 需扫全部卷：7 卷串行 × ~0.5s = 3.5s）。
		// 结果仍按 view 顺序收集 ⇒ 默认卷优先/删除顺序语义不变。
		targets = probeVolumesOrdered(view, func(v volume.Volume) (rmTarget, bool) {
			rt := s.rt.volSet().Root(v.Name)
			if rt == nil {
				return rmTarget{}, false
			}
			// 探测用卷根相对 <owner>/<rel>（不创建租户目录）；确认存在再取租户操作。
			if _, statErr := rt.Stat(owner + "/" + rel); statErr != nil {
				return rmTarget{}, false
			}
			tnt := s.rt.volumeTenant(v.Name, owner)
			if tnt == nil || tnt.Root() == nil {
				return rmTarget{}, false
			}
			return rmTarget{volName: v.Name, tnt: tnt}, true
		})
	}
	return targets
}

// rmdirProbeConcurrency 是逐卷存在性探测的并发上限（远端 Stat 延迟大，8 路足以隐藏；
// 过低仍串行累加 RTT，过高对网盘无谓施压）。
const rmdirProbeConcurrency = 8

// probeVolumesOrdered 有界并行探测各卷并**按 view 顺序**返回命中项（丢弃未命中）。
func probeVolumesOrdered(view []volume.Volume, probe func(volume.Volume) (rmTarget, bool)) []rmTarget {
	if len(view) == 0 {
		return nil
	}
	found := make([]rmTarget, len(view))
	ok := make([]bool, len(view))
	sem := make(chan struct{}, rmdirProbeConcurrency)
	var wg sync.WaitGroup
	for i := range view {
		sem <- struct{}{}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			found[i], ok[i] = probe(view[i])
		}(i)
	}
	wg.Wait()
	targets := make([]rmTarget, 0, len(view))
	for i := range found {
		if ok[i] {
			targets = append(targets, found[i])
		}
	}
	return targets
}

// rmdirPrimaryCheck 检查首个命中卷（默认卷优先）的目标目录：目录不存在 404 /
// 符号链接 400 / 非目录 400 / 其它 500（TOCTOU 二次检查，错误语义与单卷一致）。
func rmdirPrimaryCheck(root *storage.Root, rel string) error {
	if vErr := validateRmdirTarget(root, rel); vErr != nil {
		switch {
		case os.IsNotExist(vErr):
			return &HTTPError{Status: http.StatusNotFound, Message: "目录不存在"}
		case errors.Is(vErr, errRmdirSymlink):
			return &HTTPError{Status: http.StatusBadRequest, Message: "不允许删除符号链接"}
		case errors.Is(vErr, errRmdirNotDir):
			return &HTTPError{Status: http.StatusBadRequest, Message: "指定路径不是目录"}
		default:
			return &HTTPError{Status: http.StatusInternalServerError, Message: "访问目录失败"}
		}
	}
	return nil
}

// removeDirOnVolume 删除单个卷上的目录子树并返回树内文件 {rel,size}（per-file 分键释放
// owner 全局 Scope 用）；同时按所在卷释放卷容量池。
func (s *Service) removeDirOnVolume(owner string, tg rmTarget, rel, remotePath string) ([]rmdirFileStat, error) {
	root := tg.tnt.Root()
	var dirFiles []rmdirFileStat
	sumRootDirFiles(root, rel, &dirFiles)
	// 打上卷名：`cleanupRemovedDir` 跨卷聚合后仍能按**所在卷**取自报足迹（per-file 释放）。
	for i := range dirFiles {
		dirFiles[i].volName = tg.volName
	}
	if rmErr := root.RemoveAll(rel); rmErr != nil {
		s.rt.logger().Error("删除目录失败", "dir", remotePath, "error", rmErr)
		return nil, &HTTPError{Status: http.StatusInternalServerError, Message: "删除目录失败"}
	}
	// 卷容量池释放：本卷被删字节 = dirFiles 之和。
	if tg.volName != "" && s.rt.volSet() != nil {
		if pool := s.rt.volSet().Pool(tg.volName); pool != nil {
			var volBytes int64
			for _, f := range dirFiles {
				volBytes += s.releaseChargeFor(tg.volName, owner, strings.TrimPrefix(f.rel, "user/"), f.size)
			}
			if volBytes > 0 {
				pool.ReleaseCommitted(volBytes)
			}
		}
	}
	return dirFiles, nil
}
