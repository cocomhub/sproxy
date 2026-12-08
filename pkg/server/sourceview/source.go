// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package sourceview 定义**用户可见文件的源定位**（owner 视图内的本地卷根或外部卷 FS）
// 及其统一读取语义。
//
// 为什么独立成包：`Source` 被分享 / 同步 / 归档 / 下载等多个**领域包**消费，但解析
// （`resolveOwnerSource`）依赖装配态（卷集 / 租户缓存）⇒ 解析留装配根，**类型与读取
// 语义**下放在这里（判据：跨域共享类型先抽离）。领域包因此不必 import 装配根（R6）。
package sourceview

import (
	"context"
	"fmt"
	"io"

	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// Source 是 owner 视图内某文件的源定位（本地卷根或外部卷 FS 二选一）。
type Source struct {
	Volume string // 卷名（"" = 无卷语义的旧装配路径）
	// TenantID 是创建者 owner（归一化后的合法段名）；分享/审计沿用该字段做归属与 ACL 复核。
	TenantID string
	// Rel 是**域内路径**（`user/<path>`），分享记录/事件/审计沿用；本地卷直接用于 Root.Open。
	Rel string
	// Local 非 nil ⇒ 本地卷租户根（读经 OpenUserVisibleRead：透明解密 + 封印判定）。
	Local *storage.Root
	// FS 非 nil ⇒ 外部卷 FS（键 Key；`secretdata` 等加密卷在此层透明解密）。
	FS  syncpkg.FS
	Key string
	// Size 是**用户可见**字节数（加密卷为明文长度；本地卷来自 Stat）。
	Size int64
}

// OpenRead 打开源文件（用户可见语义：加密卷返回明文）。
func (s *Source) OpenRead(ctx context.Context) (io.ReadCloser, error) {
	if s == nil {
		return nil, fmt.Errorf("sourceview: nil source")
	}
	if s.Local != nil {
		return rootfs.OpenUserVisibleRead(s.Local, s.Rel)
	}
	if s.FS == nil {
		return nil, fmt.Errorf("sourceview: 源定位缺少 FS（卷 %q）", s.Volume)
	}
	return s.FS.OpenRead(ctx, s.Key)
}
