// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// pikpak_repair_link.go：为「缺失分块修复」提供**账号区直链**（2026-12-07）。
//
// 背景：pikpak 对**未转存**的匿名分享只开放部分数据（实测 56.9%，越界 416）⇒ 匿名直链无法覆盖整块；
// pikget 之所以能下完，是因为它走**账号区**（分享先转存到自有网盘，再从自有文件取直链）。
// 本文件把同一条路接通到 sproxy 的 `repair-chunks`：解析分享 → 转存 → 取直链 → （修复后）删除转存副本。
//
// 纪律：**只删本次转存产生的副本**（`owned=true` 表示文件本就在自有网盘 ⇒ 绝不删）。

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/netutil"

	"github.com/cocomhub/sproxy/pkg/volume/ext/pikpak"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
)

// shareHTTPClient 是「归一分享地址（跟随 keepshare 重定向）」用的 HTTP client。
//
// 必须隔离连接池（R19）：不复用 DefaultTransport，避免与其它并行请求互相影响。
func shareHTTPClient() *http.Client {
	return httpc.NewHTTPClient(httpc.Options{
		Transport:     netutil.IsolatedTransport(),
		ClientTimeout: 30 * time.Second,
	})
}

// pikpakRepairAPI 是本文件需要的最小账号区 API（便于测试用替身）。
type pikpakRepairAPI interface { // NOSONAR: S8196 — 能力接口（非 -er 角色命名），设计保留
	RestoreShare(ctx context.Context, shareID string, fileIDs []string, parentID string) (string, bool, error)
	FindByID(ctx context.Context, fileID string) (*pikpak.FileMeta, error)
	List(ctx context.Context, parentID string) ([]pikpak.FileMeta, error)
	ListRecursive(ctx context.Context, parentID string) ([]pikpak.FileMeta, error)
	DownloadLink(ctx context.Context, fileID string) (string, error)
	Delete(ctx context.Context, fileIDs []string) error
	DeletePermanent(ctx context.Context, fileIDs []string) error
}

// pikpakAccountLinker 把「分享地址 + 文件名/大小」转成账号区直链，并返回清理函数。
//
// 流程：解析分享（匿名 meta 已够用：拿 share_id 与 file id）→ 转存 → 自有文件直链。
func pikpakAccountLinker(api pikpakRepairAPI, resolveShare func(ctx context.Context, url string) (*pikpak.ShareMeta, error)) func(ctx context.Context, sourceURL, name string, size int64) (secretdata.AccountLink, error) {
	return func(ctx context.Context, sourceURL, name string, size int64) (secretdata.AccountLink, error) {
		if api == nil || resolveShare == nil {
			return secretdata.AccountLink{}, errors.New("账号区修复未装配（pikpak API 或解析器缺失）")
		}
		// keepshare 镜像需先跟随重定向拿**真实分享 URL**（否则 share 解析恒 NOT_FOUND）。
		normURL, _, nerr := pikpak.NormalizeShareURL(ctx, shareHTTPClient(), sourceURL)
		if nerr != nil {
			return secretdata.AccountLink{}, fmt.Errorf("归一分享地址失败: %w", nerr)
		}
		meta, err := resolveShare(ctx, normURL)
		if err != nil {
			return secretdata.AccountLink{}, fmt.Errorf("解析分享失败: %w", err)
		}
		file, perr := pickShareFile(meta, name, size)
		if perr != nil {
			return secretdata.AccountLink{}, perr
		}
		return restoreAndLink(ctx, api, meta.ShareID, file.ID, name)
	}
}

// restoreAndLink 转存分享文件并取**账号区**直链；非 owned 时附带「删除副本」清理函数。
func restoreAndLink(ctx context.Context, api pikpakRepairAPI, shareID, fileID, name string) (secretdata.AccountLink, error) {
	ownID, owned, rerr := api.RestoreShare(ctx, shareID, []string{fileID}, "")
	if rerr != nil {
		return secretdata.AccountLink{}, fmt.Errorf("转存分享文件失败: %w", rerr)
	}
	_ = owned
	// RestoreShare 对单文件可能返回**文件夹**（`Pack From Shared`）⇒ 必须定位到真实文件
	// （复用 hybrid 的同一实现，避免第二份挑选逻辑）。
	file, ferr := pikpak.LocateRestoredFileIn(ctx, api, ownID, name)
	if ferr != nil {
		return secretdata.AccountLink{}, fmt.Errorf("定位转存文件失败: %w", ferr)
	}
	ownID = file.ID
	link, lerr := api.DownloadLink(ctx, ownID)
	if lerr != nil && errors.Is(lerr, pikpak.ErrFileInRecycleBin) {
		// 转存幂等命中**已在回收站**的旧副本（此前修复的清理把它移入回收站）⇒ 永久删除后重转一次。
		if perr := api.DeletePermanent(ctx, []string{ownID}); perr != nil {
			return secretdata.AccountLink{}, fmt.Errorf("清理回收站副本失败: %w", perr)
		}
		ownID, owned, rerr = api.RestoreShare(ctx, shareID, []string{fileID}, "")
		if rerr != nil {
			return secretdata.AccountLink{}, fmt.Errorf("重新转存失败: %w", rerr)
		}
		_ = owned
		file, ferr = pikpak.LocateRestoredFileIn(ctx, api, ownID, name)
		if ferr != nil {
			return secretdata.AccountLink{}, fmt.Errorf("定位转存文件失败（重试）: %w", ferr)
		}
		ownID = file.ID
		link, lerr = api.DownloadLink(ctx, ownID)
	}
	if lerr != nil {
		return secretdata.AccountLink{}, fmt.Errorf("取账号区直链失败: %w", lerr)
	}
	out := secretdata.AccountLink{URL: link}
	if owned {
		return out, nil // 文件本就在自有网盘 ⇒ 绝不删
	}
	out.Cleanup = func() error {
		if derr := api.Delete(context.WithoutCancel(ctx), []string{ownID}); derr != nil {
			slog.Warn("修复用的转存副本删除失败（请人工清理）", "file_id", ownID, "error", derr)
			return derr
		}
		return nil
	}
	return out, nil
}

// pickShareFile 在分享内挑**唯一**匹配的文件（size 唯一优先，再按 name；0/多命中报错）。
func pickShareFile(meta *pikpak.ShareMeta, name string, size int64) (*pikpak.ShareFile, error) {
	if meta == nil || len(meta.Files) == 0 {
		return nil, errors.New("分享内没有文件")
	}
	if file, ok := pickBySize(meta, size); ok {
		return file, nil
	}
	var byName []*pikpak.ShareFile
	for i := range meta.Files {
		if nameMatchesShare(meta.Files[i].Name, name) {
			byName = append(byName, &meta.Files[i])
		}
	}
	switch len(byName) {
	case 1:
		return byName[0], nil
	case 0:
		return nil, fmt.Errorf("分享内没有与 meta 匹配的文件（name=%q size=%d）", name, size)
	default:
		return nil, fmt.Errorf("分享内有 %d 个候选匹配（无法唯一确定，拒绝猜）", len(byName))
	}
}

// pickBySize 按 size 唯一命中挑文件：恰好 1 个 ⇒ 返回它；多个 ⇒ 收敛候选集合（继续按 name 挑）；
// 0 个/未给 size ⇒ 保持原集合。
func pickBySize(meta *pikpak.ShareMeta, size int64) (*pikpak.ShareFile, bool) {
	if size <= 0 {
		return nil, false
	}
	var hits []*pikpak.ShareFile
	for i := range meta.Files {
		if meta.Files[i].Size == size {
			hits = append(hits, &meta.Files[i])
		}
	}
	if len(hits) == 1 {
		return hits[0], true
	}
	if len(hits) > 1 {
		meta.Files = deref(hits) // 收窄候选，供 name 二次筛选
	}
	return nil, false
}

// nameMatchesShare 允许只比 basename、大小写不敏感（meta 存归档名，分享内是原始名）。
func nameMatchesShare(shareName, metaName string) bool {
	if strings.EqualFold(shareName, metaName) {
		return true
	}
	base := func(s string) string {
		if i := strings.LastIndex(s, "/"); i >= 0 {
			return s[i+1:]
		}
		return s
	}
	return strings.EqualFold(base(shareName), base(metaName))
}

// deref 把指针切片转成值切片（仅用于重新组装的匹配集合）。
func deref(in []*pikpak.ShareFile) []pikpak.ShareFile {
	out := make([]pikpak.ShareFile, 0, len(in))
	for _, f := range in {
		if f != nil {
			out = append(out, *f)
		}
	}
	return out
}
