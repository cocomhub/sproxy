// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"context"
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
}

// loadDownloadManifest 解析 JSONL 清单（校验 remote 必填、remote 不重复）。
func loadDownloadManifest(file string) ([]downloadManifestEntry, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("读下载清单 %s: %w", file, err)
	}
	defer f.Close()
	var out []downloadManifestEntry
	seen := map[string]int{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		var e downloadManifestEntry
		if jerr := json.Unmarshal([]byte(raw), &e); jerr != nil {
			return nil, fmt.Errorf("下载清单第 %d 行 JSON 无效: %w", line, jerr)
		}
		e.Remote = strings.TrimSpace(e.Remote)
		e.Local = strings.TrimSpace(e.Local)
		if e.Remote == "" {
			return nil, fmt.Errorf("下载清单第 %d 行缺少 remote", line)
		}
		if prev, dup := seen[e.Remote]; dup {
			return nil, fmt.Errorf("下载清单第 %d 行 remote 重复（首次出现在第 %d 行）: %s", line, prev, e.Remote)
		}
		seen[e.Remote] = line
		out = append(out, e)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("读下载清单 %s: %w", file, err)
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
//   - 清单声明**单一卷** ⇒ 设为该卷（已由 URI/cd 指定其它卷 ⇒ 报错，避免静默打错卷）；
//   - 清单声明**多个卷** ⇒ 报错（当前实现单次运行只支持同一卷，请按卷拆分清单）。
func applyManifestVolume(cmd *cobra.Command, entries []downloadManifestEntry) error {
	vols := manifestVolumeOf(entries)
	switch len(vols) {
	case 0:
		return nil
	case 1:
		if cur, ok := volumectx.From(cmd.Context()); ok && cur != "" && cur != vols[0] {
			return fmt.Errorf("清单声明卷 %q，但当前卷是 %q；请去掉冲突来源之一（cd/URI 与清单不能矛盾）", vols[0], cur)
		}
		cmd.SetContext(volumectx.With(cmd.Context(), vols[0]))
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
		local := e.Local
		if local == "" {
			local = filepath.FromSlash(path.Base(e.Remote))
		}
		key := filepath.Clean(local)
		if prev, dup := want[key]; dup && prev != e.Remote {
			return nil, fmt.Errorf("清单中远端 %s 与 %s 落到同一本地路径 %s（请显式指定不同 local）", prev, e.Remote, local)
		}
		want[key] = e.Remote
		if dir := filepath.Dir(local); dir != "" && dir != "." {
			if merr := os.MkdirAll(dir, 0o755); merr != nil {
				return nil, fmt.Errorf("创建本地目录 %s: %w", dir, merr)
			}
		}
		out = append(out, localTarget{remote: e.Remote, local: local})
	}
	return out, nil
}

// runManifestDownload 按清单并发下载（复用递归下载的并发/汇总实现）。
func runManifestDownload(cmd *cobra.Command, ios cli.IOStreams, svc remoteDownloader, entries []downloadManifestEntry, manifestPath string, jobs int, withMeta bool) error {
	curVol, _ := volumectx.From(cmd.Context())
	items, terr := manifestTargets(entries, curVol)
	if terr != nil {
		return terr
	}
	ok, derr := downloadTargetsConcurrently(context.Background(), ios, svc, items, jobs, withMeta)
	if derr != nil {
		return derr
	}
	fmt.Fprintf(ios.Out, "已下载 %d 个文件（清单 %s）\n", ok, manifestPath)
	return nil
}

// sortTargetsByRemote 让输出顺序稳定（并发完成顺序不确定；汇总/日志按远端排序）。
func sortTargetsByRemote(items []localTarget) {
	sort.SliceStable(items, func(i, j int) bool { return items[i].remote < items[j].remote })
}
