// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

// binary_meta_merge_test.go 补 `ls -l` 解析链的**包装层与回填层**（此前 0 覆盖）：
// `parseBinaryListLong` / `binaryExactSizeTargets` / `mergeMetaIntoTargets`。
//
// 为什么必须钉：
//   - 包装层的「空输出 ⇒ 空目录（不是失败）」是**大规模递归枚举**的正确性前提
//     （容器树末端多为空目录，误判会让整批枚举中断）；
//   - 回填层**必须保留 `MD5Unreliable`**（2026-12-01 审查缺口）：`ls -l` 行不含 md5 可靠性，
//     只有 `meta` 才知道；丢弃它会让 `RepairUnreliableMD5` 等批量路径**静默无效**（Bad 恒 0）。

import (
	"strings"
	"testing"
	"time"
)

// TestParseBinaryListLong_EmptyIsEmptyDir 锁定：**空输出 ⇒ (nil, nil)**（空目录不是 CLI 失败）。
func TestParseBinaryListLong_EmptyIsEmptyDir(t *testing.T) {
	t.Parallel()
	for _, out := range []string{"", "   ", "\n\n"} {
		got, err := parseBinaryListLong([]byte(out))
		if err != nil {
			t.Fatalf("空输出（%q）不得报错（空目录是大规模枚举的常态）：%v", out, err)
		}
		if got != nil {
			t.Fatalf("空输出应返回 nil，got %v", got)
		}
	}
}

// TestParseBinaryListLong_HeaderOnlyIsEmpty 锁定：只有目录头、没有数据行 ⇒ nil（空目录）。
func TestParseBinaryListLong_HeaderOnlyIsEmpty(t *testing.T) {
	t.Parallel()
	out := "当前目录: /apps/x\n#\t文件名\t大小\t修改时间\n"
	got, err := parseBinaryListLong([]byte(out))
	if err != nil {
		t.Fatalf("只有目录头不应报错: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("只有目录头应无条目，got %v", got)
	}
}

// TestParseBinaryListLong_GarbageIsError 锁定：**既无目录头也无条目** ⇒ 报错（疑似 CLI 失败），
// 不得当成「空目录」静默吞掉（否则枚举会「成功但少了一整棵子树」）。
func TestParseBinaryListLong_GarbageIsError(t *testing.T) {
	t.Parallel()
	if _, err := parseBinaryListLong([]byte("some unexpected error text\n")); err == nil {
		t.Fatal("无头无条目必须报错（不能静默当成空目录）")
	}
}

// TestParseBinaryListLong_ParsesEntries 锁定数据行解析（含 md5 与不可靠标记）。
func TestParseBinaryListLong_ParsesEntries(t *testing.T) {
	t.Parallel()
	out := strings.Join([]string{
		"  1  662681568582949      250528  1.64MB    2026-11-18 23:38:06  2026-11-18 23:38:06  14642eb9390edc0332a0d18c4cdbe044  blob-a  ",
		"  2   532013404547815      250528  56.44MB   2026-11-10 00:41:59  2026-11-10 00:41:59  (可能不正确)4d2cf3485d5069119b2cb2e48d916e97  blob-b  ",
	}, "\n")
	got, err := parseBinaryListLong([]byte(out))
	if err != nil {
		t.Fatalf("parseBinaryListLong: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("应解析 2 条，got %d（%v）", len(got), got)
	}
	if got[0].Key != "blob-a" || got[0].MD5Unreliable {
		t.Fatalf("blob-a 解析不符: %+v", got[0])
	}
	if got[1].Key != "blob-b" || !got[1].MD5Unreliable {
		t.Fatalf("blob-b 应带不可靠标记: %+v", got[1])
	}
}

// TestBinaryExactSizeTargets_SkipsDirsAndJoinsPath 锁定：只收集**文件**条目、路径按
// remotePath 拼接、下标与 entries 对齐。
func TestBinaryExactSizeTargets_SkipsDirsAndJoinsPath(t *testing.T) {
	t.Parallel()
	entries := []ObjectMeta{
		{Key: "a/", IsDir: true},
		{Key: "b.bin"},
		{Key: "c/", IsDir: true},
		{Key: "d.bin"},
	}
	paths, idx := binaryExactSizeTargets("/apps/x", entries)
	wantPaths := []string{"/apps/x/b.bin", "/apps/x/d.bin"}
	wantIdx := []int{1, 3}
	if len(paths) != len(wantPaths) || len(idx) != len(wantIdx) {
		t.Fatalf("paths=%v idx=%v", paths, idx)
	}
	for i := range wantPaths {
		if paths[i] != wantPaths[i] || idx[i] != wantIdx[i] {
			t.Fatalf("第 %d 项 = (%q,%d)，want (%q,%d)", i, paths[i], idx[i], wantPaths[i], wantIdx[i])
		}
	}
	// 全目录 ⇒ 无目标（不得发出空 meta 调用）。
	if p, i2 := binaryExactSizeTargets("/apps/x", []ObjectMeta{{Key: "a/", IsDir: true}}); p != nil || i2 != nil {
		t.Fatalf("全目录应无目标，got %v %v", p, i2)
	}
}

// TestMergeMetaIntoTargets_PreservesUnreliableAndFields 锁定回填语义：
//   - **`MD5Unreliable` 必须从 meta 复制过来**（丢弃 ⇒ 批量修复路径静默无效）；
//   - Size 覆盖、ETag 仅在 meta 非空时覆盖、ModTime 为零时保留原值；
//   - meta 缺失的路径**不动**；blocks 为 nil ⇒ 整体 no-op。
func TestMergeMetaIntoTargets_PreservesUnreliableAndFields(t *testing.T) {
	t.Parallel()
	oldTime := time.Unix(1700000000, 0)
	entries := []ObjectMeta{
		{Key: "a.bin", Size: 111, ETag: "old-etag", ModTime: oldTime},
		{Key: "b.bin", Size: 222, ETag: "keep-etag", ModTime: oldTime},
		{Key: "c.bin", Size: 333, ETag: "untouched"},
	}
	paths := []string{"/x/a.bin", "/x/b.bin"}
	idx := []int{0, 1}
	blocks := func([]string) map[string]*ObjectMeta {
		return map[string]*ObjectMeta{
			// a：size 覆盖 + 不可靠标记 + 新 mtime
			"/x/a.bin": {Size: 999, ETag: "", MD5Unreliable: true, ModTime: time.Unix(1800000000, 0)},
			// b：只给 size（ETag 空 ⇒ 保留旧值；ModTime 零 ⇒ 保留旧值）
			"/x/b.bin": {Size: 888},
		}
	}
	mergeMetaIntoTargets(entries, idx, paths, blocks)

	if entries[0].Size != 999 || !entries[0].MD5Unreliable {
		t.Fatalf("a 应覆盖 size 并保留不可靠标记: %+v", entries[0])
	}
	if entries[0].ETag != "old-etag" {
		t.Fatalf("meta ETag 为空时不得清空旧值: %q", entries[0].ETag)
	}
	if !entries[0].ModTime.Equal(time.Unix(1800000000, 0)) {
		t.Fatalf("meta 有 mtime 时应覆盖: %v", entries[0].ModTime)
	}
	if entries[1].Size != 888 || entries[1].ETag != "keep-etag" || !entries[1].ModTime.Equal(oldTime) {
		t.Fatalf("b 只应覆盖 size: %+v", entries[1])
	}
	if entries[2].Size != 333 || entries[2].ETag != "untouched" {
		t.Fatalf("未列入 paths 的条目不得被改动: %+v", entries[2])
	}

	// blocks 为 nil ⇒ no-op（ObjectMeta 含切片不可直接比较 ⇒ 比字段）。
	beforeSize, beforeETag := entries[0].Size, entries[0].ETag
	mergeMetaIntoTargets(entries, idx, paths, nil)
	if entries[0].Size != beforeSize || entries[0].ETag != beforeETag {
		t.Fatal("blocks 为 nil 时不得改动条目")
	}
}

// TestMergeMetaIntoTargets_MissingPathUntouched 锁定：meta 结果里缺该路径 ⇒ 该条目保持不变
// （best-effort：单条 meta 失败不阻断整批枚举）。
func TestMergeMetaIntoTargets_MissingPathUntouched(t *testing.T) {
	t.Parallel()
	entries := []ObjectMeta{{Key: "a.bin", Size: 1}}
	mergeMetaIntoTargets(entries, []int{0}, []string{"/x/a.bin"}, func([]string) map[string]*ObjectMeta {
		return map[string]*ObjectMeta{}
	})
	if entries[0].Size != 1 {
		t.Fatalf("meta 缺失时应保留 ls 近似值，got %d", entries[0].Size)
	}
}
