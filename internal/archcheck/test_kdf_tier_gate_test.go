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

// testKDFScanDirs 是扫描目录（相对 module root）。
//
// 2026-12-03 扩面（第八轮后半）：`cmd/sproxy` 也大量装配 secretdata **卷**（`Type: "secretdata"`
// ⇒ 经 `secretdataOptionsFromVolume` 解析 `extra.algorithm`）。此前只扫 `pkg/volume/secretdata`，
// 漏掉装配层：该包真实档下 `TestSetupSecretBackends_ConfigSecretdata_Assembled` 单例 51s
// （scrypt 占 17% CPU 采样），整包 94s；改用 mock 档后 75s（-21%）。这些用例断言的是
// 装配/路由/配额/密文落盘（**不含** KDF 档位语义），正是不该付真实 KDF 的那一类。
var testKDFScanDirs = []kdfScanDirSpec{
	{dir: "pkg/volume/secretdata", minFiles: 90},
	{dir: "cmd/sproxy", minFiles: 25, checkVolumeDecls: true},
	{dir: "cmd/sclient", minFiles: 25, checkVolumeDecls: true},
	// 2026-12-07 第四层扩面：`pkg/server` 的 7 处 secretdata 夹具（sink 写路径/封装卷/物理足迹/
	// 共享外链）一直走生产 convergent scrypt。WSL 4 核 -race 实测 **43s → 31s（−28%）**；
	// 该包是 Sonar 5 个 needs 之一 ⇒ 直接缩短 Sonar 起点。
	{dir: "pkg/server", minFiles: 300},
}

// testKDFRequiredDirs 是**必须**出现在 testKDFScanDirs 里的目录。
//
// 为什么需要它（实测变异暴露的缺口）：只给 `testKDFScanDirs` 的**每个元素**设文件数下限，
// 拦不住「把某个目录从清单里整行删掉」——那一层根本没有下限可违反，门禁静默失守。
// 事实源独立于此清单，删除任何一项都会红。
var testKDFRequiredDirs = []string{"pkg/volume/secretdata", "cmd/sproxy", "cmd/sclient", "pkg/server"}

// kdfScanDirSpec 是一个扫描目录及其**独立**文件数下限。
//
// 为什么必须**逐目录**设下限（而不是只看总数）：实测变异——把 `cmd/sproxy` 从
// `testKDFScanDirs` 里删掉，总数从 136 掉到 104 仍高于单一全局下限时会**静默变绿**，
// 而那正是「装配层新增 secretdata 用法不受管」的失效形态。逐目录下限把它拦住。
type kdfScanDirSpec struct {
	dir      string
	minFiles int
	// checkVolumeDecls 是否同时检查「卷声明」维度（`Type: "secretdata"` 的 Extra 里必须有
	// `algorithm`）。**只对装配层目录开启**（cmd/sproxy、cmd/sclient）——那里 `extra` 真的会被
	// `secretdataOptionsFromVolume` 解析成 Options。
	// 在 `pkg/*` 里 `volume.Volume{Type: "secretdata"}` 往往只是后端的**身份元数据**
	// （后端实例已由 `secretdata.NewBackend(..., Options{...})` 单独构造，options 才是真正入口）
	// ⇒ 对这些目录强求 `extra.algorithm` 是误报（2026-12-07 扩面 pkg/server 时实测）。
	checkVolumeDecls bool
}

// testKDFMinLits 是全仓「无 Algorithm 的 Options 字面量」下限（防正则失效后空转）。
// 逐目录文件数下限见 testKDFScanDirs。
const testKDFMinLits = 8

// testKDFSecretVolumeRE 匹配「声明 secretdata 卷」的字面量字段。
//
// 为什么需要第二个维度（2026-12-03 实测教训）：R66 原判据只看 `Options{...}` 字面量，于是
// **`volume.Volume{Type: "secretdata", Extra: {...}}` / `server.VolumeConfig{...}` 这类
// 「卷声明」完全不受管**。而这些声明经 `secretdataOptionsFromVolume`（读 `extra.algorithm`）
// 走到同一套 `Options`，缺 `algorithm` 就是生产默认档。
// 实证：#1564 修了 8 处 Options/卷声明后，`TestSetupSecretBackends_ConfigSecretdata_Assembled`
// 仍有 4 个子用例的 `vault` 卷声明没写 `algorithm` ⇒ 该单例 51.6s；补齐后 **51.6s → 1.9s**，
// `cmd/sproxy` 全包 116–150s → **26–30s**。
var testKDFSecretVolumeRE = regexp.MustCompile(`Type:\s*"secretdata"`)

// testKDFConstructCallRE 匹配「构造 secretdata FS」的**位置参数式**调用（`cmd/sclient` 的
// `newSealfileFS(dir, secret, algo, blockPolicy)` 就是这个形态：算法是**第 3 个位置参数**，
// 传空串即落到生产默认档）。
//
// 为什么需要第三个维度（2026-12-03 实测）：`newSealfileFS` 把 `secretdata.Options` 写在
// **生产文件** `sealfile.go` 里，所以维度 ①（扫 `_test.go` 的 Options 字面量）看不见它；
// 测试只把 `algo` 当参数传入。实测 `cmd/sclient` 的这个用例付了真实 scrypt：
// 单例 4.75s → 换 mock 档后 **0.11s（43×）**，整包 CPU 工作量 −19.8s。
var testKDFConstructCallRE = regexp.MustCompile(`(?:new)?[Ss]ealfileFS\(([^)]*)\)`)

// testKDFEmptyAlgoArgRE 判定上面的位置参数里是否出现**裸空串**（算法未指定）。
var testKDFEmptyAlgoArgRE = regexp.MustCompile(`(?:^|,)\s*""\s*(?:,|$)`)

// testKDFFuncRE 提取测试函数（顶层 `func TestX(t *testing.T) {`）。
// 函数名用 [^\s(]+ 而不是 [A-Za-z0-9_]+：本仓存在中文命名的测试（如
// `TestReconcileScanPresets_包装卷翻译到基础卷`），只认 ASCII 会让这些函数**整段不被扫描**
// —— 2026-12-03 实测：正是这个缺口让 3 处「secretdata 卷声明缺 algorithm」逃过门禁。
var testKDFFuncRE = regexp.MustCompile(`(?m)^func (?:\([^)]*\) )?([^\s(]+)\(`)

// testKDFOptionsRE 匹配 Options 字面量（同包裸 `Options{` 或 `secretdata.Options{`）。
var testKDFOptionsRE = regexp.MustCompile(`(?:^|[^A-Za-z0-9_.])(?:secretdata\.)?Options\{`)

// enclosingCompositeLiteral 返回 index（指向字面量内部某个位置）所属的**最内层复合字面量**文本。
//
// 做法：从 index 向前找最近的 `{`（在本仓的写法下即该卷声明的开括号：`Name:`/`Type:`/`Extra:`
// 都是它的字段），再从那里做**带字符串感知的括号配平**到对应 `}`。
// 为什么不用「往后找下一个 `}`」：多行写法（字段各自一行）会把窗口截断在字段内部，漏判。
func enclosingCompositeLiteral(src string, idx int) (string, bool) {
	open := strings.LastIndexByte(src[:idx], '{')
	if open < 0 {
		return "", false
	}
	depth := 0
	inStr := byte(0)
	for i := open; i < len(src); i++ {
		c := src[i]
		if inStr != 0 {
			if inStr == '"' && c == '\\' {
				i++ // 跳过转义字符（解释型字符串）
				continue
			}
			if c == inStr {
				inStr = 0
			}
			continue
		}
		switch c {
		case '"', '`':
			inStr = c
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[open : i+1], true
			}
		}
	}
	return "", false
}

// lineOf 返回 offset 所在的 1-based 行号（门禁报错定位用）。
const newlineStr = "\n"

func lineOf(src string, offset int) int {
	if offset > len(src) {
		offset = len(src)
	}
	return 1 + strings.Count(src[:offset], newlineStr)
}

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
	// ① 清单完整性：必需目录不得被整体移出扫描面（独立事实源，见 testKDFRequiredDirs）。
	for _, req := range testKDFRequiredDirs {
		found := false
		for _, spec := range testKDFScanDirs {
			if spec.dir == req {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("R66：必需扫描目录 %q 不在 testKDFScanDirs 里——该层（如装配层装配 secretdata 卷）"+
				"的用法从此不受门禁管辖，属静默放宽", req)
		}
	}
	seenAllowed = map[string]bool{}
	for _, spec := range testKDFScanDirs {
		f, v, seen := scanKDFDir(t, spec.dir, spec.checkVolumeDecls, allow)
		if f < spec.minFiles {
			t.Fatalf("R66：目录 %s 只扫到 %d 个测试文件（下限 %d）——该目录被移出扫描面或文件被改名，门禁对该层失效",
				spec.dir, f, spec.minFiles)
		}
		files += f
		violations = append(violations, v...)
		for k := range seen {
			seenAllowed[k] = true
		}
	}
	sort.Strings(violations)
	return files, violations, seenAllowed
}

// scanKDFDir 扫描单个目录（`<dir>/*_test.go`，不递归子目录），命中/登记按
// `<目录相对路径>/<文件名>|<函数名>` 作键（与登记表口径一致，见 test_kdf_real_tier.tsv）。
func scanKDFDir(t *testing.T, dirRel string, checkVolumeDecls bool, allow map[string]kdfRealTierEntry) (files int, violations []string, seenAllowed map[string]bool) {
	t.Helper()
	dir := filepath.Join(moduleRoot(t), dirRel)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取 %s: %v", dir, err)
	}
	seenAllowed = map[string]bool{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		fileKey := dirRel + "/" + e.Name()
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
			// 维度 2：**卷声明**（`Type: "secretdata"`）也必须显式指定 KDF 档。
			// 仅对装配层目录开启（见 kdfScanDirSpec.checkVolumeDecls 的说明）。
			if checkVolumeDecls {
				// 相对位置换算回整份 src，才能做括号配平（body 是 src 的切片）。
				for _, vm := range testKDFSecretVolumeRE.FindAllStringIndex(body, -1) {
					lit, ok := enclosingCompositeLiteral(src, bodyStart+vm[0])
					if !ok {
						continue // 配平失败（极少见写法）→ 不误报
					}
					if strings.Contains(lit, "algorithm") {
						continue
					}
					key := fileKey + "|" + name
					if _, ok := allow[key]; ok {
						seenAllowed[key] = true
						continue
					}
					line := 1 + lineOf(src, bodyStart+vm[0])
					violations = append(violations, fileKey+":"+strconv.Itoa(line)+" "+name+"（secretdata 卷声明缺 algorithm）")
				}
			}
			// 维度 ④：位置参数式构造调用里不得传裸空串算法（见 testKDFConstructCallRE 注释）。
			for _, cm := range testKDFConstructCallRE.FindAllStringSubmatchIndex(body, -1) {
				args := body[cm[2]:cm[3]]
				if !testKDFEmptyAlgoArgRE.MatchString(args) {
					continue
				}
				key := fileKey + "|" + name
				if _, ok := allow[key]; ok {
					seenAllowed[key] = true
					continue
				}
				line := lineOf(src, bodyStart+cm[0])
				violations = append(violations, fileKey+":"+strconv.Itoa(line)+" "+name+"（secretdata 构造调用的算法参数为空串）")
			}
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
				key := fileKey + "|" + name
				if _, ok := allow[key]; ok {
					seenAllowed[key] = true
					continue
				}
				line := 1 + strings.Count(src[:bodyStart+opt[0]], "\n")
				violations = append(violations, fileKey+":"+strconv.Itoa(line)+" "+name)
			}
		}
	}
	sort.Strings(violations)
	return files, violations, seenAllowed
}

// TestR66_FuncRegexRecognizesNonASCIINames 钉住扫描器的**识别面**（R66 最危险的失效形态）。
//
// 2026-12-03 实测：本仓有中文命名的测试（`TestReconcileScanPresets_包装卷翻译到基础卷`）。
// 原正则 `([A-Za-z0-9_]+)` 只认 ASCII ⇒ 这些函数**整段不被扫描**（既不进判据也不进棘轮），
// 而门禁依旧全绿 —— 正是「看着守住了、其实漏了一层」。本用例先把该形态暴露出来。
func TestR66_FuncRegexRecognizesNonASCIINames(t *testing.T) {
	t.Parallel()
	accepted := []string{
		"func TestFoo(t *testing.T) {",
		"func TestReconcileScanPresets_包装卷翻译到基础卷(t *testing.T) {",
		"func TestFoo(tt *testing.T) {",
		"func (s *Suite) helperX(t *testing.T) {",
	}
	for _, line := range accepted {
		if !testKDFFuncRE.MatchString(line) {
			t.Errorf("应识别为函数却未识别（该函数整段不会被扫描）：%s", line)
		}
	}
	rejected := []string{
		"// func TestFoo(t *testing.T) {",
		"func helperNoParen {",
	}
	for _, line := range rejected {
		if testKDFFuncRE.MatchString(line) {
			t.Errorf("不该识别却识别了：%s", line)
		}
	}
}

// TestR66_TestKDFTier 钉住「测试不得无理由使用生产默认 KDF 档」。
func TestR66_TestKDFTier(t *testing.T) {
	t.Parallel()
	allow := loadKDFRealTier(t)
	files, violations, seen := scanKDFTiers(t, allow)

	// ① 扫描面护栏（逐目录下限已在 scanKDFTiers 内断言；此处只校验字面量识别数）。
	_ = files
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
	out := map[string]string{}
	for _, spec := range testKDFScanDirs {
		dirRel := spec.dir
		dir := filepath.Join(moduleRoot(t), dirRel)
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("读取 %s: %v", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			data, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
			if rerr != nil {
				t.Fatalf("读取 %s: %v", e.Name(), rerr)
			}
			out[dirRel+"/"+e.Name()] = string(data)
		}
	}
	return out
}
