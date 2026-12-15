// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package searchview

// listall_branches_test.go 覆盖 `ListAll` 的**回落与报错边界**（此前只有 happy-path 与
// 「无能力回落」两个用例）。
//
// 这里的核心契约是 `supported` 的三态语义，写错会让调用方做错决定：
//   - `supported=false` ⇒ **回落**到慢路径（遍历/逐条查询）。凡是「本卷不适用」的情形
//     （未就绪、非外部卷、本地卷、后端无索引能力）都必须走这里；
//   - `supported=true` + error ⇒ **不得回落**，必须把错误如实上抛（例如路径非法 400、
//     索引读失败 500）。若把这类情形也返回 `supported=false`，调用方会悄悄改走慢路径，
//     于是「路径非法」被降级成「没有结果」——用户看到的是空搜索而不是错误。
//   - checksum 只在 `ChecksumType=="sha256"` 且非空时透出（其它算法的值不能当 sha256 用）。

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// allEntriesFS 在任意 FS 上叠加可选索引能力 `ListAllEntries`
// （**嵌入接口**而不是逐方法重写：只需实现新增能力，其余透传）。
type allEntriesFS struct {
	syncpkg.FS
	entries []syncpkg.Entry
	err     error
	seenRel string
}

func (f *allEntriesFS) ListAllEntries(_ context.Context, rel string) ([]syncpkg.Entry, error) {
	f.seenRel = rel
	if f.err != nil {
		return nil, f.err
	}
	return f.entries, nil
}

// setStub 是可控的 Set 替身（ByName 可指定是否存在 / 是否本地 / 外部后端）。
type setStub struct {
	vol       volume.Volume
	local     bool
	be        registry.ExternalBackend
	hasByName bool
}

func (s setStub) ByNameFor(string, string) (volume.Volume, bool) { return s.vol, s.hasByName }
func (s setStub) ExternalFor(string, string) registry.ExternalBackend {
	return s.be
}
func (s setStub) HasLocalRootFor(string, string) bool { return s.local }

// externalVol 构造一个无 ACL 限制（Authorize 恒真）的外部卷。
func externalVol() volume.Volume {
	return volume.Volume{Name: "ext", Type: "s3"}
}

// TestListAll_NotReadyOrNilSetFallsBack：未就绪 / nil 集合 ⇒ 回落（supported=false）。
func TestListAll_NotReadyOrNilSetFallsBack(t *testing.T) {
	t.Parallel()
	if _, sup, err := ListAll(t.Context(), setStub{hasByName: true, vol: externalVol()}, false, "ext", "alice"); sup || err != nil {
		t.Fatalf("未就绪必须回落: sup=%v err=%v", sup, err)
	}
	if _, sup, err := ListAll(t.Context(), nil, true, "ext", "alice"); sup || err != nil {
		t.Fatalf("nil set 必须回落: sup=%v err=%v", sup, err)
	}
}

// TestListAll_VolumeNotVisibleFallsBack：卷不存在 / 本地卷 / 无外部后端 / 后端无索引能力
// —— 全部属于「本卷不适用」，必须回落而不是报错。
func TestListAll_VolumeNotVisibleFallsBack(t *testing.T) {
	t.Parallel()
	plain := syncpkg.NewLocalFS(t.TempDir(), nil)
	cases := []struct {
		name string
		set  setStub
	}{
		{"卷不存在", setStub{hasByName: false, vol: externalVol()}},
		{"本地卷", setStub{hasByName: true, vol: externalVol(), local: true,
			be: testBackend{fs: &allEntriesFS{FS: plain}}}},
		{"无外部后端", setStub{hasByName: true, vol: externalVol()}},
		{"后端无索引能力", setStub{hasByName: true, vol: externalVol(),
			be: testBackend{fs: plain}}},
	}
	for _, tc := range cases {
		entries, sup, err := ListAll(t.Context(), tc.set, true, "ext", "alice")
		if sup || err != nil || entries != nil {
			t.Fatalf("%s 必须回落: entries=%v sup=%v err=%v", tc.name, entries, sup, err)
		}
	}
}

// TestListAll_UnauthorizedOwnerFallsBack：owner 无权访问该卷 ⇒ 回落（不泄露卷是否存在）。
func TestListAll_UnauthorizedOwnerFallsBack(t *testing.T) {
	t.Parallel()
	vol := externalVol()
	vol.ACL = volume.ACL{Mode: volume.ModeAllow, Owners: map[string]struct{}{"bob": {}}}
	plain := syncpkg.NewLocalFS(t.TempDir(), nil)
	set := setStub{hasByName: true, vol: vol, be: testBackend{fs: &allEntriesFS{FS: plain}}}
	if _, sup, err := ListAll(t.Context(), set, true, "ext", "alice"); sup || err != nil {
		t.Fatalf("无权访问必须回落: sup=%v err=%v", sup, err)
	}
}

// TestListAll_ResolveErrorIsNotFallback：路径解析失败 ⇒ **supported=true + 400**
// （不得回落：回落会把「路径非法」降级成「空结果」）。
func TestListAll_ResolveErrorIsNotFallback(t *testing.T) {
	t.Parallel()
	plain := syncpkg.NewLocalFS(t.TempDir(), nil)
	set := setStub{hasByName: true, vol: externalVol(),
		be: testBackend{fs: &allEntriesFS{FS: plain}}}
	// owner 非法（含 `/`）⇒ ResolveLocation 失败。
	entries, sup, err := ListAll(t.Context(), set, true, "ext", "bad/owner")
	if !sup {
		t.Fatalf("路径解析失败必须 supported=true（不得回落）: entries=%v err=%v", entries, err)
	}
	var he *files.HTTPError
	if !errors.As(err, &he) || he.Status != http.StatusBadRequest {
		t.Fatalf("应返回 400 HTTPError，got %v", err)
	}
	if entries != nil {
		t.Fatalf("失败时不得返回条目: %v", entries)
	}
}

// TestListAll_ListerErrorIsPropagated：索引读失败 ⇒ supported=true + 原错误。
func TestListAll_ListerErrorIsPropagated(t *testing.T) {
	t.Parallel()
	boom := errors.New("index boom")
	plain := syncpkg.NewLocalFS(t.TempDir(), nil)
	set := setStub{hasByName: true, vol: externalVol(),
		be: testBackend{fs: &allEntriesFS{FS: plain, err: boom}}}
	entries, sup, err := ListAll(t.Context(), set, true, "ext", "alice")
	if !sup || !errors.Is(err, boom) || entries != nil {
		t.Fatalf("索引失败必须上抛: entries=%v sup=%v err=%v", entries, sup, err)
	}
}

// TestListAll_MapsEntriesAndFiltersChecksum：条目映射 + checksum 只认 sha256 且非空。
func TestListAll_MapsEntriesAndFiltersChecksum(t *testing.T) {
	t.Parallel()
	plain := syncpkg.NewLocalFS(t.TempDir(), nil)
	fsys := &allEntriesFS{FS: plain, entries: []syncpkg.Entry{
		{Name: "a.txt", Path: "alice/user/a.txt", Size: 3, MTime: 11, ChecksumType: "sha256", Checksum: "abc"},
		{Name: "b.txt", Path: "alice/user/b.txt", Size: 4, ChecksumType: "md5", Checksum: "def"},
		{Name: "c.txt", Path: "alice/user/c.txt", Size: 5, ChecksumType: "sha256", Checksum: ""},
		{Name: "dir", Path: "alice/user/dir", IsDir: true},
	}}
	set := setStub{hasByName: true, vol: externalVol(), be: testBackend{fs: fsys}}

	entries, sup, err := ListAll(t.Context(), set, true, "ext", "alice")
	if err != nil || !sup {
		t.Fatalf("应 supported 成功: sup=%v err=%v", sup, err)
	}
	if len(entries) != 4 {
		t.Fatalf("应映射 4 条，got %d", len(entries))
	}
	if entries[0].Checksum != "abc" {
		t.Fatalf("sha256 非空应透出，got %q", entries[0].Checksum)
	}
	if entries[1].Checksum != "" {
		t.Fatalf("md5 不得当 sha256 透出，got %q", entries[1].Checksum)
	}
	if entries[2].Checksum != "" {
		t.Fatalf("空 checksum 不得透出，got %q", entries[2].Checksum)
	}
	if !entries[3].IsDir {
		t.Fatal("目录标记必须保留")
	}
	if entries[0].Size != 3 || entries[0].MTime != 11 {
		t.Fatalf("Size/MTime 必须映射: %+v", entries[0])
	}
	// 列举必须落在**该 owner 的 user 桶**（不得扫卷根）。
	if fsys.seenRel == "" {
		t.Fatal("必须把解析出的路径传给索引（不得传空 = 卷根）")
	}
}
