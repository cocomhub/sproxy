// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// client_test.go 是**双端**端到端：真 B 侧 listener（真握手、真 AES-GCM、真双向 pin）
// × 真 A 侧 pkg/remote 客户端。
//
// 用 external test package（remote_test）导入 pkg/server 组装 B 侧：门禁 R4 只约束
// **非测试导入**，故测试可以引用装配层；这也与 Y-C 计划 T6 的「复用 pkg/server fixture」
// 一致。
package remote_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/remote"
	"github.com/cocomhub/sproxy/pkg/server"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/tunnel"
)

const (
	testOwner = "alice"
	testVol   = "main"
	testNodeA = "nodeA"
)

// bEnd 是一次装配好的 B 侧只读面（真 listener）。
type bEnd struct {
	cfg  *server.Config
	addr string
	bFP  string
}

// startBEnd 装配 B 侧：单卷 + mesh_readers(nodeA, aFP, alice) 授权 + 只读 listener。
func startBEnd(t *testing.T, aFP string) *bEnd {
	t.Helper()
	bID, idErr := tunnel.GenerateIdentity()
	if idErr != nil {
		t.Fatal(idErr)
	}
	dir := t.TempDir()
	cfg := server.Default()
	cfg.StorageRoot = filepath.Join(dir, "vol-main")
	cfg.Logging.Level = "error"
	cfg.Audit.BufferSize = 100
	cfg.Hub.XferIdentityFile = filepath.Join(dir, "b-identity.json")
	if saveErr := tunnel.SaveIdentity(bID, cfg.Hub.XferIdentityFile); saveErr != nil {
		t.Fatal(saveErr)
	}
	cfg.Volumes = []server.VolumeConfig{{Name: testVol, Root: cfg.StorageRoot, ACL: &server.VolumeACLConfig{
		Mode:   server.VolumeACLAllow,
		Owners: []string{testOwner},
		MeshReaders: []server.VolumeMeshReaderConfig{{
			Node: testNodeA, Fingerprint: aFP, Owner: testOwner,
		}},
	}}}
	cfg.RemoteRead.Enabled = true
	cfg.RemoteRead.Listen = "127.0.0.1:0"
	if vErr := cfg.Validate(); vErr != nil {
		t.Fatalf("B 侧配置校验失败: %v", vErr)
	}

	var cfgPtr atomic.Pointer[server.Config]
	cfgPtr.Store(cfg)
	ctx, cancel := context.WithCancel(context.Background())
	h := server.RegisterRoutes(ctx, server.RegisterRoutesOpts{
		Mux:                   http.NewServeMux(),
		CfgPtr:                &cfgPtr,
		Logger:                slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError})),
		AllowInsecureLoopback: true,
	})
	ln, err := server.StartRemoteReadListener(ctx, cfg, h, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		cancel()
		t.Fatalf("启动 remote_read listener 失败: %v", err)
	}
	if ln == nil {
		cancel()
		t.Fatal("remote_read listener 为 nil（enabled 却未启动）")
	}
	t.Cleanup(func() {
		_ = ln.Close()
		_ = h.Close()
		cancel()
	})
	return &bEnd{cfg: cfg, addr: ln.Addr(), bFP: bID.Fingerprint()}
}

// writeBFile 在 B 侧卷上写 `<owner>/user/<rel>`。
func writeBFile(t *testing.T, cfg *server.Config, rel string, body []byte) {
	t.Helper()
	abs := filepath.Join(cfg.StorageRoot, testOwner, "user", filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

// newAClient 构造指向该 B 端（直连 Dialer，绕过 mesh 服务发现——本包测的是客户端行为）。
//
// aID 必须**显式传入**：它要与 B 侧 mesh_readers 里登记的指纹一致，否则握手 pinning 必失败
// （这里刻意不做「自动生成」，避免测试写出「自己和自己握手」的假绿）。
func newAClient(t *testing.T, b *bEnd, aID *tunnel.Identity, pins ...string) *remote.Client {
	t.Helper()
	if len(pins) == 0 {
		pins = []string{b.bFP}
	}
	opts := []remote.Option{remote.WithIdentity(aID)}
	for _, p := range pins {
		opts = append(opts, remote.WithPeerPin(testNodeA, p))
	}
	dialer := remote.DialerFunc(func(ctx context.Context, node string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "tcp", b.addr)
	})
	c := remote.New(dialer, opts...)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// TestClient_ListStatOpen_EndToEnd 端到端钉住：真握手 + 真加密 + 授权生效 + 下载字节全等。
func TestClient_ListStatOpen_EndToEnd(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	aID, err := tunnel.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	b := startBEnd(t, aID.Fingerprint())
	bodyA := []byte("remote client e2e content A")
	big := bytes.Repeat([]byte("y"), 140_000) // > 64 KiB 隧道帧上限：多帧流式
	writeBFile(t, b.cfg, "docs/a.bin", bodyA)
	writeBFile(t, b.cfg, "docs/big.bin", big)

	c := newAClient(t, b, aID)
	ref, err := remote.ParseRef("remote://" + testNodeA + "/" + testVol + "/docs")
	if err != nil {
		t.Fatal(err)
	}

	assertRemoteList(t, c, ref)
	assertRemoteStat(t, c, bodyA)
	assertRemoteOpen(t, c, bodyA, big)
	assertRemoteRange(t, c, bodyA, big)
}

// assertRemoteRange 钉住 remoteFS.OpenRangeRead（集群出口随机访问地基）：
// Range 定点读 == 原文件对应明文段；负偏移/非法长度报错。
func assertRemoteRange(t *testing.T, c *remote.Client, bodyA, big []byte) {
	t.Helper()
	fs := c.FS(mustRef(t, testVol+"/docs"))
	rr, ok := fs.(syncpkg.RangeReader)
	if !ok {
		t.Fatal("remoteFS 应实现 syncpkg.RangeReader")
	}
	// 中间段定点读（Range 语义；path 为卷内相对完整路径 docs/a.bin——FS 根=owner 命名空间）。
	rc, rerr := rr.OpenRangeRead(context.Background(), "docs/a.bin", 2, 5)
	if rerr != nil {
		t.Fatalf("OpenRangeRead: %v", rerr)
	}
	got, gerr := io.ReadAll(rc)
	rc.Close()
	if gerr != nil {
		t.Fatalf("ReadAll: %v", gerr)
	}
	if !bytes.Equal(got, bodyA[2:7]) {
		t.Fatalf("Range 段=%q want %q", got, bodyA[2:7])
	}
	// 尾部段。
	rc2, rerr2 := rr.OpenRangeRead(context.Background(), "docs/big.bin", int64(len(big)-10), 10)
	if rerr2 != nil {
		t.Fatalf("OpenRangeRead 尾部: %v", rerr2)
	}
	tail, terr := io.ReadAll(rc2)
	rc2.Close()
	if terr != nil {
		t.Fatalf("ReadAll 尾部: %v", terr)
	}
	if !bytes.Equal(tail, big[len(big)-10:]) {
		t.Fatalf("尾部段 != 原尾部")
	}
	// 负偏移/非法长度 fail-closed。
	if _, err := rr.OpenRangeRead(context.Background(), "docs/a.bin", -1, 5); err == nil {
		t.Fatal("负偏移应报错")
	}
	// 零长度 = **空区间成功**（长度契约统一，2026-10-14 跨层扫雷）：此前 remoteFS 直接报错，
	// 而本地卷/加密卷返回空流 ⇒ 同一调用随卷类型可成可败。空区间不触网、不读字节。
	rc0, rerr0 := rr.OpenRangeRead(context.Background(), "docs/a.bin", 0, 0)
	if rerr0 != nil {
		t.Fatalf("零长度应为空区间成功（契约与本地卷/加密卷一致）: %v", rerr0)
	}
	got0, gerr0 := io.ReadAll(rc0)
	_ = rc0.Close()
	if gerr0 != nil || len(got0) != 0 {
		t.Fatalf("零长度应为空流, got %q err=%v", got0, gerr0)
	}
	if _, err := rr.OpenRangeRead(context.Background(), "docs/a.bin", 0, -1); err == nil {
		t.Fatal("负长度应报错（非法区间）")
	}
}

// mustRef 解析 remote://<node>/<vol>[/<path>]（测试用）。
func mustRef(t *testing.T, volPath string) remote.Ref {
	t.Helper()
	ref, err := remote.ParseRef("remote://" + testNodeA + "/" + volPath)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// assertRemoteList 钉住 List：条目数量与卷名透传。
func assertRemoteList(t *testing.T, c *remote.Client, ref remote.Ref) {
	t.Helper()
	infos, err := c.List(context.Background(), ref)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(infos) != 2 {
		t.Fatalf("List 应返回 2 个条目, got %+v", infos)
	}
	for _, fi := range infos {
		if fi.Volume != testVol {
			t.Fatalf("条目应带卷名 %q: %+v", testVol, fi)
		}
	}
}

// assertRemoteStat 钉住 Stat 三分支：文件（含 checksum）/ 不存在 / 目录。
func assertRemoteStat(t *testing.T, c *remote.Client, bodyA []byte) {
	t.Helper()
	fileRef, _ := remote.ParseRef("remote://" + testNodeA + "/" + testVol + "/docs/a.bin")
	st, err := c.Stat(context.Background(), fileRef)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if st == nil || st.Size != int64(len(bodyA)) || st.IsDir {
		t.Fatalf("Stat 结果不符: %+v", st)
	}
	wantCS := sha256.Sum256(bodyA)
	if st.Checksum != hex.EncodeToString(wantCS[:]) {
		t.Fatalf("Stat checksum=%q want %q", st.Checksum, hex.EncodeToString(wantCS[:]))
	}
	missingRef, _ := remote.ParseRef("remote://" + testNodeA + "/" + testVol + "/docs/nope.bin")
	if got, err := c.Stat(context.Background(), missingRef); err != nil || got != nil {
		t.Fatalf("不存在的路径应 (nil,nil)，got (%+v, %v)", got, err)
	}
	dirRef, _ := remote.ParseRef("remote://" + testNodeA + "/" + testVol + "/docs")
	if got, err := c.Stat(context.Background(), dirRef); err != nil || got == nil || !got.IsDir {
		t.Fatalf("目录 stat 应 IsDir=true，got (%+v, %v)", got, err)
	}
}

// assertRemoteOpen 钉住 open：小文件与大文件（后者跨隧道多帧）逐字节全等。
func assertRemoteOpen(t *testing.T, c *remote.Client, bodyA, big []byte) {
	t.Helper()
	for _, tc := range []struct {
		rel  string
		want []byte
	}{{"docs/a.bin", bodyA}, {"docs/big.bin", big}} {
		r, _ := remote.ParseRef("remote://" + testNodeA + "/" + testVol + "/" + tc.rel)
		rc, err := c.Open(context.Background(), r)
		if err != nil {
			t.Fatalf("Open(%s): %v", tc.rel, err)
		}
		got, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("读取 %s: %v", tc.rel, err)
		}
		if !bytes.Equal(got, tc.want) {
			t.Fatalf("%s 内容不符: got %d 字节 want %d 字节", tc.rel, len(got), len(tc.want))
		}
	}
}

// TestClient_UnpinnedPeer_FailsClosed 钉住不 TOFU：未配 pin 立即拒，且**不发起连接**。
func TestClient_UnpinnedPeer_FailsClosed(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	aID, _ := tunnel.GenerateIdentity()
	b := startBEnd(t, aID.Fingerprint())
	writeBFile(t, b.cfg, "docs/a.bin", []byte("x"))

	dialed := false
	aID2, _ := tunnel.GenerateIdentity()
	c := remote.New(remote.DialerFunc(func(context.Context, string) (net.Conn, error) {
		dialed = true
		return nil, io.EOF
	}), remote.WithIdentity(aID2)) // 故意不配 WithPeerPin
	t.Cleanup(func() { _ = c.Close() })

	ref, _ := remote.ParseRef("remote://" + testNodeA + "/" + testVol + "/docs")
	if _, err := c.List(context.Background(), ref); err == nil {
		t.Fatal("未配 pin 应 fail-closed 报错")
	}
	if dialed {
		t.Fatal("未配 pin 时不得发起连接（应在拨号前拒绝）")
	}
}

// TestClient_WrongPin_FailsClosed 钉住指纹不符时握手失败（不降级、不回落明文）。
func TestClient_WrongPin_FailsClosed(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	aID, _ := tunnel.GenerateIdentity()
	b := startBEnd(t, aID.Fingerprint())
	writeBFile(t, b.cfg, "docs/a.bin", []byte("x"))

	otherID, _ := tunnel.GenerateIdentity()
	c := newAClient(t, b, aID, otherID.Fingerprint()) // pin 成别人的指纹（A 的身份仍是 B 登记的那个）

	ref, _ := remote.ParseRef("remote://" + testNodeA + "/" + testVol + "/docs")
	if _, err := c.List(context.Background(), ref); err == nil {
		t.Fatal("pin 不符应握手失败")
	}
}

// TestClient_MissingIdentity_FailsClosed 钉住未配身份即拒（无身份无法双向 pin）。
func TestClient_MissingIdentity_FailsClosed(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	b := &bEnd{addr: "127.0.0.1:1", bFP: "sha256:" + strings.Repeat("a", 64)}
	c := remote.New(remote.DialerFunc(func(context.Context, string) (net.Conn, error) {
		t.Fatal("未配身份时不得发起连接")
		return nil, io.EOF
	}), remote.WithPeerPin(testNodeA, b.bFP))
	t.Cleanup(func() { _ = c.Close() })

	ref, _ := remote.ParseRef("remote://" + testNodeA + "/" + testVol + "/docs")
	if _, err := c.List(context.Background(), ref); err == nil {
		t.Fatal("未配身份应 fail-closed 报错")
	}
}

// TestClient_LinkReuse 钉住「一个节点一条链路」：多次调用复用同一 mux（握手只跑一次）。
func TestClient_LinkReuse(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	aID, _ := tunnel.GenerateIdentity()
	b := startBEnd(t, aID.Fingerprint())
	writeBFile(t, b.cfg, "docs/a.bin", []byte("reuse"))

	var dialCount int
	dialer := remote.DialerFunc(func(ctx context.Context, node string) (net.Conn, error) {
		dialCount++
		var d net.Dialer
		return d.DialContext(ctx, "tcp", b.addr)
	})
	c := remote.New(dialer, remote.WithIdentity(aID), remote.WithPeerPin(testNodeA, b.bFP))
	t.Cleanup(func() { _ = c.Close() })

	ref, _ := remote.ParseRef("remote://" + testNodeA + "/" + testVol + "/docs")
	for i := range 3 {
		if _, err := c.List(context.Background(), ref); err != nil {
			t.Fatalf("第 %d 次 List: %v", i, err)
		}
	}
	if dialCount != 1 {
		t.Fatalf("同节点多次调用应只拨号 1 次（复用链路），got %d", dialCount)
	}
}

// TestRemoteFS_ReadAndUnsupportedWrites 钉住 sync.FS 形态：读可用、写明确 unsupported。
// TestRemoteFS_ReadsAndWritesWithoutWriteDialer 覆盖「读方法可用 + 写方法在**未配置写面**时
// fail-closed」两件事。
//
// 本条自 Y 二期 P3-c 起更名（原名 TestRemoteFS_ReadAndUnsupportedWrites）：写批次已实现，
// 写方法不再返回 `ErrUnsupported`，而是走独立写面的 `ErrWriteNotConfigured`——语义仍是
// fail-closed（绝不静默成功、也不回落读面链路绕过写面授权）。
func TestRemoteFS_ReadsAndWritesWithoutWriteDialer(t *testing.T) {
	// 并行化：本测试不依赖 t.Setenv/全局可变状态。
	t.Parallel()
	aID, _ := tunnel.GenerateIdentity()
	b := startBEnd(t, aID.Fingerprint())
	writeBFile(t, b.cfg, "docs/a.bin", []byte("fs content"))

	c := newAClient(t, b, aID)
	ref, _ := remote.ParseRef("remote://" + testNodeA + "/" + testVol)
	fs := c.FS(ref)

	assertFSReadSide(t, fs)
	assertFSWritesFailClosed(t, fs)
}

// assertFSReadSide 钉住 FS 读面：ListDir / Stat / OpenRead。
func assertFSReadSide(t *testing.T, fs syncpkg.FS) {
	t.Helper()
	ctx := context.Background()
	// 读：ListDir 返回完整相对路径（FS 契约）
	entries, err := fs.ListDir(ctx, "docs")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "docs/a.bin" {
		t.Fatalf("ListDir 的 Path 必须是 FS 根相对完整路径: %+v", entries)
	}
	// 读：Stat 存在/不存在
	st, err := fs.Stat(ctx, "docs/a.bin")
	if err != nil || st == nil || st.Size != int64(len("fs content")) {
		t.Fatalf("FS.Stat 不符: (%+v, %v)", st, err)
	}
	if got, sErr := fs.Stat(ctx, "docs/none"); sErr != nil || got != nil {
		t.Fatalf("FS.Stat 不存在应 (nil,nil): (%+v, %v)", got, sErr)
	}
	// 读：卷根 Stat 以目录条目表达
	if got, sErr := fs.Stat(ctx, ""); sErr != nil || got == nil || !got.IsDir {
		t.Fatalf("卷根 Stat 应为目录: (%+v, %v)", got, sErr)
	}
	// 读：OpenRead
	rc, err := fs.OpenRead(ctx, "docs/a.bin")
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(got) != "fs content" {
		t.Fatalf("OpenRead 内容=%q", got)
	}
}

// assertFSWritesFailClosed 钉住写面 fail-closed：未配置写面拨号器时四个写方法都报
// ErrWriteNotConfigured（不得静默成功、不得回落读面链路绕过写面授权）。
func assertFSWritesFailClosed(t *testing.T, fs syncpkg.FS) {
	t.Helper()
	ctx := context.Background()
	// 写：本客户端未配置写面拨号器 ⇒ 四个方法都必须 fail-closed（不得静默成功）
	for name, err := range map[string]error{
		"WriteFile": fs.WriteFile(ctx, syncpkg.LogicalKey{}, "docs/new.bin", strings.NewReader("x"), 1, time.Now().Unix()),
		"Rename":    fs.Rename(ctx, "docs/a.bin", "docs/b.bin"),
		"Delete":    fs.Delete(ctx, "docs/a.bin"),
		"MakeDir":   fs.MakeDir(ctx, "docs/sub"),
	} {
		if err == nil {
			t.Fatalf("%s 应返回错误（不得静默成功）", name)
		}
		// 必须可用 errors.Is 判定（哨兵错误经 %w 包装）——调用方据此区分「未配置写面」与真实失败。
		if !errors.Is(err, remote.ErrWriteNotConfigured) {
			t.Fatalf("%s 的错误应包装 remote.ErrWriteNotConfigured: %v", name, err)
		}
	}
}

// writeBSidecar 在 B 侧卷写 sidecar（`<owner>/meta/<rel>.meta`）——与写路径同构：
// meta.Calculator 算分块 + Marshal 落盘。用于 cross-node meta 面（op=meta）的端到端。
func writeBSidecar(t *testing.T, cfg *server.Config, rel string, body []byte) {
	t.Helper()
	calc, err := meta.NewCalculator(int64(len(body)), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if _, werr := calc.ReadFrom(bytes.NewReader(body)); werr != nil {
		t.Fatal(werr)
	}
	raw, merr := meta.Marshal(calc.Finish())
	if merr != nil {
		t.Fatal(merr)
	}
	abs := filepath.Join(cfg.StorageRoot, testOwner, filepath.FromSlash(meta.MetaPath("user/"+rel)))
	if mkErr := os.MkdirAll(filepath.Dir(abs), 0o755); mkErr != nil {
		t.Fatal(mkErr)
	}
	if werr := os.WriteFile(abs, raw, 0o644); werr != nil {
		t.Fatal(werr)
	}
}

// TestClient_Meta_EndToEnd：跨节点 meta 面（op=meta）——持有侧用自身可信栈把
// **用户相对路径**解析为 sidecar（调用方无需也不得拼接 meta 桶段，凭证范围语义因此
// 仍作用在用户路径上）；无 sidecar → 404 → os.ErrNotExist（预期降级可区分）。
func TestClient_Meta_EndToEnd(t *testing.T) {
	t.Parallel()
	aID, err := tunnel.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	b := startBEnd(t, aID.Fingerprint())
	body := []byte("remote meta payload")
	writeBFile(t, b.cfg, "docs/m.bin", body)
	writeBSidecar(t, b.cfg, "docs/m.bin", body)
	c := newAClient(t, b, aID)

	raw, merr := c.Meta(context.Background(), mustRef(t, testVol+"/docs/m.bin"))
	if merr != nil {
		t.Fatalf("Meta: %v", merr)
	}
	fm, uerr := meta.Unmarshal(raw)
	if uerr != nil {
		t.Fatalf("Meta 返回的 sidecar 应可解析: %v", uerr)
	}
	if fm.Size != int64(len(body)) {
		t.Fatalf("sidecar size=%d want %d", fm.Size, len(body))
	}

	// 无 sidecar（存量/旁路写）→ 404 → 包装 os.ErrNotExist。
	writeBFile(t, b.cfg, "docs/none.bin", []byte("no sidecar"))
	if _, nerr := c.Meta(context.Background(), mustRef(t, testVol+"/docs/none.bin")); !errors.Is(nerr, os.ErrNotExist) {
		t.Fatalf("无 sidecar 应回 os.ErrNotExist, got %v", nerr)
	}
}
