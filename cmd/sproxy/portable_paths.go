// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/cocomhub/sproxy/internal/atomicfile"
)

func precheckPortablePathsOut(path string, force bool) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("--paths-out 必须为绝对路径: %q", path)
	}
	clean := filepath.Clean(path)
	fi, err := os.Lstat(clean)
	if err == nil {
		if fi.IsDir() {
			return fmt.Errorf("--paths-out 不能是目录: %q", clean)
		}
		if !force {
			return fmt.Errorf("--paths-out 已存在（拒绝覆盖；确认覆盖请加 --force）: %q", clean)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("检查 --paths-out 目标失败: %w", err)
	}
	dir := filepath.Dir(clean)
	if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
		return fmt.Errorf("创建 --paths-out 父目录失败: %w", mkErr)
	}
	f, tempErr := os.CreateTemp(dir, ".sproxy-paths-check-*")
	if tempErr != nil {
		return fmt.Errorf("--paths-out 父目录不可写: %w", tempErr)
	}
	name := f.Name()
	if cerr := f.Close(); cerr != nil {
		_ = os.Remove(name)
		return fmt.Errorf("关闭 --paths-out 探测文件失败: %w", cerr)
	}
	_ = os.Remove(name)
	return nil
}

func appendDotEnvAssignment(b *strings.Builder, key, val string) error {
	if strings.ContainsAny(val, "\r\n") {
		return fmt.Errorf("路径变量 %s 含换行，无法安全写入 .env 格式（请改用 .yaml/.yml）", key)
	}
	switch {
	case !strings.Contains(val, "\""):
		fmt.Fprintf(b, "%s=\"%s\"\n", key, val)
	case !strings.Contains(val, "'"):
		fmt.Fprintf(b, "%s='%s'\n", key, val)
	case val != strings.TrimSpace(val) || strings.HasPrefix(val, "\"") || strings.HasPrefix(val, "'") ||
		strings.HasSuffix(val, "\"") || strings.HasSuffix(val, "'"):
		return fmt.Errorf("路径变量 %s 同时包含单双引号且边界无法安全写入 .env 格式（请改用 .yaml/.yml）", key)
	default:
		fmt.Fprintf(b, "%s=%s\n", key, val)
	}
	return nil
}

func writePortablePathsOut(path string, vars map[string]string, force bool) error {
	if err := precheckPortablePathsOut(path, force); err != nil {
		return err
	}
	clean := filepath.Clean(path)
	ext := strings.ToLower(filepath.Ext(clean))
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	if ext == ".yaml" || ext == ".yml" {
		b.WriteString("# 由 sproxy restore apply --portable-config 生成；按机器路径维护，不随主配置归档。\n")
		b.WriteString("variables:\n")
		for _, k := range keys {
			fmt.Fprintf(&b, "  %s: %s\n", k, strconv.Quote(vars[k]))
		}
	} else {
		for _, k := range keys {
			if err := appendDotEnvAssignment(&b, k, vars[k]); err != nil {
				return err
			}
		}
	}
	if err := atomicfile.WriteFile(clean, []byte(b.String()), 0o600); err != nil {
		return fmt.Errorf("写入 --paths-out %q 失败: %w", clean, err)
	}
	return nil
}
