// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

// external_upload.go 实现外部卷写入源（2026-10-05 用户裁定：普通上传进外部卷 +
// volume.ResolveUserLocation + FSPath 统一键计算）。把外部卷后端（baidupcs / secretdata 等
// sync.FS）适配为 files.UploadSink 消费者接口——域侧经它写文件（整流，无本地
// inode 原子/去重/版本语义），装配层在此包装。

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/cocomhub/sproxy/pkg/files"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// externalUploadSink 是 files.UploadSink 的外部卷实现（包装 sync.FS）。
//
// key 语义（2026-10-05 统一入口）：域侧 rel（`user/<name>`）剥桶后经
// v.ResolveUserLocation(owner, rel) 解析 + FSPath 拼接最终键——共享卷自动加 `<owner>/`
// 前缀（跨 owner 隔离），独享卷无前缀直接路径存取。使用方不关心卷内键算法；
// 权限（Authorize）+ 路径安全（逃逸/注入）由 ResolveUserLocation 一并保证。
type externalUploadSink struct {
	fs    syncpkg.FS
	v     volume.Volume
	owner string
}

// ownerKey 映射域侧 rel → 外部卷键（ResolveUserLocation 解析 + FSPath 拼接；
// 域侧 rel 形如 user/<name>，剥桶前缀后传 user 桶相对路径。**基于 locator 操作**——
// 键拼接只在 FSPath，调用方不自行改路径）。桶目录自身（"user"）剥桶前缀为空 → 键 = user
// 桶自身（2026-10-06 修复：TrimPrefix("user","user/") 不命中会把 "user" 当桶内路径，产生
// "user/user" 残留空目录）。
//
// 键空间**恒 owner 维度**（`<owner>/user/<rel>`，含嵌套封装卷）——与读/删/列举/转存同一
// 口径（单一路径映射，无卷类型分支）。
func (s *externalUploadSink) ownerKey(rel string) (string, error) {
	stripped := rel
	switch {
	case rel == "user":
		stripped = ""
	case strings.HasPrefix(rel, "user/"):
		stripped = strings.TrimPrefix(rel, "user/")
	}
	loc, err := s.v.ResolveUserLocation(s.owner, stripped)
	if err != nil {
		return "", err
	}
	return loc.FSPath(), nil
}

// MakeDir 实现 files.UploadSink：创建目录（含中间目录；后端幂等语义）。
// MetaFS 实现 `files.UploadSinkFS`：暴露卷的 `sync.FS`，供
//
//	① 侧车 meta 经 metastore 做 tmp→rename 原子写（否则 meta 恒跳过）；
//	② 写后校验经 `sync.VerifyAfterWrite` 走卷级 `BatchVerifier`（baidupcs md5/block_list）。
//
// **此前缺失的后果（2026-12-03 定位）**：`AssertUploadSinkFS` 恒 false ⇒
//   - `writeExternalMetaSidecar` 恒 Warn+跳过 ⇒ 外部卷 sidecar meta 从未写；
//   - `uploadSinkFS(route.Sink)` 恒 nil ⇒ 写后校验在外部卷上**完全不执行**（空转）。
//
// 暴露的 FS 是**卷视图**（含 capacity/cache/trusted 装饰链），因此校验与 meta 写入都走
// 与读写同一装饰链（R27 口径一致）。
func (s *externalUploadSink) MetaFS() syncpkg.FS { return s.fs }

// VerifyKey 实现 `files.UploadSinkVerifier`：写后校验必须用**与 WriteFile 同源**的卷内键。
//
// 真机实测（2026-12-03）：只传域侧 rel（`user/a/b.bin`）而下层 FS 期望卷内键
// （`<owner>/user/a/b.bin`）⇒ Stat 不可见 ⇒ 被判 mismatch ⇒ **删目标 + 上传 500**。
func (s *externalUploadSink) VerifyKey(rel string) (string, bool) {
	k, err := s.ownerKey(rel)
	if err != nil || k == "" {
		return "", false
	}
	return k, true
}

func (s *externalUploadSink) MakeDir(ctx context.Context, path string) error {
	key, err := s.ownerKey(path)
	if err != nil {
		return err
	}
	return s.fs.MakeDir(ctx, key)
}

// WriteFile 实现 files.UploadSink：整流写入（外部卷无原子写）。
func (s *externalUploadSink) WriteFile(ctx context.Context, path string, r io.Reader, size, mtime int64) error {
	key, err := s.ownerKey(path)
	if err != nil {
		return err
	}
	return s.fs.WriteFile(ctx, syncpkg.LogicalKey{}, key, r, size, mtime)
}

// WriteFromStagedPath 实现 `sync.StagedPathReuse`：把调用方已落盘的本地文件直接交给卷
// 写面（零额外拷贝），键映射与 WriteFile 同一份 `ownerKey`（单一实现，不另写键算法）。
//
// 为什么走能力接口而不是把路径塞进 ctx（C1 修复）：ctx 会被内层写面原样继承——trusted
// 写 `.meta` sidecar、secretdata 上传密文块都用同一 ctx ⇒ 会误把明文 staging 文件当作
// 各自内容（sidecar 变整份明文、密文上传传明文）。能力接口让每个处理层按自己的语义消费
// 同一路径（trusted 据它算分块哈希、secretdata 据它加密）。
//
// 底层 FS 未实现该能力 ⇒ 返回 ErrUnsupported（调用方回退流式 WriteFile）。
func (s *externalUploadSink) WriteFromStagedPath(ctx context.Context, path, stagedPath string, size, mtime int64) error {
	sp, ok := s.fs.(syncpkg.StagedPathReuse)
	if !ok {
		return fmt.Errorf("外部卷未实现 WriteFromStagedPath: %w", syncpkg.ErrUnsupported)
	}
	key, err := s.ownerKey(path)
	if err != nil {
		return err
	}
	return sp.WriteFromStagedPath(ctx, key, stagedPath, size, mtime)
}

// RegisterMeta 实现 syncpkg.MetaRegistrar：presign 直传登记时把内容大小/整文件 sha256
// 交给卷写面生成 sidecar（不重读直传内容）。
func (s *externalUploadSink) RegisterMeta(ctx context.Context, path string, size int64, sha256 string, mtime int64, extra map[string]any) error {
	key, err := s.ownerKey(path)
	if err != nil {
		return err
	}
	r, ok := s.fs.(syncpkg.MetaRegistrar)
	if !ok {
		return fmt.Errorf("外部卷未实现 RegisterMeta: %w", syncpkg.ErrUnsupported)
	}
	return r.RegisterMeta(ctx, key, size, sha256, mtime, extra)
}

// Stat 实现 files.UploadSink：返回路径大小（覆盖写差分用；不存在 → (0,false,nil)）。
func (s *externalUploadSink) Stat(ctx context.Context, path string) (int64, bool, error) {
	key, err := s.ownerKey(path)
	if err != nil {
		return 0, false, err
	}
	e, serr := s.fs.Stat(ctx, key)
	if serr != nil || e == nil {
		if serr != nil {
			return 0, false, serr
		}
		return 0, false, nil
	}
	if e.IsDir {
		return 0, true, nil
	}
	return e.Size, true, nil
}

// Remove 实现 files.UploadSink：删除路径（checksum 校验失败清理用）。
func (s *externalUploadSink) Remove(ctx context.Context, path string) error {
	key, err := s.ownerKey(path)
	if err != nil {
		return err
	}
	return s.fs.Delete(ctx, key)
}

// 编译期断言：externalUploadSink 实现 files.UploadSink（+ 可选 staging 路径复用能力）。
var _ files.UploadSink = (*externalUploadSink)(nil)
var _ syncpkg.MetaRegistrar = (*externalUploadSink)(nil)
var _ syncpkg.StagedPathReuse = (*externalUploadSink)(nil)
