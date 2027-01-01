// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package backupview

// backup_flow_gaps_test.go 补齐备份端点的**成功面**与**全部既有闸门的接线**（此前
// `HandleBackup` 30.3% / `SourceRoot` 35.3% / `TargetFS` 15.0% / `releasePool` 0.0% /
// `WithStagingQuota` 50.0%）：
//
//   - 成功面：源 user 桶 → 目标 user 桶 + manifest 落 `backup/` 功能桶、审计 success、默认源卷；
//   - 既有闸门接线：nil 服务 503、自备份 400、目标/源无权 403、源租户缺失 400、外部卷不可达 502、
//     引擎失败 500；
//   - `TargetFS` 的三条装配分支（无配额 / 本地卷三本账 + 物理折算 / 外部卷仅 scope 不做物理折算）；
//   - `QuotaFS` 持久账本拒绝时**同时回退已预留的 scope 与 pool**（泄漏即误拒整卷写入）；
//   - `WithStagingQuota` 必须转发到内层（否则 `ApplyStagingQuota` 静默不包 gate）。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/authn"
	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/storage/capacity"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// bvTwoVol 是「源卷 main + 目标卷 bak」双本地卷夹具（各自独立租户根，避免命中自备份守卫）。
type bvTwoVol struct {
	svc     *Service
	set     *registry.Set
	srcRoot string
	dstRoot string
	srcTnt  *storage.Tenant
	dstTnt  *storage.Tenant
}

func bvNewTwoVol(t *testing.T, recAudit func(context.Context, Record)) *bvTwoVol {
	t.Helper()
	srcRoot := t.TempDir()
	dstRoot := t.TempDir()
	set := registry.NewSet([]volume.Volume{
		{Name: "main", Type: volume.TypeLocal},
		{Name: "bak", Type: volume.TypeLocal},
	}, nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })
	srcTnt := bvTenant(t, srcRoot, "alice")
	dstTnt := bvTenant(t, dstRoot, "alice")
	svc := &Service{}
	svc.SetDeps(set,
		func(name, owner string) *storage.Tenant {
			switch name {
			case "main":
				return srcTnt
			case "bak":
				return dstTnt
			}
			return nil
		},
		func(owner, name string) bool {
			return name == "main" || name == "bak" || name == "ext" || name == "nt"
		},
		nil, nil, nil, nil, 0, nil, recAudit)
	return &bvTwoVol{svc: svc, set: set, srcRoot: srcRoot, dstRoot: dstRoot, srcTnt: srcTnt, dstTnt: dstTnt}
}

// postBackup 发一次 POST /api/backup（actor 为空 = 未认证）。
func postBackup(s *Service, body, actor string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/backup", strings.NewReader(body))
	if actor != "" {
		req = req.WithContext(authn.WithActor(req.Context(), actor))
	}
	rec := httptest.NewRecorder()
	s.HandleBackup(rec, req)
	return rec
}

// TestHandleBackup_EndToEndSuccess：源 user 桶 → 目标 user 桶 + manifest 落独立功能桶 + success 审计；
// 第二次请求走默认源卷并命中 manifest（skipped=1）。
func TestHandleBackup_EndToEndSuccess(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var audits []Record
	f := bvNewTwoVol(t, func(_ context.Context, evt Record) {
		mu.Lock()
		audits = append(audits, evt)
		mu.Unlock()
	})
	// 源文件：alice 的 user 桶下 docs/hello.txt。
	srcFile := filepath.Join(f.srcRoot, "alice", "user", "docs", "hello.txt")
	if err := os.MkdirAll(filepath.Dir(srcFile), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(srcFile, []byte("hello"), 0o644); err != nil {
		t.Fatalf("write src: %v", err)
	}

	rec := postBackup(f.svc, `{"source":"main","target":"bak"}`, "alice")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var rep APIReport
	if err := json.Unmarshal(rec.Body.Bytes(), &rep); err != nil {
		t.Fatalf("解析报告: %v (%s)", err, rec.Body.String())
	}
	if rep.Files != 1 || rep.Bytes != 5 || rep.Failed != 0 || rep.Skipped != 0 || rep.Truncated {
		t.Fatalf("报告不符: %+v", rep)
	}
	// 目标文件落 user 桶且内容一致。
	got, err := os.ReadFile(filepath.Join(f.dstRoot, "alice", "user", "docs", "hello.txt"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("目标文件不符: %q err=%v", got, err)
	}
	// manifest 落独立功能桶（用户 API 不可寻址的命名空间）。
	if _, err := os.Stat(filepath.Join(f.dstRoot, "alice", ManifestBucket, ManifestKey)); err != nil {
		t.Fatalf("manifest 应落 %s/ 功能桶: %v", ManifestBucket, err)
	}
	// 审计：action=backup / object=目标卷 / success / detail 汇总计数。
	mu.Lock()
	if len(audits) != 1 {
		mu.Unlock()
		t.Fatalf("应恰好一条审计，got %d", len(audits))
	}
	ev := audits[0]
	mu.Unlock()
	if ev.Action != "backup" || ev.ObjectType != "volume" || ev.Object != "bak" || ev.Result != AuditResultSuccess {
		t.Fatalf("审计字段不符: %+v", ev)
	}
	wantDetail := "target=bak files=1 bytes=5 skipped=0 failed=0 truncated=false"
	if ev.Detail != wantDetail {
		t.Fatalf("审计 detail=%q want %q", ev.Detail, wantDetail)
	}

	// 省略 source ⇒ 默认卷（main）；同一份源已在 manifest 中 ⇒ skipped=1、files=0。
	rec2 := postBackup(f.svc, `{"target":"bak"}`, "alice")
	if rec2.Code != http.StatusOK {
		t.Fatalf("默认源卷 status=%d body=%s", rec2.Code, rec2.Body.String())
	}
	var rep2 APIReport
	if err := json.Unmarshal(rec2.Body.Bytes(), &rep2); err != nil {
		t.Fatalf("解析报告: %v", err)
	}
	if rep2.Files != 0 || rep2.Skipped != 1 || rep2.Failed != 0 {
		t.Fatalf("第二次应命中 manifest（skipped=1）: %+v", rep2)
	}
}

// TestHandleBackup_ErrorPaths：nil 服务 503；自备份 400；源/目标无权 403；源租户缺失 400；
// 外部目标不可达 502；引擎失败 500。
func TestHandleBackup_ErrorPaths(t *testing.T) {
	t.Parallel()

	// nil 服务 ⇒ 503（显式「未装配」而非 403 权限语义）。
	{
		var nilSvc *Service
		rec := postBackup(nilSvc, `{"target":"bak"}`, "alice")
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil 服务应 503，got %d（%s）", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "备份功能未装配") {
			t.Fatalf("503 消息不符: %s", rec.Body.String())
		}
	}

	f := bvNewTwoVol(t, nil)
	cases := []struct {
		name        string
		body        string
		want        int
		wantContain string
	}{
		{"self_target_same_volume", `{"source":"main","target":"main"}`, http.StatusBadRequest, "备份源与目标为同一卷"},
		{"target_not_allowed", `{"source":"main","target":"ghost"}`, http.StatusForbidden, msgVolumeNotAllowed},
		{"source_not_allowed", `{"source":"ghost","target":"bak"}`, http.StatusForbidden, msgVolumeNotAllowed},
		{"missing_source_tenant", `{"source":"nt","target":"bak"}`, http.StatusBadRequest, "源卷根不可用"},
	}
	for _, c := range cases {
		rec := postBackup(f.svc, c.body, "alice")
		if rec.Code != c.want {
			t.Fatalf("%s: code=%d want %d（%s）", c.name, rec.Code, c.want, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), c.wantContain) {
			t.Fatalf("%s: body 应含 %q，got %s", c.name, c.wantContain, rec.Body.String())
		}
	}

	// 外部目标不可达 ⇒ 502（ErrTargetUnreachable 经 SendFSError 映射；不得误报 400 请求错误）。
	ext := bvNoFSBackend{pingErr: errors.New("dial tcp: i/o timeout")}
	if err := f.set.AddExternalVolume(volume.Volume{Name: "ext", Type: "fake-ext"}, ext); err != nil {
		t.Fatalf("登记外部卷: %v", err)
	}
	{
		rec := postBackup(f.svc, `{"source":"main","target":"ext"}`, "alice")
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("不可达外部目标应 502，got %d（%s）", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "探测失败") {
			t.Fatalf("502 消息应含真实原因: %s", rec.Body.String())
		}
	}

	// 引擎执行失败 ⇒ 500（不泄露内部细节、不返回空 200）。
	g := bvNewTwoVol(t, nil)
	if err := os.MkdirAll(filepath.Join(g.srcRoot, "alice", "user"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(g.srcRoot, "alice", "user", "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write src: %v", err)
	}
	// 关闭源租户根：源枚举必然失败 ⇒ 引擎返回错误 ⇒ 500（单文件写/ manifest 失败只计入
	// Report.Failed 仍回 200；只有源枚举失败等才整轮失败、不产出报告）。
	if err := g.srcTnt.Close(); err != nil {
		t.Fatalf("关闭源租户: %v", err)
	}
	{
		rec := postBackup(g.svc, `{"source":"main","target":"bak"}`, "alice")
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("引擎失败应 500，got %d（%s）", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "备份执行失败") {
			t.Fatalf("500 消息不符: %s", rec.Body.String())
		}
	}
}

// TestTargetFS_WrapsQuotaAndPhys：TargetFS 三条装配分支——无配额（裸 FS）/ 本地卷（三本账 + 物理折算）/
// 外部卷（仅 scope，物理折算恒等）。
func TestTargetFS_WrapsQuotaAndPhys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))

	// ① 无任何配额依赖 ⇒ 不包 QuotaFS（裸目标 FS）。
	plain, _, _ := bvSvc(t)
	tgt, err := plain.TargetFS(ctx, "alice", "main")
	if err != nil {
		t.Fatalf("TargetFS: %v", err)
	}
	if _, ok := tgt.data.(*QuotaFS); ok {
		t.Fatal("无配额依赖时不应包 QuotaFS")
	}
	if tgt.manifest == nil {
		t.Fatal("manifest 面必须非 nil")
	}

	// ② 本地卷 + scope + storageMgr ⇒ 包 QuotaFS 且注入物理折算。
	tenantPool := quota.NewPool(1000)
	scope := tenantPool.Scope("/tenant/alice/user", 1000)
	sm := capacity.NewStorageManager(t.TempDir(), 1000, nil, discard)
	t.Cleanup(sm.Stop)
	root := t.TempDir()
	set := registry.NewSet([]volume.Volume{{Name: "main", Type: volume.TypeLocal}}, nil, nil, nil, "main")
	t.Cleanup(func() { _ = set.Close() })
	tnt := bvTenant(t, root, "alice")
	svc := &Service{}
	svc.SetDeps(set,
		func(string, string) *storage.Tenant { return tnt },
		func(string, string) bool { return true },
		func(string, string) *quota.Scope { return scope },
		nil, sm, nil, 0, discard, nil)
	tgt, err = svc.TargetFS(ctx, "alice", "main")
	if err != nil {
		t.Fatalf("TargetFS: %v", err)
	}
	q, ok := tgt.data.(*QuotaFS)
	if !ok {
		t.Fatal("本地卷 + scope/mgr 必须包 QuotaFS")
	}
	if q.scope != scope || q.sm != sm {
		t.Fatalf("三本账注入不符: scope=%v sm=%v", q.scope, q.sm)
	}
	// 明文本地卷：物理折算为恒等（nil）。
	if q.physSize(10) != 10 {
		t.Fatalf("明文本地卷记账口径应为恒等，got %d", q.physSize(10))
	}

	// ②b 加密本地卷 ⇒ 必须注入物理折算（否则备份按逻辑记账、上传按物理记账 ⇒ 可超配额）。
	encRoot := t.TempDir()
	encSet := registry.NewSet([]volume.Volume{{Name: "main", Type: volume.TypeLocal}}, nil, nil, nil, "main")
	t.Cleanup(func() { _ = encSet.Close() })
	encTnt := bvTenant(t, encRoot, "alice")
	if e := encTnt.Root().SetEncryption(bytes.Repeat([]byte{7}, 32)); e != nil {
		t.Fatalf("SetEncryption: %v", e)
	}
	encSvc := &Service{}
	encSvc.SetDeps(encSet,
		func(string, string) *storage.Tenant { return encTnt },
		func(string, string) bool { return true },
		func(string, string) *quota.Scope { return scope },
		nil, sm, nil, 0, discard, nil)
	encTgt, err := encSvc.TargetFS(ctx, "alice", "main")
	if err != nil {
		t.Fatalf("TargetFS encrypted: %v", err)
	}
	encQ, ok := encTgt.data.(*QuotaFS)
	if !ok {
		t.Fatal("加密本地卷目标必须包 QuotaFS")
	}
	if encQ.phys == nil {
		t.Fatal("加密本地卷目标必须注入物理折算（与上传路径同源）")
	}
	if got, want := encQ.physSize(1024), storage.EncryptedPhysicalSize(1024); got != want {
		t.Fatalf("物理折算=%d want %d", got, want)
	}

	// ③ 外部卷目标 ⇒ 卷池置 nil（避免与 CapacityFS 双预留）、物理折算 nil（远端 Stat 即真值）。
	if e := set.AddExternalVolume(volume.Volume{Name: "ext", Type: "fake-ext"},
		bvNoFSBackend{pingErr: syncpkg.ErrUnsupported, fs: syncpkg.NewLocalFS(t.TempDir(), discard)}); e != nil {
		t.Fatalf("登记外部卷: %v", e)
	}
	tgt, err = svc.TargetFS(ctx, "alice", "ext")
	if err != nil {
		t.Fatalf("TargetFS external: %v", err)
	}
	q, ok = tgt.data.(*QuotaFS)
	if !ok {
		t.Fatal("外部卷 + scope 也必须包 QuotaFS（owner user 桶账）")
	}
	if q.phys != nil {
		t.Fatal("外部卷目标不得注入本地物理折算")
	}
}

// TestQuotaFS_ReserveReleasesPoolWhenSMRejected：持久账本拒绝时**必须同时回退已预留的 scope 与 pool**；
// 否则每次失败请求泄漏一卷池额度，最终整卷写入被 507 误拒。
func TestQuotaFS_ReserveReleasesPoolWhenSMRejected(t *testing.T) {
	t.Parallel()
	discard := slog.New(slog.NewTextHandler(io.Discard, nil))
	sm := capacity.NewStorageManager(t.TempDir(), 100, nil, discard)
	t.Cleanup(sm.Stop)
	// 先把持久账本打满（100/100）⇒ 新预留必定等待超时（waitTimeout=20ms）。
	if err := sm.TryReserve(100, capacity.CategoryChunked); err != nil {
		t.Fatalf("预占持久账本: %v", err)
	}
	tenantPool := quota.NewPool(1000)
	pool := quota.NewPool(1000)
	scope := tenantPool.Scope("/tenant/alice/user", 1000)
	inner := newMemFS()
	q := NewQuotaFS(inner, scope, pool, sm, capacity.CategoryChunked, discard, 20*time.Millisecond, nil)

	err := q.WriteFile(context.Background(), syncpkg.LogicalKey{}, "a.bin", bytes.NewReader([]byte("1234567890")), 10, 0)
	if err == nil {
		t.Fatal("持久账本已满时写入必须被拒（fail-closed）")
	}
	if !strings.Contains(err.Error(), "备份目标配额不足") {
		t.Fatalf("错误应指出配额不足: %v", err)
	}
	// 预留态在 Reserved()（Usage() 只算已提交）——必须两条都归零。
	if got := scope.Reserved(); got != 0 {
		t.Fatalf("持久账本拒绝后 scope 预留必须回退，got %d（泄漏）", got)
	}
	if got := pool.Reserved(); got != 0 {
		t.Fatalf("持久账本拒绝后 pool 预留必须回退，got %d（泄漏）", got)
	}
	if scope.Usage() != 0 || pool.Usage() != 0 {
		t.Fatalf("预留失败不得提交占用: scope=%d pool=%d", scope.Usage(), pool.Usage())
	}
	if inner.has("a.bin") {
		t.Fatal("被拒的写入不得落到 inner")
	}
}

// stagingRecorderFS 记录 WithStagingQuota 是否被转发到内层。
type stagingRecorderFS struct {
	*memFS
	got syncpkg.StagingQuotaTracker
}

func (s *stagingRecorderFS) WithStagingQuota(q syncpkg.StagingQuotaTracker) { s.got = q }

// fakeStagingTracker 仅用于身份比较（不会被调用）。
type fakeStagingTracker struct{}

func (fakeStagingTracker) ReserveUsage(context.Context, int64) error { return nil }
func (fakeStagingTracker) ReleaseUsage(int64)                        {}

// TestQuotaFS_ForwardsStagingQuota：WithStagingQuota 必须转发到内层能力（否则 ApplyStagingQuota
// 静默不包 gate，本地 staging 写面绕过配额）。
func TestQuotaFS_ForwardsStagingQuota(t *testing.T) {
	t.Parallel()
	inner := &stagingRecorderFS{memFS: newMemFS()}
	q := &QuotaFS{inner: inner}
	tr := fakeStagingTracker{}
	q.WithStagingQuota(tr)
	if got, ok := inner.got.(fakeStagingTracker); !ok || got != tr {
		t.Fatalf("WithStagingQuota 必须转发到内层，got %#v", inner.got)
	}
	// 内层不支持能力 ⇒ 静默空操作（不得 panic）。
	q2 := &QuotaFS{inner: newMemFS()}
	q2.WithStagingQuota(tr)
}
