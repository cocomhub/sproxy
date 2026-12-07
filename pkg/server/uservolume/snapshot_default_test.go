// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uservolume

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/secretdata"
)

// --- TargetOfExtra / EnsureDefaultSecretSnapshotPath ---

// TestTargetOfExtra 锁定 extra.target 读取：无/非字符串 ⇒ 空（不 panic、不强转）。
//
// 判据：配置值类型错误必须退化为「未配置」，不能把 `fmt.Sprint(v)` 当字符串用
// （会把 map/slice 变成无意义路径）。
func TestTargetOfExtra(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		extra map[string]any
		want  string
	}{
		{"nil extra", nil, ""},
		{"key 缺失", map[string]any{"a": "b"}, ""},
		{"字符串", map[string]any{"target": "mydisk/s"}, "mydisk/s"},
		{"空串", map[string]any{"target": ""}, ""},
		{"非字符串（数字）", map[string]any{"target": 42}, ""},
		{"非字符串（map）", map[string]any{"target": map[string]any{"x": 1}}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := TargetOfExtra(c.extra); got != c.want {
				t.Fatalf("TargetOfExtra = %q, want %q", got, c.want)
			}
		})
	}
}

// TestEnsureDefaultSecretSnapshotPath_OnlyLocalSecretdata 锁定补默认快照路径的**三重门控**。
//
// 判据（安全/正确性）：快照只在「secretdata + 本地 target」时补 ——
// 远端卷可能被带外改写 ⇒ 快照会陈旧（宁可不给，也不给一个会骗人的索引）。
func TestEnsureDefaultSecretSnapshotPath_OnlyLocalSecretdata(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		typ         string
		localTarget bool
		wantSet     bool
	}{
		{"secretdata + 本地 ⇒ 补", volume.TypeSecretdata, true, true},
		{"secretdata + 远端 ⇒ 不补", volume.TypeSecretdata, false, false},
		{"非 secretdata ⇒ 不补", "webdav", true, false},
		{"非 secretdata + 远端 ⇒ 不补", "webdav", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := EnsureDefaultSecretSnapshotPath("/root", "alice", "uv-a", c.typ, nil, c.localTarget)
			_, has := got["index_snapshot_path"]
			if has != c.wantSet {
				t.Fatalf("补快照路径 = %v, want %v (extra=%v)", has, c.wantSet, got)
			}
			if c.wantSet {
				want := secretdata.DefaultIndexSnapshotPath("/root", "alice", "uv-a")
				if v, _ := got["index_snapshot_path"].(string); v != want {
					t.Fatalf("快照路径 = %q, want %q（必须走 secretdata 唯一实现）", v, want)
				}
			}
		})
	}
}

// TestEnsureDefaultSecretSnapshotPath_KeepsExisting 锁定已配置 ⇒ 原样返回（不覆盖用户值）。
//
// 判据：显式配置优先于默认推导 —— 覆盖会让运维的定制路径每次启动被抹掉。
func TestEnsureDefaultSecretSnapshotPath_KeepsExisting(t *testing.T) {
	t.Parallel()
	in := map[string]any{"index_snapshot_path": "/custom/path.json", "other": "keep"}
	got := EnsureDefaultSecretSnapshotPath("/root", "alice", "uv-a", volume.TypeSecretdata, in, true)
	if v, _ := got["index_snapshot_path"].(string); v != "/custom/path.json" {
		t.Fatalf("已配置路径被覆盖为 %q", v)
	}
	if got["other"] != "keep" {
		t.Fatal("其它键不得被丢弃")
	}
	// 显式空串 ⇒ 视为未配置（补默认）；这是「空=未设置」的口径。
	empty := map[string]any{"index_snapshot_path": ""}
	if v, _ := EnsureDefaultSecretSnapshotPath("/r", "o", "n", volume.TypeSecretdata, empty, true)["index_snapshot_path"].(string); v == "" {
		t.Fatal("显式空串应按「未配置」补默认")
	}
}

// TestEnsureDefaultSecretSnapshotPath_DoesNotMutateCallerMapOnNoop 锁定不补时不改调用方 map。
func TestEnsureDefaultSecretSnapshotPath_DoesNotMutateCallerMapOnNoop(t *testing.T) {
	t.Parallel()
	in := map[string]any{"a": "b"}
	got := EnsureDefaultSecretSnapshotPath("/root", "alice", "uv-a", "webdav", in, true)
	if len(got) != 1 {
		t.Fatalf("非目标卷不得改动 extra, got %v", got)
	}
	if got["a"] != "b" {
		t.Fatal("原有键被改")
	}
}

func TestRemoveDefaultSecretSnapshot_RemovesInjectedPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	p := secretdata.DefaultIndexSnapshotPath(root, "alice", "uv-a")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("snap"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveDefaultSecretSnapshot(root, "alice", "uv-a", volume.TypeSecretdata, nil, true); err != nil {
		t.Fatalf("RemoveDefaultSecretSnapshot: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("默认快照应被删除，stat err=%v", err)
	}
	// 幂等：不存在 ⇒ nil。
	if err := RemoveDefaultSecretSnapshot(root, "alice", "uv-a", volume.TypeSecretdata, nil, true); err != nil {
		t.Fatalf("重复删除应幂等: %v", err)
	}
}

func TestRemoveDefaultSecretSnapshot_KeepsExplicitPath(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	explicit := filepath.Join(root, "custom.snap")
	if err := os.WriteFile(explicit, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RemoveDefaultSecretSnapshot(root, "alice", "uv-a", volume.TypeSecretdata,
		map[string]any{"index_snapshot_path": explicit}, true); err != nil {
		t.Fatalf("RemoveDefaultSecretSnapshot: %v", err)
	}
	if _, err := os.Stat(explicit); err != nil {
		t.Fatalf("显式配置的快照不得删除: %v", err)
	}
}

func TestRemoveDefaultSecretSnapshot_RemoteAndNonSecretNoop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		typ   string
		local bool
	}{
		{volume.TypeSecretdata, false},
		{"webdav", true},
	} {
		root := t.TempDir()
		p := secretdata.DefaultIndexSnapshotPath(root, "alice", "uv-a")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("snap"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := RemoveDefaultSecretSnapshot(root, "alice", "uv-a", tc.typ, nil, tc.local); err != nil {
			t.Fatalf("RemoveDefaultSecretSnapshot(%s,%v): %v", tc.typ, tc.local, err)
		}
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("不适用卷不得删除快照: %v", err)
		}
	}
}

func TestStoreDelete_RemovesDefaultSnapshot(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := New(root)
	if err := s.Create("alice", Volume{Name: "uv-a", Type: volume.TypeSecretdata}); err != nil {
		t.Fatalf("Create: %v", err)
	}
	p := secretdata.DefaultIndexSnapshotPath(root, "alice", "uv-a")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("snap"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("alice", "uv-a"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatalf("Store.Delete 后默认快照应被回收，stat err=%v", err)
	}
}
