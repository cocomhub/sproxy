// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// upload_meta_manifest.go：`upload --meta-manifest <file.jsonl>` —— **逐文件**携带 meta。
//
// 为什么需要（2026-12-10）：`--meta-extra` 是**一份全局值**，多文件/递归上传时会把同一份 extra
// 写给每个文件（不同文件 code/title/series 必然不同 ⇒ 等于写错）。清单模式让每个文件各带自己的：
//
//	{"path":"sub/a.txt","extra":{"code":"EXAMPLE-001","title_ja":"..."}}
//	{"path":"b.bin","extra":{"x_source":"batch-2"}}
//
// 匹配键（归一化后）：优先 `path`（目录递归给出的相对路径），其次 `filepath.Base(本地路径)`。
// 约定：
//   - 清单里**未被任何上传文件用到**的条目 ⇒ **报错**（防路径写错静默漏 meta）；
//   - 清单未覆盖的文件 ⇒ 用 `--meta-extra`（若有），否则不带（正常场景：只有部分文件需 meta）。
type metaManifest struct {
	byKey map[string]map[string]any
	used  map[string]bool
	// mu 保护 used：`upload --jobs N` 会**并发**调用 extraFor（每文件一个 goroutine），
	// 而 used 是共享 map ⇒ 无锁并发写会触发 data race / `concurrent map writes` panic。
	mu sync.Mutex
}

// manifestEntry 是 JSONL 的一行。
type manifestEntry struct {
	Path  string         `json:"path"`
	Extra map[string]any `json:"extra"`
}

// loadMetaManifest 读取并解析 JSONL 清单（空行/`#` 注释行跳过）。
func loadMetaManifest(file string) (*metaManifest, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, fmt.Errorf("读 meta 清单 %s: %w", file, err)
	}
	defer f.Close()
	m := &metaManifest{byKey: map[string]map[string]any{}, used: map[string]bool{}}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	line := 0
	for sc.Scan() {
		line++
		raw := strings.TrimSpace(sc.Text())
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		var e manifestEntry
		if jerr := json.Unmarshal([]byte(raw), &e); jerr != nil {
			return nil, fmt.Errorf("meta 清单第 %d 行 JSON 无效: %w", line, jerr)
		}
		key := normalizeManifestKey(e.Path)
		if key == "" {
			return nil, fmt.Errorf("meta 清单第 %d 行缺少 path", line)
		}
		if _, dup := m.byKey[key]; dup {
			return nil, fmt.Errorf("meta 清单第 %d 行 path 重复: %s", line, e.Path)
		}
		m.byKey[key] = e.Extra
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("读 meta 清单 %s: %w", file, err)
	}
	if len(m.byKey) == 0 {
		return nil, fmt.Errorf("meta 清单 %s 没有任何条目", file)
	}
	return m, nil
}

// normalizeManifestKey 归一化匹配键（去前导 ./、统一 `/`、清冗余分隔符）。
func normalizeManifestKey(p string) string {
	p = strings.TrimSpace(filepath.ToSlash(p))
	p = strings.TrimPrefix(p, "./")
	if p == "" {
		return ""
	}
	return path.Clean(p)
}

// extraFor 返回该上传文件对应的 extra（并记录已使用）。先按相对路径，再按 basename。
func (m *metaManifest) extraFor(it uploadItem) map[string]any {
	if m == nil {
		return nil
	}
	for _, k := range manifestKeysFor(it) {
		extra, ok := m.byKey[k]
		if !ok {
			continue
		}
		m.mu.Lock()
		m.used[k] = true
		m.mu.Unlock()
		return extra
	}
	return nil
}

// manifestKeysFor 给出候选匹配键（顺序：相对路径 → basename）。
func manifestKeysFor(it uploadItem) []string {
	keys := make([]string, 0, 2)
	if k := normalizeManifestKey(it.remote); k != "" {
		keys = append(keys, k)
	}
	if k := normalizeManifestKey(filepath.Base(it.local)); k != "" {
		keys = append(keys, k)
	}
	return keys
}

// unusedKeys 返回清单中**未被任何上传文件用到**的键（调用方须报错，防路径写错静默漏 meta）。
func (m *metaManifest) unusedKeys() []string {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.byKey))
	for k := range m.byKey {
		if !m.used[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
