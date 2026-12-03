// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestDownload_Resume 验证断点文件路径落在 Layout.Tmp 下（用户硬约束：中间态只依赖本地 FS）。
// downloadViaDownloader 需要真实 pcs 获取直链，此处验证布局与断点文件命名契约。
func TestDownload_Resume_Path(t *testing.T) {
	t.Parallel()
	layout, err := NewLayout(t.TempDir())
	if err != nil {
		t.Fatalf("NewLayout: %v", err)
	}
	key := layout.SanitizeKey("/baidu/dir/f.txt")
	if key == "" {
		t.Fatal("SanitizeKey 不应为空")
	}
	// 断点文件应在 Layout.Tmp 下（<tmp>/<key>.download）。
	resumePath := filepath.Join(layout.Tmp, key+".download")
	if filepath.Dir(resumePath) != layout.Tmp {
		t.Fatalf("断点路径不在 Tmp 下: %q", resumePath)
	}
	if _, statErr := os.Stat(layout.Tmp); statErr != nil {
		t.Fatalf("Tmp 目录不存在: %v", statErr)
	}
}

// TestDownload_NoClient 库兜底下载无 client 时返回错误（而非 panic）。
func TestDownload_NoClient(t *testing.T) {
	t.Parallel()
	a := newLibraryAdapter(nil, testLogger())
	if err := a.Download(t.Context(), "/baidu/f.txt", filepath.Join(t.TempDir(), "f.txt")); err == nil {
		t.Fatal("无 client 下载应报错")
	}
}

// syncErrWriter 是 Sync 必失败的 writer（模拟刷盘失败）。
type syncErrWriter struct{ called bool }

func (w *syncErrWriter) Sync() error {
	w.called = true
	return os.ErrPermission
}

// syncOKWriter 是 Sync 必然成功的 writer。
type syncOKWriter struct{ called bool }

func (w *syncOKWriter) Sync() error {
	w.called = true
	return nil
}

// TestSyncBeforeFinalize 锁「rename 之前必须刷盘，且刷盘失败必须上抛」。
//
// 背景（2026-12-01 后端错误审计）：`downloadViaDownloader` 在 `os.Rename(.part → 最终)`
// 之前是 `_ = writer.Sync()` —— **刷盘失败被静默忽略**。后果：`Rename` 把一个
// **未刷盘**的文件提升为最终文件 ⇒ 崩溃/掉电后内容缺失，而上层已当成下载成功。
// 这是数据完整性问题，不是可忽略的噪音。
func TestSyncBeforeFinalize(t *testing.T) {
	t.Parallel()

	t.Run("Sync 失败必须报错且不得静默通过", func(t *testing.T) {
		t.Parallel()
		w := &syncErrWriter{}
		err := syncBeforeFinalize(w, "/baidu/dir/f.bin")
		if err == nil {
			t.Fatal("Sync 失败时必须返回错误（否则 rename 会把未刷盘文件提升为最终文件）")
		}
		if !w.called {
			t.Fatal("Sync 必须被调用")
		}
		if !errors.Is(err, os.ErrPermission) {
			t.Fatalf("错误应包装原始原因（errors.Is os.ErrPermission），got %v", err)
		}
	})

	t.Run("Sync 成功返回 nil", func(t *testing.T) {
		t.Parallel()
		w := &syncOKWriter{}
		if err := syncBeforeFinalize(w, "/baidu/dir/f.bin"); err != nil {
			t.Fatalf("Sync 成功不应报错: %v", err)
		}
		if !w.called {
			t.Fatal("Sync 必须被调用")
		}
	})

	t.Run("nil writer 明确报错（不 panic）", func(t *testing.T) {
		t.Parallel()
		if err := syncBeforeFinalize(nil, "/baidu/dir/f.bin"); err == nil {
			t.Fatal("nil writer 应报错")
		}
	})
}
