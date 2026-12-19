// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// empty_file_test.go 锚定零字节文件的**仅 meta 落盘**语义（2026-12-19）：
// 普通文件系统应支持 0 字节文件；加密卷不再以「加密分块要求 size>0」拒绝，
// 而是写入合法 Meta（Original.Size=0、无分块/blocklet），只上传 meta blob；
// 读路径返回空内容、checksum 为 SHA-256(empty)，重启加载/FileMeta/删除/覆盖均自洽。

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	filemeta "github.com/cocomhub/sproxy/pkg/files/meta"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

func emptyTestFS(t *testing.T, root string, opts Options) *SecretdataFS {
	t.Helper()
	opts.Secret = []byte("empty-test-secret-0123456789")
	if opts.Algorithm == "" {
		opts.Algorithm = testAlgo
	}
	if opts.TempDir == "" {
		opts.TempDir = t.TempDir()
	}
	if opts.Block.Mode == "" {
		opts.Block = shardseal.BlockPolicy{Mode: "random", Min: 64, Max: 128}
	}
	fs, err := NewFS(syncpkg.NewLocalFS(root, nil), opts)
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return fs
}

func readAllZero(t *testing.T, fs *SecretdataFS, rel string) []byte {
	t.Helper()
	rc, err := fs.OpenRead(context.Background(), rel)
	if err != nil {
		t.Fatalf("OpenRead(%s): %v", rel, err)
	}
	defer func() { _ = rc.Close() }()
	b, rerr := io.ReadAll(rc)
	if rerr != nil {
		t.Fatalf("ReadAll(%s): %v", rel, rerr)
	}
	return b
}

// TestWriteFile_EmptyFileSupported：0 字节可写/可读/可 stat/可列举/可校验 meta；
// 重启后仍可读；删除幂等；无数据分块（只落 meta blob）。
func TestWriteFile_EmptyFileSupported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	fs := emptyTestFS(t, root, Options{Algorithm: testAlgo})
	const rel = "dir/empty.bin"
	const mtime int64 = 1730000000123456789
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(nil), 0, mtime); err != nil {
		t.Fatalf("空文件写入应成功: %v", err)
	}
	emptySHA := shardseal.Hash256(nil)

	ent, err := fs.Stat(ctx, rel)
	if err != nil || ent == nil {
		t.Fatalf("空文件 Stat 应存在: ent=%v err=%v", ent, err)
	}
	if ent.Size != 0 || ent.IsDir {
		t.Fatalf("空文件 Stat 大小/类型不符: %+v", ent)
	}
	if ent.Checksum != emptySHA || ent.ChecksumType != "sha256" || ent.Checksums["sha256"] != emptySHA {
		t.Fatalf("空文件 checksum 应为空内容 SHA-256: %+v want=%s", ent, emptySHA)
	}
	if ent.MTime != mtime {
		t.Fatalf("空文件 mtime=%d want %d", ent.MTime, mtime)
	}

	list, lerr := fs.ListDir(ctx, "dir")
	if lerr != nil || len(list) != 1 || list[0].Name != "empty.bin" || list[0].Size != 0 || list[0].Checksum != emptySHA {
		t.Fatalf("空文件列举应带零大小与空内容 checksum: %+v err=%v", list, lerr)
	}
	if got := readAllZero(t, fs, rel); len(got) != 0 {
		t.Fatalf("空文件读取应返回 0 字节，实际 %d", len(got))
	}
	rc, rerr := fs.OpenRangeRead(ctx, rel, 0, 0)
	if rerr != nil {
		t.Fatalf("空文件 OpenRangeRead(0,0): %v", rerr)
	}
	rb, _ := io.ReadAll(rc)
	_ = rc.Close()
	if len(rb) != 0 {
		t.Fatalf("空文件区间读应返回 0 字节，实际 %d", len(rb))
	}

	fm, ferr := fs.FileMeta(ctx, rel)
	if ferr != nil || fm == nil {
		t.Fatalf("空文件 FileMeta: fm=%v err=%v", fm, ferr)
	}
	if fm.Size != 0 || len(fm.Chunks) != 0 || fm.TotalSHA256 != emptySHA {
		t.Fatalf("空文件 FileMeta 不符: size=%d chunks=%d sha=%q", fm.Size, len(fm.Chunks), fm.TotalSHA256)
	}
	if verr := filemeta.Validate(fm); verr != nil {
		t.Fatalf("空文件 FileMeta.Validate 应通过: %v", verr)
	}

	phys, ok := fs.TrueSize(rel)
	if !ok || phys <= 0 {
		t.Fatalf("空文件仍应有 meta blob 物理占用: phys=%d ok=%v", phys, ok)
	}
	if pf, pok := fs.PhysFootprint(rel); !pok || pf != phys {
		t.Fatalf("PhysFootprint 应与 TrueSize 同源: %d/%v vs %d", pf, pok, phys)
	}
	if bound := fs.PhysBound(0); bound < phys {
		t.Fatalf("空文件预占上界 %d 应覆盖实测 %d", bound, phys)
	}

	// 重启加载（同一底层根）：空 meta 必须通过 decryptFileMeta 校验并可读。
	fs2 := emptyTestFS(t, root, Options{Algorithm: testAlgo})
	ent2, eerr := fs2.Stat(ctx, rel)
	if eerr != nil || ent2 == nil || ent2.Size != 0 || ent2.Checksum != emptySHA {
		t.Fatalf("重启后空文件应可读: ent=%v err=%v", ent2, eerr)
	}
	if got := readAllZero(t, fs2, rel); len(got) != 0 {
		t.Fatalf("重启后空文件读取应 0 字节，实际 %d", len(got))
	}
	if fm2, err2 := fs2.FileMeta(ctx, rel); err2 != nil || filemeta.Validate(fm2) != nil || len(fm2.Chunks) != 0 {
		t.Fatalf("重启后 FileMeta 校验失败: fm=%+v err=%v", fm2, err2)
	}

	if derr := fs2.Delete(ctx, rel); derr != nil {
		t.Fatalf("删除空文件: %v", derr)
	}
	if ent3, _ := fs2.Stat(ctx, rel); ent3 != nil {
		t.Fatalf("删除后空文件不应存在: %+v", ent3)
	}
	if derr := fs2.Delete(ctx, rel); derr != nil {
		t.Fatalf("空文件重复删除应幂等: %v", derr)
	}
}

// TestWriteFile_EmptyOverwriteTransitions：空↔非空覆盖写（含 WriteIfAbsent）往返正确。
func TestWriteFile_EmptyOverwriteTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs := emptyTestFS(t, t.TempDir(), Options{Algorithm: testAlgo})
	const rel = "x.bin"
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(nil), 0, 0); err != nil {
		t.Fatalf("空文件写入: %v", err)
	}
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader([]byte("abc")), 3, 0); err != nil {
		t.Fatalf("空→非空覆盖写: %v", err)
	}
	if got := readAllZero(t, fs, rel); string(got) != "abc" {
		t.Fatalf("空→非空后内容=%q want abc", got)
	}
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, rel, bytes.NewReader(nil), 0, 0); err != nil {
		t.Fatalf("非空→空覆盖写: %v", err)
	}
	if got := readAllZero(t, fs, rel); len(got) != 0 {
		t.Fatalf("非空→空后内容应 0 字节，实际 %d", len(got))
	}
	created, err := fs.WriteIfAbsent(ctx, "new-empty.bin", bytes.NewReader(nil), 0, 0)
	if err != nil || !created {
		t.Fatalf("WriteIfAbsent 写入空文件: created=%v err=%v", created, err)
	}
	again, err := fs.WriteIfAbsent(ctx, "new-empty.bin", bytes.NewReader(nil), 0, 0)
	if err != nil || again {
		t.Fatalf("WriteIfAbsent 已存在空文件应返回 false,nil: created=%v err=%v", again, err)
	}
}
