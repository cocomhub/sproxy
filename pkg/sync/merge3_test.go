// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

import (
	"bytes"
	"strings"
	"testing"
)

// TestMerge3_NoConflictOursUnchanged 一方未改 → 无冲突取 theirs。
func TestMerge3_NoConflictOursUnchanged(t *testing.T) {
	t.Parallel()
	base := []byte("line1\nline2\nline3\n")
	ours := []byte("line1\nline2\nline3\n") // ours 未改
	theirs := []byte("line1\nline2 modified\nline3\n")
	out, conflicted, hunks := Merge3(base, ours, theirs)
	if conflicted {
		t.Fatalf("ours 未改不应冲突, hunks=%+v", hunks)
	}
	if !bytes.Equal(out, theirs) {
		t.Fatalf("结果应取 theirs, got %q", out)
	}
	if len(hunks) != 0 {
		t.Fatalf("无冲突 hunk 应为空, got %+v", hunks)
	}
}

// TestMerge3_NoConflictTheirsUnchanged 一方未改 → 无冲突取 ours。
func TestMerge3_NoConflictTheirsUnchanged(t *testing.T) {
	t.Parallel()
	base := []byte("line1\nline2\nline3\n")
	theirs := []byte("line1\nline2\nline3\n")
	ours := []byte("line1\nOURS\nline3\n")
	out, conflicted, _ := Merge3(base, ours, theirs)
	if conflicted {
		t.Fatalf("theirs 未改不应冲突")
	}
	if !bytes.Equal(out, ours) {
		t.Fatalf("结果应取 ours, got %q", out)
	}
}

// TestMerge3_NonOverlappingMerge 非重叠修改自动合并。
func TestMerge3_NonOverlappingMerge(t *testing.T) {
	t.Parallel()
	base := []byte("a\nb\nc\n")
	ours := []byte("A\nb\nc\n")
	theirs := []byte("a\nB\nc\n")
	out, conflicted, hunks := Merge3(base, ours, theirs)
	if conflicted {
		t.Fatalf("非重叠修改不应冲突, hunks=%+v", hunks)
	}
	want := "A\nB\nc\n"
	if string(out) != want {
		t.Fatalf("非重叠合并 = %q, want %q", out, want)
	}
	if len(hunks) != 0 {
		t.Fatalf("无冲突 hunks 应为空")
	}
}

// TestMerge3_OverlappingConflict 重叠修改 → 冲突标记 + hunk 明细。
func TestMerge3_OverlappingConflict(t *testing.T) {
	t.Parallel()
	base := []byte("a\nb\nc\n")
	ours := []byte("a\nOURS\nc\n")
	theirs := []byte("a\nTHEIRS\nc\n")
	out, conflicted, hunks := Merge3(base, ours, theirs)
	if !conflicted {
		t.Fatalf("重叠修改应冲突")
	}
	if len(hunks) != 1 {
		t.Fatalf("应 1 个冲突 hunk, got %+v", hunks)
	}
	h := hunks[0]
	if strings.Join(h.Ours, "\n") != "OURS" {
		t.Fatalf("hunk.Ours = %v, want [OURS]", h.Ours)
	}
	if strings.Join(h.Theirs, "\n") != "THEIRS" {
		t.Fatalf("hunk.Theirs = %v, want [THEIRS]", h.Theirs)
	}
	if !strings.Contains(string(out), "<<<<<<<") || !strings.Contains(string(out), ">>>>>>>") {
		t.Fatalf("冲突结果应含标记, got %q", out)
	}
}

// TestMerge3_EmptyBase 空 base：双方都新增 → 无冲突全并。
func TestMerge3_EmptyBase(t *testing.T) {
	t.Parallel()
	base := []byte{}
	ours := []byte("a\nb\n")
	theirs := []byte("a\nc\n")
	out, conflicted, _ := Merge3(base, ours, theirs)
	if conflicted {
		t.Fatalf("空 base 双方新增不应冲突")
	}
	if !strings.Contains(string(out), "b") || !strings.Contains(string(out), "c") {
		t.Fatalf("空 base 合并应含双方新增, got %q", out)
	}
}

// TestMerge3_CRLFLineEndings 行尾差异（CRLF vs LF）按行归一处理不报错。
func TestMerge3_CRLFLineEndings(t *testing.T) {
	t.Parallel()
	base := []byte("a\r\nb\r\nc\r\n")
	ours := []byte("a\r\nOURS\r\nc\r\n")
	theirs := []byte("a\r\nb\r\nc\r\n")
	out, conflicted, _ := Merge3(base, ours, theirs)
	if conflicted {
		t.Fatalf("theirs 未改不应冲突")
	}
	// Merge3 统一归一 \r\n → \n 输出（行级合并语义）；断言比较归一后的 ours。
	want := bytes.ReplaceAll(ours, []byte("\r\n"), []byte("\n"))
	if !bytes.Equal(out, want) {
		t.Fatalf("CRLF 结果应取 ours, got %q", out)
	}
}

// TestMerge3_IdenticalAll 三方相同 → 无冲突原样返回。
func TestMerge3_IdenticalAll(t *testing.T) {
	t.Parallel()
	base := []byte("x\ny\n")
	out, conflicted, hunks := Merge3(base, base, base)
	if conflicted || len(hunks) != 0 {
		t.Fatalf("三方相同不应冲突")
	}
	if !bytes.Equal(out, base) {
		t.Fatalf("三方相同结果应不变")
	}
}

// TestMerge3_DecideBranches 表驱动钉住 merge3 决策矩阵的每条分支（decide/decideNeither
// 此前仅「单方未改」两类被覆盖，其余分支 45~54%）：
// 单方保留+对方插入 / 单方保留+对方删改 / 双方删/改（含相同修改与不同修改）
// / 双方同位置插入（拼接不冲突）。
func TestMerge3_DecideBranches(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		base       string
		ours       string
		theirs     string
		want       string
		conflicted bool
	}{
		{
			name: "ours保留+theirs在行前插入",
			base: "a\nb\nc\n", ours: "a\nb\nc\n", theirs: "a\nX\nb\nc\n",
			want: "a\nX\nb\nc\n",
		},
		{
			name: "theirs保留+ours在行前插入",
			base: "a\nb\nc\n", ours: "a\nY\nb\nc\n", theirs: "a\nb\nc\n",
			want: "a\nY\nb\nc\n",
		},
		{
			name: "双方同位置各插入一段（拼接不冲突）",
			base: "a\nb\nc\n", ours: "a\nX\nb\nc\n", theirs: "a\nY\nb\nc\n",
			want: "a\nX\nY\nb\nc\n",
		},
		{
			name: "ours保留+theirs删除该行（取保留方）",
			base: "a\nb\nc\n", ours: "a\nb\nc\n", theirs: "a\nc\n",
			want: "a\nb\nc\n",
		},
		{
			name: "ours保留+theirs修改该行（取修改方）",
			base: "a\nb\nc\n", ours: "a\nb\nc\n", theirs: "a\nB-theirs\nc\n",
			want: "a\nB-theirs\nc\n",
		},
		{
			name: "theirs保留+ours删除该行（取保留方）",
			base: "a\nb\nc\n", ours: "a\nc\n", theirs: "a\nb\nc\n",
			want: "a\nb\nc\n",
		},
		{
			name: "theirs保留+ours修改该行（取修改方）",
			base: "a\nb\nc\n", ours: "a\nB-ours\nc\n", theirs: "a\nb\nc\n",
			want: "a\nB-ours\nc\n",
		},
		{
			name: "双方都删除该行（不输出）",
			base: "a\nb\nc\n", ours: "a\nc\n", theirs: "a\nc\n",
			want: "a\nc\n",
		},
		{
			name: "ours删除+theirs修改（取修改方）",
			base: "a\nb\nc\n", ours: "a\nc\n", theirs: "a\nB-theirs\nc\n",
			want: "a\nB-theirs\nc\n",
		},
		{
			name: "theirs删除+ours修改（取修改方）",
			base: "a\nb\nc\n", ours: "a\nB-ours\nc\n", theirs: "a\nc\n",
			want: "a\nB-ours\nc\n",
		},
		{
			name: "双方改成相同内容（输出一份，不冲突）",
			base: "a\nb\nc\n", ours: "a\nSAME\nc\n", theirs: "a\nSAME\nc\n",
			want: "a\nSAME\nc\n",
		},
		{
			name: "双方改成不同内容（冲突，带冲突标记）",
			base: "a\nb\nc\n", ours: "a\nOURS\nc\n", theirs: "a\nTHEIRS\nc\n",
			want:       "a\n<<<<<<<\nOURS\n=======\nTHEIRS\n>>>>>>>\nc\n",
			conflicted: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, conflicted, hunks := Merge3([]byte(tc.base), []byte(tc.ours), []byte(tc.theirs))
			if conflicted != tc.conflicted {
				t.Fatalf("conflicted = %v，want %v（out=%q hunks=%+v）", conflicted, tc.conflicted, out, hunks)
			}
			if string(out) != tc.want {
				t.Fatalf("合并结果:\n got  %q\n want %q", out, tc.want)
			}
			if tc.conflicted {
				if len(hunks) == 0 {
					t.Fatal("冲突时必须给出 hunk")
				}
				// 冲突索引展示依赖的扁平化取值（ours/theirs）。
				if got := flattenMerge3Hunks(hunks, true); len(got) == 0 || got[0] != "OURS" {
					t.Errorf("flattenMerge3Hunks(ours) = %v", got)
				}
				if got := flattenMerge3Hunks(hunks, false); len(got) == 0 || got[0] != "THEIRS" {
					t.Errorf("flattenMerge3Hunks(theirs) = %v", got)
				}
			} else if len(hunks) != 0 {
				t.Fatalf("无冲突时 hunks 应为空，got %+v", hunks)
			}
		})
	}
}

// TestMerge3LineHelpers 覆盖三个行工具函数的边界：相等判定（长度不同/同长度不同内容）、
// join（空 ⇒ nil）、split/join 往返。
func TestMerge3LineHelpers(t *testing.T) {
	t.Parallel()
	if !merge3LinesEqual(nil, nil) || !merge3LinesEqual([]string{"a"}, []string{"a"}) {
		t.Error("相等切片应判等")
	}
	if merge3LinesEqual([]string{"a"}, []string{"a", "b"}) {
		t.Error("长度不同不得判等")
	}
	if merge3LinesEqual([]string{"a"}, []string{"b"}) {
		t.Error("同长度不同内容不得判等")
	}
	if got := joinMerge3Lines(nil); got != nil {
		t.Errorf("空行切片应返回 nil，got %q", got)
	}
	if got := string(joinMerge3Lines([]string{"a", "b"})); got != "a\nb\n" {
		t.Errorf("join 结果 = %q", got)
	}
	if got := flattenMerge3Hunks(nil, true); got != nil {
		t.Errorf("空 hunks 应返回 nil，got %v", got)
	}
}
