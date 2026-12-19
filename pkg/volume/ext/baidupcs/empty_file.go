// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// empty_file.go 承载百度网盘 **0 字节文件**的真实创建能力（不再是能力缺口）。
//
// 背景（2026-12-19 真机验证 + 上游 issue #237 方案）：
//   - 上游 CLI `BaiduPCS-Go upload` 的 `pcsutil.WalkDir` 跳过大小为 0 的本地文件（CLI 静默
//     不创建空对象），且普通上传链需要至少一个数据分块；这曾被误判成「百度不允许空文件」。
//   - 实际可行链路：v2 precreate（RapidUpload）带 content/slice/block 全部使用**空内容 MD5**
//     （`d41d8cd98f00b204e9800998ecf8427e`）、size=0、data_length=0，拿到 uploadid 后调用
//     create/merge（UploadCreateSuperFile，size=0，block_list=[空内容 MD5]）即可创建**真正的
//     0 字节远端文件**（远端 meta size=0、md5=空内容 MD5、block_list 长度 1）。
//   - 本文件是唯一实现：库 adapter 提供可选 `zeroByteCreator`，Storage 在 0 字节上传时优先
//     走该能力（不依赖 CLI；也不进入「至少 1 分块」的 uploadcore 规划器）。
package baidupcs

import (
	"context"
	"fmt"
)

// emptyContentMD5 是空内容的 MD5（同时用作 content-md5 / slice-md5 / block_list 的空块校验）。
const emptyContentMD5 = "d41d8cd98f00b204e9800998ecf8427e"

// zeroByteCreator 是可选适配器能力：创建真正的零字节远端文件（覆盖/跳过由 overwrite 决定）。
// 生产由 libraryAdapter 实现（binaryAdapter 经 Fallback 透传，见 emptyCreatorOf）。
type zeroByteCreator interface {
	CreateEmpty(ctx context.Context, remotePath string, overwrite bool) error
}

// emptyCreatorOf 返回本 Storage 的零字节创建能力：适配器直接实现优先；binaryAdapter
// （生产默认装配）透传 Fallback 的库能力（与 rapidUploaderOf 同构）。无能力返回 (nil,false)。
func (s *Storage) emptyCreatorOf() (zeroByteCreator, bool) {
	if c, ok := s.adapter.(zeroByteCreator); ok {
		return c, true
	}
	if ba, ok := s.adapter.(*binaryAdapter); ok && ba.cfg.Fallback != nil {
		if c, ok := ba.cfg.Fallback.(zeroByteCreator); ok {
			return c, true
		}
	}
	return nil, false
}

// CreateEmpty 实现 zeroByteCreator：经 v2 precreate + create/merge 创建真正的 0 字节文件。
// 这是 fork 库上传栈之外的独立小路径（CLI WalkDir 跳过空文件；uploadcore 的 Plan 要求
// size>0），只在 0 字节上传时触发，不影响非空文件任何路径。
func (a *libraryAdapter) CreateEmpty(ctx context.Context, remotePath string, overwrite bool) error {
	if err := ctx.Err(); err != nil {
		return mapPCSError(err)
	}
	if a.pcs == nil {
		return fmt.Errorf("baidupcs: library adapter without client")
	}
	policy := bcPolicy(overwrite)
	// 空内容的所有摘要都是空 MD5；time 取 0 与空对象无时间内容语义一致（真机验证通过）。
	a.log.Info("baidupcs 库创建空文件（rapid precreate + create 合并）",
		"remote", remotePath, "policy", policy)
	pcsErr, jd := a.pcs.PCS().RapidUpload(remotePath, policy, "",
		emptyContentMD5, emptyContentMD5, "", "0", 0, 0, 0, 0, []string{emptyContentMD5})
	if pcsErr != nil {
		return mapPCSError(pcsErr)
	}
	if jd.ReturnType == 2 {
		// 秒传命中（空对象已在网盘）：目标路径已关联，无需再合并。
		return nil
	}
	if jd.UploadID == "" {
		return fmt.Errorf("baidupcs: 创建空文件未返回 uploadid（return_type=%d）", jd.ReturnType)
	}
	// 合并：size=0 且 block_list=[空内容 MD5]（与普通分片上传 CreateSuperFile 同一 API）。
	if err := a.pcs.PCS().UploadCreateSuperFile(jd.UploadID, policy, 0, remotePath,
		map[int]string{0: emptyContentMD5}); err != nil {
		return mapPCSError(err)
	}
	return nil
}

var _ zeroByteCreator = (*libraryAdapter)(nil)

// uploadZeroByte 是 Storage.uploadStaged 的 0 字节专用分支：优先使用可选创建能力；
// 无专用能力（如测试替身/自定义 adapter）时交回 adapter 自身处理（保持既有替身零回归）。
func (s *Storage) uploadZeroByte(ctx context.Context, remote string, st *stagedUpload) error {
	if c, ok := s.emptyCreatorOf(); ok {
		if err := c.CreateEmpty(ctx, remote, true); err != nil {
			return mapPCSError(err)
		}
		return nil
	}
	// 无可选能力：非生产替身可能直接支持 0 字节（旧 fake）；交回既有 adapter.Upload。
	// 生产 binary-only（无 BDUSS 库会话）时由 binaryAdapter.Upload 明确 fail-closed。
	if upErr := s.adapter.Upload(ctx, st.tmpPath, remote, true); upErr != nil {
		return mapPCSError(upErr)
	}
	return nil
}
