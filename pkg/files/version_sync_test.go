// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"errors"
	"io"
	"testing"
)

type syncFailWriter struct{ err error }

func (w syncFailWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w syncFailWriter) Sync() error                 { return w.err }

type syncOKWriter struct{}

func (syncOKWriter) Write(p []byte) (int, error) { return len(p), nil }
func (syncOKWriter) Sync() error                 { return nil }

// TestSyncVersionOutput_PropagatesCause 钉住版本文件 Sync 失败必须返回真实原因；
// 旧实现把上一步 io.Copy 的 nil err 包装进 %w，错误链/日志丢失 Sync 失败原因。
func TestSyncVersionOutput_PropagatesCause(t *testing.T) {
	t.Parallel()
	boom := errors.New("disk sync failed")
	if err := syncVersionOutput(syncFailWriter{err: boom}); !errors.Is(err, boom) {
		t.Fatalf("Sync 失败原因丢失: %v", err)
	}
	if err := syncVersionOutput(syncOKWriter{}); err != nil {
		t.Fatalf("Sync 成功应返回 nil: %v", err)
	}
	var plain io.Writer = nopWriter{}
	if err := syncVersionOutput(plain); err != nil {
		t.Fatalf("无 Sync 能力应视为成功: %v", err)
	}
}

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }
