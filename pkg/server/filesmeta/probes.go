// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

import (
	"context"
	"io"
	"os"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// 本文件的 *ForTest 探针给**装配根**的存量测试用（判据 27 的受控例外）：
// 这些测试断言的是本包内部实现（覆盖写差分/原子写/临时文件清理/尺寸探测），
// 迁移整份测试到本包需要重建 quota/tenant 夹具，收益不抵风险；探针保持只读/单次调用。

// ComputeMetaForTest 暴露 computeMeta（测试用）。
func (p Service) ComputeMetaForTest(ctx context.Context, root *storage.Root, rel string) (*meta.FileMeta, error) {
	return p.computeMeta(ctx, root, rel)
}

// WriteMetaBlobForTest 暴露 writeMetaBlob（测试用）。
func (p Service) WriteMetaBlobForTest(ctx context.Context, owner string, root *storage.Root, mrel string, fm *meta.FileMeta) error {
	return p.writeMetaBlob(ctx, owner, root, mrel, fm)
}

// AtomicWriteMetaForTest 暴露 atomicWriteMeta（测试用）。
func (p Service) AtomicWriteMetaForTest(root *storage.Root, mrel string, data []byte) error {
	return p.atomicWriteMeta(root, mrel, data)
}

// SeekEndSizeForTest 暴露 seekEndSize（测试用）。
func SeekEndSizeForTest(r io.Seeker) (int64, error) { return seekEndSize(r) }

// SweepMetaTmpWithForTest 用「调用方提供的节流状态与 readDir」执行一次清理（测试用：
// 避免触碰包级节流状态，从而可 t.Parallel()）。
func (p Service) SweepMetaTmpWithForTest(last *atomic.Int64, throttle time.Duration,
	readDir func(*storage.Root, string) ([]os.DirEntry, error), root *storage.Root, mrel string) {
	p.sweepMetaTmpWith(metaTmpSweepDeps{last: last, throttle: throttle, readDir: readDir}, root, mrel)
}
