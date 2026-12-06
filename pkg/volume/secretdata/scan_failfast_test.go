// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// scan_failfast_test.go 钉住「系统性列举失败提前中止」（2026-12-06）：
// 远端整体故障时，每个容器都跑满 6 次重试（≤85s）× 292 容器 ÷ 8 并发 ⇒ 启动可拖到 20–40 分钟，
// 最后仍 fail-closed。提前中止**不改变结果**（仍拒绝挂载），只把时间收敛到分钟级。

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// failingListDirFS 让每个容器列举都失败（模拟远端整体故障），并统计尝试次数。
type failingListDirFS struct {
	syncpkg.FS
	calls atomic.Int64
}

func (f *failingListDirFS) ListDir(context.Context, string) ([]syncpkg.Entry, error) {
	f.calls.Add(1)
	return nil, errors.New("boom: 远端系统性故障")
}

// countingNameLister 让「轻量列举」也失败（覆盖 listInnerEntries 的首选路径）。
func (f *failingListDirFS) ListDirNames(context.Context, string) ([]syncpkg.Entry, error) {
	f.calls.Add(1)
	return nil, errors.New("boom: 远端系统性故障")
}

// TestScanAll_FailFastOnSystemicFailures 全部容器列举失败 ⇒ 在阈值后立即中止（不再逐个磨）。
func TestScanAll_FailFastOnSystemicFailures(t *testing.T) {
	t.Parallel()
	inner := &failingListDirFS{}
	s := &SecretdataFS{
		inner: inner, secret: []byte("scan-failfast-secret-01"), algoVer: 0,
		index: map[string]*metaEntry{}, dirs: map[string]struct{}{}, dirSegs: map[string]string{},
		dirIDs: map[string]string{}, dirParents: map[string]string{}, dirMTime: map[string]int64{},
		keyCache: newDeriveCache(64), loadGate: make(chan struct{}, 4),
		dedupPool: map[string]*dedupBlob{}, metaCache: newMetaEntryCache(1 << 20),
		// 用例把重试压到 2 次 / 1ms（生产 6 次、封顶 20s）：判据是「是否提前中止」，
		// 不是重试阶梯本身（后者由 TestListInnerRetryDelay 单独锁定）。
		opts: Options{Algorithm: testAlgo, listRetryAttempts: 2, listRetryBase: time.Millisecond},
	}
	// 用已注册算法版本（maxParallelLoads 需要）；失败则保持 0（用例不依赖派生）。
	if alg, err := shardseal.ResolveAlgorithm(shardseal.AlgorithmNameConvergent); err == nil {
		s.algoVer = alg
	}
	// 40 个容器：若逐个磨（每容器 2 次尝试）会远超「熔断后应尝试的数量」。
	containers := make([]string, 40)
	for i := range containers {
		containers[i] = "c" + string(rune('a'+i%26)) + string(rune('0'+i/26))
	}
	_, err := scanAllContainerDirMetas(context.Background(), s, containers)
	if err == nil {
		t.Fatal("系统性失败必须报错（拒绝挂载不完整视图）")
	}
	if !strings.Contains(err.Error(), "系统性故障") {
		t.Fatalf("错误应说明是系统性故障并提前中止：%v", err)
	}
	// 关键判据：熔断后**不应**把 40 个容器全部磨一遍。
	// 上界 = (阈值 + 并发窗口) × 每容器尝试次数（并发窗口取 maxContainerScanParallel）。
	limit := int64((scanFailFastThreshold + maxContainerScanParallel) * 2)
	if calls := inner.calls.Load(); calls > limit {
		t.Fatalf("应提前中止，实际列举调用 %d 次（预期 ≤ %d）", calls, limit)
	}
}
