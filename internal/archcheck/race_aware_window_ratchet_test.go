// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// race_aware_window_ratchet_test.go 是「**等待窗口必须 race 感知**」的棘轮门禁（R63）。
//
// 动机（2026-11-30，本仓实测 3 次）：固定等待窗口 + `-race` + 全包并行 = **把"慢"报成"故障"**：
//
//	F 条 pkg/cloud   ：4.1s 的用例在全包 -race 下 28–39s ⇒ "timeout waiting for async download"
//	I 条 pkg/volume/cache：读延迟峰值 30ms → 270ms ⇒ "淘汰期间单次读路径峰值超 270ms"
//	G 条 secretdata  ：同类窗口在 CI 上偶发"夹具未命中"
//
// 正解不是"把常量调大"（那会让非 race job 一起变宽松、失去对真泄漏/真超时的检出），
// 而是**按构建条件放大**：`testutil.ScaleTimeout(d)`（`//go:build race` 决定的 `RaceEnabled`
// 为真时 ×4，否则原样返回）。
//
// 判据（棘轮，只减不增）：全仓 `*_test.go` 里「**硬编码**等待窗口」的出现次数不得超过预算。
// 什么样算硬编码：
//   - `testutil.WaitFor(t, 30*time.Second, ...)` / `WaitForBool(5*time.Second, ...)` 的第一个时长实参；
//   - `<-time.After(2 * time.Second)` 形式的超时分支（**不**含 `time.Sleep`，那由 R14 管）。
//
// 不算硬编码（正确形态）：
//   - `testutil.ScaleTimeout(30*time.Second)`；
//   - 常量引用（`waitTimeout`、`pollInterval` 等）—— 集中定义便于统一调整；
//   - 带 `// sproxy:race-window: <理由>` 行尾标注的（确实不该放大：如短轮询间隔、
//     与业务时间语义绑定的断言）。
//
// 为什么用棘轮而不是一次性全改：436 处、181 个文件，其中约 2/3 是**短轮询间隔**
// （`time.After(100 * time.Millisecond)`）——那些**不该**放大（放大只会拖慢测试）。
// 一次性盲扫会把测试变慢数倍。故冻结现状，**新增**必须走 ScaleTimeout 或写明理由。

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// raceWindowTotalBudget 是全仓硬编码等待窗口的上限（冻结值，只减不增）。
// 2026-11-30 初始基线：439（实测快照：`WaitFor` 时长实参 + `<-time.After` 超时分支）。
// 2026-12-01 −5：`pkg/cloud/integrity_test.go` 5 处裸 10s 窗口改走 `ScaleTimeout`（棘轮收紧）。
// 加一条之前先问：能不能用 ScaleTimeout 或集中常量。
const raceWindowTotalBudget = 434

// raceWindowMinScanned 是扫描面下限（防目录被搬走/正则失效后空转）。
//
// 两个维度都要：**字节数**（防正则失效后 0 命中假绿）与**文件数**（防扫描目录被改窄 ——
// 实测只加一个 skip 前缀就能把 1760 个文件砍到 101 个而字节数仍过线）。
const (
	raceWindowMinBytes = 1_500_000
	raceWindowMinFiles = 1500
)

// raceWindowHardWaitRE 匹配硬编码等待窗口（WaitFor/WaitForBool 的时长实参与 <-time.After）。
var raceWindowHardWaitRE = regexp.MustCompile(
	`(?:WaitFor(?:Bool)?\(\s*(?:t,\s*)?\d+\s*\*\s*time\.(?:Second|Millisecond|Minute))` +
		`|(?:time\.After\(\s*\d+\s*\*\s*time\.(?:Second|Millisecond|Minute))`)

// raceWindowExemptRE 是行尾豁免标注（`// sproxy:race-window: <理由>`）。
var raceWindowExemptRE = regexp.MustCompile(`sproxy:race-window:\s*\S`)

// skipRaceWindowDirs 是扫描时跳过的目录（相对 module root）。
var skipRaceWindowDirs = []string{"build/", "node_modules/", ".git/", ".worktrees/", "vendor/", "testdata/"}

// TestR63_WaitWindowsAreRaceAware 断言硬编码等待窗口不超过预算。
func TestR63_WaitWindowsAreRaceAware(t *testing.T) {
	t.Parallel()
	root := moduleRoot(t)
	total, scannedBytes, files := 0, 0, 0
	var top []string

	walkErr := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		for _, skip := range skipRaceWindowDirs {
			if strings.HasPrefix(rel, skip) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
		}
		if d.IsDir() || !strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		files++
		scannedBytes += len(data)
		for line := range strings.SplitSeq(string(data), "\n") {
			if !raceWindowHardWaitRE.MatchString(line) {
				continue
			}
			if raceWindowExemptRE.MatchString(line) {
				continue // 显式豁免（短轮询间隔等，放大反而拖慢）
			}
			total++
			if len(top) < 12 {
				top = append(top, rel+": "+strings.TrimSpace(line))
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("扫描失败: %v", walkErr)
	}

	// 探针：扫描面被改窄（目录搬走/后缀改名）⇒ 红，而不是静默 0 命中。
	if scannedBytes < raceWindowMinBytes || files < raceWindowMinFiles {
		t.Fatalf("扫描面被改窄或门禁失效：扫到 %d 字节 / %d 个测试文件（下限 %d 字节 / %d 个）",
			scannedBytes, files, raceWindowMinBytes, raceWindowMinFiles)
	}
	if total > raceWindowTotalBudget {
		t.Fatalf("硬编码等待窗口 %d 处 > 预算 %d（只减不增）⇒ 新增的窗口会被 -race/负载误报成故障。\n"+
			"修法：`testutil.ScaleTimeout(<原时长>)`；确实不该放大时行尾写 `// sproxy:race-window: <理由>`。\n"+
			"示例（前 12 条）：\n  %s", total, raceWindowTotalBudget, strings.Join(top, "\n  "))
	}
	t.Logf("R63：硬编码等待窗口 %d / 预算 %d（扫描 %d 个测试文件）", total, raceWindowTotalBudget, files)
}
