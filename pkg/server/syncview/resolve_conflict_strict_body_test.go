// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package syncview

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/syncmgr"
)

type conflictErrAtEOFReader struct {
	data   string
	served bool
}

func (r *conflictErrAtEOFReader) Read(p []byte) (int, error) {
	if r.served {
		return 0, errors.New("body checksum mismatch")
	}
	r.served = true
	return copy(p, r.data), nil
}
func (r *conflictErrAtEOFReader) Close() error { return nil }

func recordTestConflict(t *testing.T, idx *syncmgr.ConflictIndex) string {
	t.Helper()
	id := idx.Record(syncpkg.ConflictRecord{
		Path: "a.txt", Ours: []string{"o"}, Theirs: []string{"t"},
		Timestamp: time.Now().UnixNano(),
	})
	if id == "" {
		t.Fatal("冲突登记失败")
	}
	return id
}

// TestHandleResolveConflict_StrictBody 销毁性覆盖写入口必须严格解析并读至 EOF：
// 未知字段/尾随内容/bodyValidator 失败 ⇒ 400，且冲突不得被标记 resolved。
func TestHandleResolveConflict_StrictBody(t *testing.T) {
	t.Parallel()
	const valid = `{"choice":"manual","content":"resolved"}`
	cases := []struct{ name, body string }{
		{"unknown_field", `{"choice":"manual","content":"resolved","typo":1}`},
		{"trailing_json", valid + `{"choice":"ours"}`},
		{"trailing_garbage", valid + `garbage`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			idx := newConflictIndex(t)
			id := recordTestConflict(t, idx)
			s := &Service{}
			s.SetDeps(nil, idx, nil, nil, nil, nil, nil, nil)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/sync/conflicts/"+id+"/resolve", strings.NewReader(c.body))
			req.SetPathValue("id", id)
			s.HandleResolveConflict(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s：status=%d want 400 body=%s", c.name, rec.Code, rec.Body.String())
			}
			if item, ok := idx.Get(id); !ok || item.Resolved {
				t.Fatalf("%s：非法请求体不得把冲突标记为已解决", c.name)
			}
		})
	}
	t.Run("body_validator_eof_error", func(t *testing.T) {
		idx := newConflictIndex(t)
		id := recordTestConflict(t, idx)
		s := &Service{}
		s.SetDeps(nil, idx, nil, nil, nil, nil, nil, nil)
		req := httptest.NewRequest(http.MethodPost, "/api/sync/conflicts/"+id+"/resolve", nil)
		req.SetPathValue("id", id)
		req.Body = &conflictErrAtEOFReader{data: valid}
		rec := httptest.NewRecorder()
		s.HandleResolveConflict(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bodyValidator EOF 失败必须 400，got %d body=%s", rec.Code, rec.Body.String())
		}
		if item, ok := idx.Get(id); !ok || item.Resolved {
			t.Fatal("bodyValidator 失败不得把冲突标记为已解决")
		}
	})
}

// TestHandleResolveConflict_OwnerScopedEncryptedWrite 解析冲突必须写回**请求者 owner**
// 的租户 user 桶（不是 anonymous），且经 Root 加密写（密文落盘）。
func TestHandleResolveConflict_OwnerScopedEncryptedWrite(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	anonDir := filepath.Join(base, "anon")
	if err := os.MkdirAll(anonDir, 0o755); err != nil {
		t.Fatalf("mkdir anon: %v", err)
	}
	aliceDir := filepath.Join(base, "alice")
	if err := os.MkdirAll(aliceDir, 0o755); err != nil {
		t.Fatalf("mkdir alice: %v", err)
	}
	aliceRoot, err := storage.OpenRoot(aliceDir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = aliceRoot.Close() })
	if encErr := aliceRoot.SetEncryption(bytes.Repeat([]byte{7}, 32)); encErr != nil {
		t.Fatalf("SetEncryption: %v", encErr)
	}
	aliceTnt, err := storage.NewTenant("alice", aliceRoot)
	if err != nil {
		t.Fatalf("NewTenant: %v", err)
	}
	idx := newConflictIndex(t)
	id := recordTestConflict(t, idx)
	var metaOwner string
	s := &Service{}
	s.SetDeps(nil, idx,
		func(owner string) *storage.Tenant {
			if owner == "alice" {
				return aliceTnt
			}
			return nil
		},
		func(owner string) (string, string, bool) {
			if owner == "alice" {
				return filepath.Join(aliceDir, "user"), filepath.Join(aliceDir, "meta", "sync"), true
			}
			return anonDir, anonDir, true
		},
		nil,
		func(_ context.Context, owner string, _ *storage.Root, _ string) error {
			metaOwner = owner
			return nil
		},
		nil, nil)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/sync/conflicts/"+id+"/resolve",
		strings.NewReader(`{"choice":"manual","content":"resolved-content"}`))
	req = req.WithContext(authn.WithActor(req.Context(), "alice"))
	req.SetPathValue("id", id)
	s.HandleResolveConflict(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve = %d want 200 body=%s", rec.Code, rec.Body.String())
	}
	// 必须写到 alice 租户（且加密落盘）；旧实现写 anon 目录并明文落盘。
	rc, oerr := rootfs.OpenUserVisibleRead(aliceRoot, "user/a.txt")
	if oerr != nil {
		t.Fatalf("alice 租户 user/a.txt 未写入/不可读: %v", oerr)
	}
	plain, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(plain) != "resolved-content" {
		t.Fatalf("alice 文件内容=%q", plain)
	}
	raw, rerr := os.ReadFile(filepath.Join(aliceDir, "user", "a.txt"))
	if rerr != nil {
		t.Fatalf("读取密文落盘文件: %v", rerr)
	}
	if string(raw) == "resolved-content" {
		t.Fatal("加密租户冲突写回必须是密文落盘（不得裸 os.WriteFile 写明文）")
	}
	if _, serr := os.Stat(filepath.Join(anonDir, "a.txt")); !os.IsNotExist(serr) {
		t.Fatalf("不得写到 anonymous 目录（stat err=%v）", serr)
	}
	if metaOwner != "alice" {
		t.Fatalf("RelinkConflictMeta owner=%q want alice", metaOwner)
	}
}
