// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package e2e

// v2_upload_stage_recovery_e2e_test.go —— 上传全链路阶段进度 + 分块自愈 + 文本预览 Range。
//
// 覆盖：
//  1. 小文件（POST /upload）在途时轮询 /upload/status?filename，展示服务端阶段与进度；
//  2. 分块上传：should_retry 重试、complete mismatch_chunks 只重传坏分片、服务端写入阶段可见；
//  3. 文本预览用 Range 只取前段，不整文件下载。

import (
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/mxschmitt/playwright-go"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

func TestV2Upload_SimpleShowsServerStageProgress(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page := setupV2UploadTestPage(t, baseURL, "#/files")

	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseUpload := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseUpload)
	var statusQueries atomic.Value
	if err := page.Route("**/upload**", func(route playwright.Route) {
		path := strings.Split(route.Request().URL(), "?")[0]
		if strings.HasSuffix(path, "/upload/status") {
			statusQueries.Store(route.Request().URL())
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK),
				Body: playwright.String(`{"success":true,"filename":"stage-small.txt","stage":"encrypt",` +
					`"encrypt_done":5,"encrypt_total":10}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		if strings.HasSuffix(path, "/upload") {
			<-release
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"success":true,"outcome":"created"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
			return
		}
		_ = route.Continue()
	}); err != nil {
		t.Fatalf("Route upload: %v", err)
	}

	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "stage-small.txt", MimeType: "text/plain", Buffer: []byte("stage"),
	}}); err != nil {
		t.Fatalf("选择上传文件: %v", err)
	}
	if err := waitLoc(page, "#v2-uploads .up-row[data-file='stage-small.txt'][data-state='running']",
		playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("上传行未进入 running: %v", err)
	}
	// 服务端阶段每 1s 轮询一次：首次命中后展示「服务端加密 50%」+ 进度条 50%。
	if err := waitEval(page, `() => {
		const row = document.querySelector('#v2-uploads .up-row[data-file="stage-small.txt"]');
		return !!row && row.getAttribute('data-stage') === 'encrypt' &&
			(row.querySelector('.up-info') || {}).textContent.indexOf('服务端加密 50%') >= 0 &&
			(row.querySelector('.bar i') || {}).style.width === '50%';
	}`); err != nil {
		v, _ := page.Evaluate(`() => {
			const r = document.querySelector('#v2-uploads .up-row[data-file="stage-small.txt"]');
			return r ? { stage: r.getAttribute('data-stage'), info: (r.querySelector('.up-info') || {}).textContent,
				w: (r.querySelector('.bar i') || {}).style.width } : 'no-row';
		}`, nil)
		t.Fatalf("小文件上传未展示服务端阶段进度（%v）: %v", v, err)
	}
	if q, _ := statusQueries.Load().(string); !strings.Contains(q, "filename=stage-small.txt") {
		t.Fatalf("阶段查询应按 filename 查询：got %q", q)
	}
	// 放行上传：成功后行移除 + 已上传播报/结果 toast。
	releaseUpload()
	if err := waitEval(page, `() => !document.querySelector('#v2-uploads .up-row[data-file="stage-small.txt"]')`); err != nil {
		t.Fatalf("上传成功后行未移除: %v", err)
	}
	if live, _ := page.Locator("#v2-live").TextContent(); !strings.Contains(live, "已上传") {
		t.Fatalf("上传成功应播报已上传，got %q", live)
	}
}

func TestV2Upload_ChunkedRetriesAndRepairsMismatchWithStage(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page := setupV2UploadTestPage(t, baseURL, "#/files")
	// 降低阈值让 3 KiB 文件走分块协议（测试聚焦协议/状态机，不搬运 8MiB 数据）。
	if _, err := page.Evaluate(`() => { window.v2chunked.SIMPLE_LIMIT = 2048; return true; }`, nil); err != nil {
		t.Fatalf("调整分块阈值: %v", err)
	}

	releaseComplete := make(chan struct{})
	var releaseCompleteOnce sync.Once
	releaseCompleteFn := func() { releaseCompleteOnce.Do(func() { close(releaseComplete) }) }
	t.Cleanup(releaseCompleteFn)
	releaseRepair := make(chan struct{})
	var releaseRepairOnce sync.Once
	releaseRepairFn := func() { releaseRepairOnce.Do(func() { close(releaseRepair) }) }
	t.Cleanup(releaseRepairFn)
	var chunkCalls atomic.Int64
	var completeCalls atomic.Int64
	var repairHeld atomic.Bool
	if err := page.Route("**/upload**", func(route playwright.Route) {
		path := strings.Split(route.Request().URL(), "?")[0]
		switch {
		case strings.HasSuffix(path, "/upload/init"):
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"success":true,"upload_id":"e2e-sess","chunk_size":1024}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		case strings.HasSuffix(path, "/upload/status"):
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status: playwright.Int(http.StatusOK),
				Body: playwright.String(`{"success":true,"stage":"encrypt","encrypt_done":2,` +
					`"encrypt_total":4}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		case strings.HasSuffix(path, "/upload/chunk"):
			n := chunkCalls.Add(1)
			if n == 1 { // 首次分块 200 + should_retry → 必须重试而非静默成功
				_ = route.Fulfill(playwright.RouteFulfillOptions{
					Status:  playwright.Int(http.StatusOK),
					Body:    playwright.String(`{"success":false,"should_retry":true,"message":"分块校验不匹配"}`),
					Headers: map[string]string{"Content-Type": "application/json"},
				})
				return
			}
			if n == 5 { // complete mismatch 后重传坏分片：在此停住以观察修复态
				repairHeld.Store(true)
				<-releaseRepair
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"success":true}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		case strings.HasSuffix(path, "/upload/complete"):
			c := completeCalls.Add(1)
			if c == 1 {
				<-releaseComplete
				_ = route.Fulfill(playwright.RouteFulfillOptions{
					Status: playwright.Int(http.StatusBadRequest),
					Body: playwright.String(`{"success":false,"mismatch_chunks":[1],` +
						`"message":"文件校验失败"}`),
					Headers: map[string]string{"Content-Type": "application/json"},
				})
				return
			}
			_ = route.Fulfill(playwright.RouteFulfillOptions{
				Status:  playwright.Int(http.StatusOK),
				Body:    playwright.String(`{"success":true,"outcome":"created"}`),
				Headers: map[string]string{"Content-Type": "application/json"},
			})
		default:
			_ = route.Continue()
		}
	}); err != nil {
		t.Fatalf("Route upload: %v", err)
	}

	payload := strings.Repeat("x", 3000)
	if err := page.Locator("#v2-upload-input").SetInputFiles([]playwright.InputFile{{
		Name: "repair.bin", MimeType: "application/octet-stream", Buffer: []byte(payload),
	}}); err != nil {
		t.Fatalf("选择上传文件: %v", err)
	}
	// complete #1 被停住：此时阶段轮询应展示「服务端加密 50%」，且服务端阶段暂停按钮隐藏。
	if err := waitEval(page, `() => {
		const row = document.querySelector('#v2-uploads .up-row[data-file="repair.bin"]');
		if (!row) { return false; }
		const info = (row.querySelector('.up-info') || {}).textContent || '';
		const pause = Array.from(row.querySelectorAll('button')).find(b => (b.textContent || '').trim() === '暂停');
		return row.getAttribute('data-stage') === 'encrypt' && info.indexOf('服务端加密 50%') >= 0 &&
			!!pause && pause.hidden === true;
	}`); err != nil {
		v, _ := page.Evaluate(`() => {
			const r = document.querySelector('#v2-uploads .up-row[data-file="repair.bin"]');
			return r ? { stage: r.getAttribute('data-stage'), info: (r.querySelector('.up-info') || {}).textContent,
				btns: Array.from(r.querySelectorAll('button')).map(b => ({ t: b.textContent, h: b.hidden })) } : 'no-row';
		}`, nil)
		t.Fatalf("服务端阶段态不符（%v）: %v", v, err)
	}
	releaseCompleteFn()

	testutil.WaitFor(t, e2eWindow(0), repairHeld.Load, "complete mismatch 后应重传坏分片")
	if err := waitEval(page, `() => {
		const row = document.querySelector('#v2-uploads .up-row[data-file="repair.bin"]');
		return !!row && row.getAttribute('data-phase') === 'repair' &&
			(row.querySelector('.up-info') || {}).textContent.indexOf('修复校验失败的分片（1 个）') >= 0;
	}`); err != nil {
		v, _ := page.Evaluate(`() => {
			const r = document.querySelector('#v2-uploads .up-row[data-file="repair.bin"]');
			return r ? { phase: r.getAttribute('data-phase'), info: (r.querySelector('.up-info') || {}).textContent } : 'no-row';
		}`, nil)
		t.Fatalf("坏分片修复态未展示（%v）: %v", v, err)
	}
	// 修复期间给用户暂停入口（再次恢复可见）。
	if vis, _ := page.Evaluate(`() => {
		const r = document.querySelector('#v2-uploads .up-row[data-file="repair.bin"]');
		const b = r && Array.from(r.querySelectorAll('button')).find(x => (x.textContent || '').trim() === '暂停');
		return !!b && b.hidden === false;
	}`, nil); vis != true {
		t.Fatalf("坏分片重传阶段应提供暂停按钮")
	}
	releaseRepairFn()
	if err := waitEval(page, `() => !document.querySelector('#v2-uploads .up-row[data-file="repair.bin"]')`); err != nil {
		t.Fatalf("修复后上传未成功收口: %v", err)
	}
	if got := chunkCalls.Load(); got != 5 {
		t.Fatalf("分块请求数应为 5（1 次 should_retry + 3 块初始 + 1 块修复），got %d", got)
	}
	if got := completeCalls.Load(); got != 2 {
		t.Fatalf("complete 应调用 2 次（初始 + mismatch 修复后），got %d", got)
	}
}

func TestV2Preview_TextUsesRangeHeader(t *testing.T) {
	t.Parallel()
	baseURL, _, cleanup := testServerCfg(t, nil)
	defer cleanup()
	page := setupV2UploadTestPage(t, baseURL, "#/files")
	body := `{"files":[{"name":"big.log","size":1000000,"is_dir":false,"mod_time":1796850000,"checksum":"c1","volume":"default"}],"total":1}`
	if err := page.Route("**/api/files?*", func(route playwright.Route) {
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusOK), Body: playwright.String(body),
			Headers: map[string]string{"Content-Type": "application/json"},
		})
	}); err != nil {
		t.Fatalf("Route files: %v", err)
	}
	var rangeSeen atomic.Value
	if err := page.Route("**/download**", func(route playwright.Route) {
		h := route.Request().Headers()
		r := h["range"]
		if r == "" {
			r = h["Range"]
		}
		rangeSeen.Store(r)
		_ = route.Fulfill(playwright.RouteFulfillOptions{
			Status: playwright.Int(http.StatusPartialContent),
			Body:   playwright.String("range-preview-body"),
			Headers: map[string]string{
				"Content-Type":  "text/plain",
				"Content-Range": "bytes 0-16/1000000",
			},
		})
	}); err != nil {
		t.Fatalf("Route download: %v", err)
	}
	if _, err := page.Reload(); err != nil {
		t.Fatalf("刷新加载固定文件列表: %v", err)
	}
	if err := waitLoc(page, "#v2-file-body tr[data-name='big.log'] a[data-preview]",
		playwright.WaitForSelectorStateVisible, float64(e2eWindow(0).Milliseconds())); err != nil {
		t.Fatalf("文件行未渲染: %v", err)
	}
	if err := page.Locator("#v2-file-body tr[data-name='big.log'] a[data-preview]").Click(); err != nil {
		t.Fatalf("点击预览: %v", err)
	}
	if err := waitLoc(page, "#v2-preview", playwright.WaitForSelectorStateVisible, 5000); err != nil {
		t.Fatalf("预览层未打开: %v", err)
	}
	if err := waitEval(page, `() => {
		const t = document.getElementById('v2-pv-text');
		return !!t && !t.hidden && (t.textContent || '').indexOf('range-preview-body') >= 0;
	}`); err != nil {
		got, _ := page.Evaluate(`() => ({ text: (document.getElementById('v2-pv-text') || {}).textContent,
			title: (document.getElementById('v2-pv-text') || {}).title,
			msg: (document.getElementById('v2-pv-msg') || {}).textContent })`, nil)
		t.Fatalf("文本预览未显示 Range 返回内容（range=%v, got=%v）: %v", rangeSeen.Load(), got, err)
	}
	if r, _ := rangeSeen.Load().(string); !strings.HasPrefix(r, "bytes=0-") {
		t.Fatalf("文本预览必须带 Range 限读（bytes=0-<limit>），got %q", r)
	}
}
