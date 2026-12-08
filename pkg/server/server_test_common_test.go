// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package server

import (
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"

	"github.com/cocomhub/sproxy/pkg/accesskey"
	"github.com/cocomhub/sproxy/pkg/storage"

	"github.com/cocomhub/sproxy/pkg/tunnel"
	"gopkg.in/yaml.v3"
)

// testKey 返回一个 64 字符 hex 密钥（32 字节）给测试使用。
// 安全警告：这是一个弱密钥（全 a），仅用于测试，不可用于生产环境。
// 生产环境应使用 sclient genkey 或 crypto/rand 生成密钥。
func testKey() string {
	return strings.Repeat("a", 64)
}

// testLogger 返回一个丢弃所有日志的 slog.Logger 供测试使用。
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}))
}

// defaultNoAuthRegOpts 是「无凭据 + AllowInsecureLoopback 兜底放行」的注册选项。
// 凭据 store 化后，ring 为空（无任何凭据）→ authMiddleware 走 allow_insecure_loopback
// 兜底（默认生产为 401）；测试大量未认证集成用例（直接 GET/POST 断言业务行为）依赖
// 等价旧 `--allow-no-auth` 的全放行语义，故默认注入【空 Ring + AllowInsecureLoopback=true】
// （回环来源任意方法放行）。显式认证契约的测试自行注入带凭据的 Ring。
// seedTestRing 构造一个含单 AK（ak/sk）的 Ring 快照（plain 条目）。
//
// 从 credentialstore_test.go 迁入：CredentialStore 归位到 pkg/accesskey（S2）后，本包
// 仍有多个用例需要构造 Ring 快照，而测试辅助不能跨包共享（pkg/accesskey 不得反向依赖
// 装配层）。pkg/accesskey 侧另有同构副本供其自身用例使用。
func seedTestRing(t *testing.T, ak, skHex string, expire bool) []accesskey.Key {
	t.Helper()
	sk, err := hex.DecodeString(skHex)
	if err != nil || len(sk) != 32 {
		t.Fatalf("skHex 非法: %q", skHex)
	}
	ring := accesskey.NewRing()
	if err := ring.UpsertAK(ak, "test"); err != nil {
		t.Fatalf("UpsertAK: %v", err)
	}
	opts := []accesskey.EntryOption{accesskey.WithMeta(accesskey.Meta{Type: "initial"})}
	if expire {
		opts = append(opts, accesskey.WithExpiresAt(ring.CoreEntry(ak).CreatedAt.Add(-1)))
	}
	if _, err := ring.AddKey(ak, sk, opts...); err != nil {
		t.Fatalf("AddKey: %v", err)
	}
	return ring.Snapshot()
}

func defaultNoAuthRegOpts() RegisterRoutesOpts {
	ring := accesskey.NewRing() // 空 Ring：无任何凭据
	return RegisterRoutesOpts{
		CredentialRing:        ring,
		CredentialStore:       nil, // 注入空 Ring 时不持久化，纯内存场景
		AllowInsecureLoopback: true,
	}
}

// withHeader 为 *http.Request 添加 header，返回自身便于链式调用。
// 该函数当前无调用者（由 server_auth_test.go 旧代码引用），但保留作为测试公共辅助模式参考。
//
//lint:file-ignore U1000 保留以备未来 auth 测试使用
func withHeader(r *http.Request, key, value string) *http.Request {
	r.Header.Set(key, value)
	return r
}

// testCredPair 是测试凭据的 AK/SK 对（SK 为 64-hex 表示）。
// 可选 skeyID 字段：缺省用 testEntryID(ak) 确定性生成（与 signRequest 精确匹配）。
type testCredPair struct {
	ak, sk string
	// skeyID 显式指定条目 ID（与 ring 注入条目一致；缺省 testEntryID(ak)）。
	skeyID string
}

// ringForTestCreds 构造含给定 AK/SK 对（每对一条 plain alive 条目）的 Ring。
// 无参数时回落默认 testAccessKey/testAccessSecret 单对（与 withTestCreds 一致）。
// 条目 ID 用 testEntryID(ak) 确定性生成（与 signRequest/signTunnelRequest 精确匹配，
// 保证 v2 必传 skey-id 的测试签名能被服务端 (ak, skeyID) 定位）。
func ringForTestCreds(creds ...testCredPair) *accesskey.Ring {
	if len(creds) == 0 {
		creds = []testCredPair{{ak: testAccessKey, sk: testAccessSecret}}
	}
	ring := accesskey.NewRing()
	for _, c := range creds {
		sk, err := hex.DecodeString(c.sk)
		if err != nil || len(sk) != 32 {
			continue
		}
		id := c.skeyID
		if id == "" {
			id = testEntryID(c.ak)
		}
		_ = ring.UpsertAK(c.ak, "test")
		_, _ = ring.AddKey(c.ak, sk, accesskey.WithID(id), accesskey.WithMeta(accesskey.Meta{Type: "initial"}))
	}
	return ring
}

// emptyTestRing 返回空 Ring（无任何凭据），供无认证兜底测试使用。
func emptyTestRing() *accesskey.Ring {
	return accesskey.NewRing()
}

// testCredOpts 返回注入给定凭据 Ring 的注册选项（配合 newTestServer 等的
// RegisterRoutesOpts 基座；AllowInsecureLoopback 保持 false——凭据非空时认证接管）。
func testCredOpts(creds ...testCredPair) RegisterRoutesOpts {
	return RegisterRoutesOpts{
		CredentialRing:  ringForTestCreds(creds...),
		CredentialStore: nil, // 测试 ring 不持久化
	}
}

// withTestCreds 把凭据注入 opts（可变参数：缺省用 testAccessKey/testAccessSecret）。
func withTestCreds(opts *RegisterRoutesOpts, creds ...testCredPair) {
	if len(creds) == 0 {
		creds = []testCredPair{{ak: testAccessKey, sk: testAccessSecret}}
	}
	opts.CredentialRing = ringForTestCreds(creds...)
	opts.CredentialStore = nil
}

// withTunnelKeyCtx 把派生密钥放入请求 ctx（模拟 authMiddleware 对 /tunnel 验签后
// SetTunnelKey 的行为），供认证驱动隧道的 handler 测试使用。
func withTunnelKeyCtx(key []byte, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(tunnel.SetTunnelKey(r.Context(), key)))
	})
}

// testReaderFP 是跨节点只读面测试用的假指纹（通用占位，非真实凭据）。
// 与 pkg/server/config 测试内的同名常量各自独立定义：测试常量不跨包共享，
// 避免为了一个字符串把测试绑到另一个包的内部命名。
const testReaderFP = "sha256:3f2a1b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708"

// mapProvider 将 map[string]any 转换为 provider.Provider 用于测试
// （与 pkg/server/config 测试内的同名类型各自独立：测试替身不跨包共享，
// 避免为一个 15 行 helper 给所有子 module 增加 yaml 依赖）。
type mapProvider struct {
	m map[string]any
}

func (p mapProvider) Unmarshal(obj any) error {
	data, err := yaml.Marshal(p.m)
	if err != nil {
		return err
	}
	return yaml.Unmarshal(data, obj)
}

// testRootAt 在 dir 上打开一个 storage.Root（本包测试辅助；`usage_store_test.go` 下放到
// pkg/server/opsapi 后带走了一份同名辅助，各包独立）。
func testRootAt(t *testing.T, dir string) *storage.Root {
	t.Helper()
	r, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot(%s): %v", dir, err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

// fakeIndexService 是装配层探针（记录 ReloadIndex / InvalidateIndex 调用）。
//
// **计数与参数在同一把锁下更新**（2026-12-08）：此前用两个独立 `atomic.Value`，
// 「计数已增但 owner 还没 Store」的窗口会让轮询型断言读到不一致快照，测试只能靠
// 固定等待 20ms 兜。合并到一次加锁后，一次观察即可同时断言计数与 owner。
type fakeIndexService struct {
	mu              sync.Mutex
	reloaded        int32
	invalidated     int32
	lastOwner       string
	lastInvalidated string
	applyRev        bool // true = ReloadIndex 返回 true（模拟领域校验通过）
}

func (f *fakeIndexService) ReloadIndex(owner string, env *files.IndexEnvelope) bool {
	if !f.applyRev {
		// 模拟领域校验：旧 rev 返回 false（不记录 reload）
		return false
	}
	f.mu.Lock()
	f.reloaded++
	f.lastOwner = owner
	f.mu.Unlock()
	return true
}

func (f *fakeIndexService) InvalidateIndex(owner string) {
	f.mu.Lock()
	f.invalidated++
	f.lastInvalidated = owner
	f.mu.Unlock()
}

func (f *fakeIndexService) invalidatedCount() int32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.invalidated
}

func (f *fakeIndexService) invalidatedOwner() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastInvalidated
}

// reloadedCount 报告 ReloadIndex 成功次数（与计数同锁读出）。
func (f *fakeIndexService) reloadedCount() int32 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reloaded
}
