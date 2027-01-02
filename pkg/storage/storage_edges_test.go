// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package storage

// storage_edges_test.go 补齐本轮发现的零覆盖/半覆盖小函数（79.7%）：
//   - `LogicalKey.IsZero`/`String`（0 覆盖）：归属声明的可读形式；
//   - `EncryptedRoot.AbsPath`/`Abs`（0 覆盖）：转发到内层 Root；
//   - `Root.SetCipher`（0 覆盖）：未加密卷忽略、非法块大小 fail-closed、合法则生效；
//   - `QuotaBucketNames`（0 覆盖）：返回副本（调用方可自由修改）；
//   - `Tenant.Close`（0 覆盖）：幂等 + nil 安全；
//   - `WithLogger`/`WithLogAttrs`（0 覆盖）：选项生效（建租户成功）；
//   - `plainFileInfo` 的 Name/Size/Mode/ModTime/IsDir/Sys（0 覆盖）；
//   - `encWriteCloser.Sync`（0 覆盖）：底层可 Sync 则转发，否则 nil；
//   - `sealedError.Error`（0 覆盖）与 `Unwrap`：写/读两种文案，Unwrap 语义（ErrSealed vs ErrNotExist）；
//   - `Root.SetMutationObserver`（50%）：fn=nil 清空观察者，非 nil 设定；
//   - `Root.LogicalSize`（42%）：加密卷返回**明文**长度、重复调用命中缓存、缺失报错。

import (
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cipherstream"
)

// TestLogicalKey_IsZeroAndString 锁定归属键的零值判定与可读形式。
func TestLogicalKey_IsZeroAndString(t *testing.T) {
	t.Parallel()
	if !(LogicalKey{}).IsZero() {
		t.Error("零值键应 IsZero")
	}
	if (LogicalKey{Owner: "alice"}).IsZero() {
		t.Error("有 Owner 不应判零值")
	}
	if (LogicalKey{Rel: "user/a.txt"}).IsZero() {
		t.Error("有 Rel 不应判零值")
	}
	if got := (LogicalKey{}).String(); got != "<no-attribution>" {
		t.Errorf("零值 String = %q", got)
	}
	if got := (LogicalKey{Owner: "alice"}).String(); got != "alice" {
		t.Errorf("仅 Owner 的 String = %q", got)
	}
	if got := (LogicalKey{Owner: "alice", Rel: "user/a.txt"}).String(); got != "alice/user/a.txt" {
		t.Errorf("Owner+Rel 的 String = %q", got)
	}
}

// TestEncryptedRoot_AbsForwarding 锁定 EncryptedRoot 的路径解析转发（与内层同值）。
func TestEncryptedRoot_AbsForwarding(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	er, cerr := NewEncryptedRoot(root, make([]byte, 32))
	if cerr != nil {
		t.Fatalf("NewEncryptedRoot: %v", cerr)
	}
	if got, want := er.AbsPath(), root.AbsPath(); got != want {
		t.Errorf("AbsPath = %q，want %q", got, want)
	}
	a1, ok1 := er.Abs("user/a.txt")
	a2, ok2 := root.Abs("user/a.txt")
	if ok1 != ok2 || a1 != a2 {
		t.Errorf("Abs 转发不一致: (%q,%v) vs (%q,%v)", a1, ok1, a2, ok2)
	}
	// 非法路径（..）两侧都失败。
	if _, ok := er.Abs("../escape"); ok {
		t.Error("Abs 应拒绝越界路径")
	}
	// 非 32 字节 key ⇒ 构造失败。
	if _, kerr := NewEncryptedRoot(root, []byte("short")); kerr == nil {
		t.Error("非 32 字节 key 应失败")
	}
}

// TestRoot_SetCipher 锁定加密卷块大小设置：未加密卷忽略；非法块大小 fail-closed；合法生效。
func TestRoot_SetCipher(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root, err := OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })

	// ① 未加密卷：忽略（返回 nil，不 panic）。
	if serr := root.SetCipher(8 << 10); serr != nil {
		t.Errorf("未加密卷 SetCipher 应忽略（nil），got %v", serr)
	}
	// ② 加密后：非法（<=0 / >MaxHeaderChunk）fail-closed。
	if eerr := root.SetEncryption(make([]byte, 32)); eerr != nil {
		t.Fatalf("SetEncryption: %v", eerr)
	}
	for _, bad := range []int{0, -1, cipherstream.MaxHeaderChunk + 1} {
		if serr := root.SetCipher(bad); serr == nil {
			t.Errorf("非法块大小 %d 应报错", bad)
		}
	}
	// ③ 合法值生效（写文件能被读回，说明块大小写入头部且可解）。
	if serr := root.SetCipher(8 << 10); serr != nil {
		t.Fatalf("合法块大小应成功: %v", serr)
	}
	if root.enc == nil || root.enc.chunk != 8<<10 {
		t.Errorf("块大小未生效: %+v", root.enc)
	}
	if werr := root.MkdirAll("user", 0o755); werr != nil {
		t.Fatalf("MkdirAll: %v", werr)
	}
	w, oerr := root.OpenFileEncrypted("user/a.bin", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if oerr != nil {
		t.Fatalf("OpenFileEncrypted: %v", oerr)
	}
	if _, werr := io.WriteString(w, strings.Repeat("x", 9<<10)); werr != nil {
		t.Fatalf("写加密文件: %v", werr)
	}
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("关闭加密写: %v", cerr)
	}
	rc, rerr := root.OpenDecrypted("user/a.bin")
	if rerr != nil {
		t.Fatalf("OpenDecrypted（自定义块大小）: %v", rerr)
	}
	_ = rc.Close()
}

// TestQuotaBucketNames_ReturnsCopy 锁定配额归集桶名（单一事实源）且**返回副本**。
func TestQuotaBucketNames_ReturnsCopy(t *testing.T) {
	t.Parallel()
	names := QuotaBucketNames()
	if len(names) != 6 {
		t.Fatalf("应有 6 个配额归集桶名，got %v", names)
	}
	names[0] = "tampered"
	again := QuotaBucketNames()
	if again[0] == "tampered" {
		t.Error("QuotaBucketNames 必须返回副本（外部修改不得影响下次调用）")
	}
	// 与 ReservedBucketNames 的关系：配额归集桶是保留桶的子集（trash/backup 不参与配额）。
	reserved := map[string]bool{}
	for _, n := range ReservedBucketNames() {
		reserved[n] = true
	}
	for _, n := range again {
		if !reserved[n] {
			t.Errorf("配额归集桶 %q 应在保留桶名单内", n)
		}
	}
}

// TestTenant_CloseIdempotentAndOptions 锁定租户关闭（幂等 + nil 安全）与选项（WithLogger/WithLogAttrs）。
func TestTenant_CloseIdempotentAndOptions(t *testing.T) {
	t.Parallel()
	var nilT *Tenant
	if err := nilT.Close(); err != nil {
		t.Errorf("nil 租户 Close 应返回 nil，got %v", err)
	}

	parentDir := t.TempDir()
	parent, err := OpenRoot(parentDir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = parent.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	// WithLogger / WithLogAttrs 选项生效（建租户成功）。
	tnt, oerr := OpenTenant(parent, "alice", WithLogger(logger), WithLogAttrs("volume", "vol1"), nil)
	if oerr != nil {
		t.Fatalf("OpenTenant: %v", oerr)
	}
	if tnt.ID != "alice" {
		t.Errorf("租户 ID = %q", tnt.ID)
	}
	if cerr := tnt.Close(); cerr != nil {
		t.Errorf("首次 Close: %v", cerr)
	}
	if cerr := tnt.Close(); cerr != nil {
		t.Errorf("重复 Close 应幂等: %v", cerr)
	}
	// 租户目录已落盘。
	if _, serr := os.Stat(filepath.Join(parentDir, "alice")); serr != nil {
		t.Errorf("租户目录应存在: %v", serr)
	}
}

// fixedFileInfo 是最小 os.FileInfo（供 plainFileInfo 包装用）。
type fixedFileInfo struct{}

func (fixedFileInfo) Name() string       { return "a.bin" }
func (fixedFileInfo) Size() int64        { return 100 }
func (fixedFileInfo) Mode() os.FileMode  { return 0o640 }
func (fixedFileInfo) ModTime() time.Time { return time.Unix(1700000000, 0) }
func (fixedFileInfo) IsDir() bool        { return false }
func (fixedFileInfo) Sys() any           { return "sys" }

// TestPlainFileInfo_Accessors 锁定明文视图 FileInfo：Size 覆盖为明文长度，其余字段透传。
func TestPlainFileInfo_Accessors(t *testing.T) {
	t.Parallel()
	pf := &plainFileInfo{base: fixedFileInfo{}, size: 42}
	if pf.Name() != "a.bin" {
		t.Errorf("Name = %q", pf.Name())
	}
	if pf.Size() != 42 {
		t.Errorf("Size 应为明文长度 42（不是底层 100），got %d", pf.Size())
	}
	if pf.Mode() != 0o640 {
		t.Errorf("Mode = %v", pf.Mode())
	}
	if pf.ModTime().Unix() != 1700000000 {
		t.Errorf("ModTime = %v", pf.ModTime())
	}
	if pf.IsDir() {
		t.Error("IsDir 应透传 false")
	}
	if pf.Sys() != "sys" {
		t.Errorf("Sys 应透传，got %v", pf.Sys())
	}
}

// nopWriteCloser 是空实现的 io.WriteCloser（Sync 测试用）。
type nopWriteCloser struct{}

func (nopWriteCloser) Write(p []byte) (int, error) { return len(p), nil }
func (nopWriteCloser) Close() error                { return nil }

// syncCloser 记录 Sync 是否被调用。
type syncCloser struct{ synced int }

func (s *syncCloser) Close() error { return nil }
func (s *syncCloser) Sync() error  { s.synced++; return nil }

// plainCloser 不实现 Sync。
type plainCloser struct{}

func (plainCloser) Close() error { return nil }

// TestEncWriteCloser_Sync 锁定加密写流的 Sync 转发：底层可 Sync ⇒ 调它；否则 nil。
func TestEncWriteCloser_Sync(t *testing.T) {
	t.Parallel()
	sc := &syncCloser{}
	ew := &encWriteCloser{w: nopWriteCloser{}, c: sc}
	if err := ew.Sync(); err != nil {
		t.Fatalf("Sync 应成功: %v", err)
	}
	if sc.synced != 1 {
		t.Errorf("底层 Sync 应被调用 1 次，got %d", sc.synced)
	}
	ew2 := &encWriteCloser{w: nopWriteCloser{}, c: plainCloser{}}
	if err := ew2.Sync(); err != nil {
		t.Errorf("底层不支持 Sync 应返回 nil，got %v", err)
	}
}

// TestSealedError_MessageAndUnwrap 锁定封印错误的文案与解包语义：
// 写路径恒返回 ErrSealed；读路径 Unwrap fs.ErrNotExist（对外 404）且 `Is(ErrSealed)` 仍为真。
func TestSealedError_MessageAndUnwrap(t *testing.T) {
	t.Parallel()
	writeErr := &sealedError{rel: "user/a.txt", wrapper: "secrets", write: true}
	if !strings.Contains(writeErr.Error(), "禁止直接写入") || !strings.Contains(writeErr.Error(), "secrets") {
		t.Errorf("写路径文案不符: %q", writeErr.Error())
	}
	if unwrapped := writeErr.Unwrap(); !errors.Is(unwrapped, ErrSealed) {
		t.Errorf("写路径 Unwrap 应为 ErrSealed，got %v", unwrapped)
	}
	if !errors.Is(writeErr, ErrSealed) {
		t.Error("写路径应可归因为 ErrSealed")
	}
	if errors.Is(writeErr, fs.ErrNotExist) {
		t.Error("写路径不应匹配 ErrNotExist")
	}

	readErr := &sealedError{rel: "user/a.txt", wrapper: "secrets"}
	if !strings.Contains(readErr.Error(), "不可直连读取") {
		t.Errorf("读路径文案不符: %q", readErr.Error())
	}
	if unwrapped := readErr.Unwrap(); !errors.Is(unwrapped, fs.ErrNotExist) {
		t.Errorf("读路径 Unwrap 应为 fs.ErrNotExist，got %v", unwrapped)
	}
	if !errors.Is(readErr, fs.ErrNotExist) {
		t.Error("读路径应匹配 ErrNotExist（对外 404）")
	}
	if !errors.Is(readErr, ErrSealed) {
		t.Error("读路径仍应可归因为 ErrSealed（可观测区分）")
	}
}

// TestSetMutationObserver_ClearAndSet 锁定观察者装配：fn=nil 清空；非 nil 设定（含 tag）。
func TestSetMutationObserver_ClearAndSet(t *testing.T) {
	t.Parallel()
	root, err := OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })

	var got []Mutation
	root.SetMutationObserver("vol-1", func(m Mutation) { got = append(got, m) })
	obs := root.mutObs.Load()
	if obs == nil || obs.tag != "vol-1" {
		t.Fatalf("观察者未设定: %+v", obs)
	}
	// 写入触发一次观察回调（mark mutation）。
	if werr := root.MkdirAll("user", 0o755); werr != nil {
		t.Fatalf("MkdirAll: %v", werr)
	}
	if len(got) == 0 {
		t.Error("设定观察者后写操作应触发回调")
	}
	// fn=nil ⇒ 清空；后续写不再回调。
	root.SetMutationObserver("vol-1", nil)
	if root.mutObs.Load() != nil {
		t.Error("fn=nil 应清空观察者")
	}
	before := len(got)
	if werr := root.MkdirAll("user2", 0o755); werr != nil {
		t.Fatalf("MkdirAll user2: %v", werr)
	}
	if len(got) != before {
		t.Errorf("清空后不应再回调，got %d 条新增", len(got)-before)
	}
}

// TestLogicalSize_EncryptedPlaintextAndCache 锁定加密卷 LogicalSize：
// 返回**明文长度**（不是密文）、重复调用命中缓存（同值）、缺失文件报错。
func TestLogicalSize_EncryptedPlaintextAndCache(t *testing.T) {
	t.Parallel()
	root, err := OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if serr := root.SetEncryption(make([]byte, 32)); serr != nil {
		t.Fatalf("SetEncryption: %v", serr)
	}
	if merr := root.MkdirAll("user", 0o755); merr != nil {
		t.Fatalf("MkdirAll: %v", merr)
	}
	const plainLen = 100 << 10
	w, oerr := root.OpenFileEncrypted("user/big.bin", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if oerr != nil {
		t.Fatalf("OpenFileEncrypted: %v", oerr)
	}
	if _, werr := io.WriteString(w, strings.Repeat("a", plainLen)); werr != nil {
		t.Fatalf("写: %v", werr)
	}
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("关: %v", cerr)
	}

	fi, serr := root.Stat("user/big.bin")
	if serr != nil {
		t.Fatalf("Stat: %v", serr)
	}
	if fi.Size() <= plainLen {
		t.Fatalf("密文大小应大于明文（含每块头），got %d", fi.Size())
	}
	// LogicalSize 返回明文长度（走 PlaintextSize 并缓存）。
	got, lerr := root.LogicalSize("user/big.bin")
	if lerr != nil || got != plainLen {
		t.Fatalf("LogicalSize = %d / %v，want %d", got, lerr, plainLen)
	}
	if got2, lerr2 := root.LogicalSize("user/big.bin"); lerr2 != nil || got2 != plainLen {
		t.Errorf("第二次 LogicalSize（缓存） = %d / %v", got2, lerr2)
	}
	// 目录：直接返回 Stat 尺寸（不解析密文）。
	if _, derr := root.LogicalSize("user"); derr != nil {
		t.Errorf("目录 LogicalSize 不应报错: %v", derr)
	}
	// 缺失文件 ⇒ 报错。
	if _, nerr := root.LogicalSize("user/none.bin"); nerr == nil {
		t.Error("缺失文件 LogicalSize 应报错")
	}
}
