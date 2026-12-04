// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// TestBuildCachePoolCreateReq_Validation 锁定 CLI 侧前置校验（与服务端同一套规则）。
//
// 为什么 CLI 要重复校验：服务端确实 fail-closed（400/403/409），但终端没有 Web UI 的 banner，
// 往返一次错误提示更容易被忽略；而且「相对路径/非法池名」是纯本地可判的。
func TestBuildCachePoolCreateReq_Validation(t *testing.T) {
	t.Parallel()
	base := []string{"/var/cache/sproxy"}

	if _, err := buildCachePoolCreateReq("", base, 0, "", "", "", 0, 0); err == nil {
		t.Fatal("空池名必须拒绝")
	}
	for _, bad := range []string{"a b", "-x", ".x", "a/b"} {
		if _, err := buildCachePoolCreateReq(bad, base, 0, "", "", "", 0, 0); err == nil {
			t.Fatalf("非法池名 %q 必须拒绝", bad)
		}
	}
	if _, err := buildCachePoolCreateReq("p", nil, 0, "", "", "", 0, 0); err == nil {
		t.Fatal("必须至少一块盘")
	}
	if _, err := buildCachePoolCreateReq("p", []string{"rel/path"}, 0, "", "", "", 0, 0); err == nil {
		t.Fatal("相对路径必须拒绝")
	}
	if _, err := buildCachePoolCreateReq("p", base, -1, "", "", "", 0, 0); err == nil {
		t.Fatal("负容量必须拒绝")
	}
	if _, err := buildCachePoolCreateReq("p", base, 0, "bogus", "", "", 0, 0); err == nil {
		t.Fatal("非法 action 必须拒绝")
	}
	if _, err := buildCachePoolCreateReq("p", base, 0, "", "^s/", "bogus", 0, 0); err == nil {
		t.Fatal("非法 part 必须拒绝")
	}
	if _, err := buildCachePoolCreateReq("p", base, 0, "", "", "", 1.5, 0); err == nil {
		t.Fatal("watermark 必须 ∈ (0,1)")
	}
}

// TestBuildCachePoolCreateReq_Payload 锁定请求体字段名与单位换算（MiB → bytes）。
func TestBuildCachePoolCreateReq_Payload(t *testing.T) {
	t.Parallel()
	req, err := buildCachePoolCreateReq("mydisk-cipher",
		[]string{"/var/cache/a", `D:\cache`}, 512, "nocache", "^s/", "window", 0.75, 128)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(req.Storages) != 2 {
		t.Fatalf("多盘必须全部保留：%+v", req.Storages)
	}
	if req.Storages[0].MaxBytes != 512<<20 {
		t.Fatalf("max_bytes = %d，want %d", req.Storages[0].MaxBytes, 512<<20)
	}
	if req.DefaultAction != "nocache" || req.Watermark != 0.75 || req.MaxEntryBytes != 128<<20 {
		t.Fatalf("字段映射错误：%+v", req)
	}
	if len(req.Policy) != 1 || req.Policy[0].Match != "^s/" || req.Policy[0].Part != "window" {
		t.Fatalf("policy 映射错误：%+v", req.Policy)
	}
	// 无 --match ⇒ 不产生 policy（继承 default_action）。
	plain, err := buildCachePoolCreateReq("p", []string{"/c"}, 0, "", "", "", 0, 0)
	if err != nil {
		t.Fatalf("build plain: %v", err)
	}
	if len(plain.Policy) != 0 {
		t.Fatalf("无 match 不应产生 policy：%+v", plain.Policy)
	}
}

// TestRenderCachePools_PersistedHint 锁定「重启后是否还在」的结论（用户实测疑问的 CLI 面）。
func TestRenderCachePools_PersistedHint(t *testing.T) {
	t.Parallel()
	out := strings.Join(renderCachePools(cachePoolListResp{Pools: []cachePoolListItem{
		{Name: "ui-pool", Used: 1024, Capacity: 4096, Entries: 2, Hits: 3, Misses: 1,
			Config:   cachePoolListConfig{Persisted: "ui", DefaultAction: "nocache", PolicyRules: 1, PolicyMatch: []string{"^s/"}, Watermark: 0.75},
			Storages: []cachePoolListStorage{{Index: 0, Root: "/cache", Used: 1024, MaxBytes: 4096}}},
		{Name: "yaml-pool", Config: cachePoolListConfig{Persisted: "yaml"}},
	}}), "\n")
	for _, want := range []string{
		"ui-pool", "75.0%", "重启自动恢复", "nocache", "1 rules ^s/", "wm 0.75", "#0 /cache",
		"配置文件声明", "不可经 API/CLI 删除",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q:\n%s", want, out)
		}
	}
	// 空池列表 ⇒ 给出可操作提示（而不是空白）。
	if got := strings.Join(renderCachePools(cachePoolListResp{}), ""); !strings.Contains(got, "pool-create") {
		t.Fatalf("空列表应提示如何建池：%s", got)
	}
}

// TestCachePoolNameOK / TestIsAbsPath 锁定两个纯判据的边界。
func TestCachePoolNameOK(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"p", "mydisk-cipher", "a.b_c", "P1"} {
		if !cachePoolNameOK(ok) {
			t.Fatalf("%q 应合法", ok)
		}
	}
	for _, bad := range []string{"", "-p", ".p", "a b", "a/b", "池"} {
		if cachePoolNameOK(bad) {
			t.Fatalf("%q 应非法", bad)
		}
	}
}

func TestIsAbsPath(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"/var", `C:\cache`, "C:/cache", `\\srv\share`} {
		if !isAbsPath(ok) {
			t.Fatalf("%q 应判为绝对路径", ok)
		}
	}
	for _, bad := range []string{"rel", "./x", "..", "", "C:", `\srv`} {
		if isAbsPath(bad) {
			t.Fatalf("%q 应判为非绝对路径", bad)
		}
	}
}

// TestRenderPoolVolumes 锁定「谁在用 / 能不能删」的 CLI 提示（与 UI 同一口径）。
func TestRenderPoolVolumes(t *testing.T) {
	t.Parallel()
	if got := renderPoolVolumes(nil); got != "未被任何卷引用（可安全删除）" {
		t.Fatalf("空引用提示 = %q", got)
	}
	if got := renderPoolVolumes([]string{"ext", "v2"}); got != "被 2 个卷使用：ext, v2" {
		t.Fatalf("多卷提示 = %q", got)
	}
	// 池列表必须真的渲染这一行（防止字段解析了却不展示）。
	out := strings.Join(renderCachePools(cachePoolListResp{Pools: []cachePoolListItem{
		{Name: "p", Volumes: []string{"ext"}},
	}}), "\n")
	if !strings.Contains(out, "被 1 个卷使用：ext") {
		t.Fatalf("列表缺少使用卷行：\n%s", out)
	}
}

// TestRenderCachePools_ShowsDisabled 锁定「配置了但装配失败的池」必须出现在列表里。
//
// 缺陷面：`openCachePool` 重建失败返回 `(nil,nil)`，池既不在 `w.pools` 也不在响应里 ⇒
// CLI 输出「没有缓存池」，而配置里明明写着。运维只能翻（可能已轮转的）启动日志。
func TestRenderCachePools_ShowsDisabled(t *testing.T) {
	t.Parallel()
	out := strings.Join(renderCachePools(cachePoolListResp{
		Disabled: []cachePoolDisabled{{Name: "broken", Reason: "启动重建失败：状态库损坏"}},
	}), "\n")
	if !strings.Contains(out, "broken：（已禁用，未生效）") ||
		!strings.Contains(out, "状态库损坏") {
		t.Fatalf("应报出被禁用的池与原因：\n%s", out)
	}
	// 只有禁用池时不能说「没有缓存池」（那与配置自相矛盾）。
	if strings.Contains(out, "没有缓存池") {
		t.Fatalf("有禁用池时不得输出「没有缓存池」：\n%s", out)
	}
	// 正常池与禁用池共存时两者都要显示。
	mixed := strings.Join(renderCachePools(cachePoolListResp{
		Pools:    []cachePoolListItem{{Name: "ok"}},
		Disabled: []cachePoolDisabled{{Name: "broken", Reason: "x"}},
	}), "\n")
	if !strings.Contains(mixed, "ok：") || !strings.Contains(mixed, "broken：") {
		t.Fatalf("共存时应都显示：\n%s", mixed)
	}
}

// TestRenderPoolCreateNextStep 锁定建池后的「下一步」提示必须准确。
//
// 缺陷面：旧提示说「或用 Web UI 的卷设置启用缓存」—— 但卷设置**只能开关缓存**，不能选/换池
// （`cacheRuntimeOverride` 只有 `enabled`；池是 `extra.cache.pool` 静态声明，改动需重启）。
// 照提示去 UI 的用户会找不到入口。提示必须给出可直接粘贴的 YAML 片段。
func TestRenderPoolCreateNextStep(t *testing.T) {
	t.Parallel()
	lines := renderPoolCreateNextStep("mydisk-cipher")
	joined := strings.Join(lines, "\n")
	if strings.Contains(joined, "用 Web UI 的卷设置") && !strings.Contains(joined, "不能改池") {
		t.Fatalf("不得把「启用缓存」当成「选池」，需说明 UI 不能改池：\n%s", joined)
	}
	for _, want := range []string{"extra:", "cache:", "pool: mydisk-cipher", "重启"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("提示缺少 %q：\n%s", want, joined)
		}
	}
}
