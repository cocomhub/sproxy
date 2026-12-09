// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backupview

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	backupengine "github.com/cocomhub/sproxy/pkg/backup"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// TestParseBackupRequest_RejectsBadInput 锁定请求体校验：畸形 JSON / 缺 target。
func TestParseBackupRequest_RejectsBadInput(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want int
	}{
		{"畸形 JSON", "{not json", http.StatusBadRequest},
		{"缺 target", `{"source":"main"}`, http.StatusBadRequest},
		{"target 全空白", `{"target":"   "}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/backup", strings.NewReader(c.body))
		if _, ok := ParseBackupRequest(rec, r); ok {
			t.Fatalf("%s: 应拒绝", c.name)
		}
		if rec.Code != c.want {
			t.Fatalf("%s: code=%d want %d", c.name, rec.Code, c.want)
		}
	}
}

// TestParseBackupRequest_AcceptsMinimal 锁定最小合法请求体。
func TestParseBackupRequest_AcceptsMinimal(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/backup", strings.NewReader(`{"target":"main"}`))
	req, ok := ParseBackupRequest(rec, r)
	if !ok || req == nil || req.Target != "main" {
		t.Fatalf("最小请求体应被接受，得到 %+v ok=%v", req, ok)
	}
}

// TestParseBackupRequest_OversizeRejected 锁定 1 MiB 请求体上限。
func TestParseBackupRequest_OversizeRejected(t *testing.T) {
	t.Parallel()
	big := `{"target":"` + strings.Repeat("a", 1<<21) + `"}`
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/backup", strings.NewReader(big))
	if _, ok := ParseBackupRequest(rec, r); ok {
		t.Fatal("超过 1 MiB 的请求体必须被拒绝")
	}
}

// TestReportToAPI_MapsFields 锁定引擎报告 → API 形态（错误串化、计数保留）。
func TestReportToAPI_MapsFields(t *testing.T) {
	t.Parallel()
	rep := &backupengine.Report{
		Files:   1,
		Bytes:   42,
		Skipped: 1,
		Failed:  1,
		Errors:  []backupengine.FileError{{Path: "user/a.bin", Err: errors.New("boom")}},
	}
	got := ReportToAPI(rep)
	if got == nil {
		t.Fatal("ReportToAPI 不应返回 nil")
	}
	if got.Files != 1 || got.Skipped != 1 || got.Failed != 1 || got.Bytes != 42 {
		t.Fatalf("计数不符: %+v", got)
	}
	if len(got.Errors) != 1 {
		t.Fatalf("错误应保留 1 条: %+v", got.Errors)
	}
}

// TestReportToAPI_NilSafe 锁定 nil 报告不 panic。
func TestReportToAPI_NilSafe(t *testing.T) {
	t.Parallel()
	if got := ReportToAPI(nil); got == nil {
		t.Fatal("nil 报告应返回非 nil（全 0）")
	}
}

// TestHandleBackup_NotConfigured 锁定未装配卷集 ⇒ 明确拒绝（不 panic、不 200）。
//
// 具体状态由权限门先命中：volSet 为 nil ⇒ 源卷解析失败 ⇒ 403「卷不可用或无权访问」
// （不泄露装配细节）；关键是**不 panic、不 500、不 200**。
func TestHandleBackup_NotConfigured(t *testing.T) {
	t.Parallel()
	s := &Service{}
	rec := httptest.NewRecorder()
	s.HandleBackup(rec, httptest.NewRequest(http.MethodPost, "/api/backup", strings.NewReader(`{"target":"main"}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code=%d want 403（body=%s）", rec.Code, rec.Body.String())
	}
}

// TestSourceRoot_ACLAndResolution 锁定源卷解析：未知/无权卷 ⇒ 403（不泄存在性）。
func TestSourceRoot_ACLAndResolution(t *testing.T) {
	t.Parallel()
	local := volume.Volume{Name: "main", Type: volume.TypeLocal}
	set := registry.NewSet([]volume.Volume{local}, nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })

	s := &Service{}
	s.SetDeps(set,
		func(name, owner string) *storage.Tenant { return nil },
		func(owner, name string) bool { return name == "main" },
		nil, nil, nil, nil, 0, nil, nil)

	rec := httptest.NewRecorder()
	if _, _, ok := s.SourceRoot(rec, "alice", &BackupRequest{Source: "ghost"}); ok {
		t.Fatal("未知源卷必须拒绝")
	}
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code=%d want 403", rec.Code)
	}
}

// TestSelfTarget_NilSafeAndLocal 锁定自备份判定：未装配卷集 ⇒ false（不 panic）。
func TestSelfTarget_NilSafeAndLocal(t *testing.T) {
	t.Parallel()
	s := &Service{}
	if s.SelfTarget("alice", "main", "/root/alice/user") {
		t.Fatal("未装配卷集时不应判定为自备份")
	}
}

// TestTargetFS_NotConfigured 锁定未装配卷集 ⇒ 明确错误（不静默回落）。
func TestTargetFS_NotConfigured(t *testing.T) {
	t.Parallel()
	s := &Service{}
	if _, err := s.TargetFS(context.Background(), "alice", "main"); err == nil {
		t.Fatal("未装配卷集必须报错")
	}
}

// TestQuotaFS_ReserveCommitRelease 锁定配额装饰器三本账：预留→写成功 Commit→删除释放。
func TestQuotaFS_ReserveCommitRelease(t *testing.T) {
	t.Parallel()
	inner := newMemFS()
	tenantPool := quota.NewPool(1 << 20)
	pool := quota.NewPool(1 << 20)
	scope := tenantPool.Scope("/tenant/alice/user", 1<<20)
	fs := NewQuotaFS(inner, scope, pool, nil, capacity.CategoryUserFiles,
		slog.New(slog.NewTextHandler(io.Discard, nil)), 0, nil)

	ctx := context.Background()
	if err := fs.WriteFile(ctx, syncpkg.LogicalKey{}, "a.bin", bytes.NewReader([]byte("12345")), 5, 0); err != nil {
		t.Fatalf("写应成功: %v", err)
	}
	if got := scope.Usage(); got != 5 {
		t.Fatalf("scope.Usage=%d want 5", got)
	}
	if got := pool.Usage(); got != 5 {
		t.Fatalf("pool.Usage=%d want 5", got)
	}
	if err := fs.Delete(ctx, "a.bin"); err != nil {
		t.Fatalf("删应成功: %v", err)
	}
	if got := pool.Usage(); got != 0 {
		t.Fatalf("删除后 pool.Usage=%d want 0", got)
	}
}

// TestQuotaFS_ExceededRejects 锁定配额不足 ⇒ 写被拒（fail-closed）。
func TestQuotaFS_ExceededRejects(t *testing.T) {
	t.Parallel()
	inner := newMemFS()
	tenantPool := quota.NewPool(5)
	pool := quota.NewPool(5)
	scope := tenantPool.Scope("/tenant/alice/user", 5)
	fs := NewQuotaFS(inner, scope, pool, nil, capacity.CategoryUserFiles,
		slog.New(slog.NewTextHandler(io.Discard, nil)), 0, nil)

	err := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "big.bin", bytes.NewReader(bytes.Repeat([]byte("x"), 20)), 20, 0)
	if err == nil {
		t.Fatal("超出配额必须拒绝写入")
	}
	if inner.has("big.bin") {
		t.Fatal("被拒的写入不得落到 inner")
	}
}

// TestQuotaFS_PassthroughNonWriteOps 锁定只读方法透传（ListDir/Stat/OpenRead/MakeDir/Rename）。
func TestQuotaFS_PassthroughNonWriteOps(t *testing.T) {
	t.Parallel()
	inner := newMemFS()
	inner.put("a.bin", "abc")
	fs := NewQuotaFS(inner, nil, nil, nil, capacity.CategoryUserFiles, nil, 0, nil)
	ctx := context.Background()

	if _, err := fs.ListDir(ctx, ""); err != nil {
		t.Fatalf("ListDir 应透传: %v", err)
	}
	if e, err := fs.Stat(ctx, "a.bin"); err != nil || e == nil || e.Size != 3 {
		t.Fatalf("Stat 应透传: %v %+v", err, e)
	}
	rc, err := fs.OpenRead(ctx, "a.bin")
	if err != nil {
		t.Fatalf("OpenRead 应透传: %v", err)
	}
	body, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(body) != "abc" {
		t.Fatalf("内容=%q", body)
	}
	if err := fs.MakeDir(ctx, "d"); err != nil {
		t.Fatalf("MakeDir 应透传: %v", err)
	}
	if err := fs.Rename(ctx, "a.bin", "b.bin"); err != nil {
		t.Fatalf("Rename 应透传: %v", err)
	}
}

// --- 测试替身 ---

// memFS 是内存 sync.FS（只实现必需方法）。
type memFS struct {
	files map[string][]byte
	dirs  map[string]bool
}

func newMemFS() *memFS { return &memFS{files: map[string][]byte{}, dirs: map[string]bool{}} }

func (m *memFS) ListDir(_ context.Context, p string) ([]syncpkg.Entry, error) {
	var out []syncpkg.Entry
	for name, body := range m.files {
		out = append(out, syncpkg.Entry{Name: name, Size: int64(len(body))})
	}
	return out, nil
}

func (m *memFS) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	if body, ok := m.files[p]; ok {
		return &syncpkg.Entry{Name: p, Size: int64(len(body))}, nil
	}
	if m.dirs[p] {
		return &syncpkg.Entry{Name: p, IsDir: true}, nil
	}
	return nil, errNotExist
}

func (m *memFS) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	body, ok := m.files[p]
	if !ok {
		return nil, errNotExist
	}
	return io.NopCloser(bytes.NewReader(body)), nil
}

func (m *memFS) WriteFile(_ context.Context, _ syncpkg.LogicalKey, rel string, r io.Reader, _, _ int64) error {
	body, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	m.files[rel] = body
	return nil
}

func (m *memFS) Rename(_ context.Context, from, to string) error {
	body, ok := m.files[from]
	if !ok {
		return errNotExist
	}
	delete(m.files, from)
	m.files[to] = body
	return nil
}

func (m *memFS) Delete(_ context.Context, p string) error {
	if _, ok := m.files[p]; !ok {
		return errNotExist
	}
	delete(m.files, p)
	return nil
}

func (m *memFS) MakeDir(_ context.Context, p string) error {
	m.dirs[p] = true
	return nil
}

func (m *memFS) put(k, v string) { m.files[k] = []byte(v) }
func (m *memFS) has(k string) bool {
	_, ok := m.files[k]
	return ok
}

var errNotExist = errors.New("not exist")
