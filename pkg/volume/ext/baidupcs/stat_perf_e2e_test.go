// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
//go:build e2e

// stat_perf_e2e_test.go —— `Stat` 的成本探针（2026-12-02）。
//
// 目的（用户要求「确保问题真实存在、有数据支持」）：实测「当前 Stat 路径」与
// 「ListWithMD5（ls -l 一次）」在同一目录上的耗时，量化 `metaByExactList`
// 走 `s.list(dir, true)`（per-file meta）的代价。
//
// 运行（WSL）：
//
//	cd pkg/volume/ext/baidupcs && PROBE_ROOT='<网盘根>' PROBE_DIR='<目录>' \
//	  go test -tags=e2e -run TestE2E_StatCostProbe -count=1 -v
package baidupcs

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestE2E_StatCostProbe(t *testing.T) { // sproxy:serial: 真机网络探针（真实百度网盘往返，不可并行）
	root := os.Getenv("PROBE_ROOT")
	dir := os.Getenv("PROBE_DIR")
	file := os.Getenv("PROBE_FILE")
	if root == "" || dir == "" || file == "" {
		t.Skip("需 PROBE_ROOT / PROBE_DIR / PROBE_FILE（运行期注入）")
	}
	bduss := e2eBDUSSFromConfig(t)
	bin, ok := e2eBinaryAvailable()
	if !ok {
		t.Skip("BaiduPCS-Go 不可用")
	}
	st, err := NewStorage(StorageConfig{
		Root: root, BDUSS: bduss, BinaryPath: bin, TempDir: t.TempDir(), Logger: testLogger(),
	})
	if err != nil {
		t.Fatalf("NewStorage: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	// ① 目录里有几个文件（决定 per-file meta 的批次数）
	names, lerr := st.ListNames(ctx, dir)
	t.Logf("父目录条目数: %d (err=%v)", len(names), lerr)

	// ② 当前 Stat（= metaByExactList → s.list(dir, true) → per-file meta）
	t0 := time.Now()
	m1, serr := st.Stat(ctx, file)
	t.Logf("[当前 Stat] %v size=%v err=%v",
		time.Since(t0).Round(time.Millisecond), sizeOfMeta(m1), serr)

	// ③ ListWithMD5（ls -l 一次）
	t1 := time.Now()
	lw, werr := st.ListWithMD5(ctx, dir)
	t.Logf("[ListWithMD5] %v entries=%d err=%v",
		time.Since(t1).Round(time.Millisecond), len(lw), werr)

	// ④ ListNames（裸 ls，无 -l）
	t2 := time.Now()
	_, _ = st.ListNames(ctx, dir)
	t.Logf("[ListNames] %v", time.Since(t2).Round(time.Millisecond))

	// ⑤ metaByExactList（put/verify 路径真实用的那个：s.list(dir, true) ⇒ per-file meta）
	t3 := time.Now()
	m3, ok3 := st.metaByExactList(ctx, file)
	t.Logf("[metaByExactList] %v ok=%v size=%v",
		time.Since(t3).Round(time.Millisecond), ok3, sizeOfMeta(m3))

	// ⑥ 单对象 Meta（adapter 直接调，不经列举）
	t4 := time.Now()
	m4, _ := st.metadata().Meta(ctx, "/x") // 故意不存在，测纯往返
	_ = m4
	t.Logf("[单对象 Meta(不存在)] %v", time.Since(t4).Round(time.Millisecond))
}

func sizeOfMeta(m *ObjectMeta) int64 {
	if m == nil {
		return -1
	}
	return m.Size
}
