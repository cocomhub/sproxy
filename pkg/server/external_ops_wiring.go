// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"context"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/server/externalops"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// externalOps 返回外部卷对象操作服务（唯一构造点；5 个窄能力）。
func (h *Handlers) externalOps() externalops.Service {
	return externalops.New(externalops.Deps{
		VolSet:           func() *registry.Set { return h.volSet },
		Logger:           h.logger,
		ExternalFS:       h.externalFSFor,
		ExternalFSFor:    externalops.ExternalFSFor,
		InvalidateObject: h.cacheInvalidateObject,
		InvalidatePath:   h.cacheInvalidatePath,
	})
}

// externalVolumeOps 是装配根的**薄转发类型**：保持既有 `externalVolumeOps{h: h}`
// 调用点（`files.WithExternalOps`、卷删除/移动链路）零改动。
//
// 注意：它只转发**方法**，不带状态 ⇒ 零值 `externalVolumeOps{}` 调用会 nil-safe 返回。
type externalVolumeOps struct{ h *Handlers }

func (o externalVolumeOps) svc() externalops.Service {
	// nil 安全（判据 39）：零值转发类型可能被纯函数式调用。
	if o.h == nil {
		return externalops.New(externalops.Deps{})
	}
	return o.h.externalOps()
}

func (o externalVolumeOps) ExternalDelete(ctx context.Context, owner, volName, remotePath, expectedChecksum string) (bool, error) {
	return o.svc().ExternalDelete(ctx, owner, volName, remotePath, expectedChecksum)
}

func (o externalVolumeOps) ExternalProbe(ctx context.Context, owner, volName, remotePath string) (bool, error) {
	return o.svc().ExternalProbe(ctx, owner, volName, remotePath)
}

func (o externalVolumeOps) ExternalStat(ctx context.Context, owner, volName, remotePath string) (int64, string, error) {
	return o.svc().ExternalStat(ctx, owner, volName, remotePath)
}

func (o externalVolumeOps) ExternalCopy(ctx context.Context, owner, volName, fromRemote, fromRel, toRemote, toRel string, force bool) (files.ExternalCopyResult, error) {
	return o.svc().ExternalCopy(ctx, owner, volName, fromRemote, fromRel, toRemote, toRel, force)
}

func (o externalVolumeOps) ExternalMkdir(ctx context.Context, owner, volName, dir string) (bool, error) {
	return o.svc().ExternalMkdir(ctx, owner, volName, dir)
}

func (o externalVolumeOps) ExternalRemoveDir(ctx context.Context, owner, volName, dir string, force bool) (bool, error) {
	return o.svc().ExternalRemoveDir(ctx, owner, volName, dir, force)
}

func (o externalVolumeOps) ExternalRename(ctx context.Context, owner, volName, fromRemote, toRemote, expectedChecksum string) (bool, error) {
	return o.svc().ExternalRename(ctx, owner, volName, fromRemote, toRemote, expectedChecksum)
}

// ExternalRenameForce 转发可选 force 覆盖语义（调用方按接口断言；漏转发会静默退回 409）。
func (o externalVolumeOps) ExternalRenameForce(ctx context.Context, owner, volName, fromRemote, toRemote, expectedChecksum string, force bool) (bool, error) {
	return o.svc().ExternalRenameForce(ctx, owner, volName, fromRemote, toRemote, expectedChecksum, force)
}

func (o externalVolumeOps) ExternalRenameDir(ctx context.Context, owner, volName, fromRemote, toRemote string) (bool, error) {
	return o.svc().ExternalRenameDir(ctx, owner, volName, fromRemote, toRemote)
}

func (o externalVolumeOps) ExternalMeta(ctx context.Context, owner, volName, remotePath string) (map[string]any, bool, error) {
	return o.svc().ExternalMeta(ctx, owner, volName, remotePath)
}

func (o externalVolumeOps) ExternalMetaInfo(ctx context.Context, owner, volName, remotePath string) (map[string]any, string, string, bool, error) {
	return o.svc().ExternalMetaInfo(ctx, owner, volName, remotePath)
}

func (o externalVolumeOps) ExternalMetaUpdate(ctx context.Context, owner, volName, remotePath string, extra map[string]any) (bool, error) {
	return o.svc().ExternalMetaUpdate(ctx, owner, volName, remotePath, extra)
}

// externalVolumeKey 是键空间换算的装配层薄转发（多处调用）。
func externalVolumeKey(v volume.Volume, owner, remotePath string) (string, bool) {
	return externalops.VolumeKey(v, owner, remotePath)
}

// crossCheckExternalChecksum / checksumAndSize 的装配层薄转发（既有测试与调用点不变）。
func crossCheckExternalChecksum(ctx context.Context, fsys syncpkg.FS, key, expectedChecksum string) error {
	return externalops.CrossCheckChecksum(ctx, fsys, key, expectedChecksum)
}

// copyThenDeleteExternal 的装配层薄转发（既有测试与调用点不变）。
func copyThenDeleteExternal(ctx context.Context, fsys syncpkg.FS, srcKey, dstKey string) error {
	return externalops.CopyThenDelete(ctx, fsys, srcKey, dstKey)
}

// --- 块内 helper 的装配层薄转发（既有测试与调用点不变）---

// maxExternalTreeDepth 是外部卷目录树递归删除深度上限（唯一实现在 externalops）。
const maxExternalTreeDepth = externalops.MaxExternalTreeDepth

func (h *Handlers) deleteExternalTree(ctx context.Context, fsys syncpkg.FS, key string, depth int) error {
	return h.externalOps().DeleteExternalTree(ctx, fsys, key, depth)
}

func (h *Handlers) externalCopyKeys(owner, volName, fromRemote, toRemote string) (string, string, syncpkg.FS, bool) {
	return h.externalOps().ExternalCopyKeys(owner, volName, fromRemote, toRemote)
}

func (h *Handlers) prepareExternalCopyDest(ctx context.Context, fsys syncpkg.FS, dstKey string, force bool) error {
	return h.externalOps().PrepareExternalCopyDest(ctx, fsys, dstKey, force)
}

func (h *Handlers) copyWithinVolumeFS(ctx context.Context, volName, fromRemote, toRemote string, fsys syncpkg.FS, srcKey, dstKey string) error {
	return h.externalOps().CopyWithinVolumeFS(ctx, volName, fromRemote, toRemote, fsys, srcKey, dstKey)
}
