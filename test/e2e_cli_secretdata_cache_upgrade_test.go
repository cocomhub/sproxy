// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

// e2e_cli_secretdata_cache_upgrade_test.go —— 任务 16 的**升级加速**端到端锁定：
// secretdata 卷声明已废除的 `span_cache_dir`（旧磁盘缓存配置）时，装配期应把它映射到
// 缓存池并给**密文目标卷**启用缓存 ⇒ 升级后旧配置仍被加速（设计 §13 S4）。
//
// 链路（全部真实组件）：
//   - 目标卷 `store` = `type: webdav`，指向**本测试进程内**的 WebDAV 服务（x/net/webdav
//     网关 + LocalFS，127.0.0.1）——真远端语义（HTTP GET/PROPFIND），可精确计数；
//   - `vault` = `type: secretdata` + `extra.target: store/alice/user/docs` + 旧 `span_cache_dir`；
//   - 真 sclient 二进制上传 → 经 handler/secretdata/CachedFS 写入目标卷；
//   - 两次 `/download?volume=vault` 读回：第二次不得再对目标卷发 GET（窗口/整文件已被
//     缓存池承接）；
//   - `GET /api/volumes/store/settings` 的 `cache` 分区应报告 enabled + 派生池 `legacy-store//     （证明装饰器真的挂在目标卷上，而非「配置解析成功但没生效」）。
package sproxy_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	gatewaywebdav "github.com/cocomhub/sproxy/pkg/gateway/webdav"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// cacheCountWebDAV 是本测试的 WebDAV 目标：真实 RFC 4918 handler + 只读计数（GET 次数/路径）。
type cacheCountWebDAV struct {
	server *httptest.Server
	gets   atomic.Int64
	paths  atomic.Value // []string（GET 路径快照，按时间追加；仅测试单线程读取）
}

func (c *cacheCountWebDAV) record(path string) {
	c.gets.Add(1)
	prev, _ := c.paths.Load().([]string)
	c.paths.Store(append(prev, path))
}

// newCacheCountWebDAV 启动进程内 WebDAV 服务（根 = root 目录），返回计数器句柄。
func newCacheCountWebDAV(t *testing.T, root string) *cacheCountWebDAV {
	t.Helper()
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir webdav root: %v", err)
	}
	c := &cacheCountWebDAV{}
	inner := gatewaywebdav.NewHandler(syncpkg.NewLocalFS(root, nil))
	c.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			c.record(r.URL.Path)
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(c.server.Close)
	return c
}

// reset 清零计数（比较「首读 vs 二读」的远端成本）。
func (c *cacheCountWebDAV) reset() {
	c.gets.Store(0)
	c.paths.Store([]string(nil))
}

// snapshot 返回当前 GET 次数与路径副本。
func (c *cacheCountWebDAV) snapshot() (int64, []string) {
	paths, _ := c.paths.Load().([]string)
	return c.gets.Load(), append([]string(nil), paths...)
}

// TestE2E_SecretdataLegacySpanCacheUpgradeKeepsAcceleration 旧 span_cache_dir ⇒ 缓存池 ⇒
// 目标卷被缓存装饰 ⇒ 二次读零远端 GET；同时旧目录内容不被破坏。
func TestE2E_SecretdataLegacySpanCacheUpgradeKeepsAcceleration(t *testing.T) {
	t.Parallel()
	keysRoot := filepath.Join(t.TempDir(), "keys")
	seedSecretKey(t, keysRoot)

	davRoot := filepath.Join(t.TempDir(), "dav")
	cipherPrefix := filepath.Join(davRoot, e2eTestAK, "user", "docs")
	if err := os.MkdirAll(cipherPrefix, 0o700); err != nil {
		t.Fatalf("mkdir cipher prefix: %v", err)
	}
	dav := newCacheCountWebDAV(t, davRoot)

	// 旧磁盘缓存目录（升级前遗留）：plant 一个旧格式文件，断言升级不删除用户数据。
	spanDir := filepath.Join(t.TempDir(), "legacy-span")
	if err := os.MkdirAll(filepath.Join(spanDir, "secretdata"), 0o700); err != nil {
		t.Fatalf("mkdir legacy span: %v", err)
	}
	legacyFile := filepath.Join(spanDir, "secretdata", "blk-deadbeef")
	if err := os.WriteFile(legacyFile, []byte("old-cache-bytes"), 0o600); err != nil {
		t.Fatalf("plant legacy cache file: %v", err)
	}

	extraConfig := fmt.Sprintf(`volumes:
  - name: main
  - name: mykeys
    type: secrets
    extra:
      target: local
      root: %q
  - name: store
    type: webdav
    extra:
      url: %q
      username: u
      password: p
  - name: vault
    type: secretdata
    extra:
      target: store/%s/user/docs
      secret_url: secrets://mykeys/datakey
      span_cache_dir: %q
      span_cache_bytes: 64MiB
`, keysRoot, dav.server.URL, e2eTestAK, spanDir)
	env := startCLIEnv(t, extraConfig)

	// 1) 装配成功：两卷可见（迁移后的配置仍通过校验）。
	var vols volListResp
	getJSON(t, env.BaseURL+"/api/volumes", &vols)
	for _, name := range []string{"store", "vault"} {
		if _, ok := findVolume(vols.Volumes, name); !ok {
			t.Fatalf("volumes 应含 %q，got %+v", name, vols.Volumes)
		}
	}

	// 2) 目标卷的 `cache` 分区报告启用 + 派生池（装饰器真的挂上了）。
	var settings struct {
		Settings []struct {
			Key      string         `json:"key"`
			Value    map[string]any `json:"value"`
			ReadOnly bool           `json:"read_only"`
		} `json:"settings"`
	}
	getJSON(t, env.BaseURL+"/api/volumes/store/settings", &settings)
	var cacheValue map[string]any
	for _, sec := range settings.Settings {
		if sec.Key == "cache" {
			cacheValue = sec.Value
		}
	}
	if cacheValue == nil {
		t.Fatalf("目标卷应暴露 cache 分区（升级映射未生效？），got %+v", settings.Settings)
	}
	if enabled, _ := cacheValue["enabled"].(bool); !enabled {
		t.Fatalf("cache.enabled 应为 true，got %+v", cacheValue)
	}
	if pool, _ := cacheValue["pool"].(string); pool != "legacy-store" {
		t.Fatalf("cache.pool 应为派生池 legacy-store，got %+v", cacheValue)
	}

	// 3) 上传真文件到 vault：走 handler → secretdata → CachedFS → WebDAV（远端写 HTTP）。
	content := bytes.Repeat([]byte("sproxy-cache-upgrade-e2e"), 4096) // ≈98KiB
	src := filepath.Join(env.TmpDir, "payload.bin")
	if err := os.WriteFile(src, content, 0o600); err != nil {
		t.Fatalf("写源文件: %v", err)
	}
	env.sclient(t, env.TmpDir, "upload", "payload.bin", "vault:/")

	// 4) 远端确实持有密文数据（后续「零 GET」不能是「远端根本没有」的空转）。
	if n := countFilesUnder(davRoot); n == 0 {
		t.Fatal("目标卷（WebDAV）应已写入密文 blob")
	}

	// 5) 两次读回：**两次都零远端 GET**——写穿已把 blob 落进本地缓存，读全本地
	//    （升级前 `span_cache_dir` 的加速语义由缓存池承接）。
	dav.reset()
	status, _, body := rangeRequest(t, env.BaseURL+"/download?filename=payload.bin&volume=vault", "")
	if status != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("首读失败：status=%d len=%d want=%d", status, len(body), len(content))
	}
	firstGets, firstPaths := dav.snapshot()

	dav.reset()
	status, _, body = rangeRequest(t, env.BaseURL+"/download?filename=payload.bin&volume=vault", "")
	if status != http.StatusOK || !bytes.Equal(body, content) {
		t.Fatalf("二读失败：status=%d len=%d want=%d", status, len(body), len(content))
	}
	secondGets, secondPaths := dav.snapshot()
	if secondGets != 0 {
		t.Fatalf("二读应命中缓存（零远端 GET），实际 %d 次：%v", secondGets, secondPaths)
	}
	if firstGets != 0 {
		// 写穿已缓存 ⇒ 首读也不应回源；出现 GET 说明写入路径没有回填缓存（能力退化）。
		t.Fatalf("首读应命中写穿缓存（零远端 GET），实际 %d 次：%v", firstGets, firstPaths[:min(len(firstPaths), 3)])
	}

	// 6) 升级不破坏旧目录内容（映射复用该目录作池盘，但不删用户遗留文件）。
	if _, err := os.Stat(legacyFile); err != nil {
		t.Fatalf("旧缓存目录内容不应被删除: %v", err)
	}
	// 7) 派生池状态库已落盘（池真的被打开并参与装配）。
	statePath := filepath.Join(env.StorageRoot, "meta", "cache", "legacy-store.json")
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("派生池状态库应已创建（%s）: %v", statePath, err)
	}
}

// countFilesUnder 递归统计 root 下普通文件数（断言远端确有写入）。
func countFilesUnder(root string) int {
	n := 0
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}
