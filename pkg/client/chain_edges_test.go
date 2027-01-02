// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package client

// chain_edges_test.go 补齐本轮发现的未覆盖分支（76.1%）：
//   - `ChainResult` 的自定义 JSON 序列化（extra 往返）与取值 helper（DownloadedLocal 默认 true、
//     AsCloudDownloadChain 只认 *CloudDownloadChain）；
//   - 全部 `WithChain*` 选项 setter（此前多项 0 覆盖）与 `WithStructCodec`；
//   - `ChainManager` 的实例/全局 runner 注册表（RegisterRunner / ResetRunners / UnregisterRunner）；
//   - `FileClient` 只读访问器（ServerURL / AuthToken / MeshHubURL / NodeID / Identity /
//     PeerFingerprints 此前 0 覆盖）——`PeerFingerprints` 必须返回副本（防外部改内部状态）；
//   - `RebuildChecksums`（0 覆盖）的三种回包（成功 / success=false / HTTP 错误）。

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cloudfilename"
	"github.com/cocomhub/sproxy/pkg/tunnel"
)

// TestChainResult_JSONAndHelpers 锁定 ChainResult 的 JSON 兼容（extra 字段）与取值 helpers。
func TestChainResult_JSONAndHelpers(t *testing.T) {
	t.Parallel()
	r := &ChainResult{
		ChainID: "c1", Phase: PhaseCompleted, Status: StatusCompleted,
		extra: map[string]any{"local_path": "/tmp/a.bin", "keep_files": true, "download_local": false},
	}
	// Marshal：extra 以 JSON 字段输出。
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var generic map[string]any
	if uerr := json.Unmarshal(data, &generic); uerr != nil {
		t.Fatalf("Unmarshal 回 map: %v", uerr)
	}
	extra, ok := generic["extra"].(map[string]any)
	if !ok || extra["local_path"] != "/tmp/a.bin" {
		t.Fatalf("extra 未写入 JSON: %v", generic["extra"])
	}

	// Unmarshal：extra 回读；raw 必然为 nil（文档明示）。
	var back ChainResult
	if uerr := json.Unmarshal(data, &back); uerr != nil {
		t.Fatalf("Unmarshal: %v", uerr)
	}
	if back.ChainID != "c1" || back.GetExtraValue("local_path") != "/tmp/a.bin" {
		t.Errorf("回读字段不符: %+v", back)
	}
	if back.AsCloudDownloadChain() != nil {
		t.Error("反序列化后 raw 为 nil ⇒ AsCloudDownloadChain 必须返回 nil")
	}

	// helpers：LocalPath / KeepFiles / DownloadedLocal 三态。
	if r.LocalPath() != "/tmp/a.bin" || !r.KeepFiles() {
		t.Errorf("LocalPath/KeepFiles 不符: %q / %v", r.LocalPath(), r.KeepFiles())
	}
	if r.DownloadedLocal() {
		t.Error("extra.download_local=false 时 DownloadedLocal 应为 false")
	}
	// 旧状态（无 download_local 字段）⇒ 视为 true（历史语义总是下载）。
	old := &ChainResult{extra: map[string]any{}}
	if !old.DownloadedLocal() {
		t.Error("缺 download_local 字段时应视为 true（兼容旧 resume 状态）")
	}
	// 无 extra ⇒ 各 helper 返回零值（不 panic）。
	empty := &ChainResult{}
	if empty.LocalPath() != "" || empty.KeepFiles() || empty.GetExtraValue("x") != nil {
		t.Error("无 extra 时应返回零值")
	}
	if !empty.DownloadedLocal() {
		t.Error("无 extra 时 DownloadedLocal 应为 true")
	}

	// AsCloudDownloadChain：只有 *CloudDownloadChain 才返回（其它 runner 返回 nil）。
	cdc := &CloudDownloadChain{ChainID: "c2"}
	r.raw = cdc
	if got := r.AsCloudDownloadChain(); got != cdc {
		t.Errorf("raw 为 *CloudDownloadChain 时应返回它，got %v", got)
	}
	r.raw = &testChainRunner{id: "other"}
	if r.AsCloudDownloadChain() != nil {
		t.Error("其它 runner 类型必须返回 nil")
	}
}

// TestWithChainOptions 锁定全部链式选项 setter（多项此前 0 覆盖）：
// 选项必须把值**落到 chainOptions 字段**（不是静默忽略）。
func TestWithChainOptions(t *testing.T) {
	t.Parallel()
	var o chainOptions
	transfer := &TransferSpec{}
	entries := []cloudfilename.Entry{{URL: "https://example.com/a", Filename: "a.bin"}}
	for _, opt := range []ChainOption{
		WithChainTransfer(transfer),
		WithChainSave(false),
		WithChainDownloadLocal(true),
		WithChainIntegrityMustPass(true),
		WithChainMetaExtra(map[string]any{"k": "v"}),
		WithChainEntries(entries),
		WithChainExpectedChecksum("deadbeef"),
		WithChainFallbackURLs("https://example.com/f1", "https://example.com/f2"),
	} {
		opt(&o)
	}
	if o.transfer != transfer {
		t.Error("WithChainTransfer 未生效")
	}
	if o.save == nil || *o.save {
		t.Error("WithChainSave(false) 未生效")
	}
	if !o.downloadLocal {
		t.Error("WithChainDownloadLocal(true) 未生效")
	}
	if !o.forceIntegrity {
		t.Error("WithChainIntegrityMustPass 未生效")
	}
	if o.metaExtra["k"] != "v" {
		t.Error("WithChainMetaExtra 未生效")
	}
	if len(o.entries) != 1 || o.entries[0].Filename != "a.bin" {
		t.Errorf("WithChainEntries 未生效: %+v", o.entries)
	}
	if o.expectedChecksum != "deadbeef" {
		t.Error("WithChainExpectedChecksum 未生效")
	}
	if len(o.fallbackURLs) != 2 || o.fallbackURLs[1] != "https://example.com/f2" {
		t.Errorf("WithChainFallbackURLs 未生效: %v", o.fallbackURLs)
	}
}

// TestChainManager_RunnerRegistries 锁定 runner 注册表的三条行为（此前 0 覆盖）：
// 实例注册（覆盖已有 + Warn）、ResetRunners 清空实例表、resolveRunner 回落全局表。
func TestChainManager_RunnerRegistries(t *testing.T) {
	t.Parallel()
	m := NewChainManager(NewMemoryKVStore(), WithStructCodec(DefaultStructCodec))
	if m.codec != DefaultStructCodec {
		t.Error("WithStructCodec 未生效")
	}

	// 实例注册：注册后可解析。
	called := 0
	m.RegisterRunner("inst_only", func() ChainRunner {
		called++
		return &testChainRunner{id: "inst"}
	})
	r, err := m.resolveRunner(context.Background(), map[string]any{"type": "inst_only"})
	if err != nil || r == nil || called != 1 {
		t.Fatalf("实例注册表应解析出 runner: %v / %v / called=%d", r, err, called)
	}
	// 重复注册：覆盖并 Warn（logger 用静默，不刷屏）。
	m.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	m.RegisterRunner("inst_only", func() ChainRunner { return &testChainRunner{id: "inst2"} })
	if r2, rerr := m.resolveRunner(context.Background(), map[string]any{"type": "inst_only"}); rerr != nil || r2.(*testChainRunner).id != "inst2" {
		t.Errorf("重复注册应覆盖: %v / %v", r2, rerr)
	}

	// ResetRunners 清空实例表 ⇒ 该 type 不再可解析（未知类型）。
	m.ResetRunners()
	if _, rerr := m.resolveRunner(context.Background(), map[string]any{"type": "inst_only"}); rerr == nil {
		t.Error("ResetRunners 后实例注册应被清空")
	}

	// 缺 type 字段 / 未知类型 ⇒ 明确错误。
	if _, rerr := m.resolveRunner(context.Background(), map[string]any{}); rerr == nil {
		t.Error("state 缺 type 应报错")
	}
	if _, rerr := m.resolveRunner(context.Background(), map[string]any{"type": "nope-unknown"}); rerr == nil {
		t.Error("未知 runner 类型应报错")
	}

	// 全局注册表：RegisterRunner/UnregisterRunner（唯一名，避免与 TestMain 的 test_chain 冲突）。
	const globalType = "zz-global-edge-runner"
	RegisterRunner(globalType, func() ChainRunner { return &testChainRunner{id: "global"} })
	defer UnregisterRunner(globalType)
	// 实例表无此项 ⇒ 回落全局表。
	r3, rerr3 := m.resolveRunner(context.Background(), map[string]any{"type": globalType})
	if rerr3 != nil || r3 == nil || r3.(*testChainRunner).id != "global" {
		t.Fatalf("应回落全局注册表: %v / %v", r3, rerr3)
	}
	UnregisterRunner(globalType)
	if _, rerr4 := m.resolveRunner(context.Background(), map[string]any{"type": globalType}); rerr4 == nil {
		t.Error("全局 UnregisterRunner 后不应再解析成功")
	}
}

// TestFileClient_ReadOnlyAccessors 锁定 SDK 只读访问器（此前 6 项 0 覆盖）：
// 取值必须与构造期配置一致；`PeerFingerprints` 返回副本（外部改不动内部状态）。
func TestFileClient_ReadOnlyAccessors(t *testing.T) {
	t.Parallel()
	id := &tunnel.Identity{}
	c := &FileClient{
		serverURL:        "https://127.0.0.1:18084",
		authToken:        "tok",
		meshHubURL:       "https://127.0.0.1:18085",
		nodeID:           "node-1",
		identity:         id,
		peerFingerprints: []string{"fp1", "fp2"},
		initError:        errors.New("init boom"),
	}
	if c.ServerURL() != "https://127.0.0.1:18084" {
		t.Errorf("ServerURL = %q", c.ServerURL())
	}
	if c.AuthToken() != "tok" {
		t.Errorf("AuthToken = %q", c.AuthToken())
	}
	if c.MeshHubURL() != "https://127.0.0.1:18085" {
		t.Errorf("MeshHubURL = %q", c.MeshHubURL())
	}
	if c.NodeID() != "node-1" {
		t.Errorf("NodeID = %q", c.NodeID())
	}
	if c.Identity() != id {
		t.Error("Identity 应返回注入的同一对象")
	}
	fps := c.PeerFingerprints()
	if len(fps) != 2 || fps[0] != "fp1" {
		t.Fatalf("PeerFingerprints = %v", fps)
	}
	fps[0] = "tampered"
	if c.peerFingerprints[0] != "fp1" {
		t.Error("PeerFingerprints 必须返回副本（外部修改不得影响内部状态）")
	}
	if c.InitError() == nil {
		t.Error("InitError 应返回注入的错误")
	}
}

// TestFileClient_RebuildChecksums 锁定 `POST /api/checksums/rebuild` 客户端包装（此前 0 覆盖）：
// 成功返回 entries、`success=false` 返回带服务端 message 的错误、HTTP 非 200 返回错误；
// 指定 owner 时 query 必须带 owner（否则重建到错误租户）。
func TestFileClient_RebuildChecksums(t *testing.T) {
	t.Parallel()
	var gotPath, gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("owner") {
		case "bad":
			_, _ = io.WriteString(w, `{"success":false,"message":"boom"}`)
		case "err500":
			http.Error(w, "boom", http.StatusInternalServerError)
		default:
			_, _ = io.WriteString(w, `{"success":true,"owner":"alice","entries":7}`)
		}
	}))
	defer ts.Close()
	c := NewFileClient(ts.URL)

	n, err := c.RebuildChecksums(context.Background(), "alice")
	if err != nil || n != 7 {
		t.Fatalf("RebuildChecksums = %d / %v", n, err)
	}
	if gotPath != "/api/checksums/rebuild" || gotQuery != "owner=alice" {
		t.Errorf("请求形态不符: path=%q query=%q", gotPath, gotQuery)
	}
	if _, berr := c.RebuildChecksums(context.Background(), "bad"); berr == nil {
		t.Error("success=false 应报错")
	}
	if _, eerr := c.RebuildChecksums(context.Background(), "err500"); eerr == nil {
		t.Error("HTTP 500 应报错")
	}
	// owner 为空 ⇒ 不带 query（服务端按请求主体处理）。
	if _, oerr := c.RebuildChecksums(context.Background(), ""); oerr != nil {
		t.Fatalf("空 owner 应成功: %v", oerr)
	}
	if gotQuery != "" {
		t.Errorf("空 owner 不应带 query，got %q", gotQuery)
	}
}

// TestAllZero 锁定「全零窗口」判定（分块下载的坏数据守卫依赖它；此前 0 覆盖）：
// 全零 ⇒ true；含任一非零字节 ⇒ false；空切片 ⇒ true。
func TestAllZero(t *testing.T) {
	t.Parallel()
	if !allZero([]byte{0, 0, 0}) {
		t.Error("全零切片应为 true")
	}
	if !allZero(nil) {
		t.Error("空切片应视为全零（true）")
	}
	if allZero([]byte{0, 1, 0}) {
		t.Error("含非零字节应为 false")
	}
}
