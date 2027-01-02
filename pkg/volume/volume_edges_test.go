// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume

// volume_edges_test.go 补齐本轮发现的零覆盖/半覆盖小函数（77.8%）：
//   - `instance_key.go`（0 覆盖）：卷实例键的编解码（不同 owner 同名卷不得撞键）、缓存池段名；
//   - `scan_journal.go`（0 覆盖）：扫描进度日志的 ctx 传参（nil 注入不得改动 ctx）；
//   - `tenant_pool.go`（0 覆盖）：按租户根绝对路径定位卷（未命中/nil 输入 fail-closed）；
//   - `volume_path.go`：`Location` 的调整方法与访问器、`NoopLocation` 全 no-op、
//     `UserVisibleRel`/`UserVisibleRelOK` 的形态判定（含 owner 也叫 user 的歧义）；
//   - `storage_volume.go`：`Kind.String()`（0 覆盖）；
//   - `volume.go`：`Shared()`（0 覆盖）与 `fingerprintEqual` 恒等比较边界。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestVolumeInstanceKey_EncodeDecode 锁定卷实例键：全局卷键=卷名；用户卷键带 NUL 分隔
// （不同 owner 同名卷不得撞键）；非法/非用户卷键解码失败。
func TestVolumeInstanceKey_EncodeDecode(t *testing.T) {
	t.Parallel()
	if got := VolumeInstanceKey("", "vault"); got != "vault" {
		t.Errorf("全局卷键应为卷名，got %q", got)
	}
	if got := VolumeInstanceKey("alice", "vault"); got != "alice\x00vault" {
		t.Errorf("用户卷键应为 owner\\0name，got %q", got)
	}
	if VolumeInstanceKey("alice", "vault") == VolumeInstanceKey("bob", "vault") {
		t.Error("不同 owner 同名卷必须得到不同实例键")
	}

	// 往返。
	if owner, name, ok := SplitVolumeInstanceKey(VolumeInstanceKey("alice", "vault")); !ok || owner != "alice" || name != "vault" {
		t.Errorf("往返失败: %q/%q/%v", owner, name, ok)
	}
	// 非用户卷键 / 空段 ⇒ 失败。
	for _, bad := range []string{"vault", "alice\x00", "\x00vault", ""} {
		if o, n, ok := SplitVolumeInstanceKey(bad); ok || o != "" || n != "" {
			t.Errorf("SplitVolumeInstanceKey(%q) 应失败，got %q/%q/%v", bad, o, n, ok)
		}
	}
}

// TestCacheVolumeSegment 锁定缓存池段名：全局卷用卷名（零回归）；用户卷用确定性哈希段
// （`u-` + 32 hex），不暴露内部拼接字符（NUL），且不同 owner 同名卷物理隔离。
func TestCacheVolumeSegment(t *testing.T) {
	t.Parallel()
	if got := CacheVolumeSegment("", "vault"); got != "vault" {
		t.Errorf("全局卷段名应为卷名，got %q", got)
	}
	segA := CacheVolumeSegment("alice", "vault")
	segB := CacheVolumeSegment("bob", "vault")
	if !strings.HasPrefix(segA, "u-") || len(segA) != 34 {
		t.Errorf("用户卷段名应形如 u-<32hex>，got %q", segA)
	}
	if segA == segB {
		t.Error("不同 owner 同名卷的缓存段必须隔离（不同段名）")
	}
	if segA != CacheVolumeSegment("alice", "vault") {
		t.Error("缓存段名必须确定（同输入同输出）")
	}
	if strings.Contains(segA, "\x00") {
		t.Error("段名不得暴露内部拼接字符")
	}
}

// TestScanJournalCtx 锁定扫描进度日志的 ctx 传参：nil 日志不改动 ctx；未注入 ⇒ nil；
// 往返同一实现；nil ctx 安全。
func TestScanJournalCtx(t *testing.T) {
	t.Parallel()
	base := context.Background()
	if j := ScanJournalFrom(base); j != nil {
		t.Errorf("未注入应 nil，got %v", j)
	}
	//nolint:staticcheck // SA1012：本函数显式承诺 nil ctx 安全，此处即验证该行为
	if j := ScanJournalFrom(nil); j != nil {
		t.Errorf("nil ctx 应返回 nil，got %v", j)
	}
	if ctx := WithScanJournal(base, nil); ctx != base {
		t.Error("nil 日志不应改动 ctx")
	}
	sj := &fakeScanJournal{}
	if got := ScanJournalFrom(WithScanJournal(base, sj)); got != sj {
		t.Errorf("应读回同一实现，got %v", got)
	}
}

// fakeScanJournal 是 ScanJournal 的空实现。
type fakeScanJournal struct{}

func (*fakeScanJournal) Save(context.Context, string, int, int) error { return nil }
func (*fakeScanJournal) MarkDone(context.Context) error               { return nil }

// fakeVolumeSetView 是 VolumeSetView 的最小实现。
type fakeVolumeSetView struct {
	vols  []Volume
	roots map[string]*storage.Root
	pools map[string]*quota.Pool
}

func (f *fakeVolumeSetView) All() []Volume               { return f.vols }
func (f *fakeVolumeSetView) Root(n string) *storage.Root { return f.roots[n] }
func (f *fakeVolumeSetView) Pool(n string) *quota.Pool   { return f.pools[n] }

// TestVolumeForTenant 锁定「按租户根绝对路径 == <卷根>/<tenantID>」定位卷（三态：命中 /
// 未命中 / nil 输入）以及 VolumeForTenant / PoolForTenant 的包装语义。
func TestVolumeForTenant(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	volRoot, err := storage.OpenRoot(base)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = volRoot.Close() })
	// 真实装配里租户根是 <卷根>/<owner>（OpenTenant/openRoot 在该路径上）；此处按同形态构造。
	if err := os.MkdirAll(filepath.Join(base, "alice"), 0o755); err != nil {
		t.Fatalf("MkdirAll alice: %v", err)
	}
	tenantRoot, rerr := storage.OpenRoot(filepath.Join(base, "alice"))
	if rerr != nil {
		t.Fatalf("OpenRoot tenant: %v", rerr)
	}
	t.Cleanup(func() { _ = tenantRoot.Close() })
	tnt, terr := storage.NewTenant("alice", tenantRoot)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}

	pool := quota.NewPool(1024)
	vs := &fakeVolumeSetView{
		vols:  []Volume{{Name: "v1"}},
		roots: map[string]*storage.Root{"v1": volRoot},
		pools: map[string]*quota.Pool{"v1": pool},
	}

	// 命中：租户根绝对路径与 volRoot/<tenantID> 一致。
	if got := VolumeForTenant(vs, tnt); got != "v1" {
		t.Errorf("VolumeForTenant = %q，want v1", got)
	}
	if got := PoolForTenant(vs, tnt); got != pool {
		t.Errorf("PoolForTenant 应返回该卷池，got %v", got)
	}

	// 未命中：卷根指向另一目录。
	otherRoot, oerr := storage.OpenRoot(t.TempDir())
	if oerr != nil {
		t.Fatalf("OpenRoot other: %v", oerr)
	}
	t.Cleanup(func() { _ = otherRoot.Close() })
	vsOther := &fakeVolumeSetView{
		vols:  []Volume{{Name: "v2"}},
		roots: map[string]*storage.Root{"v2": otherRoot},
		pools: map[string]*quota.Pool{"v2": pool},
	}
	if got := VolumeForTenant(vsOther, tnt); got != "" {
		t.Errorf("未命中应返回空串，got %q", got)
	}
	if got := PoolForTenant(vsOther, tnt); got != nil {
		t.Errorf("未命中应返回 nil 池，got %v", got)
	}

	// nil 输入：fail-closed（空串 / nil，不 panic）。
	if got := VolumeForTenant(nil, tnt); got != "" {
		t.Errorf("nil 集合应返回空串，got %q", got)
	}
	if got := VolumeForTenant(vs, nil); got != "" {
		t.Errorf("nil 租户应返回空串，got %q", got)
	}
	if got := PoolForTenant(nil, tnt); got != nil {
		t.Errorf("nil 集合应返回 nil 池，got %v", got)
	}
	// 卷根缺失的卷被跳过（不得 panic）。
	vsNilRoot := &fakeVolumeSetView{vols: []Volume{{Name: "v3"}}}
	if got := VolumeForTenant(vsNilRoot, tnt); got != "" {
		t.Errorf("卷根为 nil 应跳过该卷，got %q", got)
	}
}

// TestLocationAccessorsAndAdjustments 锁定 Location 的访问器与三个调整方法（返回新对象、
// 其余字段保留）。
func TestLocationAccessorsAndAdjustments(t *testing.T) {
	t.Parallel()
	vol := Volume{Name: "v1"}
	l := Location{vol: vol, name: "v1", owner: "alice", bucket: "user", path: "docs/a.txt"}
	if l.Owner() != "alice" || l.Bucket() != "user" || l.Path() != "docs/a.txt" || l.Name() != "v1" {
		t.Errorf("访问器不符: %q/%q/%q/%q", l.Owner(), l.Bucket(), l.Path(), l.Name())
	}
	if l.Volume().Name != "v1" {
		t.Errorf("Volume() 应返回注入卷，got %+v", l.Volume())
	}
	if got := l.FSPath(); got != "alice/user/docs/a.txt" {
		t.Errorf("FSPath = %q", got)
	}
	// Rebucket：换桶，其余保留。
	rb := l.Rebucket("meta")
	if rb.Bucket() != "meta" || rb.Owner() != "alice" || rb.Path() != "docs/a.txt" || rb.FSPath() != "alice/meta/docs/a.txt" {
		t.Errorf("Rebucket 不符: %q", rb.FSPath())
	}
	// WithPath：换路径。
	wp := l.WithPath("b.txt")
	if wp.Path() != "b.txt" || wp.FSPath() != "alice/user/b.txt" || wp.Bucket() != "user" {
		t.Errorf("WithPath 不符: %+v", wp)
	}
	// WithOwner：换 owner（跨租户重定位）。
	wo := l.WithOwner("bob")
	if wo.Owner() != "bob" || wo.FSPath() != "bob/user/docs/a.txt" {
		t.Errorf("WithOwner 不符: %+v", wo)
	}
	// 空 path ⇒ 不含尾斜杠。
	np := l.WithPath("")
	if got := np.FSPath(); got != "alice/user" {
		t.Errorf("空 path 的 FSPath = %q，want alice/user", got)
	}
	// 空 owner ⇒ NormalizeOwner 归一成 anonymous。
	anon := l.WithOwner("")
	if got := anon.FSPath(); got != "anonymous/user/docs/a.txt" {
		t.Errorf("空 owner 应归一 anonymous，got %q", got)
	}
}

// TestNoopLocation_AllNoOps 锁定 NoopLocation 的零值语义：访问器全零值、调整方法返回自身
// （可安全内嵌扩展）。
func TestNoopLocation_AllNoOps(t *testing.T) {
	t.Parallel()
	var n NoopLocation
	if n.Owner() != "" || n.Bucket() != "" || n.Path() != "" || n.FSPath() != "" || n.Name() != "" {
		t.Error("NoopLocation 访问器应全零值")
	}
	if n.Volume().Name != "" {
		t.Error("NoopLocation.Volume 应为零值卷")
	}
	if got := n.Rebucket("user"); got != OwnerBucketLocator(n) {
		t.Error("Rebucket 应返回自身")
	}
	if got := n.WithPath("p"); got != OwnerBucketLocator(n) {
		t.Error("WithPath 应返回自身")
	}
	if got := n.WithOwner("alice"); got != OwnerBucketLocator(n) {
		t.Error("WithOwner 应返回自身")
	}
}

// TestUserVisibleRel_Forms 锁定用户可见路径归一的**形态判定**（直接决定占用写保护/子目录
// 规则是否命中）：两段 `user/<rel>`、三段 `<owner>/user/<rel>`、owner 也叫 user 的歧义、
// 内部桶键（meta/chunk…）一律 ok=false。
func TestUserVisibleRel_Forms(t *testing.T) {
	t.Parallel()
	cases := []struct {
		key    string
		want   string
		wantOK bool
	}{
		{"user/docs/a.txt", "docs/a.txt", true},
		{"alice/user/docs/a.txt", "docs/a.txt", true},
		{"/alice/user/a.txt", "a.txt", true}, // 前导斜杠被剥
		{"user/user/x", "x", true},           // owner 名为 user 的歧义：三段优先
		{"/user/a.txt", "a.txt", true},
		{"meta/x", "", false},  // 内部桶键
		{"chunk/x", "", false}, // 内部桶键
		{"user/", "", false},   // rel 为空
		{"alice/user/", "", false},
		{"", "", false},
	}
	for _, tc := range cases {
		got, ok := UserVisibleRelOK(tc.key)
		if ok != tc.wantOK || got != tc.want {
			t.Errorf("UserVisibleRelOK(%q) = (%q,%v)，want (%q,%v)", tc.key, got, ok, tc.want, tc.wantOK)
		}
		// UserVisibleRel 是容错版：形状匹配 ⇒ 剥离结果；否则原样（仅去前导斜杠）。
		wantRel := tc.want
		if !tc.wantOK {
			wantRel = strings.TrimPrefix(tc.key, "/")
		}
		if gotRel := UserVisibleRel(tc.key); gotRel != wantRel {
			t.Errorf("UserVisibleRel(%q) = %q，want %q", tc.key, gotRel, wantRel)
		}
	}
}

// TestKindString 锁定卷结构性类型的可读名（未知值显式标注，不得静默成 storage）。
func TestKindString(t *testing.T) {
	t.Parallel()
	if got := KindStorage.String(); got != "storage" {
		t.Errorf("KindStorage = %q", got)
	}
	if got := KindWrapper.String(); got != "wrapper" {
		t.Errorf("KindWrapper = %q", got)
	}
	if got := Kind(0).String(); got != "unknown" {
		t.Errorf("零值（未判定）应 unknown，got %q", got)
	}
	if got := Kind(99).String(); got != "unknown" {
		t.Errorf("未知值应 unknown，got %q", got)
	}
}

// TestVolumeShared 锁定「是否多用户共享」判定：零值/ModeDeny ⇒ 共享；ModeAllow 多 owner ⇒
// 共享；ModeAllow 单 owner（用户自己的外部网盘）⇒ **独享**（键无 owner 前缀）。
func TestVolumeShared(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		acl  ACL
		want bool
	}{
		{"零值默认开放", ACL{}, true},
		{"ModeDeny", ACL{Mode: ModeDeny}, true},
		{"ModeAllow 多 owner", ACL{Mode: ModeAllow, Owners: map[string]struct{}{"a": {}, "b": {}}}, true},
		{"ModeAllow 单 owner ⇒ 独享", ACL{Mode: ModeAllow, Owners: map[string]struct{}{"a": {}}}, false},
		{"ModeAllow 空名单", ACL{Mode: ModeAllow}, false},
	}
	for _, tc := range cases {
		if got := (Volume{Name: "v", ACL: tc.acl}).Shared(); got != tc.want {
			t.Errorf("%s: Shared() = %v，want %v", tc.name, got, tc.want)
		}
	}
}

// TestFingerprintEqual 锁定指纹恒等比较的边界：等长且相同 ⇒ true；长度不同/内容不同 ⇒
// false；**空值永不判等**（self-consistency 安全不变量，即使两个都空）。
func TestFingerprintEqual(t *testing.T) {
	t.Parallel()
	if !fingerprintEqual("abc123", "abc123") {
		t.Error("相同指纹应判等")
	}
	if fingerprintEqual("abc123", "abc124") {
		t.Error("同长不同内容不得判等")
	}
	if fingerprintEqual("abc", "abcd") {
		t.Error("长度不同不得判等")
	}
	if fingerprintEqual("", "") {
		t.Error("两个空指纹也不得判等（空值永不判等）")
	}
	if fingerprintEqual("", "abc") {
		t.Error("空值与有值不得判等")
	}
}

var (
	_ ScanJournal        = (*fakeScanJournal)(nil)
	_ VolumeSetView      = (*fakeVolumeSetView)(nil)
	_ OwnerBucketLocator = NoopLocation{}
	_                    = os.FileMode(0)
	_                    = filepath.Join
)
