// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/cmd/sclient/internal/clientfactory"
	"github.com/cocomhub/sproxy/cmd/sclient/internal/state"
	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/cocomhub/sproxy/pkg/client"
)

// TestDownload_NoOutputUsesResolvedLocalPath 锁定「`--output` 省略」时的本地落点解析：
// 旧代码用原始 outputPath（空串）⇒ 打印「文件已下载到: 」且 `--with-meta` 侧车写到
// `./.spxmeta.json`（真机复现）。
//
// 用 t.Chdir（全局工作目录）⇒ 不标 t.Parallel（archcheck 对 t.Chdir 有豁免）。
func TestDownload_NoOutputUsesResolvedLocalPath(t *testing.T) {
	body := []byte("abc")
	sum := sha256.Sum256(body)
	hexSum := hex.EncodeToString(sum[:])
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/files/stat"):
			w.Header().Set("X-File-Size", fmt.Sprintf("%d", len(body)))
			w.Header().Set("X-File-Checksum", hexSum)
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(r.URL.Path, "/download"):
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("X-File-Checksum", hexSum)
			w.Header().Set("ETag", `"`+hexSum+`"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
		case strings.HasPrefix(r.URL.Path, "/api/files/meta"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"extra":{"x_test":"1"},"size":3}`))
		default:
			http.Error(w, "unexpected: "+r.URL.Path, http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)

	dir := t.TempDir()
	t.Chdir(dir)

	svc := client.NewFileClient(ts.URL)
	factory := clientfactory.NewMock(svc, nil)
	st := &state.State{CurrentDir: ""}
	var out, errOut strings.Builder
	cmd := NewCmdDownload(factory, cli.IOStreams{Out: &out, ErrOut: &errOut}, st)
	cmd.SetArgs([]string{"sub/a.bin", "--with-meta"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("download: %v（stderr=%s）", err, errOut.String())
	}
	local := filepath.Join(dir, "sub", "a.bin")
	if b, rerr := os.ReadFile(local); rerr != nil || string(b) != "abc" {
		t.Fatalf("本地文件落点应为 sub/a.bin：%v %q", rerr, b)
	}
	// 输出必须显示**解析后**的落点（不是空串）。
	if !strings.Contains(out.String(), "文件已下载到: ") || strings.Contains(out.String(), "文件已下载到: \n") {
		t.Fatalf("输出应显示解析后的落点：%q", out.String())
	}
	if !strings.Contains(out.String(), filepath.Join("sub", "a.bin")) {
		t.Fatalf("输出应含 sub/a.bin：%q", out.String())
	}
	// 侧车必须落在同目录 `sub/a.bin.spxmeta.json`（不是 `./.spxmeta.json`）。
	if _, serr := os.Stat(local + ".spxmeta.json"); serr != nil {
		t.Fatalf("侧车应在 sub/a.bin.spxmeta.json：%v", serr)
	}
	if _, serr := os.Stat(filepath.Join(dir, ".spxmeta.json")); serr == nil {
		t.Fatal("不应写到 cwd 根 .spxmeta.json")
	}
}
