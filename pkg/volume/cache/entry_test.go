// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cache_test

import (
	"os"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

func TestEntryRef_LocalName(t *testing.T) {
	t.Parallel()
	whole := cache.EntryRef{Owner: "alice", Volume: "cloud", Path: "alice/user/docs/a.txt"}
	if got := whole.LocalName(); got != "cloud/alice/user/docs/a.txt" {
		t.Fatalf("whole name = %q", got)
	}
	part := whole
	part.Part = &cache.Part{Window: 3, Off: 4 << 20, End: 5 << 20}
	if got := part.LocalName(); got != ".sproxy-parts/cloud/alice/user/docs/a.txt.W3.4194304-5242880" {
		t.Fatalf("part name = %q", got)
	}
}

func TestEntryRef_Validate(t *testing.T) {
	t.Parallel()
	bad := []string{"../x", "/abs", "a/../../b", "a:b", "CON", "a/ ", ""}
	for _, p := range bad {
		if err := (cache.EntryRef{Owner: "o", Volume: "v", Path: p}).Validate(); err == nil {
			t.Errorf("path %q should be rejected", p)
		}
	}
}

// TestEntryRef_Validate_AcceptsLegalPaths 锁定合法路径不被误拒——否则「恒返回错误」的
// Validate 也能通过上面的拒绝用例（变异命中验证）。
func TestEntryRef_Validate_AcceptsLegalPaths(t *testing.T) {
	t.Parallel()
	good := []string{
		"o/user/a.txt",
		"o/user/docs/nested/a.txt",
		"o/user/.hidden",
		"o/user/a b.txt",
		// 保留前缀只在段首生效：普通文件名中包含 ".sproxy-" 中缀不受影响。
		"o/user/a.sproxy-part.bin",
	}
	for _, p := range good {
		if err := (cache.EntryRef{Owner: "o", Volume: "v", Path: p}).Validate(); err != nil {
			t.Errorf("path %q should be accepted, got %v", p, err)
		}
	}
}

// TestEntryRef_Validate_RejectsEmptyOrUnsafeOwnerVolume 锁定 Owner/Volume 也是单段安全名。
func TestEntryRef_Validate_RejectsEmptyOrUnsafeOwnerVolume(t *testing.T) {
	t.Parallel()
	cases := []cache.EntryRef{
		{Owner: "", Volume: "v", Path: "o/user/a"},
		{Owner: "..", Volume: "v", Path: "o/user/a"},
		{Owner: "o", Volume: "", Path: "o/user/a"},
		{Owner: "o", Volume: "a/b", Path: "o/user/a"},
		{Owner: "o", Volume: "NUL", Path: "o/user/a"},
	}
	for _, ref := range cases {
		if err := ref.Validate(); err == nil {
			t.Errorf("ref %+v should be rejected", ref)
		}
	}
}

// TestEntryRef_Validate_RejectsReservedOwnerOrVolume 锁定 Owner/Volume 也不得命中缓存保留
// 前缀：物理名以卷名为首段（`.sproxy-parts/<卷名>/...`），卷名为 `.sproxy-parts` 会别名到
// 内部命名空间（缓存投毒/串卷）。
func TestEntryRef_Validate_RejectsReservedOwnerOrVolume(t *testing.T) {
	t.Parallel()
	cases := []cache.EntryRef{
		{Owner: "o", Volume: ".sproxy-parts", Path: "o/user/a"},
		{Owner: "o", Volume: ".sproxy-staging", Path: "o/user/a"},
		{Owner: "o", Volume: ".SPROXY-PARTS", Path: "o/user/a"},
		{Owner: "o", Volume: ".sproxy-other", Path: "o/user/a"},
		{Owner: ".sproxy-parts", Volume: "v", Path: "o/user/a"},
		{Owner: ".SPROXY-STAGING", Volume: "v", Path: "o/user/a"},
	}
	for _, ref := range cases {
		if err := ref.Validate(); err == nil {
			t.Errorf("ref %+v should be rejected (reserved prefix in owner/volume)", ref)
		}
	}
	ok := cache.EntryRef{Owner: "o", Volume: "v.sproxy-x", Path: "o/user/a"}
	if err := ok.Validate(); err != nil {
		t.Errorf("reserved prefix only rejects at segment start, got %v", err)
	}
}

// TestEntryRef_Validate_RejectsBadPart 锁定部分条目的位点必须非负且 End>Off（End 为开区间）。
func TestEntryRef_Validate_RejectsBadPart(t *testing.T) {
	t.Parallel()
	base := cache.EntryRef{Owner: "o", Volume: "v", Path: "o/user/a"}
	for _, part := range []*cache.Part{
		{Window: -1, Off: 0, End: 1},
		{Window: 0, Off: -1, End: 1},
		{Window: 0, Off: 1, End: 1},
		{Window: 0, Off: 2, End: 1},
	} {
		ref := base
		ref.Part = part
		if err := ref.Validate(); err == nil {
			t.Errorf("part %+v should be rejected", *part)
		}
	}
	ok := base
	ok.Part = &cache.Part{Window: 0, Off: 0, End: 1}
	if err := ok.Validate(); err != nil {
		t.Errorf("legal part rejected: %v", err)
	}
}

func TestEntryRef_Validate_RejectsUnsafePathSegments(t *testing.T) {
	t.Parallel()
	bad := []string{
		"o//user/a",                          // 空段
		"o/user/a/",                          // 尾随分隔符 ⇒ 空段
		"o/user/CON.txt",                     // Windows 保留名（基名判定）
		"o/user/a.",                          // 尾随点
		"o/user/a ",                          // 尾随空格
		"o/user/a\x00b",                      // 控制字符
		"o/user/" + strings.Repeat("x", 256), // 段长度 > 255
		".sproxy-parts/o/user/a",             // 保留命名空间（部分条目根目录）
		".sproxy-staging/o/user/a",           // 保留命名空间（staging）
		".sproxy-part.x/o/user/a",            // 保留前缀的其它形态
		"o/.sproxy-parts/a",                  // 非首段同样拒绝
		".SPROXY-PARTS/o/user/a",             // 大小写不敏感别名
	}
	for _, p := range bad {
		if err := (cache.EntryRef{Owner: "o", Volume: "v", Path: p}).Validate(); err == nil {
			t.Errorf("path %q should be rejected", p)
		}
	}
}

func TestConflictsCaseInsensitive(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		names []string
		want  string
		hit   bool
	}{
		{"空列表", nil, "", false},
		{"无冲突", []string{"a.txt", "b.txt", "dir/c.txt"}, "", false},
		{"大小写冲突", []string{"a.txt", "B.txt", "A.TXT"}, "A.TXT", true},
		{"完全相同也算冲突", []string{"a.txt", "a.txt"}, "a.txt", true},
		{"目录段同样适用", []string{"alice/user/a", "Alice/user/a"}, "Alice/user/a", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, hit := cache.ConflictsCaseInsensitive(tc.names)
			if got != tc.want || hit != tc.hit {
				t.Errorf("ConflictsCaseInsensitive(%v) = (%q,%v), want (%q,%v)", tc.names, got, hit, tc.want, tc.hit)
			}
		})
	}
}

// TestStateValuesAreStable 锁定三种持久状态的**字面值**。
//
// 这些字符串会落进状态库（`state` 字段）与 HTTP API（`/api/cache/**` 的 `state`、
// `states` 分桶 key），改动即破坏存量状态库与前端。2026-12-03 已把 `local_only` 更名为
// `awaiting_upload`（字面歧义：它专指「远端写入失败后的唯一本地副本」，不是「只在本地有」），
// 本条测试防止有人再改回去或引入第三个名字。
func TestStateValuesAreStable(t *testing.T) {
	t.Parallel()
	if got := string(cache.StateClean); got != "clean" {
		t.Fatalf("StateClean = %q", got)
	}
	if got := string(cache.StateAwaitingUpload); got != "awaiting_upload" {
		t.Fatalf("StateAwaitingUpload = %q（旧名 local_only 已废弃）", got)
	}
	if got := string(cache.StateUnverified); got != "unverified" {
		t.Fatalf("StateUnverified = %q", got)
	}
}

// TestNoLegacyStateLiteralInSource 扫描本包源码，断言**不再出现旧状态字面量** `"local_only"`。
//
// 为什么要门禁：状态值是持久化 + API 契约。改名后若某处仍写旧字面量（例如某个 switch 的
// 分支、某条日志、某个测试夹具），会出现「同一语义两个名字」⇒ 旧值条目被判未知状态
// （`validState` 拒绝提交流转）或 UI 显示原始英文键。用源码扫描比逐处审查更可靠。
func TestNoLegacyStateLiteralInSource(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	legacy := `"` + "local" + `_only"`
	var offenders []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		// 本测试自身会写出该字面量，跳过（否则自指）。
		if strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, rerr := os.ReadFile(e.Name())
		if rerr != nil {
			t.Fatalf("ReadFile %s: %v", e.Name(), rerr)
		}
		if strings.Contains(string(b), legacy) {
			offenders = append(offenders, e.Name())
		}
	}
	if len(offenders) > 0 {
		t.Fatalf("生产源码中仍出现旧状态字面量 %s：%v", legacy, offenders)
	}
}

// TestValidState_ClosedSet 锁定状态闭集与错误文案同源（合法值只在这里定义一次）。
func TestValidState_ClosedSet(t *testing.T) {
	t.Parallel()
	for _, ok := range []string{"", "awaiting_upload", "unverified", "clean"} {
		if !cache.ValidState(ok) {
			t.Fatalf("ValidState(%q) = false，want true", ok)
		}
	}
	for _, bad := range []string{"local_only", "Any", "CLEAN", "unknown"} {
		if cache.ValidState(bad) {
			t.Fatalf("ValidState(%q) = true，want false（旧名 local_only 也不得通过）", bad)
		}
	}
	// 错误文案必须列出全部合法值（含新名、不含旧名）。
	list := cache.ValidStateList()
	for _, want := range []string{"awaiting_upload", "unverified", "clean"} {
		if !strings.Contains(list, want) {
			t.Fatalf("ValidStateList()=%q 缺少 %q", list, want)
		}
	}
	if strings.Contains(list, "local_only") {
		t.Fatalf("ValidStateList()=%q 不得包含旧名 local_only", list)
	}
}
