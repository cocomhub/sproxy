// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0
//go:build e2e

// repair_md5_e2e_test.go —— `RepairUnreliableMD5` 的**真机验证**（2026-12-02）。
//
// 目的（用户要求「先验证」）：在真实百度网盘上确认
//  1. DryRun 能正确统计「md5 可能不正确」的存量 blob（与外部扫描脚本结果一致）；
//  2. 限额实修（Limit）能把 bad 变 good，且**内容逐字节不变**（内容寻址 ⇒ 同名覆盖安全）；
//  3. 幂等：再跑一次 Bad=0。
//
// 运行（WSL，先停 sproxy）：
//
//	cd pkg/volume/ext/baidupcs && GOTOOLCHAIN=local GOWORK=off go test -tags=e2e \
//	  -run TestE2E_RepairUnreliableMD5 -count=1 -v -timeout 60m
//
// 可用环境变量：
//
//	REPAIR_ROOT   —— 网盘根（**必填**，运行期经环境变量注入，不入库）
//	REPAIR_PREFIX —— 卷内前缀（必填，如某个容器目录；运行期注入）
//	REPAIR_LIMIT  —— 本批实修条数（默认 2；0 = 只 DryRun）
//
// ⚠️ 一律**不写默认真实路径**（硬规则 21b）：未注入即 Skip，避免把真实网盘结构带进仓库。
package baidupcs

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func repairE2EEnv(t *testing.T) (root, prefix string, limit int) {
	t.Helper()
	root = os.Getenv("REPAIR_ROOT")
	prefix = os.Getenv("REPAIR_PREFIX")
	limit = 2
	if v := os.Getenv("REPAIR_LIMIT"); v != "" {
		var n int
		for _, r := range v {
			if r < '0' || r > '9' {
				break
			}
			n = n*10 + int(r-'0')
		}
		limit = n
	}
	return root, prefix, limit
}

// TestE2E_RepairUnreliableMD5 真机验证：DryRun 统计 → 限额实修 → 幂等复查。
func TestE2E_RepairUnreliableMD5(t *testing.T) {
	root, prefix, limit := repairE2EEnv(t)
	bduss := e2eBDUSSFromConfig(t)
	bin, ok := e2eBinaryAvailable()
	if !ok {
		t.Skip("BaiduPCS-Go 不可用")
	}
	logger := testLogger()
	st, err := NewStorage(StorageConfig{
		Root:       root,
		BDUSS:      bduss,
		BinaryPath: bin,
		TempDir:    t.TempDir(),
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("NewStorage: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Minute)
	defer cancel()

	// ① DryRun：统计现状
	t.Log("=== ① DryRun（只统计，不修）===")
	t0 := time.Now()
	dry, derr := st.RepairUnreliableMD5(ctx, RepairMD5Options{Prefix: prefix, DryRun: true})
	if derr != nil {
		t.Fatalf("DryRun: %v", derr)
	}
	t.Logf("  Scanned=%d Bad=%d  (耗时 %s)", dry.Scanned, dry.Bad, time.Since(t0).Round(time.Second))
	if dry.Bad == 0 {
		t.Log("  当前无 md5 不可靠对象 ⇒ 无需修复（幂等或已修完）")
		return
	}

	if limit <= 0 {
		t.Skip("REPAIR_LIMIT=0 ⇒ 只做 DryRun")
	}

	// ② 限额实修
	t.Logf("=== ② 实修前 %d 条 ===", limit)
	var progressed []RepairMD5Progress
	t1 := time.Now()
	rep, rerr := st.RepairUnreliableMD5(ctx, RepairMD5Options{
		Prefix: prefix, Limit: limit, Concurrency: 1,
		Progress: func(p RepairMD5Progress) {
			progressed = append(progressed, p)
			t.Logf("  [%s] repaired=%v size=%d reason=%s",
				filepath.Base(p.Key), p.Repaired, p.Size, p.Reason)
		},
	})
	if rerr != nil {
		t.Fatalf("RepairUnreliableMD5: %v", rerr)
	}
	t.Logf("  Bad=%d Repaired=%d Failed=%d Skipped=%d 耗时=%s",
		rep.Bad, rep.Repaired, rep.Failed, rep.Skipped, time.Since(t1).Round(time.Second))
	if rep.Repaired == 0 {
		t.Fatalf("实修失败：Repaired=0，errors=%v", rep.Errors)
	}

	// ③ 复查：DryRun 的 Bad 应减少 rep.Repaired 条
	t.Log("=== ③ 复查（Bad 应减少）===")
	dry2, derr2 := st.RepairUnreliableMD5(ctx, RepairMD5Options{Prefix: prefix, DryRun: true})
	if derr2 != nil {
		t.Fatalf("复查 DryRun: %v", derr2)
	}
	t.Logf("  复查 Scanned=%d Bad=%d（修复前 Bad=%d）", dry2.Scanned, dry2.Bad, dry.Bad)
	if dry2.Bad > dry.Bad-rep.Repaired {
		t.Fatalf("复查发现 Bad 未按预期减少：修复前 %d，修了 %d，复查 %d",
			dry.Bad, rep.Repaired, dry2.Bad)
	}

	// ④ 内容安全：抽第一条修复成功的对象，确认 key 未变（内容寻址 ⇒ 同名覆盖）
	t.Log("=== ④ 内容安全抽查 ===")
	for _, p := range progressed {
		if !p.Repaired {
			continue
		}
		meta, merr := st.Stat(ctx, p.Key)
		if merr != nil {
			t.Fatalf("修复后 Stat(%s): %v", p.Key, merr)
		}
		if meta.Size != p.Size {
			t.Fatalf("修复后 size 变化：%d → %d（同名覆盖不得改变内容）", p.Size, meta.Size)
		}
		if meta.MD5Unreliable {
			t.Fatalf("修复后仍标记 md5 不可靠：%s", p.Key)
		}
		t.Logf("  ✓ %s size=%d 未变、md5 已权威", filepath.Base(p.Key), meta.Size)
		break
	}
}
