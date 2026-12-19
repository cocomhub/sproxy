// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

import (
	"context"
	"fmt"
	"path"
	"strings"

	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// writeEmptyFileEntry 零字节文件写入口（仅 meta 落盘，无数据分块）。
func (s *SecretdataFS) writeEmptyFileEntry(ctx context.Context, rel string, mtime, expected int64, ifAbsent bool) error {
	sv, newVer, unlock, cerr := s.beginWrite(expected)
	if cerr != nil {
		return cerr
	}
	defer unlock()
	parent := parentDirOf(rel)
	container, created, err := s.ensureContainer(ctx, parent, mtime)
	if err != nil {
		return err
	}
	upToken := s.beginUpload(rel, container, 0)
	defer s.endUpload(upToken)
	wc := writeCtx{
		rel: rel, size: 0, container: container, created: created,
		mtime: mtime, sv: sv, newVer: newVer, expected: expected, ifAbsent: ifAbsent,
		upToken: upToken,
	}
	return s.writeEmptyFile(ctx, wc)
}

// writeEmptyFile 构造空文件 Meta（Original.Size=0、无分块），加密上传 meta blob 后提交。
// 复用常规写路径的 CAS/容器/回滚/暂存延迟上传与提交机制；无数据分块上传。
func (s *SecretdataFS) writeEmptyFile(ctx context.Context, wc writeCtx) (retErr error) {
	syncpkg.ReportUploadProgress(ctx, syncpkg.StageEncrypt, 0, wc.size)
	encSpan := audit.BeginSpan(ctx, "encrypt")
	defer func() {
		if retErr != nil {
			encSpan.Fail(retErr)
			return
		}
		encSpan.End("bytes", int64(0), "encrypted", true, "cipher_bytes", int64(0),
			"algorithm", s.auditAlgoName())
	}()
	policy, perr := s.blockletPolicyFor(wc.rel, 0)
	if perr != nil {
		s.rollbackWrite(ctx, nil, wc.created)
		return fmt.Errorf("secretdata: blocklet 模式选型失败: %w", perr)
	}
	meta, err := shardseal.NewEmptyMeta(s.secret, sanitizeName(wc.rel), policy, s.algoVer)
	if err != nil {
		s.rollbackWrite(ctx, nil, wc.created)
		return fmt.Errorf("secretdata: 构造空文件 meta 失败: %w", err)
	}
	meta.Original.MTime = mtimeString(wc.mtime)
	s.applyOriginalCTime(strings.TrimPrefix(wc.rel, "/"), meta)
	meta.BaseVersion = wc.newVer
	applyUploadMetaExtra(ctx, meta)
	metaName, metaBlob, merr := s.encryptMetaBlob(meta)
	if merr != nil {
		s.rollbackWrite(ctx, nil, wc.created)
		return merr
	}
	uploaded := []string{path.Join(wc.container, metaName)}
	if werr := s.uploadBlobStagedDeferred(ctx, wc.rel, wc.container, metaName, metaBlob, s.blobMTime(wc.mtime)); werr != nil {
		s.rollbackWrite(ctx, uploaded, wc.created)
		return fmt.Errorf("secretdata: 上传 meta 失败: %w", werr)
	}
	return s.commitEntry(ctx, wc, &metaEntry{
		size: 0, mtime: wc.mtime, dirSeg: wc.container, metaName: metaName, meta: meta,
		phys: physBytesOf(meta, int64(len(metaBlob)), false),
	}, uploaded)
}
