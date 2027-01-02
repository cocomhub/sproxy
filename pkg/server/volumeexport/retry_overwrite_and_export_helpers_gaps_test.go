// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeexport

// retry_overwrite_and_export_helpers_gaps_test.go 补齐 volumeexport 剩余低覆盖辅助：
//   - retryOverwrite（71.4%）：DeleteFile 错误、重写 spool 打开失败、重写配额不足跳过、成功覆盖；
//   - importVolumeAllowed（75%）：nil/未装配/未知卷/合法卷/无权卷；
//   - resolveVolName / buildManifest / walkUserFiles / walkVolumes / writeEntry / ListSources 默认分支。

import (
	"archive/tar"
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

func TestRetryOverwrite_Branches(t *testing.T) {
	t.Parallel()
	conflict := &files.HTTPError{Status: http.StatusConflict, Message: "同名"}

	// DeleteFile 失败（路径非法）⇒ handled=true 且返回错误。
	f := newFixture(t)
	f.writeUserFile(t, "a.txt", "old")
	badBlob := newSpoolTestBlob(t, "new")
	badWC := &importWriteCtx{
		r:     httptest.NewRequest(http.MethodPost, "/api/volumes/import", nil),
		owner: "alice", explicitVol: "main", userRel: "../evil", overwrite: true, exists: true,
		blob: badBlob, res: &ImportResult{Success: true},
	}
	handled, err := f.svc.retryOverwrite(badWC, files.WriteFileInput{Owner: "alice", RemotePath: "../evil", ExplicitVol: "main"}, conflict)
	if !handled || err == nil {
		t.Fatalf("DeleteFile 失败应 handled=true+err，got %v %v", handled, err)
	}

	// 删旧成功但 spool 打开失败 ⇒ handled=true + 错误。
	missingBlob := importBlob{path: newSpoolTestBlob(t, "x").path + ".missing", size: 1}
	wcOpen := &importWriteCtx{
		r:     httptest.NewRequest(http.MethodPost, "/api/volumes/import", nil),
		owner: "alice", explicitVol: "main", userRel: "a.txt", overwrite: true, exists: true,
		blob: missingBlob, res: &ImportResult{Success: true},
	}
	handled, err = f.svc.retryOverwrite(wcOpen, files.WriteFileInput{Owner: "alice", RemotePath: "a.txt", ExplicitVol: "main"}, conflict)
	if !handled || err == nil {
		t.Fatalf("spool 打开失败应 handled=true+err，got %v %v", handled, err)
	}

	// 重写配额不足 ⇒ 跳过记账（handled=true, nil）。
	fq := newFixtureWithQuotaLimit(t, 5)
	fq.writeUserFile(t, "big.txt", "old") // 3 字节
	bigBlob := newSpoolTestBlob(t, strings.Repeat("x", 20))
	wcQuota := &importWriteCtx{
		r:     httptest.NewRequest(http.MethodPost, "/api/volumes/import", nil),
		owner: "alice", explicitVol: "main", userRel: "big.txt", overwrite: true, exists: true,
		blob: bigBlob, res: &ImportResult{Success: true},
	}
	handled, err = fq.svc.retryOverwrite(wcQuota, files.WriteFileInput{
		Owner: "alice", RemotePath: "big.txt", ExplicitVol: "main", ClientSize: 20,
	}, conflict)
	if !handled || err != nil {
		t.Fatalf("重写配额不足应 handled=true,nil，got %v %v", handled, err)
	}
	if wcQuota.res.Skipped != 1 || !strings.Contains(strings.Join(wcQuota.res.Errors, "\n"), "配额不足（跳过）") {
		t.Fatalf("配额跳过记账不符: %+v", wcQuota.res)
	}

	// 成功覆盖：旧删新写 + Imported++。
	fOk := newFixture(t)
	fOk.writeUserFile(t, "a.txt", "old")
	okBlob := newSpoolTestBlob(t, "new")
	okCS, csErr := okBlob.checksum()
	if csErr != nil {
		t.Fatalf("blob.checksum: %v", csErr)
	}
	wcOk := &importWriteCtx{
		r:     httptest.NewRequest(http.MethodPost, "/api/volumes/import", nil),
		owner: "alice", explicitVol: "main", userRel: "a.txt", overwrite: true, exists: true,
		blob: okBlob, res: &ImportResult{Success: true},
	}
	handled, err = fOk.svc.retryOverwrite(wcOk, files.WriteFileInput{
		Owner: "alice", RemotePath: "a.txt", ExplicitVol: "main", ClientSize: 3, ExpectedChecksum: okCS,
	}, conflict)
	if !handled || err != nil || wcOk.res.Imported != 1 {
		t.Fatalf("成功覆盖不符: handled=%v err=%v res=%+v", handled, err, wcOk.res)
	}
}

func TestImportVolumeAllowed_Branches(t *testing.T) {
	t.Parallel()
	if (*Service)(nil).importVolumeAllowed("alice", "main") {
		t.Fatal("nil Service 应 false")
	}
	if (&Service{}).importVolumeAllowed("alice", "main") {
		t.Fatal("未装配 volSet 应 false")
	}
	f := newFixture(t)
	if !f.svc.importVolumeAllowed("alice", "main") {
		t.Fatal("合法卷应 true")
	}
	if f.svc.importVolumeAllowed("alice", "ghost") {
		t.Fatal("未知卷应 false")
	}
	// 无权卷：Set 中卷 Owner 与请求 owner 不同。
	set := registry.NewSet([]volume.Volume{{Name: "priv", Type: "webdav", Owner: "bob"}}, nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })
	svc := &Service{}
	svc.SetDeps(func() *registry.Set { return set }, nil, nil, nil, nil, nil, nil, nil)
	if svc.importVolumeAllowed("alice", "priv") {
		t.Fatal("无权卷应 false")
	}
}

func TestExportHelperBranches(t *testing.T) {
	t.Parallel()
	// resolveVolName：无 set 空/显式；有 set 默认卷名。
	if got := (&Service{}).resolveVolName(""); got != "" {
		t.Fatalf("无 set 空显式卷应空，got %q", got)
	}
	if got := (&Service{}).resolveVolName("v1"); got != "v1" {
		t.Fatalf("显式卷应透传，got %q", got)
	}
	f := newFixture(t)
	if got := f.svc.resolveVolName(""); got != "main" {
		t.Fatalf("有 set 空显式卷应默认卷 main，got %q", got)
	}

	// buildManifest：台账按卷维度命中 / 回落 Get / 未注入。
	written := []volumeExportWritten{{src: volumeExportSource{volName: "main"}, entry: ManifestEntry{Path: "user/a.txt", Size: 3}}}
	withVol := &Service{checksumStoreFor: func(string) ChecksumStore { return &ledgerVolumeGet{} }}
	if mf := withVol.buildManifest("alice", written, "main"); len(mf.Files) != 1 || mf.Files[0].Ledger != "volsum" {
		t.Fatalf("卷维度台账未命中: %+v", mf.Files)
	}
	withPlain := &Service{checksumStoreFor: func(string) ChecksumStore { return &ledgerOnlyGet{} }}
	if mf := withPlain.buildManifest("alice", written, "main"); len(mf.Files) != 1 || mf.Files[0].Ledger != "sum" {
		t.Fatalf("无卷维度台账应回落 Get: %+v", mf.Files)
	}
	if mf := (&Service{}).buildManifest("alice", written, "main"); len(mf.Files) != 1 || mf.Files[0].Ledger != "" {
		t.Fatalf("未注入台账时 Ledger 应空: %+v", mf.Files)
	}

	// walkUserFiles：根已关闭 ⇒ 传播 ReadDir 错误。
	closed, oerr := storage.OpenRoot(t.TempDir())
	if oerr != nil {
		t.Fatalf("OpenRoot: %v", oerr)
	}
	t.Cleanup(func() { _ = closed.Close() })
	if cerr := closed.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	if _, err := f.svc.walkUserFiles("main", closed, "alice"); err == nil {
		t.Fatal("根关闭时 walkUserFiles 应返回错误")
	}

	// walkVolumes：租户缺失（外部卷无本地根）跳过 ⇒ nil,nil。
	svcNilTenant := &Service{volumeTenant: func(string, string) *storage.Tenant { return nil }}
	if out, err := svcNilTenant.walkVolumes([]volume.Volume{{Name: "ext", Type: "webdav"}}, "alice"); err != nil || out != nil {
		t.Fatalf("外部卷无根应跳过: %v %v", out, err)
	}

	// writeEntry：源缺失（Open 失败，尚未写 header）⇒ 返回错误（非流损坏哨兵）。
	miss := volumeExportSource{relName: "missing.txt", root: f.root, rel: "user/missing.txt"}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if _, err := f.svc.writeEntry(t.Context(), tw, miss); err == nil {
		t.Fatal("缺失源文件应报错")
	}

	// ListSources 默认（无 volSet）分支走 ownerTenant 成功枚举。
	svcDefault := &Service{tenantFor: func(string) *storage.Tenant { return f.tnt }}
	f.writeUserFile(t, "a.txt", "alpha")
	srcs, serr := svcDefault.ListSources("alice", "")
	if serr != nil || len(srcs) != 1 || srcs[0].RelName() != "a.txt" {
		t.Fatalf("默认分支 ListSources 不符: %+v err=%v", srcs, serr)
	}
}
