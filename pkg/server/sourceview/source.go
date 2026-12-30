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
	"bytes"
	"context"
	"errors"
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

// OpenRangeRead 打开源文件的指定区间（用户可见语义：加密卷返回明文区间）。
//
// 优先走底层 FS 的可选 RangeReader（避免整文件拉取/解密）；未实现或 ErrUnsupported 时
// 回落 OpenRead + Seek（支持则定位）或丢弃前缀，保证任意源定位都能正确返回区间。
func (s *Source) OpenRangeRead(ctx context.Context, offset, length int64) (io.ReadCloser, error) {
	if s == nil {
		return nil, fmt.Errorf("sourceview: nil source")
	}
	if offset < 0 || length < 0 {
		return nil, fmt.Errorf("sourceview: 非法区间 offset=%d length=%d", offset, length)
	}
	if length == 0 {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	if s.FS != nil {
		rc, handled, err := openRangeViaFS(ctx, s.FS, s.Key, offset, length)
		if handled {
			return rc, err
		}
	}
	return s.openRangeFallback(ctx, offset, length)
}

func openRangeViaFS(ctx context.Context, fs syncpkg.FS, key string, offset, length int64) (io.ReadCloser, bool, error) {
	rr := syncpkg.AssertRangeReader(fs)
	if rr == nil {
		return nil, false, nil
	}
	rc, err := rr.OpenRangeRead(ctx, key, offset, length)
	if err == nil {
		return rc, true, nil
	}
	if errors.Is(err, syncpkg.ErrUnsupported) {
		return nil, false, nil
	}
	return nil, true, err
}

func (s *Source) openRangeFallback(ctx context.Context, offset, length int64) (io.ReadCloser, error) {
	// **越界 fail-closed**（与 `RangeReader` 契约同口径）：可 Seek 的源（本地文件）允许
	// `Seek` 到文件尾之后 ⇒ 不校验就会「读到 0 字节且 err=nil」，调用方当成功；
	// 同方法在无 Seek 的源上却返回 io.EOF —— 同一输入两种结论。`Size > 0` 才校验
	// （Size 未填充的旧调用方零回归）。
	if s.Size > 0 && (offset > s.Size || length > s.Size-offset) {
		return nil, fmt.Errorf("sourceview: 区间越界 offset=%d length=%d size=%d", offset, length, s.Size)
	}
	rc, err := s.OpenRead(ctx)
	if err != nil {
		return nil, err
	}
	if offset > 0 {
		if serr := positionReadCloser(rc, offset); serr != nil {
			_ = rc.Close()
			return nil, serr
		}
	}
	return &limitedReadCloser{Reader: io.LimitReader(rc, length), Closer: rc}, nil
}

func positionReadCloser(rc io.Reader, offset int64) error {
	if seeker, ok := rc.(io.Seeker); ok {
		_, err := seeker.Seek(offset, io.SeekStart)
		return err
	}
	_, err := io.CopyN(io.Discard, rc, offset)
	return err
}

type limitedReadCloser struct {
	io.Reader
	io.Closer
}
