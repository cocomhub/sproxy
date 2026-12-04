// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// empty_file_test.go 钉住「零字节文件的失败语义」（2026-12-04 真机实测发现）。
//
// 现象：上传 0 字节文件 ⇒ 内部错误 `shardseal: 空文件不可分块（size=0）` 冒泡成
// HTTP 500「保存文件失败」（误导：这不是服务器故障，是卷能力边界）。
//
// 契约：提前 fail-fast 返回 `ErrEmptyFileUnsupported`（准确哨兵 + 可读文案），
// 上游日志据此给出可执行指引。完整支持需改 写/读/加载 三处加密核心，单独排期。

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestWriteFile_EmptyFileReturnsSentinel 零字节文件必须返回准确哨兵（而非内部 shardseal 错误）。
func TestWriteFile_EmptyFileReturnsSentinel(t *testing.T) {
	t.Parallel()
	inner := mkLocalFS(t, "backing-empty2")
	fsVC, err := NewFS(inner, Options{
		Secret:    []byte("test-secret-key-444"),
		Algorithm: testAlgo,
		Block:     shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128},
		TempDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	wErr := fsVC.WriteFile(context.Background(), syncpkg.LogicalKey{}, "empty.bin", bytes.NewReader(nil), 0, 0)
	if wErr == nil {
		t.Fatal("零字节文件应 fail-fast（当前能力边界）")
	}
	if !errors.Is(wErr, ErrEmptyFileUnsupported) {
		t.Fatalf("应返回 ErrEmptyFileUnsupported（上游据此给准确指引）, got %v", wErr)
	}
}

// TestWriteFile_EmptyFileMessageReadable 文案必须让运维知道「是卷能力边界」而不是「服务坏了」。
func TestWriteFile_EmptyFileMessageReadable(t *testing.T) {
	t.Parallel()
	msg := ErrEmptyFileUnsupported.Error()
	if !bytes.Contains([]byte(msg), []byte("不支持零字节文件")) {
		t.Fatalf("文案应明确「不支持零字节文件」, got %q", msg)
	}
}
