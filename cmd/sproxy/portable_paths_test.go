// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

func TestWritePortablePathsOut_RoundTripsEnvAndYAML(t *testing.T) {
	t.Parallel()
	baseDir := filepath.Join(t.TempDir(), "base space 中文")
	cacheDir := filepath.Join(t.TempDir(), "cache space 中文")
	vars := map[string]string{
		"BASE_DIR":   baseDir,
		"CACHE_ROOT": cacheDir,
		"WIN_STYLE":  `C:\Users\Alice Smith\sproxy\`,
	}
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "sproxy.yaml")
	cfg := strings.Join([]string{
		"base_dir: ${BASE_DIR}",
		"storage_root: data",
		"cache_pools:",
		"  - name: p",
		"    storages:",
		"      - path: ${CACHE_ROOT}",
		"logging:",
		"  file: ${WIN_STYLE}log.txt",
		"",
	}, "\n")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	wantLog, err := config.ResolvePathExpression("${WIN_STYLE}log.txt", baseDir, vars)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"sproxy.paths.env", "sproxy.paths.yaml"} {
		out := filepath.Join(t.TempDir(), name)
		if err := writePortablePathsOut(out, vars, false); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		if err := writePortablePathsOut(out, vars, false); err == nil || !strings.Contains(err.Error(), "已存在") {
			t.Fatalf("%s 默认不应覆盖已有文件, got %v", name, err)
		}
		loaded, err := config.LoadConfigWithOptions(cfgPath, config.PathLoadOptions{PathVarsFile: out})
		if err != nil {
			t.Fatalf("%s 回读加载失败: %v\n%s", name, err, mustReadFileTest(t, out))
		}
		if loaded.BaseDir != baseDir || loaded.StorageRoot != filepath.Join(baseDir, "data") {
			t.Fatalf("%s base=%q storage=%q", name, loaded.BaseDir, loaded.StorageRoot)
		}
		if got := loaded.CachePools[0].Storages[0].Path; got != cacheDir {
			t.Fatalf("%s cache=%q want %q", name, got, cacheDir)
		}
		if loaded.Logging.File != wantLog {
			t.Fatalf("%s logging.file=%q want %q", name, loaded.Logging.File, wantLog)
		}
		if err := writePortablePathsOut(out, vars, true); err != nil {
			t.Fatalf("%s force overwrite: %v", name, err)
		}
	}
}

func mustReadFileTest(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(b)
}

func TestWritePortablePathsOut_EnvRejectsUnsafeNewline(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "sproxy.paths.env")
	err := writePortablePathsOut(out, map[string]string{"BASE_DIR": "line1\nline2"}, false)
	if err == nil || !strings.Contains(err.Error(), "含换行") {
		t.Fatalf("含换行路径变量写入 .env 应 fail-closed, got %v", err)
	}
	if _, statErr := os.Stat(out); !os.IsNotExist(statErr) {
		t.Fatalf("失败时不应留下 paths 文件: %v", statErr)
	}
}
