// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package clienttest_test

import (
	"archive/tar"
	"bytes"
	"io"
	"testing"

	"github.com/cocomhub/sproxy/pkg/client/clienttest"
)

// TestVolumeExportTar_Shape 钉住夹具形状（它就是导出归档格式的契约样本）：
// 第一条是 user/a.txt 内容 "hello"，最后一条是 manifest.json 且可解析出卷名。
func TestVolumeExportTar_Shape(t *testing.T) {
	t.Parallel()
	raw := clienttest.VolumeExportTar(t)

	tr := tar.NewReader(bytes.NewReader(raw))
	var names []string
	var firstBody, lastBody string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("读 tar: %v", err)
		}
		body, _ := io.ReadAll(tr)
		names = append(names, hdr.Name)
		if len(names) == 1 {
			firstBody = string(body)
		}
		lastBody = string(body)
	}
	if len(names) != 2 || names[0] != "user/a.txt" || names[1] != "manifest.json" {
		t.Fatalf("条目 = %v，want [user/a.txt manifest.json]（manifest 必须在末尾）", names)
	}
	if firstBody != "hello" {
		t.Fatalf("user/a.txt 内容 = %q", firstBody)
	}
	if !bytes.Contains([]byte(lastBody), []byte(`"volume":"disk2"`)) {
		t.Fatalf("manifest 内容 = %q", lastBody)
	}
}
