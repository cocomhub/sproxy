// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package ops

// du.go 是 `GET /api/du`（按目录递归统计：子目录数/文件数/字节）的 HTTP 面与遍历入口。
//
// 迁移史（Phase 6）：此前位于装配根 `pkg/server/du.go`。它只依赖「租户解析 / 卷定位 /
// 外部卷 FS」三个窄能力（装配态经 `DuDeps` 注入），与用量统计域的 `WalkRoot`/`WalkFS`
// 同源，故整体归位到本包。
//
// 语义要点（判据 32：迁移不得改对外行为）：
//   - 卷 URI：`/` 开头 = 卷根起算；空 = 当前卷根（user 桶）；
//   - 卷定位走 `LocateForRead`（ACL 收口，未命中统一 404，不泄卷存在性）；
//   - 外部卷（无本地 Root）走外部 FS 递归统计；
//   - 遍历 IO 错误 ⇒ 500 + `success:false`（**fail-closed**，不得把部分结果当完整结果）。

import (
	"log/slog"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/internal/httpjson"
	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/pathguard"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// du 端点的错误文案（与装配根 errors.go 的同一组用户可见文案，判据 32 逐字一致）。
const (
	duMsgInvalidFilename = "无效的文件名"
	duMsgFileNotFound    = "文件不存在"
	duMsgInvalidPath     = "无效的文件路径"
)

// DuResponse 是 GET /api/du 的响应体。
// data 为空表示成功但路径下无条目（或路径本身即空目录）；遍历 IO 错误返回
// success:false（fail-closed——不得把部分结果当完整结果）。
type DuResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message,omitempty"`
	Data    *Data  `json:"data,omitempty"`
}

// DuDeps 是 du 端点的窄能力（惰性/回调，判据 51）。
type DuDeps struct {
	// TenantFor 解析 owner 的默认卷租户（nil = 不可用）。
	TenantFor func(owner string) *storage.Tenant
	// LocateForRead 定位 rel 实际所在卷（ACL 收口；唯一实现在 pkg/volume）。
	LocateForRead func(owner, rel, explicitVol string) (volume.Resolution, bool)
	// DefaultVolumeAllows 报告 owner 是否被允许访问默认卷（全视图未命中时的回落判据）。
	DefaultVolumeAllows func(owner string) bool
	// ExternalVolumeByName 按名字查外部卷（owner ACL 由调用方判定）。
	ExternalVolumeByName func(owner, name string) (volume.Volume, bool)
	// HasLocalRoot 报告该卷是否有本地根（false ⇒ 走外部 FS 统计）。
	HasLocalRoot func(owner, name string) bool
	// ExternalFS 返回外部卷的 FS（ok=false ⇒ 视为不存在）。
	ExternalFS func(volName string) (syncpkg.FS, bool)
	// ExternalFSFor 按 (owner, name) 返回外部卷 FS（同名用户卷必须按 owner 区分）。
	ExternalFSFor func(owner, name string) (syncpkg.FS, bool)
	// Logger 是业务日志器（nil → slog.Default）。
	Logger *slog.Logger
}

// Du 是 du 端点的载体。
type Du struct{ d DuDeps }

// NewDu 构造 du 端点载体。
func NewDu(d DuDeps) *Du { return &Du{d: d} }

func (d *Du) log() *slog.Logger {
	if d == nil || d.d.Logger == nil {
		return slog.Default()
	}
	return d.d.Logger
}

// HandleDu 处理 GET /api/du?path=<rel>[&volume=<name>]：按目录递归统计
// （子目录数/文件数/字节）。owner 从认证派生；卷定位走 LocateForRead
// （ACL 收口，未命中统一 404，不泄卷存在性）。path 缺省 = 当前卷根（user 桶）。
func (d *Du) HandleDu(w http.ResponseWriter, r *http.Request) {
	owner := storage.NormalizeOwner(authn.ActorFrom(r.Context()))
	tnt0 := d.tenantFor(owner)
	if tnt0 == nil || tnt0.Root() == nil {
		httpjson.Send(w, http.StatusBadRequest, DuResponse{Success: false, Message: duMsgInvalidPath})
		return
	}

	remotePath := r.URL.Query().Get("path")
	// **卷 URI 语义**（用户口径 2026-10-14）：以 `/` 开头 = **卷根起算**（`du <卷>:/a/b`）⇒ 去掉前导
	// 斜杠后按 user 桶相对路径解析；空/`/` = 卷根。此前绝对路径被 `ValidateFilePath` 拒绝 ⇒
	// `du <卷>:/` 恒 400（实测）。
	remotePath = strings.TrimPrefix(strings.TrimSpace(remotePath), "/")
	var rel string
	if remotePath == "" {
		rel = tnt0.UserRoot()
	} else {
		if _, err := pathguard.ValidateFilePath(remotePath); err != nil {
			httpjson.Send(w, http.StatusBadRequest, DuResponse{Success: false, Message: duMsgInvalidFilename})
			return
		}
		var ok bool
		rel, ok = tnt0.UserRel(remotePath)
		if !ok {
			httpjson.Send(w, http.StatusBadRequest, DuResponse{Success: false, Message: duMsgInvalidPath})
			return
		}
	}

	// **外部卷**（加密/远端卷：无本地 Root）：走**外部 FS** 递归统计。此前恒 404——`locateForRead`
	// 需要本地租户，而外部卷没有 ⇒ `du <外部卷>:/…` 不可用（实测）。
	if explicitVolEarly := r.URL.Query().Get("volume"); explicitVolEarly != "" {
		if v, ok := d.externalVolumeByName(owner, explicitVolEarly); ok && !d.hasLocalRoot(owner, explicitVolEarly) {
			d.duExternalVolume(w, r, owner, v, remotePath)
			return
		}
	}

	// 卷定位（ACL 收口）：显式 ?volume= 只在指定卷定位；未命中 → 404
	// （与 download 一致，不泄卷存在性）。全视图未命中时仅当默认卷对
	// owner 授权才回落默认租户（与下载回落语义一致）。
	explicitVol := r.URL.Query().Get("volume")
	tnt := tnt0
	loc, found := d.locateForRead(owner, rel, explicitVol)
	switch {
	case found:
		tnt = loc.Tenant
	case explicitVol != "", !d.defaultVolumeAllows(owner):
		httpjson.Send(w, http.StatusNotFound, DuResponse{Success: false, Message: duMsgFileNotFound})
		return
	default:
		// 全视图未命中（默认卷回落）：仍以默认租户根 stat 探测路径存在性——
		// 不存在 → 404（与 download 回落语义一致，不泄卷存在性）。
		if _, serr := tnt.Root().Stat(rel); serr != nil {
			httpjson.Send(w, http.StatusNotFound, DuResponse{Success: false, Message: duMsgFileNotFound})
			return
		}
	}

	data, werr := WalkRoot(tnt.Root(), rel)
	if werr != nil {
		d.log().WarnContext(r.Context(), "du: 遍历目录失败", "path", rel, "volume", tnt.ID, "error", werr)
		httpjson.Send(w, http.StatusInternalServerError, DuResponse{Success: false, Message: "遍历目录失败"})
		return
	}
	httpjson.Send(w, http.StatusOK, DuResponse{Success: true, Data: data})
}

// duExternalVolume 统计**外部卷**（无本地 Root）子树：经同一可信链取外部 FS，用 `externalVolumeKey`
// 把用户可见路径翻译为卷内键（与 ListDirView/ExternalStat 同一解析），再递归列举统计。
// 语义与本地 `WalkRoot` 对齐（跳过 .__ 魔法目录与 checksums.json/LAYOUT_VERSION 元数据）。
func (d *Du) duExternalVolume(w http.ResponseWriter, r *http.Request, owner string, v volume.Volume, remotePath string) {
	fsys, ok := d.externalFSFor(owner, v.Name)
	if !ok || !v.Authorize(owner) {
		httpjson.Send(w, http.StatusNotFound, DuResponse{Success: false, Message: duMsgFileNotFound})
		return
	}
	// 用户可见路径 → 卷内键：`ResolveUserLocation` 是**唯一入口**（含路径安全校验；空路径 = user 桶根）。
	loc, kerr := v.ResolveUserLocation(owner, remotePath)
	if kerr != nil {
		httpjson.Send(w, http.StatusBadRequest, DuResponse{Success: false, Message: duMsgInvalidPath})
		return
	}
	key := loc.FSPath()
	data, werr := WalkFS(r.Context(), fsys, key)
	if werr != nil {
		d.log().WarnContext(r.Context(), "du: 遍历外部卷失败", "volume", v.Name, "path", remotePath, "error", werr)
		httpjson.Send(w, http.StatusInternalServerError, DuResponse{Success: false, Message: "遍历目录失败"})
		return
	}
	data.Path = "/" + strings.TrimPrefix(remotePath, "/")
	httpjson.Send(w, http.StatusOK, DuResponse{Success: true, Data: data})
}

// externalFSFor 按 (owner, name) 取外部 FS；未注入 owner 维度时回落旧卷名接口。
func (d *Du) externalFSFor(owner, name string) (syncpkg.FS, bool) {
	if d == nil {
		return nil, false
	}
	if d.d.ExternalFSFor != nil {
		return d.d.ExternalFSFor(owner, name)
	}
	return d.externalFS(name)
}

// 以下是 nil 安全访问器（Deps 字段是函数类型，未注入即 nil）。
func (d *Du) tenantFor(owner string) *storage.Tenant {
	if d == nil || d.d.TenantFor == nil {
		return nil
	}
	return d.d.TenantFor(owner)
}

func (d *Du) locateForRead(owner, rel, explicitVol string) (volume.Resolution, bool) {
	if d == nil || d.d.LocateForRead == nil {
		return volume.Resolution{}, false
	}
	return d.d.LocateForRead(owner, rel, explicitVol)
}

func (d *Du) defaultVolumeAllows(owner string) bool {
	if d == nil || d.d.DefaultVolumeAllows == nil {
		return false
	}
	return d.d.DefaultVolumeAllows(owner)
}

func (d *Du) externalVolumeByName(owner, name string) (volume.Volume, bool) {
	if d == nil || d.d.ExternalVolumeByName == nil {
		return volume.Volume{}, false
	}
	return d.d.ExternalVolumeByName(owner, name)
}

func (d *Du) hasLocalRoot(owner, name string) bool {
	if d == nil || d.d.HasLocalRoot == nil {
		return false
	}
	return d.d.HasLocalRoot(owner, name)
}

func (d *Du) externalFS(name string) (syncpkg.FS, bool) {
	if d == nil || d.d.ExternalFS == nil {
		return nil, false
	}
	return d.d.ExternalFS(name)
}
