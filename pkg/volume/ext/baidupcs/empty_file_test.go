// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// zeroCapableAdapter 在 fakeStorageAdapter 之上补齐可选「空文件创建能力」，
// 并记录 Upload/Download/CreateEmpty 次数，验证 Storage 0 字节路径确实走专用能力、
// 且读空文件不触发 Download。
type zeroCapableAdapter struct {
	*fakeStorageAdapter
	createCalls   atomic.Int32
	uploadCalls   atomic.Int32
	downloadCalls atomic.Int32
}

func newZeroCapableAdapter() *zeroCapableAdapter {
	return &zeroCapableAdapter{fakeStorageAdapter: newFakeStorageAdapter()}
}

func (z *zeroCapableAdapter) CreateEmpty(_ context.Context, remotePath string, overwrite bool) error {
	z.createCalls.Add(1)
	z.mu.Lock()
	defer z.mu.Unlock()
	if _, exists := z.files[remotePath]; exists && !overwrite {
		return errAlreadyExists
	}
	z.files[remotePath] = ""
	z.markDirs(remotePath)
	return nil
}

func (z *zeroCapableAdapter) Upload(ctx context.Context, localPath, targetPath string, overwrite bool) error {
	z.uploadCalls.Add(1)
	return z.fakeStorageAdapter.Upload(ctx, localPath, targetPath, overwrite)
}

func (z *zeroCapableAdapter) Download(ctx context.Context, remotePath, localPath string) error {
	z.downloadCalls.Add(1)
	return z.fakeStorageAdapter.Download(ctx, remotePath, localPath)
}

var _ zeroByteCreator = (*zeroCapableAdapter)(nil)

// TestStorage_ZeroByteLifecycle 锁定 0 字节文件常规语义：
// 写（专用创建器、不经普通 Upload）→ Stat/List（size=0、ETag=空内容 MD5）→ Get（空流，不调用
// Download）→ 0 长度区间读 → 覆盖写（非空 → 空）→ 重复写空幂等（不重复创建）→ Copy/Move/Delete。
func TestStorage_ZeroByteLifecycle(t *testing.T) {
	t.Parallel()
	ad := newZeroCapableAdapter()
	s := newTestStorage(t, ad)
	ctx := t.Context()

	meta, perr := s.Put(ctx, "dir/empty.bin", strings.NewReader(""))
	if perr != nil {
		t.Fatalf("Put 空文件: %v", perr)
	}
	if meta == nil || meta.Size != 0 || !strings.EqualFold(meta.ETag, emptyContentMD5) {
		t.Fatalf("空文件 meta 错: %+v", meta)
	}
	if ad.createCalls.Load() != 1 || ad.uploadCalls.Load() != 0 {
		t.Fatalf("空文件应走 CreateEmpty 而非普通 Upload: create=%d upload=%d",
			ad.createCalls.Load(), ad.uploadCalls.Load())
	}

	st, serr := s.Stat(ctx, "dir/empty.bin")
	if serr != nil || st == nil || st.Size != 0 || st.IsDir || !strings.EqualFold(st.ETag, emptyContentMD5) {
		t.Fatalf("Stat = %+v, err=%v", st, serr)
	}
	listed, lerr := s.List(ctx, "dir")
	if lerr != nil {
		t.Fatalf("List: %v", lerr)
	}
	found := false
	for _, m := range listed {
		if m.Key == "dir/empty.bin" {
			found = true
			if m.Size != 0 || !strings.EqualFold(m.ETag, emptyContentMD5) {
				t.Fatalf("List 空文件条目错: %+v", m)
			}
		}
	}
	if !found {
		t.Fatalf("List 缺空文件: %+v", listed)
	}

	rc, gm, gerr := s.Get(ctx, "dir/empty.bin")
	if gerr != nil || gm == nil || gm.Size != 0 {
		t.Fatalf("Get 空文件: meta=%+v err=%v", gm, gerr)
	}
	data, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil || len(data) != 0 {
		t.Fatalf("Get 空文件内容应空: len=%d err=%v", len(data), rerr)
	}
	if ad.downloadCalls.Load() != 0 {
		t.Fatalf("空文件 Get 不应调用远端 Download: calls=%d", ad.downloadCalls.Load())
	}

	rg, rgerr := s.GetRange(ctx, "dir/empty.bin", 0, 0)
	if rgerr != nil {
		t.Fatalf("GetRange(0,0): %v", rgerr)
	}
	rdata, rerr := io.ReadAll(rg)
	_ = rg.Close()
	if rerr != nil || len(rdata) != 0 {
		t.Fatalf("GetRange 空区间应空: len=%d err=%v", len(rdata), rerr)
	}

	// 空 → 非空（普通 Upload）→ 空（CreateEmpty 覆盖）→ 再写空（ETag 命中直接幂等返回）。
	if _, err := s.Put(ctx, "dir/empty.bin", strings.NewReader("non-empty")); err != nil {
		t.Fatalf("覆盖为非空: %v", err)
	}
	if ad.uploadCalls.Load() != 1 {
		t.Fatalf("非空覆盖应走普通 Upload: upload=%d", ad.uploadCalls.Load())
	}
	if _, err := s.Put(ctx, "dir/empty.bin", strings.NewReader("")); err != nil {
		t.Fatalf("覆盖为空: %v", err)
	}
	if ad.createCalls.Load() != 2 {
		t.Fatalf("非空→空应再次调用 CreateEmpty: create=%d", ad.createCalls.Load())
	}
	if _, err := s.Put(ctx, "dir/empty.bin", strings.NewReader("")); err != nil {
		t.Fatalf("重复写空: %v", err)
	}
	if ad.createCalls.Load() != 2 {
		t.Fatalf("已是空文件时重复写空应幂等（不重复创建）: create=%d", ad.createCalls.Load())
	}

	// Copy / Move 保持 0 字节内容。
	if _, err := s.Copy(ctx, "dir/empty.bin", "dir/empty-copy.bin"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if _, err := s.Stat(ctx, "dir/empty-copy.bin"); err != nil {
		t.Fatalf("Copy 后 Stat: %v", err)
	}
	if _, err := s.Move(ctx, "dir/empty-copy.bin", "dir/empty-moved.bin"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	cm, err := s.Stat(ctx, "dir/empty-moved.bin")
	if err != nil || cm == nil || cm.Size != 0 {
		t.Fatalf("Move 后 Stat 空文件: meta=%+v err=%v", cm, err)
	}

	if err := s.Delete(ctx, "dir/empty-moved.bin"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := s.Stat(ctx, "dir/empty-moved.bin"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("删除后 Stat 应 ErrNotFound，got %v", err)
	}
}

// zeroFallbackAdapter 实现 libraryFallback + zeroByteCreator，用于验证 binaryAdapter
// 对 0 字节文件不调用 CLI（上游 CLI WalkDir 会跳过空文件）而走库空文件创建。
type zeroFallbackAdapter struct {
	fakeStorageAdapter
	createCalls atomic.Int32
}

func (z *zeroFallbackAdapter) CreateEmpty(_ context.Context, remotePath string, overwrite bool) error {
	z.createCalls.Add(1)
	z.mu.Lock()
	defer z.mu.Unlock()
	if _, ok := z.files[remotePath]; ok && !overwrite {
		return errAlreadyExists
	}
	z.files[remotePath] = ""
	z.markDirs(remotePath)
	return nil
}

func TestBinaryAdapter_UploadZeroByte_UsesCreatorOrUnsupported(t *testing.T) {
	t.Parallel()
	empty := filepath.Join(t.TempDir(), "empty.bin")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fb := &zeroFallbackAdapter{}
	fb.files = make(map[string]string)
	fb.dirs = make(map[string]struct{})
	ba := newBinaryAdapter(AdapterConfig{Logger: testLogger(), Fallback: fb})
	cliCalled := false
	ba.run = func(context.Context, ...string) (bool, error) {
		cliCalled = true
		return false, errors.New("CLI 不应被调用")
	}
	if err := ba.Upload(t.Context(), empty, "/root/empty.bin", true); err != nil {
		t.Fatalf("binaryAdapter 空文件上传: %v", err)
	}
	if cliCalled || fb.createCalls.Load() != 1 {
		t.Fatalf("应走库 CreateEmpty 且不调 CLI: cli=%v create=%d", cliCalled, fb.createCalls.Load())
	}

	// 无库兜底（binary-only）⇒ 明确 ErrUnsupported（不静默成功）。
	baNoFB := newBinaryAdapter(AdapterConfig{Logger: testLogger()})
	baNoFB.run = func(context.Context, ...string) (bool, error) { return false, errors.New("no") }
	err := baNoFB.Upload(t.Context(), empty, "/root/empty.bin", true)
	if !errors.Is(err, ErrUnsupported) || !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("binary-only 空文件应同时为 baidupcs/sync ErrUnsupported（上层映射 400），got %v", err)
	}
}

// TestStorage_PutDeferredZeroByte_VerifyMany 锁定 0 字节文件的延迟批量校验路径：
// PutDeferred 只写不检 → VerifyMany 按文件级 md5 判定 OK 且 MD5Converged=true。
func TestStorage_PutDeferredZeroByte_VerifyMany(t *testing.T) {
	t.Parallel()
	ad := newZeroCapableAdapter()
	s := newTestStorage(t, ad)
	ctx := t.Context()
	local := filepath.Join(t.TempDir(), "empty.bin")
	if err := os.WriteFile(local, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.PutDeferred(ctx, "dir/empty.bin", local, 0, &PutHints{DeferVerify: true}); err != nil {
		t.Fatalf("PutDeferred 0B: %v", err)
	}
	if ad.createCalls.Load() != 1 || ad.uploadCalls.Load() != 0 {
		t.Fatalf("PutDeferred 0B 应走 CreateEmpty: create=%d upload=%d", ad.createCalls.Load(), ad.uploadCalls.Load())
	}
	results := s.VerifyMany(ctx, []syncpkg.VerifyItem{{Key: "dir/empty.bin", Size: 0, MD5: emptyContentMD5}})
	if len(results) != 1 || results[0].State != syncpkg.VerifyOK || !results[0].MD5Converged {
		t.Fatalf("VerifyMany 0B 应 OK/MD5Converged: %+v", results)
	}
}
