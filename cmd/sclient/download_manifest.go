// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/volumectx"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/cobra"
)

// download_manifest.go：`download --manifest <file.jsonl>` —— **精确清单**批量下载。
//
// 与 `upload --meta-manifest` 对称：`-r` 是「整棵树」形态，清单是「要哪些、落到哪」形态
// （文件名需本地改名、跨目录挑选、只取部分文件时 `-r` 做不到）。
//
//	{"remote":"jav/a/x.mp4","local":"/data/x.mp4"}
//	{"remote":"jav/b/y.mp4"}                 // local 省略 ⇒ 当前目录 + basename
//
// 约定：
//   - 每行一个对象；空行与 `#` 注释跳过；
//   - `remote` 必填；`local` 省略 ⇒ 落 `basename(remote)`；
//   - 同一 `remote` 出现两次 ⇒ **报错**（否则后者静默覆盖，用户无从察觉）；
//   - 末尾汇总失败清单（批量尽最大努力，不中断其余文件）。
type downloadManifestEntry struct {
	Remote string `json:"remote"`
	Local  string `json:"local"`
	// Size 是可选的远端文件大小：带 size 才能让 `--skip-existing` 免额外 Stat。
	// 用**指针**区分「缺省」与「0 字节」（空文件是合法大小，`int64` + `omitempty` 会把 0 当成缺省）。
	// 来源：`sclient list --json` 的 `size` 字段可直接填进来。
	Size *int64 `json:"size,omitempty"`
	// line 是来源行号（仅诊断用，不参与 JSON）。
	line int
}

// loadDownloadManifest 解析 JSONL 清单（行级规则由 scanJSONLines 统一）。
func loadDownloadManifest(file string) ([]downloadManifestEntry, error) {
	var out []downloadManifestEntry
	seen := map[string]int{}
	err := scanJSONLines(file, "下载清单", func(line int, raw []byte) error {
		var e downloadManifestEntry
		if jerr := json.Unmarshal(raw, &e); jerr != nil {
			return jsonlLineError("下载清单", line, fmt.Sprintf(" JSON 无效: %v", jerr))
		}
		e.Remote = strings.TrimSpace(e.Remote)
		e.Local = strings.TrimSpace(e.Local)
		if lerr := validateManifestEntry(e); lerr != nil {
			return jsonlLineError("下载清单", line, " "+lerr.Error())
		}
		// **清单可能来自外部工具**：`..` 段会让远端解析或本地落点跑出预期目录
		// （服务端会拒远端穿越，但本地落点没有服务端兜底）⇒ 解析期直接拒绝并给出行号。
		if seg := dotDotSegment(e.Remote); seg != "" {
			return jsonlLineError("下载清单", line, fmt.Sprintf(" remote 含 `..` 段（%s），禁止路径穿越", e.Remote))
		}
		if e.Local != "" {
			if seg := dotDotSegment(filepath.ToSlash(e.Local)); seg != "" {
				return jsonlLineError("下载清单", line, fmt.Sprintf(" local 含 `..` 段（%s），禁止路径穿越", e.Local))
			}
		}
		if prev, dup := seen[e.Remote]; dup {
			return jsonlLineError("下载清单", line, fmt.Sprintf(" remote 重复（首次出现在第 %d 行）: %s", prev, e.Remote))
		}
		seen[e.Remote] = line
		e.line = line
		out = append(out, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("下载清单 %s 没有任何条目", file)
	}
	return out, nil
}

// resolveManifestRemote 归一清单里的一条 remote：
//
//   - 纯路径（无 `:/`）⇒ 原样（走当前卷）；
//   - 卷 URI（`<卷>:/<路径>`）⇒ 卷必须等于当前卷（当前卷空 ⇒ 报错，避免静默落到默认卷）；
//     返回纯路径。
//
// 为什么必须校验（2026-12-10 真机）：清单模式无位置参数 ⇒ 卷上下文只能来自 `--volume`/cd。
// 若清单写了别的卷而命令卷不同，服务端会在当前卷上 404（用户以为文件丢了）。
func resolveManifestRemote(remote, currentVolume string) (string, error) {
	vol, p, ok := splitVolumeURI(remote)
	if !ok {
		// 纯路径：清单语义是**卷内相对路径**（去掉前导 `/`，避免被当成绝对路径另行解析）。
		return strings.TrimPrefix(remote, "/"), nil
	}
	if currentVolume == "" {
		return "", fmt.Errorf("清单条目 %q 指定了卷 %q，但命令未设置卷；请加 `--volume %s` 或在清单里使用纯路径", remote, vol, vol)
	}
	if vol != currentVolume {
		return "", fmt.Errorf("清单条目 %q 的卷 %q 与当前卷 %q 不一致；请按卷拆分清单或改 `--volume`", remote, vol, currentVolume)
	}
	return strings.TrimPrefix(p, "/"), nil
}

// manifestVolumeOf 汇总清单条目里声明的卷名（只认 `<卷>:/...` 形式）。
//
// 返回去重后的卷集合（排序稳定）。用于在**创建客户端之前**决定卷上下文：
// 清单模式没有位置参数，若清单是卷 URI 形式，卷信息就在清单里（不应要求用户再 `cd`）。
func manifestVolumeOf(entries []downloadManifestEntry) []string {
	set := map[string]struct{}{}
	for _, e := range entries {
		if vol, _, ok := splitVolumeURI(strings.TrimSpace(e.Remote)); ok && vol != "" {
			set[vol] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for v := range set {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// applyManifestVolume 在创建客户端**之前**按清单确定卷上下文：
//
//   - 清单未声明卷 ⇒ 不动（沿用 --volume/cd 语义）；
//   - 清单声明**单一卷** ⇒ 设为该卷（**显式覆盖隐式**：`cd` 的历史卷被忽略——清单是本次意图）；
//   - 清单声明**多个卷** ⇒ 报错（当前实现单次运行只支持同一卷，请按卷拆分清单）。
func applyManifestVolume(cmd *cobra.Command, entries []downloadManifestEntry) error {
	vols := manifestVolumeOf(entries)
	switch len(vols) {
	case 0:
		return nil
	case 1:
		// 显式 > 隐式：清单写明卷就以清单为准（`cd` 是历史状态，不应阻止本次显式意图）。
		cmd.SetContext(volumectx.With(cmdContext(cmd), vols[0]))
		return nil
	default:
		return fmt.Errorf("清单跨 %d 个卷（%s）；单次清单下载只支持同一卷，请按卷拆分", len(vols), strings.Join(vols, ", "))
	}
}

// manifestTargets 把清单条目转成下载目标（补全缺省 local、建父目录）。
func manifestTargets(entries []downloadManifestEntry, currentVolume string) ([]localTarget, error) {
	out := make([]localTarget, 0, len(entries))
	want := make(map[string]string, len(entries)) // local → remote（冲突检测）
	for _, e := range entries {
		rp, rerr := resolveManifestRemote(e.Remote, currentVolume)
		if rerr != nil {
			return nil, rerr
		}
		e.Remote = rp
		local, lerr := prepareManifestLocal(e, want)
		if lerr != nil {
			return nil, lerr
		}
		sz := int64(-1) // 未知 ⇒ `--skip-existing` 不跳过（与 `-r` 同一判据）
		if e.Size != nil {
			sz = *e.Size // **0 是合法值**（空文件）
		}
		out = append(out, localTarget{remote: e.Remote, local: local, size: sz})
	}
	return out, nil
}

// runManifestDownload 按清单并发下载（复用递归下载的并发/汇总实现）。
func runManifestDownload(cmd *cobra.Command, ios cli.IOStreams, svc remoteDownloader, entries []downloadManifestEntry,
	manifestPath string, opts downloadOpts) error {
	// **预检必须在建目录之前**：`manifestTargets` 会 `MkdirAll(local dir)`（副作用）⇒
	// 先校验再落地，失败时不留空目录。
	// `--skip-existing` 的判据是远端大小 ⇒ 清单条目**必须带 size**（缺则拒绝并指路，
	// 不做逐条 Stat：清单可能上百条，那正是当初拒绝该组合的理由）。
	if opts.skipExisting {
		if missing := countMissingManifestSize(entries); missing > 0 {
			return fmt.Errorf("--skip-existing 需要清单每条带 `size`（%d/%d 条缺失）；"+
				"请从 `sclient list --json` 补上 size 字段，或改用 `download -r --skip-existing`",
				missing, len(entries))
		}
	}
	curVol, _ := volumectx.From(cmdContext(cmd))
	items, terr := manifestTargets(entries, curVol)
	if terr != nil {
		return terr
	}
	ok, stats, derr := downloadTargetsConcurrently(cmdContext(cmd), progressIOStreams(cmd, ios), svc, items, opts)
	if derr != nil {
		// 清单部分失败：已成功项的统计仍要可见（与 `-r` 同一 helper；`--json` 下并入错误对象）。
		printPartialStats(cmd, ios, stats)
		return derr
	}
	if ok == 0 && stats.Skipped > 0 {
		// 全部被 `--skip-existing` 跳过：与 `-r` 对称输出「无需下载」（否则「已下载 0 个文件」易误读）。
		fmt.Fprintf(progressWriter(cmd, ios), "无需下载：%d 个文件已是最新（本地已存在且大小一致；清单 %s）\n",
			stats.Skipped, manifestPath)
	} else {
		fmt.Fprintf(progressWriter(cmd, ios), "已下载 %d 个文件（清单 %s）\n", ok, manifestPath)
	}
	printTransferStats(cmd, ios, stats)
	return nil
}

// sortTargetsByRemote 让输出顺序稳定（并发完成顺序不确定；汇总/日志按远端排序）。
func sortTargetsByRemote(items []localTarget) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].remote < items[j].remote })
}

// prepareManifestLocal 解析一条清单的本地落点：补默认名 → 目录不可写检查 → 冲突检测 → 建父目录。
func prepareManifestLocal(e downloadManifestEntry, want map[string]string) (string, error) {
	local := e.Local
	if local == "" {
		local = filepath.FromSlash(path.Base(e.Remote))
	}
	if st, serr := os.Stat(local); serr == nil && st.IsDir() {
		return "", fmt.Errorf("下载清单第 %d 行 local %q 是目录；请写完整文件路径，或留空 local 让它取远端文件名", e.line, local)
	}
	key := filepath.Clean(local)
	if prev, dup := want[key]; dup && prev != e.Remote {
		return "", fmt.Errorf("清单中远端 %s 与 %s 落到同一本地路径 %s（请显式指定不同 local）", prev, e.Remote, local)
	}
	want[key] = e.Remote
	if dir := filepath.Dir(local); dir != "" && dir != "." {
		if merr := os.MkdirAll(dir, 0o755); merr != nil {
			return "", fmt.Errorf("创建本地目录 %s: %w", dir, merr)
		}
	}
	return local, nil
}

// dotDotSegment 返回路径里第一个 `..` 段的原始形态（无则返回空串）。
//
// 只看**语义段**（`a/../b` 也算），因为 `filepath.Clean` 后可能已经消掉；这里用原始段判断，
// 避免「清理后合法、原始含穿越」的歧义（清单是外部输入，宁可严格）。
func dotDotSegment(p string) string {
	for seg := range strings.SplitSeq(strings.TrimPrefix(p, "/"), "/") {
		if seg == ".." {
			return seg
		}
	}
	return ""
}

// validateManifestEntry 校验单条清单的必填/取值范围（与行号无关的部分，便于单测与控复杂度）。
func validateManifestEntry(e downloadManifestEntry) error {
	if e.Remote == "" {
		return fmt.Errorf("缺少 remote")
	}
	if e.Size != nil && *e.Size < 0 {
		return fmt.Errorf("size 不能为负数（%d）", *e.Size)
	}
	return nil
}

// countMissingManifestSize 统计缺 `size` 的条目数（`nil` = 缺省；0 是合法的空文件大小）。
func countMissingManifestSize(entries []downloadManifestEntry) int {
	n := 0
	for _, e := range entries {
		if e.Size == nil {
			n++
		}
	}
	return n
}
