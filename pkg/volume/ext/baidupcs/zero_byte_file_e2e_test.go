// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package baidupcs

// zero_byte_file_e2e_test.go 真实网盘验证 0 字节文件完整常规语义：
// Put（专用 precreate+create 链路）→ Stat/List → Get（空流）→ 覆盖写（空↔非空）→
// Copy/Move → Delete；并覆盖 StorageFS 写/读/区间空读与 libraryAdapter 直接空文件上传。
//
// 运行（WSL，凭据只能运行期传入/读取，不得入库）：
//
//	BAIDUPCS_E2E_DRIVE_ROOT=<已存在的网盘目录>
//	BAIDUPCS_E2E_BDUSS=<凭据>  # 可选：未设时回退读 ~/.config/BaiduPCS-Go/pcs_config.json
//	cd pkg/volume/ext/baidupcs && GOWORK=off go test -tags=e2e -run TestE2E_BaidupcsZeroByteFile -count=1 -v

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

func e2eZeroBDUSS(t *testing.T) string {
	t.Helper()
	if v := strings.TrimSpace(os.Getenv("BAIDUPCS_E2E_BDUSS")); v != "" {
		return v
	}
	return e2eBDUSSFromConfig(t)
}

func assertZeroMeta(t *testing.T, meta *ObjectMeta) {
	t.Helper()
	if meta == nil || meta.Size != 0 || meta.IsDir {
		t.Fatalf("期望非目录 0 字节文件，got %+v", meta)
	}
	if meta.ETag != "" && !strings.EqualFold(meta.ETag, emptyContentMD5) {
		t.Fatalf("空文件 ETag 应为空内容 MD5，got %q", meta.ETag)
	}
}

func assertEmptyRead(t *testing.T, s *Storage, ctx context.Context, key string) {
	t.Helper()
	rc, meta, err := s.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get(%s): %v", key, err)
	}
	defer rc.Close()
	assertZeroMeta(t, meta)
	data, rerr := io.ReadAll(rc)
	if rerr != nil || len(data) != 0 {
		t.Fatalf("读空文件 %s: len=%d err=%v", key, len(data), rerr)
	}
}

// TestE2E_BaidupcsZeroByteFile 真实网盘空文件全流程（正例落真实副作用：远端真 0 字节对象）。
func TestE2E_BaidupcsZeroByteFile(t *testing.T) {
	t.Parallel()
	bduss := e2eZeroBDUSS(t)
	if strings.TrimSpace(bduss) == "" {
		t.Skip("无百度凭据")
	}
	root := e2eDriveRoot(t) // 未设置 BAIDUPCS_E2E_DRIVE_ROOT ⇒ Skip
	binPath, binOK := e2eBinaryAvailable()
	if !binOK {
		t.Skip("BaiduPCS-Go 二进制不在 PATH")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	s, err := NewStorage(StorageConfig{
		Root: root, TempDir: t.TempDir(), BDUSS: bduss, BinaryPath: binPath, Logger: testLogger(),
	})
	if err != nil {
		t.Fatalf("NewStorage: %v", err)
	}
	ts := time.Now().UnixNano()
	name := fmt.Sprintf("sproxy-e2e-zero-%d.bin", ts)
	copyName := name + ".copy"
	moveName := name + ".moved"
	fsName := name + ".fs"
	libName := name + ".lib"
	t.Cleanup(func() {
		// 清理本次测试创建的远端对象（均为本次唯一前缀）。
		for _, k := range []string{name, copyName, moveName, fsName, libName} {
			_ = s.Delete(context.Background(), k)
		}
	})

	// 1) Put 0 字节 → 远端真 0 字节对象（size=0 / md5=空内容 MD5）。
	meta, err := s.Put(ctx, name, bytes.NewReader(nil))
	if err != nil {
		t.Fatalf("Put 空文件: %v", err)
	}
	assertZeroMeta(t, meta)
	st, err := s.Stat(ctx, name)
	if err != nil {
		t.Fatalf("Stat 空文件: %v", err)
	}
	assertZeroMeta(t, st)
	listed, err := s.List(ctx, "")
	if err != nil {
		t.Fatalf("List 根目录: %v", err)
	}
	foundList := false
	for _, m := range listed {
		if m.Key == name {
			foundList = true
			assertZeroMeta(t, &m)
		}
	}
	if !foundList {
		t.Fatalf("List 未包含空文件 %s", name)
	}
	assertEmptyRead(t, s, ctx, name)
	rg, err := s.GetRange(ctx, name, 0, 0)
	if err != nil {
		t.Fatalf("GetRange(0,0): %v", err)
	}
	rdata, rerr := io.ReadAll(rg)
	_ = rg.Close()
	if rerr != nil || len(rdata) != 0 {
		t.Fatalf("GetRange 空区间: len=%d err=%v", len(rdata), rerr)
	}

	// 2) 覆盖写：空 → 非空 → 空（必须真实替换）；重复写空幂等。
	if _, err := s.Put(ctx, name, strings.NewReader("non-empty-payload")); err != nil {
		t.Fatalf("覆盖为非空: %v", err)
	}
	rc, m2, err := s.Get(ctx, name)
	if err != nil || m2 == nil || m2.Size != int64(len("non-empty-payload")) {
		t.Fatalf("读覆盖后文件: meta=%+v err=%v", m2, err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != "non-empty-payload" {
		t.Fatalf("覆盖内容不符: %q", got)
	}
	if _, err := s.Put(ctx, name, bytes.NewReader(nil)); err != nil {
		t.Fatalf("非空覆盖为空: %v", err)
	}
	assertEmptyRead(t, s, ctx, name)
	if _, err := s.Put(ctx, name, bytes.NewReader(nil)); err != nil {
		t.Fatalf("重复写空: %v", err)
	}
	assertEmptyRead(t, s, ctx, name)

	// 3) Copy / Move / Delete 常规操作对 0 字节成立。
	if _, err := s.Copy(ctx, name, copyName); err != nil {
		t.Fatalf("Copy 空文件: %v", err)
	}
	assertEmptyRead(t, s, ctx, copyName)
	if _, err := s.Move(ctx, copyName, moveName); err != nil {
		t.Fatalf("Move 空文件: %v", err)
	}
	assertEmptyRead(t, s, ctx, moveName)
	if err := s.Delete(ctx, moveName); err != nil {
		t.Fatalf("Delete 空文件: %v", err)
	}
	if _, err := s.Stat(ctx, moveName); err == nil {
		t.Fatalf("删除后 Stat 仍存在")
	}

	// 4) StorageFS：WriteFile(0B)/Stat/ListDir/OpenRead/OpenRangeRead 一致。
	fs, err := NewStorageFS(s, t.TempDir())
	if err != nil {
		t.Fatalf("NewStorageFS: %v", err)
	}
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, fsName, bytes.NewReader(nil), 0, 0); err != nil {
		t.Fatalf("StorageFS.WriteFile(0): %v", err)
	}
	entry, err := fs.Stat(ctx, fsName)
	if err != nil || entry == nil || entry.Size != 0 || entry.IsDir {
		t.Fatalf("StorageFS.Stat: entry=%+v err=%v", entry, err)
	}
	orc, err := fs.OpenRead(ctx, fsName)
	if err != nil {
		t.Fatalf("StorageFS.OpenRead: %v", err)
	}
	ob, _ := io.ReadAll(orc)
	_ = orc.Close()
	if len(ob) != 0 {
		t.Fatalf("StorageFS.OpenRead 空文件内容 len=%d", len(ob))
	}
	orng, err := fs.OpenRangeRead(ctx, fsName, 0, 0)
	if err != nil {
		t.Fatalf("StorageFS.OpenRangeRead(0,0): %v", err)
	}
	orb, _ := io.ReadAll(orng)
	_ = orng.Close()
	if len(orb) != 0 {
		t.Fatalf("StorageFS.OpenRangeRead 空区间 len=%d", len(orb))
	}
	ents, err := fs.ListDir(ctx, "")
	if err != nil {
		t.Fatalf("StorageFS.ListDir: %v", err)
	}
	foundFS := false
	for _, e := range ents {
		if e.Path == fsName || e.Name == fsName {
			foundFS = true
			if e.Size != 0 || e.IsDir {
				t.Fatalf("StorageFS.ListDir 空文件条目错: %+v", e)
			}
		}
	}
	if !foundFS {
		t.Fatalf("StorageFS.ListDir 未包含 %s", fsName)
	}
	md5Ents, err := fs.ListDirWithMD5(ctx, "")
	if err != nil {
		t.Fatalf("StorageFS.ListDirWithMD5: %v", err)
	}
	foundMD5 := false
	for _, e := range md5Ents {
		if e.Path == fsName || e.Name == fsName {
			foundMD5 = true
			if e.Size != 0 || e.IsDir {
				t.Fatalf("ListDirWithMD5 空文件条目错: %+v", e)
			}
		}
	}
	if !foundMD5 {
		t.Fatalf("StorageFS.ListDirWithMD5 未包含 %s", fsName)
	}
	if u, ok, derr := fs.DirectURL(ctx, fsName); derr != nil {
		t.Fatalf("StorageFS.DirectURL 空文件: %v", derr)
	} else {
		t.Logf("空文件 DirectURL ok=%v url_len=%d", ok, len(u))
	}
	if err := fs.Delete(ctx, fsName); err != nil {
		t.Fatalf("StorageFS.Delete: %v", err)
	}

	// 5) libraryAdapter 直接上传本地 0 字节文件（不经 CLI）。
	pcs, cerr := NewClient(bduss, "")
	if cerr != nil {
		t.Fatalf("NewClient: %v", cerr)
	}
	lib := newLibraryAdapter(pcs, testLogger())
	emptyLocal := filepath.Join(t.TempDir(), "empty.bin")
	if werr := os.WriteFile(emptyLocal, nil, 0o600); werr != nil {
		t.Fatal(werr)
	}
	remotePath, rerr := s.remotePath(libName)
	if rerr != nil {
		t.Fatalf("remotePath: %v", rerr)
	}
	if uerr := lib.Upload(ctx, emptyLocal, remotePath, true); uerr != nil {
		t.Fatalf("libraryAdapter.Upload 空文件: %v", uerr)
	}
	assertEmptyRead(t, s, ctx, libName)
}
