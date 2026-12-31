// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

// pikpak_repair_link_test.go 钉住「账号区直链」构建契约（2026-12-07）：
// 解析分享 → 挑唯一文件（size 优先）→ 转存 → 取直链；**只删本次转存副本**（owned 不删）。

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/ext/pikpak"
)

type fakeRepairAPI struct {
	restored   []string
	deleted    []string
	purged     []string
	recycled   bool
	ownedRet   bool
	linkRet    string
	restoreErr error
	// fileSize 是替身返回的转存副本大小（0 ⇒ 默认 1073741824）。
	fileSize int64
	// listName 是替身转存文件夹内返回的文件名（空 ⇒ 默认 a.avi，与各用例目标一致）。
	listName string
}

func (f *fakeRepairAPI) RestoreShare(_ context.Context, _ string, fileIDs []string, _ string) (string, bool, error) {
	if f.restoreErr != nil {
		return "", false, f.restoreErr
	}
	f.restored = append(f.restored, fileIDs...)
	return "OWN1", f.ownedRet, nil
}

func (f *fakeRepairAPI) size() int64 {
	if f.fileSize > 0 {
		return f.fileSize
	}
	return 1073741824
}

func (f *fakeRepairAPI) List(context.Context, string) ([]pikpak.FileMeta, error) {
	name := f.listName
	if name == "" {
		name = "a.avi"
	}
	return []pikpak.FileMeta{{ID: "OWN1", Name: name, Kind: "drive#file", Size: f.size()}}, nil
}

func (f *fakeRepairAPI) ListRecursive(context.Context, string) ([]pikpak.FileMeta, error) {
	return nil, nil
}

func (f *fakeRepairAPI) FindByID(_ context.Context, id string) (*pikpak.FileMeta, error) {
	// RestoreShare 返回的是「Pack From Shared」文件夹 ⇒ 需要定位到内部真实文件。
	if id == "OWN1" {
		return &pikpak.FileMeta{ID: "OWN1", Name: "Pack From Shared", Kind: "drive#folder"}, nil
	}
	return &pikpak.FileMeta{ID: id, Name: "EXAMPLE-035.avi", Kind: "drive#file", Size: f.size()}, nil
}

func (f *fakeRepairAPI) DownloadLink(context.Context, string) (string, error) {
	if f.recycled {
		return "", fmt.Errorf("%w: file_in_recycle_bin", pikpak.ErrFileInRecycleBin)
	}
	return f.linkRet, nil
}

func (f *fakeRepairAPI) Delete(_ context.Context, ids []string) error {
	f.deleted = append(f.deleted, ids...)
	return nil
}

func (f *fakeRepairAPI) DeletePermanent(_ context.Context, ids []string) error {
	f.purged = append(f.purged, ids...)
	f.recycled = false
	return nil
}

func shareMeta(files ...pikpak.ShareFile) *pikpak.ShareMeta {
	return &pikpak.ShareMeta{ShareID: "SH1", Files: files}
}

func TestPikpakAccountLinker_RestoreLinkAndCleanup(t *testing.T) {
	t.Parallel()
	api := &fakeRepairAPI{linkRet: "https://dl.example/own", listName: "EXAMPLE-035.avi"}
	link, err := pikpakAccountLinker(api, func(context.Context, string) (*pikpak.ShareMeta, error) {
		return shareMeta(
			pikpak.ShareFile{ID: "F_other", Name: "dir/other.avi", Size: 111},
			pikpak.ShareFile{ID: "F_target", Name: "dir/EXAMPLE-035.avi", Size: 1073741824},
		), nil
	})(context.Background(), "https://mypikpak.com/s/ABC123",
		"EXAMPLE-035 …avi", 1073741824)
	if err != nil {
		t.Fatalf("accountLinker: %v", err)
	}
	if link.URL != "https://dl.example/own" {
		t.Fatalf("直链错误：%q", link.URL)
	}
	if len(api.restored) != 1 || api.restored[0] != "F_target" {
		t.Fatalf("应按 size 唯一命中转存 F_target，实际 %v", api.restored)
	}
	if link.Cleanup == nil {
		t.Fatal("非 owned ⇒ 必须提供清理函数")
	}
	if err := link.Cleanup(); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if len(api.deleted) != 0 {
		t.Fatalf("清理不得走软删（batchTrash 只进垃圾箱，仍占网盘配额）：%v", api.deleted)
	}
	if len(api.purged) != 1 || api.purged[0] != "OWN1" {
		t.Fatalf("清理必须**永久删除**本次转存副本 OWN1，实际 %v", api.purged)
	}
}

// TestPikpakAccountLinker_OwnedFileNotDeleted 文件本就在自有网盘（owned=true）⇒ 绝不删。
func TestPikpakAccountLinker_OwnedFileNotDeleted(t *testing.T) {
	t.Parallel()
	api := &fakeRepairAPI{linkRet: "https://dl.example/own", ownedRet: true}
	link, err := pikpakAccountLinker(api, func(context.Context, string) (*pikpak.ShareMeta, error) {
		return shareMeta(pikpak.ShareFile{ID: "F1", Name: "a.avi", Size: 10}), nil
	})(context.Background(), "https://mypikpak.com/s/ABC123", "a.avi", 0)
	if err != nil {
		t.Fatalf("accountLinker: %v", err)
	}
	if link.Cleanup != nil {
		t.Fatal("owned=true 不得提供清理函数（否则会删用户自己的源文件）")
	}
}

// TestPikpakAccountLinker_AmbiguousFails 分享内多个候选 ⇒ 报错（拒绝猜）。
func TestPikpakAccountLinker_AmbiguousFails(t *testing.T) {
	t.Parallel()
	api := &fakeRepairAPI{}
	_, err := pikpakAccountLinker(api, func(context.Context, string) (*pikpak.ShareMeta, error) {
		return shareMeta(
			pikpak.ShareFile{ID: "F1", Name: "a.avi", Size: 10},
			pikpak.ShareFile{ID: "F2", Name: "a.avi", Size: 10},
		), nil
	})(context.Background(), "https://mypikpak.com/s/ABC123", "a.avi", 0)
	if err == nil {
		t.Fatal("多命中必须报错")
	}
	if len(api.restored) != 0 {
		t.Fatal("候选不唯一时不得转存")
	}
}

// TestPikpakAccountLinker_PurgesRecycledCopyIdempotent 转存幂等命中**回收站副本** ⇒
// 永久删除后重转一次（真机 2026-12-07：此前修复的清理把副本移入回收站，再转存即命中它）。
func TestPikpakAccountLinker_PurgesRecycledCopyIdempotent(t *testing.T) {
	t.Parallel()
	api := &fakeRepairAPI{linkRet: "https://dl.example/own", recycled: true}
	link, err := pikpakAccountLinker(api, func(context.Context, string) (*pikpak.ShareMeta, error) {
		return shareMeta(pikpak.ShareFile{ID: "F1", Name: "a.avi", Size: 10}), nil
	})(context.Background(), "https://mypikpak.com/s/ABC123", "a.avi", 0)
	if err != nil {
		t.Fatalf("应自动清理回收站副本并重转成功：%v", err)
	}
	if len(api.purged) != 1 {
		t.Fatalf("应永久删除回收站副本一次，实际 %v", api.purged)
	}
	if len(api.restored) != 2 {
		t.Fatalf("应转存两次（首次 + 清理后重转），实际 %v", api.restored)
	}
	if link.URL != "https://dl.example/own" {
		t.Fatalf("直链错误：%q", link.URL)
	}
}

// TestPickShareFile_SizeMismatchNeverFallsBackToName 已知 size 且分享内**无同大小文件**时，
// 绝不能按名字回落到「另一个文件」——否则会白白转存一整份错文件（真机 2026-12-07：
// 记录源已被替换 ⇒ 转存了 1.9 GB / 4.6 GB 才发现长度不符）。
func TestPickShareFile_SizeMismatchNeverFallsBackToName(t *testing.T) {
	t.Parallel()
	meta := shareMeta(
		pikpak.ShareFile{ID: "F_wrong", Name: "dir/EXAMPLE-035.avi", Size: 1901338608},
	)
	_, err := pickShareFile(meta, "EXAMPLE-035.avi", 4630469861)
	if err == nil {
		t.Fatal("size 不匹配必须直接拒绝（不转存）")
	}
	if !strings.Contains(err.Error(), "大小") {
		t.Fatalf("错误应说明「没有同大小文件」：%v", err)
	}
}

// TestPickShareFile_MultipleSameSizeDisambiguatedByName 多个同大小候选 ⇒ 用名字收敛。
func TestPickShareFile_MultipleSameSizeDisambiguatedByName(t *testing.T) {
	t.Parallel()
	meta := shareMeta(
		pikpak.ShareFile{ID: "F_a", Name: "x/other.avi", Size: 100},
		pikpak.ShareFile{ID: "F_target", Name: "x/EXAMPLE-035.avi", Size: 100},
	)
	got, err := pickShareFile(meta, "EXAMPLE-035.avi", 100)
	if err != nil {
		t.Fatalf("同大小多命中应能用名字收敛：%v", err)
	}
	if got.ID != "F_target" {
		t.Fatalf("挑错文件：%s", got.ID)
	}
}

// TestPikpakAccountLinker_SizeMismatchSkipsTransfer 端到端：分享内无同大小文件 ⇒
// **不调用 RestoreShare**（零转存）且报错可判不适用。
func TestPikpakAccountLinker_SizeMismatchSkipsTransfer(t *testing.T) {
	t.Parallel()
	api := &fakeRepairAPI{linkRet: "https://dl.example/x"}
	_, err := pikpakAccountLinker(api, func(context.Context, string) (*pikpak.ShareMeta, error) {
		return shareMeta(pikpak.ShareFile{ID: "F_wrong", Name: "dir/EXAMPLE-035.avi", Size: 111}), nil
	})(context.Background(), "https://mypikpak.com/s/ABC123", "EXAMPLE-035.avi", 222)
	if err == nil {
		t.Fatal("size 不匹配必须报错")
	}
	if len(api.restored) != 0 {
		t.Fatalf("不得转存（实际 %v）", api.restored)
	}
}

// TestPikpakAccountLinker_RejectsSizeMismatchBeforeLink 转存副本比 meta 小（源被截断/替换）
// ⇒ 必须在**取直链之前**拒绝（否则只会拿到 416 反复重试，还白占转存配额）。
func TestPikpakAccountLinker_RejectsSizeMismatchBeforeLink(t *testing.T) {
	t.Parallel()
	// 分享声明 size=200 且**唯一命中**（pickSameSize 通过）；但替身模拟「转存副本只有 1 KiB」
	// ⇒ 必须在取链前按大小拒绝。
	api := &fakeRepairAPI{linkRet: "https://dl.example/x", fileSize: 1024}
	_, err := pikpakAccountLinker(api, func(context.Context, string) (*pikpak.ShareMeta, error) {
		return shareMeta(pikpak.ShareFile{ID: "F1", Name: "a.avi", Size: 200}), nil
	})(context.Background(), "https://mypikpak.com/s/ABC123", "a.avi", 200)
	if err == nil {
		t.Fatal("大小不符必须报错")
	}
	if !strings.Contains(err.Error(), "大小与 meta 不一致") {
		t.Fatalf("错误应指明大小不符：%v", err)
	}
}
