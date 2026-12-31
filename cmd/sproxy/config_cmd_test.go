// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

func TestConfigMigrate_CheckDoesNotWriteAndInPlaceBacksUp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "sproxy.yaml")
	raw := "# keep\nstorage_root: /data\naddr: \":18084\"\n"
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runConfigMigrate(path, configMigrateOptions{Check: true}, &out); err != nil {
		t.Fatalf("check: %v", err)
	}
	if got, _ := os.ReadFile(path); string(got) != raw {
		t.Fatalf("--check 不得改写原文件: %q", got)
	}
	if !strings.Contains(out.String(), "未写入文件") {
		t.Fatalf("check 输出缺少提示: %s", out.String())
	}
	out.Reset()
	if err := runConfigMigrate(path, configMigrateOptions{}, &out); err != nil {
		t.Fatalf("in-place migrate: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), "config_version: 1") || !strings.Contains(string(got), "# keep") {
		t.Fatalf("迁移后配置不符: %s", got)
	}
	backups, _ := filepath.Glob(path + ".bak-*")
	if len(backups) != 1 {
		t.Fatalf("应产生 1 份原配置备份，实际 %v", backups)
	}
	if bk, _ := os.ReadFile(backups[0]); string(bk) != raw {
		t.Fatalf("备份内容应等于原文件: %q", bk)
	}
}

func TestConfigMigrate_OutputAndInvalidArgs(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "sproxy.yaml")
	if err := os.WriteFile(path, []byte("storage_root: /data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(dir, "upgraded.yaml")
	var out bytes.Buffer
	if err := runConfigMigrate(path, configMigrateOptions{Output: outPath}, &out); err != nil {
		t.Fatalf("output migrate: %v", err)
	}
	if got, err := os.ReadFile(outPath); err != nil || !strings.Contains(string(got), "config_version: 1") {
		t.Fatalf("输出文件不符: err=%v body=%q", err, got)
	}
	if err := runConfigMigrate(path, configMigrateOptions{Check: true, Output: outPath}, &out); err == nil {
		t.Fatal("--check 与 --output 同用应拒绝")
	}
	if err := runConfigMigrate("", configMigrateOptions{}, &out); err == nil {
		t.Fatal("空 config 路径应拒绝")
	}
}

func TestConfigMigrate_JSONReport(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "sproxy.yaml")
	if err := os.WriteFile(path, []byte("storage_root: /data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runConfigMigrate(path, configMigrateOptions{Check: true, JSON: true}, &out); err != nil {
		t.Fatalf("json check: %v", err)
	}
	if !strings.Contains(out.String(), `"from_version":1`) || !strings.Contains(out.String(), `"to_version":1`) {
		t.Fatalf("JSON 报告不完整: %s", out.String())
	}
}

func TestConfigMigrate_JSONErrorReport(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "sproxy.yaml")
	if err := os.WriteFile(path, []byte("storage_root: ./data\nunknown_future_field: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := runConfigMigrate(path, configMigrateOptions{JSON: true}, &out)
	if err == nil {
		t.Fatal("未知字段应报错")
	}
	var got config.ConfigMigrationReport
	if jerr := json.Unmarshal(out.Bytes(), &got); jerr != nil {
		t.Fatalf("JSON 错误报告应可解析: %v body=%q", jerr, out.String())
	}
	if got.Error == "" {
		t.Fatalf("JSON 错误报告缺少 error 字段: %s", out.String())
	}
}

func TestConfigMigrate_InPlacePreservesSymlinkTarget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	realPath := filepath.Join(dir, "real-sproxy.yaml")
	linkPath := filepath.Join(dir, "sproxy.yaml")
	raw := "storage_root: /data\n"
	if err := os.WriteFile(realPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	var out bytes.Buffer
	if err := runConfigMigrate(linkPath, configMigrateOptions{}, &out); err != nil {
		t.Fatalf("in-place symlink migrate: %v", err)
	}
	lfi, err := os.Lstat(linkPath)
	if err != nil || lfi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("就地迁移不应替换符号链接本身: mode=%v err=%v", lfi.Mode(), err)
	}
	got, err := os.ReadFile(realPath)
	if err != nil || !strings.Contains(string(got), "config_version: 1") {
		t.Fatalf("符号链接目标未更新: err=%v body=%q", err, got)
	}
	backups, _ := filepath.Glob(realPath + ".bak-*")
	if len(backups) != 1 {
		t.Fatalf("应在真实目标旁生成 1 份备份，实际 %v", backups)
	}
	if bk, _ := os.ReadFile(backups[0]); string(bk) != raw {
		t.Fatalf("备份内容应等于原文件: %q", bk)
	}
}
