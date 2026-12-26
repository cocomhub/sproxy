// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// copy_ops_test.go 钉住**通用复制**（`Service.CopyFile`）的领域语义：
//   - 本地同卷复制：读源 → 统一写内核写目标（源保留、内容一致、checksum 记录一致）；
//   - 目标已存在：默认 409（**绝不静默覆盖**）；`Force=true` 先删后写；
//   - 源不存在：404（不落空写）；
// （外部卷同卷复制的 blob 直拷路径由 e2e `TestE2E_CLI_Cp_*` 覆盖真实链路。）
//
// 变异：去掉 Force 的先删 → 「force 覆盖」断言红。

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestCopyFile_LocalSameVolume：本地同卷复制（写内核路径）。
func TestCopyFile_LocalSameVolume(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults() // 写面装配钩子（写内核路由/锁/定位）——复制走写内核必需
	const body = "copy me"
	sum := sha256Hex([]byte(body))
	// 源直接落盘（不经 HTTP 上传装配钩子；顺带覆盖「源无记录 checksum ⇒ 先算一遍」分支）。
	if err := os.MkdirAll(filepath.Join(env.root, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.root, "alice", "user", "a.txt"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := env.svc.CopyFile(context.Background(), CopyFileInput{Owner: "alice", From: "a.txt", To: "b.txt"})
	if err != nil {
		t.Fatalf("CopyFile: %v", err)
	}
	if res.VolumeCopy {
		t.Error("本地卷不应走卷内 blob 直拷")
	}
	if res.Checksum != sum || res.Size != int64(len(body)) {
		t.Fatalf("结果元信息不符: %+v want checksum=%s size=%d", res, sum, len(body))
	}
	// 源保留 + 目标存在且内容一致。
	if got := env.readFile(t, "alice", "user/a.txt"); !bytes.Equal(got, []byte(body)) {
		t.Fatalf("源应保留且内容一致: %q", got)
	}
	if got := env.readFile(t, "alice", "user/b.txt"); !bytes.Equal(got, []byte(body)) {
		t.Fatalf("目标内容不一致: %q", got)
	}

	// 目标已存在且**内容不同** → 409（不静默覆盖）；Force → 覆盖成功。
	// （内容相同 → 写内核幂等成功，与既有 copy API 语义一致。）
	if err := os.WriteFile(filepath.Join(env.root, "alice", "user", "b.txt"), []byte("different"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, cerr := env.svc.CopyFile(context.Background(), CopyFileInput{Owner: "alice", From: "a.txt", To: "b.txt"}); cerr == nil {
		t.Error("目标已存在且内容不同应 409")
	}
	if _, cerr := env.svc.CopyFile(context.Background(), CopyFileInput{Owner: "alice", From: "a.txt", To: "b.txt", Force: true}); cerr != nil {
		t.Fatalf("Force 覆盖应成功: %v", cerr)
	}
	if got := env.readFile(t, "alice", "user/b.txt"); !bytes.Equal(got, []byte(body)) {
		t.Fatalf("Force 覆盖后内容应为源内容: %q", got)
	}
	// 源不存在 → 404。
	if _, cerr := env.svc.CopyFile(context.Background(), CopyFileInput{Owner: "alice", From: "missing.txt", To: "c.txt"}); cerr == nil {
		t.Error("源不存在应报错")
	}
}

// readFile 直接读租户根落盘内容（测试用；非加密卷 ⇒ 明文）。
func (e *dirsEnv) readFile(t *testing.T, owner, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(e.root, owner, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("读 %s/%s: %v", owner, rel, err)
	}
	return data
}

// TestCopyFile_ForceToNewTarget 强制复制到**不存在**的目标必须成功（2026-12-04 修正）。
//
// 缺陷：`Force` 分支无条件预删目标，而 `DeleteFile` 在定位之前校验 `ExpectedChecksum`
// ⇒ 目标不存在时 checksum 为空 → 400「缺少 X-File-Checksum 请求头」。S3 CopyObject
// （默认覆盖语义）把这个组合变成主路径，才暴露出来。
func TestCopyFile_ForceToNewTarget(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	const body = "force-new"
	if err := os.MkdirAll(filepath.Join(env.root, "alice", "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.root, "alice", "user", "src.txt"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := env.svc.CopyFile(context.Background(), CopyFileInput{
		Owner: "alice", From: "src.txt", To: "brand-new.txt", Force: true,
	}); err != nil {
		t.Fatalf("Force 复制到不存在目标应成功, got %v", err)
	}
	if got := env.readFile(t, "alice", "user/brand-new.txt"); !bytes.Equal(got, []byte(body)) {
		t.Fatalf("目标内容不一致: %q", got)
	}
}

// TestCopyFile_CrossVolumeSameRel_ExemptsSourceVolume 锁定「跨卷同 rel 通用复制」：
// 源卷持有同 rel 是预期状态；装配层 routeUpload 会按 AD-4 判「其它卷已存在同名」（生产
// checkVolumeUniqueness），同 rel 跨卷复制必须走豁免源卷的目标路由（RouteTarget），
// 否则首拷就 409（真机 default→enc1 同 rel 复制实测）。
func TestCopyFile_CrossVolumeSameRel_ExemptsSourceVolume(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableVolumes(t, "main", "disk2")
	writeUserFile(t, env, "alice", "user/a.txt", "cross-rel-body")

	routeFor := func(owner, rel, vol string, size int64) (UploadRoute, error) {
		owner = normalizeOwner(owner)
		tnt := env.volumeTenant(vol, owner)
		if tnt == nil || tnt.Root() == nil {
			return UploadRoute{}, &HTTPError{Status: http.StatusBadRequest, Message: errMsgInvalidPath}
		}
		route := UploadRoute{VolumeName: vol, Tenant: tnt, PhysSize: TenantPhysSizer(tnt)}
		env.reserveScope(&route, owner, rel, route.PhysicalSize(size))
		env.reservePool(&route, vol, route.PhysicalSize(size))
		route.Release = func() {
			if route.ScopeRes != nil {
				route.ScopeRes.Release()
			}
			if route.PoolRes != nil {
				route.PoolRes.Release()
			}
		}
		return route, nil
	}
	// 模拟生产 checkVolumeUniqueness：显式目标卷路由时若其它卷已持有该 rel ⇒ 409。
	env.routeUpload = func(ctx context.Context, owner, rel, explicitVol string, size int64, forceHomeVol string) (UploadRoute, error) {
		if explicitVol != "" {
			for _, v := range []string{"main", "disk2"} {
				if v == explicitVol {
					continue
				}
				root := env.volumeTenant(v, owner).Root()
				if _, err := root.Stat(rel); err == nil {
					return UploadRoute{}, &HTTPError{Status: http.StatusConflict, Message: "同名文件已存在于卷 \"" + v + "\""}
				}
			}
		}
		vol := explicitVol
		if vol == "" {
			vol = "main"
		}
		return routeFor(owner, rel, vol, size)
	}
	env.routeTarget = func(ctx context.Context, owner, rel, volName string, size int64) (UploadRoute, error) {
		return routeFor(owner, rel, volName, size)
	}
	env.locateOwnerFile = env.locateOwnerFileDefault
	env.enableWriteDefaults()
	// enableWriteDefaults 仅在 nil 时覆盖 routeUpload：重新绑定我们注入的两条路由。
	env.routeTarget = func(ctx context.Context, owner, rel, volName string, size int64) (UploadRoute, error) {
		return routeFor(owner, rel, volName, size)
	}
	env.rebuild()

	res, err := env.svc.CopyFile(context.Background(), CopyFileInput{
		Owner: "alice", From: "a.txt", To: "a.txt",
		FromVol: "main", ToVol: "disk2",
	})
	if err != nil {
		t.Fatalf("跨卷同 rel 复制应成功: %v", err)
	}
	if res.Checksum != sha256Hex([]byte("cross-rel-body")) {
		t.Fatalf("checksum=%q", res.Checksum)
	}
	got, rerr := os.ReadFile(filepath.Join(env.volDirs["disk2"], "alice", "user", "a.txt"))
	if rerr != nil || string(got) != "cross-rel-body" {
		t.Fatalf("目标内容缺失/不符: %q err=%v", got, rerr)
	}
	got, rerr = os.ReadFile(filepath.Join(env.volDirs["main"], "alice", "user", "a.txt"))
	if rerr != nil || string(got) != "cross-rel-body" {
		t.Fatalf("源应保留: %q err=%v", got, rerr)
	}
}
