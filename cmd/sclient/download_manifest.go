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

// manifestTargets 把清单条目转成下载目标（补全缺省 local、建父目录）。
func manifestTargets(entries []downloadManifestEntry) ([]localTarget, error) {
	out := make([]localTarget, 0, len(entries))
	want := make(map[string]string, len(entries)) // local → remote（冲突检测）
	for _, e := range entries {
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
func runManifestDownload(_ *cobra.Command, ios cli.IOStreams, svc remoteDownloader, manifestPath string, jobs int, withMeta bool) error {
	entries, err := loadDownloadManifest(manifestPath)
	if err != nil {
		return err
	}
	items, terr := manifestTargets(entries)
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
