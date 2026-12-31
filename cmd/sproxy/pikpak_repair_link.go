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
	"path"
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
			// 分享已下架/删除是**永久条件** ⇒ 对齐成领域哨兵，执行器据此转人工（不再重试）。
			if errors.Is(err, pikpak.ErrShareGone) {
				return secretdata.AccountLink{}, fmt.Errorf("%w: %v", secretdata.ErrSourceGone, err)
			}
			return secretdata.AccountLink{}, fmt.Errorf("解析分享失败: %w", err)
		}
		file, perr := pickShareFile(meta, name, size)
		if perr != nil {
			return secretdata.AccountLink{}, perr
		}
		// 转存产物名以**分享内实际选中文件名**为准（调用方传入的 name 可能是截断/展示名，
		// 与之不同；LocateRestoredFileIn 现要求精确目标名，不能再用错名轮询）。
		wantName := path.Base(strings.TrimSpace(file.Name))
		if wantName == "" || wantName == "." || wantName == "/" {
			wantName = name
		}
		return restoreAndLink(ctx, api, meta.ShareID, file.ID, wantName, size)
	}
}

// restoreAndLink 转存分享文件并取**账号区**直链；非 owned 时附带「删除副本」清理函数。
//
// 两轮上限：转存可能幂等命中**回收站副本**（此前修复的清理把它移入回收站）⇒
// 第 1 轮取直链失败时永久删除该副本，第 2 轮重新转存并定位。
func restoreAndLink(ctx context.Context, api pikpakRepairAPI, shareID, fileID, name string, wantSize int64) (secretdata.AccountLink, error) {
	var lastID string
	for attempt := range 2 {
		link, ownID, owned, err := linkRestoredOnce(ctx, api, shareID, fileID, name, wantSize)
		if err == nil {
			return buildAccountLink(ctx, api, link, ownID, owned), nil
		}
		if !errors.Is(err, pikpak.ErrFileInRecycleBin) {
			return secretdata.AccountLink{}, err
		}
		lastID = ownID
		if perr := api.DeletePermanent(ctx, []string{ownID}); perr != nil {
			return secretdata.AccountLink{}, fmt.Errorf("清理回收站副本失败: %w", perr)
		}
		slog.Info("转存命中回收站副本，已永久删除并重转", "file_id", ownID, "attempt", attempt+1)
	}
	return secretdata.AccountLink{}, fmt.Errorf("取账号区直链失败：回收站副本（%s）清理后仍不可用", lastID)
}

// linkRestoredOnce 转存一次 → 定位真实文件 → 取直链；失败时返回定位到的 id 供清理。
func linkRestoredOnce(ctx context.Context, api pikpakRepairAPI, shareID, fileID, name string, wantSize int64) (link, ownID string, owned bool, err error) {
	ownID, owned, err = api.RestoreShare(ctx, shareID, []string{fileID}, "")
	if err != nil {
		return "", "", false, fmt.Errorf("转存分享文件失败: %w", err)
	}
	// RestoreShare 对单文件返回**文件夹**（`Pack From Shared`）且转存是**异步**的
	// （RESTORE_START）⇒ 必须轮询定位到真实文件（复用 hybrid 同一实现）。
	file, ferr := locateRestoredWithWait(ctx, api, ownID, name)
	if ferr != nil {
		return "", "", false, fmt.Errorf("定位转存文件失败: %w", ferr)
	}
	// **先比大小再取链**：转存副本若比 meta 小/大，说明源本身被截断或已被替换，
	// 取链只会拿到 416（真机 2026-12-07：每次白转存 + 多次 416 重试）。
	if wantSize > 0 && file.Size != wantSize {
		return "", file.ID, owned, fmt.Errorf("%w: 转存副本大小与 meta 不一致（%d vs %d）——源被截断或已被替换",
			secretdata.ErrRepairSourceInvalid, file.Size, wantSize)
	}
	link, lerr := api.DownloadLink(ctx, file.ID)
	if lerr != nil {
		return "", file.ID, owned, fmt.Errorf("取账号区直链失败: %w", lerr)
	}
	return link, file.ID, owned, nil
}

// locateRestoredWithWait 轮询定位转存结果（转存异步：新副本可能几秒后才可见）。
func locateRestoredWithWait(ctx context.Context, api pikpakRepairAPI, ownID, name string) (*pikpak.FileMeta, error) {
	const ( // 上限 60s：转存小文件通常 1-3s，大文件上传完成前不可见
		attempts = 20
		interval = 3 * time.Second
	)
	var lastErr error
	for i := range attempts {
		file, err := pikpak.LocateRestoredFileIn(ctx, api, ownID, name)
		if err == nil {
			return file, nil
		}
		lastErr = err
		if i == attempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return nil, lastErr
		case <-time.After(interval):
		}
	}
	return nil, lastErr
}

// buildAccountLink 组装直链结果；非 owned（本次转存副本）附带删除副本的清理函数。
func buildAccountLink(ctx context.Context, api pikpakRepairAPI, link, ownID string, owned bool) secretdata.AccountLink {
	out := secretdata.AccountLink{URL: link}
	if owned {
		return out // 文件本就在自有网盘 ⇒ 绝不删
	}
	out.Cleanup = func() error {
		// **必须永久删除**：软删（batchTrash）只移垃圾箱，仍占网盘配额
		// （真机 2026-12-07：6 份转存副本在垃圾箱占 9.3 GiB，免费账号仅 6 GB 可见空间）。
		if derr := api.DeletePermanent(context.WithoutCancel(ctx), []string{ownID}); derr != nil {
			slog.Warn("修复用的转存副本删除失败（请人工清理）", "file_id", ownID, "error", derr)
			return derr
		}
		return nil
	}
	return out
}

// pickShareFile 在分享内挑**唯一**匹配的文件（size 唯一优先，再按 name；0/多命中报错）。
func pickShareFile(meta *pikpak.ShareMeta, name string, size int64) (*pikpak.ShareFile, error) {
	if meta == nil || len(meta.Files) == 0 {
		return nil, errors.New("分享内没有文件")
	}
	if size > 0 {
		return pickSameSize(meta, name, size)
	}
	// size 未知（老 meta）：只能按名字收敛，仍要求唯一。
	return pickByName(meta, name)
}

// pickSameSize 在「已知期望大小」时挑文件：**必须先同大小**，再用名字收敛。
//
// 为什么不能按名字回落：缺块修复按 meta 的 `Offset/OrigSize` 取明文区间，大小不同就不是同一个
// 对象；按名字挑到别的文件会先转存一整份（可达数 GB）再在长度校验处失败 —— 纯浪费
// （真机 2026-12-07：两条记录源被替换，白转存 1.9 GB / 4.6 GB）。
func pickSameSize(meta *pikpak.ShareMeta, name string, size int64) (*pikpak.ShareFile, error) {
	var hits []*pikpak.ShareFile
	for i := range meta.Files {
		if meta.Files[i].Size == size {
			hits = append(hits, &meta.Files[i])
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		return nil, fmt.Errorf("分享内没有与 meta **同大小**的文件（期望 %d 字节）——源可能已被替换，拒绝转存", size)
	}
	var named []*pikpak.ShareFile
	for _, f := range hits {
		if nameMatchesShare(f.Name, name) {
			named = append(named, f)
		}
	}
	if len(named) == 1 {
		return named[0], nil
	}
	return nil, fmt.Errorf("分享内有 %d 个同大小候选、其中 %d 个名字匹配（无法唯一确定，拒绝转存）", len(hits), len(named))
}

// pickByName 在 size 未知时按名字挑（必须唯一命中）。
func pickByName(meta *pikpak.ShareMeta, name string) (*pikpak.ShareFile, error) {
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
		return nil, fmt.Errorf("分享内没有与 meta 匹配的文件（name=%q）", name)
	default:
		return nil, fmt.Errorf("分享内有 %d 个候选匹配（无法唯一确定，拒绝猜）", len(byName))
	}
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
