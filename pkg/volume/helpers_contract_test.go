// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volume_test

// helpers_contract_test.go —— `pkg/volume` 的**共享 helper 契约测试**（判据 27：测试归属看
// 它断言的是谁的实现）。
//
// 背景（2026-12-11 审计）：这些 helper 是「重复实现收敛」的产物（`extra.go` 收敛了 5 处
// `vcExtraBool` 副本、`RemoteAbs` 收敛 FTP/SFTP 两份、`privacy.go` 收敛「能否进共享缓存」
// 与「必须服务端转发」两份判据）—— 但它们的断言一直**散在调用方包**里：
//   - `pkg/server/backends/service_test.go` 的 `TestVCExtraBool`
//   - `cmd/sproxy/secret_register_test.go` 的内联断言
// 而 `ExtraStr` / `RemoteAbs` / `TypePrivate` 连调用方断言都没有。
//
// ⇒ 本文件把它们收归实现所属包，并补齐缺失的能力覆盖（含 nil map、类型不符、空段等边界）。

import (
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/volume"
)

// ── ExtraBool ────────────────────────────────────────────────────────────

// TestExtraBool 锁定布尔读取：缺省/nil map/类型不符 ⇒ false；仅字面 true 为 true。
func TestExtraBool(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		extra map[string]any
		key   string
		want  bool
	}{
		{"true", map[string]any{"k": true}, "k", true},
		{"false", map[string]any{"k": false}, "k", false},
		{"缺省键", map[string]any{}, "k", false},
		{"nil map", nil, "k", false},
		{"类型不符（字符串）", map[string]any{"k": "true"}, "k", false},
		{"类型不符（数字）", map[string]any{"k": 1}, "k", false},
	}
	for _, c := range cases {
		if got := volume.ExtraBool(c.extra, c.key); got != c.want {
			t.Errorf("%s: ExtraBool = %v，want %v", c.name, got, c.want)
		}
	}
}

// ── ExtraStr ─────────────────────────────────────────────────────────────

// TestExtraStr 锁定字符串读取：缺省/nil map/类型不符 ⇒ 空串；空串本身也返回空串。
func TestExtraStr(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		extra map[string]any
		want  string
	}{
		{"正常", map[string]any{"k": "v"}, "v"},
		{"空串", map[string]any{"k": ""}, ""},
		{"缺省键", map[string]any{}, ""},
		{"nil map", nil, ""},
		{"类型不符（bool）", map[string]any{"k": true}, ""},
		{"类型不符（数字）", map[string]any{"k": 42}, ""},
	}
	for _, c := range cases {
		if got := volume.ExtraStr(c.extra, "k"); got != c.want {
			t.Errorf("%s: ExtraStr = %q，want %q", c.name, got, c.want)
		}
	}
}

// ── ExtraStrings ─────────────────────────────────────────────────────────

// TestExtraStrings 锁定切片读取：**同时接受 `[]string` 与 `[]any`**（YAML/JSON 路径给出后者），
// 过滤空串与非字符串元素；缺省/类型不符 ⇒ nil（不是空切片）。
func TestExtraStrings(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		extra map[string]any
		want  []string
	}{
		{"[]string", map[string]any{"k": []string{"a", "b"}}, []string{"a", "b"}},
		{"[]string 过滤空串", map[string]any{"k": []string{"", "x", ""}}, []string{"x"}},
		{"[]any", map[string]any{"k": []any{"a", "b"}}, []string{"a", "b"}},
		{"[]any 过滤非字符串", map[string]any{"k": []any{"a", 1, true, "b"}}, []string{"a", "b"}},
		{"[]any 过滤空串", map[string]any{"k": []any{"", "x"}}, []string{"x"}},
		{"缺省键", map[string]any{}, nil},
		{"nil map", nil, nil},
		{"类型不符（字符串）", map[string]any{"k": "a,b"}, nil},
		{"空切片仍非 nil", map[string]any{"k": []string{}}, []string{}},
	}
	for _, c := range cases {
		got := volume.ExtraStrings(c.extra, "k")
		if c.want == nil {
			if got != nil {
				t.Errorf("%s: ExtraStrings = %v，want nil", c.name, got)
			}
			continue
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: ExtraStrings = %v，want %v", c.name, got, c.want)
			continue
		}
		for i := range c.want {
			if got[i] != c.want[i] {
				t.Errorf("%s: [%d] = %q，want %q", c.name, i, got[i], c.want[i])
			}
		}
	}
}

// ── RemoteAbs ────────────────────────────────────────────────────────────

// TestRemoteAbs 锁定「FS 相对路径 → 远端绝对路径」的四条边界
// （FTP 与 SFTP 此前各写一份，收敛后必须保持两者的既有边界语义）。
func TestRemoteAbs(t *testing.T) {
	t.Parallel()
	cases := []struct{ root, rel, want string }{
		{"root", "a/b", "/root/a/b"},
		{"root", "/a/b", "/root/a/b"}, // 前导斜杠被剥离，不产生双斜杠
		{"", "a/b", "/a/b"},           // root 为空 ⇒ 相对根
		{"root", "", "/root"},         // rel 为空 ⇒ 根自身（无尾斜杠）
		{"", "", "/"},
	}
	for _, c := range cases {
		if got := volume.RemoteAbs(c.root, c.rel); got != c.want {
			t.Errorf("RemoteAbs(%q,%q) = %q，want %q", c.root, c.rel, got, c.want)
		}
	}
}

// ── TypePrivate ──────────────────────────────────────────────────────────

// TestTypePrivate 锁定「卷内容是否私有（必须服务端读取/转发）」：
// `secretdata` **恒私有**（存储层是密文，即使声明 direct_link 也不能直链）；
// 其它类型由 `directLink` 决定（默认私有）。
//
// 这条判据同时决定「能否进共享缓存」与「下载是否服务端转发」——两处结论方向相反的话
// 就是安全缺陷（收敛前正是两份实现）。
func TestTypePrivate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		typ        string
		directLink bool
		want       bool
	}{
		{volume.TypeSecretdata, false, true},
		{volume.TypeSecretdata, true, true}, // 密文卷即使声明直链也私有
		{volume.TypeLocal, false, true},
		{volume.TypeLocal, true, false},
		{"baidupcs", false, true},
		{"baidupcs", true, false},
	}
	for _, c := range cases {
		if got := volume.TypePrivate(c.typ, c.directLink); got != c.want {
			t.Errorf("TypePrivate(%q, directLink=%v) = %v，want %v", c.typ, c.directLink, got, c.want)
		}
	}
}

// ── Volume.MirrorTarget(s) ───────────────────────────────────────────────

// TestVolumeMirrorTargets 锁定镜像目标解析：**外部卷恒空**（镜像只支持本地卷→本地卷）；
// 多副本 `Mirrors` 优先于单目标 `MirrorOf`。
func TestVolumeMirrorTargets(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		vol  volume.Volume
		want []string
	}{
		{"本地卷 Mirrors 优先", volume.Volume{Type: volume.TypeLocal, Mirrors: []string{"a", "b"}, MirrorOf: "c"}, []string{"a", "b"}},
		{"本地卷仅 MirrorOf", volume.Volume{Type: volume.TypeLocal, MirrorOf: "c"}, []string{"c"}},
		{"零值 Type 视为本地", volume.Volume{MirrorOf: "c"}, []string{"c"}},
		{"外部卷恒空", volume.Volume{Type: "baidupcs", Mirrors: []string{"a"}, MirrorOf: "c"}, nil},
		{"无镜像", volume.Volume{Type: volume.TypeLocal}, nil},
	}
	for _, c := range cases {
		got := c.vol.MirrorTargets()
		if c.want == nil {
			if got != nil {
				t.Errorf("%s: MirrorTargets = %v，want nil", c.name, got)
			}
		} else if len(got) != len(c.want) || got[0] != c.want[0] {
			t.Errorf("%s: MirrorTargets = %v，want %v", c.name, got, c.want)
		}
		if (len(c.want) == 0) && c.vol.MirrorTarget() != "" && c.vol.Type != volume.TypeLocal {
			// 外部卷的 MirrorTarget 也必须是空串（与 MirrorTargets 同口径）。
			t.Errorf("%s: 外部卷 MirrorTarget = %q，want 空", c.name, c.vol.MirrorTarget())
		}
	}
	// 本地卷的 MirrorTarget 单独断言（= MirrorOf，不受 Mirrors 影响）。
	if got := (volume.Volume{Type: volume.TypeLocal, MirrorOf: "c", Mirrors: []string{"a"}}).MirrorTarget(); got != "c" {
		t.Fatalf("本地卷 MirrorTarget = %q，want c", got)
	}
}

// ── Retention.Enabled ────────────────────────────────────────────────────

// TestRetentionEnabled 锁定：任一维度 TTL > 0 即启用；全 0 / 零值 ⇒ 未启用。
func TestRetentionEnabled(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		r    volume.Retention
		want bool
	}{
		{"零值", volume.Retention{}, false},
		{"版本 TTL", volume.Retention{VersionTTL: time.Hour}, true},
		{"分享 TTL", volume.Retention{ShareTTL: time.Hour}, true},
		{"审计 TTL", volume.Retention{AuditTTL: time.Hour}, true},
		{"仅 GCInterval 不算启用", volume.Retention{GCInterval: time.Hour}, false},
	}
	for _, c := range cases {
		if got := c.r.Enabled(); got != c.want {
			t.Errorf("%s: Enabled = %v，want %v", c.name, got, c.want)
		}
	}
}
