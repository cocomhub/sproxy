// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cluster

// cluster_test.go 验证集群出口后端装配 + clusterFS（凭证池 → 持有节点真实卷）：
//  1. parseEgressConfig 缺 holder_node/volume/fingerprint 拒绝（fail-closed）。
//  2. NewBackend 构造成功（FS 断言 RangeReader/DirectURLProvider）。
//  3. holderRel 出口 owner key → 持有侧相对路径桥。
//  4. DirectURL 三态（egress_base / holder_public / 两者空回落）。
//  5. 写方法 fail-closed（出口只读）。

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/clustercred"
	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/remote"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/tunnel"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// memDialer 是 DialerFunc（拨号返回内存管道——federated 测试同构，本包只需 FS 断言
// 不实际建链）。
func memDialer() remote.Dialer {
	return remote.DialerFunc(func(ctx context.Context, node string) (net.Conn, error) {
		return new(memConn), nil
	})
}

type memConn struct{}

func (*memConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (*memConn) Write([]byte) (int, error)        { return 0, nil }
func (*memConn) Close() error                     { return nil }
func (*memConn) LocalAddr() net.Addr              { return dummyAddr{} }
func (*memConn) RemoteAddr() net.Addr             { return dummyAddr{} }
func (*memConn) SetDeadline(time.Time) error      { return nil }
func (*memConn) SetReadDeadline(time.Time) error  { return nil }
func (*memConn) SetWriteDeadline(time.Time) error { return nil }

type dummyAddr struct{}

func (dummyAddr) Network() string { return "mem" }
func (dummyAddr) String() string  { return "mem" }

// newTestIdentity 生成测试 Ed25519 身份（*tunnel.Identity）。
func newTestIdentity(t *testing.T) *tunnel.Identity {
	t.Helper()
	id, err := tunnel.GenerateIdentity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// egressVolume 构造 type: egress 卷（Extra 携带归属映射）。
func egressVolume(name string, extra map[string]any) volume.Volume {
	return volume.Volume{Name: name, Type: clustercred.TypeEgress, Extra: extra}
}

// TestParseEgressConfig_MissingRejected：缺 holder_node/volume/fingerprint → 拒绝。
func TestParseEgressConfig_MissingRejected(t *testing.T) {
	t.Parallel()
	cases := []map[string]any{
		{"holder_volume": "v", "holder_fingerprint": "fp", "holder_owner": "alice"}, // 缺 node
		{"holder_node": "n", "holder_fingerprint": "fp", "holder_owner": "alice"},   // 缺 volume
		{"holder_node": "n", "holder_volume": "v", "holder_owner": "alice"},         // 缺 fingerprint
		{"holder_node": "n", "holder_volume": "v", "holder_fingerprint": "fp"},      // 缺 holder_owner（评审 I2：必填）
		{}, // 全缺
	}
	for _, extra := range cases {
		if _, err := parseEgressConfig(egressVolume("eg1", extra)); err == nil {
			t.Errorf("缺字段配置应拒绝: %v", extra)
		}
	}
}

// TestNewBackend_FSAssertions：构造成功 → FS 断言 RangeReader + DirectURLProvider。
func TestNewBackend_FSAssertions(t *testing.T) {
	t.Parallel()
	id := newTestIdentity(t)
	v := egressVolume("eg1", map[string]any{
		"holder_node": "holder-a", "holder_volume": "main",
		"holder_fingerprint": "sha256:abcdef",
		"holder_owner":       "alice",
		"egress_base_url":    "https://eg.example.com",
	})
	be, err := NewBackend(context.Background(), v, memDialer(), id)
	if err != nil {
		t.Fatalf("NewBackend: %v", err)
	}
	defer be.Close()
	fs := be.FS()
	if _, ok := fs.(syncpkg.RangeReader); !ok {
		t.Fatal("clusterFS 应实现 RangeReader")
	}
	if _, ok := fs.(syncpkg.DirectURLProvider); !ok {
		t.Fatal("clusterFS 应实现 DirectURLProvider")
	}
}

// TestHolderRel_Bridge：出口 owner key → 持有侧相对路径桥。
func TestHolderRel_Bridge(t *testing.T) {
	t.Parallel()
	id := newTestIdentity(t)
	v := egressVolume("eg1", map[string]any{
		"holder_node": "h", "holder_volume": "v", "holder_fingerprint": "fp",
		"holder_owner": "alice",
	})
	be, err := NewBackend(context.Background(), v, memDialer(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	cf, ok := be.FS().(*clusterFS)
	if !ok {
		t.Fatalf("FS 类型=%T want *clusterFS", be.FS())
	}
	// 共享卷出口 owner key：<egressOwner>/user/dir/f.bin → dir/f.bin。
	got, err := cf.holderRel("alice/user/dir/f.bin")
	if err != nil || got != "dir/f.bin" {
		t.Fatalf("holderRel(alice/user/dir/f.bin)=%q err=%v want dir/f.bin", got, err)
	}
	// 独享卷：user/dir/f.bin → dir/f.bin。
	got2, err2 := cf.holderRel("user/dir/f.bin")
	if err2 != nil || got2 != "dir/f.bin" {
		t.Fatalf("holderRel(user/dir/f.bin)=%q err=%v want dir/f.bin", got2, err2)
	}
	// **评审 I2 回归**：路径含内层同名 `user/` 段（docs/user/tutorial.mp4）——
	// 必须按**第一个** /user/ 切（owner 桶边界），剥到 docs/user/tutorial.mp4；
	// 此前 LastIndex 剥到最后一段 `tutorial.mp4`（读错文件）。
	got3, err3 := cf.holderRel("alice/user/docs/user/tutorial.mp4")
	if err3 != nil || got3 != "docs/user/tutorial.mp4" {
		t.Fatalf("holderRel(alice/user/docs/user/tutorial.mp4)=%q err=%v want docs/user/tutorial.mp4", got3, err3)
	}
	// 第 4 轮对抗评审回归：用户目录名恰为 `user` → `alice/user/user/x.bin` 剥到
	// `user/x.bin`（此前又无条件 TrimPrefix("user/") → 误剥成 `x.bin`：404 或返回另一文件内容）。
	got4, err4 := cf.holderRel("alice/user/user/x.bin")
	if err4 != nil || got4 != "user/x.bin" {
		t.Fatalf("holderRel(alice/user/user/x.bin)=%q err=%v want user/x.bin", got4, err4)
	}
	// 空结果 → 报错。
	if _, err := cf.holderRel("user/"); err == nil {
		t.Fatal("剥前缀后空应报错")
	}
}

// TestDirectURL_ThreeStates：egress_base / holder_public / 两者空回落。
func TestDirectURL_ThreeStates(t *testing.T) {
	t.Parallel()
	// 1. egress_base_url → 302 出口自转发 + egress_forward=1。
	id := newTestIdentity(t)
	v1 := egressVolume("eg1", map[string]any{
		"holder_node": "h", "holder_volume": "v", "holder_fingerprint": "fp",
		"holder_owner":    "alice",
		"egress_base_url": "https://eg.example.com",
	})
	be1, err := NewBackend(context.Background(), v1, memDialer(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer be1.Close()
	u, ok, err := be1.FS().(syncpkg.DirectURLProvider).DirectURL(context.Background(), "dir/f.bin")
	if err != nil || !ok {
		t.Fatalf("DirectURL(egress_base): ok=%v err=%v", ok, err)
	}
	if !strings.Contains(u, "egress_base_url") && !strings.Contains(u, "eg.example.com") {
		t.Fatalf("DirectURL 应含出口 base: %q", u)
	}
	if !strings.Contains(u, "egress_forward=1") {
		t.Fatalf("DirectURL 应含 egress_forward=1（环打破）: %q", u)
	}
	// **评审 I3 回归**：真实调用点传的是出口侧 ownerKey（<owner>/user/<rel>），
	// 302 的 filename 必须是持有侧相对路径（剥前缀）——此前直接拼 ownerKey 致
	// 持有侧/二次进入 404。holderRel 后两形态同归 dir/f.bin。
	uKey, _, _ := be1.FS().(syncpkg.DirectURLProvider).DirectURL(context.Background(), "alice/user/dir/f.bin")
	if !strings.Contains(uKey, "filename=dir%2Ff.bin") && !strings.Contains(uKey, "filename=dir/f.bin") {
		t.Fatalf("DirectURL(ownerKey 形态) 应剥为持有侧相对路径: %q", uKey)
	}
	// 路径含内层 user/ 段：剥首个桶边界，保留内层段。
	uNested, _, _ := be1.FS().(syncpkg.DirectURLProvider).DirectURL(context.Background(), "alice/user/docs/user/f.bin")
	if !strings.Contains(uNested, "filename=docs%2Fuser%2Ff.bin") && !strings.Contains(uNested, "filename=docs/user/f.bin") {
		t.Fatalf("DirectURL(内层 user/) 应保留内层段: %q", uNested)
	}
	// 2. holder_public_base_url → 直跳持有（B2）。
	v2 := egressVolume("eg2", map[string]any{
		"holder_node": "h", "holder_volume": "v", "holder_fingerprint": "fp",
		"holder_owner":           "alice",
		"holder_public_base_url": "https://holder.example.com",
	})
	be2, err := NewBackend(context.Background(), v2, memDialer(), newTestIdentity(t))
	if err != nil {
		t.Fatal(err)
	}
	defer be2.Close()
	u2, ok2, err2 := be2.FS().(syncpkg.DirectURLProvider).DirectURL(context.Background(), "dir/f.bin")
	if err2 != nil || !ok2 {
		t.Fatalf("DirectURL(holder_public): ok=%v err=%v", ok2, err2)
	}
	if !strings.Contains(u2, "holder.example.com") {
		t.Fatalf("DirectURL 应直跳持有: %q", u2)
	}
	if strings.Contains(u2, "egress_forward") {
		t.Fatalf("B2 直跳持有不应含 egress_forward: %q", u2)
	}
	// **评审 I3**：B2 真实入参是 ownerKey 形态 → filename 必须剥为持有侧相对路径。
	u2Key, _, _ := be2.FS().(syncpkg.DirectURLProvider).DirectURL(context.Background(), "alice/user/dir/f.bin")
	if !strings.Contains(u2Key, "filename=dir%2Ff.bin") && !strings.Contains(u2Key, "filename=dir/f.bin") {
		t.Fatalf("B2 DirectURL(ownerKey) 应剥前缀: %q", u2Key)
	}
	if strings.Contains(u2Key, "alice/user") {
		t.Fatalf("B2 DirectURL 不得泄漏出口 owner 前缀: %q", u2Key)
	}
	// 3. 两 base 空 → (false, nil) 回落 A 态。
	v3 := egressVolume("eg3", map[string]any{
		"holder_node": "h", "holder_volume": "v", "holder_fingerprint": "fp",
		"holder_owner": "alice",
	})
	be3, err := NewBackend(context.Background(), v3, memDialer(), newTestIdentity(t))
	if err != nil {
		t.Fatal(err)
	}
	defer be3.Close()
	_, ok3, err3 := be3.FS().(syncpkg.DirectURLProvider).DirectURL(context.Background(), "f.bin")
	if err3 != nil || ok3 {
		t.Fatalf("两 base 空应 (_,false,nil): ok=%v err=%v", ok3, err3)
	}
}

// TestClusterFS_WriteReadOnly：写方法 fail-closed（出口只读）。
func TestClusterFS_WriteReadOnly(t *testing.T) {
	t.Parallel()
	id := newTestIdentity(t)
	v := egressVolume("eg1", map[string]any{
		"holder_node": "h", "holder_volume": "v", "holder_fingerprint": "fp",
		"holder_owner": "alice",
	})
	be, err := NewBackend(context.Background(), v, memDialer(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	fs := be.FS()
	if err := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "x", nil, 0, 0); err == nil {
		t.Fatal("WriteFile 应 fail-closed")
	}
	if err := fs.Delete(context.Background(), "x"); err == nil {
		t.Fatal("Delete 应 fail-closed")
	}
	if err := fs.MakeDir(context.Background(), "x"); err == nil {
		t.Fatal("MakeDir 应 fail-closed")
	}
}

// TestRegisterBackend：注册后可装配（幂等）。
func TestRegisterBackend(t *testing.T) {
	t.Parallel()
	RegisterBackend(memDialer(), newTestIdentity(t))
	defer registry.UnregisterBackendForTest(clustercred.TypeEgress)
	be, err := registry.NewBackend(context.Background(), egressVolume("eg1", map[string]any{
		"holder_node": "h", "holder_volume": "v", "holder_fingerprint": "fp",
		"holder_owner": "alice",
	}))
	if err != nil {
		t.Fatalf("registry.NewBackend: %v", err)
	}
	defer be.Close()
	if be.FS() == nil {
		t.Fatal("FS 不应为 nil")
	}
}

// TestClusterFS_FileMeta_HolderSidecarBridge：出口侧 FileMeta 必须把「出口 owner key」
// 归一到**持有侧用户相对路径**后经 remote meta 面取 sidecar。评审 P2-10：此前
// clusterFS 不自带 meta，被 trusted.Wrap 包成 TrustedVolumeFS，后者用
// `inner.OpenRead(meta.MetaPath(rel))` 取 → 键空间错位（`<owner>/meta/...`）→ 持有侧
// 恒 404 → **egress 卷下载静默零校验**（可信卷承诺不成立）。
func TestClusterFS_FileMeta_HolderSidecarBridge(t *testing.T) {
	t.Parallel()
	body := []byte("0123456789")
	calc, cerr := meta.NewCalculator(int64(len(body)), int64(len(body)))
	if cerr != nil {
		t.Fatal(cerr)
	}
	if _, werr := calc.ReadFrom(bytes.NewReader(body)); werr != nil {
		t.Fatal(werr)
	}
	want := calc.Finish()
	raw, merr := meta.Marshal(want)
	if merr != nil {
		t.Fatal(merr)
	}

	var gotPath string
	cf := &clusterFS{
		cfg:     egressConfig{HolderPath: "sub"},
		volName: "eg1",
		fetchMeta: func(_ context.Context, path string) ([]byte, error) {
			gotPath = path
			return raw, nil
		},
	}
	fm, err := cf.FileMeta(context.Background(), "alice/user/docs/f.bin")
	if err != nil {
		t.Fatalf("FileMeta: %v", err)
	}
	// 持有侧收到的必须是「用户桶相对路径 + holder_path 前缀」——**不含** owner 前缀、
	// **不含** meta 桶段（sidecar 由持有侧自身可信栈解析）。
	if gotPath != "sub/docs/f.bin" {
		t.Fatalf("fetchMeta 收到 %q want sub/docs/f.bin", gotPath)
	}
	if fm.Size != want.Size || fm.TotalSHA256 != want.TotalSHA256 {
		t.Fatalf("FileMeta 往返失真: %+v", fm)
	}
}

// TestClusterFS_FileMeta_NotFoundWrapsErrNotExist：持有侧无 sidecar（404）→ 出口侧必须
// 保留 os.ErrNotExist（调用方据此区分「无校验能力」的预期降级与**读取失败**告警）。
func TestClusterFS_FileMeta_NotFoundWrapsErrNotExist(t *testing.T) {
	t.Parallel()
	cf := &clusterFS{
		cfg: egressConfig{},
		fetchMeta: func(context.Context, string) ([]byte, error) {
			return nil, fmt.Errorf("remote: meta 不存在: %w", os.ErrNotExist)
		},
	}
	if _, err := cf.FileMeta(context.Background(), "alice/user/a.bin"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("FileMeta 应保留 os.ErrNotExist, got %v", err)
	}
}

// TestClusterFS_FileMeta_NoFetchAssembled：meta 面未装配 → fail-closed（不静默返回 nil
// 让调用方误以为「无 sidecar」而放行未校验内容）。
func TestClusterFS_FileMeta_NoFetchAssembled(t *testing.T) {
	t.Parallel()
	cf := &clusterFS{cfg: egressConfig{}}
	if _, err := cf.FileMeta(context.Background(), "alice/user/a.bin"); err == nil {
		t.Fatal("meta 面未装配应报错（fail-closed）")
	}
}

// TestClusterFS_FileMeta_BadPayloadRejected：持有侧返回畸形 JSON → 出口侧报错（
// fail-closed，不把不可解析的 sidecar 当「校验通过」）。
func TestClusterFS_FileMeta_BadPayloadRejected(t *testing.T) {
	t.Parallel()
	cf := &clusterFS{
		cfg: egressConfig{},
		fetchMeta: func(context.Context, string) ([]byte, error) {
			return []byte("{not-json"), nil
		},
	}
	if _, err := cf.FileMeta(context.Background(), "alice/user/a.bin"); err == nil {
		t.Fatal("畸形 sidecar 应报错")
	}
}

// TestNewBackend_Meta面已接线：NewBackend 必须注入 fetchMeta（否则生产装配下
// egress 又是「宣称 Provider 却取不到 meta」——本用例是装配缺线的回归护栏）。
func TestNewBackend_MetaFaceWired(t *testing.T) {
	t.Parallel()
	id := newTestIdentity(t)
	v := egressVolume("eg1", map[string]any{
		"holder_node": "h", "holder_volume": "v", "holder_fingerprint": "fp",
		"holder_owner": "alice",
	})
	be, err := NewBackend(context.Background(), v, memDialer(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer be.Close()
	cf, ok := be.FS().(*clusterFS)
	if !ok {
		t.Fatalf("FS 类型=%T want *clusterFS", be.FS())
	}
	if cf.fetchMeta == nil {
		t.Fatal("NewBackend 必须注入 meta 面（fetchMeta 为 nil = egress 零校验回归）")
	}
	if _, isProvider := any(be.FS()).(meta.Provider); !isProvider {
		t.Fatal("clusterFS 必须实现 meta.Provider（否则 trusted.Wrap 会套 TrustedVolumeFS 导致键空间错位）")
	}
}

// fakeClusterUnderlying 是 clusterFS.fs 的最小替身：记录收到（已归一）的路径，
// 供断言「holderRel 归一后才落到持有侧 FS」。
type fakeClusterUnderlying struct {
	gotPath  string
	gotRange bool
}

func (f *fakeClusterUnderlying) Stat(_ context.Context, p string) (*syncpkg.Entry, error) {
	f.gotPath = p
	return &syncpkg.Entry{Name: "f", Path: p, Size: 3}, nil
}
func (f *fakeClusterUnderlying) ListDir(_ context.Context, p string) ([]syncpkg.Entry, error) {
	f.gotPath = p
	return []syncpkg.Entry{{Name: "a", Path: p + "/a"}}, nil
}
func (f *fakeClusterUnderlying) OpenRead(_ context.Context, p string) (io.ReadCloser, error) {
	f.gotPath = p
	return io.NopCloser(strings.NewReader("abc")), nil
}
func (f *fakeClusterUnderlying) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return nil
}
func (f *fakeClusterUnderlying) Rename(context.Context, string, string) error { return nil }
func (f *fakeClusterUnderlying) Delete(context.Context, string) error         { return nil }
func (f *fakeClusterUnderlying) MakeDir(context.Context, string) error        { return nil }

// rangeUnderlying 额外实现 RangeReader（集群出口的区间读透传依赖它）。
type rangeUnderlying struct{ fakeClusterUnderlying }

func (f *rangeUnderlying) OpenRangeRead(_ context.Context, p string, off, size int64) (io.ReadCloser, error) {
	f.gotPath = p
	f.gotRange = true
	return io.NopCloser(strings.NewReader("abc")), nil
}

// TestClusterFS_PassthroughNormalizesPath 锁定 Stat/ListDir/OpenRead 三个读方法都经
// holderRel 归一后才落到持有侧 FS（带 holder_path 前缀 + 已剥 owner 前缀）。
func TestClusterFS_PassthroughNormalizesPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	up := &fakeClusterUnderlying{}
	cf := &clusterFS{fs: up, cfg: egressConfig{HolderPath: "sub"}, volName: "eg1"}

	if _, err := cf.Stat(ctx, "alice/user/docs/f.bin"); err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if up.gotPath != "sub/docs/f.bin" {
		t.Fatalf("Stat 收到的持有侧路径 = %q，want sub/docs/f.bin", up.gotPath)
	}
	if _, err := cf.ListDir(ctx, "alice/user/docs"); err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	if up.gotPath != "sub/docs" {
		t.Fatalf("ListDir 收到的持有侧路径 = %q，want sub/docs", up.gotPath)
	}
	if _, err := cf.OpenRead(ctx, "bob/user/x/y.txt"); err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	if up.gotPath != "sub/x/y.txt" {
		t.Fatalf("OpenRead 收到的持有侧路径 = %q，want sub/x/y.txt", up.gotPath)
	}
	// 非法 owner key（剥前缀后为空）⇒ 三个方法都在**到达持有侧之前**报错。
	for _, call := range []func() error{
		func() error { _, err := cf.Stat(ctx, "user/"); return err },
		func() error { _, err := cf.ListDir(ctx, "user/"); return err },
		func() error { _, err := cf.OpenRead(ctx, "user/"); return err },
	} {
		if err := call(); err == nil {
			t.Fatal("空 rel 必须报错（不得到达持有侧 FS）")
		}
	}
}

// TestClusterFS_OpenRangeRead 锁定区间读两条路径：
// 底层实现 RangeReader ⇒ 透传归一后的路径；底层未实现 ⇒ 明确报错（不静默整读）。
func TestClusterFS_OpenRangeRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	up := &rangeUnderlying{}
	cf := &clusterFS{fs: up, cfg: egressConfig{HolderPath: "sub"}}
	rc, err := cf.OpenRangeRead(ctx, "alice/user/docs/f.bin", 1, 2)
	if err != nil {
		t.Fatalf("OpenRangeRead: %v", err)
	}
	_ = rc.Close()
	if !up.gotRange || up.gotPath != "sub/docs/f.bin" {
		t.Fatalf("区间读应透传归一后的路径，got path=%q range=%v", up.gotPath, up.gotRange)
	}

	plain := &fakeClusterUnderlying{}
	cf2 := &clusterFS{fs: plain, cfg: egressConfig{}}
	if _, err := cf2.OpenRangeRead(ctx, "alice/user/x", 0, 1); err == nil {
		t.Fatal("底层未实现 RangeReader 时必须报错（不得静默整读）")
	}
}

// TestClusterFS_RenameReadOnly 锁定 Rename 与其它写方法同样 fail-closed（出口只读）。
func TestClusterFS_RenameReadOnly(t *testing.T) {
	t.Parallel()
	cf := &clusterFS{fs: &fakeClusterUnderlying{}, cfg: egressConfig{}}
	if err := cf.Rename(context.Background(), "a", "b"); !errors.Is(err, errEgressReadOnly) {
		t.Fatalf("Rename 应返回 errEgressReadOnly，got %v", err)
	}
}
