// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// testfixture_budget_internal_test.go：**测试夹具代价预算**（2026-12-07，见
// docs/testing/ci-hotspot-analysis.md §18/§19）。
//
// 动机（一次真实的 5× CI 回归）：两个夹具用
//
//	Block: shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128}   // ← 这是**分块**大小
//	payload := bytes.Repeat(..., 40<<10)                              // ~680 KiB
//
// ⇒ **约 7000 个分块**（每块一个独立 blob 文件：confine + 写 + rename），单例 46–50s；
// 而这两个文件断言的是「分块级修复/可见性」语义，只需要「多于 1 个分块」，**不需要 7000 个**。
// 于是 `Test Heavy (windows, race)` 的 `go test` 涨到 1140s、把整体 wall 拖到 1265s。
//
// 这类错误（参数相乘后数量级失控）**静态门禁看不见**（`Options` 里两项都合法），
// 但**构造函数能算** ⇒ 把「隐形的 200 秒」变成「夹具构造时立即报错」，并给出改法提示。
//
// 用法：需要多分块但不在乎规模的夹具，构造前调用 `checkTestChunkBudget`；
// 确实需要海量分块的用例（如 §18 提到的跨容器/GC 场景）显式再乘一个放宽系数。

import (
	"fmt"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
)

// testChunkBudget 是单个夹具允许产生的**分块（blob 文件）数**上限。
//
// 取值依据：一个分块的落地成本 ≈ 1 次 confine（EvalSymlinks）+ 1 次写 + 1 次 rename，
// 在 CI 的 `-race` 下约 1–3ms ⇒ 512 块 ≈ 0.5–1.5s，属可接受量级；
// 超过它通常说明「分块大小」被当成了 blocklet 大小来填（本末倒置）。
const testChunkBudget = 512

// checkTestChunkBudget 按「payload 字节数 / 平均分块大小」估算分块数，超预算返回错误。
//
// 空策略（Min/Max 都为 0）按生产默认（1 MiB 起）估算，不会误报。
func checkTestChunkBudget(payloadBytes int64, bp shardseal.BlockPolicy) error {
	if payloadBytes <= 0 {
		return nil
	}
	mean := (bp.Min + bp.Max) / 2
	if mean <= 0 {
		mean = 1 << 20 // 未指定 ⇒ 生产默认量级（DefaultBlockPolicy 的 Min）
	}
	chunks := payloadBytes/mean + 1
	if chunks <= testChunkBudget {
		return nil
	}
	return fmt.Errorf("测试夹具会产生约 %d 个分块（payload %d B / 平均分块 %d B），超过预算 %d：\n"+
		"  每个分块都是一个独立 blob 文件（confine + 写 + rename），CI 上单块 1–3ms ⇒ 会白烧数十秒到数分钟。\n"+
		"  若断言只需要「多分块」，把 Block.Min/Max 调到 4–8 KiB（约 %d 块）；\n"+
		"  若确实需要海量分块，请显式放宽（并说明理由），不要默默依赖默认值。",
		chunks, payloadBytes, mean, testChunkBudget, payloadBytes/(6<<10)+1)
}

// TestCheckTestChunkBudget 钉住预算函数自身：**超预算必须报错**、正常夹具必须放行。
//
// 这个用例存在的意义：预算函数一旦被改坏（阈值失效/除零），回归就会静默复活。
func TestCheckTestChunkBudget(t *testing.T) {
	t.Parallel()
	// 回归现场：~680 KiB payload + 64–128 B 分块 ⇒ ~7000 块 ⇒ 必须报错。
	if err := checkTestChunkBudget(680<<10, shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128}); err == nil {
		t.Fatal("680 KiB payload + 64–128 B 分块 应判超预算（这正是 2026-12-07 的 CI 回归现场）")
	}
	// 修复后的形状：4–8 KiB 分块 ⇒ ~170 块 ⇒ 放行。
	if err := checkTestChunkBudget(680<<10, shardseal.BlockPolicy{Mode: "random", Min: 4096, Max: 8192}); err != nil {
		t.Fatalf("4–8 KiB 分块应放行，got %v", err)
	}
	// 未指定分块策略 ⇒ 按生产默认量级估算，不得误报。
	if err := checkTestChunkBudget(680<<10, shardseal.BlockPolicy{}); err != nil {
		t.Fatalf("未指定 Block 策略不应误报，got %v", err)
	}
	// 小 payload + 小分块（常见「多块」夹具）⇒ 放行。
	if err := checkTestChunkBudget(8<<10, shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128}); err != nil {
		t.Fatalf("8 KiB payload + 64–128 B 分块约 128 块，应放行，got %v", err)
	}
	// 零/负 payload ⇒ 放行（调用方未传）。
	if err := checkTestChunkBudget(0, shardseal.BlockPolicy{Min: 1, Max: 1}); err != nil {
		t.Fatalf("payload=0 应放行，got %v", err)
	}
}
