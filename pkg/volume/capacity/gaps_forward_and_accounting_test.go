// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package capacity

// gaps_forward_and_accounting_test.go 补 capacity 包装层的剩余分支（此前
// `Backend.SetSettingsStore` / `Backend.SecretsManagerAny` / `CapacityFS.ListAllEntries` /
// `CapacityFS.MakeDir` / `WithFSDecoratorKey` / `countingReadAtReader.Seek` 均 0%，
// `WriteFromStagedPath` 73.7%、`WriteIfAbsent` 70.4%、`Move`/`Copy` 64-75%、
// `ReserveSpace` 72.7%、`LoadVolumeLimit`/`LoadVolumeUsed`/`WriteVolumeState` 70%）。

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// ---- Backend 剩余转发：SetSettingsStore / SecretsManagerAny ----

// fsHaver 是内嵌字段类型（字段名不含 FS，避免与 `FS()` 方法同名冲突）。
type fsHaver interface{ syncpkg.FS }

type settingsStoreBackend struct {
	fsHaver
	got registry.SettingsStore
	err error
}

func (b *settingsStoreBackend) FS() syncpkg.FS { return b.fsHaver }
func (b *settingsStoreBackend) Close() error   { return nil }
func (b *settingsStoreBackend) SetSettingsStore(st registry.SettingsStore) error {
	b.got = st
	return b.err
}

type secretsAnyBackend struct {
	fsHaver
	mgr any
}

func (b *secretsAnyBackend) FS() syncpkg.FS         { return b.fsHaver }
func (b *secretsAnyBackend) Close() error           { return nil }
func (b *secretsAnyBackend) SecretsManagerAny() any { return b.mgr }

// bareNoCapBackend 只实现 ExternalBackend 必需方法（无任何可选能力）。
type bareNoCapBackend struct{ fsHaver }

func (b *bareNoCapBackend) FS() syncpkg.FS { return b.fsHaver }
func (bareNoCapBackend) Close() error      { return nil }

// TestBackend_RemainingForwarders：SetSettingsStore / SecretsManagerAny 的委托与降级两条分支。
func TestBackend_RemainingForwarders(t *testing.T) {
	t.Parallel()
	var nilStore registry.SettingsStore

	// 有 SetSettingsStore ⇒ 委托并透传参数/返回错误。
	okBe := &settingsStoreBackend{}
	b := &Backend{ExternalBackend: okBe}
	if err := b.SetSettingsStore(nilStore); err != nil {
		t.Fatalf("SetSettingsStore: %v", err)
	}
	if okBe.got != nilStore {
		t.Fatal("SetSettingsStore 应把参数传给内层")
	}
	sentinel := errors.New("store 注入失败")
	okBe.err = sentinel
	if err := b.SetSettingsStore(nilStore); !errors.Is(err, sentinel) {
		t.Fatalf("内层错误应原样上抛，got %v", err)
	}
	// 无 SetSettingsStore ⇒ 明确 ErrUnsupported（不得伪成功）。
	bare := &Backend{ExternalBackend: &bareNoCapBackend{fsHaver: syncpkg.NewLocalFS(t.TempDir(), nil)}}
	if err := bare.SetSettingsStore(nilStore); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("未实现 SetSettingsStore ⇒ ErrUnsupported，got %v", err)
	}

	// SecretsManagerAny：内层有 ⇒ 透传返回值；无 ⇒ nil。
	sentinelMgr := struct{ name string }{name: "secrets-mgr"}
	sb := &Backend{ExternalBackend: &secretsAnyBackend{fsHaver: syncpkg.NewLocalFS(t.TempDir(), nil), mgr: sentinelMgr}}
	if got := sb.SecretsManagerAny(); got != sentinelMgr {
		t.Fatalf("SecretsManagerAny 应透传内层值，got %v", got)
	}
	if got := bare.SecretsManagerAny(); got != nil {
		t.Fatalf("内层未实现 SecretsManagerAny ⇒ nil，got %v", got)
	}
}

// ---- CapacityFS 剩余转发与基础路径 ----

// listAllFS 在 mapFS 上实现 ListAllEntries（搜索索引直读能力）。
type listAllFS struct {
	*mapFS
	gotPrefix string
}

func (f *listAllFS) ListAllEntries(_ context.Context, prefix string) ([]syncpkg.Entry, error) {
	f.gotPrefix = prefix
	return []syncpkg.Entry{{Path: "all/a.txt"}}, nil
}

// TestCapacityFS_ListAllEntriesAndMakeDir：ListAllEntries 委托/降级 + MakeDir 透传 + Delete 错误。
func TestCapacityFS_ListAllEntriesAndMakeDir(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	led, err := OpenLedger(t.TempDir(), "nodeA")
	if err != nil {
		t.Fatal(err)
	}
	// 有 ListAllEntries ⇒ 委托并透传 prefix。
	li := &listAllFS{mapFS: &mapFS{files: map[string]string{}}}
	cf := Wrap(li, NewLedgerCounter(led, 0))
	got, lerr := cf.ListAllEntries(ctx, "user/")
	if lerr != nil || len(got) != 1 || got[0].Path != "all/a.txt" || li.gotPrefix != "user/" {
		t.Fatalf("ListAllEntries 应委托内层: got=%v prefix=%q err=%v", got, li.gotPrefix, lerr)
	}
	// 无 ListAllEntries ⇒ ErrUnsupported。
	cfBare := Wrap(&mapFS{files: map[string]string{}}, NewLedgerCounter(led, 0))
	if _, lerr := cfBare.ListAllEntries(ctx, "user/"); !errors.Is(lerr, syncpkg.ErrUnsupported) {
		t.Fatalf("无能力应 ErrUnsupported，got %v", lerr)
	}

	// MakeDir 透传内层。
	if merr := cfBare.MakeDir(ctx, "user/dir"); merr != nil {
		t.Fatalf("MakeDir 应委托内层: %v", merr)
	}

	// Delete 内层失败 ⇒ 错误上抛且不释放计数。
	led2, _ := OpenLedger(t.TempDir(), "nodeB")
	c2 := NewLedgerCounter(led2, 1<<20)
	mf := &mapFS{files: map[string]string{"user/missing.txt": "12345"}}
	cf2 := Wrap(&deleteErrFS{mapFS: mf, err: errors.New("删除失败")}, c2)
	if derr := cf2.Delete(ctx, "user/missing.txt"); derr == nil {
		t.Fatal("内层 Delete 失败应上抛")
	}
	if got := c2.Used(); got != 0 {
		t.Fatalf("Delete 失败不得改变用量，got %d", got)
	}
	cf2OK := Wrap(mf, c2)
	// 存在文件 ⇒ 删除并按大小释放。
	mf.files["user/f.txt"] = "12345"
	c2.TryAdd(5)
	if derr := cf2OK.Delete(ctx, "user/f.txt"); derr != nil {
		t.Fatalf("Delete: %v", derr)
	}
	if got := c2.Used(); got != 0 {
		t.Fatalf("Delete 后应释放 5 字节，got %d", got)
	}
}

// TestCapacityFS_OpenReadSeekablePreservesSeek：可 Seek 源的包装读取器透传 Seek。
func TestCapacityFS_OpenReadSeekablePreservesSeek(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	inner := syncpkg.NewLocalFS(dir, nil)
	if err := inner.WriteFile(ctx, syncpkg.LogicalKey{}, "user/a.txt", strings.NewReader("hello world"), 11, 0); err != nil {
		t.Fatalf("写入夹具: %v", err)
	}
	led, _ := OpenLedger(t.TempDir(), "nodeSeek")
	cf := Wrap(inner, NewLedgerCounter(led, 0))

	rc, err := cf.OpenRead(ctx, "user/a.txt")
	if err != nil {
		t.Fatalf("OpenRead: %v", err)
	}
	defer rc.Close()
	sk, ok := rc.(io.Seeker)
	if !ok {
		t.Fatalf("可 Seek 源应保留 io.Seeker（实际 %T）", rc)
	}
	// Seek 不计数；随后 Read 才计数。
	off, serr := sk.Seek(6, io.SeekStart)
	if serr != nil || off != 6 {
		t.Fatalf("Seek(6, SeekStart) = %d, %v", off, serr)
	}
	buf := make([]byte, 5)
	n, rerr := rc.Read(buf)
	if rerr != nil && rerr != io.EOF {
		t.Fatalf("Read: %v", rerr)
	}
	if n != 5 || string(buf) != "world" {
		t.Fatalf("Seek 后读到 = %q", buf[:n])
	}
}

// ---- WrapStorageVolume：WithFSDecoratorKey / WithLedgerDirIfLocal ----

// nonLocalFS 只暴露核心 7 方法（不自述本地 ⇒ IsLocalVolume=false）。
type nonLocalFS struct{ syncpkg.FS }

// nonLocalBackend 的 FS 不自述本地（nonLocalFS 只暴露核心 7 方法 ⇒ IsLocalVolume=false）。
type nonLocalBackend struct{ fs syncpkg.FS }

func (b *nonLocalBackend) FS() syncpkg.FS { return b.fs }
func (b *nonLocalBackend) Close() error   { return nil }

// TestWrapStorageVolume_DecoratorKeyAndLedgerIfLocal：用户维度装饰器键 + 按本地性落账本。
func TestWrapStorageVolume_DecoratorKeyAndLedgerIfLocal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① WithFSDecoratorKey 作为装饰器的卷身份键（不改对外卷名）。
	var gotName string
	be := newFakeBackend(t)
	wrapped := WrapStorageVolume("v", be, nil, nil, 0, 0,
		WithFSDecoratorKey("alice\x00v"),
		WithFSDecorator(func(name string, raw syncpkg.FS) syncpkg.FS {
			gotName = name
			return raw
		}))
	if wrapped == nil {
		t.Fatal("WrapStorageVolume 应返回包装")
	}
	if gotName != "alice\x00v" {
		t.Fatalf("装饰器应收到 decoratorKey，got %q", gotName)
	}

	// ② WithLedgerDirIfLocal：本地卷 ⇒ 账本落节点本地目录（给定目录被用）。
	localDir := filepath.Join(t.TempDir(), "ledger-local")
	localBe := newFakeBackend(t)
	wLocal := WrapStorageVolume("v", localBe, nil, nil, 1<<20, 0, WithLedgerDirIfLocal(localDir))
	if wLocal == nil {
		t.Fatal("本地卷 WrapStorageVolume 返回 nil")
	}
	if err := wLocal.FS().WriteFile(ctx, syncpkg.LogicalKey{}, "user/a.txt", strings.NewReader("12345"), 5, 0); err != nil {
		t.Fatalf("本地卷写入: %v", err)
	}
	if entries, rerr := os.ReadDir(localDir); rerr != nil || len(entries) == 0 {
		t.Fatalf("本地卷账本应落节点本地目录 %q: n=%d err=%v", localDir, len(entries), rerr)
	}

	// ③ WithLedgerDirIfLocal：非本地卷 ⇒ 账本留在卷 FS（本地目录保持空/不存在）。
	nonLocalDir := filepath.Join(t.TempDir(), "ledger-nonlocal")
	rawLocal := syncpkg.NewLocalFS(t.TempDir(), nil)
	nlBe := &nonLocalBackend{fs: nonLocalFS{FS: rawLocal}}
	wNonLocal := WrapStorageVolume("v", nlBe, nil, nil, 1<<20, 0, WithLedgerDirIfLocal(nonLocalDir))
	if wNonLocal == nil {
		t.Fatal("非本地卷 WrapStorageVolume 返回 nil")
	}
	if err := wNonLocal.FS().WriteFile(ctx, syncpkg.LogicalKey{}, "user/a.txt", strings.NewReader("12345"), 5, 0); err != nil {
		t.Fatalf("非本地卷写入: %v", err)
	}
	if entries, rerr := os.ReadDir(nonLocalDir); rerr == nil && len(entries) > 0 {
		t.Fatalf("非本地卷不得使用节点本地账本目录（got %d 项）", len(entries))
	}
	if _, serr := rawLocal.Stat(ctx, "meta/quota"); serr != nil {
		// 账本建在卷 FS 上（raw FS 的 meta/quota 目录应存在/可列举）。
		if entries, lerr := rawLocal.ListDir(ctx, "meta/quota"); lerr != nil || entries == nil {
			t.Fatalf("非本地卷账本应建在卷 FS 上: stat err=%v list err=%v", serr, lerr)
		}
	}
}

// ---- 写路径：WriteIfAbsent / WriteFromStagedPath / Move / Copy / ReserveSpace ----

// errWriteIfAbsentFS 在 mapFS 上让 WriteIfAbsent 可控失败。
type errWriteIfAbsentFS struct {
	*mapFS
	err     error
	written bool
	noWrite bool // true = 返回 (true, nil) 但不真正落盘（测 effective 回落）
}

func (f *errWriteIfAbsentFS) WriteIfAbsent(ctx context.Context, p string, r io.Reader, size, mtime int64) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	if f.noWrite {
		return true, nil
	}
	if !f.written {
		return false, nil
	}
	return f.mapFS.WriteIfAbsent(ctx, p, r, size, mtime)
}

// noWIFS 只暴露核心 FS（无 WriteIfAbsent / StagedPathReuse / Mover / Copier / ReserveSpace）。
type noWIFS struct{ syncpkg.FS }

// TestCapacityFS_WriteIfAbsentBranches：不支持 / 配额拒绝 / 写错误 / 幂等未落盘 / 无法实测 / 成功。
func TestCapacityFS_WriteIfAbsentBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	newCF := func(t *testing.T, max int64, inner syncpkg.FS) (*CapacityFS, *LedgerCounter) {
		t.Helper()
		led, err := OpenLedger(t.TempDir(), "nodeWIA")
		if err != nil {
			t.Fatal(err)
		}
		c := NewLedgerCounter(led, max)
		return Wrap(inner, c), c
	}

	// ① 内层不支持 ⇒ ErrUnsupported（不预留）。
	cfBare, _ := newCF(t, 1<<20, noWIFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)})
	if _, err := cfBare.WriteIfAbsent(ctx, "user/a.txt", strings.NewReader("x"), 1, 0); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无 WriteIfAbsent ⇒ ErrUnsupported，got %v", err)
	}

	// ② 配额拒绝（TryAdd 失败）⇒ 返回错误且不调内层。
	mf := &errWriteIfAbsentFS{mapFS: &mapFS{files: map[string]string{}}, written: true}
	cfQuota, _ := newCF(t, 2, mf)
	if _, err := cfQuota.WriteIfAbsent(ctx, "user/big.txt", strings.NewReader("12345"), 5, 0); err == nil {
		t.Fatal("超额 WriteIfAbsent 应 fail-closed 拒绝")
	}
	if _, exist := mf.files["user/big.txt"]; exist {
		t.Fatal("配额拒绝时不得落盘")
	}

	// ③ 内层写错误 + Stat 复核不可用（mapFS 对缺失报 ErrNotExist）⇒ 错误上抛且**保留预留**
	// （「Stat 无法复核时保留预留不清账」——宁可偏高，绝不静默少计）。
	mfErr := &errWriteIfAbsentFS{mapFS: &mapFS{files: map[string]string{}}, err: errors.New("写失败")}
	cfErr, cErr := newCF(t, 1<<20, mfErr)
	if _, err := cfErr.WriteIfAbsent(ctx, "user/e.txt", strings.NewReader("12345"), 5, 0); err == nil {
		t.Fatal("内层写错误应上抛")
	}
	if got := cErr.Used(); got != 5 {
		t.Fatalf("Stat 无法复核时应保留预留（5），got %d", got)
	}
	// ③b 内层写错误 + Stat 复核为「不存在」（nil,nil）⇒ 归还预留（used 回 0）。
	mfErr2 := &errWriteIfAbsentFS{mapFS: &mapFS{files: map[string]string{}}, err: errors.New("写失败")}
	cfErr2, cErr2 := newCF(t, 1<<20, &nilStatFS{errWriteIfAbsentFS: mfErr2})
	if _, err := cfErr2.WriteIfAbsent(ctx, "user/e2.txt", strings.NewReader("12345"), 5, 0); err == nil {
		t.Fatal("内层写错误应上抛")
	}
	if got := cErr2.Used(); got != 0 {
		t.Fatalf("确认未落盘后应归还预留（0），got %d", got)
	}

	// ④ 幂等命中（written=false）⇒ 归还预留，用量回 0。
	mfHit := &errWriteIfAbsentFS{mapFS: &mapFS{files: map[string]string{"user/exists.txt": "old"}}, written: false}
	cfHit, cHit := newCF(t, 1<<20, mfHit)
	written, werr := cfHit.WriteIfAbsent(ctx, "user/exists.txt", strings.NewReader("12345"), 5, 0)
	if werr != nil || written {
		t.Fatalf("幂等命中应返回 false,nil: %v %v", written, werr)
	}
	if got := cHit.Used(); got != 0 {
		t.Fatalf("幂等命中应归还预留，got used=%d", got)
	}

	// ⑤ 内层声称写入但未真正落盘 ⇒ effective 回落实际读取字节（cr.n）。
	mfNoWrite := &errWriteIfAbsentFS{mapFS: &mapFS{files: map[string]string{}}, noWrite: true}
	cfNW, cNW := newCF(t, 1<<20, mfNoWrite)
	if w, err := cfNW.WriteIfAbsent(ctx, "user/nw.txt", strings.NewReader("12345"), 5, 0); err != nil || !w {
		t.Fatalf("noWrite 分支应返回 true,nil: %v %v", w, err)
	}
	if got := cNW.Used(); got != 5 {
		t.Fatalf("实写不可测时应按读入字节记账（5），got %d", got)
	}

	// ⑥ 正常成功 ⇒ 用量按文件大小记账。
	mfOK := &errWriteIfAbsentFS{mapFS: &mapFS{files: map[string]string{}}, written: true}
	cfOK, cOK := newCF(t, 1<<20, mfOK)
	if w, err := cfOK.WriteIfAbsent(ctx, "user/ok.txt", strings.NewReader("12345"), 5, 0); err != nil || !w {
		t.Fatalf("成功写: %v %v", w, err)
	}
	if got := cOK.Used(); got != 5 {
		t.Fatalf("成功后用量应为 5，got %d", got)
	}
}

// stagedFS 在 mapFS 上实现 StagedPathReuse（可控失败 / 真写入）。
type stagedFS struct {
	*mapFS
	err     error
	noWrite bool
}

func (f *stagedFS) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, _, mtime int64) error {
	if f.err != nil {
		return f.err
	}
	if f.noWrite {
		return nil
	}
	data, rerr := os.ReadFile(stagedPath)
	if rerr != nil {
		return rerr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[relPath] = string(data)
	return nil
}

// TestCapacityFS_WriteFromStagedPathBranches：不支持 / 写错误 settle / 实测 / 回落声明或暂存大小。
func TestCapacityFS_WriteFromStagedPathBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	staged := filepath.Join(t.TempDir(), "part.bin")
	if err := os.WriteFile(staged, []byte("1234567"), 0o644); err != nil {
		t.Fatal(err)
	}

	newCF := func(t *testing.T, max int64, inner syncpkg.FS) (*CapacityFS, *LedgerCounter) {
		t.Helper()
		led, err := OpenLedger(t.TempDir(), "nodeStaged")
		if err != nil {
			t.Fatal(err)
		}
		c := NewLedgerCounter(led, max)
		return Wrap(inner, c), c
	}

	// ① 内层不支持 ⇒ ErrUnsupported。
	cfBare, _ := newCF(t, 1<<20, noWIFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)})
	if err := cfBare.WriteFromStagedPath(ctx, "user/a.bin", staged, 7, 0); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无 StagedPathReuse ⇒ ErrUnsupported，got %v", err)
	}

	// ② 内层写错误 + Stat 复核不可用 ⇒ 上抛且**保留预留**（宁紧勿松）。
	sfErr := &stagedFS{mapFS: &mapFS{files: map[string]string{}}, err: errors.New("staged 写失败")}
	cfErr, cErr := newCF(t, 1<<20, sfErr)
	if err := cfErr.WriteFromStagedPath(ctx, "user/e.bin", staged, 7, 0); err == nil {
		t.Fatal("内层错误应上抛")
	}
	if got := cErr.Used(); got != 7 {
		t.Fatalf("Stat 无法复核时应保留预留（7），got %d", got)
	}
	// ②b 写错误 + Stat 复核为不存在（nil,nil）⇒ 归还预留（used 回 0）。
	sfErr2 := &stagedFS{mapFS: &mapFS{files: map[string]string{}}, err: errors.New("staged 写失败")}
	cfErr2, cErr2 := newCF(t, 1<<20, &stagedNilStatFS{stagedFS: sfErr2})
	if err := cfErr2.WriteFromStagedPath(ctx, "user/e2.bin", staged, 7, 0); err == nil {
		t.Fatal("内层错误应上抛")
	}
	if got := cErr2.Used(); got != 0 {
		t.Fatalf("确认未落盘后应归还预留（0），got %d", got)
	}

	// ③ 成功且实写 ⇒ 按实测记账。
	sfOK := &stagedFS{mapFS: &mapFS{files: map[string]string{}}}
	cfOK, cOK := newCF(t, 1<<20, sfOK)
	if err := cfOK.WriteFromStagedPath(ctx, "user/ok.bin", staged, 7, 0); err != nil {
		t.Fatalf("成功路径: %v", err)
	}
	if got := cOK.Used(); got != 7 {
		t.Fatalf("成功后用量应为 7，got %d", got)
	}

	// ④ 内层声称成功但未落盘 ⇒ 回落声明大小（size>0）。
	sfNoWrite := &stagedFS{mapFS: &mapFS{files: map[string]string{}}, noWrite: true}
	cfNW, cNW := newCF(t, 1<<20, sfNoWrite)
	if err := cfNW.WriteFromStagedPath(ctx, "user/nw.bin", staged, 7, 0); err != nil {
		t.Fatalf("noWrite 分支: %v", err)
	}
	if got := cNW.Used(); got != 7 {
		t.Fatalf("实写不可测时按声明大小 7 记账，got %d", got)
	}
	// ⑤ size<=0 且未落盘 ⇒ 回落 staged 文件实际大小。
	sfNoWrite2 := &stagedFS{mapFS: &mapFS{files: map[string]string{}}, noWrite: true}
	cfNW2, cNW2 := newCF(t, 1<<20, sfNoWrite2)
	if err := cfNW2.WriteFromStagedPath(ctx, "user/nw2.bin", staged, 0, 0); err != nil {
		t.Fatalf("无声明大小分支: %v", err)
	}
	if got := cNW2.Used(); got != 7 {
		t.Fatalf("应回落 staged 文件大小 7，got %d", got)
	}
}

// noMoveCopyFS 只暴露核心 FS（无 Mover/Copier/Link）。
type noMoveCopyFS struct{ syncpkg.FS }

// TestCapacityFS_MoveCopyReserveSpaceBranches：Move/Copy 的不支持/失败/成功记账，ReserveSpace 三级判定。
func TestCapacityFS_MoveCopyReserveSpaceBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	newCF := func(t *testing.T, max int64, inner syncpkg.FS) (*CapacityFS, *LedgerCounter) {
		t.Helper()
		led, err := OpenLedger(t.TempDir(), "nodeMC")
		if err != nil {
			t.Fatal(err)
		}
		c := NewLedgerCounter(led, max)
		return Wrap(inner, c), c
	}

	// Move/Copy 不支持 ⇒ ErrUnsupported。
	cfBare, _ := newCF(t, 1<<20, noMoveCopyFS{FS: syncpkg.NewLocalFS(t.TempDir(), nil)})
	if err := cfBare.Move(ctx, "a", "b"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无 Mover ⇒ ErrUnsupported，got %v", err)
	}
	if err := cfBare.Copy(ctx, "a", "b"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无 Copier ⇒ ErrUnsupported，got %v", err)
	}

	// Move 成功 ⇒ 释放目标旧字节；Move 失败 ⇒ 不释放。
	mf := &mapFS{files: map[string]string{"user/src.txt": "12345", "user/dst.txt": "12"}}
	cf, c := newCF(t, 1<<20, mf)
	c.TryAdd(7) // 源 5 + 目标旧 2
	if err := cf.Move(ctx, "user/src.txt", "user/dst.txt"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if got := c.Used(); got != 5 {
		t.Fatalf("Move 成功应释放目标旧字节 2 ⇒ used=5，got %d", got)
	}
	if err := cf.Move(ctx, "user/missing.txt", "user/x.txt"); err == nil {
		t.Fatal("Move 缺源应失败")
	}
	if got := c.Used(); got != 5 {
		t.Fatalf("Move 失败不得改变用量，got %d", got)
	}

	// Copy：成功 ⇒ 先按源增量预留、释放目标旧字节；失败 ⇒ 回滚增量。
	mf2 := &mapFS{files: map[string]string{"user/src.txt": "12345", "user/dst.txt": "12"}}
	cf2, c2 := newCF(t, 1<<20, mf2)
	c2.TryAdd(7)
	if err := cf2.Copy(ctx, "user/src.txt", "user/dst.txt"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if got := c2.Used(); got != 10 {
		t.Fatalf("Copy 成功应 7+5(源)-2(目标旧)=10，got %d", got)
	}
	// Copy 缺源 ⇒ 错误且回滚已加的增量（源大小 5 的增量不应遗留？源不存在 → added=0）。
	if err := cf2.Copy(ctx, "user/nope.txt", "user/dst2.txt"); err == nil {
		t.Fatal("Copy 缺源应失败")
	}
	if got := c2.Used(); got != 10 {
		t.Fatalf("Copy 失败不得改变用量，got %d", got)
	}
	// Copy 超配额 ⇒ TryAdd 失败即拒（不调内层）。
	led3, _ := OpenLedger(t.TempDir(), "nodeCopyQuota")
	c3 := NewLedgerCounter(led3, 3)
	mf3 := &mapFS{files: map[string]string{"user/src.txt": "12345"}}
	cf3 := Wrap(mf3, c3)
	if err := cf3.Copy(ctx, "user/src.txt", "user/dst.txt"); err == nil {
		t.Fatal("Copy 超配额应拒绝")
	}
	if _, exist := mf3.files["user/dst.txt"]; exist {
		t.Fatal("配额拒绝时不得执行 Copy")
	}

	// ReserveSpace 三级判定：
	// ① 内层实现且非 unsupported 错误 ⇒ 原样上抛。
	rsErr := &reserveErrFS{mapFS: &mapFS{files: map[string]string{}}, err: errors.New("远端配额不足")}
	cfRS, _ := newCF(t, 1<<20, rsErr)
	if err := cfRS.ReserveSpace(ctx, "user/a", 1); !errors.Is(err, rsErr.err) {
		t.Fatalf("内层错误应原样上抛，got %v", err)
	}
	// ①b 内层返回 ErrUnsupported ⇒ 回落到本层池：无上限 ⇒ ErrUnsupported。
	rsUnsup := &reserveErrFS{mapFS: &mapFS{files: map[string]string{}}, err: syncpkg.ErrUnsupported}
	cfUnsup, _ := newCF(t, 0, rsUnsup)
	if err := cfUnsup.ReserveSpace(ctx, "user/a", 10); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("无上限卷应 ErrUnsupported，got %v", err)
	}
	// ② 有上限：size<=0 ⇒ nil；余量不足 ⇒ 拒绝；足够 ⇒ nil。
	rsOK := &reserveErrFS{mapFS: &mapFS{files: map[string]string{}}, err: syncpkg.ErrUnsupported}
	cfCap, cCap := newCF(t, 100, rsOK)
	if err := cfCap.ReserveSpace(ctx, "user/a", 0); err != nil {
		t.Fatalf("size<=0 应放行: %v", err)
	}
	if err := cfCap.ReserveSpace(ctx, "user/a", 101); err == nil {
		t.Fatal("超余量应拒绝")
	}
	if err := cfCap.ReserveSpace(ctx, "user/a", 50); err != nil {
		t.Fatalf("余量足够应放行: %v", err)
	}
	cCap.TryAdd(60) // used=60，余量 40
	if err := cfCap.ReserveSpace(ctx, "user/a", 50); err == nil {
		t.Fatal("余量不足（40<50）应拒绝")
	}
}

// reserveErrFS 让 ReserveSpace 返回固定错误（其余走 mapFS）。
type reserveErrFS struct {
	*mapFS
	err error
}

func (f *reserveErrFS) ReserveSpace(context.Context, string, int64) error { return f.err }

// ---- 状态文件持久化分支 ----

// TestVolumeStateBranches：Load/WriteVolumeState 的缺失/损坏/负值/写入失败分支。
func TestVolumeStateBranches(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "meta", "volume", "v.limit")

	// 不存在 ⇒ 0。
	if got := LoadVolumeLimit(path, 0, false); got != 0 {
		t.Fatalf("缺失文件 LoadVolumeLimit 应 0，got %d", got)
	}
	if got := LoadVolumeUsed(path); got != 0 {
		t.Fatalf("缺失文件 LoadVolumeUsed 应 0，got %d", got)
	}
	// unlimited 时直接返回传入 capacity（调用方传 0 表示不限）；capacity>0 优先（不读文件）。
	if got := LoadVolumeLimit(path, 0, true); got != 0 {
		t.Fatalf("unlimited 且 capacity=0 应返回 0，got %d", got)
	}
	if got := LoadVolumeLimit(path, 100, true); got != 100 {
		t.Fatalf("unlimited 返回传入 capacity（100），got %d", got)
	}
	if got := LoadVolumeLimit(path, 100, false); got != 100 {
		t.Fatalf("capacity>0 应直接返回该值，got %d", got)
	}

	// 正常写读：两行（limit / used）。
	if err := WriteVolumeState(path, 1234, 56); err != nil {
		t.Fatalf("WriteVolumeState: %v", err)
	}
	if got := LoadVolumeLimit(path, 0, false); got != 1234 {
		t.Fatalf("LoadVolumeLimit = %d，want 1234", got)
	}
	if got := LoadVolumeUsed(path); got != 56 {
		t.Fatalf("LoadVolumeUsed = %d，want 56", got)
	}

	// 损坏 / 负值 / 单行 ⇒ 0。
	corrupt := filepath.Join(dir, "corrupt")
	if err := os.WriteFile(corrupt, []byte("abc\n5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LoadVolumeLimit(corrupt, 0, false); got != 0 {
		t.Fatalf("损坏第一行应 0，got %d", got)
	}
	if err := os.WriteFile(corrupt, []byte("-5\n7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LoadVolumeLimit(corrupt, 0, false); got != 0 {
		t.Fatalf("负 limit 应 0，got %d", got)
	}
	if err := os.WriteFile(corrupt, []byte("10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LoadVolumeUsed(corrupt); got != 0 {
		t.Fatalf("单行文件 LoadVolumeUsed 应 0，got %d", got)
	}
	if err := os.WriteFile(corrupt, []byte("10\n-3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := LoadVolumeUsed(corrupt); got != 0 {
		t.Fatalf("负 used 应 0，got %d", got)
	}

	// 写入失败：父路径是一个文件 ⇒ MkdirAll 失败。
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteVolumeState(filepath.Join(blocker, "child", "v.limit"), 1, 2); err == nil {
		t.Fatal("父路径为文件时 WriteVolumeState 应报错")
	}
	// tmp 写入失败（同路径存在同名目录 ⇒ os.WriteFile 失败）。
	badTmp := filepath.Join(dir, "tmpdir")
	if err := os.MkdirAll(badTmp+".tmp", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteVolumeState(badTmp, 1, 2); err == nil {
		t.Fatal("tmp 不可写时 WriteVolumeState 应报错")
	}
}

// deleteErrFS 让 Delete 返回固定错误（其余走 mapFS）。
type deleteErrFS struct {
	*mapFS
	err error
}

func (f *deleteErrFS) Delete(context.Context, string) error { return f.err }

// nilStatFS 让缺失路径的 Stat 返回 (nil, nil)（全仓 Stat 契约）——覆盖
// 「写失败后复核确认为未落盘 ⇒ 归还预留」分支。
type nilStatFS struct{ *errWriteIfAbsentFS }

func (f *nilStatFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	e, err := f.errWriteIfAbsentFS.Stat(ctx, p)
	if err != nil {
		return nil, nil
	}
	return e, nil
}

// stagedNilStatFS 是 stagedFS 的「缺失 Stat 返回 (nil,nil)」变体。
type stagedNilStatFS struct{ *stagedFS }

func (f *stagedNilStatFS) Stat(ctx context.Context, p string) (*syncpkg.Entry, error) {
	e, err := f.stagedFS.Stat(ctx, p)
	if err != nil {
		return nil, nil
	}
	return e, nil
}

// ---- 追加：WriteFile 失败/兜底、Rename/Copy 错误、Seek 透传、Quota、Ledger 本地失败 ----

// seekSpyFS 在 mapFS 上把 WriteFile 源读器当作 io.Seeker 调用 Seek（覆盖
// countingReadAtReader.Seek 透传）。
type seekSpyFS struct {
	*mapFS
	seeked bool
}

func (f *seekSpyFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, p string, r io.Reader, size, mtime int64) error {
	if sk, ok := r.(io.Seeker); ok {
		if _, err := sk.Seek(0, io.SeekEnd); err == nil {
			f.seeked = true
		}
	}
	return f.mapFS.WriteFile(ctx, key, p, r, size, mtime)
}

// copyFailFS 的 Copy 恒失败（其余走 mapFS，Stat 能取到源大小 ⇒ added>0）。
type copyFailFS struct {
	*mapFS
	err error
}

func (f *copyFailFS) Copy(context.Context, string, string) error { return f.err }

// nilWriteFS 的 WriteFile 声称成功但不落盘（测 effective 回落声明大小）。
type nilWriteFS struct{ *mapFS }

func (f *nilWriteFS) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return nil
}

// TestCapacityFS_WriteFileErrorAndFallbacks：写错误路径 / 未落盘回落 size / 未知长度超限回滚。
func TestCapacityFS_WriteFileErrorAndFallbacks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	newCF := func(t *testing.T, max int64, inner syncpkg.FS) (*CapacityFS, *LedgerCounter) {
		t.Helper()
		led, err := OpenLedger(t.TempDir(), "nodeWF")
		if err != nil {
			t.Fatal(err)
		}
		c := NewLedgerCounter(led, max)
		return Wrap(inner, c), c
	}

	// ① 内层写错误（mapFS 写成功，改用错误包装）⇒ 上抛 + settleAfterWriteError 复核。
	wfErr := &writeErrFS{mapFS: &mapFS{files: map[string]string{}}, err: errors.New("写失败")}
	cfErr, cErr := newCF(t, 1<<20, wfErr)
	if err := cfErr.WriteFile(ctx, syncpkg.LogicalKey{}, "user/e.txt", strings.NewReader("12345"), 5, 0); err == nil {
		t.Fatal("内层写错误应上抛")
	}
	if got := cErr.Used(); got != 5 {
		t.Fatalf("Stat 复核不可用时应保留预留（5），got %d", got)
	}

	// ② 内层声称成功但未落盘且读入 0 字节 ⇒ 回落声明大小（size=10）。
	nw := &nilWriteFS{mapFS: &mapFS{files: map[string]string{}}}
	cfNW, cNW := newCF(t, 1<<20, nw)
	if err := cfNW.WriteFile(ctx, syncpkg.LogicalKey{}, "user/nw.txt", strings.NewReader(""), 10, 0); err != nil {
		t.Fatalf("WriteFile(nilWrite): %v", err)
	}
	if got := cNW.Used(); got != 10 {
		t.Fatalf("实写与读入都不可测时应回落声明大小 10，got %d", got)
	}

	// ③ 未知长度（size=0）写入且超出上限 ⇒ 回滚删除对象 + 返回错误（恢复 Σ≤限额 不变量）。
	mf := &mapFS{files: map[string]string{}}
	cfOver, _ := newCF(t, 2, mf)
	if err := cfOver.WriteFile(ctx, syncpkg.LogicalKey{}, "user/big.txt", strings.NewReader("12345"), 0, 0); err == nil {
		t.Fatal("未知长度超限应返回错误")
	}
	if _, exist := mf.files["user/big.txt"]; exist {
		t.Fatal("超限回滚必须删除刚写对象（恢复 Σ占用 ≤ 限额）")
	}
}

// writeErrFS 的 WriteFile 恒失败。
type writeErrFS struct {
	*mapFS
	err error
}

func (f *writeErrFS) WriteFile(context.Context, syncpkg.LogicalKey, string, io.Reader, int64, int64) error {
	return f.err
}

// TestCapacityFS_RenameCopyErrorAndSeekPassthrough：Rename 失败、Copy 失败释放增量、Seek 透传。
func TestCapacityFS_RenameCopyErrorAndSeekPassthrough(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	led, _ := OpenLedger(t.TempDir(), "nodeRC")

	// Rename 内层错误（源不存在）⇒ 上抛，用量不变。
	mf := &mapFS{files: map[string]string{}}
	c := NewLedgerCounter(led, 1<<20)
	cf := Wrap(mf, c)
	if err := cf.Rename(ctx, "user/missing.txt", "user/dst.txt"); err == nil {
		t.Fatal("Rename 缺源应报错")
	}
	if got := c.Used(); got != 0 {
		t.Fatalf("Rename 失败不得改变用量，got %d", got)
	}

	// Copy：源存在（added>0）但内层 Copy 失败 ⇒ 错误上抛且 Release(added) 回滚。
	led2, _ := OpenLedger(t.TempDir(), "nodeRC2")
	c2 := NewLedgerCounter(led2, 1<<20)
	mf2 := &mapFS{files: map[string]string{"user/src.txt": "12345"}}
	cf2 := Wrap(&copyFailFS{mapFS: mf2, err: errors.New("copy 失败")}, c2)
	if err := cf2.Copy(ctx, "user/src.txt", "user/dst.txt"); err == nil {
		t.Fatal("内层 Copy 失败应上抛")
	}
	if got := c2.Used(); got != 0 {
		t.Fatalf("Copy 失败必须 Release 已加增量，got %d", got)
	}

	// Seek 透传：WriteFile 源为可 seek 读器（*bytes.Reader 实现 ReaderAt+Seeker）⇒ 内层收到 io.Seeker。
	led3, _ := OpenLedger(t.TempDir(), "nodeSeek2")
	sfs := &seekSpyFS{mapFS: &mapFS{files: map[string]string{}}}
	cf3 := Wrap(sfs, NewLedgerCounter(led3, 1<<20))
	if err := cf3.WriteFile(ctx, syncpkg.LogicalKey{}, "user/s.txt", strings.NewReader("12345"), 5, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if !sfs.seeked {
		t.Fatal("可 seek 源经包装后应保留 io.Seeker（内层应能调用 Seek）")
	}

	// countingReader nil 源 ⇒ Read 返回 EOF（不 panic）。
	cr := &countingReader{}
	buf := make([]byte, 4)
	if n, err := cr.Read(buf); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("nil 源 Read 应 (0,EOF)，got %d %v", n, err)
	}
}

// TestCapacityFS_WriteIfAbsentSettleErrorAndQuotaNil：未知长度超限的 WriteIfAbsent 回滚；Quota nil 安全。
func TestCapacityFS_WriteIfAbsentSettleErrorAndQuotaNil(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// WriteIfAbsent size=0（不预留）→ 内层写 5 字节 → settle TryAdd 失败（max=2）⇒ 删对象 + 返回错误。
	led, _ := OpenLedger(t.TempDir(), "nodeWIA2")
	mf := &mapFS{files: map[string]string{}}
	cf := Wrap(mf, NewLedgerCounter(led, 2))
	w, err := cf.WriteIfAbsent(ctx, "user/big.txt", strings.NewReader("12345"), 0, 0)
	if err == nil {
		t.Fatal("未知长度超限应报错")
	}
	if w {
		t.Fatal("超限回滚时应返回 written=false")
	}
	if _, exist := mf.files["user/big.txt"]; exist {
		t.Fatal("超限回滚必须删除刚写对象")
	}

	// Quota()：nil 接收者与未设置 quota 的 Backend 均返回 nil。
	var nilB *Backend
	if nilB.Quota() != nil {
		t.Fatal("nil Backend.Quota() 应 nil")
	}
	if (&Backend{}).Quota() != nil {
		t.Fatal("未设置 quota 的 Backend.Quota() 应 nil")
	}
}

// TestWrapStorageVolume_LedgerDirAndNilBackend：WithLedgerDir 落指定本地目录；nil 后端返回 nil；
// 本地账本目录不可建 ⇒ fail-closed（initErr，不静默放宽）。
func TestWrapStorageVolume_LedgerDirAndNilBackend(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	if got := WrapStorageVolume("v", nil, nil, nil, 0, 0); got != nil {
		t.Fatalf("nil 后端应返回 nil，got %v", got)
	}

	ledgerDir := filepath.Join(t.TempDir(), "explicit-ledger")
	w := WrapStorageVolume("v", newFakeBackend(t), nil, nil, 1<<20, 0, WithLedgerDir(ledgerDir))
	if w == nil {
		t.Fatal("WrapStorageVolume 返回 nil")
	}
	if err := w.FS().WriteFile(ctx, syncpkg.LogicalKey{}, "user/a.txt", strings.NewReader("12345"), 5, 0); err != nil {
		t.Fatalf("写入: %v", err)
	}
	if entries, rerr := os.ReadDir(ledgerDir); rerr != nil || len(entries) == 0 {
		t.Fatalf("WithLedgerDir 应把账本落指定目录: n=%d err=%v", len(entries), rerr)
	}

	// 本地账本目录不可建（路径上是普通文件）⇒ 计数器 fail-closed（TryAdd 返回错误，不静默放宽）。
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := NewLocalVolumeCounter(blocker, 100, nil)
	if err := bad.TryAdd(1); err == nil {
		t.Fatal("本地账本建不起来时必须 fail-closed 拒绝写入（TryAdd 报错）")
	}
	if got := bad.Capacity(); got != 100 {
		t.Fatalf("Capacity 仍应报告配置上限 100，got %d", got)
	}
}
