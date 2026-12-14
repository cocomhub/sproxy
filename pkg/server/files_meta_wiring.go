// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/server/filesmeta"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// metaPolicy 返回 meta sidecar 策略实例（唯一构造点；依赖 4 个窄能力）。
func (h *Handlers) metaPolicy() filesmeta.Service {
	return filesmeta.New(filesmeta.Deps{
		Logger: h.logger,
		Config: func() *Config {
			if h.cfgPtr == nil {
				return nil
			}
			return h.cfgPtr.Load()
		},
		VerifySkipped: h.verifySkipped,
		QuotaScopeFor: h.quotaScopeFor,
		// Web 面 meta 读写（PUT/GET /api/files/meta）：Phase 6 归域后由本包 handler 消费。
		Files: func() filesmeta.MetaService { return h.fileService() },
	})
}

// filesMetaSvc 返回带 meta 读写能力的策略实例（Web 面 handler 的构造点；与 metaPolicy 同源）。
func (h *Handlers) filesMetaSvc() filesmeta.Service { return h.metaPolicy() }

// filesMetaPolicy 是装配根的**薄转发类型**：保持既有 `filesMetaPolicy{h: h}` 调用点零改动。
type filesMetaPolicy struct{ h *Handlers }

func (p filesMetaPolicy) svc() filesmeta.Service {
	// nil 安全（判据 16）：dav/S3 等适配器会用**零值** policy 做纯读取（无 Handlers）。
	if p.h == nil {
		return filesmeta.New(filesmeta.Deps{})
	}
	return p.h.metaPolicy()
}

func (p filesMetaPolicy) Enabled() bool { return p.svc().Enabled() }

func (p filesMetaPolicy) VerifyDownload(ctx context.Context, root *storage.Root, rel string, r files.SeekReadCloser) (files.SeekReadCloser, error) {
	return p.svc().VerifyDownload(ctx, root, rel, r)
}

func (p filesMetaPolicy) ReadMetaRaw(ctx context.Context, root *storage.Root, mrel string) ([]byte, error) {
	return p.svc().ReadMetaRaw(ctx, root, mrel)
}

func (p filesMetaPolicy) WriteMeta(ctx context.Context, owner string, root *storage.Root, rel string, extra map[string]any) error {
	return p.svc().WriteMeta(ctx, owner, root, rel, extra)
}

func (p filesMetaPolicy) UpdateMetaExtra(ctx context.Context, owner string, root *storage.Root, rel string, extra map[string]any) error {
	return p.svc().UpdateMetaExtra(ctx, owner, root, rel, extra)
}

func (p filesMetaPolicy) UpdateMetaTags(ctx context.Context, owner string, root *storage.Root, rel string, tags []string) error {
	return p.svc().UpdateMetaTags(ctx, owner, root, rel, tags)
}

func (p filesMetaPolicy) sweepMetaTmp(root *storage.Root, mrel string) {
	p.svc().SweepMetaTmp(root, mrel)
}
