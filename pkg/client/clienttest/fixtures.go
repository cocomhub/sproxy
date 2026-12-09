// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package clienttest 提供 `pkg/client` 侧测试夹具（只依赖标准库）。
//
// 为什么单独成包（2026-12-09 收敛）：卷导出归档（`tar` + 尾部 `manifest.json`）的最小
// 合法样本在 `pkg/client/volume_export_test.go` 与 `cmd/sclient/backup_test.go` 里各写
// **一份逐字相同的构造**（相似度 0.97）—— 归档格式属于同一份契约，双份维护会在只改
// 一处时让 CLI 侧静默用旧格式验证。
package clienttest

import (
	"archive/tar"
	"bytes"
	"testing"
)

// VolumeExportTar 返回最小合法卷导出归档：`user/a.txt`（内容 "hello"）+ 末尾 `manifest.json`
// （声明卷名与文件清单）。
//
// 结构即契约：manifest 必须在**末尾**（流式导出先写内容、后写清单），体积与条目名
// 被两侧断言直接引用。
func VolumeExportTar(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	hdr := &tar.Header{Name: "user/a.txt", Mode: 0o644, Size: 5}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("写 tar 头失败: %v", err)
	}
	if _, err := tw.Write([]byte("hello")); err != nil {
		t.Fatalf("写 tar 内容失败: %v", err)
	}
	manifest := []byte(`{"volume":"disk2","files":[{"path":"user/a.txt","size":5}]}`)
	mhdr := &tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(manifest))}
	if err := tw.WriteHeader(mhdr); err != nil {
		t.Fatalf("写 manifest 头失败: %v", err)
	}
	if _, err := tw.Write(manifest); err != nil {
		t.Fatalf("写 manifest 内容失败: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	return buf.Bytes()
}
