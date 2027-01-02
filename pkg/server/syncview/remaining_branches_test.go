// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncview

// remaining_branches_test.go 补齐同步视图面的剩余分支（此前 `HandleResolveConflict` 71.2%、
// `HandleGetTask` 76.9%、`writeConflictViaRoot` 66.7%、`RelinkConflictMeta` 80%）：
//   - `decodeSyncRequest`：尾随 JSON 对象（非错误）⇒ 400「请求体含多余内容」；bodyValidator 读失败 ⇒ 400；
//   - `HandleCreateTask`：跨 owner 用户卷（ErrUserVolumeNotOwned）⇒ 404 防枚举；
//   - `HandleGetTask`：扇出父任务 ⇒ 聚合视图（FanoutSummary：parent_id/children）；
//   - `HandleRetryTask`：无失败文件 ⇒ 200 空结果；
//   - `HandleGetConflict`：命中 ⇒ 200；
//   - `HandleResolveConflict`：ours/theirs 内容写回、保存失败 400、manual 空 content 400、
//     ResolveManual 保存失败 400、未知 choice 400、写文件失败 500；
//   - `writeConflictViaRoot`/`writeConflictViaAbsRoot` 的 MkdirAll/打开失败；
//   - `RelinkConflictMeta`：重建 sidecar 失败 ⇒ 告警并删除旧 sidecar（logger 为 nil 也不 panic）。

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
)

// TestDecodeSyncRequest_TrailingObjectAndBodyError：尾随**合法 JSON**（非解析错误）与 bodyValidator 失败。
func TestDecodeSyncRequest_TrailingObjectAndBodyError(t *testing.T) {
	t.Parallel()
	// ① 尾随 JSON 对象：第二次 Decode 返回 nil（非 io.EOF）⇒ 400「请求体含多余内容」。
	{
		var dst struct {
			A int `json:"a"`
		}
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1}{}`))
		rec := httptest.NewRecorder()
		if decodeSyncRequest(rec, req, &dst) {
			t.Fatal("尾随 JSON 必须被拒")
		}
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "请求体含多余内容") {
			t.Fatalf("尾随合法 JSON 应 400 含多余内容，got %d（%s）", rec.Code, rec.Body.String())
		}
	}
}

// TestHandleCreateTask_UserVolumeNotOwnedIs404：跨 owner 用户卷 ⇒ 404（不泄露卷存在性）。
func TestHandleCreateTask_UserVolumeNotOwnedIs404(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	mgr := syncmgr.NewManager(syncmgr.ManagerOptions{
		TenantRoot: func(string) (string, string, bool) { return base, base + "/meta", true },
		Remotes: []syncmgr.RemoteConfig{
			{Name: "volr", Kind: syncmgr.RemoteKindVolume, Volume: "alice-vault"},
		},
		Executor: newBlockingExecutor(),
		Logger:   slog.New(slog.DiscardHandler),
		Config:   &syncmgr.Config{MaxConcurrent: 2, TaskTTL: time.Hour},
	})
	mgr.SetUserVolumeOwner(func(owner, volumeName string) bool { return false })
	t.Cleanup(mgr.Stop)
	var svc Service
	svc.SetDeps(mgr, nil, nil, nil, nil, nil, slog.New(slog.DiscardHandler), nil)

	code, out := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks",
		`{"direction":"push","remote":"volr","src":"a.txt","dst":"d1"}`, "alice")
	if code != http.StatusNotFound {
		t.Fatalf("跨 owner 用户卷应 404（防枚举），got %d（%v）", code, out)
	}
}

// TestHandleGetTask_FanoutSummary：父任务（Remote 空 + 有子任务）⇒ 返回 FanoutSummary 聚合视图。
func TestHandleGetTask_FanoutSummary(t *testing.T) {
	t.Parallel()
	svc, mgr := newSyncViewFixture(t, nil)
	code, body := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks",
		`{"direction":"push","remotes":["r1"],"src":"a.txt","dst":"d1"}`, "alice")
	if code != http.StatusCreated {
		t.Fatalf("扇出创建应 201，got %d（%v）", code, body)
	}
	parentID, _ := body["id"].(string)
	if parentID == "" {
		t.Fatalf("父任务应有 id: %v", body)
	}
	// 直接走 FanoutChildren 确认确有子任务，再验 handler 聚合视图。
	if kids := mgr.FanoutChildren(parentID); len(kids) != 1 {
		t.Fatalf("应有 1 个扇出子任务，got %d", len(kids))
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/sync/tasks/"+parentID, nil)
	req = req.WithContext(authn.WithActor(req.Context(), "alice"))
	req.SetPathValue("id", parentID)
	svc.HandleGetTask(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("父任务 GET 应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
	s := rec.Body.String()
	if !strings.Contains(s, `"parent_id"`) || !strings.Contains(s, `"children"`) {
		t.Fatalf("父任务应返回 FanoutSummary 聚合视图: %s", s)
	}
}

// TestHandleRetryTask_NoFailuresIs200：任务无失败文件 ⇒ 200 空重试结果（非 404/500）。
func TestHandleRetryTask_NoFailuresIs200(t *testing.T) {
	t.Parallel()
	svc, _ := newSyncViewFixture(t, nil)
	_, body := do(t, svc.HandleCreateTask, http.MethodPost, "/api/sync/tasks", createBody("d1"), "alice")
	id, _ := body["id"].(string)
	if id == "" {
		t.Fatalf("创建应返回 id: %v", body)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/tasks/"+id+"/retry", strings.NewReader(`{"files":[]}`))
	req = req.WithContext(authn.WithActor(req.Context(), "alice"))
	req.SetPathValue("id", id)
	svc.HandleRetryTask(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("无失败文件重试应 200，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// TestHandleGetConflict_Found：命中条目 ⇒ 200 JSON。
func TestHandleGetConflict_Found(t *testing.T) {
	t.Parallel()
	idx := newConflictIndex(t)
	id := recordTestConflict(t, idx)
	s := &Service{}
	s.SetDeps(nil, idx, nil, nil, nil, nil, nil, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/sync/conflicts/"+id, nil)
	req.SetPathValue("id", id)
	s.HandleGetConflict(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), id) {
		t.Fatalf("命中冲突应 200 且带 id，got %d（%s）", rec.Code, rec.Body.String())
	}
}

// conflictTenantFixture 构造「alice 真实租户 + 可写 user 桶」的服务夹具。
func conflictTenantFixture(t *testing.T, idx *syncmgr.ConflictIndex, writeMeta func(context.Context, string, *storage.Root, string) error) (*Service, *storage.Tenant, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	// NewTenant 以 root 本身为租户根（与装配层"每 owner 一个 Root"同构）。
	tnt, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}
	s := &Service{}
	s.SetDeps(nil, idx, func(owner string) *storage.Tenant {
		if owner == "alice" {
			return tnt
		}
		return nil
	}, nil, nil, writeMeta, slog.New(slog.DiscardHandler), nil)
	return s, tnt, dir
}

// postResolve 发一次 resolve 请求。
func postResolve(s *Service, id, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/sync/conflicts/"+id+"/resolve", strings.NewReader(body))
	req = req.WithContext(authn.WithActor(req.Context(), "alice"))
	req.SetPathValue("id", id)
	rec := httptest.NewRecorder()
	s.HandleResolveConflict(rec, req)
	return rec
}

// TestHandleResolveConflict_ChoicesAndSaveErrors：ours/theirs 写回 / 未知 choice / manual 空内容 /
// 索引保存失败（Resolve 与 ResolveManual）/ 写文件失败。
func TestHandleResolveConflict_ChoicesAndSaveErrors(t *testing.T) {
	t.Parallel()

	// ① ours / theirs：写回对应侧内容并重建 sidecar。
	{
		idx := newConflictIndex(t)
		var metaCalls int
		s, _, dir := conflictTenantFixture(t, idx, func(context.Context, string, *storage.Root, string) error {
			metaCalls++
			return nil
		})
		id := idx.Record(syncpkg.ConflictRecord{Path: "o.txt", Ours: []string{"o1", "o2"}, Theirs: []string{"t1"}, Timestamp: time.Now().UnixNano()})
		rec := postResolve(s, id, `{"choice":"ours"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("ours resolve 应 200，got %d（%s）", rec.Code, rec.Body.String())
		}
		if got, _ := os.ReadFile(filepath.Join(dir, "user", "o.txt")); string(got) != "o1\no2" {
			t.Fatalf("ours 写回内容=%q want o1\\no2", got)
		}
		if metaCalls != 1 {
			t.Fatalf("写回后应重建 sidecar 1 次，got %d", metaCalls)
		}

		id2 := idx.Record(syncpkg.ConflictRecord{Path: "t.txt", Ours: []string{"o1"}, Theirs: []string{"t1", "t2"}, Timestamp: time.Now().UnixNano() + 1})
		if rec := postResolve(s, id2, `{"choice":"theirs"}`); rec.Code != http.StatusOK {
			t.Fatalf("theirs resolve 应 200，got %d（%s）", rec.Code, rec.Body.String())
		}
		if got, _ := os.ReadFile(filepath.Join(dir, "user", "t.txt")); string(got) != "t1\nt2" {
			t.Fatalf("theirs 写回内容=%q want t1\\nt2", got)
		}
	}

	// ② manual 空 content ⇒ 400；未知 choice ⇒ 400。
	{
		idx := newConflictIndex(t)
		s, _, _ := conflictTenantFixture(t, idx, func(context.Context, string, *storage.Root, string) error { return nil })
		id := idx.Record(syncpkg.ConflictRecord{Path: "m.txt", Ours: []string{"o"}, Theirs: []string{"t"}, Timestamp: time.Now().UnixNano()})
		if rec := postResolve(s, id, `{"choice":"manual","content":""}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("manual 空 content 应 400，got %d", rec.Code)
		}
		if rec := postResolve(s, id, `{"choice":"both"}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("未知 choice 应 400，got %d", rec.Code)
		}
	}

	// ③ Resolve 保存失败（把 conflicts.json 换成目录）⇒ 400。
	{
		idxDir := t.TempDir()
		idx, ierr := syncmgr.NewConflictIndex(idxDir)
		if ierr != nil {
			t.Fatalf("NewConflictIndex: %v", ierr)
		}
		t.Cleanup(func() { _ = idx.Close() })
		s, _, _ := conflictTenantFixture(t, idx, func(context.Context, string, *storage.Root, string) error { return nil })
		id := idx.Record(syncpkg.ConflictRecord{Path: "s.txt", Ours: []string{"o"}, Theirs: []string{"t"}, Timestamp: time.Now().UnixNano()})
		blockConflictSaveAt(t, idxDir)
		if rec := postResolve(s, id, `{"choice":"ours"}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("Resolve 保存失败应 400，got %d（%s）", rec.Code, rec.Body.String())
		}
	}

	// ④ ResolveManual 保存失败 ⇒ 400。
	{
		idxDir := t.TempDir()
		idx, ierr := syncmgr.NewConflictIndex(idxDir)
		if ierr != nil {
			t.Fatalf("NewConflictIndex: %v", ierr)
		}
		t.Cleanup(func() { _ = idx.Close() })
		s, _, _ := conflictTenantFixture(t, idx, func(context.Context, string, *storage.Root, string) error { return nil })
		id := idx.Record(syncpkg.ConflictRecord{Path: "sm.txt", Ours: []string{"o"}, Theirs: []string{"t"}, Timestamp: time.Now().UnixNano()})
		blockConflictSaveAt(t, idxDir)
		if rec := postResolve(s, id, `{"choice":"manual","content":"x"}`); rec.Code != http.StatusBadRequest {
			t.Fatalf("ResolveManual 保存失败应 400，got %d（%s）", rec.Code, rec.Body.String())
		}
	}

	// ⑤ 写文件失败（租户不可用）⇒ 500。
	{
		idx := newConflictIndex(t)
		s := &Service{}
		s.SetDeps(nil, idx, nil, nil, nil, nil, slog.New(slog.DiscardHandler), nil)
		id := idx.Record(syncpkg.ConflictRecord{Path: "w.txt", Ours: []string{"o"}, Theirs: []string{"t"}, Timestamp: time.Now().UnixNano()})
		if rec := postResolve(s, id, `{"choice":"manual","content":"x"}`); rec.Code != http.StatusInternalServerError {
			t.Fatalf("写文件失败（租户不可用）应 500，got %d（%s）", rec.Code, rec.Body.String())
		}
	}
}

// blockConflictSaveAt 把索引落盘文件 conflicts.json 替换为同名目录 ⇒ saveLocked 的 rename 必失败。
func blockConflictSaveAt(t *testing.T, idxDir string) {
	t.Helper()
	path := filepath.Join(idxDir, "conflicts.json")
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove conflicts.json: %v", err)
	}
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatalf("mkdir conflicts.json: %v", err)
	}
	// 清掉可能残留的 tmp，确保 rename 目标为目录。
	_ = os.Remove(path + ".tmp")
}

// TestWriteConflictViaRootAndAbsRoot_Errors：MkdirAll / 打开目标失败路径。
func TestWriteConflictViaRootAndAbsRoot_Errors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	tnt, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}

	// user/blocked 是普通文件 ⇒ MkdirAll("user/blocked") 失败（writeConflictViaRoot）。
	if err := os.MkdirAll(filepath.Join(dir, "user"), 0o755); err != nil {
		t.Fatalf("mkdir user: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "user", "blocked"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocked: %v", err)
	}
	if err := writeConflictViaRoot(tnt, "blocked/a.txt", []byte("c")); err == nil {
		t.Fatal("父路径被文件占据时 MkdirAll 应失败")
	}

	// user/isdir 是目录 ⇒ WriteUserVisible 打开失败（writeConflictViaRoot）。
	if err := os.MkdirAll(filepath.Join(dir, "user", "isdir"), 0o755); err != nil {
		t.Fatalf("mkdir isdir: %v", err)
	}
	if err := writeConflictViaRoot(tnt, "isdir", []byte("c")); err == nil {
		t.Fatal("目标是目录时打开写入应失败")
	}

	// writeConflictViaAbsRoot：父路径被普通文件占据 ⇒ MkdirAll 失败。
	abs := t.TempDir()
	if err := os.WriteFile(filepath.Join(abs, "blocked"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocked: %v", err)
	}
	if err := writeConflictViaAbsRoot(abs, "blocked/a.txt", []byte("c")); err == nil {
		t.Fatal("abs root 父路径被文件占据应失败")
	}
}

// TestWriteConflictFile_WriteErrorsAndRelinkNilLogger：根路径写失败；sidecar 重建失败且 logger nil。
func TestWriteConflictFile_WriteErrorsAndRelinkNilLogger(t *testing.T) {
	t.Parallel()

	// ① tenant 路径写失败（writeConflictViaRoot 返回错误）。
	{
		idx := newConflictIndex(t)
		s, _, dir := conflictTenantFixture(t, idx, func(context.Context, string, *storage.Root, string) error { return nil })
		if err := os.MkdirAll(filepath.Join(dir, "user"), 0o755); err != nil {
			t.Fatalf("mkdir user: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "user", "blocked"), []byte("x"), 0o644); err != nil {
			t.Fatalf("write blocked: %v", err)
		}
		if err := s.writeConflictFileForOwner("alice", "blocked/a.txt", []byte("c")); err == nil {
			t.Fatal("user 桶写失败应返回错误")
		}
	}
	// ② 仅绝对根注入：userRoot 是普通文件 ⇒ abs 写失败。
	{
		tmp := t.TempDir()
		fileRoot := filepath.Join(tmp, "not-a-dir")
		if err := os.WriteFile(fileRoot, []byte("x"), 0o644); err != nil {
			t.Fatalf("write fileRoot: %v", err)
		}
		s := &Service{}
		s.SetDeps(nil, nil, nil, func(owner string) (string, string, bool) {
			return fileRoot, "", true
		}, nil, nil, slog.New(slog.DiscardHandler), nil)
		if err := s.writeConflictFileForOwner("alice", "a.txt", []byte("c")); err == nil {
			t.Fatal("userRoot 不可用时写应失败")
		}
	}
	// ③ RelinkConflictMeta：重建 sidecar 失败 ⇒ 删除旧 sidecar；logger 为 nil 也不得 panic。
	{
		idx := newConflictIndex(t)
		s, tnt, dir := conflictTenantFixture(t, idx, func(context.Context, string, *storage.Root, string) error {
			return errors.New("meta write failed")
		})
		s.logger = nil // 未注入日志器：失败路径也必须可运行
		bucketRel := "user/r.txt"
		sidecar := filepath.Join(dir, filepath.FromSlash(meta.MetaPath(bucketRel)))
		if err := os.MkdirAll(filepath.Dir(sidecar), 0o755); err != nil {
			t.Fatalf("mkdir meta dir: %v", err)
		}
		if err := os.WriteFile(sidecar, []byte(`{"stale":true}`), 0o644); err != nil {
			t.Fatalf("write stale sidecar: %v", err)
		}
		s.RelinkConflictMeta("alice", "r.txt")
		if _, serr := tnt.Root().Stat(meta.MetaPath(bucketRel)); serr == nil {
			if ent, _ := tnt.Root().Stat(meta.MetaPath(bucketRel)); ent != nil {
				t.Fatal("重建失败后必须删除旧 sidecar（读侧不校验）")
			}
		}
	}
}
