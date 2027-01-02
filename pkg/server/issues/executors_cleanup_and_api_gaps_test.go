// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package issues

// executors_cleanup_and_api_gaps_test.go 补齐事项执行器/API 的未覆盖分支：
//   - BlobCleanupDeleter（0%）：未知卷/空 FS 拒绝；经 Innermost 解包到物理 FS 删除（PrefixFS 路径）；
//   - runBlobCleanup（0%）：缺卷名/blob 路径、未注入 DeleteBlob、成功、普通错误传播、
//     **fs.ErrNotExist 视为已清理（幂等，回归）**；
//   - runStrayMetaPreview（0%）：未注入/缺卷名/预检失败/空摘要/有摘要（均 ErrNotApplicable 或包装）；
//   - NewIssuesExecutors（50%）：9 种 kind 注册齐全 + 不适用 kind 返回 ErrNotApplicable；
//   - handleStats / SetCenter / ResolveIssue / Center.logger / anomalyAdvice / IssueKindForAnomaly。

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// TestBlobCleanupDeleter_UsesInnermostPhysicalFS 锁定：取卷视图后必须解包到最内层物理 FS，
// 按传入的物理路径删除；卷不可用/空视图 fail-closed。
func TestBlobCleanupDeleter_UsesInnermostPhysicalFS(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	local := syncpkg.NewLocalFS(base, slog.Default())
	target := filepath.Join(base, "pre", "c1", "blob1")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("ciphertext"), 0o600); err != nil {
		t.Fatal(err)
	}
	// 模拟装饰链：PrefixFS 包装原始 LocalFS；Innermost 解包后应按原始键（pre/c1/blob1）删除。
	view := syncpkg.NewPrefixFS(local, "pre/")
	l := &fakeLister{vs: map[string]syncpkg.FS{
		"sd":    view,
		"nilfs": nil,
	}}
	del := BlobCleanupDeleter(l)
	ctx := context.Background()

	if err := del(ctx, "ghost", "c1/blob1"); err == nil || !strings.Contains(err.Error(), "当前不可用") {
		t.Fatalf("未知卷应报当前不可用，got %v", err)
	}
	if err := del(ctx, "nilfs", "c1/blob1"); err == nil || !strings.Contains(err.Error(), "当前不可用") {
		t.Fatalf("nil 视图应报当前不可用，got %v", err)
	}
	if err := del(ctx, "sd", "pre/c1/blob1"); err != nil {
		t.Fatalf("删除物理 blob 失败: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("物理 blob 应已删除，stat err=%v", err)
	}
	// 再次删除：底层 LocalFS.Delete 返回 fs.ErrNotExist（幂等归一由 runBlobCleanup 负责）。
	if err := del(ctx, "sd", "pre/c1/blob1"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("重复删除底层应返回 ErrNotExist，got %v", err)
	}
}

// TestIssuesExecutors_BlobCleanupIdempotentAndValidation 锁定 runBlobCleanup 各分支与幂等契约。
func TestIssuesExecutors_BlobCleanupIdempotentAndValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := ExecutorDeps{}
	if err := runBlobCleanup(ctx, d, Item{Path: "p"}); err == nil || !strings.Contains(err.Error(), "缺少卷名或 blob 路径") {
		t.Fatalf("缺卷名应拒绝，got %v", err)
	}
	if err := runBlobCleanup(ctx, d, Item{Volume: "v"}); err == nil || !strings.Contains(err.Error(), "缺少卷名或 blob 路径") {
		t.Fatalf("缺 blob 路径应拒绝，got %v", err)
	}
	if err := runBlobCleanup(ctx, d, Item{Volume: "v", Path: "p"}); err == nil || !strings.Contains(err.Error(), "未注入 blob 删除能力") {
		t.Fatalf("未注入 DeleteBlob 应拒绝，got %v", err)
	}

	// 普通错误必须传播（退避重试）。
	boom := errors.New("远端 5xx")
	d.DeleteBlob = func(context.Context, string, string) error { return boom }
	if err := runBlobCleanup(ctx, d, Item{Volume: "v", Path: "p", Kind: KindBlobCleanupFailed}); !errors.Is(err, boom) {
		t.Fatalf("普通错误应原样传播，got %v", err)
	}

	// 幂等回归：对象已不存在（包装后的 fs.ErrNotExist）⇒ 视为已清理返回 nil。
	d.DeleteBlob = func(context.Context, string, string) error {
		return &fs.PathError{Op: "remove", Path: "p", Err: fs.ErrNotExist}
	}
	if err := runBlobCleanup(ctx, d, Item{Volume: "v", Path: "p", Kind: KindBlobCleanupFailed}); err != nil {
		t.Fatalf("ErrNotExist 应视为已清理返回 nil，got %v", err)
	}

	// 成功删除 ⇒ nil 且记录参数。
	var gotVol, gotPath string
	d.DeleteBlob = func(_ context.Context, vol, path string) error {
		gotVol, gotPath = vol, path
		return nil
	}
	if err := runBlobCleanup(ctx, d, Item{Volume: "volA", Path: "c1/blob", Kind: KindBlobCleanupFailed}); err != nil {
		t.Fatalf("成功删除应 nil，got %v", err)
	}
	if gotVol != "volA" || gotPath != "c1/blob" {
		t.Fatalf("应透传卷名与 blob 路径，got %q/%q", gotVol, gotPath)
	}
}

// TestIssuesExecutors_StrayMetaPreview 锁定索引外 meta 只做预检（绝不自动删）的各分支。
func TestIssuesExecutors_StrayMetaPreview(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if err := runStrayMetaPreview(ctx, ExecutorDeps{}, Item{Volume: "v"}); !errors.Is(err, ErrNotApplicable) || !strings.Contains(err.Error(), "未注入索引外 meta 预检器") {
		t.Fatalf("未注入预检器应 ErrNotApplicable，got %v", err)
	}
	preview := func(context.Context, string) (string, error) { return "summary", nil }
	if err := runStrayMetaPreview(ctx, ExecutorDeps{PreviewStrayMetaReclaim: preview}, Item{}); !errors.Is(err, ErrNotApplicable) || !strings.Contains(err.Error(), "缺少卷名") {
		t.Fatalf("缺卷名应 ErrNotApplicable，got %v", err)
	}
	boom := errors.New("preview failed")
	if err := runStrayMetaPreview(ctx, ExecutorDeps{PreviewStrayMetaReclaim: func(context.Context, string) (string, error) {
		return "", boom
	}}, Item{Volume: "v"}); !errors.Is(err, boom) || !strings.Contains(err.Error(), "索引外 meta 预检失败") {
		t.Fatalf("预检失败应包装错误，got %v", err)
	}
	if err := runStrayMetaPreview(ctx, ExecutorDeps{PreviewStrayMetaReclaim: func(context.Context, string) (string, error) {
		return "", nil
	}}, Item{Volume: "v"}); !errors.Is(err, ErrNotApplicable) || !strings.Contains(err.Error(), "预检未发现可回收") {
		t.Fatalf("空摘要应 ErrNotApplicable，got %v", err)
	}
	if err := runStrayMetaPreview(ctx, ExecutorDeps{PreviewStrayMetaReclaim: func(context.Context, string) (string, error) {
		return "3 个候选（命令：sclient volume reclaim-stray --volume v）", nil
	}}, Item{Volume: "v"}); !errors.Is(err, ErrNotApplicable) || !strings.Contains(err.Error(), "reclaim-stray") {
		t.Fatalf("有摘要应带候选信息返回 ErrNotApplicable，got %v", err)
	}
}

// TestIssuesExecutors_RegistryKinds 锁定执行器注册表完整性与「不适用」kind 的显式哨兵。
func TestIssuesExecutors_RegistryKinds(t *testing.T) {
	t.Parallel()
	execs := NewIssuesExecutors(ExecutorDeps{})
	wantKinds := []Kind{
		KindDirMetaCleanupFailed,
		KindBlobMD5Unconverged,
		KindBlobPendingVerify,
		KindBlobCleanupFailed,
		KindCloudDownloadFailed,
		KindBlobChunkMissing,
		KindBlobMissingUnattributed,
		KindBlobStrayMeta,
		KindBlobParityMissing,
	}
	for _, k := range wantKinds {
		if _, ok := execs[k]; !ok {
			t.Fatalf("执行器注册表缺少 kind=%s", k)
		}
	}
	for _, k := range []Kind{KindBlobMissingUnattributed, KindBlobParityMissing} {
		if err := execs[k](context.Background(), Item{Volume: "v", Path: "p"}); !errors.Is(err, ErrNotApplicable) {
			t.Fatalf("kind=%s 应返回 ErrNotApplicable，got %v", k, err)
		}
	}
	if err := execs[KindBlobStrayMeta](context.Background(), Item{Volume: "v"}); !errors.Is(err, ErrNotApplicable) {
		t.Fatalf("KindBlobStrayMeta 未注入预检器应 ErrNotApplicable，got %v", err)
	}
	if err := execs[KindBlobCleanupFailed](context.Background(), Item{Volume: "v", Path: "p"}); err == nil {
		t.Fatal("KindBlobCleanupFailed 未注入 DeleteBlob 应报错")
	}
}

// TestIssuesAPI_StatsCenterResolveAndAdvice 覆盖 handleStats/SetCenter/ResolveIssue/logger/建议映射。
func TestIssuesAPI_StatsCenterResolveAndAdvice(t *testing.T) {
	t.Parallel()
	// nil API 的写方法安全。
	var nilAPI *API
	nilAPI.SetCenter(nil)
	nilAPI.SetAuditor(nil)
	// 未装配 center ⇒ stats 503。
	api := NewIssuesAPI(nil)
	rec := httptest.NewRecorder()
	api.handleStats(rec, httptest.NewRequest(http.MethodGet, "/api/issues/stats", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("未装配应 503，got %d", rec.Code)
	}
	// 装配 center 后统计 open=1。
	center := NewIssueCenter("")
	if center.logger() == nil {
		t.Fatal("logger() 不应返回 nil")
	}
	api.SetCenter(center)
	center.ReportStorageIssue("volA", string(KindBlobCleanupFailed), "c1/blob", "detail", true)
	rec = httptest.NewRecorder()
	api.handleStats(rec, httptest.NewRequest(http.MethodGet, "/api/issues/stats", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("装配后 stats 应 200，got %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Stats map[string]int `json:"stats"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("stats 响应非 JSON: %v", err)
	}
	if body.Stats[string(StatusOpen)] != 1 {
		t.Fatalf("stats 应含 open=1，got %+v", body.Stats)
	}

	// ResolveIssue：nil center / 未知 id ⇒ false；真实 id ⇒ true。
	var nilCenter *Center
	if nilCenter.ResolveIssue("x", "note") {
		t.Fatal("nil Center.ResolveIssue 应 false")
	}
	if center.ResolveIssue("missing", "note") {
		t.Fatal("未知 id 应 false")
	}
	items := center.Manager().List(ListFilter{})
	if len(items) != 1 {
		t.Fatalf("应登记 1 条事项，got %d", len(items))
	}
	if !center.ResolveIssue(items[0].ID, "人工已清理") {
		t.Fatal("有效 id 应 resolve 成功")
	}

	// anomalyAdvice：六种已登记异常都有建议，未知码返回空。
	for _, code := range []string{
		syncpkg.AnomalyDirMetaAmbiguous,
		syncpkg.AnomalyContainerNotIndexed,
		syncpkg.AnomalyParentUnresolved,
		syncpkg.AnomalyMetaUnreadable,
		syncpkg.AnomalyBlobMissing,
		syncpkg.AnomalySizeMismatch,
	} {
		if anomalyAdvice(code) == "" {
			t.Fatalf("anomalyAdvice(%s) 不应为空", code)
		}
	}
	if anomalyAdvice("unknown-code") != "" {
		t.Fatal("未知异常码建议应为空")
	}

	// IssueKindForAnomaly：各异常码的 (kind, retryable, register) 口径。
	cases := []struct {
		code     string
		kind     Kind
		retry    bool
		register bool
	}{
		{syncpkg.AnomalyDirMetaAmbiguous, KindDirMetaAmbiguous, false, true},
		{syncpkg.AnomalyContainerNotIndexed, KindContainerNotIndexed, true, true},
		{syncpkg.AnomalyParentUnresolved, KindOther, false, true},
		{syncpkg.AnomalyMetaUnreadable, KindOther, false, true},
		{syncpkg.AnomalyBlobMissing, KindOther, false, true},
		{syncpkg.AnomalySizeMismatch, KindOther, false, true},
		{"blob_orphan", "", false, false},
	}
	for _, c := range cases {
		k, r, reg := IssueKindForAnomaly(c.code)
		if k != c.kind || r != c.retry || reg != c.register {
			t.Fatalf("IssueKindForAnomaly(%s)=(%q,%v,%v) want (%q,%v,%v)", c.code, k, r, reg, c.kind, c.retry, c.register)
		}
	}
}
