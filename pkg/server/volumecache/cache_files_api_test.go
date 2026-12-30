// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumecache

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// newCacheFilesFixture 是本文件专用夹具：**把池盘上限调大**再交给 newCacheOpsFixture。
//
// 为什么必须：newCacheWiringFixture 的池盘 MaxBytes = 1 MiB，而本文件提交的条目是 8 MiB；
// `Build` 会 Start 一个淘汰 worker（**启动即刻跑一轮**），于是 8 MiB 条目可能在
// 断言前被当成超限淘汰掉 ⇒ `GET .../file` 偶发 404「该文件在缓存中没有条目」
// （实测 `-count=20 -race` 命中 7/20，属真实 flake 而非环境抖动；见
// docs/testing/flake-ledger.md 条目 L）。调到 64 MiB 后 20 次全绿。
func newCacheFilesFixture(t *testing.T) (*Service, *cache.CachedFS) {
	t.Helper()
	return newCacheOpsFixture(t, func(cfg *config.Config) {
		cfg.CachePools[0].Storages[0].MaxBytes = 64 << 20
	})
}

const (
	testBlobVolume  = "mydisk"
	testBlobPrefix  = "s"
	testBlobLogical = "jav/makers/example/EXAMPLE-001/EXAMPLE-001.mp4"
)

// fakeBlobResolver 是测试用解析器：`s/.../good-*` 映射到固定原始文件；`bad-*` 未解析。
type fakeBlobResolver struct {
	fileSize int64
}

func (f *fakeBlobResolver) ResolveBlob(_ context.Context, physicalPath string) (syncpkg.BlobMapping, error) {
	if strings.HasPrefix(path.Base(physicalPath), "good") {
		return syncpkg.BlobMapping{
			LogicalVolume: "baidu", LogicalPath: testBlobLogical, FileSize: f.fileSize,
			ChunkIndex: 0, ChunkOffset: 0, ChunkOrigSize: f.fileSize,
			Ranges: []syncpkg.BlobRange{
				{EncOffset: 0, EncSize: 4 << 20, OrigOffset: 0, OrigSize: 4 << 20},
				{EncOffset: 4 << 20, EncSize: 4 << 20, OrigOffset: 4 << 20, OrigSize: 4 << 20},
			},
		}, nil
	}
	return syncpkg.BlobMapping{}, &syncpkg.BlobResolveError{Reason: "not_found"}
}

// newCacheFilesHandlers 构造带解析器登记卷集的 handler（resolver 绑定物理卷 mydisk/s）。
func newCacheFilesHandlers(t *testing.T, w *Service, withResolver bool) *Service {
	t.Helper()
	vs := registry.NewSet([]volume.Volume{
		{Name: "main"},
		{Name: testBlobVolume, Type: "baidupcs"},
		{Name: "ext", Type: "webdav", DirectLink: true},
	}, map[string]*storage.Root{}, nil, nil, "main")
	t.Cleanup(func() { _ = vs.Close() })
	if withResolver {
		vs.RegisterBlobResolver(testBlobVolume, testBlobPrefix, &fakeBlobResolver{fileSize: 8 << 20})
	}
	return withTestVolSet(w, vs)
}

// newCacheFilesHandlersWithResolver 用**自定义**解析器构造 handler（可达性判定测试用）。
func newCacheFilesHandlersWithResolver(t *testing.T, w *Service, r syncpkg.BlobToLogicalResolver) *Service {
	t.Helper()
	vs := registry.NewSet([]volume.Volume{
		{Name: "main"},
		{Name: testBlobVolume, Type: "baidupcs"},
	}, map[string]*storage.Root{}, nil, nil, "main")
	t.Cleanup(func() { _ = vs.Close() })
	vs.RegisterBlobResolver(testBlobVolume, testBlobPrefix, r)
	return withTestVolSet(w, vs)
}

// cacheFilesRoutes 注册两条只读路由（裸 mux，聚焦响应契约）。
func cacheFilesRoutes(h *Service) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cache/pools/{name}/files", h.CacheFilesHandler)
	mux.HandleFunc("GET /api/cache/pools/{name}/file", h.CacheFileGridHandler)
	mux.HandleFunc("GET /api/cache/pools/{name}/fs-stat", h.CacheFSStatHandler)
	return mux
}

func doCacheFiles(t *testing.T, h *Service, role, target string) *httptest.ResponseRecorder {
	t.Helper()
	rr := httptest.NewRecorder()
	cacheFilesRoutes(h).ServeHTTP(rr, cacheAdminReq(t, role, http.MethodGet, target, ""))
	return rr
}

// TestCacheFilesAPI_AggregatesSecretdataToOriginalFile 锁定：密文条目 → 原始文件聚合
// （覆盖率/条目数/未解析计数），以及非 secretdata 卷按路径自身聚合。
func TestCacheFilesAPI_AggregatesSecretdataToOriginalFile(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	pool := w.PoolByName(cacheWiringTestPool)
	// 整块（8 MiB，覆盖整个原始文件）。
	commitCacheEntry(t, pool, cache.Entry{
		Volume: testBlobVolume, Path: "s/ab/cd/good", Size: 8 << 20, State: cache.StateClean,
	})
	// 窗口片段（1 MiB，重复覆盖 0–1 MiB，不增加覆盖率）。
	commitCacheEntry(t, pool, cache.Entry{
		Volume: testBlobVolume, Path: "s/ab/cd/good2", Size: 8 << 20, State: cache.StateClean,
		Part: &cache.Part{Window: 0, Off: 0, End: 1 << 20},
	})
	// 未解析条目（不同容器）。
	commitCacheEntry(t, pool, cache.Entry{
		Volume: testBlobVolume, Path: "s/zz/yy/bad", Size: 1 << 20, State: cache.StateClean,
	})
	// 非 secretdata 卷条目（无解析器 ⇒ 路径自身）。
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/a.bin", Size: 10, State: cache.StateClean,
	})
	h := newCacheFilesHandlers(t, w, true)

	rr := doCacheFiles(t, h, string(accesskey.RoleAdmin), "/api/cache/pools/"+cacheWiringTestPool+"/files?limit=50")
	if rr.Code != http.StatusOK {
		t.Fatalf("files = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cacheFilesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	// 原始文件（1 条）+ 未解析物理条目（1 条）+ 普通卷（1 条）。
	if resp.Total != 3 {
		t.Fatalf("total = %d, want 3（files=%+v）", resp.Total, resp.Files)
	}
	byPath := map[string]cacheFileView{}
	for _, f := range resp.Files {
		byPath[f.LogicalVolume+":"+f.Path] = f
	}
	orig, ok := byPath["baidu:"+testBlobLogical]
	if !ok {
		t.Fatalf("缺少原始文件聚合行：%+v", resp.Files)
	}
	if orig.Size != 8<<20 || orig.CachedBytes != 8<<20 || orig.CoverageBP != 10000 {
		t.Fatalf("原始文件 = %+v, want size/covered=8MiB 100%%", orig)
	}
	if orig.Entries != 2 || orig.Unresolved != 0 {
		t.Fatalf("原始文件 entries/unresolved = %d/%d, want 2/0", orig.Entries, orig.Unresolved)
	}
	plain, ok := byPath["ext:alice/user/a.bin"]
	if !ok || plain.CachedBytes != 10 || plain.Entries != 1 {
		t.Fatalf("普通卷聚合 = %+v", plain)
	}
	bad, ok := byPath["mydisk:s/zz/yy/bad"]
	if !ok || bad.Unresolved != 1 {
		t.Fatalf("未解析条目应保留并标注：%+v", bad)
	}
	// 非 admin ⇒ 403。
	if rr := doCacheFiles(t, h, string(accesskey.RoleUser), "/api/cache/pools/"+cacheWiringTestPool+"/files"); rr.Code != http.StatusForbidden {
		t.Fatalf("非 admin = %d, want 403", rr.Code)
	}
}

// TestCacheFileGridAPI_MapsLogicalRanges 锁定单文件网格：逻辑区间/填充/物理落点/未解析列表。
func TestCacheFileGridAPI_MapsLogicalRanges(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	pool := w.PoolByName(cacheWiringTestPool)
	// 只缓存了 blob 的前 4 MiB（窗口 Part）⇒ 原始文件前 4 MiB done，其余 pending。
	commitCacheEntry(t, pool, cache.Entry{
		Volume: testBlobVolume, Path: "s/ab/cd/good", Size: 8 << 20, State: cache.StateClean,
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20},
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: testBlobVolume, Path: "s/zz/yy/bad", Size: 1 << 20, State: cache.StateClean,
	})
	h := newCacheFilesHandlers(t, w, true)

	target := "/api/cache/pools/" + cacheWiringTestPool + "/file?volume=" + testBlobVolume +
		"&path=" + testBlobLogical + "&basis=" + "4194304"
	rr := doCacheFiles(t, h, string(accesskey.RoleAdmin), target)
	if rr.Code != http.StatusOK {
		t.Fatalf("grid = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cacheFileGridResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Size != 8<<20 || resp.Grid.Total != 8<<20 || len(resp.Grid.Cells) != 2 {
		t.Fatalf("grid = %+v, want 2 格 / 8MiB", resp.Grid)
	}
	c0, c1 := resp.Grid.Cells[0], resp.Grid.Cells[1]
	if c0.State != "done" || c0.Filled != 4<<20 || len(c0.Refs) != 1 {
		t.Fatalf("cell0 = %+v, want done/4MiB/1 ref", c0)
	}
	if c1.State != "pending" || c1.Filled != 0 {
		t.Fatalf("cell1 = %+v, want pending", c1)
	}
	if c0.Refs[0].Volume != testBlobVolume || c0.Refs[0].Path != "s/ab/cd/good" || c0.Refs[0].Kind != "window" {
		t.Fatalf("cell0.ref = %+v", c0.Refs[0])
	}
	// **权威 spans**：已缓存的逻辑字节区间必须由服务端给出（客户端无法从 filled/refs 还原：
	// filled 丢位置、refs.offset 是物理偏移）。
	if len(resp.Grid.Spans) != 1 || resp.Grid.Spans[0].Start != 0 || resp.Grid.Spans[0].End != 4<<20 {
		t.Fatalf("grid.spans = %+v，期望 [{0, 4MiB}]", resp.Grid.Spans)
	}
	// 未解析条目（不同容器）不进入该文件的网格，但会在文件聚合行里计数。
	if len(resp.Unresolved) != 0 {
		t.Fatalf("该文件不应含未解析条目：%+v", resp.Unresolved)
	}
	// 缺失文件 ⇒ 404；缺参数 ⇒ 400。
	if rr := doCacheFiles(t, h, string(accesskey.RoleAdmin),
		"/api/cache/pools/"+cacheWiringTestPool+"/file?volume="+testBlobVolume+"&path=nope"); rr.Code != http.StatusNotFound {
		t.Fatalf("缺失文件 = %d, want 404", rr.Code)
	}
	if rr := doCacheFiles(t, h, string(accesskey.RoleAdmin),
		"/api/cache/pools/"+cacheWiringTestPool+"/file?volume="+testBlobVolume); rr.Code != http.StatusBadRequest {
		t.Fatalf("缺 path = %d, want 400", rr.Code)
	}
}

// TestCacheFileGridAPI_PlainVolumeWithoutResolver 锁定无解析器卷：路径自身即原始文件。
func TestCacheFileGridAPI_PlainVolumeWithoutResolver(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/a.bin", Size: 10, State: cache.StateClean,
	})
	h := newCacheFilesHandlers(t, w, false)

	rr := doCacheFiles(t, h, string(accesskey.RoleAdmin),
		"/api/cache/pools/"+cacheWiringTestPool+"/file?volume=ext&path=alice/user/a.bin&basis=16")
	if rr.Code != http.StatusOK {
		t.Fatalf("grid = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cacheFileGridResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.LogicalVolume != "ext" || resp.Size != 10 || resp.Grid.Covered != 10 {
		t.Fatalf("plain grid = %+v", resp)
	}
	if resp.Grid.Cells[0].State != "done" {
		t.Fatalf("cell0 = %+v, want done", resp.Grid.Cells[0])
	}
}

// TestBlobResolveReason 锁定错误归类（固定类别，供 UI 文案）。
func TestBlobResolveReason(t *testing.T) {
	t.Parallel()
	if got := blobResolveReason(&syncpkg.BlobResolveError{Reason: "too_many_candidates"}); got != "too_many_candidates" {
		t.Fatalf("reason = %q", got)
	}
	if got := blobResolveReason(syncpkg.ErrBlobUnresolved); got != "not_found" {
		t.Fatalf("generic reason = %q", got)
	}
	if got := blobResolveReason(context.Canceled); got != "unresolved" {
		t.Fatalf("unknown reason = %q", got)
	}
}

// TestParseTargetSpec 锁定 target 规格解析（卷名 + 子路径前缀）。
func TestParseTargetSpec(t *testing.T) {
	t.Parallel()
	cases := []struct{ in, vol, prefix string }{
		{"mydisk/s", "mydisk", "s"},
		{"mydisk", "mydisk", ""},
		{"/mydisk/s/", "mydisk", "s"},
		{"local", "local", ""},
		{"", "", ""},
		{"mydisk/s/deep", "mydisk", "s/deep"},
	}
	for _, c := range cases {
		vol, prefix := registry.ParseTargetSpec(c.in)
		if vol != c.vol || prefix != c.prefix {
			t.Fatalf("ParseTargetSpec(%q) = (%q,%q), want (%q,%q)", c.in, vol, prefix, c.vol, c.prefix)
		}
	}
}

// TestCacheFilesAPI_CachedBytesMatchesGridCovered 锁定「列表行 cached_bytes」与
// 「单文件网格 covered」**必须相等**：两者是同一份缓存内容的两种视图。
//
// 真实缺陷（2026-12-02 生产实测）：列表把各 piece 长度**直接相加**（`covered += p.length`），
// 而网格走 `progressgrid` 的**并集**口径。同一文件既有整文件条目又有窗口条目时（写穿 + 区间
// 回填的常见状态），长度和 > 并集 ⇒ 列表显示 337411861 B，网格却是 337408781 B（差 3080 B），
// 且列表侧理论上可超过文件大小（靠 `covered = min(covered,size)` 掩盖）。
func TestCacheFilesAPI_CachedBytesMatchesGridCovered(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	pool := w.PoolByName(cacheWiringTestPool)
	// 同一原始文件：整文件条目（0–4 MiB）+ 与之重叠的窗口条目（0–4 MiB 的前 2 MiB）。
	commitCacheEntry(t, pool, cache.Entry{
		Volume: testBlobVolume, Path: "s/ab/cd/good", Size: 4 << 20, State: cache.StateClean,
		Part: &cache.Part{Window: 0, Off: 0, End: 4 << 20},
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: testBlobVolume, Path: "s/ab/cd/good2", Size: 2 << 20, State: cache.StateClean,
	})
	h := newCacheFilesHandlers(t, w, true)

	rr := doCacheFiles(t, h, string(accesskey.RoleAdmin),
		"/api/cache/pools/"+cacheWiringTestPool+"/files?limit=50")
	if rr.Code != http.StatusOK {
		t.Fatalf("files = %d body=%s", rr.Code, rr.Body.String())
	}
	var list cacheFilesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	var row *cacheFileView
	for i := range list.Files {
		if list.Files[i].Path == testBlobLogical {
			row = &list.Files[i]
		}
	}
	if row == nil {
		t.Fatalf("未找到聚合行：%+v", list.Files)
	}

	rr2 := doCacheFiles(t, h, string(accesskey.RoleAdmin),
		"/api/cache/pools/"+cacheWiringTestPool+"/file?volume="+testBlobVolume+
			"&path="+testBlobLogical+"&basis=4194304")
	if rr2.Code != http.StatusOK {
		t.Fatalf("grid = %d body=%s", rr2.Code, rr2.Body.String())
	}
	var grid cacheFileGridResponse
	if err := json.Unmarshal(rr2.Body.Bytes(), &grid); err != nil {
		t.Fatalf("decode grid: %v", err)
	}
	if row.CachedBytes != grid.Grid.Covered {
		t.Fatalf("列表 cached_bytes=%d 与网格 covered=%d 不等（重叠 piece 被重复计数）",
			row.CachedBytes, grid.Grid.Covered)
	}
	if row.CoverageBP != grid.Grid.CoverageBP {
		t.Fatalf("列表 coverage_bp=%d 与网格=%d 不等", row.CoverageBP, grid.Grid.CoverageBP)
	}
}

// TestUnionBytes_OverlapAndBoundary 锁定并集口径的边界：重叠只算一次、越界被裁剪、
// 空 piece 不计。列表与网格共用同一实现，这条是两者一致性的最小单元。
func TestUnionBytes_OverlapAndBoundary(t *testing.T) {
	t.Parallel()
	const mib = int64(1 << 20)
	cases := []struct {
		name   string
		pieces []cachePiece
		size   int64
		want   int64
	}{
		{"空", nil, 10 * mib, 0},
		{"不重叠", []cachePiece{{logicalOffset: 0, length: mib}, {logicalOffset: 2 * mib, length: mib}}, 4 * mib, 2 * mib},
		{"完全重叠", []cachePiece{{logicalOffset: 0, length: 2 * mib}, {logicalOffset: 0, length: mib}}, 4 * mib, 2 * mib},
		{"部分重叠", []cachePiece{{logicalOffset: 0, length: 2 * mib}, {logicalOffset: mib, length: 2 * mib}}, 4 * mib, 3 * mib},
		{"越界裁剪", []cachePiece{{logicalOffset: 2 * mib, length: 4 * mib}}, 3 * mib, mib},
		{"为 0 长度", []cachePiece{{logicalOffset: 0, length: 0}, {logicalOffset: mib, length: mib}}, 4 * mib, mib},
	}
	for _, tc := range cases {
		if got := unionBytes(tc.pieces, tc.size); got != tc.want {
			t.Errorf("%s: unionBytes = %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestCacheFileGridAPI_PlainVolumeWindowBeyondFirstWindow 锁定**无解析器卷**（路径自身即原始
// 文件）的窗口条目聚合：文件大小必须取「文件末端窗口推出的末端」，不能取窗口条目自身字节数。
//
// 真实缺陷（2026-12-03 审查）：`plainAgg` 用 `e.Size` 当文件大小，但**窗口部分条目**的
// `Size` 是该窗口的字节数（≤4 MiB），不是整文件大小。于是：
//   - W1（[4 MiB,8 MiB)）条目被算成 size=4 MiB、length=0 ⇒ 该窗口在列表里**完全不计数**；
//   - 列表行显示的文件大小是 4 MiB（真实文件更大）⇒ cached_bytes/coverage_bp 全错；
//   - 网格 total=4 MiB，请求 W1 的数据落在 total 之外。
func TestCacheFileGridAPI_PlainVolumeWindowBeyondFirstWindow(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	pool := w.PoolByName(cacheWiringTestPool)
	// 12 MiB 文件的 W1（4–8 MiB）已缓存：满窗 ⇒ 条目 Size = 4 MiB，Part=[4MiB,8MiB)。
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/big.bin", Size: 4 << 20, State: cache.StateClean,
		Part: &cache.Part{Window: 1, Off: 4 << 20, End: 8 << 20},
	})
	h := newCacheFilesHandlers(t, w, false)

	rr := doCacheFiles(t, h, string(accesskey.RoleAdmin),
		"/api/cache/pools/"+cacheWiringTestPool+"/files?limit=50")
	if rr.Code != http.StatusOK {
		t.Fatalf("files = %d body=%s", rr.Code, rr.Body.String())
	}
	var list cacheFilesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	var row *cacheFileView
	for i := range list.Files {
		if list.Files[i].Path == "alice/user/big.bin" {
			row = &list.Files[i]
		}
	}
	if row == nil {
		t.Fatalf("未找到聚合行：%+v", list.Files)
	}
	if row.CachedBytes != 4<<20 {
		t.Fatalf("W1 窗口条目应计入 4 MiB 已缓存，实际 %d（窗口字节被当成文件大小 ⇒ length=0 丢失）",
			row.CachedBytes)
	}
	// 满窗只能证明「文件至少到 8 MiB」⇒ 必须显式标注是下界（否则调用方会以为覆盖率精确）。
	if !row.SizeLowerBound {
		t.Fatalf("满窗推出的文件大小是下界，必须置 size_lower_bound=true：%+v", *row)
	}

	rr2 := doCacheFiles(t, h, string(accesskey.RoleAdmin),
		"/api/cache/pools/"+cacheWiringTestPool+"/file?volume=ext&path=alice/user/big.bin&basis=4194304")
	if rr2.Code != http.StatusOK {
		t.Fatalf("grid = %d body=%s", rr2.Code, rr2.Body.String())
	}
	var grid cacheFileGridResponse
	if err := json.Unmarshal(rr2.Body.Bytes(), &grid); err != nil {
		t.Fatalf("decode grid: %v", err)
	}
	// 文件末端由窗口推出：W1 的 Part.End = 8 MiB ⇒ 文件至少 8 MiB（满窗无法证明更长）。
	if grid.Grid.Total < 8<<20 {
		t.Fatalf("网格 total = %d，应至少 8 MiB（W1 的 Part.End 就是文件下界）", grid.Grid.Total)
	}
	if grid.Grid.Covered != 4<<20 {
		t.Fatalf("网格 covered = %d，期望 4 MiB", grid.Grid.Covered)
	}
	// 覆盖必须落在 W1（4–8 MiB），而不是被钳到 0。
	if grid.Grid.Cells[1].Filled != 4<<20 {
		t.Fatalf("cell[1] = %+v，期望 W1 满格", grid.Grid.Cells[1])
	}
}

// TestCacheFileGridAPI_PlainVolumeTailWindow 锁定**末端窗口**（Size < 窗口跨度）：此时
// `Size` 就是「从 Part.Off 到文件末端」的字节数 ⇒ 文件大小 = Part.Off + Size，必须精确。
func TestCacheFileGridAPI_PlainVolumeTailWindow(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	pool := w.PoolByName(cacheWiringTestPool)
	// 文件 6 MiB：W1 是末端窗口，只有 2 MiB。
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/tail.bin", Size: 2 << 20, State: cache.StateClean,
		Part: &cache.Part{Window: 1, Off: 4 << 20, End: 8 << 20},
	})
	h := newCacheFilesHandlers(t, w, false)

	rr := doCacheFiles(t, h, string(accesskey.RoleAdmin),
		"/api/cache/pools/"+cacheWiringTestPool+"/files?limit=50")
	if rr.Code != http.StatusOK {
		t.Fatalf("files = %d body=%s", rr.Code, rr.Body.String())
	}
	var list cacheFilesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var row *cacheFileView
	for i := range list.Files {
		if list.Files[i].Path == "alice/user/tail.bin" {
			row = &list.Files[i]
		}
	}
	if row == nil {
		t.Fatalf("未找到聚合行：%+v", list.Files)
	}
	if row.Size != 6<<20 {
		t.Fatalf("文件大小 = %d，期望 6 MiB（末端窗口 Part.Off+Size）", row.Size)
	}
	if row.CachedBytes != 2<<20 {
		t.Fatalf("cached_bytes = %d，期望 2 MiB", row.CachedBytes)
	}
	if row.CoverageBP != 3333 {
		t.Fatalf("coverage_bp = %d，期望 3333（2/6）", row.CoverageBP)
	}
	// 末端窗口推出的是**精确**文件大小 ⇒ 不得标下界。
	if row.SizeLowerBound {
		t.Fatalf("末端窗口的文件大小是精确值，不应置 size_lower_bound：%+v", *row)
	}
}

// TestAggregateCacheFiles_DoesNotTakeFullSnapshot 锁定聚合路径**不再调用
// `Pool.Entries()`/`Store.Snapshot()`**（后者在读锁内构造全部键 + 排序，O(n log n)）。
//
// 判据用行为而非实现：往池里放**足够多**的条目，然后断言一次列表请求的
// `snapshot_calls` 指标**不增长**。这比"grep 有没有调 Entries"更稳（换实现也有效），
// 且能防止将来有人为了"顺手排序"退回 Snapshot。
func TestAggregateCacheFiles_DoesNotTakeFullSnapshot(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/a.bin", Size: 10, State: cache.StateClean,
	})
	h := newCacheFilesHandlers(t, w, false)
	before := pool.Stats().SnapshotCalls

	if rr := doCacheFiles(t, h, string(accesskey.RoleAdmin),
		"/api/cache/pools/"+cacheWiringTestPool+"/files?limit=50"); rr.Code != http.StatusOK {
		t.Fatalf("files = %d body=%s", rr.Code, rr.Body.String())
	}
	if after := pool.Stats().SnapshotCalls; after != before {
		t.Fatalf("聚合列表不得调用全表快照：snapshot_calls %d → %d", before, after)
	}
}

// TestCacheFilesAPI_SortOrder 锁定「按原始文件」列表的排序维度（`sort` 参数）。
//
// 真实体验问题（2026-12-03）：UI 固定请求 `limit=200&offset=0` 并按路径排序，几百个文件的
// 池里「只缓存了一点的大文件」「有未解析条目的文件」都排不到前面 ⇒ 运维要翻页找。
// 支持按 覆盖率升序（最缺的在前）/ 大小降序 / 未解析数降序，默认仍是路径序（向后兼容）。
func TestCacheFilesAPI_SortOrder(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	pool := w.PoolByName(cacheWiringTestPool)
	// 路径序 与 覆盖率序/大小序 **刻意相反**，否则测试无法区分。
	// 无解析器卷上窗口条目推出的 size 是「窗口末端」（下界），故用**窗口位点**造不同大小：
	//   aaa-small: 整文件 4 MiB，覆盖率 100%
	//   mmm-mid  : W1 窗口 ⇒ 文件 ≥8 MiB，命中 4 MiB（50%）
	//   zzz-big  : W7 窗口 ⇒ 文件 ≥32 MiB，命中 4 MiB（12.5%，最大且最缺）
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/aaa-small.bin", Size: 4 << 20, State: cache.StateClean,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/mmm-mid.bin", Size: 4 << 20, State: cache.StateClean,
		Part: &cache.Part{Window: 1, Off: 4 << 20, End: 8 << 20},
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/zzz-big.bin", Size: 4 << 20, State: cache.StateClean,
		Part: &cache.Part{Window: 7, Off: 28 << 20, End: 32 << 20},
	})
	h := newCacheFilesHandlers(t, w, false)
	listPaths := func(sortKey string) []string {
		target := "/api/cache/pools/" + cacheWiringTestPool + "/files?limit=50"
		if sortKey != "" {
			target += "&sort=" + sortKey
		}
		rr := doCacheFiles(t, h, string(accesskey.RoleAdmin), target)
		if rr.Code != http.StatusOK {
			t.Fatalf("files(%q) = %d body=%s", sortKey, rr.Code, rr.Body.String())
		}
		var resp cacheFilesResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		out := make([]string, 0, len(resp.Files))
		for _, f := range resp.Files {
			out = append(out, path.Base(f.Path))
		}
		return out
	}
	// 默认（空 sort）= 路径升序（历史行为，必须保持）。
	if got := listPaths(""); got[0] != "aaa-small.bin" || got[2] != "zzz-big.bin" {
		t.Fatalf("默认应按路径序：%v", got)
	}
	// coverage：覆盖率升序 ⇒ 最缺的（zzz-big）在最前。
	if got := listPaths("coverage"); got[0] != "zzz-big.bin" || got[2] != "aaa-small.bin" {
		t.Fatalf("coverage 应把覆盖率最低的排前面：%v", got)
	}
	// size：文件大小降序 ⇒ 最大的在最前。
	if got := listPaths("size"); got[0] != "zzz-big.bin" {
		t.Fatalf("size 应把最大的排前面：%v", got)
	}
	// 未知 sort 值 ⇒ 退回默认路径序（不报错、不静默乱序）。
	if got := listPaths("nonsense"); got[0] != "aaa-small.bin" {
		t.Fatalf("未知 sort 应退回路径序：%v", got)
	}
}

// TestCacheFilesAPI_PagingDoesNotWalkAllGroups 锁定「物理条目列举」分页**不遍历全部聚合组**。
//
// 真实问题（2026-12-03）：`filterCacheEntries` + `paginateCacheEntries` 的形状是
// 「先把全部条目投影成切片 → 再切片分页」。几十万条目的池上，翻到第 1 页也要投影全部
// 条目（还各自分配 `cacheEntryView`）。改为**先按过滤计数 + 只投影当前页**：
// 总条数仍正确（分页需要），但内存/分配只与页大小相关。
//
// 判据用行为：把 page 大小设成 2，条目 50 条，断言「投影出的 view 数量 == 页大小」
// （用 reflect 深挖太脆，这里通过 encode 后的 entries 长度断言）。
func TestCacheFilesAPI_PagingDoesNotWalkAllGroups(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	for i := range 50 {
		commitCacheEntry(t, pool, cache.Entry{
			Volume: "ext", Path: "alice/user/f" + strconv.Itoa(i) + ".bin",
			Size: 1024, State: cache.StateClean,
		})
	}
	h := newCacheOpsHandlers(t, w)
	rr := httptest.NewRecorder()
	cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodGet,
		"/api/cache/pools/"+cacheWiringTestPool+"/entries?limit=2&offset=10", ""))
	if rr.Code != http.StatusOK {
		t.Fatalf("entries = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cacheEntriesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Total != 50 {
		t.Fatalf("total = %d，期望 50", resp.Total)
	}
	if len(resp.Entries) != 2 {
		t.Fatalf("本页条数 = %d，期望 2", len(resp.Entries))
	}
	if resp.Offset != 10 {
		t.Fatalf("offset = %d，期望 10", resp.Offset)
	}
}

// TestFilterCacheEntriesPage_ProjectsOnlyCurrentPage 锁定「只投影当前页」：
// 用 5000 条匹配条目、limit=3 ⇒ 只应分配 3 个 view，total 仍精确为 5000。
//
// 判据：`cap(page)==3` 且 `len(page)==3`（旧实现会把 5000 条全部投影再切片 ⇒ cap 远大于 3）。
func TestFilterCacheEntriesPage_ProjectsOnlyCurrentPage(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	const n = 5000
	for i := range n {
		commitCacheEntry(t, pool, cache.Entry{
			Volume: "ext", Path: "alice/user/f" + strconv.Itoa(i) + ".bin",
			Size: 16, State: cache.StateClean,
		})
	}
	total, page := filterCacheEntriesPage(pool, cacheEntryFilter{volume: "ext"}, 3, 10)
	if total != n {
		t.Fatalf("total = %d，期望 %d", total, n)
	}
	if len(page) != 3 {
		t.Fatalf("本页条数 = %d，期望 3", len(page))
	}
	if cap(page) > 8 {
		t.Fatalf("只应投影当前页（cap=%d）—— 旧实现会投影全部 %d 条再切片", cap(page), n)
	}
}

// TestCachePoolEntriesAPI_Sort 锁定条目列举的排序维度（`sort` 参数）。
//
// 真实体验问题（2026-12-03，与 files 列表同类）：条目只有「卷 + 路径」一种顺序 ⇒
// 几十万条目里「最久没被访问的（LRU 尾部）」「最大的」「待补传的」都排不到前面，
// 运维想找「哪些条目该被淘汰/该补传」必须翻页。
func TestCachePoolEntriesAPI_Sort(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	pool := w.PoolByName(cacheWiringTestPool)
	// 路径序与访问时间序 / 大小序**刻意相反**。
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/aaa-small.bin", Size: 16, State: cache.StateClean,
		AccessAt: 3000,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/mmm-mid.bin", Size: 1024, State: cache.StateClean,
		AccessAt: 2000,
	})
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/zzz-big.bin", Size: 4096, State: cache.StateAwaitingUpload,
		AccessAt: 1000,
	})
	h := newCacheOpsHandlers(t, w)
	listPaths := func(sortKey string) []string {
		target := "/api/cache/pools/" + cacheWiringTestPool + "/entries?limit=50"
		if sortKey != "" {
			target += "&sort=" + sortKey
		}
		rr := httptest.NewRecorder()
		cacheAdminRoutes(h).ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodGet, target, ""))
		if rr.Code != http.StatusOK {
			t.Fatalf("entries(%q) = %d body=%s", sortKey, rr.Code, rr.Body.String())
		}
		var resp cacheEntriesResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		out := make([]string, 0, len(resp.Entries))
		for _, e := range resp.Entries {
			out = append(out, path.Base(e.Path))
		}
		return out
	}
	// 默认 = 卷 + 路径升序（历史行为，必须保持）。
	if got := listPaths(""); got[0] != "aaa-small.bin" {
		t.Fatalf("默认应按路径序：%v", got)
	}
	// access：**最久未访问在前**（LRU 尾部，即最先被淘汰的候选）。
	if got := listPaths("access"); got[0] != "zzz-big.bin" || got[2] != "aaa-small.bin" {
		t.Fatalf("access 应把最久未访问的排前面：%v", got)
	}
	// size：大小降序。
	if got := listPaths("size"); got[0] != "zzz-big.bin" {
		t.Fatalf("size 应把最大的排前面：%v", got)
	}
	// state：awaiting_upload 在前（待补传优先处置）。
	if got := listPaths("state"); got[0] != "zzz-big.bin" {
		t.Fatalf("state 应把 awaiting_upload 排在最前：%v", got)
	}
	// 未知值退回默认路径序。
	if got := listPaths("nonsense"); got[0] != "aaa-small.bin" {
		t.Fatalf("未知 sort 应退回路径序：%v", got)
	}
}

// TestCacheFSStatAPI_ReportsDiskTruth 锁定 `GET …/fs-stat` 的语义：只读、给盘上事实、
// 与状态库条目数对比。
//
// 为什么需要（2026-12-03）：删/淘汰会清父目录、历史残留由重建回收，但运维此前只能手工
// `find | wc -l` 再心算；本端点把「盘上 vs 账本」的差异一次说清。
func TestCacheFSStatAPI_ReportsDiskTruth(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: "ext", Path: "alice/user/a.bin", Size: 10, State: cache.StateClean,
	})
	h := newCacheFilesHandlers(t, w, false)
	rr := doCacheFiles(t, h, string(accesskey.RoleAdmin),
		"/api/cache/pools/"+cacheWiringTestPool+"/fs-stat")
	if rr.Code != http.StatusOK {
		t.Fatalf("fs-stat = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cacheFSStatResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Pool != cacheWiringTestPool {
		t.Fatalf("pool = %q", resp.Pool)
	}
	if len(resp.Disks) == 0 {
		t.Fatal("应至少返回一块盘")
	}
	if resp.Summary.Entries != 1 {
		t.Fatalf("summary.entries = %d，期望 1", resp.Summary.Entries)
	}
	// `commitCacheEntry` 只写状态库、**不落物理文件**（夹具如此）⇒ 盘上普通文件 0 个；
	// 而装配层在盘根放的 `.sproxy-cache.lock` 是内部文件，**必须被排除**（否则 orphan 假阳性
	// ——#1591 首版断言 `Files==1` 其实断的是这个锁文件，属误打误撞通过）。
	if resp.Summary.Files != 0 {
		t.Fatalf("summary.files = %d，期望 0（夹具不落磁盘文件；锁文件不计入）", resp.Summary.Files)
	}
	if resp.Summary.OrphanFiles != 0 {
		t.Fatalf("orphan_files = %d，期望 0（盘上多出的文件数不得为负）", resp.Summary.OrphanFiles)
	}
	// “账本有、盘上无”由独立字段表达（旧实现用 orphan_files 的负值，CLI 文案因此变成
	// “盘上比状态库多 -1 个”，与事实相反）。
	if resp.Summary.MissingFiles != 1 {
		t.Fatalf("missing_files = %d，期望 1（状态库有 1 条、盘上 0 文件）", resp.Summary.MissingFiles)
	}
	// 真实写盘一个条目后：文件数与条目数对齐、orphan 归零（这才是该端点的核心用途）。
	ref := cache.EntryRef{Owner: "alice", Volume: "ext", Path: "alice/user/b.bin"}
	h2, herr := pool.BeginWrite(ref, 3)
	if herr != nil {
		t.Fatalf("BeginWrite: %v", herr)
	}
	t.Cleanup(h2.Abort)
	if _, werr := h2.Write([]byte("abc")); werr != nil {
		t.Fatalf("Write: %v", werr)
	}
	if cerr := h2.Commit(3, cache.StateClean); cerr != nil {
		t.Fatalf("Commit: %v", cerr)
	}
	rr2 := doCacheFiles(t, h, string(accesskey.RoleAdmin),
		"/api/cache/pools/"+cacheWiringTestPool+"/fs-stat")
	var resp2 cacheFSStatResponse
	if err := json.Unmarshal(rr2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode#2: %v", err)
	}
	if resp2.Summary.Entries != 2 || resp2.Summary.Files != 1 {
		t.Fatalf("写入后 entries/files = %d/%d，期望 2/1（1 条只写状态库 + 1 条落盘）",
			resp2.Summary.Entries, resp2.Summary.Files)
	}
	// 非 admin ⇒ 403（该端点会暴露盘上绝对路径）。
	if rr := doCacheFiles(t, h, string(accesskey.RoleUser),
		"/api/cache/pools/"+cacheWiringTestPool+"/fs-stat"); rr.Code != http.StatusForbidden {
		t.Fatalf("非 admin 应 403，实际 %d", rr.Code)
	}
}

// TestCacheFSStatAPI_DisabledPoolReturnsConflict 锁定「禁用池」不被报成「不存在」。
//
// 缺陷面：`cachePoolByName` 只查运行时实例 ⇒ 装配失败的池返回 404「缓存池不存在或未装配」，
// 与 `GET /api/cache/pools` 的 `disabled[]`（明明列出了该池与原因）**自相矛盾**；运维会以为
// 「池名写错了」，而不是「盘被占用/重建失败」。
func TestCacheFSStatAPI_DisabledPoolReturnsConflict(t *testing.T) {
	t.Parallel()
	w, _ := newCacheOpsFixture(t, nil)
	w.MarkPoolDisabled("broken", "启动重建失败：状态库损坏")
	h := newCacheOpsHandlers(t, w)
	rr := httptest.NewRecorder()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cache/pools/{name}/fs-stat", h.CacheFSStatHandler)
	mux.ServeHTTP(rr, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodGet,
		"/api/cache/pools/broken/fs-stat", ""))
	if rr.Code != http.StatusConflict {
		t.Fatalf("禁用池 = %d，want 409 body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "状态库损坏") {
		t.Fatalf("409 应带禁用原因：%s", rr.Body.String())
	}
	// 真不存在的池仍是 404（不放大成 409）。
	rr2 := httptest.NewRecorder()
	mux.ServeHTTP(rr2, cacheAdminReq(t, string(accesskey.RoleAdmin), http.MethodGet,
		"/api/cache/pools/nope/fs-stat", ""))
	if rr2.Code != http.StatusNotFound {
		t.Fatalf("不存在的池 = %d，want 404", rr2.Code)
	}
}

// TestCacheFilesAPI_ExposesUnresolvedReasons 锁定「未解析条目必须给出分类原因」。
//
// 生产实测（2026-12-04）：一个 145 条目的池里 43 条 `unresolved`，运维只看到数字，无法判断是
// 「文件已在远端删除（缓存残留）」还是「meta 读不到（该查卷/权限）」还是「候选超限（该加前缀）」。
// 聚合内部**已经**算出每条的 `Reason`（`not_found`/`meta_missing`/`too_many_candidates`/`ambiguous`），
// 但 API 只输出计数 ⇒ 信息被丢弃。
func TestCacheFilesAPI_ExposesUnresolvedReasons(t *testing.T) {
	t.Parallel()
	w, _ := newCacheFilesFixture(t)
	pool := w.PoolByName(cacheWiringTestPool)
	commitCacheEntry(t, pool, cache.Entry{
		Volume: testBlobVolume, Path: "s/zz/yy/bad", Size: 1 << 20, State: cache.StateClean,
	})
	h := newCacheFilesHandlers(t, w, true)

	rr := doCacheFiles(t, h, string(accesskey.RoleAdmin), "/api/cache/pools/"+cacheWiringTestPool+"/files?limit=50")
	if rr.Code != http.StatusOK {
		t.Fatalf("files = %d body=%s", rr.Code, rr.Body.String())
	}
	var resp cacheFilesResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	var found bool
	for _, f := range resp.Files {
		if f.Unresolved == 0 {
			continue
		}
		found = true
		if f.UnresolvedReasons["not_found"] != f.Unresolved {
			t.Fatalf("原因分布与计数不一致：unresolved=%d reasons=%v", f.Unresolved, f.UnresolvedReasons)
		}
	}
	if !found {
		t.Fatalf("夹具应产生未解析条目：%+v", resp.Files)
	}
}

// TestParseCacheFileGridQuery_RejectsInvalidBasis 锁定显式 basis 非法必须 400（不静默回落
// 默认 4MiB）：旧实现 parseInt64 自定义十进制解析对 2^64 溢出回绕成 0/nil，且 parse 仅
// `err==nil && n>0` 才采用 ⇒ abc/0/负数/溢出全部被静默忽略。
func TestParseCacheFileGridQuery_RejectsInvalidBasis(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"abc", "0", "-1", "9223372036854775808", "18446744073709551616"} {
		req := httptest.NewRequest(http.MethodGet, "/api/cache/pools/p/file?volume=v&path=a&basis="+bad, nil)
		if _, err := parseCacheFileGridQuery(req); err == nil {
			t.Fatalf("非法 basis=%q 必须报错（不得静默回落默认）", bad)
		}
	}
	// 缺省 = 默认；合法正整数生效。
	req := httptest.NewRequest(http.MethodGet, "/api/cache/pools/p/file?volume=v&path=a", nil)
	q, err := parseCacheFileGridQuery(req)
	if err != nil || q.basis != cacheGridBasis {
		t.Fatalf("缺省 basis 应默认 %d, got %d err=%v", cacheGridBasis, q.basis, err)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/cache/pools/p/file?volume=v&path=a&basis=16", nil)
	q2, err := parseCacheFileGridQuery(req2)
	if err != nil || q2.basis != 16 {
		t.Fatalf("basis=16 应生效, got %d err=%v", q2.basis, err)
	}
}
