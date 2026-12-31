// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/server/uservolume"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

type nsTestBackend struct{ fs syncpkg.FS }

func (b nsTestBackend) FS() syncpkg.FS { return b.fs }
func (nsTestBackend) Close() error     { return nil }

// TestUserVolumeNamespace_SameNameAcrossOwnersE2E 锁用户维度命名空间核心闭环：
// alice/bob 各自创建同名用户卷 shared；上传/列举/下载/删除均按 (owner, volume) 隔离；
// 删除一方卷不影响另一方。
func TestUserVolumeNamespace_SameNameAcrossOwnersE2E(t *testing.T) {
	t.Parallel()
	typ := "ns-test-type"
	registry.RegisterBackend(typ, func(context.Context, volume.Volume) (registry.ExternalBackend, error) {
		return nsTestBackend{fs: syncpkg.NewLocalFS(t.TempDir(), nil)}, nil
	})
	t.Cleanup(func() { registry.UnregisterBackendForTest(typ) })

	root := t.TempDir()
	cfg := Default()
	cfg.StorageRoot = root
	cfg.Volumes = []VolumeConfig{{Name: "main", Root: root}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	h := buildVolSetHandlers(t, cfg)
	h.wireBackup()
	h.wireVersioning()
	h.wireVolumeExport()
	h.SetUserVolumeStore(uservolume.New(cfg.StorageRoot))

	wrap := func(fn http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			actor := r.Header.Get("X-Test-Actor")
			if actor != "" {
				r = r.WithContext(authn.WithActor(r.Context(), actor))
			}
			fn(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/volumes/user", wrap(h.userVolumeSvc.HandleCreate))
	mux.HandleFunc("GET /api/volumes/user", wrap(h.userVolumeSvc.HandleList))
	mux.HandleFunc("DELETE /api/volumes/user", wrap(h.userVolumeSvc.HandleDelete))
	mux.HandleFunc("GET /api/volumes", wrap(h.listVolumesHandler))
	mux.HandleFunc("POST /upload", wrap(h.ensureFileopsService().Upload))
	mux.HandleFunc("GET /api/files", wrap(h.ensureFileopsService().ListFiles))
	mux.HandleFunc("POST /delete", wrap(h.ensureFileopsService().Delete))
	mux.HandleFunc("GET /download", wrap(h.ensureFileopsService().Download))
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	post := func(actor, path, body string) (int, []byte) {
		req, _ := http.NewRequest("POST", ts.URL+path, strings.NewReader(body))
		req.Header.Set("X-Test-Actor", actor)
		req.Header.Set("Content-Type", "application/json")
		resp, err := testHTTPClient(t).Do(req)
		if err != nil {
			t.Fatalf("POST %s: %v", path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	do := func(actor, method, path string) (int, []byte) {
		req, _ := http.NewRequest(method, ts.URL+path, nil)
		req.Header.Set("X-Test-Actor", actor)
		resp, err := testHTTPClient(t).Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, b
	}
	upload := func(actor, vol, name, content string) (int, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("volume", vol)
		part, _ := mw.CreateFormFile("file", name)
		_, _ = part.Write([]byte(content))
		_ = mw.Close()
		req, _ := http.NewRequest("POST", ts.URL+"/upload", &buf)
		req.Header.Set("X-Test-Actor", actor)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("X-File-Checksum", sha256hex([]byte(content)))
		resp, err := testHTTPClient(t).Do(req)
		if err != nil {
			t.Fatalf("upload %s/%s: %v", actor, name, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// ① 两个 owner 各建同名用户卷。
	for _, owner := range []string{"alice", "bob"} {
		if st, body := post(owner, "/api/volumes/user", `{"name":"shared","type":"`+typ+`"}`); st != http.StatusOK {
			t.Fatalf("%s 建 shared 失败: %d %s", owner, st, body)
		}
	}
	// ② 各自上传同名文件（不同内容）。
	if st, body := upload("alice", "shared", "a.txt", "ALICE-CONTENT"); st != http.StatusOK {
		t.Fatalf("alice upload: %d %s", st, body)
	}
	if st, body := upload("bob", "shared", "a.txt", "BOB-CONTENT!!"); st != http.StatusOK {
		t.Fatalf("bob upload: %d %s", st, body)
	}
	// ③ 列举/下载各自看到自己的内容（不串卷）。
	for owner, want := range map[string]string{"alice": "ALICE-CONTENT", "bob": "BOB-CONTENT!!"} {
		if st, _ := do(owner, "GET", "/download?filename=a.txt&volume=shared"); st != http.StatusOK {
			t.Fatalf("%s download status=%d", owner, st)
		}
		req, _ := http.NewRequest("GET", ts.URL+"/download?filename=a.txt&volume=shared", nil)
		req.Header.Set("X-Test-Actor", owner)
		resp, _ := testHTTPClient(t).Do(req)
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if string(b) != want {
			t.Fatalf("%s 下载内容串卷: got %q want %q", owner, b, want)
		}
		st, body := do(owner, "GET", "/api/files?volume=shared")
		if st != http.StatusOK || !strings.Contains(string(body), `"name":"a.txt"`) {
			t.Fatalf("%s list: %d %s", owner, st, body)
		}
	}
	// ④ alice 删文件/删卷不影响 bob。
	req, _ := http.NewRequest("POST", ts.URL+"/delete?filename=a.txt&volume=shared&soft=false", nil)
	req.Header.Set("X-Test-Actor", "alice")
	req.Header.Set("X-File-Checksum", sha256hex([]byte("ALICE-CONTENT")))
	resp, err := testHTTPClient(t).Do(req)
	if err != nil {
		t.Fatalf("alice delete file: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("alice delete file status=%d", resp.StatusCode)
	}
	st, body := do("bob", "GET", "/download?filename=a.txt&volume=shared")
	if st != http.StatusOK || string(body) != "BOB-CONTENT!!" {
		t.Fatalf("alice 删文件影响了 bob: %d %q", st, body)
	}
	st, body = do("alice", "DELETE", "/api/volumes/user?name=shared")
	if st != http.StatusOK {
		t.Fatalf("alice delete volume: %d %s", st, body)
	}
	// bob 仍可下载、列表仍包含自己的卷；alice 看不到。
	st, body = do("bob", "GET", "/download?filename=a.txt&volume=shared")
	if st != http.StatusOK || string(body) != "BOB-CONTENT!!" {
		t.Fatalf("alice 删卷影响了 bob: %d %q", st, body)
	}
	_, aliceList := do("alice", "GET", "/api/volumes/user")
	_, bobList := do("bob", "GET", "/api/volumes/user")
	if strings.Contains(string(aliceList), `"shared"`) || !strings.Contains(string(bobList), `"shared"`) {
		t.Fatalf("用户卷列表隔离失败: alice=%s bob=%s", aliceList, bobList)
	}
	var out map[string]any
	_ = json.Unmarshal(aliceList, &out)
}
