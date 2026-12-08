// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

// binary_meta.go 实现 **binary-only 模式的元信息获取**（BaiduPCS-Go `meta`/`ls` 子命令）：
// 库兜底不可用（无 BDUSS/会话）时，`Storage.Stat`/`List` 不再下载整个文件到本地再 stat
// （此前 = 每次 Put 前后各一次全量下载，最坏 ~4× 文件流量），改为解析 CLI 元信息。
//
// - `meta <path...>`：精确字节数 + md5 + mtime + 类型（文件/目录）；支持多路径一次调用
//   （List 精确 size 用批量 meta）。
// - `ls <dir>`：单层枚举（名称/类型/mtime；size 列为人类可读近似值 → List 会对文件条目
//   再批量 `meta` 取精确 size）。
//
// 解析是纯函数（parseBinaryMeta*/parseBinaryList），对真实输出（WSL 实测 2026-10-10）
// 有固定夹具测试；执行失败/解析失败 → 回退库 adapter（若有），否则返回错误（fail-closed，
// 绝不静默落回全量下载）。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/internal/hexstr"
)

// binaryMetaBatch 是单次 `meta` 批量查询的最大路径数（防命令行过长）。
const binaryMetaBatch = 50

// binaryModTimeLayout 是 CLI 输出的时间格式（本地时区）。
const binaryModTimeLayout = "2006-01-02 15:04:05"

// binaryMetaHeader 匹配多路径 meta 输出的块头：`[0] - [/path/to/x] ------`。
var binaryMetaHeader = regexp.MustCompile(`^\s*\[\d+\]\s*-\s*\[(.*)\]\s*-+`)

// binaryListLineLongRE 匹配 `ls -l` 数据行（**含 md5 列**）：
// `<idx> <fsid> <appid> <size> <创建日期> <创建时间> <修改日期> <修改时间> <md5列> <name...>`。
//
// md5 列有两种形态（2026-12-02 真机实测）：
//
//	`<hex32>`                 —— 可靠
//	`(可能不正确)<hex32>`      —— 不可靠（分片上传后百度未重算整文件 md5）
//	`(截图请打码)<hex32>`      —— **可靠**（仅 CLI 安全提示）
//
// ★ 为什么要用它（性能）：`RepairUnreliableMD5` 等批量路径若走 `List`（exactSizes=true），
// 每个文件要一次 `meta`（每批 50 个）⇒ 3 万 blob 需 600+ 次 CLI 调用、实测 20+ 分钟未完成。
// 而 `ls -l` **一次调用就把 size + mtime + md5 + 可靠性一并给出** ⇒ 同样范围约 2 分钟。
// 捕获到「修改时间」为止，**其余整体交给代码再拆**（md5 列在目录行是空的，
// 用纯正则区分「有无 md5 列」极易误判；代码里按"首 token 是否 md5 形态"判定更稳）。
var binaryListLineLongRE = regexp.MustCompile(
	`^\s*(\d+)\s+(\S+)\s+(\S+)\s+(\S+)\s+(\d{4}-\d{2}-\d{2})\s+(\d{2}:\d{2}:\d{2})\s+` +
		`(\d{4}-\d{2}-\d{2})\s+(\d{2}:\d{2}:\d{2})\s+(.*)$`)

// binaryListLineRE 匹配 `ls` 数据行：`<idx> <size> <date> <time> <name...>`。
// **按列位置提取名字**（而非 strings.Fields + Join）——保留文件名内的连续/首部空格。
var binaryListLineRE = regexp.MustCompile(`^\s*(\d+)\s+(\S+)\s+(\d{4}-\d{2}-\d{2})\s+(\d{2}:\d{2}:\d{2})\s(.*)$`)

// runBinaryOutput 执行 BaiduPCS-Go 子命令并返回 stdout（解析用）。
// 与 runBinary 的区别：只取 stdout（stdout 混入 stderr 会破坏解析），失败带 stderr 摘要。
func (a *binaryAdapter) runBinaryOutput(ctx context.Context, args ...string) ([]byte, error) {
	bin := a.cfg.BinaryPath
	if bin == "" {
		bin = "BaiduPCS-Go"
	}
	// 有界执行：超时到点必须真正返回（见 exec_bound.go：WaitDelay + Unix 进程组终止）。
	cmd, cancel := newBoundedCmd(ctx, a.cfg.BinaryTimeout, bin, args...)
	defer cancel()

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		a.logger().Info("baidupcs 二进制元信息失败，回退库",
			"bin", bin, "args", args, "err", err, "stderr", truncate(stderr.String(), 200))
		// stderr 文本并入错误串：CLI 对「路径不存在」是**非零退出 + stderr/stdout 文本**，
		// 调用方需据此归类 ErrNotFound（P2：原实现丢弃文本 → isBinaryNotFound(out) 恒 false
		// 且 out 恒 nil 的死代码，二元模式新文件上传会因非 ErrNotFound 而失败）。
		return nil, fmt.Errorf("BaiduPCS-Go %v: %w: %s", args, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// fallbackMeta 返回库兜底的元信息能力（无则 nil）。
func (a *binaryAdapter) fallbackMeta() metadataProvider {
	if a.cfg.Fallback == nil {
		return nil
	}
	mp, _ := a.cfg.Fallback.(metadataProvider)
	return mp
}

// Meta 实现 metadataProvider：经 `meta` 子命令取精确元信息（不下载文件）。
// 执行/解析失败 → 回退库 adapter（有则用），否则返回错误（fail-closed，不落回全量下载）。
func (a *binaryAdapter) Meta(ctx context.Context, remotePath string) (*ObjectMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out, err := a.runBinaryOutput(ctx, "meta", remotePath)
	if err != nil {
		// 失败分类下沉（gocognit 门禁）——语义见 classifyMetaExecError。
		if notFound, cerr := a.classifyMetaExecError(ctx, err); cerr != nil || notFound {
			return a.metaFallbackOrError(ctx, remotePath, cerr, notFound)
		}
	} else if m, perr := parseBinaryMeta(out, remotePath); perr == nil {
		return m, nil
	} else {
		err = perr
		// 退出码 0 但输出无字段：多为「文件不存在/路径非法」等 API 级错误（夹具已证
		// 文本在 stdout）。不予归类会让 binary-only 模式下任意新文件上传在写前失败
		// （putCheckExisting 需 errors.Is(ErrNotFound)），且 Stat 违反 (nil,nil) 契约返 500。
		if isBinaryNotFound(out) {
			if fb := a.fallbackMeta(); fb != nil {
				return fb.Meta(ctx, remotePath)
			}
			return nil, fmt.Errorf("%w: %s", ErrNotFound, remotePath)
		}
	}
	if fb := a.fallbackMeta(); fb != nil {
		return fb.Meta(ctx, remotePath)
	}
	return nil, err
}

// classifyMetaExecError 把「二进制执行失败」分类为 (notFound, 上抛错误)：
//
//   - **执行器不可用 ≠ 路径不存在**（P2 修复，2026-10-21）：二进制缺失/不可执行时 exec 错误文本
//     含 "not found"（`exec: "X": executable file not found in $PATH`）⇒ 旧实现被
//     isBinaryNotFound 命中 ⇒ 返回 ErrNotFound ⇒ Stat 得到 (nil,nil) ⇒ 上层把「执行器坏了」当
//     「远端文件不存在」（重传/跳过判定全错、真实故障被掩盖）。
//     语义：有库兜底仍可用库（二进制优先/库兜底的设计）；无兜底则如实上抛执行失败。
//   - CLI 正常退出/非零退出且文本表明「路径不存在」⇒ notFound=true（走 ErrNotFound 或库兜底）。
//   - 其它失败 ⇒ 两者皆 false（继续走解析/回退分支）。
func (a *binaryAdapter) classifyMetaExecError(_ context.Context, err error) (notFound bool, fatal error) {
	if isExecUnavailable(err) {
		if a.fallbackMeta() != nil {
			notFound = true // 交由 metaFallbackOrError 走库兜底
			return notFound, nil
		}
		return false, fmt.Errorf("baidupcs: 执行 BaiduPCS-Go 失败（二进制不可用，非路径不存在）: %w", err)
	}
	// sproxy:errtext-ok — 判定的是**上游 CLI（BaiduPCS-Go）的 stdout 文本**，不是我们自己的错误链。
	if isBinaryNotFound([]byte(err.Error())) {
		return true, nil
	}
	return false, nil
}

// metaFallbackOrError 统一「库兜底优先，否则按 notFound 归一」的返回口径。
func (a *binaryAdapter) metaFallbackOrError(ctx context.Context, remotePath string, fatal error, notFound bool) (*ObjectMeta, error) {
	if fb := a.fallbackMeta(); fb != nil {
		return fb.Meta(ctx, remotePath)
	}
	if fatal != nil {
		return nil, fatal
	}
	if notFound {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, remotePath)
	}
	return nil, fmt.Errorf("baidupcs: meta %q 失败", remotePath)
}

// isExecUnavailable 判定错误是否来自「执行器本身不可用」（二进制缺失/权限/无法启动），
// 而非 CLI 正常退出后报告的远端业务错误。
func isExecUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
		return true
	}
	if _, ok := errors.AsType[*exec.Error](err); ok {
		return true
	}
	var pe *os.PathError
	return errors.As(err, &pe) && errors.Is(pe.Err, os.ErrNotExist)
}

// isBinaryNotFound 判定 CLI 输出是否表示「路径不存在」（大小写不敏感的子串匹配）——
// 保留 stdout 片段于错误文案中便于排障。
func isBinaryNotFound(out []byte) bool {
	low := strings.ToLower(string(out))
	for _, kw := range []string{"文件不存在", "目录不存在", "路径不存在", "not found", "does not exist", "no such file"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

// List 实现 metadataProvider：`ls` 枚举 + 对文件条目批量 `meta` 取精确 size。
// 目录条目不查 meta（size=0）。任一环节失败 → 回退库 adapter（有则用），否则返回错误。
func (a *binaryAdapter) List(ctx context.Context, remotePath string) ([]ObjectMeta, error) {
	return a.list(ctx, remotePath, true)
}

// ListNames 是 List 的轻量版：只 `ls`，**不**逐条 `meta` 补精确 size/etag/mtime。
// 供装配期只用「名字 + 是否目录」的调用方（1.2 万 blob 的全量 meta 会触发网盘限流 31034，
// 实测导致卷装配 fail-closed、服务起不来）。生成的 ObjectMeta 的 Size 为 `ls` 近似值。
func (a *binaryAdapter) ListNames(ctx context.Context, remotePath string) ([]ObjectMeta, error) {
	return a.list(ctx, remotePath, false)
}

// ListWithMD5 用 `ls -l` **一次调用**枚举，并**顺带**填充 md5 与「不可靠」标志。
//
// 与 `List`（`ls` + 逐批 `meta` 补精确 size）的区别（2026-12-02 性能）：
//   - `List`：3 万 blob ⇒ 600+ 次 CLI 调用（每批 50 个 meta），实测 20+ 分钟未完成；
//   - `ListWithMD5`：**每个目录一次 `ls -l`** ⇒ 同范围约 2 分钟。
//
// 代价：size 是 `ls -l` 的**人类可读近似值**（带 SizeSlack），不是字节精确值
// ⇒ 只适合「按 md5 可靠性筛选」这类用途；需要精确 size 时仍用 `List`。
func (a *binaryAdapter) ListWithMD5(ctx context.Context, remotePath string) ([]ObjectMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out, err := a.runBinaryOutput(ctx, "ls", "-l", remotePath)
	if err != nil {
		if isBinaryNotFound(out) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, remotePath)
		}
		return nil, err
	}
	entries, perr := parseBinaryListLong(out)
	if perr != nil {
		if isBinaryNotFound(out) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, remotePath)
		}
		return nil, perr
	}
	for i := range entries {
		entries[i].Key = path.Join(remotePath, entries[i].Key)
	}
	return entries, nil
}

// parseBinaryListLong 解析 `ls -l` 输出（每行含 md5 列）。
func parseBinaryListLong(out []byte) ([]ObjectMeta, error) {
	var res []ObjectMeta
	headerSeen := false
	for line := range strings.SplitSeq(string(out), "\n") {
		e, ok, hdr := parseBinaryListLineLong(line)
		if hdr {
			headerSeen = true
		}
		if ok {
			res = append(res, e)
		}
	}
	// 空输出 ⇒ **空目录**（CLI 成功但该目录确实没有条目）。这在大规模递归枚举里很常见
	// （容器树末端多为空目录）——不得当成 CLI 失败，否则整批枚举中断
	// （2026-12-02 全卷 DryRun 实测踩到）。
	if len(strings.TrimSpace(string(out))) == 0 {
		return nil, nil
	}
	if len(res) == 0 && !headerSeen {
		return nil, fmt.Errorf("baidupcs: ls -l 输出无目录头也无条目（疑似 CLI 失败）")
	}
	return res, nil
}

func (a *binaryAdapter) list(ctx context.Context, remotePath string, exactSizes bool) ([]ObjectMeta, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out, err := a.runBinaryOutput(ctx, "ls", remotePath)
	if err != nil {
		if fb := a.fallbackMeta(); fb != nil {
			return fb.List(ctx, remotePath)
		}
		if isBinaryNotFound(out) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, remotePath)
		}
		return nil, err
	}
	entries, perr := parseBinaryList(out)
	if perr != nil {
		if fb := a.fallbackMeta(); fb != nil {
			return fb.List(ctx, remotePath)
		}
		if isBinaryNotFound(out) {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, remotePath)
		}
		return nil, perr
	}
	if exactSizes {
		a.fillExactSizes(ctx, remotePath, entries)
	}
	for i := range entries {
		entries[i].Key = path.Join(remotePath, entries[i].Key)
	}
	return entries, nil
}

// fillExactSizes 对文件条目批量 `meta` 覆盖精确 size/etag/mtime（best-effort：单批失败
// 保留 `ls` 的近似值，不阻断枚举）。目录条目跳过（size=0）。
func (a *binaryAdapter) fillExactSizes(ctx context.Context, remotePath string, entries []ObjectMeta) {
	paths, idx := binaryExactSizeTargets(remotePath, entries)
	for start := 0; start < len(paths); start += binaryMetaBatch {
		end := min(start+binaryMetaBatch, len(paths))
		a.mergeExactSizes(ctx, paths[start:end], idx[start:end], entries)
	}
}

// binaryExactSizeTargets 收集需精确 size 的文件条目：返回远程路径列表 + 对应 entries 下标。
func binaryExactSizeTargets(remotePath string, entries []ObjectMeta) (paths []string, idx []int) {
	for i := range entries {
		if entries[i].IsDir {
			continue
		}
		paths = append(paths, path.Join(remotePath, entries[i].Key))
		idx = append(idx, i)
	}
	return paths, idx
}

// mergeExactSizes 执行一批 `meta` 并把结果回填到 entries（单批失败不致命）。
func (a *binaryAdapter) mergeExactSizes(ctx context.Context, paths []string, idx []int, entries []ObjectMeta) {
	args := append([]string{"meta"}, paths...)
	mout, merr := a.runBinaryOutput(ctx, args...)
	if merr != nil {
		return
	}
	blocks := parseBinaryMetaBlocks(mout)
	mergeMetaIntoTargets(entries, idx, paths, func([]string) map[string]*ObjectMeta { return blocks })
}

// mergeMetaIntoTargets 把 `meta` 结果合并进 `ls -l` 得到的条目（覆盖精确 size/etag/mtime）。
//
// ★ **必须保留 `MD5Unreliable`**（2026-12-01 审查缺口）：`ls -l` 行本身**不含** md5 列，
// 只有这里补的 `meta` 才知道是否「(可能不正确)」。丢弃它会让 `List(exactSizes=true)` 的
// 结果**无法判断哪些对象需要重传修复** ⇒ `RepairUnreliableMD5` 等批量路径会**静默无效**
// （Bad 恒 0）。抽成独立函数是为了让该约束可被单测**直接锁定**。
func mergeMetaIntoTargets(entries []ObjectMeta, idx []int, paths []string,
	blocks func(paths []string) map[string]*ObjectMeta) {
	if blocks == nil {
		return
	}
	m := blocks(paths)
	for j, p := range paths {
		meta, ok := m[p]
		if !ok || meta == nil {
			continue
		}
		entries[idx[j]].Size = meta.Size
		if meta.ETag != "" {
			entries[idx[j]].ETag = meta.ETag
		}
		entries[idx[j]].MD5Unreliable = meta.MD5Unreliable
		if !meta.ModTime.IsZero() {
			entries[idx[j]].ModTime = meta.ModTime
		}
	}
}

// parseBinaryMeta 解析单路径（或取首个块）的 `meta` 输出。
func parseBinaryMeta(out []byte, want string) (*ObjectMeta, error) {
	blocks := parseBinaryMetaBlocks(out)
	if m, ok := blocks[want]; ok {
		return m, nil
	}
	// CLI 可能对路径做归一（去尾斜杠等）：仅当唯一块的键**归一后等于 want** 才采用，
	// 避免路径含通配符时把「被展开成另一对象」的元信息当成目标（EXT-3）。
	if len(blocks) == 1 {
		for k, m := range blocks {
			if path.Clean(k) == path.Clean(want) {
				m.Key = want
				return m, nil
			}
		}
	}
	return nil, fmt.Errorf("baidupcs: 无法解析 meta 输出（路径 %q）", want)
}

// parseBinaryMetaBlocks 解析多路径 `meta` 输出为 path → ObjectMeta。
// **只有含至少一个真实字段的块才入结果**：BaituPCS-Go 在 API 失败时先打印块头再
// `fmt.Println(err); return`（错误进 stdout、退出码恒 0），仅凭块头建出的「全零
// ObjectMeta」会让 Stat 对不存在对象返回存在（P0-2）。
func parseBinaryMetaBlocks(out []byte) map[string]*ObjectMeta {
	res := map[string]*ObjectMeta{}
	var cur *ObjectMeta
	var curPath string
	curHasData := false
	flush := func() {
		if cur != nil && curHasData {
			cur.Key = curPath
			res[curPath] = cur
		}
		cur = nil
		curHasData = false
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		if mm := binaryMetaHeader.FindStringSubmatch(line); mm != nil {
			flush()
			curPath = strings.TrimSpace(mm[1])
			cur = &ObjectMeta{}
			continue
		}
		if cur == nil {
			continue
		}
		if applyBinaryMetaLine(cur, line) {
			curHasData = true
		}
	}
	flush()
	return res
}

// applyBinaryMetaLine 把一行 `key  value...` 应用到 ObjectMeta；返回是否识别到已知字段。
func applyBinaryMetaLine(m *ObjectMeta, line string) bool {
	fields := strings.Fields(strings.TrimSpace(line))
	if len(fields) < 2 {
		return false
	}
	label, val := fields[0], fields[1:]
	switch {
	case strings.HasPrefix(label, "类型"):
		m.IsDir = strings.Contains(strings.Join(val, ""), "目录")
		return true
	case label == "文件大小":
		raw := strings.TrimSuffix(strings.ReplaceAll(val[0], ",", ""), ",")
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
			m.Size = n
		}
		return true
	case strings.HasPrefix(label, "md5"):
		// 形如 `md5 <hex>` / `md5 (可能不正确) <hex>` / `md5 (截图请打码) <hex>`。
		if last := val[len(val)-1]; len(last) == 32 {
			m.ETag = last
		}
		// ★ 只有**明确表达「可能不正确」**的注记才标记非权威（2026-12-02 真机验证修正）。
		// 实测两种注记语义完全不同：
		//   `md5 (可能不正确) <hex>` —— 分片上传后百度未重算整文件 md5 ⇒ **真不可靠**
		//   `md5 (截图请打码) <hex>` —— 仅 CLI 的安全提示（要求截图打码）⇒ **md5 权威**
		// 旧实现 `len(val) >= 2` 把两者都判为不可靠 ⇒ `RepairUnreliableMD5` 的 Bad 数虚高
		// （实测 7 vs 实际 4）并对健康对象做无谓重传 ✗。
		if strings.Contains(line, "可能不正确") {
			m.MD5Unreliable = true
		}
		return true
	case label == "修改日期":
		if len(val) >= 2 {
			if ts, err := time.ParseInLocation(binaryModTimeLayout, val[0]+" "+val[1], time.Local); err == nil {
				m.ModTime = ts
			}
		}
		return true
	}
	return false
}

// parseBinaryList 解析 `ls <dir>` 输出为条目（Key=名称、IsDir、近似 Size/mtime）。
// 表头/分隔线/“总:”汇总行跳过；数据行形如 `<idx> <size> <date> <time> <name...>`。
// **没有目录头也没有条目 → 视为 CLI 失败（返回 error）**：BaituPCS-Go 失败时错误进
// stdout、退出码恒 0（P0-2），若静默返回空列表会把「未登录/权限/多通配符」当成空目录。
func parseBinaryList(out []byte) ([]ObjectMeta, error) {
	var res []ObjectMeta
	headerSeen := false
	for line := range strings.SplitSeq(string(out), "\n") {
		e, ok, hdr := parseBinaryListLine(line)
		if hdr {
			headerSeen = true
		}
		if ok {
			res = append(res, e)
		}
	}
	if len(res) == 0 && !headerSeen {
		return nil, fmt.Errorf("baidupcs: ls 输出无目录头也无条目（疑似 CLI 失败）")
	}
	return res, nil
}

// parseBinaryListLine 解析 `ls` 输出一行：返回 (条目, 是否为数据行, 是否为目录头)。
// 用正则按列位置提取文件名（保留内部空格；仅裁尾部列对齐填充），不用 strings.Fields
// 重组（否则 `a  b.txt` 被归一为 `a b.txt`，后续寻址错对象；EXT-4）。
func parseBinaryListLine(line string) (ObjectMeta, bool, bool) {
	trimmed := strings.TrimSpace(line)
	if strings.Contains(trimmed, "当前目录") || strings.HasPrefix(trimmed, "#") {
		return ObjectMeta{}, false, true
	}
	m := binaryListLineRE.FindStringSubmatch(line)
	if m == nil {
		return ObjectMeta{}, false, false
	}
	name := strings.TrimSpace(m[5])
	if name == "" {
		return ObjectMeta{}, false, false
	}
	isDir := strings.HasSuffix(name, "/")
	name = strings.TrimSuffix(name, "/")
	entry := ObjectMeta{Key: name, IsDir: isDir}
	if m[2] != "-" {
		// **必须同时带上显示舍入误差上界**：该值来自人类可读串 ⇒ 不可当字节精确值用。
		entry.Size, entry.SizeSlack = parseHumanSize(m[2])
	}
	if ts, err := time.ParseInLocation(binaryModTimeLayout, m[3]+" "+m[4], time.Local); err == nil {
		entry.ModTime = ts
	}
	return entry, true, false
}

// parseBinaryListLineLong 解析 `ls -l` 的一行（含 md5 列）。
//
// 返回 (条目, 是否数据行, 是否目录头)。与短格式 `parseBinaryListLine` **同一语义**，
// 但额外填充 `ETag`（md5 hex）与 `MD5Unreliable`（「(可能不正确)」前缀）。
func parseBinaryListLineLong(line string) (ObjectMeta, bool, bool) {
	trimmed := strings.TrimSpace(line)
	if strings.Contains(trimmed, "当前目录") || strings.HasPrefix(trimmed, "#") {
		return ObjectMeta{}, false, true
	}
	m := binaryListLineLongRE.FindStringSubmatch(line)
	if m == nil {
		return ObjectMeta{}, false, false
	}
	remainder := strings.TrimSpace(m[9])
	if remainder == "" {
		return ObjectMeta{}, false, false
	}
	// 分离「md5 列」（可能为空）与「名字」：md5 列形如 `<hex32>` / `(可能不正确)<hex32>` /
	// `(截图请打码)<hex32>`；若首 token 不符合 md5 形态 ⇒ 说明该行没有 md5 列（如目录行），
	// 整个 remainder 就是名字。
	md5Col, name := splitMD5Column(remainder)
	if name == "" {
		return ObjectMeta{}, false, false
	}
	isDir := strings.HasSuffix(name, "/")
	name = strings.TrimSuffix(name, "/")
	entry := ObjectMeta{Key: name, IsDir: isDir}
	if m[4] != "-" {
		entry.Size, entry.SizeSlack = parseHumanSize(m[4])
	}
	if ts, err := time.ParseInLocation(binaryModTimeLayout, m[7]+" "+m[8], time.Local); err == nil {
		entry.ModTime = ts
	}
	if !isDir && md5Col != "" {
		if hex := extractMD5Hex(md5Col); hex != "" {
			entry.ETag = hex
		}
		if strings.Contains(md5Col, "可能不正确") {
			entry.MD5Unreliable = true
		}
	}
	return entry, true, false
}

// splitMD5Column 从「修改时间之后的部分」拆出 md5 列与名字。
//
// 判据：首 token 若匹配 md5 形态（32 位 hex，或 `(注记)<hex32>`）⇒ 视为有 md5 列；
// 否则该行无 md5 列（目录行 / 旧格式），整个字符串都是名字。
func splitMD5Column(remainder string) (md5Col, name string) {
	before, after, ok := strings.Cut(remainder, " ")
	if !ok {
		// 只有一个 token：要么是裸名字，要么是裸 md5（无名字 ⇒ 非法）。
		if hexstr.IsHexN(remainder, 32) {
			return "", ""
		}
		return "", remainder
	}
	first := before
	rest := strings.TrimSpace(after)
	if rest == "" {
		// 单 token 情况：按名字处理（除非它本身是 md5 形态且无名字）。
		if isMD5ColumnToken(first) {
			return "", ""
		}
		return "", first
	}
	if isMD5ColumnToken(first) {
		return first, rest
	}
	// 首 token 不是 md5 ⇒ 无 md5 列，整体是名字（含空格）。
	return "", remainder
}

// isMD5ColumnToken 判断 token 是否是 md5 列的形态：
// `<hex32>`、`(可能不正确)<hex32>`、`(截图请打码)<hex32>`。
func isMD5ColumnToken(tok string) bool {
	if hexstr.IsHexN(tok, 32) {
		return true
	}
	if strings.HasPrefix(tok, "(") {
		if j := strings.IndexByte(tok, ')'); j >= 0 && j+1 < len(tok) {
			return hexstr.IsHexN(tok[j+1:], 32)
		}
	}
	return false
}

// extractMD5Hex 从 md5 列提取 32 位小写/大写 hex（去掉括号注记）。
func extractMD5Hex(col string) string {
	if len(col) >= 32 {
		// 常见形态：注记在前、hex 在后。
		tail := col[len(col)-32:]
		if hexstr.IsHexN(tail, 32) {
			return tail
		}
	}
	if hexstr.IsHexN(col, 32) {
		return col
	}
	return ""
}

// parseHumanSize 解析 `ls` 的**人类可读**大小（如 `353.75MB`/`4.49MB`/`123B`），返回
// (字节值, 显示舍入误差上界)；无法解析返回 (0, 0)。
//
// ★ **误差上界（2026-11-17 实测教训）**：`ls -l` 只保留 **2 位小数** ⇒ 解析值只是真实值的
// **四舍五入**结果，两者之差可达**半个最小刻度**（`1.37MB` ⇒ ≤ 0.005 MiB = **5242B**）。
// 任何拿该值做**字节精确**比较的判据都必须把这个界计入 —— 否则会**误判为内容不一致**：
// 实测 1 MB 文件写入百度卷时 `want_size=1432234, got_size=1436549`（差值 4315B = 显示舍入
// 误差，恰好 `int64(1.37 * 1<<20)`）> 复核容差 4096B ⇒ 有界重传 3 轮后 `ErrTransient`
// ⇒ **整个写入 HTTP 500**（且因取整方向不同而**时好时坏**，极难复现定位）✗
//
// 单位为 `B`/空 时是精确值 ⇒ 上界 0（调用方据此保留严格相等语义）。
func parseHumanSize(s string) (size, slack int64) {
	s = strings.TrimSpace(s)
	if s == "" || s == "-" {
		return 0, 0
	}
	i := 0
	for i < len(s) && (s[i] == '.' || (s[i] >= '0' && s[i] <= '9')) {
		i++
	}
	num, err := strconv.ParseFloat(s[:i], 64)
	if err != nil {
		return 0, 0
	}
	unit := strings.ToUpper(strings.TrimSpace(s[i:]))
	var mult float64
	switch unit {
	case "", "B":
		mult = 1
	case "KB", "K":
		mult = 1 << 10
	case "MB", "M":
		mult = 1 << 20
	case "GB", "G":
		mult = 1 << 30
	case "TB", "T":
		mult = 1 << 40
	default:
		return 0, 0
	}
	if mult == 1 {
		return int64(num), 0 // 字节显示无小数 ⇒ 精确
	}
	// 2 位小数 ⇒ 半刻度 = 0.005 × 单位
	return int64(num * mult), int64(0.005 * mult)
}

// 编译期断言：binaryAdapter 实现 metadataProvider（binary-only 元信息走 meta/ls）。
var _ metadataProvider = (*binaryAdapter)(nil)
