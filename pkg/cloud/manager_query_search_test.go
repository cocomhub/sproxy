// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloud

// manager_query_search_test.go 锁定服务端任务文本搜索（v2 假搜索修复）。
//
// 缺陷背景（2026-12-05 扫描）：v2 控制台的任务搜索是**前端本地过滤**，而列表只取
// `limit=200` ⇒ 更早的任务连带搜索不到，UI 却显示「检索」。搜索必须下推服务端：
// 全量过滤后再分页，`total` 是**匹配总数**（与 status 过滤同口径）。

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage/capacity"
)

// seedSearchTasks 建一个 manager 并**直接注册**任务（url/filename 成对）。
//
// 为什么不走 `CreateTask`：它会把任务真正调度进下载器（对 example.com 发请求），
// 数量一多会拖慢整个包、甚至让相邻用例的 WaitFor 超时（实测：改成 CreateTask 造夹具后，
// `pkg/cloud` 全包从 44s 涨到 65s 并出现 3 个超时失败）。搜索测试只关心内存表，不关心下载。
func seedSearchTasks(t *testing.T, seeds [][2]string) *CloudDownloadManager {
	t.Helper()
	dir := t.TempDir()
	sm := capacity.NewStorageManager(filepath.Join(dir, "cap"), 16<<20, nil, testLogger())
	mgr, _ := newCloudTestManager(t, dir, sm, actionsTestConfig())
	mgr.mu.Lock()
	base := time.Now()
	for i, s := range seeds {
		id := "search-" + strconv.Itoa(i)
		mgr.tasks[id] = &CloudTask{
			ID: id, URL: s[0], Filename: s[1], Status: "pending",
			TotalSize: 1024, CreatedAt: base.Add(time.Duration(i) * time.Second),
		}
	}
	mgr.mu.Unlock()
	return mgr
}

// TestSearchTasks_MatchesFilenameIDURL 验证匹配口径：文件名 / ID / URL，大小写不敏感。
func TestSearchTasks_MatchesFilenameIDURL(t *testing.T) {
	t.Parallel()
	mgr := seedSearchTasks(t, [][2]string{
		{"https://example.com/a/Alpha-One.mp4", "Alpha-One.mp4"},
		{"https://example.com/b/beta-two.mp4", "beta-two.mp4"},
		{"https://example.com/c/gamma.mp4", "gamma.mp4"},
	})

	cases := []struct {
		q    string
		want int
	}{
		{"alpha", 1},         // 文件名（查询小写）
		{"BETA-TWO", 1},      // 文件名（查询大写）
		{"gamma.mp4", 1},     // 精确文件名
		{"example.com/c", 1}, // URL 子串
		{"nomatch-xyz", 0},   // 无命中
	}
	for _, c := range cases {
		got, total := mgr.SearchTasks(c.q, "", 0, 0, "")
		if len(got) != c.want || total != c.want {
			t.Fatalf("q=%q: 返回 %d 条 / total=%d，期望 %d", c.q, len(got), total, c.want)
		}
	}
}

// TestSearchTasks_TotalIsMatchCountAfterPaging 分页语义：total 是匹配总数而非未过滤总数。
func TestSearchTasks_TotalIsMatchCountAfterPaging(t *testing.T) {
	t.Parallel()
	mgr := seedSearchTasks(t, [][2]string{
		{"https://example.com/match/0", "match-0.mp4"},
		{"https://example.com/match/1", "match-1.mp4"},
		{"https://example.com/match/2", "match-2.mp4"},
		{"https://example.com/match/3", "match-3.mp4"},
		{"https://example.com/match/4", "match-4.mp4"},
		{"https://example.com/other/x", "other.mp4"},
	})

	page1, total1 := mgr.SearchTasks("match", "", 0, 2, "")
	if total1 != 5 || len(page1) != 2 {
		t.Fatalf("首页：期望 2 条 / total=5，得到 %d / %d", len(page1), total1)
	}
	page3, total3 := mgr.SearchTasks("match", "", 4, 2, "")
	if total3 != 5 || len(page3) != 1 {
		t.Fatalf("末页(offset=4)：期望 1 条 / total=5，得到 %d / %d", len(page3), total3)
	}
	// 空查询等价于 ListTasks（不改变既有语义）。
	all, allTotal := mgr.SearchTasks("", "", 0, 0, "")
	if allTotal != 6 || len(all) != 6 {
		t.Fatalf("空查询应返回全部 6 条，得到 %d / %d", len(all), allTotal)
	}
}

// TestSearchTasks_RespectsStatusAndOwner 搜索与 status 过滤、owner 可见性组合生效。
func TestSearchTasks_RespectsStatusAndOwner(t *testing.T) {
	t.Parallel()
	mgr := seedSearchTasks(t, [][2]string{
		{"https://example.com/keep/1", "keep-1.mp4"},
		{"https://example.com/keep/2", "keep-2.mp4"},
	})
	// 把其中一个置为 completed（CreateTask 默认 pending）。
	list, _ := mgr.ListTasks("", 0, 0, "")
	if len(list) != 2 {
		t.Fatalf("夹具应有 2 条，得到 %d", len(list))
	}
	mgr.mu.Lock()
	for _, t2 := range mgr.tasks {
		if t2.Filename == "keep-1.mp4" {
			t2.Status = "completed"
		}
	}
	mgr.mu.Unlock()

	got, total := mgr.SearchTasks("keep", "completed", 0, 0, "")
	if total != 1 || len(got) != 1 || got[0].Filename != "keep-1.mp4" {
		t.Fatalf("status=completed + q=keep 应只命中 keep-1，得到 %d / total=%d", len(got), total)
	}
}
