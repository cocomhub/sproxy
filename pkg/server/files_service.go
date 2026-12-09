// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// files_service.go 是 `pkg/files` 文件服务域的**装配适配**：把 Handlers 持有的装配项
// （配置、日志器、租户/配额/校验和/分块存储的懒建缓存、锁池、容量账本、卷路由与读定位、
// 版本策略、审计、计量）适配为 pkg/files 的**能力接口**（Option 构造），并把路由注册引用的
// 处理器转为一行的薄适配（本文件放分块族；只读面在 list_handler.go，下载/stat 在
// download_handler.go；写面在 upload_handler.go / rename_handler.go / delete_handler.go）。
//
// 装配形态：`filesRuntime`（本文件）实现领域声明的全部能力接口，装配点只需把它传给
// `files.New` + 少量 Option（日志器取用函数、计量条件注入）。nil 语义（未装配卷集合/容量）
// 在适配器内部判 nil → 返回 nil 接口，不再需要逐字段 typed-nil 守卫。
package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/externalsource"

	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/volume"

	"github.com/cocomhub/sproxy/pkg/checksum"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/metrics"
	"github.com/cocomhub/sproxy/pkg/server/searchview"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// filesStorageManager 把 *capacity.StorageManager 适配为 files.StorageManager。
// 子包不得见 capacity.StorageCategory，故类别由本适配器固定为 CategoryChunked。
type filesStorageManager struct {
	m *capacity.StorageManager
	// waitTimeout 是容量排队等待上限（0 = capacity.DefaultWaitTimeout 30s）。**测试可注入缩短**：
	// 「容量故意打满断言 507」的用例各白等 30s，批量累计拖长 pkg/server 全量（CI 实测）。
	// 生产由 h.quotaWaitTimeout（测试瞬态 opt）透传；恒 0 = 生产语义不变。
	waitTimeout time.Duration
}

// WaitReserveChunked 预留分块上传的全局容量：**收敛到容量层等待入口**
// （capacity.StorageManager.WaitReserve）⇒ 容量不足时**排队重试**（释放唤醒 / ctx 取消 /
// 超时），而不是立即 507 —— 与配额层同款语义（用户裁定「严格上界预占 + 不够时继续队列重试等待」）。
// 保留本方法（P5 回退路径：quota 未装配时的全局容量回退）——**能力不丢失**。
func (a filesStorageManager) WaitReserveChunked(ctx context.Context, n int64) error {
	return a.m.WaitReserve(ctx, n, capacity.CategoryChunked, a.waitTimeout)
}
func (a filesStorageManager) ReleaseChunked(n int64) { a.m.Release(n, capacity.CategoryChunked) }
func (a filesStorageManager) Usage() int64           { return a.m.Usage() }
func (a filesStorageManager) MaxBytes() int64        { return a.m.MaxBytes() }

// filesRuntime 把 *Handlers 的装配能力适配为 pkg/files 的能力接口（Option 构造用）。
//
// **一个类型实现多个接口**：能力接口按消费方命名且方法集不相交（TenantResolver.TenantFor、
// VolumeRouter.Volumes/Tenant/Locate/Route、QuotaScopeProvider.ScopeFor、
// ChecksumLedgerProvider.ChecksumStoreFor、ChunkedUploads.UploadStoreFor/Capacity、
// Versioning.Enabled/MaxVersions、FileLocks.TryMark/Acquire、Auditor.Record、
// DownloadPathResolver.Resolve），故单个适配类型即可——装配层不再需要逐字段方法值。
//
// **nil 语义由适配器内部表达**：Volumes()/Capacity() 显式判 h.volSet/h.storageMgr 是否为
// nil 并返回 nil 接口——避免「nil 具体指针装入接口成为非 nil 接口」使领域的「未装配」判断失效。
type filesRuntime struct{ h *Handlers }

func (r filesRuntime) Actor(req *http.Request) string { return ownerFromRequest(req) }

func (r filesRuntime) Volumes() files.VolumeSet {
	if r.h.volSet == nil {
		return nil
	}
	return filesVolumeSet{Set: r.h.volSet, sinkHost: r.h}
}

// filesVolumeSet 把 *registry.Set 适配为 files.VolumeSet + files.ExternalVolumeSource：
// 外部卷目录浏览能力经 registry.Set.External(name).FS()（sync.FS）适配为领域接口。
// 嵌入 *registry.Set 继承 VolumeSet 方法（Default/All/ByName/Root/Pool），外部能力新增。
type filesVolumeSet struct {
	*registry.Set
	// sinkHost 是装配层（Handlers）引用：ExternalSink 需要 externalSinkFor（同一装配
	// 形状：trusted.Guard(Wrap) + staging 配额）——适配器自身不复制该逻辑。
	sinkHost *Handlers
}

// ExternalFS 实现 files.ExternalFSProvider（逻辑下沉 searchview，R78）。
func (s filesVolumeSet) ExternalFS(volName string) syncpkg.FS {
	return searchview.ExternalFS(s, s.sinkHost != nil && s.Set != nil, volName)
}

// ListDirView 实现 files.VolumeViewLister：经**卷视图**（VolumeView，含可信封装/容量/状态缓存
// 装饰）列出任意可见卷（本地 + 外部）的直接子项——list 与 sync/mirror/备份同一数据源
// （设计 §15.2 步骤 2/3，2026-10-29 收敛为唯一列举入口）。
//
// 键空间差异（共享卷 `<owner>/user/<rel>` / 独立卷 `user/<rel>`）由 `ResolveUserLocation`
// 统一处理，领域层只传 `(owner, subdir)`。缓存开关（`volume_state.disable`）不改变本能力，
// 只决定视图是否带缓存（装饰链在装配期决定）。
//
// 返回 supported=false = 卷集未装配 / 卷不存在或未授权（调用方按未命中处理，不泄存在性）。
func (s filesVolumeSet) ListDirView(ctx context.Context, volName, owner, subdir string) ([]files.ExternalEntry, bool, error) {
	if s.sinkHost == nil || s.Set == nil {
		return nil, false, nil
	}
	v, ok := s.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return nil, false, nil
	}
	fsys, ok := s.VolumeView(volName, registry.ViewUser)
	if !ok || fsys == nil {
		return nil, false, nil
	}
	loc, lerr := v.ResolveUserLocation(owner, subdir)
	if lerr != nil {
		return nil, true, &files.HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	entries, err := fsys.ListDir(ctx, loc.FSPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, true, nil // 目录不存在 = 空列表
		}
		return nil, true, err
	}
	out := make([]files.ExternalEntry, 0, len(entries))
	for _, e := range entries {
		fi := files.ExternalEntry{Name: e.Name, IsDir: e.IsDir, Size: e.Size, MTime: e.MTime}
		// 列举带 checksum（S3，2026-10-27）：底层 FS 自报整文件 SHA-256（secretdata 内存 meta
		// 直取，O(1)）→ 透传；否则留空（远端每文件读 sidecar = n 次往返，由消费方 stat 兜底）。
		if e.ChecksumType == "sha256" && e.Checksum != "" {
			fi.Checksum = e.Checksum
		}
		out = append(out, fi)
	}
	return out, true, nil
}

// ListAllView 委托 pkg/server/searchview（搜索索引直读；未实现能力的卷回落目录遍历）。
func (s filesVolumeSet) ListAllView(ctx context.Context, volName, owner string) ([]files.ExternalEntry, bool, error) {
	return searchview.ListAll(ctx, s, s.sinkHost != nil && s.Set != nil, volName, owner)
}

// CategoryOf 实现 files.VolumeTypeClassifier：把卷**类型 → schema category** 分类转发给
// registry.CategoryOf——「哪些类型是 wrapper」的唯一事实源（含 wrapper 处理层注册表的动态
// 投影，见 enclosure.RegisterWrapper → registry.MarkWrapperType）。领域包不得 import
// registry（门禁 R2），故经本适配器注入（装配处 WithVolumeTypeClassifier）。
//
// 无状态转发：不读嵌入的 *registry.Set（nil 也安全），故装配处传 `filesVolumeSet{Set: h.volSet}`
// 与其它适配器同形。
func (a filesVolumeSet) CategoryOf(typ string) string { return registry.CategoryOf(typ) }

// ExternalDeleter 实现 files.ExternalVolumeDeleter（C2，2026-10-06）：按卷名返回外部卷删除
// 能力。未知/非外部卷（本地卷）/FS 不可用 → nil（delete 走既有本地卷路径，零回归）。
// key 语义与上传 externalUploadSink 一致：ResolveUserPath 统一计算（owner 前缀/键空间适配）。
func (a filesVolumeSet) ExternalDeleter(name string) files.ExternalDeleter {
	// U2 统一取卷入口（本地卷同样可删——统一键空间）。
	fsys, ok := a.VolumeView(name, registry.ViewUser)
	if !ok || fsys == nil {
		return nil
	}
	v, vok := a.ByName(name)
	if !vok {
		return nil
	}
	return filesExternalDeleter{fs: fsys, v: v}
}

// ExternalSink 实现 files.ExternalSinkSource：按卷名返回外部卷写入面（UploadSink）。
// 分块上传外部卷（2026-10-22 缺陷修复）在 complete（可能跨进程重启）时按 session.Volume
// 重新解析写面。与 externalSinkFor 同一装配形状（trusted.Guard(Wrap) + staging 配额）。
// 未知卷/非外部卷（本地卷）→ nil（调用方 fail-closed，零回归）。
func (a filesVolumeSet) ExternalSink(owner, volName string) files.UploadSink {
	if h := a.sinkHost; h != nil {
		return h.externalSinkFor(owner, volName)
	}
	return nil
}

// filesExternalDeleter 把 sync.FS + 卷描述适配为 files.ExternalDeleter。
type filesExternalDeleter struct {
	fs syncpkg.FS
	v  volume.Volume
}

// ownerKey 把域侧 rel（user/<name>）映射为外部卷键（与 externalUploadSink 同一算法：
// 桶目录自身 "user" → 桶内空路径，防 "user/user" 残留）。基于 locator：ResolveUserLocation
// 解析 + FSPath 拼接（键拼接只在 FSPath，调用方不自行改路径）。
//
// 键空间**恒 owner 维度**（`<owner>/user/<rel>`，含嵌套封装卷）：所有外部卷走同一
// locator，调用方（上传/删除/列举/转存/镜像/du）不需要区分卷类型。
func (a filesExternalDeleter) ownerKey(owner, rel string) (string, error) {
	stripped := rel
	switch {
	case rel == "user":
		stripped = ""
	case strings.HasPrefix(rel, "user/"):
		stripped = strings.TrimPrefix(rel, "user/")
	}
	loc, err := a.v.ResolveUserLocation(owner, stripped)
	if err != nil {
		return "", err
	}
	return loc.FSPath(), nil
}

// StatSize 实现 files.ExternalDeleter。
func (a filesExternalDeleter) StatSize(ctx context.Context, _, owner, rel string) (int64, bool, error) {
	key, err := a.ownerKey(owner, rel)
	if err != nil {
		return 0, false, err
	}
	e, serr := a.fs.Stat(ctx, key)
	if serr != nil {
		return 0, false, serr
	}
	if e == nil {
		return 0, false, nil
	}
	if e.IsDir {
		return 0, true, nil
	}
	return e.Size, true, nil
}

// FileChecksum 实现 files.ExternalFileChecksum（评审 CRIT-1）：从外部卷 FS 流式读取明文
// 内容计算 SHA-256（hex）。外部卷（secretdata 等）的 FS 读即解密密文 → 明文指纹，与上传
// 时的客户端 checksum 可比。不可用/目录 → 返回错误（调用方 500 保留，不静默删）。
func (a filesExternalDeleter) FileChecksum(ctx context.Context, _, owner, rel string) (string, error) {
	key, err := a.ownerKey(owner, rel)
	if err != nil {
		return "", err
	}
	rc, oerr := a.fs.OpenRead(ctx, key)
	if oerr != nil {
		return "", oerr
	}
	defer rc.Close()
	h := sha256.New()
	if _, cerr := io.Copy(h, rc); cerr != nil {
		return "", cerr
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Delete 实现 files.ExternalDeleter。
func (a filesExternalDeleter) Delete(ctx context.Context, _, owner, rel string) error {
	key, err := a.ownerKey(owner, rel)
	if err != nil {
		return err
	}
	return a.fs.Delete(ctx, key)
}

func (r filesRuntime) Tenant(volName, owner string) *storage.Tenant {
	return r.h.volumeTenant(volName, owner)
}

func (r filesRuntime) Locate(owner, rel string) (files.FileLocation, bool) {
	return r.h.locateOwnerFileForFiles(owner, rel)
}

func (r filesRuntime) Route(ctx context.Context, owner, rel, explicitVol string, size int64, forceHomeVol string) (files.UploadRoute, error) {
	return r.h.routeUploadForFiles(ctx, owner, rel, explicitVol, size, forceHomeVol)
}

func (r filesRuntime) RouteTarget(ctx context.Context, owner, rel, volName string, size int64) (files.UploadRoute, error) {
	route, err := r.h.routeUploadForTarget(ctx, owner, rel, volName, size)
	if err != nil {
		return files.UploadRoute{}, err
	}
	return route, nil
}

func (r filesRuntime) ScopeFor(owner, rel string) *quota.Scope { return r.h.quotaScopeFor(owner, rel) }

// ChecksumStoreFor 直接返回装配层台账（本地/集群后端同接口）。
// 修复：此前只接受 `*checksum.ChecksumStore` ⇒ 集群后端被断言失败后返回 nil，
// 导致 list/search 的 checksum **恒空**、`RebuildChecksums` 直接报未装配。
func (r filesRuntime) ChecksumStoreFor(owner string) checksum.ChecksumStoreIface {
	return r.h.checksumStoreFor(owner)
}

func (r filesRuntime) UploadStoreFor(owner string) *files.UploadStore {
	return r.h.uploadStoreFor(owner)
}

func (r filesRuntime) Capacity() files.StorageManager {
	if r.h.storageMgr == nil {
		return nil
	}
	return filesStorageManager{m: r.h.storageMgr, waitTimeout: r.h.quotaWaitTimeout}
}

func (r filesRuntime) Enabled() bool { return r.h.cfgPtr.Load().Versioning.Enabled }

func (r filesRuntime) MaxVersions() int { return r.h.cfgPtr.Load().Versioning.MaxVersions }

func (r filesRuntime) Retention() time.Duration { return r.h.cfgPtr.Load().Versioning.Retention }

func (r filesRuntime) TryMark(owner, rel, value string) (func(), bool) {
	return r.h.tryMarkUploadingFile(owner, rel, value)
}

func (r filesRuntime) Acquire(owner, rel string) (func(), bool) {
	return r.h.acquireFileLock(owner, rel)
}

func (r filesRuntime) Resolve(req *http.Request) (files.DownloadPath, error) {
	return r.h.resolveDownloadPathForFiles(req)
}

// BucketFor 实现 files.BandwidthLimiter：按 owner 懒建 per-owner 带宽令牌桶
// （带宽限速开关 cfg.RateLimit.Bandwidth 关闭时恒 nil = 不限速，零回归）。
// 桶按 (owner) 缓存，互不影响（per-owner 隔离）；owner 桶容量/速率取配置
// rate_limit.bandwidth.per_owner_bps（bytes/sec）+ burst（默认 = 1 秒配额）。
func (r filesRuntime) BucketFor(owner string) *files.TokenBucket {
	cfg := r.h.cfgPtr.Load()
	if !cfg.RateLimit.Bandwidth.Enabled || cfg.RateLimit.Bandwidth.PerOwnerBPS <= 0 {
		return nil
	}
	return r.h.bwBucketFor(owner, cfg.RateLimit.Bandwidth.PerOwnerBPS, cfg.RateLimit.Bandwidth.Burst)
}

func (r filesRuntime) Record(ctx context.Context, action, object, result, detail string) {
	r.h.RecordAudit(ctx, AuditEvent{
		Action: action, ObjectType: "file", Object: object, Result: result, Detail: detail,
	})
}

// DedupEnabled 返回内容寻址去重是否启用（dedup.enabled 配置，默认关零回归）。
func (r filesRuntime) DedupEnabled() bool {
	return r.h.cfgPtr.Load().Dedup.Enabled
}

// DedupStoreFor 返回 owner 的 per-tenant 去重台账（未启用 → nil）。
// 台账路径：<tenant meta>/dedup.json（懒建缓存，重启扫描恢复）。
func (r filesRuntime) DedupStoreFor(owner string) *files.DedupStore {
	return r.h.dedupStoreFor(owner)
}

// resolveDownloadPathForFiles 把 resolveDownloadPath 的结果适配为子包的值类型，
// 并把 *downloadPathError 映射为子包的 HTTPError（子包不见该错误类型）。
func (h *Handlers) resolveDownloadPathForFiles(r *http.Request) (files.DownloadPath, error) {
	dp, err := h.resolveDownloadPath(r)
	if err != nil {
		return files.DownloadPath{}, toFilesHTTPError(err)
	}
	return files.DownloadPath{Filename: dp.Filename, VolumeName: dp.VolumeName, Tenant: dp.Tenant, Rel: dp.Rel, RedirectURL: dp.RedirectURL, Source: dp.Source, Ciphertext: dp.Ciphertext}, nil
}

// locateOwnerFileForFiles 把 locateOwnerFile 的结果适配为子包的值类型。
func (h *Handlers) locateOwnerFileForFiles(owner, rel string) (files.FileLocation, bool) {
	loc, found := h.locateOwnerFile(owner, rel)
	if !found || loc == nil {
		return files.FileLocation{}, false
	}
	return files.FileLocation{VolumeName: loc.volumeName, Tenant: loc.tenant}, true
}

// routeUploadForTarget 为统一写内核（WriteTarget 显式卷：S3 单对象 PUT / DAV / 版本恢复 /
// presign 直传登记）定卷：ACL 校验 + 写保护 + 单候选双预留，**不做唯一性查重**（覆盖写语义
// ——这些写面允许覆盖同 rel）。
func (h *Handlers) routeUploadForTarget(ctx context.Context, owner, rel, volName string, size int64) (files.UploadRoute, error) {
	if h.volSet == nil {
		return h.routeUploadForFiles(ctx, owner, rel, volName, size, "")
	}
	owner = normalizeOwner(owner)
	view := volume.AllowedVolumes(h.volSet.All(), owner)
	if len(view) == 0 {
		return files.UploadRoute{}, newRouteError(routeErrNotAllowed, http.StatusForbidden, msgVolumeNotAllowed, nil)
	}
	v, ok := h.volSet.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return files.UploadRoute{}, newRouteError(routeErrNotAllowed, http.StatusForbidden, msgVolumeNotAllowed, nil)
	}
	route, err := h.reserveVolume(ctx, owner, rel, v.Name, size)
	if err != nil {
		// 预留失败必须是契约错误（*files.HTTPError）：调用方（s3WriteError / DAV / presign）
		// 只认该类型，裸 *routeError 会退化成 500（配额满应 507、越权应 403）。
		return files.UploadRoute{}, toFilesHTTPError(err)
	}
	release := route.release
	return files.UploadRoute{
		VolumeName: route.volumeName, Tenant: route.tenant, Sink: route.sink,
		Scope: route.scope, ScopeRes: route.scopeRes, Pool: route.pool, PoolRes: route.poolRes,
		PhysSize: files.TenantPhysSizer(route.tenant),
		Release:  release,
	}, nil
}

// routeUploadForFiles 把 routeUpload 的结果适配为子包的值类型，
// 并把 *routeError 映射为子包的 HTTPError（保持状态码与文案逐字不变）。
func (h *Handlers) routeUploadForFiles(ctx context.Context, owner, rel, explicitVol string, size int64, forceHomeVol string) (files.UploadRoute, error) {
	route, err := h.routeUpload(ctx, owner, rel, explicitVol, size, forceHomeVol)
	if err != nil {
		return files.UploadRoute{}, toFilesHTTPError(err)
	}
	return files.UploadRoute{
		VolumeName: route.volumeName,
		Tenant:     route.tenant,
		Sink:       route.sink,
		Scope:      route.scope,
		ScopeRes:   route.scopeRes,
		Pool:       route.pool,
		PoolRes:    route.poolRes,
		PhysSize:   files.TenantPhysSizer(route.tenant),
		Release:    route.release,
	}, nil
}

// downloadPathForRemote 把**远程只读面**的 (owner, volName, remotePath) 解析为领域层的
// DownloadPath（D-2 后远程面直调域 API，故需要一个显式入参的解析器）。
//
// 为什么不能复用 resolveDownloadPath：后者是 **request 形状**的（读 ?filename/?kind/?volume，
// 并从 ctx 取 actor），而远程面的入参是「授权得出的 owner + 已授权卷 + 路径」——形状不同，
// 硬塞只会把「伪造 actor」这类 hack 固化下来。
//
// 语义（与既有 resolveDownloadPath 的普通文件分支对齐）：
//   - pathguard 校验路径（穿越/内部前缀一律拒 → 400）；
//   - 卷租户由 volumeTenant 解析（卷已由远程面授权，此处不再做 ACL 判定）；
//   - UserRel 映射到 user 桶内相对路径（功能桶不可达 → 400）。
func (h *Handlers) downloadPathForRemote(ctx context.Context, owner, volName, remotePath string) (files.DownloadPath, error) {
	rel0, err := pathguard.ValidateFilePath(remotePath)
	if err != nil {
		msg := errMsgInvalidFilename
		if remotePath == "" {
			msg = errMsgEmptyFilename
		}
		return files.DownloadPath{}, &files.HTTPError{Status: http.StatusBadRequest, Message: msg}
	}
	tnt := h.volumeTenant(volName, owner)
	// **外部卷远程读（2026-10-05 用户裁定：本期含 secretdata 持有者）**：持有节点
	// 数据可能是 secretdata 等外部卷（无 *storage.Tenant）——经装配层服务端读取源
	// （externalDownloadSource）构造 DownloadPath.Source，OpenPath/StatPath 的 Source
	// 分支解密转发（#735 已实现）。
	if tnt == nil || tnt.Root() == nil {
		return h.externalRemotePath(ctx, owner, volName, rel0, remotePath)
	}
	rel, ok := tnt.UserRel(rel0)
	if !ok {
		return files.DownloadPath{}, &files.HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	return files.DownloadPath{Filename: remotePath, Tenant: tnt, Rel: rel}, nil
}

// externalRemotePath 是 downloadPathForRemote 的外部卷分支（持有节点数据是 secretdata
// 等外部卷时）：经装配层服务端读取源构造 DownloadPath.Source（解密转发）。
func (h *Handlers) externalRemotePath(ctx context.Context, owner, volName, rel0, remotePath string) (files.DownloadPath, error) {
	fsys, ok := h.externalFSFor(volName)
	if !ok {
		return files.DownloadPath{}, &files.HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
	}
	v, ok := h.volSet.ByName(volName)
	if !ok {
		return files.DownloadPath{}, &files.HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
	}
	key, ok := externalVolumeKey(v, owner, rel0)
	if !ok {
		return files.DownloadPath{}, &files.HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
	}
	// 基于 locator：FS 键仅在此经 FSPath 拼接（唯一拼接点）。
	ownerKey := key
	e, serr := fsys.Stat(ctx, ownerKey)
	if serr != nil || e == nil || e.IsDir {
		return files.DownloadPath{}, &files.HTTPError{Status: http.StatusNotFound, Message: errMsgFileNotFound}
	}
	return files.DownloadPath{
		Filename: remotePath, VolumeName: volName,
		Rel: ownerKey, Source: externalsource.NewExternalSource(fsys, ownerKey, e, h.verifySkipped()),
	}, nil
}

// externalVolumeOps 实现 files.ExternalVolumeOps（评审 F1：外部卷对象的**硬删**入口）。
type externalVolumeOps struct{ h *Handlers }

// ExternalDelete 经装配层**同一可信链**删除外部卷对象：
// `Guard(Wrap(CapacityFS(raw)))` 的 Delete 完成「删主文件 + 联动删 sidecar + 释放卷级计数」。
//
// 不经回收站、不做 quarantine（远端后端无原子 rename）；`expectedChecksum` 非空时与 sidecar
// **记录**的整文件 SHA-256 交叉比对（不重算——远端整文件回读不可接受）。
func (o externalVolumeOps) ExternalDelete(ctx context.Context, owner, volName, remotePath, expectedChecksum string) (bool, error) {
	h := o.h
	if h.volSet == nil {
		return false, nil
	}
	fsys, ok := h.externalFSFor(volName) // Guard(Wrap(be.FS()))；be.FS() 已含 CapacityFS
	if !ok {
		return false, nil
	}
	v, ok := h.volSet.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return false, nil // 未授权 → 不命中（404，不泄卷存在性）
	}
	key, ok := externalVolumeKey(v, owner, remotePath)
	if !ok {
		return false, nil
	}
	e, serr := fsys.Stat(ctx, key)
	if serr != nil || e == nil || e.IsDir {
		return false, nil // 不存在/不可 stat → 未命中
	}
	if cerr := crossCheckExternalChecksum(ctx, fsys, key, expectedChecksum); cerr != nil {
		return false, cerr
	}
	if derr := fsys.Delete(ctx, key); derr != nil {
		if errors.Is(derr, storage.ErrSealed) {
			return false, &files.HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接删除"}
		}
		h.logger.ErrorContext(ctx, "外部卷删除失败", "volume", volName, "path", remotePath, "error", derr.Error())
		return false, &files.HTTPError{Status: http.StatusInternalServerError, Message: "删除失败"}
	}
	// **用户显式删除的收口**（任务 13 第 2 轮 I2）：本接缝只服务用户可见删除（delete 链路 +
	// 跨卷 move 的删源），与「调用方写失败自清」（pkg/transfer / pkg/cloud 的 `dest.Delete`）
	// 是两种不同的意图——后者必须保留 `awaiting_upload`（补传的唯一本地副本），前者必须把它一并
	// 清掉：否则删除成功后 `Stat` 仍合成出该文件、`OpenRead` 命中本地副本（用户以为删了却仍
	// 可读），补传还会把它回写远端（删除后复活）。`CachedFS.Delete` 本身只清 clean/unverified，
	// 这里按用户意图对同一坐标做 **force purge**（含 awaiting_upload），与 presign 直传后的失效同法。
	h.cacheInvalidateObject(volName, key)
	// 配额释放（owner 全局账本 + 委托卷容量池）**不在本层**：域侧 `deleteExternalVolume` 在
	// `ExternalDelete` 成功返回后统一调 `releaseExternalDeleteQuota`（删除前实测记账字节，
	// 与写入侧 `settleSize` 同口径）——这是委派池的**唯一**域层释放点。此前本层另有一次
	// `releaseWrapperPoolAfterDelete`，与域侧对同一委托子 Scope 重复归还（F3：底座池少计 ⇒
	// 过度准入），已移除：一次删除只允许一处释放。
	return true, nil
}

// externalVolumeKey 计算外部卷对象操作（Delete/Stat/List/Rename 等）的 FS 键：
// **全部外部卷统一经 `ResolveUserLocation` + `FSPath()` 解析**（恒 `<owner>/user/<rel>`，
// owner 维度隔离）。调用方（上传 / 删除 / 列举 / 转存 / 跨卷 move / 镜像 / du）共用同一
// 映射口径，不存在卷类型分支。
//
// 返回 (key, false) = 路径非法（ResolveUserLocation 失败），调用方按未命中处理。
func externalVolumeKey(v volume.Volume, owner, remotePath string) (string, bool) {
	loc, kerr := v.ResolveUserLocation(owner, remotePath)
	if kerr != nil {
		return "", false
	}
	return loc.FSPath(), true
}

// ExternalProbe 报告外部卷上 owner 的 remotePath 是否存在（**只探存在性**）。
//
// 为什么不能复用 `ExternalStat`：那个方法的契约是「尽力给元信息」，探测失败也被吞成
// `(-1, "", nil)`（= 不存在）。用它做 AD-4 唯一性查重会把「卷 IO/权限失败」当成
// 「文件不存在」⇒ **放行覆盖写**（fail-open，实测 nightly s3 场景正是如此）。
//
// 本方法语义（fail-closed）：
//   - 卷/后端未装配、未授权、非法路径 ⇒ (false, nil)（不误报冲突，后续路径自会报错）；
//   - 明确不存在 ⇒ (false, nil)；
//   - 探测过程中真出错 ⇒ (false, err)，调用方按 500 处理。
func (o externalVolumeOps) ExternalProbe(ctx context.Context, owner, volName, remotePath string) (bool, error) {
	h := o.h
	if h.volSet == nil {
		return false, nil
	}
	fsys, ok := h.externalFSFor(volName)
	if !ok {
		return false, nil
	}
	v, ok := h.volSet.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return false, nil
	}
	key, ok := externalVolumeKey(v, owner, remotePath)
	if !ok {
		return false, nil // 非法路径：交由写入路径报 400，此处不误报冲突
	}
	e, serr := fsys.Stat(ctx, key)
	if serr != nil {
		if errors.Is(serr, fs.ErrNotExist) {
			return false, nil
		}
		return false, serr // **真错误**：向上抛，调用方 fail-closed
	}
	if e == nil || e.IsDir {
		return false, nil
	}
	return true, nil
}

// ExternalStat 实现 files.ExternalVolumeOps：外部卷对象元信息（明文 checksum 经 meta.Provider）。
func (o externalVolumeOps) ExternalStat(ctx context.Context, owner, volName, remotePath string) (int64, string, error) {
	h := o.h
	if h.volSet == nil {
		return -1, "", nil
	}
	fsys, ok := h.externalFSFor(volName)
	if !ok {
		return -1, "", nil
	}
	v, ok := h.volSet.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return -1, "", nil
	}
	key, ok := externalVolumeKey(v, owner, remotePath)
	if !ok {
		return -1, "", &files.HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	e, serr := fsys.Stat(ctx, key)
	if serr != nil || e == nil || e.IsDir {
		return -1, "", nil
	}
	// P5（2026-11-13）：优先**轻量路径**（只取 checksum）—— 本函数是外部卷 **stat 热路径**，
	// 而完整 `meta` 常驻实测可达 78 MB、解密+解析 ≈584 ms；不可用则 helper 内回退 `FileMeta`。
	cs, _ := checksumAndSize(ctx, fsys, key)
	return e.Size, cs, nil
}

// ExternalCopy 实现 files.ExternalVolumeOps：同卷内复制。卷实现 blob 直拷能力（`CopyFile`，
// 见 pkg/volume/secretdata）⇒ 底层 blob 直拷 + 新 meta（**不重新加解密**）；否则
// Supported=false（调用方回落统一写内核）。
func (o externalVolumeOps) ExternalCopy(ctx context.Context, owner, volName, fromRemote, fromRel, toRemote, toRel string, force bool) (files.ExternalCopyResult, error) {
	h := o.h
	srcKey, dstKey, fsys, ok := h.externalCopyKeys(owner, volName, fromRemote, toRemote)
	if !ok {
		return files.ExternalCopyResult{}, nil // 未装配/非外部卷/未授权/不支持 → 回落写内核
	}
	if err := h.prepareExternalCopyDest(ctx, fsys, dstKey, force); err != nil {
		return files.ExternalCopyResult{Supported: true}, err
	}
	res := files.ExternalCopyResult{Supported: true}
	// P5（2026-11-13）：同样优先轻量路径（只需 checksum/size，不问分块）。
	res.Checksum, res.Size = checksumAndSize(ctx, fsys, srcKey)
	if cerr := h.copyWithinVolumeFS(ctx, volName, fromRemote, toRemote, fsys, srcKey, dstKey); cerr != nil {
		return res, cerr
	}
	_ = fromRel
	_ = toRel
	return res, nil
}

// externalCopyKeys 解析同卷复制的源/目标键并做能力断言。ok=false 表示「非本接缝可处理」
// （未装配 / 非外部卷 / 未授权 / 该卷类型不支持 blob 直拷）⇒ 调用方回落写内核。
func (h *Handlers) externalCopyKeys(owner, volName, fromRemote, toRemote string) (string, string, syncpkg.FS, bool) {
	if h.volSet == nil {
		return "", "", nil, false
	}
	be := h.volSet.External(volName)
	if be == nil {
		return "", "", nil, false
	}
	raw := be.FS()
	if raw == nil {
		return "", "", nil, false
	}
	// 能力断言必须**穿透装饰器**（装配层会包 CapacityFS/trusted 等）——否则「卷支持 blob 直拷」
	// 会被判为不支持，静默回落到写内核（重新加密）。
	if _, ok := syncpkg.Innermost(raw).(interface {
		CopyFile(ctx context.Context, from, to string) error
	}); !ok {
		return "", "", nil, false
	}
	v, ok := h.volSet.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return "", "", nil, false
	}
	srcKey, srcOK := externalVolumeKey(v, owner, fromRemote)
	dstKey, dstOK := externalVolumeKey(v, owner, toRemote)
	if !srcOK || !dstOK {
		return "", "", nil, true // 已裁决（路径非法）→ 由调用方映射 400
	}
	fsys, ok := h.externalFSFor(volName)
	if !ok {
		return "", "", nil, false
	}
	return srcKey, dstKey, fsys, true
}

// prepareExternalCopyDest 目标已存在处理：默认 409（不静默覆盖）；force 时先删（幂等）。
func (h *Handlers) prepareExternalCopyDest(ctx context.Context, fsys syncpkg.FS, dstKey string, force bool) error {
	if !force {
		if e, derr := fsys.Stat(ctx, dstKey); derr == nil && e != nil {
			return &files.HTTPError{Status: http.StatusConflict, Message: "目标路径已存在"}
		}
		return nil
	}
	if derr := fsys.Delete(ctx, dstKey); derr != nil && !os.IsNotExist(derr) {
		return &files.HTTPError{Status: http.StatusInternalServerError, Message: "删除已存在目标失败"}
	}
	return nil
}

// copyWithinVolumeFS 调（最内层）卷的 CopyFile，并把底层错误映射为领域错误。
func (h *Handlers) copyWithinVolumeFS(ctx context.Context, volName, fromRemote, toRemote string, fsys syncpkg.FS, srcKey, dstKey string) error {
	// 优先走**装饰后的**视图（CacheFS 已转发 CopyFile 并在成功后失效）⇒ 复制结果对下一次
	// list 立即可见；只有装饰器链未转发该能力时才回落到最内层（行为与既有实现一致）。
	copier, ok := fsys.(interface {
		CopyFile(ctx context.Context, from, to string) error
	})
	if !ok {
		copier, ok = syncpkg.Innermost(fsys).(interface {
			CopyFile(ctx context.Context, from, to string) error
		})
	}
	if !ok {
		return &files.HTTPError{Status: http.StatusNotImplemented, Message: "该卷类型不支持复制"}
	}
	if cerr := copier.CopyFile(ctx, srcKey, dstKey); cerr != nil {
		if errors.Is(cerr, storage.ErrSealed) {
			return &files.HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接复制"}
		}
		h.logger.ErrorContext(ctx, "外部卷复制失败", "volume", volName, "from", fromRemote, "to", toRemote, "error", cerr.Error())
		return &files.HTTPError{Status: http.StatusInternalServerError, Message: "复制失败"}
	}
	return nil
}

// ExternalMkdir 实现 files.ExternalVolumeOps：经**同一可信链**在外部卷内创建目录
// （用户可见相对路径 → 卷内键经 ResolveUserLocation 翻译）。幂等：目录已存在由该卷
// `MakeDir` 语义决定（secretdata 的 ensureContainer 幂等）；封印 → 409。
func (o externalVolumeOps) ExternalMkdir(ctx context.Context, owner, volName, dir string) (bool, error) {
	h := o.h
	if h.volSet == nil {
		return false, nil
	}
	fsys, ok := h.externalFSFor(volName)
	if !ok {
		return false, nil
	}
	v, ok := h.volSet.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return false, nil
	}
	loc, kerr := v.ResolveUserLocation(owner, dir)
	if kerr != nil {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	if merr := fsys.MakeDir(ctx, loc.FSPath()); merr != nil {
		if errors.Is(merr, storage.ErrSealed) {
			return true, &files.HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接创建目录"}
		}
		h.logger.ErrorContext(ctx, "外部卷创建目录失败", "volume", volName, "dir", dir, "error", merr.Error())
		if files.IsBackendUnreachable(merr) {
			return true, &files.HTTPError{Status: http.StatusBadGateway,
				Message: "外部存储不可达（卷 " + volName + " 连接失败或超时）"}
		}
		return true, &files.HTTPError{Status: http.StatusInternalServerError, Message: "创建目录失败"}
	}
	return true, nil
}

// ExternalRemoveDir 实现 files.ExternalVolumeOps：删除外部卷上的目录（`force=true` 时递归）。
//
// 语义：非外部卷/未授权/未装配 → (false, nil)（调用方零回归）；否则 (true, err)，err 为
// `*files.HTTPError`（400 非法路径/不是目录/未确认、404 不存在、409 封印、500 IO）。
// 递归删先子后父（目录自身最后删）；深度上限防异常后端把键空间挂成环。
func (o externalVolumeOps) ExternalRemoveDir(ctx context.Context, owner, volName, dir string, force bool) (bool, error) {
	h := o.h
	if h.volSet == nil {
		return false, nil
	}
	fsys, ok := h.externalFSFor(volName)
	if !ok {
		return false, nil
	}
	v, ok := h.volSet.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return false, nil
	}
	loc, kerr := v.ResolveUserLocation(owner, dir)
	if kerr != nil {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: "无效的目录路径"}
	}
	key := loc.FSPath()
	e, serr := fsys.Stat(ctx, key)
	if serr != nil || e == nil {
		return true, &files.HTTPError{Status: http.StatusNotFound, Message: "目录不存在"}
	}
	if !e.IsDir {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: "指定路径不是目录"}
	}
	// 与本地 rmdir 同语义：必须显式 force=true 才删（绝不静默递归删用户内容）。
	if !force {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: "请使用 ?force=true 确认删除"}
	}
	if derr := h.deleteExternalTree(ctx, fsys, key, 0); derr != nil {
		return true, derr
	}
	// **用户显式删目录的收口**（任务 13 第 3 轮）：整棵子树在用户视图已不存在 ⇒ 该**前缀**下
	// 的全部缓存条目（含 `awaiting_upload`）必须强清，否则残留条目仍可被 Stat 合成/OpenRead 命中，
	// 补传还会把已删除的内容回写（删除后复活）。这里用**前缀**语义是正确的：目录子树就是
	// 「同前缀的一组对象」，与单文件删除的对象精确语义互补。
	h.cacheInvalidatePath(volName, key)
	return true, nil
}

// maxExternalTreeDepth 是外部卷目录树递归删除的深度上限（防异常后端 / 键空间环）。
const maxExternalTreeDepth = 64

// deleteExternalTree 递归删除外部卷目录树（先子目录、后文件、最后目录自身）。
// 错误映射与 ExternalDelete 同口径（封印 → 409；其它 IO → 500 + 服务端日志）。
func (h *Handlers) deleteExternalTree(ctx context.Context, fsys syncpkg.FS, key string, depth int) error {
	if depth > maxExternalTreeDepth {
		return &files.HTTPError{Status: http.StatusInternalServerError, Message: "目录层级过深，拒绝递归删除"}
	}
	entries, err := fsys.ListDir(ctx, key)
	if err != nil {
		h.logger.ErrorContext(ctx, "外部卷列目录失败（递归删）", "path", key, "error", err.Error())
		return &files.HTTPError{Status: http.StatusInternalServerError, Message: "读取目录失败"}
	}
	for _, e := range entries {
		child := path.Join(key, e.Name)
		if e.IsDir {
			if derr := h.deleteExternalTree(ctx, fsys, child, depth+1); derr != nil {
				return derr
			}
			continue
		}
		if derr := fsys.Delete(ctx, child); derr != nil {
			return h.mapExternalDeleteErr(ctx, child, derr)
		}
	}
	if derr := fsys.Delete(ctx, key); derr != nil {
		return h.mapExternalDeleteErr(ctx, key, derr)
	}
	// secretdata 等「目录不进文件索引」的卷：Delete 对目录键是 no-op ⇒ 需可选能力显式删容器。
	// 能力断言必须**穿透装饰器**（Guard/Wrap/CapacityFS），且 Delete 已先行 ⇒ 封印（ErrSealed）
	// 与容量联动语义不因走最内层而绕过（封印在 Delete 一步已 fail-closed）。
	if rd, ok := syncpkg.Innermost(fsys).(interface {
		RemoveDir(ctx context.Context, path string) error
	}); ok {
		if derr := rd.RemoveDir(ctx, key); derr != nil {
			return h.mapExternalDeleteErr(ctx, key, derr)
		}
	}
	return nil
}

// mapExternalDeleteErr 把外部卷删除错误映射为领域错误（封印 409；其它 500）。
func (h *Handlers) mapExternalDeleteErr(ctx context.Context, key string, err error) error {
	if errors.Is(err, storage.ErrSealed) {
		return &files.HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接删除"}
	}
	h.logger.ErrorContext(ctx, "外部卷删除失败", "path", key, "error", err.Error())
	return &files.HTTPError{Status: http.StatusInternalServerError, Message: "删除失败"}
}

// ExternalRename 实现 files.ExternalVolumeOps：经**同一可信链**在外部卷内重命名
// （用户可见相对路径 → 卷内键经 ResolveUserLocation 翻译）。fail-closed：源不存在 → 未命中
// （调用方回落 404）；目标已存在 → 409（不静默覆盖）；checksum 不一致 → 409；封印 → 409。
func (o externalVolumeOps) ExternalRename(ctx context.Context, owner, volName, fromRemote, toRemote, expectedChecksum string) (bool, error) {
	h := o.h
	if h.volSet == nil {
		return false, nil
	}
	fsys, ok := h.externalFSFor(volName)
	if !ok {
		return false, nil
	}
	v, ok := h.volSet.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return false, nil
	}
	srcLoc, srcErr := v.ResolveUserLocation(owner, fromRemote)
	dstLoc, dstErr := v.ResolveUserLocation(owner, toRemote)
	if srcErr != nil || dstErr != nil {
		return false, &files.HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	srcKey, dstKey := srcLoc.FSPath(), dstLoc.FSPath()
	if e, serr := fsys.Stat(ctx, srcKey); serr != nil || e == nil || e.IsDir {
		return false, nil // 源不存在/不可 stat → 未命中（404 由调用方裁决）
	}
	if e, derr := fsys.Stat(ctx, dstKey); derr == nil && e != nil {
		return true, &files.HTTPError{Status: http.StatusConflict, Message: "目标路径已存在"}
	}
	if cerr := crossCheckExternalChecksum(ctx, fsys, srcKey, expectedChecksum); cerr != nil {
		return true, cerr
	}
	return renameExternalChecked(ctx, h, fsys, volName, fromRemote, toRemote, srcKey, dstKey)
}

// ExternalMeta 实现 files.ExternalVolumeOps：读外部卷对象的 meta.Extra。
//
// 语义：文件不存在 → (nil,false,nil)（调用方 404）；文件存在但卷无 meta 载体/无 extra →
// (空 map,true,nil)（读侧零校验语义）；读取真错误 → 错误（fail-closed）。
func (o externalVolumeOps) ExternalMeta(ctx context.Context, owner, volName, remotePath string) (map[string]any, bool, error) {
	extra, _, _, ok, err := o.ExternalMetaInfo(ctx, owner, volName, remotePath)
	return extra, ok, err
}

// ExternalMetaInfo 实现 files.ExternalMetaInfoReader：在 ExternalMeta 语义上**额外返回**
// 原始文件 mtime/ctime（卷 FS 支持 meta.Provider 时取自 sidecar/加密卷 meta；否则空）。
func (o externalVolumeOps) ExternalMetaInfo(ctx context.Context, owner, volName, remotePath string) (map[string]any, string, string, bool, error) {
	h := o.h
	if h.volSet == nil {
		return nil, "", "", false, nil
	}
	fsys, ok := h.externalFSFor(volName)
	if !ok {
		return nil, "", "", false, nil
	}
	v, ok := h.volSet.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return nil, "", "", false, nil
	}
	key, kok := externalVolumeKey(v, owner, remotePath)
	if !kok {
		return nil, "", "", true, &files.HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	e, serr := fsys.Stat(ctx, key)
	if serr != nil || e == nil || e.IsDir {
		return nil, "", "", false, nil // 不存在/不可 stat → 未命中
	}
	pv, pok := fsys.(meta.Provider)
	if !pok {
		return map[string]any{}, "", "", true, nil // 无 meta 载体（裸卷无 trusted 装饰）→ 无 extra
	}
	fm, ferr := pv.FileMeta(ctx, key)
	if ferr != nil {
		if errors.Is(ferr, os.ErrNotExist) {
			return map[string]any{}, "", "", true, nil // sidecar 缺失 = 无 extra
		}
		return nil, "", "", true, ferr
	}
	out := make(map[string]any, len(fm.Extra))
	maps.Copy(out, fm.Extra)
	return out, fm.MTime, fm.CTime, true, nil
}

// ExternalMetaUpdate 实现 files.ExternalVolumeOps：把 extra 合并进外部卷对象的 meta。
//
// 走**同一可信链**（`Guard(Wrap(be.FS()))`）的 `UpdateMetaExtra`（读-校验-合并-写
// sidecar，不重算内容哈希）。无该能力（裸卷无 trusted 装饰）→ `files.ErrMetaUnavailable`
// （fail-closed，不假成功）。
func (o externalVolumeOps) ExternalMetaUpdate(ctx context.Context, owner, volName, remotePath string, extra map[string]any) (bool, error) {
	h := o.h
	if h.volSet == nil {
		return false, nil
	}
	fsys, ok := h.externalFSFor(volName)
	if !ok {
		return false, nil
	}
	v, ok := h.volSet.ByName(volName)
	if !ok || !v.Authorize(owner) {
		return false, nil
	}
	key, kok := externalVolumeKey(v, owner, remotePath)
	if !kok {
		return true, &files.HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
	}
	e, serr := fsys.Stat(ctx, key)
	if serr != nil || e == nil || e.IsDir {
		return false, nil // 不存在 → 未命中
	}
	updater, uok := syncpkg.AssertMetaExtraUpdater(fsys)
	if !uok {
		return true, files.ErrMetaUnavailable
	}
	if uerr := updater.UpdateMetaExtra(ctx, key, extra); uerr != nil {
		// 能力存在但 sidecar 缺失（无内容基线）与「无能力」对调用方都是 fail-closed；
		// 统一返回 ErrMetaUnavailable（HTTP 503），避免把 trusted 的 sidecar 不存在
		// 误报成 500。已有 sidecar 的真错误仍如实包装。
		if errors.Is(uerr, os.ErrNotExist) {
			return true, files.ErrMetaUnavailable
		}
		return true, fmt.Errorf("外部卷 meta 更新失败: %w", uerr)
	}
	return true, nil
}

// renameExternalChecked 执行一次改名：原地改名优先；底层**明确不支持**（契约哨兵
// `syncpkg.ErrUnsupported`，如 secretdata 文件改 basename）→ 该卷设计口径的等价路径
// 「读源 → 写目标 → 删源」；封印 → 409；其余 → 500（如实失败，不静默半态）。
func renameExternalChecked(ctx context.Context, h *Handlers, fsys syncpkg.FS, volName, fromRemote, toRemote, srcKey, dstKey string) (bool, error) {
	rerr := fsys.Rename(ctx, srcKey, dstKey)
	switch {
	case rerr == nil:
		return true, nil
	case errors.Is(rerr, storage.ErrSealed):
		return true, &files.HTTPError{Status: http.StatusConflict, Message: "该路径由封装卷管理，禁止直接重命名"}
	case errors.Is(rerr, syncpkg.ErrUnsupported):
		if cerr := copyThenDeleteExternal(ctx, fsys, srcKey, dstKey); cerr != nil {
			h.logger.ErrorContext(ctx, "外部卷重命名（拷贝+删源）失败", "volume", volName,
				"from", fromRemote, "to", toRemote, "error", cerr.Error())
			return true, &files.HTTPError{Status: http.StatusInternalServerError, Message: "重命名失败"}
		}
		return true, nil
	default:
		h.logger.ErrorContext(ctx, "外部卷重命名失败", "volume", volName,
			"from", fromRemote, "to", toRemote, "error", rerr.Error())
		return true, &files.HTTPError{Status: http.StatusInternalServerError, Message: "重命名失败"}
	}
}

// copyThenDeleteExternal 以「读源 → 写目标 → 删源」实现底层不支持原地改名的外部卷文件改名
// （secretdata 的文件 basename 锚定于加密 meta ⇒ `Rename` 返回 `syncpkg.ErrUnsupported`）。
// 流式拷贝（内存有界，经同一可信链 ⇒ 目标落 sidecar/校验语义与普通写一致）；**写成功后才删源**
// ⇒ 崩溃窗口只会留下双份（fail-safe，不丢数据）。目标已存在由调用方前置 Stat 拒绝（不覆盖）。
func copyThenDeleteExternal(ctx context.Context, fsys syncpkg.FS, srcKey, dstKey string) error {
	e, serr := fsys.Stat(ctx, srcKey)
	if serr != nil {
		return serr
	}
	rc, oerr := fsys.OpenRead(ctx, srcKey)
	if oerr != nil {
		return oerr
	}
	werr := fsys.WriteFile(ctx, syncpkg.LogicalKey{}, dstKey, rc, e.Size, e.MTime)
	_ = rc.Close()
	if werr != nil {
		return werr
	}
	return fsys.Delete(ctx, srcKey)
}

// crossCheckExternalChecksum 用 sidecar **记录**的整文件 SHA-256 交叉比对客户端声明的
// checksum（不重算——远端整文件回读不可接受）。`expectedChecksum` 为空或 sidecar 缺失/不可读
// （无记录值可比）→ 跳过该判据，删除继续；不一致 → `*HTTPError{409}`。
func crossCheckExternalChecksum(ctx context.Context, fsys syncpkg.FS, key, expectedChecksum string) error {
	if expectedChecksum == "" {
		return nil
	}
	// P5（2026-11-13，第二片）：本判据**只需整文件 checksum** ⇒ 走**轻量路径**
	// （免加载冷结构 meta —— 实测单文件常驻 78 MB、解密+解析 ≈584 ms）。
	// `checksumAndSize` 在「轻量能力不可用/失败/为空」时**回退**完整 `FileMeta`；
	// 若两者皆不可用（无 meta 载体）⇒ 返回空串 ⇒ 与原逻辑一致地**跳过该判据**。
	ck, _ := checksumAndSize(ctx, fsys, key)
	if ck == "" || ck == expectedChecksum {
		return nil
	}
	return &files.HTTPError{Status: http.StatusConflict, Message: "文件已变更（校验和不一致），请刷新后重试"}
}

// externalFSFor 返回外部卷的 FS 视图（未装配/无 FS → (nil,false)）。
func (h *Handlers) externalFSFor(volName string) (syncpkg.FS, bool) {
	if h.volSet == nil {
		return nil, false
	}
	// U2：走统一取卷入口 `VolumeView(name, ViewUser)`（装配期已套 Guard(Wrap) 装饰链）。
	// 本地卷同样返回可信视图（meta sidecar + 校验）——目录浏览/下载/stat 不再分叉。
	fs, ok := h.volSet.VolumeView(volName, registry.ViewUser)
	if !ok || fs == nil {
		return nil, false
	}
	return fs, true
}

// toFilesHTTPError 把带 HTTP 状态码的 pkg/server 错误（下载路径解析错误 / 卷路由错误）
// 映射为子包的 HTTPError；非该形态返回原错误（子包按各调用点的兜底状态码处理）。
func toFilesHTTPError(err error) error {
	if de, ok := errors.AsType[*downloadPathError](err); ok {
		return &files.HTTPError{Status: de.status, Message: de.message}
	}
	if re, ok := errors.AsType[*routeError](err); ok {
		return &files.HTTPError{Status: re.status, Message: re.msg}
	}
	return err
}

// filesMetaPolicy 实现 files.FileMetaPolicy（可信卷 meta 能力装配）：本地卷上传
// 到达即建配套 .meta（隐藏、占配额）。meta 恒生成（用户裁定：只关校验不关 meta——
// skip_verify 只放宽读侧校验）。
// （缺省 false = 启用）。WriteMeta 从已落盘文件计算 FileMeta（总/分块 sha256+md5）
// 并原子写 `.meta` sidecar 到 **meta 功能桶**（`meta/<rel>.meta`，移出 user/ 桶——
// 用户裁定 2026-10-07：杜绝与用户真实 `.meta` 文件名冲突），配额记入 owner 的
// meta 桶子 Scope（与主文件同账本体系，防磁盘超配额）。
type filesMetaPolicy struct{ h *Handlers }

var _ files.FileMetaPolicy = filesMetaPolicy{}

// Enabled 恒 true（用户裁定：meta 恒生成——只关校验不关 meta；sidecar 是完整性证据，
// 写入路径必落。skip_verify 只关读侧校验，不关本写侧 meta 生成）。
func (p filesMetaPolicy) Enabled() bool { return true }

// VerifyDownload 返回下载流的逐分块校验包装（信任保证演进：普通下载读回比对 meta，
// 异常 fail-closed——跨信任边界静默损坏在下发客户端前被拦截）。
// 装配层未注入 / skip_verify（显式放宽） / meta sidecar 缺失 → 返回 nil（直通零回归）。
// 实现：读 meta/<rel>.meta（root 相对）→ meta.VerifyReadSeeker 包装 r。
func (p filesMetaPolicy) VerifyDownload(ctx context.Context, root *storage.Root, rel string, r files.SeekReadCloser) (files.SeekReadCloser, error) {
	if p.h.verifySkipped() {
		return nil, nil // 显式跳过下载校验（极端性能场景；meta 仍恒生成）
	}
	if root != nil && root.IsEncrypted() {
		// 加密卷：sidecar 由 computeMeta 走 root.Open（密文）算，而本路径的流是明文
		// （OpenDecrypted），二者必然失配。加密卷完整性由卷内 GCM 认证保证——与
		// chunked_download.go 同口径跳过。
		return nil, nil
	}
	mrel := meta.MetaPath(rel)
	rc, err := root.Open(mrel)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			// C2（P0）：sidecar **存在但读失败** → fail-closed，绝不直通。否则「后端同时
			// 坏 sidecar + 数据」时损坏内容静默下发（「异常 fail-closed」承诺仅对 meta
			// 完好时成立 = 信任承诺瓦解）。运营上如需彻底关闭校验，用既有的
			// `trusted_volume.skip_verify` 开关（显式、可观测）。
			return nil, fmt.Errorf("meta: sidecar 读取失败（存在但不可读，拒绝下发未校验内容）: %w", err)
		}
		// 真·sidecar 缺失（旁路写/未启用/存量数据）→ 直通：**本路径不提供任何服务端校验**，
		// **不重算 meta、不校验**。可观测性（第 5 轮对抗评审 P1）：升级后存量文件全部无 sidecar，
		// 运维必须能区分「无校验能力」与「校验通过」；用 Debug 避免大目录刷屏。
		p.warnDegradeDebug("sidecar 缺失", rel, err)
		return nil, nil
	}
	defer rc.Close()
	raw, rerr := io.ReadAll(io.LimitReader(rc, meta.MaxMetaSidecarBytes()+1))
	if rerr != nil {
		// C2（P0）：**有 sidecar 但读不完整** → 拒绝（不得静默直通）。
		p.warnDegrade("读取失败", rel, rerr)
		return nil, fmt.Errorf("meta: sidecar 读取失败（拒绝下发未校验内容）: %w", rerr)
	}
	if int64(len(raw)) > meta.MaxMetaSidecarBytes() {
		// 显式超限拒绝（与 trusted_fs.FileMeta 同口径）：截读会得到非法 JSON →
		// 静默直通；此处拒绝并告警，防被注入超大 JSON 的 OOM DoS（P2 对抗评审）。
		p.warnDegrade("大小超限", rel, nil)
		return nil, fmt.Errorf("meta: sidecar 超过上限 %d 字节（拒绝下发未校验内容）", meta.MaxMetaSidecarBytes())
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		// C2（P0）：**sidecar 损坏（解析/校验失败）** → 拒绝。损坏的 sidecar 意味着无法
		// 提供任何完整性证据——直通等于静默放弃承诺；报文可观测（Warn + 错误返回）。
		// m9：损坏 sidecar 的常见成因是「写 meta 崩溃于 rename 前」——同目录 `.tmp.*`
		// 孤儿一并清理（best-effort），避免孤儿常驻 meta 桶占配额。
		p.sweepMetaTmp(root, mrel)
		p.warnDegrade("解析失败", rel, uerr)
		return nil, fmt.Errorf("meta: sidecar 损坏（拒绝下发未校验内容）: %w", uerr)
	}
	// **崩溃窗口补偿**（第 5 轮对抗评审 ③）：主文件与 sidecar 是两次独立原子写，崩溃发生在
	// 「主文件已落新内容、sidecar 未更新」之间时会留下**陈旧 sidecar**（size 与实测内容长度
	// 不一致）。此处**提前到流下发之前**判定（VerifyReadSeeker 内部虽也判，但那时已在
	// ServeContent 流中，错误只能中断流），以便：
	//   1. 保留 C2 口径——**仍拒绝下发未校验内容**（不静默降级为「直通/未校验」，否则「内容
	//      被截断/追加」会被洗白成可信态，完整性承诺瓦解）；
	//   2. 与「sidecar 损坏」区分开：报 ErrStaleMeta + 专用 Warn（可告警/可分类），并给出
	//      可操作修复——重建 sidecar（重写一次该文件，或运维调 filesMetaPolicy.WriteMeta），
	//      不再表现为「无提示、永久不可读」。
	if size, serr := seekEndSize(r); serr == nil && size != fm.Size {
		p.warnStaleMeta(rel, size, fm.Size)
		return nil, fmt.Errorf("%w: 内容 %d B ≠ sidecar %d B（疑崩溃窗口留陈旧 sidecar；已拒绝下发未校验内容，重建 sidecar 后恢复）", meta.ErrStaleMeta, size, fm.Size)
	}
	// 外部卷下的 sidecar 与数据同存不受信后端：畸形 meta 一律由 VerifyReadSeeker 内部
	// 入口 Validate fail-closed（见 pkg/files/meta/verify.go），不在此处降级为直通。
	// 包装为逐分块校验流（ServeContent 消费，Seek 语义保持）。具体类型实现 Close——
	// 断言回 SeekReadCloser（底层 r 可 Close，包装透传）。
	v := meta.VerifyReadSeeker(r, fm)
	sr, ok := v.(files.SeekReadCloser)
	if !ok {
		return nil, nil // 防御：不可 Close 断言失败直通（正常不可达）
	}
	return sr, nil
}

// ReadMetaRaw 读本地卷 meta sidecar 原始字节（`meta.MetaPath(rel)` 已由调用方算出）。
// 语义（2026-10-26 读闭环）：缺失 → `os.ErrNotExist`；存在但不可读/超限 → 错误；
// 上限口径与 VerifyDownload / readMetaSidecarBytes 同源。
func (p filesMetaPolicy) ReadMetaRaw(ctx context.Context, root *storage.Root, mrel string) ([]byte, error) {
	if root == nil {
		return nil, os.ErrNotExist
	}
	rc, err := root.Open(mrel)
	if err != nil {
		return nil, err // 含 os.ErrNotExist（真缺失）与读取失败（调用方区分）
	}
	defer func() { _ = rc.Close() }()
	raw, rerr := io.ReadAll(io.LimitReader(rc, meta.MaxMetaSidecarBytes()+1))
	if rerr != nil {
		return nil, fmt.Errorf("meta: sidecar 读取失败: %w", rerr)
	}
	if int64(len(raw)) > meta.MaxMetaSidecarBytes() {
		return nil, fmt.Errorf("meta: sidecar 超过上限 %d 字节", meta.MaxMetaSidecarBytes())
	}
	return raw, nil
}

// inheritOldExtra 把旧 sidecar 的 extra 继承到新算出的 FileMeta（覆盖写合并语义）。
//
// 为什么需要（2026-10-26 用户裁定「默认新增而非覆盖」）：computeMeta 从主文件**重算**
// FileMeta ⇒ Extra 为空；若直接 applyMetaExtra，覆盖写会把旧 KV 整体丢掉。
// 旧 sidecar 缺失/不可读/损坏 → 静默跳过（缺失 = 无旧 KV；主文件已写成功，不因 meta
// 问题阻断上传），并将旧 Extra 赋给 fm（后续 applyMetaExtra 在其上合并本次新增键）。
// inheritOldExtra 在覆盖写时继承旧 sidecar 的**文件级属性**（Extra + Tags）。
//
// 语义（用户裁定 2026-10-26 默认新增而非覆盖；2026-12-04 补 Tags）：
// 标签是**文件级属性**，不属于某一次内容版本 ⇒ 覆盖写（版本恢复 / 重传 / S3/DAV 写）
// 后必须保留。此前只继承 `Extra` 而**漏了 `Tags`**：`fm.Tags` 仅由 `UpdateMetaTags` 设置，
// 写路径不设置 ⇒ 覆盖写后 tags 恒丢（`pkg/files` 的测试夹具把 tags 存在独立 map 里，
// 掩盖了这个缺陷 —— 典型的「fake 掩盖真 bug」）。
func inheritOldExtra(ctx context.Context, p filesMetaPolicy, root *storage.Root, mrel string, fm *meta.FileMeta) {
	oldRaw, oerr := p.ReadMetaRaw(ctx, root, mrel)
	if oerr != nil {
		return
	}
	oldFM, uerr := meta.Unmarshal(oldRaw)
	if uerr != nil {
		return
	}
	if len(oldFM.Extra) > 0 {
		fm.Extra = oldFM.Extra
	}
	if len(oldFM.Tags) > 0 {
		fm.Tags = oldFM.Tags
	}
}

// UpdateMetaExtra 旁路更新本地卷文件 meta 的 Extra（读-校验-合并-写 sidecar）。
//
// 为什么需要（2026-10-26 修复 P0）：此前本地卷补录走 files.MetaExtraUpdater 接缝 →
// Set.External(volName)，而**本地卷不在 external**（assembleLocalVolume 只写 roots）
// ⇒ 恒 nil ⇒ meta set 对本地卷恒 503「未装配 meta 旁路更新能力」。
// 本地卷的 sidecar 本就由本 policy 维护，故补录直接在此实现（与 trusted 逻辑同构）。
//
// 语义（用户裁定）：模式由 ctx syncpkg.MetaUpdateModeFrom 决定；
// merge（默认新增，同名更新）/ replace（整表替换）/ delete（删指定键）；
// **merge/replace 下值 null 的键视为删除**（JSON 直觉）。
// sidecar 缺失 → ErrMetaUnavailable（无内容基线，拒绝盲写）。
func (p filesMetaPolicy) UpdateMetaExtra(ctx context.Context, owner string, root *storage.Root, rel string, extra map[string]any) error {
	if root == nil {
		return files.ErrMetaUnavailable
	}
	mrel := meta.MetaPath(rel)
	raw, rerr := p.ReadMetaRaw(ctx, root, mrel)
	if rerr != nil {
		if errors.Is(rerr, os.ErrNotExist) {
			return files.ErrMetaUnavailable // 无 sidecar = 无内容基线，拒绝盲写
		}
		return rerr
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		return fmt.Errorf("meta: sidecar 损坏，拒绝更新: %w", uerr)
	}
	if sz, serr := rootfs.UserVisibleSize(root, rel); serr == nil && sz != fm.Size {
		return fmt.Errorf("meta: 主文件大小 %d ≠ sidecar %d（疑并发覆盖），已拒绝 Extra 更新", sz, fm.Size)
	}
	applyMetaUpdateMode(ctx, fm, extra)
	return p.writeMetaBlob(ctx, owner, root, mrel, fm)
}

// UpdateMetaTags 把用户标签写入 meta 的 Tags 字段（读-改-写 + 原子落盘 + 配额记账）。
//
// 实现要点与 UpdateMetaExtra 一致：读现有 meta（缺失 ⇒ ErrMetaUnavailable，拒绝凭空
// 造 meta）→ 设 Tags → 走同一个 writeMetaBlob（tmp→rename + meta 桶配额）。
// **不重算内容哈希**（标签变更与文件内容无关）。
func (p filesMetaPolicy) UpdateMetaTags(ctx context.Context, owner string, root *storage.Root, rel string, tags []string) error {
	if root == nil {
		return files.ErrMetaUnavailable
	}
	mrel := meta.MetaPath(rel)
	raw, rerr := p.ReadMetaRaw(ctx, root, mrel)
	if rerr != nil {
		if errors.Is(rerr, os.ErrNotExist) {
			return files.ErrMetaUnavailable // 无 sidecar = 无内容基线，拒绝盲写
		}
		return rerr
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		return fmt.Errorf("meta: sidecar 损坏，拒绝更新标签: %w", uerr)
	}
	fm.Tags = tags
	return p.writeMetaBlob(ctx, owner, root, mrel, fm)
}

// applyMetaUpdateMode 按 ctx 模式把 extra 应用到 fm.Extra（单一实现，与 trusted 同语义）：
// merge（默认新增/同名更新）/ replace（整表替换）/ delete（删指定键）；
// merge/replace 下**值为 nil 的键视为删除**（JSON 直觉，与 --delete 等价）。
func applyMetaUpdateMode(ctx context.Context, fm *meta.FileMeta, extra map[string]any) {
	if fm.Extra == nil {
		fm.Extra = make(map[string]any, len(extra))
	}
	mode := syncpkg.MetaUpdateModeFrom(ctx)
	if mode == syncpkg.MetaUpdateReplace {
		fm.Extra = make(map[string]any, len(extra))
	}
	if mode == syncpkg.MetaUpdateDelete {
		for k := range extra {
			delete(fm.Extra, k)
		}
		return
	}
	for k, v := range extra {
		if v == nil {
			delete(fm.Extra, k) // null = 删除（JSON 直觉）
			continue
		}
		fm.Extra[k] = v
	}
}

// writeMetaBlob 把已构造好的 FileMeta 序列化并原子落盘 sidecar（含配额预留/差分结算）。
// 复用 WriteMeta 的落盘/配额/补偿口径，但不重算内容哈希（补录专用）。
func (p filesMetaPolicy) writeMetaBlob(ctx context.Context, owner string, root *storage.Root, mrel string, fm *meta.FileMeta) error {
	// **写入前校验**（2026-12 用户强制要求「确保校验成功后再 rename」）：非法 meta 绝不落盘
	// —— 与外部卷 `writeExternalMetaSidecar` 同口径，保证两条通道都"只提交可验证的数据"。
	if verr := meta.Validate(fm); verr != nil {
		return fmt.Errorf("meta: 校验失败，拒绝写入（保留旧 sidecar）: %w", verr)
	}
	data, merr := meta.Marshal(fm)
	if merr != nil {
		return fmt.Errorf("meta: 序列化失败: %w", merr)
	}
	if dirErr := p.prepareMetaDir(root, mrel); dirErr != nil {
		return dirErr
	}
	prev := int64(0)
	if fi, serr := root.Stat(mrel); serr == nil && fi != nil {
		prev = fi.Size()
	}
	scope, reservation, rerr := p.reserveMetaQuota(owner, mrel, int64(len(data)))
	if rerr != nil {
		return rerr
	}
	if reservation != nil {
		defer reservation.Release() // 幂等：Commit 后为 no-op
	}
	if werr := p.atomicWriteMeta(root, mrel, data); werr != nil {
		_ = root.Remove(mrel)
		if scope != nil && prev > 0 {
			scope.ReleaseUsage(prev)
		}
		return werr
	}
	if reservation != nil {
		reservation.Commit(int64(len(data)))
	}
	if scope != nil && prev > 0 {
		scope.ReleaseUsage(prev)
	}
	return nil
}

// seekEndSize 探测流的内容长度（SeekEnd 后复原到起点）；不支持 Seek 时返回错误（调用方跳过判据）。
func seekEndSize(r io.Seeker) (int64, error) {
	end, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, err
	}
	if _, serr := r.Seek(0, io.SeekStart); serr != nil {
		return 0, serr
	}
	return end, nil
}

// warnStaleMeta 记录「陈旧 sidecar」专用告警：与普通降级告警可区分（可作告警规则），
// 并在文案里给出可操作修复（重建 sidecar），避免运维只看到「下载失败」而无从下手。
func (p filesMetaPolicy) warnStaleMeta(rel string, contentSize, metaSize int64) {
	if p.h == nil || p.h.logger == nil {
		return
	}
	p.h.logger.Warn("可信卷 sidecar 陈旧（内容长度与 FileMeta.Size 不一致）：已拒绝下发未校验内容；重建 sidecar 可恢复（重写该文件或调用 WriteMeta）",
		"path", rel, "content_bytes", contentSize, "meta_bytes", metaSize,
		"cause", "主文件/sidecar 两次独立原子写之间的崩溃窗口（或内容被截断/追加）")
}

// warnDegrade 记录「读侧校验被跳过」的可观测信号（与显式 skip_verify 可区分）。
func (p filesMetaPolicy) warnDegrade(reason, rel string, err error) {
	if p.h == nil || p.h.logger == nil {
		return
	}
	p.h.logger.Warn("可信卷读校验降级为直通", "reason", reason, "path", rel, "error", err)
}

// warnDegradeDebug 同 warnDegrade，但用 Debug 级别（仅用于「sidecar 缺失」这类升级
// 后对所有存量文件都成立、按 Warn 会刷屏的预期状态）。
func (p filesMetaPolicy) warnDegradeDebug(reason, rel string, err error) {
	if p.h == nil || p.h.logger == nil {
		return
	}
	p.h.logger.Debug("可信卷读校验降级为直通", "reason", reason, "path", rel, "error", err)
}

// WriteMeta 计算并写入配套 .meta（本地卷上传到达即建；失败返回错误由调用方 Warn 兜底，
// 读路径下发不依赖 meta（长度取 Stat），但 sidecar 缺失时不做校验）。
// 配额记账（C1 修复：覆盖写做 Adjust 差分、不重复累计）：
//   - 写前 stat 旧 sidecar 大小 prev——覆盖写（rename 替换旧 inode）时先释放旧 committed，
//     再 Commit 新字节（net = new - prev，杜绝 owner meta 桶 Scope 随覆盖次数通胀）；
//   - 删除联动处（deleteQuarantinedFile）按 sidecar 实际大小 ReleaseUsage（见 write_ops.go）。
func (p filesMetaPolicy) WriteMeta(ctx context.Context, owner string, root *storage.Root, rel string, extra map[string]any) error {
	mrel := meta.MetaPath(rel)
	if err := p.writeMetaCore(ctx, owner, root, rel, mrel, extra); err != nil {
		// 统一补偿（对抗评审 P2）：任何失败分支都失效旧 sidecar——主文件已换新内容而
		// sidecar 仍描述旧内容会使读路径按旧分块校验恒失配（硬失败固化不可读，幂等重传
		// 不自愈）；删后退化为 missing → 读侧不校验（安全）。
		_ = root.Remove(mrel)
		return err
	}
	return nil
}

// writeMetaCore 是 WriteMeta 主体（计算 FileMeta → 配额预留 → 原子落盘）。
func (p filesMetaPolicy) writeMetaCore(ctx context.Context, owner string, root *storage.Root, rel, mrel string, extra map[string]any) error {
	// 计算 FileMeta：从已落盘文件（root 相对 rel）读取计算总 sha256+md5 + 分块。
	fm, err := p.computeMeta(ctx, root, rel)
	if err != nil {
		return err
	}
	// 覆盖写场景保留既有 extra（用户裁定 2026-10-26：默认**新增而非覆盖**）。
	inheritOldExtra(ctx, p, root, mrel, fm)
	// 随上传写入的自定义元数据（A/B/C 档；nil = 不写，零回归）。字段白名单与类型
	// 校验由调用方（upload handler）执行；此处直接落盘（不重复校验）。
	applyMetaExtra(fm, extra)
	data, err := meta.Marshal(fm)
	if err != nil {
		return err
	}
	// sidecar 落 meta 功能桶（`meta/<rel>.meta`）：与用户文件命名空间隔离。
	if dirErr := p.prepareMetaDir(root, mrel); dirErr != nil {
		return dirErr
	}
	// 写前 stat 旧 sidecar（覆盖写差分：prev 是旧 committed，先释放再落新）。
	prev := int64(0)
	if fi, serr := root.Stat(mrel); serr == nil && fi != nil {
		prev = fi.Size()
	}
	// 配额预留（owner 的 meta 桶 Scope）：不足 fail-closed（调用方 Warn 兜底，不落盘不超配额）。
	scope, reservation, err := p.reserveMetaQuota(owner, mrel, int64(len(data)))
	if err != nil {
		return err
	}
	defer func() {
		if reservation != nil {
			reservation.Release() // 仅未 Commit 时生效（Reservation 原子至多一次）
		}
	}()
	if err := p.atomicWriteMeta(root, mrel, data); err != nil {
		// C1 修复：覆盖写 meta 落盘失败 → 删旧 sidecar（best-effort）——残留描述旧
		// 内容的陈旧 meta 会使读路径按旧分块校验新内容恒失配（硬失败固化）；删后
		// 退化为 missing（读侧不校验）。
		// E-MAJOR 修复：**删旧 sidecar 时对称释放其已提交配额**（prev）——删除即释放
		// 磁盘字节，prev 仍占 meta 桶 Scope；否则磁盘释放但配额虚高（假 507），下次
		// 成功 WriteMeta prev=0 只 Commit 新字节，泄漏的 prev 永不复位（仅 reconcile 自愈）。
		_ = root.Remove(mrel)
		if scope != nil && prev > 0 {
			scope.ReleaseUsage(prev)
		}
		return err
	}
	// 配额落地：覆盖写先释放旧 committed（rename 替换旧 inode，旧字节不再占盘），
	// 再 Commit 新字节——差分 Adjust，防 owner meta 桶 Scope 随覆盖次数永久通胀。
	if scope != nil && prev > 0 {
		scope.ReleaseUsage(prev)
	}
	if reservation != nil {
		reservation.Commit(int64(len(data)))
		reservation = nil // 防止 defer Release 双放（Commit/Release 二选一）
	}
	return nil
}

// prepareMetaDir 确保 sidecar 目标父目录存在。
func (p filesMetaPolicy) prepareMetaDir(root *storage.Root, mrel string) error {
	dir := path.Dir(mrel)
	if dir == "." || dir == "" {
		return nil
	}
	return root.MkdirAll(dir, 0o755)
}

// reserveMetaQuota 在 owner 的 meta 桶 Scope 预留 sidecar 字节（不足 fail-closed）。
// 返回 (scope, reservation)：scope 供覆盖写差分（ReleaseUsage(prev)），reservation 供 Commit。
func (p filesMetaPolicy) reserveMetaQuota(owner, mrel string, size int64) (*quota.Scope, *quota.Reservation, error) {
	scope := p.h.quotaScopeFor(owner, mrel)
	if scope == nil {
		return nil, nil, nil // 无配额能力：不记账（与既有无配额部署一致）
	}
	res, rerr := scope.TryReserve(size)
	if rerr != nil {
		return nil, nil, rerr
	}
	return scope, res, nil
}

// atomicWriteMeta 复用存储层原子写（root 相对 + fsync + rename）：与主文件同语义。
// tmp 名带纳秒后缀防同 rel 并发写撞 O_EXCL（MINOR-2 修复）。
// m8 修复：写前清扫同 rel 旧 `.tmp.*` 孤儿（此前崩溃在 rename 前残留的 tmp 会常驻
// meta 桶占磁盘；下次 WriteMeta 自愈清理，防孤儿累积）。
func (p filesMetaPolicy) atomicWriteMeta(root *storage.Root, mrel string, data []byte) error {
	p.sweepMetaTmp(root, mrel)
	// **写前先删旧 sidecar**（评审 P2：崩溃窗口）。主文件与 sidecar 是两次独立原子写：覆盖写
	// 在两次写之间崩溃会留下「旧 sidecar + 新主文件」——读路径按旧分块恒失配 ⇒ 该文件**永久
	// fail-closed 500**（不自愈）。先删使该窗口退化为「无 sidecar」（读侧不校验/按 missing
	// 语义降级），宁可缺证据也不留**错证据**。删除失败不阻断（best-effort：后续 rename 会覆盖）。
	_ = root.Remove(mrel)
	tmpRel := mrel + fmt.Sprintf(".tmp.%d", time.Now().UnixNano())
	f, ferr := root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if ferr != nil {
		return ferr
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		_ = root.Remove(tmpRel)
		return werr
	}
	if cerr != nil {
		_ = root.Remove(tmpRel)
		return cerr
	}
	if rerr := root.Rename(tmpRel, mrel); rerr != nil {
		_ = root.Remove(tmpRel)
		return rerr
	}
	return nil
}

// sweepMetaTmp 清理 mrel 同目录的旧 meta tmp 孤儿（崩溃残留）。best-effort：删除失败仅
// 日志语义（下次写再试）。
//
// 兼容三种真实命名（全部由代码生成，逐一核对）：
//   - `.tmp.<nano>`：本文件 atomicWriteMeta 的 tmp 名（`<base>.tmp.<unixNano>`）；
//   - `.<base>.tmp-*`：**LocalFS.writeFileAtomic** 经 `os.CreateTemp` 以 pattern
//     `"."+base+".tmp-*"` 生成的真实名（**带前导点**）——此前只匹配无前导点变体，导致这类孤儿实际**从未**被清理
//     （我的 m9 首版修复即此错：判据与生成端不一致 + fixture 用了假名 ⇒ 假绿）。
//
// **刻意不匹配** `<base>.tmp-*`（无前导点）：全仓无该命名的生成端，而它会误删合法 sidecar
// （如用户文件 `x.meta.tmp-abc` 的 sidecar `x.meta.tmp-abc.meta`）——宁漏不误删。

// metaTmpSweepLast 是上次清扫时刻（unix nano；0 = 从未清扫）。进程级共享，
// 并发下可能两个 goroutine 同时扫（无害：Remove 幂等）。
//
// 测试**不得**直接改写它（见 metaTmpSweepDeps 的说明）：2026-12 实测该写法造成
// flake——`TestFilesMetaPolicy_SweepMetaTmp`（t.Parallel）与其它用例互相 Store 时间戳 ⇒
// 清扫被节流跳过 ⇒ 偶发「孤儿应被清扫」红（CI Test Heavy Server 命中）。
var metaTmpSweepLast atomic.Int64

// metaTmpSweepDeps 是 sweepMetaTmp 的可注入依赖：节流状态、窗口与目录枚举入口。
//
// 为什么参数化（AGENTS「全局能力可测试化」三件套）：
//   - 生产路径用 metaTmpSweepDefault（包级唯一实例，进程级节流语义不变）；
//   - 测试用**本地实例**（自持 last/readDir）⇒ 不触碰包级可变状态 ⇒ 用例可 t.Parallel()
//     且互不干扰。
//
// 历史：此前 `metaTmpReadDir` 与 `metaTmpSweepThrottle` 是包级可变量，测试在运行期替换并用
// t.Cleanup 恢复——那是并发不安全且会干扰其它读同一 seam 的用例（本仓明令禁止的形态）。
type metaTmpSweepDeps struct {
	last     *atomic.Int64
	throttle time.Duration
	readDir  func(*storage.Root, string) ([]os.DirEntry, error)
}

// metaTmpSweepDefault 是生产路径的 sweep 依赖（进程级节流窗口 1 分钟）。
var metaTmpSweepDefault = metaTmpSweepDeps{
	last:     &metaTmpSweepLast,
	throttle: time.Minute,
	readDir:  func(root *storage.Root, dir string) ([]os.DirEntry, error) { return root.ReadDir(dir) },
}

// sweepMetaTmp 清理同目录内 .meta 写的 `.tmp` 孤儿（best-effort；失败静默——孤儿只占少量
// meta 桶配额，不阻断读写）。**节流**：同一进程内至多每窗口时长枚举一次目录，
// 防写路径全量大目录 O(n²)（第 5 轮评审 ⑥）；孤儿多存活一个窗口属可接受降级。
func (p filesMetaPolicy) sweepMetaTmp(root *storage.Root, mrel string) {
	p.sweepMetaTmpWith(metaTmpSweepDefault, root, mrel)
}

// sweepMetaTmpWith 是 sweepMetaTmp 的**依赖注入形式**（测试用本地 deps，生产经 sweepMetaTmp）。
func (p filesMetaPolicy) sweepMetaTmpWith(d metaTmpSweepDeps, root *storage.Root, mrel string) {
	now := time.Now()
	if prev := d.last.Load(); prev != 0 && now.Sub(time.Unix(0, prev)) < d.throttle {
		return
	}
	d.last.Store(now.UnixNano())
	dir := path.Dir(mrel)
	bn := path.Base(mrel)
	prefixes := []string{bn + ".tmp.", "." + bn + ".tmp-"}
	es, err := d.readDir(root, dir)
	if err != nil {
		return // 目录不存在/不可读：无孤儿可清
	}
	for _, e := range es {
		if hasAnyPrefix(e.Name(), prefixes) {
			_ = root.Remove(path.Join(dir, e.Name()))
		}
	}
}

// hasAnyPrefix 报告 name 是否以任一前缀开头（sweep 判据的单一实现，防两处拷贝漂移）。
func hasAnyPrefix(name string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// computeMeta 从 root 相对 rel 的文件计算完整 FileMeta（流式读一遍，双算法 + 分块）。
func (p filesMetaPolicy) computeMeta(ctx context.Context, root *storage.Root, rel string) (*meta.FileMeta, error) {
	// 用户可见语义：加密卷算**明文**分块/哈希（与读面同口径；否则 sidecar 存密文哈希
	// 在加密卷上无意义——读面按明文流无法用它校验，且跨面语义不一致）。
	rc, err := rootfs.OpenUserVisibleRead(root, rel)
	if err != nil {
		return nil, fmt.Errorf("可信卷 meta 打开文件 %s: %w", rel, err)
	}
	defer rc.Close()
	stater, ok := rc.(interface{ Stat() (os.FileInfo, error) })
	if !ok {
		return nil, fmt.Errorf("可信卷 meta 打开句柄不支持 Stat: %T", rc)
	}
	fi, serr := stater.Stat()
	if serr != nil {
		return nil, fmt.Errorf("可信卷 meta stat %s: %w", rel, serr)
	}
	// G3 修复：本地卷 sidecar 分块大小也接线 trusted_volume.chunk_size（此前硬编码 0
	// 自适应，同一文件在本地/外部卷得到不同 ChunkSize）。
	chunkSize := int64(0)
	if p.h.cfgPtr != nil {
		if cfg := p.h.cfgPtr.Load(); cfg != nil {
			chunkSize = int64(cfg.TrustedVolume.ChunkSize)
		}
	}
	c, cerr := meta.NewCalculator(fi.Size(), meta.ResolveChunkSize(chunkSize, fi.Size()))
	if cerr != nil {
		return nil, cerr
	}
	if _, cerr := c.ReadFrom(rc); cerr != nil {
		return nil, fmt.Errorf("可信卷 meta 计算 %s: %w", rel, cerr)
	}
	fm := c.Finish()
	fm.Name = path.Base(strings.ReplaceAll(rel, "\\", "/"))
	// 原始文件时间由 sproxy 统一保存（download-manager 等客户端读取的“真实数据”）。
	// 本地卷从已落盘文件取；外部卷由 trusted.Wrap 写面在 FileMeta 中记录。
	fm.MTime = fi.ModTime().UTC().Format(time.RFC3339)
	fm.CTime = time.Now().UTC().Format(time.RFC3339)
	return fm, nil
}

// ---- 路由注册引用的薄适配（路由 pattern 与处理器名逐字不变） ----

func (h *Handlers) uploadInit(w http.ResponseWriter, r *http.Request) {
	h.fileService().UploadInit(w, r)
}

func (h *Handlers) uploadChunk(w http.ResponseWriter, r *http.Request) {
	h.fileService().UploadChunk(w, r)
}

func (h *Handlers) uploadStatus(w http.ResponseWriter, r *http.Request) {
	h.fileService().UploadStatus(w, r)
}

func (h *Handlers) uploadSessions(w http.ResponseWriter, r *http.Request) {
	h.fileService().UploadSessions(w, r)
}

func (h *Handlers) uploadComplete(w http.ResponseWriter, r *http.Request) {
	h.fileService().UploadComplete(w, r)
}

func (h *Handlers) downloadChunk(w http.ResponseWriter, r *http.Request) {
	h.fileService().DownloadChunk(w, r)
}

// 编译期断言：*metrics.Metrics 满足领域的计量窄接口（零适配代码，无需包装）。
var _ files.Metrics = (*metrics.Metrics)(nil)

// applyMetaExtra 把随上传写入的 extra **合并**到 FileMeta（用户裁定 2026-10-26：默认新增
// 而非覆盖——二次上传不丢旧 KV）。nil/空 = 不写（零回归）；既有 Extra 保留、同名键被
// 新值更新。
func applyMetaExtra(fm *meta.FileMeta, extra map[string]any) {
	if len(extra) == 0 {
		return
	}
	if fm.Extra == nil {
		fm.Extra = make(map[string]any, len(extra))
	}
	maps.Copy(fm.Extra, extra)
}

// checksumAndSize 取「整文件 checksum + 大小」：**优先轻量能力**
// （`meta.ChecksumProvider`，免加载冷结构 meta —— 实测单文件常驻 78 MB / 解析 ≈584 ms），
// **不可用/失败/为空则回退**完整 `FileMeta`（装饰链内层可能未实现该能力 ⇒ 真零回归）。
//
// 抽成 helper：既收敛了「能力探测 + 回退」的重复，也避免调用点认知复杂度超门禁。
func checksumAndSize(ctx context.Context, fsys syncpkg.FS, key string) (string, int64) {
	if cp, ok := meta.AssertChecksumProvider(fsys); ok {
		if got, sz, cerr := cp.ChecksumAndSize(ctx, key); cerr == nil && got != "" {
			return got, sz
		}
	}
	if pv, ok := fsys.(meta.Provider); ok {
		if fm, ferr := pv.FileMeta(ctx, key); ferr == nil && fm != nil {
			return fm.TotalSHA256, fm.Size
		}
	}
	return "", 0
}
