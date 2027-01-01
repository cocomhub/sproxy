// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

// oldPathFlavor 描述归档/配置来源操作系统的路径语义。
// 跨系统恢复时必须在非源 OS 上按源 OS 语义还原旧路径，再映射到当前 OS 的新目标。
type oldPathFlavor int

const (
	oldPathPOSIX oldPathFlavor = iota
	oldPathWindows
)

func (f oldPathFlavor) goos() string {
	if f == oldPathWindows {
		return "windows"
	}
	return "linux"
}

func detectManifestOldPathFlavor(m Manifest) oldPathFlavor {
	switch strings.ToLower(strings.TrimSpace(m.SourceOS)) {
	case "windows":
		return oldPathWindows
	case "linux", "darwin", "freebsd", "openbsd", "netbsd", "posix":
		return oldPathPOSIX
	}
	// 兼容无 source_os 的旧归档：按关键路径推断（来源 OS 实际写出的绝对路径必然带风格特征）。
	samples := make([]string, 0, len(m.Roots)+4)
	samples = append(samples, m.PathBaseDir, m.WorkDir)
	for _, r := range m.Roots {
		samples = append(samples, r.OriginalPath)
	}
	for _, d := range m.ExternalDependencies {
		samples = append(samples, d.Path)
	}
	for _, e := range m.ExternalFiles {
		samples = append(samples, e.OriginalPath)
	}
	if slices.ContainsFunc(samples, looksLikeWindowsPath) {
		return oldPathWindows
	}
	return oldPathPOSIX
}

func looksLikeWindowsPath(s string) bool {
	p := strings.TrimSpace(s)
	if p == "" {
		return false
	}
	if strings.HasPrefix(p, `\\`) {
		return true
	}
	return len(p) >= 3 && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) &&
		p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

func planOldPathFlavor(plan *RestorePlan) oldPathFlavor {
	if plan == nil {
		return oldPathPOSIX
	}
	return detectManifestOldPathFlavor(plan.Manifest)
}

func oldCanonicalPath(raw, baseDir string, flavor oldPathFlavor) string {
	return config.CleanPathForOS(raw, baseDir, flavor.goos())
}

func oldPathSegments(p string) []string {
	return strings.Split(p, "/")
}

func oldSegmentEqual(a, b string, flavor oldPathFlavor) bool {
	if flavor == oldPathWindows {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func oldPathSame(a, b string, flavor oldPathFlavor) bool {
	as := oldPathSegments(a)
	bs := oldPathSegments(b)
	if len(as) != len(bs) {
		return false
	}
	for i := range as {
		if !oldSegmentEqual(as[i], bs[i], flavor) {
			return false
		}
	}
	return true
}

// oldRelWithin 按源 OS 语义判断 candidate 是否位于 base 内并返回规范相对路径（正斜杠）。
func oldRelWithin(candidate, base string, flavor oldPathFlavor) (string, bool) {
	cs := oldPathSegments(oldCanonicalPath(candidate, "", flavor))
	bs := oldPathSegments(oldCanonicalPath(base, "", flavor))
	if len(cs) < len(bs) {
		return "", false
	}
	for i := range bs {
		if !oldSegmentEqual(cs[i], bs[i], flavor) {
			return "", false
		}
	}
	if len(cs) == len(bs) {
		return ".", true
	}
	return strings.Join(cs[len(bs):], "/"), true
}

// isOldOrNewAbsPath 判断值是否绝对路径（旧来源 OS 语义或当前恢复 OS 语义）。
func isOldOrNewAbsPath(v string, plan *RestorePlan) bool {
	p := strings.TrimSpace(v)
	if p == "" {
		return false
	}
	flavor := planOldPathFlavor(plan)
	return filepath.IsAbs(p) || config.PathIsAbsForOS(p, flavor.goos())
}

func oldExternalKey(p string, plan *RestorePlan) string {
	flavor := planOldPathFlavor(plan)
	k := oldCanonicalPath(p, "", flavor)
	if flavor == oldPathWindows {
		return strings.ToLower(k)
	}
	return k
}

// externalPathKeys 返回外部文件映射查找键：源 OS 规范化键 + 当前 OS 解析 symlink 后的键
// （同 OS 恢复时配置路径可能是指向真实文件的 symlink，需与 manifest 解析后的 OriginalPath 对齐）。
func externalPathKeys(p string, plan *RestorePlan) []string {
	keys := []string{oldExternalKey(p, plan)}
	if config.PathIsAbsForOS(p, runtime.GOOS) {
		resolved := canonicalRootPath(p)
		k := oldExternalKey(resolved, plan)
		if k != keys[0] {
			keys = append(keys, k)
		}
	}
	return keys
}
