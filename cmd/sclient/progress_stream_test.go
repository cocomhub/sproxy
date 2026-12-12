// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/cobra"
)

// TestProgressIOStreams_JSONMovesToStderr 锁定 `--json` 时**人读进度行不污染 stdout**。
//
// 真机 2026-12-11：并发进度行 `[1/2] 下载: …` 与 `--json` 统计都写 stdout ⇒ `json.load`
// 报 `Expecting ',' delimiter: line 1 column 3`。
func TestProgressIOStreams_JSONMovesToStderr(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	cmd.Flags().Bool("json", false, "")
	if err := cmd.Flags().Set("json", "true"); err != nil {
		t.Fatalf("set json: %v", err)
	}
	var out, errOut bytes.Buffer
	ios := cli.IOStreams{Out: &out, ErrOut: &errOut}
	got := progressIOStreams(cmd, ios)
	if got.Out != &errOut {
		t.Fatal("--json 时进度应写 stderr")
	}
	if got.ErrOut != &errOut {
		t.Fatal("ErrOut 不应被改")
	}
	// 非 --json：Out 保持 stdout。
	plain := &cobra.Command{}
	plain.Flags().Bool("json", false, "")
	if same := progressIOStreams(plain, ios); same.Out != &out {
		t.Fatal("非 --json 时进度应保持 stdout")
	}
}

// TestManifestDownload_JSONStdoutIsPure 锁定 `--json` 模式下 **stdout 是单个可解析 JSON**，
// 逐文件进度行落在 stderr。
func TestManifestDownload_JSONStdoutIsPure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	manifest := writeManifest(t, `{"remote":"a","local":"`+filepath.ToSlash(filepath.Join(dir, "a"))+`"}`)
	cmd := &cobra.Command{}
	cmd.Flags().Bool("json", false, "")
	cmd.Flags().Int("jobs", 2, "")
	cmd.Flags().Bool(flagWithMeta, false, "")
	if err := cmd.Flags().Set("json", "true"); err != nil {
		t.Fatalf("set json: %v", err)
	}
	entries, err := loadDownloadManifest(manifest)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	var out, errOut bytes.Buffer
	ios := cli.IOStreams{Out: &out, ErrOut: &errOut}
	f := &manifestFakeDownloader{}
	if derr := runManifestDownload(cmd, ios, f, entries, manifest, 2, false, downloadDecryptor{}); derr != nil {
		t.Fatalf("runManifestDownload: %v", derr)
	}
	// stdout 必须是**单个** JSON 文档（进度行不得混入）。
	dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("stdout 不是可解析 JSON：%v\n%s", err, out.String())
	}
	stats, ok := doc["stats"].(map[string]any)
	if !ok {
		t.Fatalf("JSON 应含 stats：%v", doc)
	}
	if _, extra := stats["files"]; !extra {
		t.Fatalf("stats 应含 files：%v", stats)
	}
	if dec.More() {
		t.Fatalf("stdout 出现多余内容：%s", out.String())
	}
	if errOut.Len() == 0 {
		t.Fatal("进度行应写 stderr")
	}
	_ = io.Discard
}

// TestProgressStreams_NilCmd 锁定 cmd 为 nil 时不 panic（内部调用/单测可省命令）。
func TestProgressStreams_NilCmd(t *testing.T) {
	t.Parallel()
	var out, errOut bytes.Buffer
	ios := cli.IOStreams{Out: &out, ErrOut: &errOut}
	if got := progressIOStreams(nil, ios); got.Out != &out {
		t.Fatal("nil cmd 应保持 stdout")
	}
	if got := progressWriter(nil, ios); got != &out {
		t.Fatal("nil cmd 的 progressWriter 应为 stdout")
	}
}

// TestPrintTransferStats_NilSafeAndJSON 锁定统计输出的唯一入口：
// stats 为 nil（未采集）不输出；`--json` 输出可解析的 `{"stats": …}` 到 **stdout**。
//
// 回归（2026-12-11）：`runRecursiveDownload` 的统计打印在重构中丢失 ⇒ `download -r --json`
// 的 stdout 完全为空，脚本 `json.load` 报 `Expecting value: line 1 column 1`。
func TestPrintTransferStats_NilSafeAndJSON(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	cmd.Flags().Bool("json", false, "")
	if err := cmd.Flags().Set("json", "true"); err != nil {
		t.Fatalf("set json: %v", err)
	}
	var out, errOut bytes.Buffer
	ios := cli.IOStreams{Out: &out, ErrOut: &errOut}
	printTransferStats(cmd, ios, nil)
	if out.Len() != 0 {
		t.Fatalf("nil stats 不应输出：%q", out.String())
	}
	st := NewTransferStats()
	st.AddFile("a.txt", 1, time.Millisecond)
	st.Finalize()
	printTransferStats(cmd, ios, st)
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("stats JSON 不可解析：%v\n%s", err, out.String())
	}
	if _, ok := doc["stats"]; !ok {
		t.Fatalf("应含 stats 字段：%v", doc)
	}
	if errOut.Len() != 0 {
		t.Fatalf("统计不应写 stderr：%q", errOut.String())
	}
}

// TestNewProgressPrinterFor_JSONToStderr 锁定**字节进度渲染器**也遵守 `--json` 纯净契约：
// 单文件 `download --json` 首行此前是 `下载 100.0% (6 B/6 B)` ⇒ `json.load` 失败（真机 2026-12-11）。
func TestNewProgressPrinterFor_JSONToStderr(t *testing.T) {
	t.Parallel()
	cmd := &cobra.Command{}
	cmd.Flags().Bool("json", false, "")
	if err := cmd.Flags().Set("json", "true"); err != nil {
		t.Fatalf("set json: %v", err)
	}
	var out, errOut bytes.Buffer
	ios := cli.IOStreams{Out: &out, ErrOut: &errOut}
	pr := newProgressPrinterFor(cmd, ios)
	pr.Report("下载 x", 100, 100)
	if out.Len() != 0 {
		t.Fatalf("--json 时进度不得写 stdout：%q", out.String())
	}
	if errOut.Len() == 0 {
		t.Fatal("--json 时进度应写 stderr")
	}
	// 非 --json：仍写 stdout。
	plain := &cobra.Command{}
	plain.Flags().Bool("json", false, "")
	pr2 := newProgressPrinterFor(plain, ios)
	pr2.Report("下载 y", 50, 100)
	if out.Len() == 0 {
		t.Fatal("非 --json 时进度应写 stdout")
	}
}
