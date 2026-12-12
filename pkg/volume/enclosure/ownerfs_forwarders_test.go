// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

// ownerfs_forwarders_test.go 补 `ownerFS`（调用方面视图）的**可选能力转发**（此前 ~20 个 0 覆盖）。
//
// 为什么必须钉：`ownerFS` 是**键映射安全边界**（`<owner>/<bucket>/<sub>/<rel>`）。
// 每个可选能力都必须「先映射键、再委托」，否则底层按**未映射**的键操作 ⇒ 读到/写到错误的
// 区域（正是 #2318 在 `FS.ListDirWithMD5` 上修掉的同类缺陷）。这类缺陷**不报错**，
// 只会静默降级或越界，没有其它门禁能发现。

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/volume/capacity"
)

// ownerRecorder 记录内层收到的键（实现 ownerFS 断言的全部可选能力）。
type ownerRecorder struct {
	syncpkg.FS
	keys          []string
	withQuotaHits int
}

func (r *ownerRecorder) last() string {
	if len(r.keys) == 0 {
		return ""
	}
	return r.keys[len(r.keys)-1]
}

func (r *ownerRecorder) OpenRangeRead(_ context.Context, p string, _, _ int64) (io.ReadCloser, error) {
	r.keys = append(r.keys, p)
	return io.NopCloser(strings.NewReader("")), nil
}

func (r *ownerRecorder) FileMeta(_ context.Context, rel string) (*meta.FileMeta, error) {
	r.keys = append(r.keys, rel)
	return &meta.FileMeta{}, nil
}

func (r *ownerRecorder) ChecksumAndSize(_ context.Context, rel string) (string, int64, error) {
	r.keys = append(r.keys, rel)
	return "sum", 7, nil
}

func (r *ownerRecorder) WriteIfAbsent(_ context.Context, p string, _ io.Reader, _, _ int64) (bool, error) {
	r.keys = append(r.keys, p)
	return true, nil
}

func (r *ownerRecorder) Move(_ context.Context, from, to string) error {
	r.keys = append(r.keys, from, to)
	return nil
}

func (r *ownerRecorder) Copy(_ context.Context, from, to string) error {
	r.keys = append(r.keys, from, to)
	return nil
}

func (r *ownerRecorder) Link(_ context.Context, from, to string) error {
	r.keys = append(r.keys, from, to)
	return nil
}

func (r *ownerRecorder) WriteFromStagedPath(_ context.Context, rel, _ string, _, _ int64) error {
	r.keys = append(r.keys, rel)
	return nil
}

func (r *ownerRecorder) ReserveSpace(_ context.Context, rel string, _ int64) error {
	r.keys = append(r.keys, rel)
	return nil
}

func (r *ownerRecorder) RegisterMeta(_ context.Context, rel string, _ int64, _ string, _ int64, _ map[string]any) error {
	r.keys = append(r.keys, rel)
	return nil
}

func (r *ownerRecorder) UpdateMetaExtra(_ context.Context, rel string, _ map[string]any) error {
	r.keys = append(r.keys, rel)
	return nil
}

func (r *ownerRecorder) DirectURL(_ context.Context, rel string) (string, bool, error) {
	r.keys = append(r.keys, rel)
	return "https://x", true, nil
}

func (r *ownerRecorder) SourceStat(_ context.Context, p string) (*syncpkg.Entry, error) {
	r.keys = append(r.keys, p)
	return &syncpkg.Entry{Path: p}, nil
}

func (r *ownerRecorder) TrueUsage() (int64, bool) { return 42, true }

func (r *ownerRecorder) TrueSize(rel string) (int64, bool) {
	r.keys = append(r.keys, rel)
	return 11, true
}

func (r *ownerRecorder) IsLocalVolume() bool { return true }

func (r *ownerRecorder) WithStagingQuota(syncpkg.StagingQuotaTracker) { r.withQuotaHits++ }

func (r *ownerRecorder) ExemptStagingQuota() bool { return true }

// newOwnerView 构造「调用方面」owner 映射视图（owner=alice，sub=vault）。
//
// 键契约：调用方键 `<owner>/<bucket>/<rel>` ⇒ 区域键 `<owner>/<bucket>/<sub>/<rel>`。
func newOwnerView(t *testing.T) (*ownerFS, *ownerRecorder) {
	t.Helper()
	rec := &ownerRecorder{FS: syncpkg.NewLocalFS(t.TempDir(), nil)}
	return &ownerFS{FS: rec, owner: "alice", sub: "vault", vol: "enc"}, rec
}

// TestOwnerFS_MapsKeysForAllOptionalCapabilities 逐个能力断言「键已映射」+「结果透传」。
//
// 每个能力都覆盖「映射」这一条：底层看到的必须是 `alice/user/vault/...`，不是 `alice/user/...`。
func TestOwnerFS_MapsKeysForAllOptionalCapabilities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const (
		caller = "alice/user/a.bin"
		mapped = "alice/user/vault/a.bin"
	)

	cases := []struct {
		name string
		call func(o *ownerFS) error
		want []string
	}{
		{"OpenRangeRead", func(o *ownerFS) error {
			rc, err := o.OpenRangeRead(ctx, caller, 0, 1)
			if err == nil {
				_ = rc.Close()
			}
			return err
		}, []string{mapped}},
		{"FileMeta", func(o *ownerFS) error { _, err := o.FileMeta(ctx, caller); return err }, []string{mapped}},
		{"ChecksumAndSize", func(o *ownerFS) error { _, _, err := o.ChecksumAndSize(ctx, caller); return err }, []string{mapped}},
		{"WriteIfAbsent", func(o *ownerFS) error {
			_, err := o.WriteIfAbsent(ctx, caller, strings.NewReader("x"), 1, 0)
			return err
		}, []string{mapped}},
		{"Move", func(o *ownerFS) error {
			return o.Move(ctx, caller, "alice/user/b.bin")
		}, []string{mapped, "alice/user/vault/b.bin"}},
		{"Copy", func(o *ownerFS) error {
			return o.Copy(ctx, caller, "alice/user/c.bin")
		}, []string{mapped, "alice/user/vault/c.bin"}},
		{"Link", func(o *ownerFS) error {
			return o.Link(ctx, caller, "alice/user/d.bin")
		}, []string{mapped, "alice/user/vault/d.bin"}},
		{"WriteFromStagedPath", func(o *ownerFS) error {
			return o.WriteFromStagedPath(ctx, caller, "/tmp/staged", 1, 0)
		}, []string{mapped}},
		{"ReserveSpace", func(o *ownerFS) error { return o.ReserveSpace(ctx, caller, 1) }, []string{mapped}},
		{"RegisterMeta", func(o *ownerFS) error {
			return o.RegisterMeta(ctx, caller, 1, "s", 0, nil)
		}, []string{mapped}},
		{"UpdateMetaExtra", func(o *ownerFS) error {
			return o.UpdateMetaExtra(ctx, caller, map[string]any{"k": "v"})
		}, []string{mapped}},
		{"DirectURL", func(o *ownerFS) error { _, _, err := o.DirectURL(ctx, caller); return err }, []string{mapped}},
		{"SourceStat", func(o *ownerFS) error { _, err := o.SourceStat(ctx, caller); return err }, []string{mapped}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			o, rec := newOwnerView(t)
			if err := c.call(o); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if len(rec.keys) != len(c.want) {
				t.Fatalf("%s 内层收到 %d 个键，want %d（%v）", c.name, len(rec.keys), len(c.want), rec.keys)
			}
			for i, want := range c.want {
				if rec.keys[i] != want {
					t.Fatalf("%s 第 %d 个键 = %q，want %q（**漏映射区域前缀**）", c.name, i, rec.keys[i], want)
				}
			}
		})
	}
}

// TestOwnerFS_UnsupportedWhenInnerLacksCapability 锁定：底层未实现 ⇒ `ErrUnsupported`
// （**不得**静默成功/返回零值 —— 消费方据此回落）。
func TestOwnerFS_UnsupportedWhenInnerLacksCapability(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// **只实现基础 7 方法**的内层（LocalFS 自带 OpenRangeRead，不能用来测「未实现」分支）。
	o := &ownerFS{FS: bareFS{}, owner: "alice", sub: "vault", vol: "enc"}

	if _, err := o.FileMeta(ctx, "alice/user/a"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("FileMeta 未实现应 ErrUnsupported，got %v", err)
	}
	if _, _, err := o.ChecksumAndSize(ctx, "alice/user/a"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("ChecksumAndSize 未实现应 ErrUnsupported，got %v", err)
	}
	if _, _, err := o.DirectURL(ctx, "alice/user/a"); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("DirectURL 未实现应 ErrUnsupported，got %v", err)
	}
	if _, err := o.OpenRangeRead(ctx, "alice/user/a", 0, 1); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("OpenRangeRead 未实现应 ErrUnsupported，got %v", err)
	}
	if err := o.RegisterMeta(ctx, "alice/user/a", 1, "s", 0, nil); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("RegisterMeta 未实现应 ErrUnsupported，got %v", err)
	}
	if err := o.UpdateMetaExtra(ctx, "alice/user/a", nil); !errors.Is(err, syncpkg.ErrUnsupported) {
		t.Fatalf("UpdateMetaExtra 未实现应 ErrUnsupported，got %v", err)
	}
}

// TestOwnerFS_TrueUsageAndStagingQuota 锁定：`TrueUsage` 是卷级合计（**无键**）；
// `TrueSize` 翻译键；`IsLocalVolume`/`WithStagingQuota`/`ExemptStagingQuota` 透传。
func TestOwnerFS_TrueUsageAndStagingQuota(t *testing.T) {
	t.Parallel()
	o, rec := newOwnerView(t)

	if got, ok := o.TrueUsage(); !ok || got != 42 {
		t.Fatalf("TrueUsage = (%d,%v) want (42,true)", got, ok)
	}
	if len(rec.keys) != 0 {
		t.Fatalf("TrueUsage 是卷级合计，不得翻译键（keys=%v）", rec.keys)
	}
	if got, ok := o.TrueSize("alice/user/a"); !ok || got != 11 {
		t.Fatalf("TrueSize = (%d,%v) want (11,true)", got, ok)
	}
	if rec.last() != "alice/user/vault/a" {
		t.Fatalf("TrueSize 必须翻译键，内层收到 %q", rec.last())
	}
	if !o.IsLocalVolume() {
		t.Fatal("IsLocalVolume 应透传底层")
	}
	if !o.ExemptStagingQuota() {
		t.Fatal("ExemptStagingQuota 应透传底层")
	}
	o.WithStagingQuota(nil)
	if rec.withQuotaHits != 1 {
		t.Fatalf("WithStagingQuota 应转发到底层，got %d", rec.withQuotaHits)
	}
}

// TestOwnerFS_ErrorMessages 锁定越权/非法键的错误文案（运维按它定位；且必须 Is(fs.ErrNotExist)
// —— 对外表现为「不存在」，不泄露键是否真实存在）。
func TestOwnerFS_ErrorMessages(t *testing.T) {
	t.Parallel()
	o, _ := newOwnerView(t)
	_, err := o.Stat(context.Background(), "bob/user/a")
	if err == nil {
		t.Fatal("他人 owner 必须被拒绝")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("越权错误必须 Is(fs.ErrNotExist)，got %v", err)
	}
	if !strings.Contains(err.Error(), "越权") {
		t.Fatalf("错误文案应说明越权: %v", err)
	}

	_, err = o.Stat(context.Background(), "alice/not-a-bucket/a")
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("非保留桶必须按不存在拒绝，got %v", err)
	}
	if !strings.Contains(err.Error(), "非法") {
		t.Fatalf("错误文案应说明非法: %v", err)
	}
}

// TestApplyBackendSeals_UnwrapsAndWraps 锁定装配期封印注入：
// 已包过封印的后端**先解包再包**（避免 `sealBackend` 层层嵌套）；规则为空/null ⇒ 原样返回。
func TestApplyBackendSeals_UnwrapsAndWraps(t *testing.T) {
	t.Parallel()
	inner := fakeOwnerBackend{fs: syncpkg.NewLocalFS(t.TempDir(), nil)}

	if got := ApplyBackendSeals(nil, []storage.SealRule{{Path: "meta"}}); got != nil {
		t.Fatalf("nil 后端应返回 nil，got %T", got)
	}
	if got := ApplyBackendSeals(inner, nil); got != inner {
		t.Fatalf("空规则应原样返回，got %T", got)
	}

	once := ApplyBackendSeals(inner, []storage.SealRule{{Path: "meta"}})
	if _, ok := once.(*sealBackend); !ok {
		t.Fatalf("有规则时应包装为 sealBackend，got %T", once)
	}
	// 再包一次：必须仍是单层（先解包再包）—— 否则封判定会被重复执行。
	twice := ApplyBackendSeals(once, []storage.SealRule{{Path: "meta"}})
	sb, ok := twice.(*sealBackend)
	if !ok {
		t.Fatalf("二次包装应仍为 sealBackend，got %T", twice)
	}
	if _, nested := sb.ExternalBackend.(*sealBackend); nested {
		t.Fatal("不得层层嵌套 sealBackend（ApplyBackendSeals 应先解包）")
	}
}

// bareFS 只满足 `sync.FS` 接口，不实现任何可选能力（用于「未实现 ⇒ ErrUnsupported」断言）。
type bareFS struct{ syncpkg.FS }

// 编译期确认：ownerFS 仍声明这些能力（R21 断言在实现侧已有，这里再钉一次转发目标类型）。
var (
	_ capacity.TrueUsageReporter = (*ownerFS)(nil)
	_ syncpkg.SourceStatter      = (*ownerFS)(nil)
	_ syncpkg.RangeReader        = (*ownerFS)(nil)
)
