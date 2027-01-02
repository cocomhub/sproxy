// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package audit

// helpers_edges_test.go 补齐本轮发现的未覆盖分支（76.9%）：
//   - null-object 全家桶（`NullJournal` / `NullIndex` / `NullMetrics` / `NullNotifier`）
//     与 `systemClock`（此前 0 覆盖）：禁用剖面必须稳定 no-op，不得 panic；
//   - `RingIndex` 的 `Capacity` / `ApproxBytes`（0 覆盖）与 `approxEntryBytes` 的 Meta 分支；
//   - `ArchiveReport.String()`（0 覆盖）：日志摘要格式；
//   - `core.go` 的输入归一 helper：`asInt64` 全部数值类型 + 不可识别值（**不得静默写 0**）、
//     `applyEntryKV` 的 bytes/bw_bps 合法与非法分支、`putEntryMeta` 懒建 map、
//     `stepType`/`stepKind` 各前缀、`CapabilitySet.enabled` 未知类别默认放行；
//   - `Entry.isNoAudit` 与 `EntryFilter.matchIdentity` 的每个判定。

import (
	"encoding/json"
	"testing"
	"time"
)

// TestNullObjects_NoOps 锁定四个 null-object 与 systemClock：调用都不 panic 且返回零值。
func TestNullObjects_NoOps(t *testing.T) {
	t.Parallel()
	e := Entry{Action: "x"}

	var nj NullJournal
	if err := nj.Append(e); err != nil {
		t.Errorf("NullJournal.Append 应 nil，got %v", err)
	}
	if got, err := nj.Read(EntryFilter{}); got != nil || err != nil {
		t.Errorf("NullJournal.Read 应 (nil,nil)，got %v / %v", got, err)
	}
	if got, err := nj.Segments(); got != nil || err != nil {
		t.Errorf("NullJournal.Segments 应 (nil,nil)，got %v / %v", got, err)
	}
	if err := nj.Rotate("size"); err != nil {
		t.Errorf("NullJournal.Rotate 应 nil，got %v", err)
	}
	if err := nj.Rewrite(func(Entry) bool { return false }); err != nil {
		t.Errorf("NullJournal.Rewrite 应 nil，got %v", err)
	}
	if err := nj.Flush(); err != nil {
		t.Errorf("NullJournal.Flush 应 nil，got %v", err)
	}
	if err := nj.Close(); err != nil {
		t.Errorf("NullJournal.Close 应 nil，got %v", err)
	}

	var ni NullIndex
	ni.Add(e)
	if got := ni.Query(EntryFilter{}); got != nil {
		t.Errorf("NullIndex.Query 应 nil，got %v", got)
	}
	if ni.Len() != 0 || ni.ApproxBytes() != 0 {
		t.Errorf("NullIndex Len/ApproxBytes 应 0，got %d/%d", ni.Len(), ni.ApproxBytes())
	}
	if got := ni.Evict(1); got != nil {
		t.Errorf("NullIndex.Evict 应 nil，got %v", got)
	}
	if got := ni.Prune(func(Entry) bool { return true }); got != 0 {
		t.Errorf("NullIndex.Prune 应 0，got %d", got)
	}

	var nm NullMetrics
	nm.IncrDrop(1)
	nm.IncrEvict(1)
	nm.IncrWriteFailed()
	nm.IncrHookPanic()
	nm.IncrRotate("size") // 均不 panic 即通过

	NullNotifier{}.Notify(nil, e) //nolint:staticcheck // SA1012：null-object 必须容忍任何 ctx（含 nil）

	// systemClock：Now 非零；Since 用提交时间回落非负。
	var sc systemClock
	now := sc.Now()
	if now.IsZero() {
		t.Error("systemClock.Now 不得为零值")
	}
	if d := sc.Since(now); d < 0 {
		t.Errorf("systemClock.Since 返回负值: %v", d)
	}
}

// TestArchiveReport_String 锁定归档摘要格式（日志解析依赖固定字段名）。
func TestArchiveReport_String(t *testing.T) {
	t.Parallel()
	rep := ArchiveReport{Candidates: 3, Archived: 2, Kept: 1, Failed: 0}
	const want = "audit archive: candidates=3 archived=2 kept=1 failed=0"
	if got := rep.String(); got != want {
		t.Errorf("String() = %q，want %q", got, want)
	}
}

// TestRingIndex_CapacityBytesAndMetaEstimate 锁定 RingIndex 的边界：
// 负容量归一为 0（禁用）；Capacity/ApproxBytes 可读；approxEntryBytes 计入 Meta 的
// 字符串值长度与非字符串值的固定开销。
func TestRingIndex_CapacityBytesAndMetaEstimate(t *testing.T) {
	t.Parallel()
	neg := NewRingIndex(-5)
	if neg.Capacity() != 0 {
		t.Errorf("负容量应归一为 0，got %d", neg.Capacity())
	}
	neg.Add(Entry{Action: "x"}) // 容量 0 ⇒ 静默丢弃
	if neg.Len() != 0 || neg.ApproxBytes() != 0 {
		t.Errorf("容量 0 时不得入队: len=%d bytes=%d", neg.Len(), neg.ApproxBytes())
	}

	r := NewRingIndex(4)
	if r.Capacity() != 4 {
		t.Errorf("Capacity = %d，want 4", r.Capacity())
	}
	r.Add(Entry{Action: "a", Meta: map[string]any{"k": "vvv", "n": 42}})
	if r.Len() != 1 {
		t.Fatalf("Len = %d，want 1", r.Len())
	}
	if got := r.ApproxBytes(); got <= 160 {
		t.Errorf("ApproxBytes 应 > 基础开销 160（含 Meta），got %d", got)
	}
	// 直接核对 approxEntryBytes：Meta 字符串值按长度计、非字符串值按固定 16 计。
	base := Entry{}
	b0 := approxEntryBytes(base)
	bStr := approxEntryBytes(Entry{Meta: map[string]any{"k": "abcd"}})
	if bStr-b0 != int64(len("k")+len("abcd")) {
		t.Errorf("字符串 Meta 估算差 = %d，want %d", bStr-b0, len("k")+len("abcd"))
	}
	bNum := approxEntryBytes(Entry{Meta: map[string]any{"k": 7}})
	if bNum-b0 != int64(len("k")+16) {
		t.Errorf("非字符串 Meta 估算差 = %d，want %d", bNum-b0, len("k")+16)
	}
}

// TestAsInt64_AllNumericTypes 锁定 asInt64 覆盖全部数值类型与**不可识别值返回 false**
// （审计里 0 是有效语义 ⇒ 类型写错不得静默记 0）。
func TestAsInt64_AllNumericTypes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   any
		want int64
		ok   bool
	}{
		{"int", int(1), 1, true},
		{"int8", int8(2), 2, true},
		{"int16", int16(3), 3, true},
		{"int32", int32(4), 4, true},
		{"int64", int64(5), 5, true},
		{"uint", uint(6), 6, true},
		{"uint8", uint8(7), 7, true},
		{"uint16", uint16(8), 8, true},
		{"uint32", uint32(9), 9, true},
		{"uint64", uint64(10), 10, true},
		{"float32", float32(11), 11, true},
		{"float64", float64(12.9), 12, true},
		{"json.Number int", json.Number("13"), 13, true},
		{"json.Number float", json.Number("14.7"), 14, true},
		{"json.Number 非法", json.Number("not-a-number"), 0, false},
		{"string 不可识别", "42", 0, false},
		{"bool 不可识别", true, 0, false},
		{"nil 不可识别", nil, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := asInt64(tc.in)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("asInt64(%v) = (%d,%v)，want (%d,%v)", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestApplyEntryKV_And_PutEntryMeta 锁定旁路键值映射：
//   - bytes / bw_bps 数值直填字段；**非数值写入 Meta**（不静默记 0）；
//   - 其它键进 Meta；非字符串键跳过；末尾落单的键忽略；
//   - putEntryMeta 懒建 Meta map。
func TestApplyEntryKV_And_PutEntryMeta(t *testing.T) {
	t.Parallel()
	var e Entry
	// 带尾随落单键（奇数长度）——循环应安全忽略它。
	applyEntryKV(&e, []any{
		"bytes", 1024,
		"bw_bps", 2048,
		"other", "hello",
		123, "非字符串键应跳过",
		"trailing",
	})
	if e.Bytes != 1024 || e.BwBps != 2048 {
		t.Errorf("数值字段未填: bytes=%d bw=%d", e.Bytes, e.BwBps)
	}
	if e.Meta["other"] != "hello" {
		t.Errorf("其它键应进 Meta: %v", e.Meta)
	}
	if _, ok := e.Meta["123"]; ok {
		t.Error("非字符串键不得进 Meta")
	}
	if _, ok := e.Meta["trailing"]; ok {
		t.Error("落单的键不得进 Meta")
	}

	// 非数值的 bytes/bw_bps ⇒ 落 Meta（不写 0）。
	var e2 Entry
	applyEntryKV(&e2, []any{"bytes", "huge", "bw_bps", "fast"})
	if e2.Bytes != 0 || e2.BwBps != 0 {
		t.Errorf("非数值不得写入数值字段: %+v", e2)
	}
	if e2.Meta["bytes"] != "huge" || e2.Meta["bw_bps"] != "fast" {
		t.Errorf("非数值应进 Meta: %v", e2.Meta)
	}

	// putEntryMeta 懒建 map 且保留既有键。
	var e3 Entry
	putEntryMeta(&e3, "a", 1)
	putEntryMeta(&e3, "b", 2)
	if len(e3.Meta) != 2 || e3.Meta["a"] != 1 || e3.Meta["b"] != 2 {
		t.Errorf("putEntryMeta 不符: %v", e3.Meta)
	}
}

// TestStepTypeAndKind 锁定步骤名到类别/类型的推断（按 Type 过滤的查询依赖它）。
func TestStepTypeAndKind(t *testing.T) {
	t.Parallel()
	typeCases := []struct {
		step string
		want Type
	}{
		{"download.chunk", TypeDownload},
		{"transfer.save", TypeTransfer},
		{"encrypt.volume", TypeEncrypt},
		{"decrypt.volume", TypeEncrypt},
		{"resource.cpu", TypeResource},
		{"whatever", TypeLog},
	}
	for _, tc := range typeCases {
		if got := stepType(tc.step); got != tc.want {
			t.Errorf("stepType(%q) = %q，want %q", tc.step, got, tc.want)
		}
	}
	if got := stepKind("resource.mem"); got != KindResource {
		t.Errorf("resource 前缀应 KindResource，got %q", got)
	}
	if got := stepKind("download.chunk"); got != KindSpan {
		t.Errorf("非 resource 前缀应 KindSpan，got %q", got)
	}
}

// TestCapabilitySet_EnabledUnknownKindAllowed 锁定未知类别默认**放行**（调用方已显式构造
// Entry；门禁保证类别受控）。
func TestCapabilitySet_EnabledUnknownKindAllowed(t *testing.T) {
	t.Parallel()
	var c CapabilitySet // 全关
	if c.enabled(KindEvent) {
		t.Error("Compliance 关闭时 KindEvent 不应启用")
	}
	if !c.enabled(Kind("weird-unknown")) {
		t.Error("未知类别应保守放行（默认 true）")
	}
	// WAL / Spans / Resource 各自开关。
	c2 := CapabilitySet{Spans: true, WAL: true, Resource: true}
	for _, k := range []Kind{KindSpan, KindState, KindResource} {
		if !c2.enabled(k) {
			t.Errorf("%q 应启用", k)
		}
	}
}

// TestEntry_IsNoAudit 锁定防递归标记的三态：无键 / 非 bool 值 / false / true。
func TestEntry_IsNoAudit(t *testing.T) {
	t.Parallel()
	if (Entry{}).isNoAudit() {
		t.Error("无 Meta 不应判 true")
	}
	if (Entry{Meta: map[string]any{"no_audit": "yes"}}).isNoAudit() {
		t.Error("非 bool 值不应判 true")
	}
	if (Entry{Meta: map[string]any{"no_audit": false}}).isNoAudit() {
		t.Error("false 不应判 true")
	}
	if !(Entry{Meta: map[string]any{"no_audit": true}}).isNoAudit() {
		t.Error("true 必须判 true")
	}
}

// TestEntryFilter_MatchIdentityBranches 锁定身份类过滤的每个判定（任一不匹配即 false）。
func TestEntryFilter_MatchIdentityBranches(t *testing.T) {
	t.Parallel()
	e := Entry{Scope: "s1", Kind: KindEvent, Type: TypeLog, Level: LevelInfo, Dim: DimTask}
	if !(EntryFilter{}).matchIdentity(e) {
		t.Error("空过滤器应命中")
	}
	if !(EntryFilter{Scope: "s1", Kind: KindEvent, Type: TypeLog, Level: LevelInfo, Dim: DimTask}).matchIdentity(e) {
		t.Error("全匹配应命中")
	}
	bad := []EntryFilter{
		{Scope: "other"},
		{Kind: KindSpan},
		{Type: TypeDownload},
		{Level: LevelError},
		{Dim: "other-dim"},
	}
	for i, f := range bad {
		if f.matchIdentity(e) {
			t.Errorf("第 %d 个不匹配过滤器应返回 false: %+v", i, f)
		}
	}
}

// TestEntryFilter_MatchTime 锁定时间下界过滤：零值不过滤；Since 之后严格 after。
func TestEntryFilter_MatchTime(t *testing.T) {
	t.Parallel()
	now := time.Now()
	e := Entry{TS: now}
	if !(EntryFilter{}).Match(e) {
		t.Error("空过滤器（零值 Since）应命中")
	}
	if (EntryFilter{Since: now}).matchTime(e) {
		t.Error("TS 等于 Since 时应不命中（要求 strictly after）")
	}
	if !(EntryFilter{Since: now.Add(-time.Second)}).matchTime(e) {
		t.Error("TS 晚于 Since 应命中")
	}
}
