// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// version.go 是 `/api/versions` 的**附属 API 面**（list / restore / delete 三个处理器），
// 归装配层：核心文件操作 HTTP 面在 `pkg/files`，附属 API 面（versions / share / cloud /
// archive）留在装配层。
//
// 版本族的**存储侧**（版本 ID 生成、版本文件落盘/删除、跨卷版本目录定位与列举、覆盖写前
// 备份）在 `pkg/files/version_store.go`；本文件经 `s.fileService` 消费其导出方法
// （CollectVersionEntries / FindVersionFile / SaveVersion / ReleaseVersionUsage /
// SaveVersionBeforeOverwrite / files.VersionIDTime），并保留本层特有的装配能力
// （文件级锁、审计、卷容量池、checksum 台账、跨卷复制）。
package versioning

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"

	"github.com/cocomhub/sproxy/pkg/api"
)

// filesMetaWriteAfterRestore 版本恢复落盘后重算配套 meta sidecar（C3 修复）：
// 复用 filesMetaPolicy.WriteMeta（与上传 writeFileSettle 同一入口——owner 配额
// 记账 + 覆盖写 Adjust 差分 + sidecar 落 meta 桶）。
func (s *Service) FilesMetaWriteAfterRestore(dstRoot *storage.Root, owner, targetRel string) error {
	if s == nil {
		return nil
	}
	if s == nil || s.writeMeta == nil {
		return nil
	}
	return s.writeMeta(context.Background(), owner, dstRoot, targetRel)
}

type VersionInfo = api.VersionInfo

// listVersionsHandler 处理 GET /api/versions?filename=xxx。
func (s *Service) HandleList(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, resp{Success: false, Message: msgVersionServiceUnavailable}, http.StatusServiceUnavailable)
		return
	}
	owner, remotePath, rel, verDir, ok := s.ResolveVersionListTarget(w, r)
	if !ok {
		return
	}
	entries, ok := s.CollectVersionEntriesForList(w, r, owner, remotePath)
	if !ok {
		return
	}
	versions, ok := s.BuildVersionList(w, owner, remotePath, rel, verDir, entries)
	if !ok {
		return
	}
	// **分页与截断**（2026-12-04 读面契约）：版本数量受 `versioning.max_versions`/保留期约束，
	// 但**配置为 0（不限）时**可以无限增长；此前整个列表一次返回，既不限流也不标注。
	// 现在：`limit`（默认 200）截取最近 N 个，`total` 给快照总量，`truncated` 明确「还有更早的」
	// ——「只给了 N 个」不得被读成「只有 N 个」。
	rawLimit, rawOffset := r.URL.Query().Get("limit"), r.URL.Query().Get("offset")
	if msg, ok := validateVersionPaging(rawLimit, rawOffset); !ok {
		sendJSON(w, map[string]any{"success": false, "message": msg}, http.StatusBadRequest)
		return
	}
	page, total, truncated, offset := pageVersions(versions, rawLimit, rawOffset)
	sendJSON(w, map[string]any{
		"versions": page, "total": total, "offset": offset, "limit": len(page), "truncated": truncated,
	}, http.StatusOK)
}

// validateVersionPaging 校验显式 limit/offset（非整数 / limit<=0 / offset<0 ⇒ 400）。
func validateVersionPaging(rawLimit, rawOffset string) (string, bool) {
	if v := strings.TrimSpace(rawLimit); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return fmt.Sprintf("limit 必须为正整数（收到 %q）", v), false
		}
	}
	if v := strings.TrimSpace(rawOffset); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return fmt.Sprintf("offset 必须为非负整数（收到 %q）", v), false
		}
	}
	return "", true
}

// defaultVersionsLimit 是版本列表的默认页大小（可用 `limit` 覆盖，上限 1000）。
const defaultVersionsLimit = 200

// pageVersions 按 `limit`/`offset` 切页并给出总量与是否截断（纯函数，便于单测）。
//
// `versions` 已按 version id **倒序**（最近在前，见 buildVersionList 的上游排序），因此
// `truncated` 表示「还有更早的版本没返回」。
func pageVersions(all []VersionInfo, rawLimit, rawOffset string) (page []VersionInfo, total int, truncated bool, offset int) {
	total = len(all)
	limit := defaultVersionsLimit
	if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 {
		limit = n
	}
	if limit > 1000 {
		limit = 1000
	}
	if n, err := strconv.Atoi(rawOffset); err == nil && n > 0 {
		offset = n
	}
	if offset >= total {
		return []VersionInfo{}, total, false, offset
	}
	end := min(offset+limit, total)
	return all[offset:end], total, end < total, offset
}

// resolveVersionListTarget 解析并校验版本列表请求（filename / 路径 / 版本特性 / 租户视图 /
// 版本目录），任一失败已回包并返回 ok=false。
func (s *Service) ResolveVersionListTarget(w http.ResponseWriter, r *http.Request) (string, string, string, string, bool) {
	filename := r.URL.Query().Get("filename")
	if filename == "" {
		sendJSON(w, resp{Success: false, Message: "filename 不能为空"}, http.StatusBadRequest)
		return "", "", "", "", false
	}
	remotePath, err := pathguard.ValidateFilePath(filename)
	if err != nil {
		sendJSON(w, resp{Success: false, Message: msgInvalidFilename}, http.StatusBadRequest)
		return "", "", "", "", false
	}

	cfg := s.cfgOrDefault()
	if !cfg.Versioning.Enabled {
		sendJSON(w, resp{Success: false, Message: msgVersioningDisabled}, http.StatusNotImplemented)
		return "", "", "", "", false
	}

	owner := authn.ActorFrom(r.Context())
	baseTnt := s.tenant(owner)
	if baseTnt == nil || baseTnt.Root() == nil {
		sendJSON(w, resp{Success: false, Message: msgFileNotFound}, http.StatusNotFound)
		return "", "", "", "", false
	}
	rel, relOK := baseTnt.UserRel(remotePath)
	if !relOK {
		sendJSON(w, resp{Success: false, Message: msgInvalidPath}, http.StatusBadRequest)
		return "", "", "", "", false
	}
	verDir, dirOK := baseTnt.FeatureRel("version", remotePath)
	if !dirOK {
		sendJSON(w, resp{Success: false, Message: msgInvalidPath}, http.StatusBadRequest)
		return "", "", "", "", false
	}
	return owner, remotePath, rel, verDir, true
}

// collectVersionEntriesForList 收集版本目录条目（A2-D 跨卷合并：扫描 owner 视图各卷的
// version/<rel> 目录并合并，version id 去重——文件被 move 到别的卷后，留在原卷的版本
// 仍可见）；读取失败记 Error 并 500，返回 ok=false。
func (s *Service) CollectVersionEntriesForList(w http.ResponseWriter, r *http.Request, owner, remotePath string) ([]files.VersionEntry, bool) {
	if s.files() == nil {
		sendJSON(w, resp{Success: false, Message: msgVersionServiceUnavailable}, http.StatusServiceUnavailable)
		return nil, false
	}
	entries, collErr := s.files().CollectVersionEntries(owner, remotePath)
	if collErr != nil {
		s.log().Error("读取版本目录失败", "file_name", remotePath, "error", collErr)
		sendJSON(w, resp{Success: false, Message: "读取版本目录失败"}, http.StatusInternalServerError)
		return nil, false
	}
	return entries, true
}

// buildVersionList 组装版本列表响应：与旧语义一致，无可列版本时 user 文件在视图内可见或
// 默认卷对 owner 开放 → 200 空列表；否则 404 fail-closed（默认卷被 ACL 排除且视图内无该
// 文件，不泄存在性）。逐条目补 checksum（per-tenant store，key = version/<rel>/<id>，与卷无关）。
func (s *Service) BuildVersionList(w http.ResponseWriter, owner, remotePath, rel, verDir string, entries []files.VersionEntry) ([]VersionInfo, bool) {
	if len(entries) == 0 {
		// **卷感知**可见性判据（缺陷修复，2026-10-21）：此前只用 `locateOwnerFile`（本地卷）
		// ⇒ 外部卷（含 secretdata 加密卷）上的文件即使存在也 404（与分享面同一根因）。
		_, fileFound := s.locateSource(context.Background(), owner, rel, "")
		if !fileFound && !s.allowsDefaultVolume(owner) {
			sendJSON(w, resp{Success: false, Message: msgFileNotFound}, http.StatusNotFound)
			return nil, false
		}
	}

	csStore, _ := s.checksums(context.Background(), owner, "")
	versions := make([]VersionInfo, 0, len(entries))
	for _, e := range entries {
		size := e.Info.Size()
		if e.HasLogicalSize {
			size = e.LogicalSize
		}
		fi := VersionInfo{
			Filename:  filepath.ToSlash(remotePath),
			VersionID: e.VersionID,
			Size:      size,
			// 版本 ID 为毫秒时间戳×1000+随机后缀（见 pkg/files 的 newVersionID），/1000 还原毫秒
			// 时间戳。`VersionIDTime` 的"回落 mtime"分支在此**已不可达**（非正 ID 被列表侧的
			// `parseVersionID` 过滤掉，见 version > 0 不变量），保留它只作防御——供未来若出现
			// 直接调用 `VersionIDTime` 的旁路时仍有确定行为。
			CreatedAt: files.VersionIDTime(e.VersionID, e.Info.ModTime()).Format(time.RFC3339),
		}
		// 尝试获取 checksum（per-tenant store，key = version/<rel>/<id>，与卷无关）
		if csStore != nil {
			if cs, ok := csStore.Get(verDir + "/" + e.Name); ok {
				fi.Checksum = cs
			}
		}
		versions = append(versions, fi)
	}
	// 版本 ID 是时间戳派生数值（越大越新）：ops.ReadDir 按文件名字典序返回 ⇒ 这里显式按
	// version_id 倒序（最近在前，文档/pageVersions 契约）。不乱序会让 UI 把最旧版本当最新。
	sort.SliceStable(versions, func(i, j int) bool { return versions[i].VersionID > versions[j].VersionID })
	return versions, true
}

// restoreVersionHandler 处理 POST /api/versions/restore?filename=xxx&version_id=xxx。
func (s *Service) HandleRestore(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, resp{Success: false, Message: msgVersionServiceUnavailable}, http.StatusServiceUnavailable)
		return
	}
	owner, remotePath, targetRel, ok := s.ResolveVersionRestoreTarget(w, r)
	if !ok {
		return
	}

	// 文件级互斥（T6c move 锁架构延伸）：restore 会写回 user 文件（可能与其 home 卷不同），
	// 与并发 move（复制→删源）共用同 rel 锁——无锁时 move 删源后 restore 可能把文件写回源卷，
	// 与目标卷副本并存（AD-4 破坏）；持锁后并发 move 期间 restore 409。
	release, locked := s.AcquireVersionFileLock(w, r, owner, targetRel, remotePath, "version_restore")
	if !locked {
		return
	}
	defer release()

	versionIDStr := r.URL.Query().Get("version_id")
	// A2-D 跨卷定位：版本文件可能留在 user 文件曾所在的卷（跨卷 move 后版本不迁移）。
	verLoc, verRel, verInfo, ok := s.FindRestoreVersionFile(w, r, owner, remotePath, versionIDStr)
	if !ok {
		return
	}
	// 版本文件尺寸一律取**逻辑（用户可见明文）长度**（P1 修复，2026-10-19）：at-rest 加密卷上
	// `Stat().Size()` 是**密文**长度（C = P + 每块 28B 头，见 storage.Root.LogicalSize 注释），
	// 而恢复写入的是明文、配额预留/结算/释放一律按逻辑长度（docs/api.md）。此前用
	// `verInfo.Size()`（源自 Root().Stat）⇒ 加密卷上按密文记账，且声明的 ClientSize 大于
	// 实际可读明文 ⇒ 流式写规划越界/失败。
	verSize := versionLogicalSize(verLoc, verRel, verInfo)

	// 目标卷 = user 文件**当前**所在卷（AD-4：不因跨卷恢复分叉出双份；版本字节不迁移，
	// 配额仍计在原卷池）。文件已不可定位（已删除）→ 回落版本文件所在卷（与旧孤儿恢复一致）。
	dstTnt, dstVol := s.ResolveRestoreDestination(r.Context(), owner, targetRel, verLoc)
	dstRoot := dstTnt.Root()

	// 先保存当前版本（回滚前备份）到目标卷（文件所在卷），备份失败时返回 500 拒绝执行恢复
	if !s.BackupBeforeRestore(w, r, remotePath, versionIDStr, owner, dstTnt) {
		return
	}

	// P4/P5 配额（I3 修复）：恢复把版本文件拷回 user 桶（覆盖当前文件），本质是新增
	// user 桶字节——缺失配额可反复 restore 突破租户上限。与 upload 对齐：TryReserve(版本大小)
	// 预留 → 拷贝成功后 Adjust(prev, actual)（覆盖写）/ Commit(actual)（新文件）；失败 Release()。
	// scope 按目标 user 桶 rel 解析（与 upload 同一键），子目录配额逐级检查自动生效。
	// 卷容量池同族（T6c 安全② reserve-then-commit）：恢复新增/覆盖的 user 字节先 TryReserve
	// **目标卷**容量池（user 字节物理落在目标卷，写前封顶），任一侧配额不足 → 507 拒绝恢复。
	scope, pool, res, poolRes, prev, releaseRes, ok := s.ReserveRestoreQuota(w, r, remotePath, owner, targetRel, dstTnt, verSize)
	if !ok {
		return
	}

	// 拷贝版本文件到目标位置：同卷 → 原地覆盖（既有语义，权限 0644）；跨卷 → 跨根复制
	// （temp + fsync + 原子 rename，MkdirAll 目标父目录），避免把文件写回源卷造成双份。
	written, ok := s.RestoreCopyVersionFile(&versionRestoreCopyCtx{
		w: w, r: r, remotePath: remotePath, versionIDStr: versionIDStr,
		owner: owner, verLoc: verLoc, verRel: verRel, verSize: verSize, dstRoot: dstRoot, dstVol: dstVol,
		targetRel: targetRel, releaseRes: releaseRes,
	})
	if !ok {
		return
	}

	// P4/P5 配额对账：覆盖写 Adjust(prev, written) + Release 预留；新文件 Commit(written)。
	// owner 全局 scope 与卷容量池同语义（卷池侧同样 reserve-then-commit，物理字节入卷池）。
	// `written` 是明文逻辑字节；加密卷记账口径必须是物理字节（与上传/删除同源）。
	s.SettleRestoreQuota(scope, pool, res, poolRes, prev, restorePhysSize(dstRoot, written))

	// 更新 checksum（per-tenant store，key = user 桶相对路径）
	checksum, ok := s.UpdateRestoredChecksum(w, r, dstRoot, dstVol, targetRel, remotePath, versionIDStr)
	if !ok {
		return
	}

	// C3 修复：版本恢复覆盖/新写目标文件后，重算配套 meta sidecar（主文件内容已变，
	// meta/<rel>.meta 须同步——否则 meta 描述旧版哈希/内容、主文件与 meta 永久不一致）。
	// 与上传 writeFileSettle 的到达即建同一入口（WriteMeta 幂等覆盖 + 配额 Adjust）。
	if mErr := s.FilesMetaWriteAfterRestore(dstRoot, owner, targetRel); mErr != nil {
		s.log().Warn("版本恢复后 meta 重算失败（读侧将不校验）", "file_name", remotePath, "error", mErr)
	}

	s.audit(r.Context(), Record{
		Action: "version_restore", ObjectType: "file", Object: remotePath,
		Result: ResultSuccess, Detail: "version_id=" + versionIDStr,
	})
	s.log().Info("文件版本已恢复", "file_name", remotePath, "version_id", versionIDStr)
	// 版本恢复 = 文件内容变更（回滚到旧版本）——发布 version 事件供订阅者
	// （WebUI 实时刷新 / 连续同步 watch）感知。rel 用 targetRel 去 user/ 前缀
	// （与 files 层 publishFileEvent 的 rel 形态一致：无前缀相对路径）；
	// size = 恢复后文件大小。
	s.emitVersionEvent(r.Context(), files.EventVersion, storage.NormalizeOwner(owner), strings.TrimPrefix(targetRel, "user/"), written)
	sendJSON(w, resp{Success: true, Message: fmt.Sprintf("已恢复版本 %s", versionIDStr), Checksum: checksum}, http.StatusOK)
}

// resolveVersionRestoreTarget 解析并校验**版本操作**请求（filename / version_id / 路径 / 版本
// 特性 / 租户视图），任一失败已回包并返回 ok=false。
func (s *Service) ResolveVersionRestoreTarget(w http.ResponseWriter, r *http.Request) (string, string, string, bool) {
	filename := r.URL.Query().Get("filename")
	versionIDStr := r.URL.Query().Get("version_id")
	if filename == "" || versionIDStr == "" {
		sendJSON(w, resp{Success: false, Message: "filename 和 version_id 不能为空"}, http.StatusBadRequest)
		return "", "", "", false
	}

	remotePath, err := pathguard.ValidateFilePath(filename)
	if err != nil {
		sendJSON(w, resp{Success: false, Message: msgInvalidFilename}, http.StatusBadRequest)
		return "", "", "", false
	}

	cfg := s.cfgOrDefault()
	if !cfg.Versioning.Enabled {
		sendJSON(w, resp{Success: false, Message: msgVersioningDisabled}, http.StatusNotImplemented)
		return "", "", "", false
	}

	owner := authn.ActorFrom(r.Context())
	baseTnt := s.tenant(owner)
	if baseTnt == nil || baseTnt.Root() == nil {
		sendJSON(w, resp{Success: false, Message: msgFileNotFound}, http.StatusNotFound)
		return "", "", "", false
	}
	targetRel, relOK := baseTnt.UserRel(remotePath)
	if !relOK {
		sendJSON(w, resp{Success: false, Message: msgInvalidPath}, http.StatusBadRequest)
		return "", "", "", false
	}
	return owner, remotePath, targetRel, true
}

// acquireVersionFileLock 获取文件级互斥（T6c move 锁架构延伸）：restore 会写回 user 文件
// （可能与其 home 卷不同），与并发 move（复制→删源）共用同 rel 锁——无锁时 move 删源后
// restore 可能把文件写回源卷，与目标卷副本并存（AD-4 破坏）；持锁后并发 move 期间 409。
func (s *Service) AcquireVersionFileLock(w http.ResponseWriter, r *http.Request, owner, targetRel, remotePath, auditAction string) (func(), bool) {
	// nil 安全（判据 39/42）：锁能力未注入 ⇒ **fail-closed 503**，绝不「静默无锁」继续
	// （版本恢复/删除与并发 move 共用同 rel 锁，无锁会破坏 AD-4 不变式）。
	if s == nil || s.lockFile == nil {
		sendJSON(w, resp{Success: false, Message: msgVersionServiceUnavailable}, http.StatusServiceUnavailable)
		return nil, false
	}
	release, locked := s.lockFile(owner, targetRel)
	if !locked {
		s.audit(r.Context(), Record{
			Action: auditAction, ObjectType: "file", Object: remotePath,
			Result: ResultDenied, Detail: "文件正在移动/上传中",
		})
		sendJSON(w, resp{Success: false, Message: "文件正在移动/上传中，请稍后重试"}, http.StatusConflict)
		return nil, false
	}
	return release, true
}

// findRestoreVersionFile 跨卷定位版本文件（A2-D：版本文件可能留在 user 文件曾所在的卷，
// 跨卷 move 后版本不迁移）；stat 失败记 Error 并 500，未命中按「版本不存在」404。
func (s *Service) FindRestoreVersionFile(w http.ResponseWriter, r *http.Request, owner, remotePath, versionIDStr string) (*files.VersionLocation, string, os.FileInfo, bool) {
	verLoc, verRel, verInfo, found, ferr := s.fileService.FindVersionFile(owner, remotePath, versionIDStr)
	if ferr != nil {
		s.log().Error("stat 版本文件失败", "file_name", remotePath, "error", ferr)
		sendJSON(w, resp{Success: false, Message: "访问版本文件失败"}, http.StatusInternalServerError)
		return nil, "", nil, false
	}
	if !found {
		s.audit(r.Context(), Record{
			Action: "version_restore", ObjectType: "file", Object: remotePath,
			Result: ResultError, Detail: msgVersionFileMissing + versionIDStr,
		})
		sendJSON(w, resp{Success: false, Message: msgVersionFileMissing}, http.StatusNotFound)
		return nil, "", nil, false
	}
	return verLoc, verRel, verInfo, true
}

// resolveRestoreDestination 确定恢复目标卷：目标卷 = user 文件**当前**所在卷（AD-4：不因
// 跨卷恢复分叉出双份；版本字节不迁移，配额仍计在原卷池）。文件已不可定位（已删除）→
// 回落版本文件所在卷（与旧孤儿恢复一致）。
func (s *Service) ResolveRestoreDestination(ctx context.Context, owner, targetRel string, verLoc *files.VersionLocation) (*storage.Tenant, string) {
	dstTnt, dstVol := verLoc.Tenant, verLoc.VolumeName
	if s.locateFile != nil {
		if res, ok := s.locateFile(owner, targetRel); ok && res.Tenant != nil {
			tnt, vol := res.Tenant, res.VolumeName
			dstTnt, dstVol = tnt, vol
		}
	}
	return dstTnt, dstVol
}

// backupBeforeRestore 在恢复执行前保存当前版本（回滚前备份）到目标卷（文件所在卷），
// 备份失败时记审计 + 500 拒绝执行恢复并返回 false。
func (s *Service) BackupBeforeRestore(w http.ResponseWriter, r *http.Request, remotePath, versionIDStr, owner string, dstTnt *storage.Tenant) bool {
	if _, err := s.files().SaveVersion(r.Context(), remotePath, dstTnt, owner); err != nil {
		s.audit(r.Context(), Record{
			Action: "version_restore", ObjectType: "file", Object: remotePath,
			Result: ResultError, Detail: "恢复前备份失败: " + versionIDStr,
		})
		s.log().Error("恢复版本前备份失败", "file_name", remotePath, "error", err)
		sendJSON(w, resp{Success: false, Message: "恢复版本前备份失败，已中止"}, http.StatusInternalServerError)
		return false
	}
	return true
}

// reserveRestoreQuota 为恢复预留配额（P4/P5 I3 修复）：TryReserve(版本大小) → 覆盖写
// Adjust(prev, actual) / 新文件 Commit(actual) / 失败 Release()。scope 按目标 user 桶
// rel 解析（与 upload 同一键），卷容量池同族（T6c 安全② reserve-then-commit），任一侧
// 配额不足 → 507 拒绝恢复（ok=false）。
func (s *Service) ReserveRestoreQuota(w http.ResponseWriter, r *http.Request, remotePath, owner, targetRel string, dstTnt *storage.Tenant, verSize int64) (*quota.Scope, *quota.Pool, *quota.Reservation, *quota.Reservation, int64, func(), bool) {
	scope := s.scopeFor(owner, targetRel)
	pool := s.poolForTenant(dstTnt)
	phys := files.RootPhysSizer(dstTnt.Root())
	newPhys := verSize
	if phys != nil {
		// verSize 是版本文件逻辑（明文）长度；加密卷上写入落盘是物理字节，双账本按物理口径预留。
		newPhys = phys(verSize)
	}
	prev := int64(0)
	if st, statErr := dstTnt.Root().Stat(targetRel); statErr == nil {
		prev = st.Size()
	}
	// 覆盖写只预留净增量：旧目标文件字节已在账上，全量预留会让配额恰好用满时的
	// 同大小/缩小恢复被 507 误拒（与上传/备份覆盖写同口径）。
	reserveSize := max(newPhys-prev, 0)
	var res, poolRes *quota.Reservation
	if scope != nil {
		// **暂不排队**（保留 TryReserve）：本路径的等待语义需先定（哪些调用方期望「立即 507」、
		// 哪些期望「排队等空间」），否则会把测试/交互从「立即失败」变成 30s 等待（实测 pkg/server 整包超时 ✗）。
		// 排队收敛待「该路径的等待语义」裁定后单独进行（R36-a 已登记为 pending）。
		rr, reserveErr := scope.TryReserve(reserveSize)
		if reserveErr != nil {
			s.audit(r.Context(), Record{
				Action: "version_restore", ObjectType: "file", Object: remotePath,
				Result: ResultError, Detail: "存储配额不足，拒绝恢复",
			})
			sendJSON(w, resp{Success: false, Message: msgStorageQuotaExceeded}, http.StatusInsufficientStorage)
			return nil, nil, nil, nil, 0, nil, false
		}
		res = rr
	}
	if pool != nil {
		// **暂不排队**（保留 TryReserve）：本路径的等待语义需先定（哪些调用方期望「立即 507」、
		// 哪些期望「排队等空间」），否则会把测试/交互从「立即失败」变成 30s 等待（实测 pkg/server 整包超时 ✗）。
		// 排队收敛待「该路径的等待语义」裁定后单独进行（R36-a 已登记为 pending）。
		rr, reserveErr := pool.TryReserve(reserveSize)
		if reserveErr != nil {
			if res != nil {
				res.Release()
			}
			s.audit(r.Context(), Record{
				Action: "version_restore", ObjectType: "file", Object: remotePath,
				Result: ResultError, Detail: "卷容量不足，拒绝恢复",
			})
			sendJSON(w, resp{Success: false, Message: msgStorageQuotaExceeded}, http.StatusInsufficientStorage)
			return nil, nil, nil, nil, 0, nil, false
		}
		poolRes = rr
	}
	releaseRes := func() {
		if res != nil {
			res.Release()
		}
		if poolRes != nil {
			poolRes.Release()
		}
	}
	return scope, pool, res, poolRes, prev, releaseRes, true
}

// restorePhysSize 把恢复写入的逻辑字节换算为目标卷的记账字节（物理口径，与上传/删除同源）；
// 非加密卷恒等返回。
func restorePhysSize(root *storage.Root, n int64) int64 {
	if f := files.RootPhysSizer(root); f != nil {
		return f(n)
	}
	return n
}

// versionRestoreCopyCtx 承载版本恢复还原所需的上下文（响应端点 + 版本来源 + 目标位置 +
// 配额释放函数），由 restoreVersionHandler 构造、restoreCopyVersionFile 消费。
type versionRestoreCopyCtx struct {
	w            http.ResponseWriter
	r            *http.Request
	owner        string
	remotePath   string
	versionIDStr string
	verLoc       *files.VersionLocation
	verRel       string
	verSize      int64 // 版本文件的**逻辑（明文）长度**：与 reserveRestoreQuota 同源（见 versionLogicalSize）
	dstRoot      *storage.Root
	dstVol       string
	targetRel    string
	releaseRes   func()
}

// restoreCopyVersionFile 把版本文件拷贝到目标位置：同卷 → 原地覆盖（既有语义，权限 0644）；
// 跨卷 → 跨根复制（temp + fsync + 原子 rename，MkdirAll 目标父目录），避免把文件写回源卷
// 造成双份。任何失败已释放预留、记审计 + 500 并返回 ok=false。
func (s *Service) RestoreCopyVersionFile(rc *versionRestoreCopyCtx) (int64, bool) {
	var written int64
	if rc.dstVol == rc.verLoc.VolumeName {
		// 统一写内核：恢复目标 = 用户可见写（原子 + sidecar 内置 + 台账）。
		// NoLock：acquireVersionFileLock 已持锁；NoQuota：reserveRestoreQuota 已双预留，
		// 由 settleRestoreQuota 结算——WriteTarget 只落盘 + sidecar + 台账，不再二次记账。
		src, oerr := rc.verLoc.Tenant.Root().OpenDecrypted(rc.verRel)
		if oerr != nil {
			rc.releaseRes()
			s.audit(rc.r.Context(), Record{
				Action: "version_restore", ObjectType: "file", Object: rc.remotePath,
				Result: ResultError, Detail: "打开版本文件失败: " + rc.versionIDStr,
			})
			sendJSON(rc.w, resp{Success: false, Message: "打开版本文件失败"}, http.StatusInternalServerError)
			return 0, false
		}
		defer src.Close()

		// 版本恢复：**必须传真实长度**（P2 修复，2026-10-19）。此前恒传 -1（未知长度）——
		// 对加密卷（secretdata）而言「可 seek 源 + 未知长度」会命中 `ErrUnknownSourceSize`
		// 守卫（流式分块规划需要确定长度）⇒ 版本恢复到加密卷恒失败（旧实现同样失败，但错误
		// 文案误导为「空文件不可分块」）。
		//
		// 尺寸取 `rc.verSize`（版本查找结果的**逻辑长度**）而**不是**现场 Stat：它与配额预留
		// （reserveRestoreQuota）**同源**，且加密卷上按明文长度（见 versionLogicalSize）——
		// 否则声明长度与预留金额不一致、且可能大于实际可读明文。
		res, werr := s.fileService.WriteTarget(rc.r.Context(), files.WriteTargetInput{
			Owner: rc.owner, RemotePath: strings.TrimPrefix(rc.targetRel, "user/"),
			Volume: rc.dstVol, Verify: false, NoLock: true, NoQuota: true, NoRecord: true,
			ClientSize: rc.verSize,
		}, src)
		if werr != nil {
			rc.releaseRes()
			s.audit(rc.r.Context(), Record{
				Action: "version_restore", ObjectType: "file", Object: rc.remotePath,
				Result: ResultError, Detail: "恢复文件失败: " + werr.Error(),
			})
			sendJSON(rc.w, resp{Success: false, Message: "恢复文件失败"}, http.StatusInternalServerError)
			return 0, false
		}
		written = res.Size
	} else {
		var err error
		written, err = s.crossCopy(rc.r.Context(), rc.verLoc.Tenant.Root(), rc.dstRoot, rc.verRel, rc.targetRel)
		if err != nil {
			rc.releaseRes()
			s.audit(rc.r.Context(), Record{
				Action: "version_restore", ObjectType: "file", Object: rc.remotePath,
				Result: ResultError, Detail: "跨卷恢复文件失败: " + rc.versionIDStr,
			})
			s.log().Error("跨卷恢复版本失败", "file_name", rc.remotePath, "from", rc.verLoc.VolumeName,
				"to", rc.dstVol, "error", err)
			sendJSON(rc.w, resp{Success: false, Message: "恢复文件失败"}, http.StatusInternalServerError)
			return 0, false
		}
	}
	return written, true
}

// settleRestoreQuota 恢复后的配额对账（P4/P5）：覆盖写 Adjust(prev, written) + Release
// 预留；新文件 Commit(written)。owner 全局 scope 与卷容量池同语义（卷池侧同样
// reserve-then-commit，物理字节入卷池）。
func (s *Service) SettleRestoreQuota(scope *quota.Scope, pool *quota.Pool, res, poolRes *quota.Reservation, prev, written int64) {
	if res != nil {
		if prev > 0 {
			scope.Adjust(prev, written)
			res.Release()
		} else {
			res.Commit(written)
		}
	}
	if poolRes != nil {
		if prev > 0 {
			pool.Adjust(prev, written)
			poolRes.Release()
		} else {
			poolRes.Commit(written)
		}
	}
}

// updateRestoredChecksum 计算恢复后文件的 checksum 并写入 per-tenant store（key = user
// 桶相对路径）；计算失败记审计 + 500 并返回 ok=false。
func (s *Service) UpdateRestoredChecksum(w http.ResponseWriter, r *http.Request, dstRoot *storage.Root, dstVol, targetRel, remotePath, versionIDStr string) (string, bool) {
	// nil 安全（判据 42）：摘要能力未注入 ⇒ 视为「算不出摘要」按 500 处理（不 panic）。
	if s == nil || s.fileChecksum == nil {
		sendJSON(w, resp{Success: false, Message: "计算文件校验和失败"}, http.StatusInternalServerError)
		return "", false
	}
	checksum, err := s.fileChecksum(dstRoot, targetRel)
	if err != nil {
		s.audit(r.Context(), Record{
			Action: "version_restore", ObjectType: "file", Object: remotePath,
			Result: ResultError, Detail: "计算文件校验和失败: " + versionIDStr,
		})
		sendJSON(w, resp{Success: false, Message: "计算文件校验和失败"}, http.StatusInternalServerError)
		return "", false
	}
	if cs, ok := s.checksums(r.Context(), authn.ActorFrom(r.Context()), dstVol); ok && cs != nil {
		// 卷维度键（§15.1.1）：恢复写回的是**目标卷**上的文件 ⇒ checksum 必须记在该卷，
		// 否则 list/stat 按卷读会命中其它卷的同名记录或 miss。
		setLedgerVolume(cs, dstVol, targetRel, checksum)
	}
	return checksum, true
}

// gcAllExpiredVersionsPass 执行一轮整仓版本 GC：遍历默认卷租户缓存的已知 owner，对每个
// owner 的 version 桶根做保留期清理（files.VersionDirs 枚举各 rel，逐目录调
// GCExpiredVersions）。只做保留期清理、不做上限截断（上限截断随写入路径被动执行）；
// versioning 未启用或 retention<=0 时为空操作。
//
// owner 名单从默认卷根磁盘扫描取得（storage.ListOwners：内存缓存只有已访问的租户，
// 仅靠缓存会漏掉已落盘但尚未访问的租户）；VolSet 未装配（旧装配路径）时默认卷根即唯一根。
func (s *Service) GCOnce() {
	if s == nil {
		return
	}
	cfg := s.cfgOrDefault()
	if !cfg.Versioning.Enabled || cfg.Versioning.Retention <= 0 {
		return
	}
	if s.globalRoot == nil {
		return
	}
	owners := s.files().VersionOwners()
	if len(owners) == 0 {
		owners = storage.ListOwners(s.globalRoot)
	}
	for _, owner := range owners {
		for _, loc := range s.files().VersionDirs(owner) {
			s.files().GCExpiredVersions(owner, loc.Rel)
		}
	}
}

// deleteVersionHandler 处理 DELETE /api/versions?filename=xxx&version_id=xxx。
func (s *Service) HandleDelete(w http.ResponseWriter, r *http.Request) {
	if s == nil {
		sendJSON(w, resp{Success: false, Message: msgVersionServiceUnavailable}, http.StatusServiceUnavailable)
		return
	}
	owner, remotePath, userRel, ok := s.ResolveVersionRestoreTarget(w, r)
	if !ok {
		return
	}

	// 文件级互斥（T6c move 锁架构延伸）：版本删除与同 rel 的 move/上传/恢复共用锁，
	// 避免与并发 restore（恢复前备份）等操作交错。
	release, locked := s.AcquireVersionFileLock(w, r, owner, userRel, remotePath, "version_delete")
	if !locked {
		return
	}
	defer release()

	versionIDStr := r.URL.Query().Get("version_id")
	// A2-D 跨卷定位：版本文件可能留在 user 文件曾所在的卷（跨卷 move 后版本不迁移）。
	verLoc, verRel, delSize, ok := s.FindDeleteVersionFile(w, r, owner, remotePath, versionIDStr)
	if !ok {
		return
	}
	// P5 版本桶配额：删除前记录文件大小，删除成功后释放**版本所在卷**的版本桶 Scope 与卷池。
	// 释放口径与写入/结算**同源**（独立复审「释放≠结算」类根治，2026-10-18）：必须在删除
	// **之前**取卷自报实测足迹（`findDeleteVersionFile` 只给了 Stat 尺寸）——否则对 secretdata
	// （parity + meta pad）少释放 ⇒ 幽灵占用/假 507。
	delSize = s.fileService.ReleaseChargeFor(verLoc.Tenant, owner, verRel, delSize)
	if !s.RemoveVersionFileForRequest(w, r, remotePath, versionIDStr, verLoc, verRel) {
		return
	}
	s.fileService.ReleaseVersionUsage(verLoc.Tenant, owner, delSize)

	// 实删对象的**规范 id**：来自 FindVersionFile 回传的 verRel（路径段由 `FormatInt(id)` 生成），
	// 与 `SaveVersion` 记录 checksum 时使用的 key 形态**逐字一致**。
	canonicalID := filepath.Base(verRel)

	// 清理 checksumStore 中对应的版本记录（key = 版本文件的 rel，无 owner 前缀，与卷无关）。
	// **必须用规范 verRel**：写侧的 key 由 SaveVersion 生成；若此处用**原始请求串**拼 key，
	// 非规范拼写（如 `?version_id=%2B5` ⇒ 原始串 "+5"，而盘上与 checksum 里都是 "5"）会出现
	// "文件按规范名删掉、checksum 条目留在原名下"的**孤儿**（F37 复审发现的分叉）。
	if cs, ok := s.checksums(r.Context(), owner, ""); ok && cs != nil {
		cs.Delete(verRel)
	}

	s.audit(r.Context(), Record{
		Action: "version_delete", ObjectType: "file", Object: remotePath,
		Result: ResultSuccess, Detail: "version_id=" + canonicalID,
	})
	// 版本删除非内容变更（版本文件移除）——发布 version 事件（size=0）供订阅者
	// 感知版本历史变化（WebUI 版本面板 / 连续同步 watch 需要）。
	s.emitVersionEvent(r.Context(), files.EventVersion, storage.NormalizeOwner(owner), strings.TrimPrefix(userRel, "user/"), 0)
	sendJSON(w, resp{Success: true, Message: "版本已删除"}, http.StatusOK)
}

// findDeleteVersionFile 跨卷定位版本文件（A2-D：版本文件可能留在 user 文件曾所在的卷，
// 跨卷 move 后版本不迁移）并记录删除释放的 fallback 大小；stat 失败记 Error 并 500，
// 未命中按「版本不存在」404。
//
// 大小口径：必须用 `Stat().Size()`（物理，加密卷上即密文长度，与 SaveVersion 提交的
// `physicalCharge(root, written)` 同口径）；卷自报实测足迹由调用方 `ReleaseChargeFor`
// 优先覆盖。此前用 `versionLogicalSize`（明文 P）作 fallback ⇒ 加密卷无足迹能力时
// 每次删版本少释放 (C-P)，version 桶配额永久幽灵占用（实测 60B 明文残留 52B）。
func (s *Service) FindDeleteVersionFile(w http.ResponseWriter, r *http.Request, owner, remotePath, versionIDStr string) (*files.VersionLocation, string, int64, bool) {
	verLoc, verRel, verInfo, found, ferr := s.fileService.FindVersionFile(owner, remotePath, versionIDStr)
	if ferr != nil {
		s.log().Error("stat 版本文件失败", "file_name", remotePath, "error", ferr)
		sendJSON(w, resp{Success: false, Message: "访问版本文件失败"}, http.StatusInternalServerError)
		return nil, "", 0, false
	}
	if !found {
		s.audit(r.Context(), Record{
			Action: "version_delete", ObjectType: "file", Object: remotePath,
			Result: ResultError, Detail: msgVersionFileMissing + versionIDStr,
		})
		sendJSON(w, resp{Success: false, Message: msgVersionFileMissing}, http.StatusNotFound)
		return nil, "", 0, false
	}
	delSize := int64(0)
	if verInfo != nil {
		delSize = verInfo.Size()
	}
	return verLoc, verRel, delSize, true
}

// versionLogicalSize 返回版本文件的**逻辑（用户可见明文）长度**：配额预留/结算/释放与写路径
// 声明一律按它记账（P1 修复，2026-10-19）。
//
// 为何不能用 `Stat().Size()`：at-rest 加密卷上它是**密文**长度（C = P + 每块 28B 头，见
// `storage.Root.LogicalSize` 注释），而版本文件是经 `OpenFileEncrypted` 写入的（加密卷上为
// 密文）、恢复时经 `OpenDecrypted` 读出的却是**明文** P 字节 ⇒ 按 C 记账会多计（满额时误 507），
// 且声明的 ClientSize = C > P 会让流式分块规划越界。`docs/api.md` 明确要求配额释放用
// `Root.LogicalSize`。
//
// 非加密卷上 LogicalSize 等同 Stat().Size()（无额外代价）；加密卷上 O(块数) 次短读（版本恢复
// 为低频一次性操作，可接受）。LogicalSize 不可用（报错）时回落 `verInfo.Size()`（best-effort，
// 不劣于旧行为）。
func versionLogicalSize(loc *files.VersionLocation, verRel string, verInfo os.FileInfo) int64 {
	if loc != nil {
		if n, err := loc.Tenant.Root().LogicalSize(verRel); err == nil {
			return n
		}
	}
	if verInfo != nil {
		return verInfo.Size()
	}
	return 0
}

// removeVersionFileForRequest 按请求路径删除版本文件本身（DELETE /api/versions 专用）：
// 已不存在按「版本不存在」404，其它删除失败 500，均返回 false（不再执行后续的配额释放
// 与 checksum 清理）。
func (s *Service) RemoveVersionFileForRequest(w http.ResponseWriter, r *http.Request, remotePath, versionIDStr string, verLoc *files.VersionLocation, verRel string) bool {
	if err := verLoc.Tenant.Root().Remove(verRel); err != nil {
		if os.IsNotExist(err) {
			s.audit(r.Context(), Record{
				Action: "version_delete", ObjectType: "file", Object: remotePath,
				Result: ResultError, Detail: msgVersionFileMissing + versionIDStr,
			})
			sendJSON(w, resp{Success: false, Message: msgVersionFileMissing}, http.StatusNotFound)
		} else {
			s.audit(r.Context(), Record{
				Action: "version_delete", ObjectType: "file", Object: remotePath,
				Result: ResultError, Detail: "删除版本文件失败: " + versionIDStr,
			})
			sendJSON(w, resp{Success: false, Message: "删除版本文件失败"}, http.StatusInternalServerError)
		}
		return false
	}
	return true
}

// ledgerSetVolume 把摘要写入卷维度键（卷实现 VolumeKeyedStore 时），否则回落平面键。
func setLedgerVolume(ledger ChecksumStore, vol, rel, sum string) {
	if vol != "" {
		if v, ok := ledger.(volumeKeyedStore); ok {
			v.SetInVolume(vol, rel, sum)
			return
		}
	}
	ledger.Set(rel, sum)
}

// volumeKeyedStore 是「按卷维度记摘要」的可选能力（实现方在 pkg/checksum）。
type volumeKeyedStore interface {
	SetInVolume(vol, rel, sum string)
}
