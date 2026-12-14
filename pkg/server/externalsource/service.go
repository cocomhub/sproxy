// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package externalsource 解析**外部卷下载路径**（服务端读取源 / 302 直链 / 私密态判定）。
//
// 下放依据（P3）：`external_source.go`（351 行）对外部只有 4 项依赖
// （`VolSet` / `TrustedWrap` / `VerifySkipped` / `Logger`）；
// `externalCandidates` / `externalStateFor` / `resolveCandidateVolume` / `resolveHitVolume` /
// `warnDirectLinkSuppressed` 都是**本域自有**逻辑。
//
// 前置条件（2026-12-05 #1809 已完成）：它返回的 `files.DownloadPath` 此前是装配层
// **未导出副本** ⇒ 搬它会连带搬下载域（当时因此回滚）；现已收敛到 Global 层导出类型。
//
// `directLinkWarned` 是**本域自有**的告警去重表（sync.Map，键 = 卷名）—— 领域数据领域自持。
package externalsource

import (
	"log/slog"
	"sync"

	"github.com/cocomhub/sproxy/internal/slogutil"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
	"github.com/cocomhub/sproxy/pkg/volume/trusted"
)

// Deps 是外部卷下载解析所需的全部外部能力。
type Deps struct {
	// VolSet 返回卷集合（nil = 未装配 ⇒ 无候选卷）。
	VolSet func() *registry.Set
	// TrustedWrap 返回可信卷包装选项（装配层 trustedWrapOpts）。
	TrustedWrap func() trusted.Options
	// VerifySkipped 报告是否跳过读侧校验（trusted_volume.skip_verify；缺省 false = 校验开启）。
	VerifySkipped func() bool
	// ExternalVolumeKey 把 (卷, owner, 远端路径) 解析为卷内键（装配层 externalVolumeKey）。
	ExternalVolumeKey func(v volume.Volume, owner, remotePath string) (string, bool)
	// URLResolver 返回通用 URL 解析注册表（nil = 未装配 ⇒ /api/resolve 503）。
	URLResolver func() URLResolver
	// IsPrivateVolume 判定卷是否强制服务端读取（装配层 volumePrivate）。
	IsPrivateVolume func(v volume.Volume) bool
	// Logger 是业务日志器（nil → slog.Default）。
	Logger *slog.Logger
}

// Service 是外部卷下载解析器。
//
// directLinkWarned 记录**已告警**「direct_link 被完整性承诺抑制」的卷名（每卷一次），
// 避免每次下载都刷日志。属本域自有状态。
type Service struct {
	d                Deps
	directLinkWarned sync.Map
}

// New 构造解析器。
func New(d Deps) *Service { return &Service{d: d} }

// 以下为 nil 安全访问器（函数类型 Deps 的通病：未注入时字段本身为 nil）。
func (s *Service) volSet() *registry.Set {
	if s.d.VolSet == nil {
		return nil
	}
	return s.d.VolSet()
}

func (s *Service) trustedWrap() trusted.Options {
	if s.d.TrustedWrap == nil {
		return trusted.Options{}
	}
	return s.d.TrustedWrap()
}

func (s *Service) verifySkipped() bool {
	if s.d.VerifySkipped == nil {
		return false
	}
	return s.d.VerifySkipped()
}

func (s *Service) logger() *slog.Logger {
	return slogutil.Default(s.d.Logger)
}

func (s *Service) externalVolumeKey(v volume.Volume, owner, remotePath string) (string, bool) {
	if s.d.ExternalVolumeKey == nil {
		return "", false
	}
	return s.d.ExternalVolumeKey(v, owner, remotePath)
}

func (s *Service) isPrivateVolume(v volume.Volume) bool {
	if s.d.IsPrivateVolume == nil {
		return false
	}
	return s.d.IsPrivateVolume(v)
}
