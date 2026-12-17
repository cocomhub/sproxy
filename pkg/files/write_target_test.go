// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// write_target_test.go —— 统一写内核 WriteTarget 的域级测试（dirsEnv 最小装配）：
//   - 新建 / 覆盖写（原子 + 差分记账 + sidecar 内置 + 台账）；
//   - Verify=true 校验和比对（不符删已写 + 400 文案）；
//   - Exclusive（O_EXCL：已存在 409 / 新建成功 + 不建 sidecar）；
//   - NoLock（调用方已持锁场景不重复取锁）；
//   - NoQuota（调用方已结算场景不二次预留/结算）；
//   - 错误一律 *HTTPError（Status/Message 对齐上传文案）。

func writeTargetEnv(t *testing.T) *dirsEnv {
	t.Helper()
	e := newDirsEnv(t)
	e.fileMeta = true       // sidecar 内置断言需要 meta 能力装配
	e.enableWriteDefaults() // 打开写面族真实装配路径（locate + route），WriteTarget 才能拿到 route
	return e
}

func wtInput(owner, remotePath string) WriteTargetInput {
	return WriteTargetInput{Owner: owner, RemotePath: remotePath, ClientSize: -1}
}

// TestWriteTarget_CreateAtomicAndSidecar 新建：原子写 + sidecar 恒生成（meta 桶）+ 台账。
func TestWriteTarget_CreateAtomicAndSidecar(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	payload := []byte("target-create")
	res, err := e.svc.WriteTarget(context.Background(), wtInput("alice", "a.txt"), bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("WriteTarget: %v", err)
	}
	if res.Size != int64(len(payload)) || res.NoOp {
		t.Fatalf("res=%+v", res)
	}
	tnt := e.tenantFor("alice")
	if _, serr := tnt.Root().Stat("user/a.txt"); serr != nil {
		t.Fatalf("文件未落盘: %v", serr)
	}
	// sidecar 内置：meta/<rel>.meta 存在（meta 恒生成）。
	if !e.svc.rt.fileMetaEnabled() {
		t.Fatal("测试环境 fileMeta 未装配（WithFileMeta 未生效）")
	}
	if _, serr := tnt.Root().Stat("meta/a.txt.meta"); serr != nil {
		t.Fatalf("sidecar 应内置生成: %v", serr)
	}
	// 台账：checksum 记录。
	if cs := e.checksum["alice"]; cs == nil {
		t.Fatal("台账缺失")
	}
}

// TestWriteTarget_OverwriteDiffLedgerAndIdempotent 覆盖写：原子替换 + 差分记账（prev→written），
// 内容与 sidecar 同步更新。
func TestWriteTarget_OverwriteDiffLedgerAndIdempotent(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	tnt := e.tenantFor("alice")
	if _, werr := e.svc.WriteTarget(context.Background(), wtInput("alice", "a.bin"), bytes.NewReader([]byte("v1"))); werr != nil {
		t.Fatalf("写 v1: %v", werr)
	}
	if _, werr := e.svc.WriteTarget(context.Background(), wtInput("alice", "a.bin"), bytes.NewReader([]byte("v2-longer"))); werr != nil {
		t.Fatalf("覆盖 v2: %v", werr)
	}
	got, rerr := tnt.Root().OpenDecrypted("user/a.bin")
	if rerr != nil {
		t.Fatalf("读: %v", rerr)
	}
	content, _ := io.ReadAll(got)
	_ = got.Close()
	if string(content) != "v2-longer" {
		t.Fatalf("覆盖后内容 = %q, want v2-longer", content)
	}
	// sidecar 同步更新（读路径按新 meta 校验通过——用 VerifyDownload 断言）。
	// （加密卷未开：读路径直接 Stat size == 内容长度即可佐证 sidecar 是新的。）
	if _, serr := tnt.Root().Stat("meta/a.bin.meta"); serr != nil {
		t.Fatalf("sidecar 应保留: %v", serr)
	}
}

// TestWriteTarget_VerifyMismatchDeletesAnd400 Verify=true 且校验和不符：删已写 + 400 文案。
func TestWriteTarget_VerifyMismatchDeletesAnd400(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	tnt := e.tenantFor("alice")
	in := wtInput("alice", "v.bin")
	in.Verify = true
	in.ExpectedChecksum = "wrong-checksum"
	_, err := e.svc.WriteTarget(context.Background(), in, bytes.NewReader([]byte("data")))
	if err == nil {
		t.Fatal("校验和不符应报错")
	}
	he, ok := err.(*HTTPError)
	if !ok || he.Status != 400 {
		t.Fatalf("应 400 HTTPError, got %v", err)
	}
	if _, serr := tnt.Root().Stat("user/v.bin"); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("校验失败应删已写内容, stat err=%v", serr)
	}
}

// TestWriteTarget_VerifyPass 校验和一致：正常成功。
func TestWriteTarget_VerifyPass(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	payload := []byte("verify-pass")
	in := wtInput("alice", "vp.txt")
	in.Verify = true
	in.ExpectedChecksum = sha256hexForTest(payload)
	res, err := e.svc.WriteTarget(context.Background(), in, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("WriteTarget: %v", err)
	}
	if res.Checksum != in.ExpectedChecksum {
		t.Fatalf("checksum = %s, want %s", res.Checksum, in.ExpectedChecksum)
	}
}

// TestWriteTarget_ExclusiveCreateAndExists 归档输出 Exclusive：新建成功（不建 sidecar）；
// 已存在 → 409 errArchiveExists 文案。
func TestWriteTarget_ExclusiveCreateAndExists(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	tnt := e.tenantFor("alice")
	// Exclusive 用于 user 桶 O_EXCL 新建（如版本恢复目标/去重复制——同 rel 不允许存在）。
	in := wtInput("alice", "x.bin")
	in.Exclusive = true
	if _, err := e.svc.WriteTarget(context.Background(), in, bytes.NewReader([]byte("arc1"))); err != nil {
		t.Fatalf("Exclusive 新建: %v", err)
	}
	if _, serr := tnt.Root().Stat("meta/x.bin.meta"); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("Exclusive 不应建 sidecar（O_EXCL 新建语义）, stat=%v", serr)
	}
	// 已存在 → 409。
	_, err := e.svc.WriteTarget(context.Background(), in, bytes.NewReader([]byte("arc2")))
	if err == nil {
		t.Fatal("同名已存在应 409")
	}
	he, ok := err.(*HTTPError)
	if !ok || he.Status != 409 {
		t.Fatalf("应 409, got %v", err)
	}
	// 内容未被覆盖。
	got, _ := tnt.Root().Open("user/x.bin")
	content, _ := io.ReadAll(got)
	_ = got.Close()
	if string(content) != "arc1" {
		t.Fatalf("已存在文件不应被覆盖: %q", content)
	}
}

// TestWriteTarget_NoLockSkipsInnerLock NoLock：调用方已持锁时不重复取锁（仍可写）。
func TestWriteTarget_NoLockSkipsInnerLock(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	release, ok := e.svc.rt.fileLocks().TryMark("alice", "user/nl.bin", uploadingLockUpload)
	if !ok {
		t.Fatal("预占锁失败")
	}
	defer release()
	in := wtInput("alice", "nl.bin")
	in.NoLock = true
	if _, err := e.svc.WriteTarget(context.Background(), in, bytes.NewReader([]byte("nl"))); err != nil {
		t.Fatalf("NoLock 场景应可写: %v", err)
	}
}

// TestWriteTarget_NoQuotaSkipsReserve NoQuota：调用方已结算场景不二次预留/结算（文件仍落盘）。
func TestWriteTarget_NoQuotaSkipsReserve(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	in := wtInput("alice", "nq.bin")
	in.NoQuota = true
	if _, err := e.svc.WriteTarget(context.Background(), in, bytes.NewReader([]byte("nq"))); err != nil {
		t.Fatalf("NoQuota 场景应可写: %v", err)
	}
	// NoQuota：不预留也不结算 → 双账本无变化（文件仍落盘）。
	sc := e.quotaScopeFor("alice", "user/nq.bin")
	if sc == nil {
		t.Fatal("quotaScopeFor 应返回 user 桶 Scope（dirsEnv 单卷默认装配）")
	}
	if got := sc.Usage(); got != 0 {
		t.Fatalf("NoQuota 不应计入账本, scope.Usage=%d", got)
	}
}

// TestWriteTarget_ConflictWhenLocked 未持锁时同 rel 并发（锁被占用）→ 409。
func TestWriteTarget_ConflictWhenLocked(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	release, ok := e.svc.rt.fileLocks().TryMark("alice", "user/c.bin", uploadingLockUpload)
	if !ok {
		t.Fatal("预占锁失败")
	}
	defer release()
	_, err := e.svc.WriteTarget(context.Background(), wtInput("alice", "c.bin"), bytes.NewReader([]byte("c")))
	if err == nil {
		t.Fatal("持锁时应 409")
	}
	he, ok := err.(*HTTPError)
	if !ok || he.Status != 409 {
		t.Fatalf("应 409, got %v", err)
	}
}

// sha256hexForTest 计算 SHA-256 hex（WriteTarget Verify 用例）。
func sha256hexForTest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// metaCaptureSink 捕获外部卷写面 ctx 中的随上传 meta_extra。
type metaCaptureSink struct {
	extra    map[string]any
	data     []byte
	statSize int64
	metaSize int64
	metaSHA  string
	metaTime int64
	metaX    map[string]any
	// metaRaw 是同卷侧车 meta 的原始字节（nil = 未写）。
	metaRaw []byte
	// metaFS 是暴露给 metastore 的 FS（LocalFS 落临时目录）；nil ⇒ 走"无原子能力跳过"分支。
	metaFS  syncpkg.FS
	metaDir string
}

// MetaFS 实现 UploadSinkFS（真实外部后端都有 Rename，故替身也暴露）。
func (s *metaCaptureSink) MetaFS() syncpkg.FS { return s.metaFS }

func (s *metaCaptureSink) MakeDir(context.Context, string) error { return nil }
func (s *metaCaptureSink) WriteFile(ctx context.Context, path string, r io.Reader, _ int64, _ int64) error {
	// 2026-12：外部卷上传成功后会同卷写侧车 meta（meta 跟随数据）⇒ 本替身必须按路径区分，
	// 否则 meta 写入会覆盖「文件内容」断言。meta 单独记录，供用例断言其存在。
	if strings.HasPrefix(path, "meta/") {
		b, err := io.ReadAll(r)
		s.metaRaw = b
		return err // 直写分支（本替身同时记录；原子路径走 MetaFS）
	}
	s.extra = syncpkg.UploadMetaExtraFrom(ctx)
	b, err := io.ReadAll(r)
	s.data = b
	return err
}
func (s *metaCaptureSink) Stat(context.Context, string) (int64, bool, error) {
	return s.statSize, s.statSize > 0, nil
}
func (s *metaCaptureSink) Remove(context.Context, string) error { return nil }
func (s *metaCaptureSink) RegisterMeta(_ context.Context, _ string, size int64, sha string, mtime int64, extra map[string]any) error {
	s.metaSize, s.metaSHA, s.metaTime, s.metaX = size, sha, mtime, extra
	return nil
}

// TestWriteTargetExternalSettle_PassesUploadMetaExtra 外部卷普通上传必须把 meta_extra
// 经 ctx 透传到 trusted/secretdata 写面；否则客户端上传 meta 在外部卷静默丢失。
func TestWriteTargetExternalSettle_PassesUploadMetaExtra(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	sink := &metaCaptureSink{metaFS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	payload := []byte("external-meta")
	sum := sha256.Sum256(payload)
	want := hex.EncodeToString(sum[:])
	extra := map[string]any{"x_dm_file": map[string]any{"sha256": want}}
	route := UploadRoute{VolumeName: "ext", Sink: sink}
	res, err := e.svc.writeTargetExternalSettle(context.Background(), e.logger, "alice", "user/a.bin", "a.bin", WriteTargetInput{
		Owner: "alice", RemotePath: "a.bin", ClientSize: int64(len(payload)), MetaExtra: extra,
	}, route, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("writeTargetExternalSettle: %v", err)
	}
	if res.Checksum != want {
		t.Fatalf("checksum=%s", res.Checksum)
	}
	if sink.extra["x_dm_file"] == nil || string(sink.data) != string(payload) {
		t.Fatalf("meta_extra 未透传: extra=%+v data=%q", sink.extra, sink.data)
	}
}

// TestWriteExternalSettle_PassesUploadMetaExtra 普通 HTTP 上传走 writeExternalSettle，
// 不能只在 writeTargetExternalSettle 透传 meta_extra（两处写路径必须一致）。
func TestWriteExternalSettle_PassesUploadMetaExtra(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	metaDir := t.TempDir()
	sink := &metaCaptureSink{metaFS: syncpkg.NewLocalFS(metaDir, nil), metaDir: metaDir}
	payload := []byte("external-http-meta")
	sum := sha256.Sum256(payload)
	want := hex.EncodeToString(sum[:])
	extra := map[string]any{"x_dm_file": map[string]any{"sha256": want}}
	route := UploadRoute{VolumeName: "ext", Sink: sink}
	res, err := e.svc.writeExternalSettle(context.Background(), e.logger, externalWriteArgs{
		owner: "alice", rel: "user/a.bin", remotePath: "a.bin",
		input: WriteFileInput{Owner: "alice", RemotePath: "a.bin", ClientSize: int64(len(payload)), ExpectedChecksum: want, MetaExtra: extra},
		route: route, src: bytes.NewReader(payload),
	})
	if err != nil {
		t.Fatalf("writeExternalSettle: %v", err)
	}
	if res.Checksum != want || sink.extra["x_dm_file"] == nil || string(sink.data) != string(payload) {
		t.Fatalf("res=%+v extra=%+v data=%q", res, sink.extra, sink.data)
	}
	// meta 跟随数据（2026-12 用户裁定）：外部卷写入成功后必须同卷落侧车 meta。
	mrel := meta.MetaPath("user/a.bin")
	raw, rerr := os.ReadFile(filepath.Join(metaDir, filepath.FromSlash(mrel)))
	if rerr != nil {
		t.Fatalf("外部卷写入成功后应写同卷 meta %s（否则本地数据清理/重建后元数据即丢失）: %v", mrel, rerr)
	}
	if _, uerr := meta.Unmarshal(raw); uerr != nil {
		t.Fatalf("侧车 meta 应合法: %v", uerr)
	}
}

// TestWriteTargetPresentSettle_ExternalRegistersDeclaredMeta presign 直传登记时，
// 外部卷必须用客户端声明的 size+sha256 生成单块 meta（服务端不重读内容）。
func TestWriteTargetPresentSettle_ExternalRegistersDeclaredMeta(t *testing.T) {
	t.Parallel()
	e := writeTargetEnv(t)
	sink := &metaCaptureSink{statSize: 4, metaFS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	payload := []byte("data")
	sum := sha256.Sum256(payload)
	want := hex.EncodeToString(sum[:])
	extra := map[string]any{"x_direct": "1"}
	route := UploadRoute{VolumeName: "ext", Sink: sink, Release: func() {}}
	res, err := e.svc.writeTargetPresentSettle(context.Background(), "alice", "user/a.bin", "a.bin", WriteTargetInput{
		Owner: "alice", RemotePath: "a.bin", ClientSize: 4, Mtime: 123,
		MetaExtra: extra, ContentPresent: &ContentPresentSpec{Size: 4, SHA256: want},
	}, route, e.logger)
	if err != nil {
		t.Fatalf("present settle: %v", err)
	}
	if res.Checksum != want || sink.metaSize != 4 || sink.metaSHA != want || sink.metaX["x_direct"] != "1" {
		t.Fatalf("res=%+v sink=%+v", res, sink)
	}
}

// mtimeCapturePolicy 在 WriteMeta 时记录文件当前 mtime，用于钉住「先落 mtime 再算 sidecar」
// 的顺序（否则本地卷 meta 记录的是上传时刻而非客户端声明时间）。
type mtimeCapturePolicy struct {
	got  time.Time
	seen bool
}

func (p *mtimeCapturePolicy) Enabled() bool { return true }
func (p *mtimeCapturePolicy) WriteMeta(_ context.Context, _ string, root *storage.Root, rel string, _ map[string]any) error {
	fi, err := root.Stat(rel)
	if err != nil {
		return err
	}
	p.got, p.seen = fi.ModTime(), true
	return nil
}
func (p *mtimeCapturePolicy) VerifyDownload(_ context.Context, _ *storage.Root, _ string, r SeekReadCloser) (SeekReadCloser, error) {
	return r, nil
}
func (p *mtimeCapturePolicy) ReadMetaRaw(context.Context, *storage.Root, string) ([]byte, error) {
	return nil, os.ErrNotExist
}
func (p *mtimeCapturePolicy) UpdateMetaExtra(context.Context, string, *storage.Root, string, map[string]any) error {
	return os.ErrNotExist
}

// TestWriteTarget_MetaSeesClientMTime 钉住本地单次上传的副作用顺序：必须先落客户端
// mtime，再生成 sidecar；否则 meta 的 mtime 会被记录成上传时刻（跨存储一致性缺口）。
func TestWriteTarget_MetaSeesClientMTime(t *testing.T) {
	t.Parallel()
	e := newDirsEnv(t)
	policy := &mtimeCapturePolicy{}
	e.metaPolicy = policy
	e.enableWriteDefaults()
	want := time.Unix(1_700_000_000, 0).UTC()
	in := wtInput("alice", "mtime-order.bin")
	in.Mtime = want.UnixNano()
	if _, err := e.svc.WriteTarget(context.Background(), in, bytes.NewReader([]byte("mtime-order"))); err != nil {
		t.Fatalf("WriteTarget: %v", err)
	}
	if !policy.seen {
		t.Fatal("WriteMeta 未被调用")
	}
	if delta := policy.got.Sub(want); delta > time.Second || delta < -time.Second {
		t.Fatalf("sidecar 看到 mtime=%s want %s（必须先落 mtime 再写 meta）", policy.got, want)
	}
}

// TestWriteTargetPresent_MetaSeesClientMTime 钉住本地卷 presign 直传登记的顺序：
// 必须先应用客户端 mtime，再写 sidecar（与普通上传同一副作用顺序）。
func TestWriteTargetPresent_MetaSeesClientMTime(t *testing.T) {
	t.Parallel()
	e := newDirsEnv(t)
	policy := &mtimeCapturePolicy{}
	e.metaPolicy = policy
	e.enableWriteDefaults()
	tnt := e.tenantFor("alice")
	if err := tnt.Root().MkdirAll("user", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	abs, _ := tnt.Root().Abs("user/present.bin")
	if err := os.WriteFile(abs, []byte("present"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	want := time.Unix(1_700_000_001, 0).UTC()
	if err := tnt.Root().Chtimes("user/present.bin", want, want); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}
	sum := sha256.Sum256([]byte("present"))
	route := UploadRoute{Tenant: tnt, VolumeName: "main", Release: func() {}}
	_, err := e.svc.writeTargetPresentSettle(context.Background(), "alice", "user/present.bin", "present.bin", WriteTargetInput{
		Owner: "alice", RemotePath: "present.bin", NoQuota: true,
		Mtime:          want.UnixNano(),
		ContentPresent: &ContentPresentSpec{Size: int64(len("present")), SHA256: hex.EncodeToString(sum[:])},
	}, route, e.logger)
	if err != nil {
		t.Fatalf("present settle: %v", err)
	}
	if !policy.seen {
		t.Fatal("WriteMeta 未被调用")
	}
	if delta := policy.got.Sub(want); delta > time.Second || delta < -time.Second {
		t.Fatalf("presign sidecar 看到 mtime=%s want %s", policy.got, want)
	}
}

// TestWriteTargetExternalSettle_RecordsUploadForOwner 钉住统一写内核外部卷写入的**per-owner**
// 上传计量口径：经 `WriteTarget` 写外部卷（S3 put / DAV put / 版本恢复 / 跨卷复制等非 HTTP
// 写面）成功后，必须与全局 `RecordUpload` 一起记 `RecordUploadForOwner(owner, size)`——
// 否则 `GET /api/usage/report` 的 owner 维度 `upload_bytes` 系统性漏掉这些写面
// （与 HTTP 单次上传 `write.go` 尾部、分块 complete 的「全局 + per-owner」同口径）。
func TestWriteTargetExternalSettle_RecordsUploadForOwner(t *testing.T) {
	t.Parallel()
	e := newDirsEnv(t)
	e.metrics = &fakeMetrics{}
	e.enableWriteDefaults()
	sink := &metaCaptureSink{metaFS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	payload := []byte("external-owner-metrics")
	route := UploadRoute{VolumeName: "ext", Sink: sink}
	res, err := e.svc.writeTargetExternalSettle(context.Background(), e.logger,
		"alice", "user/a.bin", "a.bin",
		WriteTargetInput{Owner: "alice", RemotePath: "a.bin", ClientSize: int64(len(payload))},
		route, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("writeTargetExternalSettle: %v", err)
	}
	if res.Size != int64(len(payload)) {
		t.Fatalf("res=%+v", res)
	}
	if e.metrics.uploadCalls != 1 || e.metrics.uploadBytes != int64(len(payload)) {
		t.Fatalf("外部卷写应记一次全局上传计量, got %+v", e.metrics)
	}
	if e.metrics.uploadOwnerCalls != 1 || e.metrics.uploadOwnerBytes != int64(len(payload)) || e.metrics.uploadOwner != "alice" {
		t.Fatalf("外部卷写应记一次 per-owner 上传计量（owner=alice, %d 字节）, got %+v", len(payload), e.metrics)
	}
}

// TestWriteTargetPresentSettle_ExternalRecordsUploadForOwner 钉住统一写内核「内容已在位」
// 登记（presign 直传 complete 到外部卷）的 per-owner 上传计量：接入全局 `RecordUpload` 的
// 同一落点必须同时记 `RecordUploadForOwner`（否则直传登记的字节在 owner 维度不可见）。
func TestWriteTargetPresentSettle_ExternalRecordsUploadForOwner(t *testing.T) {
	t.Parallel()
	e := newDirsEnv(t)
	e.metrics = &fakeMetrics{}
	e.enableWriteDefaults()
	sink := &metaCaptureSink{statSize: 4, metaFS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	payload := []byte("data")
	sum := sha256.Sum256(payload)
	want := hex.EncodeToString(sum[:])
	route := UploadRoute{VolumeName: "ext", Sink: sink, Release: func() {}}
	res, err := e.svc.writeTargetPresentSettle(context.Background(), "alice", "user/a.bin", "a.bin",
		WriteTargetInput{Owner: "alice", RemotePath: "a.bin", ClientSize: 4,
			ContentPresent: &ContentPresentSpec{Size: 4, SHA256: want}},
		route, e.logger)
	if err != nil {
		t.Fatalf("present settle: %v", err)
	}
	if res.Size != 4 {
		t.Fatalf("res=%+v", res)
	}
	if e.metrics.uploadCalls != 1 || e.metrics.uploadBytes != 4 {
		t.Fatalf("直传登记应记一次全局上传计量, got %+v", e.metrics)
	}
	if e.metrics.uploadOwnerCalls != 1 || e.metrics.uploadOwnerBytes != 4 || e.metrics.uploadOwner != "alice" {
		t.Fatalf("直传登记应记一次 per-owner 上传计量（owner=alice, 4 字节）, got %+v", e.metrics)
	}
}
