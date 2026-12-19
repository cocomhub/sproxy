// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sourceview

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestSource_NilSafe 锁定 nil Source 的 OpenRead 返回错误而非 panic。
func TestSource_NilSafe(t *testing.T) {
	t.Parallel()
	var s *Source
	if _, err := s.OpenRead(context.Background()); err == nil {
		t.Fatal("nil Source 的 OpenRead 必须报错")
	}
}

// TestSource_NoFSIsError 锁定「既无 Local 也无 FS」时**明确报错**（不静默返回空 reader）。
//
// 判据：静默返回空 reader 会让调用方写出 0 字节文件并当作成功 —— 数据损坏且无信号。
func TestSource_NoFSIsError(t *testing.T) {
	t.Parallel()
	s := &Source{Volume: "vol-x", Rel: "user/a.txt"}
	rc, err := s.OpenRead(context.Background())
	if err == nil {
		t.Fatal("缺少 FS 时必须报错")
	}
	if rc != nil {
		t.Fatalf("报错时不得返回 reader, got %v", rc)
	}
}

// fsWithoutRange hides LocalFS's optional RangeReader so OpenRangeRead exercises the
// OpenRead + Seek fallback path.
type fsWithoutRange struct{ syncpkg.FS }

func TestSource_OpenRangeReadFallbackSeek(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	data := []byte("0123456789abcdef")
	if err := os.WriteFile(filepath.Join(dir, "f.bin"), data, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	s := &Source{FS: fsWithoutRange{syncpkg.NewLocalFS(dir, nil)}, Key: "f.bin", Size: int64(len(data))}
	rc, err := s.OpenRangeRead(context.Background(), 3, 5)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, data[3:8]) {
		t.Fatalf("range = %q, want %q", got, data[3:8])
	}
}
