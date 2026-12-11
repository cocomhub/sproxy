// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// newComboCmd 构造带 download 全部相关 flag 的空命令（供组合校验单测）。
func newComboCmd(t *testing.T) *cobra.Command {
	t.Helper()
	cmd := &cobra.Command{}
	cmd.Flags().String(flagDownloadManifest, "", "")
	cmd.Flags().BoolP("recursive", "r", false, "")
	cmd.Flags().Int64("offset", 0, "")
	cmd.Flags().Int64("length", 0, "")
	cmd.Flags().Bool("decrypt", false, "")
	cmd.Flags().Bool(flagWithMeta, false, "")
	return cmd
}

// TestValidateDownloadFlagCombos 锁定「冲突组合必须报错」：此前这些组合会**静默忽略**后面的 flag
// （runDownload 分支顺序：manifest → 递归 → 区间 → 分块/普通）。
func TestValidateDownloadFlagCombos(t *testing.T) {
	t.Parallel()
	// 合法组合。
	ok := []map[string]string{
		{},
		{flagDownloadManifest: "m.jsonl"},
		{"recursive": "true"},
		{"offset": "10", "length": "5"},
	}
	for i, flags := range ok {
		cmd := newComboCmd(t)
		for k, v := range flags {
			if err := cmd.Flags().Set(k, v); err != nil {
				t.Fatalf("set %s: %v", k, err)
			}
		}
		if err := validateDownloadFlagCombos(cmd); err != nil {
			t.Fatalf("合法组合 #%d 不应报错：%v", i, err)
		}
	}

	// 冲突组合。
	bad := []struct {
		name  string
		flags map[string]string
		want  string
	}{
		{"清单+递归", map[string]string{flagDownloadManifest: "m.jsonl", "recursive": "true"}, "互斥"},
		{"递归+区间", map[string]string{"recursive": "true", "offset": "1"}, "只支持单文件"},
		{"清单+区间", map[string]string{flagDownloadManifest: "m.jsonl", "length": "1"}, "只支持单文件"},
		{"区间+解密", map[string]string{"offset": "1", "decrypt": "true"}, "无法解密"},
		{"区间+侧车", map[string]string{"length": "1", flagWithMeta: "true"}, "与片段内容不一致"},
	}
	for _, c := range bad {
		cmd := newComboCmd(t)
		for k, v := range c.flags {
			if err := cmd.Flags().Set(k, v); err != nil {
				t.Fatalf("%s set %s: %v", c.name, k, err)
			}
		}
		err := validateDownloadFlagCombos(cmd)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s：err=%v，期望包含 %q", c.name, err, c.want)
		}
	}
}

// TestValidateE2EEKeyRequiresMode 锁定 `--e2ee-key` 必须配对应模式（否则参数被静默忽略）：
// download 要 `--decrypt`、upload 要 `--encrypt`。真机 2026-12-11。
func TestValidateE2EEKeyRequiresMode(t *testing.T) {
	t.Parallel()
	// download：只给 key ⇒ 报错；配 --decrypt ⇒ 通过。
	cmd := newComboCmd(t)
	cmd.Flags().String("e2ee-key", "", "")
	if err := cmd.Flags().Set("e2ee-key", e2eeTestKeyHex); err != nil {
		t.Fatalf("set key: %v", err)
	}
	if err := validateDownloadFlagCombos(cmd); err == nil {
		t.Fatal("download 只给 --e2ee-key 应报错")
	}
	if err := cmd.Flags().Set("decrypt", "true"); err != nil {
		t.Fatalf("set decrypt: %v", err)
	}
	if err := validateDownloadFlagCombos(cmd); err != nil {
		t.Fatalf("配了 --decrypt 应通过：%v", err)
	}

	// upload：只给 key ⇒ 报错；配 --encrypt ⇒ 通过。
	ucmd := &cobra.Command{}
	ucmd.Flags().Bool("encrypt", false, "")
	ucmd.Flags().String("e2ee-key", "", "")
	if err := ucmd.Flags().Set("e2ee-key", e2eeTestKeyHex); err != nil {
		t.Fatalf("set key: %v", err)
	}
	if err := validateUploadFlagCombos(ucmd); err == nil {
		t.Fatal("upload 只给 --e2ee-key 应报错")
	}
	if err := ucmd.Flags().Set("encrypt", "true"); err != nil {
		t.Fatalf("set encrypt: %v", err)
	}
	if err := validateUploadFlagCombos(ucmd); err != nil {
		t.Fatalf("配了 --encrypt 应通过：%v", err)
	}
}
