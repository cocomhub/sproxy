// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloud

// task_filter_test.go 锁定**服务端**任务过滤（卷 / 大小 / 文本 / 状态 + 分页）。
//
// 背景（2026-12-05）：v2 控制台的「卷」「大小」筛选项此前只作用于前端已取回的前 200 条 ——
// 数据一多，筛选结论就不是全量结论（"假筛选"），分页计数也随之低估。过滤必须在服务端全量上做。

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage/capacity"
)

// seedFilterTasks 直接注册任务（不触发真实下载）：4 条有卷 + 1 条未转存。
func seedFilterTasks(t *testing.T) *CloudDownloadManager {
	t.Helper()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(filepath.Join(dir, "cap"), 16<<20, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, actionsTestConfig())
	add := func(id, name, status string, size int64, vol string) {
		task := &CloudTask{ID: id, URL: "https://example.com/" + id, Filename: name, Status: status, TotalSize: size}
		if vol != "" {
			task.Transfer = &TransferSpec{Volume: vol, Path: "p/" + name}
		}
		mgr.mu.Lock()
		mgr.tasks[id] = task
		mgr.mu.Unlock()
	}
	add("t1", "small-a.mp4", "completed", 1024, "volA")
	add("t2", "small-b.mp4", "completed", 2048, "volB")
	add("t3", "big-c.mp4", "completed", 10<<20, "volA")
	add("t4", "fail-d.mp4", "failed", 4096, "volB")
	add("t5", "untransfered.mp4", "completed", 0, "")
	return mgr
}

func TestQueryTasks_VolumeAndSizeFilters(t *testing.T) {
	t.Parallel()
	mgr := seedFilterTasks(t)

	// 卷过滤（服务端）。
	got, total := mgr.QueryTasks(TaskFilter{Volume: "volA"}, "")
	if total != 2 || len(got) != 2 {
		t.Fatalf("Volume=volA 应 2 条，实际 total=%d len=%d", total, len(got))
	}
	// 未转存（__none__）。
	got, total = mgr.QueryTasks(TaskFilter{Volume: "__none__"}, "")
	if total != 1 || got[0].ID != "t5" {
		t.Fatalf("__none__ 应只有 t5，实际 total=%d", total)
	}
	// 大小区间 [0, 4096) ⇒ small-a / small-b（4096 是上界不含；**大小未知的 t5 不算**）。
	if _, total = mgr.QueryTasks(TaskFilter{MaxSize: 4096}, ""); total != 2 {
		t.Fatalf("MaxSize=4096 应 2 条（未知大小不参与区间），实际 %d", total)
	}
	// 区间 [4096, +∞) ⇒ fail-d(4096) / big-c(10MiB)；未知大小的 t5 不算。
	if _, total = mgr.QueryTasks(TaskFilter{MinSize: 4096}, ""); total != 2 {
		t.Fatalf("MinSize=4096 应 2 条（未知大小不参与区间），实际 %d", total)
	}
	// 未知大小。
	got, total = mgr.QueryTasks(TaskFilter{UnknownSize: true}, "")
	if total != 1 || got[0].ID != "t5" {
		t.Fatalf("UnknownSize 应只有 t5，实际 total=%d", total)
	}
	// 组合：卷 + 状态。
	if _, total = mgr.QueryTasks(TaskFilter{Volume: "volB", Status: "failed"}, ""); total != 1 {
		t.Fatalf("volB+failed 应 1 条，实际 %d", total)
	}
	// 组合：卷 + 文本（文本在文件名上）。
	if _, total = mgr.QueryTasks(TaskFilter{Volume: "volA", Q: "big"}, ""); total != 1 {
		t.Fatalf("volA+q=big 应 1 条，实际 %d", total)
	}
}

func TestQueryTasks_PaginationAfterFilter(t *testing.T) {
	t.Parallel()
	mgr := seedFilterTasks(t)
	// 过滤后分页：total 是匹配总数（不是全量 5）。
	page, total := mgr.QueryTasks(TaskFilter{Volume: "volA", Limit: 1}, "")
	if total != 2 || len(page) != 1 {
		t.Fatalf("volA 分页：total=%d len=%d，期望 2/1", total, len(page))
	}
	page2, total2 := mgr.QueryTasks(TaskFilter{Volume: "volA", Offset: 1, Limit: 1}, "")
	if total2 != 2 || len(page2) != 1 || page2[0].ID == page[0].ID {
		t.Fatalf("第二页应接着第一页：total=%d len=%d", total2, len(page2))
	}
}

func TestVolumeCounts_IgnoresVolumeFilter(t *testing.T) {
	t.Parallel()
	mgr := seedFilterTasks(t)
	// 计数**忽略** Volume 过滤（否则切到某卷后其它卷的计数全是 0，卷筛选条就没法用了）。
	counts := mgr.VolumeCounts(TaskFilter{Volume: "volA"}, "")
	if counts["volA"] != 2 || counts["volB"] != 2 || counts["__none__"] != 1 {
		t.Fatalf("卷计数不符：%+v", counts)
	}
	// 但**尊重**其它过滤条件（状态）。
	failed := mgr.VolumeCounts(TaskFilter{Status: "failed"}, "")
	if failed["volB"] != 1 || failed["volA"] != 0 {
		t.Fatalf("状态过滤下的卷计数不符：%+v", failed)
	}
}

// TestQueryTasks_SortingIsServerSide：排序必须作用于**全量**（否则只是"这一页的排序"）。
func TestQueryTasks_SortingIsServerSide(t *testing.T) {
	t.Parallel()
	mgr := seedFilterTasks(t)

	// size 升序：small-a(1024) < small-b(2048) < fail-d(4096) < untransfered(0，未知=0 参与排序) < big-c(10MiB)
	got, _ := mgr.QueryTasks(TaskFilter{Sort: "size", Order: "asc", Limit: 0}, "")
	if len(got) != 5 || got[0].TotalSize > got[1].TotalSize {
		t.Fatalf("size 升序不符：%v", sizesOf(got))
	}
	// 取「前 2 条」时必须是**全量排序后**的前 2 条（不是先取 2 条再排）。
	top2, total := mgr.QueryTasks(TaskFilter{Sort: "size", Order: "asc", Limit: 2}, "")
	if total != 5 || len(top2) != 2 || top2[0].TotalSize > top2[1].TotalSize {
		t.Fatalf("分页+排序不符：total=%d sizes=%v", total, sizesOf(top2))
	}
	// name 降序：small-b > small-a（字典序）。
	byName, _ := mgr.QueryTasks(TaskFilter{Sort: "name", Order: "desc", Limit: 1}, "")
	if byName[0].Filename != "untransfered.mp4" {
		t.Fatalf("name 降序首条应为 untransfered.mp4，实际 %s", byName[0].Filename)
	}
}

func sizesOf(list []*CloudTask) []int64 {
	out := make([]int64, 0, len(list))
	for _, t := range list {
		out = append(out, t.TotalSize)
	}
	return out
}

// TestQueryTasks_SinceFiltersByUpdatedAt：`since` 过滤（KPI「近 1 小时失败数」）必须服务端生效，
// 否则前端只能对已取回的一页计数 —— 任务一多就少算。
func TestQueryTasks_SinceFiltersByUpdatedAt(t *testing.T) {
	t.Parallel()
	mgr := seedFilterTasks(t)
	now := time.Now()
	mgr.mu.Lock()
	// 夹具默认 UpdatedAt 为零值 ⇒ 先统一设为「刚刚」，再把 t1 设旧。
	for _, tk := range mgr.tasks {
		tk.UpdatedAt = now
	}
	mgr.tasks["t1"].UpdatedAt = now.Add(-2 * time.Hour)   // 旧
	mgr.tasks["t4"].UpdatedAt = now.Add(-1 * time.Minute) // 新（failed）
	mgr.mu.Unlock()

	since := now.Add(-time.Hour)
	got, total := mgr.QueryTasks(TaskFilter{Since: since}, "")
	if total != 4 || len(got) != 4 {
		t.Fatalf("Since=1h 前应 4 条（只有 t1 被排除），实际 total=%d len=%d", total, len(got))
	}
	// 与状态组合：近 1h 的 failed。
	got, total = mgr.QueryTasks(TaskFilter{Since: since, Status: "failed"}, "")
	if total != 1 || got[0].ID != "t4" {
		t.Fatalf("近 1h failed 应只有 t4，实际 total=%d", total)
	}
	// 零值 Since ⇒ 不过滤（向后兼容）。
	if _, total = mgr.QueryTasks(TaskFilter{}, ""); total != 5 {
		t.Fatalf("Since 零值不应过滤，实际 total=%d", total)
	}
}
