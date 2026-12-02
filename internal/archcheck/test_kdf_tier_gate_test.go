// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package archcheck

// test_kdf_tier_gate_test.go 是门禁 **R66**：测试里的 `secretdata.Options` 不得使用
// **生产默认 KDF 档**（除非显式登记为「必须测真实 KDF」）。
//
// 动机（2026-12-02 实测，见 docs/testing/ci-hotspot-analysis.md）：
// `pkg/volume/secretdata` 全包 `-race` 实测 **205s**，其中 **115 CPU-秒（wall 的 56%）**
// 花在 **4429 次 scrypt 派生**（每次 25.9ms）。根因不是断言写错，而是**测试替身选错档**：
// 包内早有 `mockkdf`（`testAlgo`，只把派生换成 HKDF ~µs，**AES-GCM 加密仍真实**），
// 但 **65 处**手写 `Options{...}` 没写 `Algorithm:` ⇒ 走生产默认档（N=2^14）。
// 这 65 处里 **55 处**测的是「配额/列举/改名/审计/索引」，与 KDF 强度无关。
// 全量替换实测：wall 228s→93s，但恰好 10 个用例失败 ⇒ 那 10 个必须保留真实档。
//
// 判据（fail-closed，双向护栏）：
//  1. 扫 `pkg/volume/secretdata/*_test.go` 里 `secretdata.Options{...}` 或裸 `Options{...}`
//     字面量（同包测试）；**缺 `Algorithm:` 且所在测试函数未登记** ⇒ 红；
//  2. 登记表 `test_kdf_real_tier.tsv` 每行 `<文件>\t<测试函数>\t<理由>`；
//     登记项必须**仍存在于源码**（防陈旧登记），且其函数体必须真的用了真实档（不带 testAlgo）；
//  3. 扫描面下限（文件数 ≥ 20、命中字面量 ≥ 20）防正则/目录被改窄后空转。
//
// 为什么不直接把默认档降到 low：生产默认档是**安全参数**（用户 2026-10-03 裁定
// standard=N=2^14），不能为测试提速而降低；正确做法是让「不测 KDF 的用例」用 mock。

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const testKDFRealTierFile = "test_kdf_real_tier.tsv"

// testKDFScanDir 是扫描目录（相对 module root）。
const testKDFScanDir = "pkg/volume/secretdata"

// testKDFMinFiles / testKDFMinLits 是扫描面下限（防改窄后空转）。
const (
	testKDFMinFiles = 20
	testKDFMinLits  = 8
)

// testKDFFuncRE 提取测试函数（顶层 `func TestX(t *testing.T) {`）。
var testKDFFuncRE = regexp.MustCompile(`(?m)^func (?:\([^)]*\) )?([A-Za-z0-9_]+)\(`)

// testKDFOptionsRE 匹配 Options 字面量（同包裸 `Options{` 或 `secretdata.Options{`）。
var testKDFOptionsRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.])(?:secretdata\.)?Options\{`)

// kdfRealTierEntry 是一条「必须用真实 KDF」的登记。
type kdfRealTierEntry struct {
	File   string
	Func   string
	Reason string
}

// loadKDFRealTier 读登记表；缺文件即失败（门禁不得因缺清单而空转）。
func loadKDFRealTier(t *testing.T) map[string]kdfRealTierEntry {
	t.Helper()
	path := filepath.Join(moduleRoot(t), "internal", "archcheck", testKDFRealTierFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取 %s: %v", testKDFRealTierFile, err)
	}
	out := map[string]kdfRealTierEntry{}
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) < 3 {
			t.Fatalf("%s 行格式应为 <文件>\\t<测试函数>\\t<理由>: %q", testKDFRealTierFile, line)
		}
		key := cols[0] + "|" + cols[1]
		out[key] = kdfRealTierEntry{File: cols[0], Func: cols[1], Reason: strings.Join(cols[2:], " ")}
	}
	if len(out) == 0 {
		t.Fatalf("%s 为空——若确实无需真实 KDF 用例，请删除本门禁（空清单说明门禁无意义）", testKDFRealTierFile)
	}
	return out
}

// scanKDFTiers 扫描测试文件，返回 (文件数, 缺 Algorithm 且未登记的字面量列表, 源码里出现的已登记函数集合)。
func scanKDFTiers(t *testing.T, allow map[string]kdfRealTierEntry) (files int, violations []string, seenAllowed map[string]bool) {
	t.Helper()
	dir := filepath.Join(moduleRoot(t), testKDFScanDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取 %s: %v", dir, err)
	}
	seenAllowed = map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		files++
		data, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
		if rerr != nil {
			t.Fatalf("读取 %s: %v", e.Name(), rerr)
		}
		src := string(data)

		// 切分各测试函数体（顺序扫描；最后一个函数截止到文件尾）。
		locs := testKDFFuncRE.FindAllStringSubmatchIndex(src, -1)
		for i, loc := range locs {
			name := src[loc[2]:loc[3]]
			bodyStart := loc[1]
			bodyEnd := len(src)
			if i+1 < len(locs) {
				bodyEnd = locs[i+1][0]
			}
			body := src[bodyStart:bodyEnd]
			if !testKDFOptionsRE.MatchString(body) {
				continue
			}
			// 该函数体内每个 Options 字面量都要么带 Algorithm、要么已登记。
			for _, opt := range testKDFOptionsRE.FindAllStringIndex(body, -1) {
				// 取该字面量到下一个 `}` 的片段判断是否含 Algorithm。
				tail := body[opt[1]:]
				close := strings.IndexByte(tail, '}')
				if close < 0 {
					close = len(tail)
				}
				if strings.Contains(tail[:close], "Algorithm:") {
					continue
				}
				key := e.Name() + "|" + name
				if _, ok := allow[key]; ok {
					seenAllowed[key] = true
					continue
				}
				line := 1 + strings.Count(src[:bodyStart+opt[0]], "\n")
				violations = append(violations, e.Name()+":"+strconv.Itoa(line)+" "+name)
			}
		}
	}
	sort.Strings(violations)
	return files, violations, seenAllowed
}

// TestR66_TestKDFTier 钉住「测试不得无理由使用生产默认 KDF 档」。
func TestR66_TestKDFTier(t *testing.T) {
	t.Parallel()
	allow := loadKDFRealTier(t)
	files, violations, seen := scanKDFTiers(t, allow)

	// ① 扫描面护栏（防目录/正则被改窄后静默变绿）。
	if files < testKDFMinFiles {
		t.Fatalf("R66：只扫到 %d 个测试文件（下限 %d）——扫描面被改窄或目录搬迁，门禁失效",
			files, testKDFMinFiles)
	}
	if got := len(seen) + len(violations); got < testKDFMinLits {
		t.Fatalf("R66：只识别到 %d 处无 Algorithm 的 Options 字面量（下限 %d）——正则失效，门禁失效",
			got, testKDFMinLits)
	}

	// ② 未登记的生产默认档用法 ⇒ 红。
	if len(violations) > 0 {
		t.Errorf("R66：以下测试用 secretdata.Options 但**未指定 Algorithm**（走生产默认档 scrypt，~26ms/次）：\n  %s\n"+
			"若被测行为与 KDF 无关（配额/列举/改名/审计/索引…），请加 `Algorithm: testAlgo`（mockkdf，AES-GCM 仍真实）；\n"+
			"若确实要测真实 KDF 档位/加密确定性，请登记到 internal/archcheck/%s（附理由）。\n"+
			"背景：该包 -race 205s 里 115 CPU-秒花在 4429 次 scrypt 派生（见 docs/testing/ci-hotspot-analysis.md）",
			strings.Join(violations, "\n  "), testKDFRealTierFile)
	}

	// ③ 陈旧登记对账：登记了但源码里已不存在（防止登记表变成垃圾桶）。
	srcAll := readAllKDFTestSources(t)
	for key, ent := range allow {
		if !seen[key] {
			// 进一步区分「函数已删」与「函数仍在但已改用 mock（登记可删）」。
			if strings.Contains(srcAll[ent.File], "func "+ent.Func+"(t *testing.T)") {
				t.Errorf("R66：%s:%s 已登记为「必须真实 KDF」，但函数体内已不再使用无 Algorithm 的 Options —— 请从 %s 删除该行",
					ent.File, ent.Func, testKDFRealTierFile)
				continue
			}
			t.Errorf("R66：%s:%s 在源码中已不存在 —— 请从 %s 删除陈旧登记", ent.File, ent.Func, testKDFRealTierFile)
		}
	}
}

// readAllKDFTestSources 读扫描目录下所有测试文件内容（按文件名索引）。
func readAllKDFTestSources(t *testing.T) map[string]string {
	t.Helper()
	dir := filepath.Join(moduleRoot(t), testKDFScanDir)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取 %s: %v", dir, err)
	}
	out := map[string]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		data, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
		if rerr != nil {
			t.Fatalf("读取 %s: %v", e.Name(), rerr)
		}
		out[e.Name()] = string(data)
	}
	return out
}
