// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package versioning

// handlers_helpers_test.go 覆盖版本管理 HTTP 面的**编排 helper 边界分支**
// （此前 25~66%）：恢复目标卷选择、逻辑尺寸换算、卷维度摘要写入、摘要回填失败、
// 版本文件删除的三态、恢复前备份失败、GC 遍历、无装配依赖的 503。
//
// 这些都是「错了会写坏数据/账本」的点：目标卷选错会把版本写回旧卷（AD-4 双份）、
// 摘要写错键会让 list/stat 查不到、删除失败却继续释放配额会让账本少算。

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/server/sourceview"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// plainLedger 只实现平面键 Get/Set/Delete。
type plainLedger struct{ m map[string]string }

func (l *plainLedger) Get(k string) (string, bool) { v, ok := l.m[k]; return v, ok }
func (l *plainLedger) Set(k, v string)             { l.m[k] = v }
func (l *plainLedger) Delete(k string)             { delete(l.m, k) }

// volumeLedger 额外实现 SetInVolume（卷维度键）。
type volumeLedger struct {
	plainLedger
	volumeSets []string
}

func (l *volumeLedger) SetInVolume(vol, rel, sum string) {
	l.volumeSets = append(l.volumeSets, vol+"|"+rel+"|"+sum)
}

// TestSetLedgerVolume 锁定摘要写入的键形态：卷维度能力存在且 vol 非空 ⇒ SetInVolume；
// 否则（无该能力 / vol 空）⇒ 平面键 Set。
func TestSetLedgerVolume(t *testing.T) {
	t.Parallel()
	plain := &plainLedger{m: map[string]string{}}
	setLedgerVolume(plain, "v1", "user/a.txt", "sum1")
	if plain.m["user/a.txt"] != "sum1" {
		t.Errorf("无卷维度能力应写平面键，got %v", plain.m)
	}
	if len(plain.m) != 1 {
		t.Errorf("不得多写键，got %v", plain.m)
	}

	vl := &volumeLedger{plainLedger: plainLedger{m: map[string]string{}}}
	setLedgerVolume(vl, "v1", "user/a.txt", "sum2")
	if len(vl.volumeSets) != 1 || vl.volumeSets[0] != "v1|user/a.txt|sum2" {
		t.Errorf("有卷维度能力应写 SetInVolume，got %v", vl.volumeSets)
	}
	if len(vl.m) != 0 {
		t.Errorf("有卷维度能力时不得再写平面键，got %v", vl.m)
	}

	// vol 为空（旧装配）⇒ 回落平面键。
	vl2 := &volumeLedger{plainLedger: plainLedger{m: map[string]string{}}}
	setLedgerVolume(vl2, "", "user/a.txt", "sum3")
	if len(vl2.volumeSets) != 0 || vl2.m["user/a.txt"] != "sum3" {
		t.Errorf("vol 空应回落平面键，got %v / %v", vl2.volumeSets, vl2.m)
	}
}

// TestVersionLogicalSize 锁定逻辑尺寸换算的三态：有租户根 ⇒ Query LogicalSize；
// loc 为 nil ⇒ 回落 Stat 尺寸；两者都无 ⇒ 0。
func TestVersionLogicalSize(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true)

	// ① loc 非 nil（未加密卷：LogicalSize == Size）。
	if err := f.root.MkdirAll("version/a.txt", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeRootFile(t, f.root, "version/a.txt/1", "12345")
	loc := &files.VersionLocation{VolumeName: "v", Tenant: f.tenant}
	if got := versionLogicalSize(loc, "version/a.txt/1", nil); got != 5 {
		t.Errorf("应取 LogicalSize=5，got %d", got)
	}
	// ② loc 指向不存在的版本文件（LogicalSize 报错）⇒ 回落 verInfo.Size。
	missing := &files.VersionLocation{VolumeName: "v", Tenant: f.tenant}
	if got := versionLogicalSize(missing, "version/nope/1", fakeFileInfo{size: 42}); got != 42 {
		t.Errorf("LogicalSize 失败应回落 Stat 尺寸 42，got %d", got)
	}
	// ③ loc nil + verInfo nil ⇒ 0（不 panic）。
	if got := versionLogicalSize(nil, "x", nil); got != 0 {
		t.Errorf("无来源应 0，got %d", got)
	}
	if got := versionLogicalSize(nil, "x", fakeFileInfo{size: 7}); got != 7 {
		t.Errorf("loc nil 应回落 Stat 尺寸 7，got %d", got)
	}
}

// writeRootFile 在 storage.Root 内写一个小文件（Root 无 WriteFile，走 OpenFile）。
func writeRootFile(t *testing.T, root *storage.Root, rel, content string) {
	t.Helper()
	f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		t.Fatalf("OpenFile %s: %v", rel, err)
	}
	if _, werr := f.WriteString(content); werr != nil {
		_ = f.Close()
		t.Fatalf("Write %s: %v", rel, werr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatalf("Close %s: %v", rel, cerr)
	}
}

// fakeFileInfo 是最小 os.FileInfo（只需 Size）。
type fakeFileInfo struct{ size int64 }

func (f fakeFileInfo) Name() string       { return "f" }
func (f fakeFileInfo) Size() int64        { return f.size }
func (f fakeFileInfo) Mode() os.FileMode  { return 0o644 }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return false }
func (f fakeFileInfo) Sys() any           { return nil }

// TestResolveRestoreDestination 锁定恢复目标卷选择：
// 有定位能力且命中 ⇒ 用**文件当前所在卷**（AD-4：不得写回旧卷造成双份）；
// 未注入定位能力 / 未命中 ⇒ 回落版本文件所在卷。
func TestResolveRestoreDestination(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true)
	verLoc := &files.VersionLocation{VolumeName: "old-vol", Tenant: f.tenant}

	// ① 未注入 locateFile ⇒ 回落 verLoc。
	s := &Service{}
	if tnt, vol := s.ResolveRestoreDestination(context.Background(), "alice", "user/a.txt", verLoc); tnt != f.tenant || vol != "old-vol" {
		t.Errorf("未注入定位能力应回落 verLoc，got %v / %q", tnt, vol)
	}
	// ② 命中（Tenant 非 nil）⇒ 用定位结果。
	s2 := &Service{locateFile: func(string, string) (volume.Resolution, bool) {
		return volume.Resolution{VolumeName: "cur-vol", Tenant: f.tenant}, true
	}}
	if tnt, vol := s2.ResolveRestoreDestination(context.Background(), "alice", "user/a.txt", verLoc); tnt != f.tenant || vol != "cur-vol" {
		t.Errorf("命中应取当前卷，got %v / %q", tnt, vol)
	}
	// ③ 命中但 Tenant 为 nil ⇒ 不得采用（保留 verLoc 的租户，防写空租户 panic）。
	s3 := &Service{locateFile: func(string, string) (volume.Resolution, bool) {
		return volume.Resolution{VolumeName: "cur-vol"}, true
	}}
	if _, vol := s3.ResolveRestoreDestination(context.Background(), "alice", "user/a.txt", verLoc); vol != "old-vol" {
		t.Errorf("Tenant 为 nil 的定位结果不得采用，got %q", vol)
	}
	// ④ 未命中 ⇒ 回落 verLoc。
	s4 := &Service{locateFile: func(string, string) (volume.Resolution, bool) { return volume.Resolution{}, false }}
	if _, vol := s4.ResolveRestoreDestination(context.Background(), "alice", "user/a.txt", verLoc); vol != "old-vol" {
		t.Errorf("未命中应回落 verLoc，got %q", vol)
	}
}

// TestUpdateRestoredChecksum_Branches 锁定摘要回填的三条分支：
// 未注入摘要能力 ⇒ 500；摘要计算失败 ⇒ 500 + ResultError；成功 ⇒ 写入台账并返回。
func TestUpdateRestoredChecksum_Branches(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true)
	r := req("/api/versions/restore?filename=a.txt&version_id=1", "alice")

	// ① 未注入 fileChecksum ⇒ 500（不得 panic）。
	s := &Service{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	if _, ok := s.UpdateRestoredChecksum(rec, r, f.root, "v", "user/a.txt", "a.txt", "1"); ok || rec.Code != http.StatusInternalServerError {
		t.Errorf("未注入摘要能力应 500，got ok=%v code=%d", ok, rec.Code)
	}

	// ② 摘要计算失败 ⇒ 500 + ok=false + 审计 ResultError。
	var audited []Record
	s2 := &Service{
		logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		fileChecksum: func(*storage.Root, string) (string, error) { return "", errors.New("hash boom") },
		recordAudit:  func(_ context.Context, evt Record) { audited = append(audited, evt) },
	}
	rec2 := httptest.NewRecorder()
	if _, ok := s2.UpdateRestoredChecksum(rec2, r, f.root, "v", "user/a.txt", "a.txt", "1"); ok || rec2.Code != http.StatusInternalServerError {
		t.Errorf("摘要失败应 500，got ok=%v code=%d", ok, rec2.Code)
	}
	if len(audited) != 1 || audited[0].Result != ResultError {
		t.Errorf("摘要失败应记 ResultError 审计，got %+v", audited)
	}

	// ③ 成功 + 卷维度台账 ⇒ 写卷键并返回摘要。
	vl := &volumeLedger{plainLedger: plainLedger{m: map[string]string{}}}
	s3 := &Service{
		logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		fileChecksum: func(*storage.Root, string) (string, error) { return "abc123", nil },
		checksumStoreFor: func(context.Context, string, string) (ChecksumStore, bool) {
			return vl, true
		},
	}
	rec3 := httptest.NewRecorder()
	sum, ok := s3.UpdateRestoredChecksum(rec3, r, f.root, "v", "user/a.txt", "a.txt", "1")
	if !ok || sum != "abc123" {
		t.Errorf("应成功返回摘要，got ok=%v sum=%q", ok, sum)
	}
	if len(vl.volumeSets) != 1 || vl.volumeSets[0] != "v|user/a.txt|abc123" {
		t.Errorf("摘要应写卷维度键，got %v", vl.volumeSets)
	}
}

// TestRemoveVersionFileForRequest_Branches 锁定版本文件删除三态：
// 成功 ⇒ true；已不存在 ⇒ 404 + ResultError（幂等语义按「版本不存在」）；其它失败 ⇒ 500。
func TestRemoveVersionFileForRequest_Branches(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true)
	r := req("/api/versions?filename=a.txt&version_id=1", "alice")
	verLoc := &files.VersionLocation{VolumeName: "v", Tenant: f.tenant}

	// ① 成功删除 ⇒ true。
	if err := f.root.MkdirAll("version/a.txt", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeRootFile(t, f.root, "version/a.txt/1", "v1")
	rec := httptest.NewRecorder()
	s := &Service{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if ok := s.RemoveVersionFileForRequest(rec, r, "a.txt", "1", verLoc, "version/a.txt/1"); !ok {
		t.Fatalf("删除成功应返回 true")
	}

	// ② 已不存在 ⇒ 404 + false。
	rec2 := httptest.NewRecorder()
	if ok := s.RemoveVersionFileForRequest(rec2, r, "a.txt", "1", verLoc, "version/a.txt/1"); ok || rec2.Code != http.StatusNotFound {
		t.Errorf("版本文件已不存在应 404，got ok=%v code=%d", ok, rec2.Code)
	}

	// ③ 其它失败（目标是含子项的非空目录 ⇒ Remove 报非 NotExist 错误）⇒ 500。
	if err := f.root.MkdirAll("version/dir/1", 0o755); err != nil {
		t.Fatalf("MkdirAll dir: %v", err)
	}
	writeRootFile(t, f.root, "version/dir/1/x", "x")
	rec3 := httptest.NewRecorder()
	if ok := s.RemoveVersionFileForRequest(rec3, r, "a.txt", "1", verLoc, "version/dir/1"); ok || rec3.Code != http.StatusInternalServerError {
		t.Errorf("非 NotExist 删除失败应 500，got ok=%v code=%d", ok, rec3.Code)
	}
}

// TestBackupBeforeRestore_SaveFailureIs500 锁定恢复前备份失败 ⇒ 500 + 审计，且**不继续**恢复。
func TestBackupBeforeRestore_SaveFailureIs500(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true)
	r := req("/api/versions/restore?filename=a.txt&version_id=1", "alice")
	var audited []Record
	s := &Service{
		fileService: f.svc.fileService,
		logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		recordAudit: func(_ context.Context, evt Record) { audited = append(audited, evt) },
	}
	rec := httptest.NewRecorder()
	// dstTnt == nil ⇒ SaveVersion 报「租户不可用」⇒ 备份失败。
	if ok := s.BackupBeforeRestore(rec, r, "a.txt", "1", "alice", nil); ok || rec.Code != http.StatusInternalServerError {
		t.Errorf("备份失败应 500，got ok=%v code=%d", ok, rec.Code)
	}
	if len(audited) != 1 || audited[0].Result != ResultError {
		t.Errorf("备份失败应记 ResultError 审计，got %+v", audited)
	}
}

// TestCollectVersionEntriesForList_NoFilesIs503 锁定未装配文件服务 ⇒ 503（不得 panic）。
func TestCollectVersionEntriesForList_NoFilesIs503(t *testing.T) {
	t.Parallel()
	s := &Service{}
	r := req("/api/versions?filename=a.txt", "alice")
	rec := httptest.NewRecorder()
	if _, ok := s.CollectVersionEntriesForList(rec, r, "alice", "a.txt"); ok || rec.Code != http.StatusServiceUnavailable {
		t.Errorf("未装配文件服务应 503，got ok=%v code=%d", ok, rec.Code)
	}
}

// TestResolveVersionRestoreTarget_NoTenantIs404 锁定恢复/删除共用的目标解析：租户不可用 ⇒ 404。
func TestResolveVersionRestoreTarget_NoTenantIs404(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Versioning.Enabled = true
	s := &Service{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		cfg:    func() *config.Config { return cfg },
	}
	r := req("/api/versions/restore?filename=a.txt&version_id=1", "alice")
	rec := httptest.NewRecorder()
	if _, _, _, ok := s.ResolveVersionRestoreTarget(rec, r); ok || rec.Code != http.StatusNotFound {
		t.Errorf("无租户应 404，got ok=%v code=%d", ok, rec.Code)
	}

	// 缺 version_id ⇒ 400。
	r2 := req("/api/versions/restore?filename=a.txt", "alice")
	rec2 := httptest.NewRecorder()
	if _, _, _, ok := s.ResolveVersionRestoreTarget(rec2, r2); ok || rec2.Code != http.StatusBadRequest {
		t.Errorf("缺 version_id 应 400，got ok=%v code=%d", ok, rec2.Code)
	}
}

// TestGCOnce_WalksOwners 锁定整仓 GC 的遍历分支：未启用/无保留期/无 globalRoot ⇒ 空操作；
// 启用且有 globalRoot ⇒ 走到 owner 扫描（含 ListOwners 回退）且不 panic。
func TestGCOnce_WalksOwners(t *testing.T) {
	t.Parallel()
	f := newFixture(t, true)
	cfg := config.Default()
	cfg.Versioning.Enabled = true
	cfg.Versioning.Retention = time.Hour
	s := &Service{
		fileService: f.svc.fileService,
		cfg:         func() *config.Config { return cfg },
		logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	// globalRoot nil ⇒ 直接返回（不 panic）。
	s.GCOnce()
	// globalRoot 非 nil ⇒ 走 owner 遍历（无版本目录是合法空循环）。
	s.globalRoot = f.root
	s.GCOnce()
	// 磁盘上建一个 owner 目录 ⇒ ListOwners 回退路径真的扫出它（NewTenant 本身不落盘）。
	if err := f.root.MkdirAll("alice", 0o755); err != nil {
		t.Fatalf("MkdirAll alice: %v", err)
	}
	if owners := storage.ListOwners(f.root); len(owners) == 0 || owners[0] != "alice" {
		t.Fatalf("ListOwners 应扫出 alice，got %v", owners)
	}
	s.GCOnce()
}

// TestService_AccessorsCoverBothBranches 一次性覆盖 accessor 的两侧：
// 零值/nil 接收者必须安全返回（nil/默认），注入后必须走回调。
func TestService_AccessorsCoverBothBranches(t *testing.T) {
	t.Parallel()
	var zero *Service
	if zero.tenant("alice") != nil || zero.files() != nil {
		t.Error("nil 接收者 tenant/files 应返回 nil")
	}
	if _, ok := zero.locateSource(context.Background(), "a", "r", ""); ok {
		t.Error("nil 接收者 locateSource 应 ok=false")
	}
	zero.emitVersionEvent(context.Background(), "k", "a", "r", 1) // 不 panic
	if zero.cfgOrDefault() == nil {
		t.Error("nil 接收者 cfgOrDefault 必须返回默认配置")
	}
	if zero.scopeFor("a", "b") != nil {
		t.Error("nil 接收者 scopeFor 应 nil")
	}
	if _, ok := zero.checksums(context.Background(), "a", "v"); ok {
		t.Error("nil 接收者 checksums 应 ok=false")
	}
	if !zero.allowsDefaultVolume("a") {
		t.Error("未注入默认卷判定时应允许（true）")
	}
	if zero.poolForTenant(nil) != nil {
		t.Error("nil 租户应 nil 池")
	}
	if zero.log() == nil {
		t.Error("nil 接收者 log 必须返回默认 logger")
	}

	// 注入回调后各 accessor 真走回调（覆盖另一侧分支）。
	f := newFixture(t, true)
	called := map[string]bool{}
	s := &Service{
		tenantFor: func(string) *storage.Tenant { called["tenant"] = true; return f.tenant },
		resolveOwnerSource: func(context.Context, string, string, string) (*sourceview.Source, bool) {
			called["locate"] = true
			return nil, false
		},
		versionEvent:  func(context.Context, string, string, string, int64) { called["event"] = true },
		quotaScopeFor: func(string, string) *quota.Scope { called["scope"] = true; return nil },
		checksumStoreFor: func(context.Context, string, string) (ChecksumStore, bool) {
			called["checksums"] = true
			return nil, false
		},
		defaultVolumeAllows: func(string) bool { called["default"] = true; return false },
		logger:              slog.New(slog.NewTextHandler(io.Discard, nil)),
		cfg:                 func() *config.Config { called["cfg"] = true; return nil }, // 返回 nil ⇒ 回落默认
	}
	if s.tenant("alice") == nil {
		t.Error("注入后 tenant 应返回夹具租户")
	}
	s.locateSource(context.Background(), "a", "r", "")
	s.emitVersionEvent(context.Background(), "k", "a", "r", 1)
	if s.scopeFor("a", "b") != nil {
		t.Error("回调返回 nil 应透传 nil")
	}
	s.checksums(context.Background(), "a", "v")
	if s.allowsDefaultVolume("a") {
		t.Error("回调返回 false 应生效（不允许默认卷）")
	}
	if s.cfgOrDefault() == nil {
		t.Error("cfg 回调返回 nil 时应回落默认配置")
	}
	for _, k := range []string{"tenant", "locate", "event", "scope", "checksums", "default", "cfg"} {
		if !called[k] {
			t.Errorf("回调 %q 未被调用", k)
		}
	}
}

// TestRestorePhysSize 锁定恢复记账口径：非加密卷恒等；加密卷按物理口径换算（版本字节已被加密）。
func TestRestorePhysSize(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if got := restorePhysSize(root, 100); got != 100 {
		t.Errorf("非加密卷应恒等 100，got %d", got)
	}
	if serr := root.SetEncryption(make([]byte, 32)); serr != nil {
		t.Fatalf("SetEncryption: %v", serr)
	}
	if got := restorePhysSize(root, 100); got <= 100 {
		t.Errorf("加密卷物理口径应大于明文 100（含每块开销），got %d", got)
	}
}
