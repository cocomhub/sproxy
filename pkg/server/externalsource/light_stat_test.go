// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package externalsource

import (
	"context"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// lightMetaFS 模拟 secretdata/trusted：实现 ChecksumProvider（热字段）与 meta.Provider。
type lightMetaFS struct {
	syncpkg.FS
	metaCalls int
}

func (f *lightMetaFS) ChecksumAndSize(context.Context, string) (string, int64, error) {
	return "hot", 3, nil
}

func (f *lightMetaFS) FileMeta(context.Context, string) (*meta.FileMeta, error) {
	f.metaCalls++
	return &meta.FileMeta{MTime: "2020-01-01T00:00:00Z", TotalSHA256: "cold"}, nil
}

// TestExternalSource_LightStatSkipsFullMeta 锁定轻量路径：ChecksumProvider 卷 + 条目已带
// mtime/sha256 ⇒ Stat/Checksum 不读整块 meta（真机 stat ~600ms 的来源）。
func TestExternalSource_LightStatSkipsFullMeta(t *testing.T) {
	t.Parallel()
	fsys := &lightMetaFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	want := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	e := &syncpkg.Entry{Size: 3, MTime: want.UnixNano(), Checksums: map[string]string{"sha256": "hot"}}
	src := NewExternalSource(fsys, "a.bin", e, false)

	st, err := src.Stat(context.Background())
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if !st.ModTime().Equal(want) {
		t.Fatalf("mtime=%s want %s（应使用条目的逻辑 mtime）", st.ModTime(), want)
	}
	if sum, ok := src.Checksum(context.Background()); !ok || sum != "hot" {
		t.Fatalf("Checksum=(%q,%v)，want (hot,true)", sum, ok)
	}
	if fsys.metaCalls != 0 {
		t.Fatalf("轻量路径不得读整块 meta，calls=%d", fsys.metaCalls)
	}
	// 分块路径同样应跳过整文件校验包装（否则每 chunk 读一次 meta）。
	if _, err := src.OpenChunk(context.Background()); err != nil {
		t.Fatalf("OpenChunk: %v", err)
	}
	if fsys.metaCalls != 0 {
		t.Fatalf("OpenChunk 不得读 meta，calls=%d", fsys.metaCalls)
	}

	// 条目无 mtime ⇒ 回落 meta（语义不变）。
	e0 := &syncpkg.Entry{Size: 3, Checksums: map[string]string{"sha256": "hot"}}
	src0 := NewExternalSource(fsys, "b.bin", e0, false)
	if _, err := src0.Stat(context.Background()); err != nil {
		t.Fatalf("Stat(zero mtime): %v", err)
	}
	if fsys.metaCalls != 1 {
		t.Fatalf("无 mtime 时应读一次 meta，calls=%d", fsys.metaCalls)
	}
}
