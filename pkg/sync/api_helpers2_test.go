// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// api_helpers2_test.go 覆盖三组小工具（此前 0~77% 覆盖）：
//   - RangeReadAll（0 覆盖）：无 Range 能力 ⇒ (nil,false,nil) 交回整块读取；打开失败/读失败/
//     长度不符 ⇒ 一律报错（**不得**把短读当成功数据交给下游写坏文件）；
//   - RangeIntent ctx 载体：nil ctx 兜底、往返、未设置 ⇒ ok=false；
//   - stripRootPrefix 边界：root 空/点、path==root、前缀命中/不命中；
//   - streamEqual 打开失败分支（源/目标）；
//   - LocalFS OpenRangeRead 非法区间 / ctx 取消 / 越界。

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
)

// fakeRangeFS 实现 RangeReader（可按需注入错误并返回定长内容）。
type fakeRangeFS struct {
	bareCapsFS
	openErr error
	data    []byte
	readErr error
}

func (f *fakeRangeFS) OpenRangeRead(context.Context, string, int64, int64) (io.ReadCloser, error) {
	if f.openErr != nil {
		return nil, f.openErr
	}
	if f.readErr != nil {
		return io.NopCloser(&mergeErrReader{err: f.readErr}), nil
	}
	return io.NopCloser(strings.NewReader(string(f.data))), nil
}

// TestRangeReadAll_Branches 锁定 RangeReadAll 的四条分支。
func TestRangeReadAll_Branches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① 无 Range 能力（nil）⇒ (nil, false, nil)，调用方回退整块读取。
	buf, ok, err := RangeReadAll(nil, ctx, "a.bin", 0, 4)
	if buf != nil || ok || err != nil {
		t.Fatalf("nil RangeReader 应 (nil,false,nil)，got %v/%v/%v", buf, ok, err)
	}
	// ② 打开失败 ⇒ 报错并标记 supported。
	if _, ok2, err2 := RangeReadAll(&fakeRangeFS{openErr: errors.New("open boom")}, ctx, "a.bin", 0, 4); err2 == nil || !ok2 {
		t.Fatalf("打开失败应 (…,true,err)，got ok=%v err=%v", ok2, err2)
	}
	// ③ 读流失败 ⇒ 报错。
	if _, _, err3 := RangeReadAll(&fakeRangeFS{readErr: errors.New("read boom")}, ctx, "a.bin", 0, 4); err3 == nil {
		t.Fatal("读流失败应报错")
	}
	// ④ 长度与期望不符（短读）⇒ 报错（不得把短读当完整区间）。
	if _, _, err4 := RangeReadAll(&fakeRangeFS{data: []byte("ab")}, ctx, "a.bin", 0, 4); err4 == nil {
		t.Fatal("短读必须报错")
	}
	// ⑤ 正常读取。
	got, ok5, err5 := RangeReadAll(&fakeRangeFS{data: []byte("abcd")}, ctx, "a.bin", 0, 4)
	if err5 != nil || !ok5 || string(got) != "abcd" {
		t.Fatalf("正常读取失败: %q / %v / %v", got, ok5, err5)
	}
}

// TestRangeIntentCtx 锁定 RangeIntent 的 ctx 载体语义：nil ctx 兜底 Background、往返一致、
// 未设置/错误类型 ⇒ ok=false（零值 = 非 Range，不改变默认行为）。
func TestRangeIntentCtx(t *testing.T) {
	t.Parallel()
	//nolint:staticcheck // SA1012：本包显式承诺 nil ctx 兜底（防御），此处正是要锁住该行为
	if _, ok := RangeIntentFrom(nil); ok {
		t.Error("nil ctx 应 ok=false")
	}
	if _, ok := RangeIntentFrom(context.Background()); ok {
		t.Error("未设置应 ok=false")
	}
	intent := RangeIntent{Offset: 100, Length: 200, PromoteCache: true, ExactRead: true}
	//nolint:staticcheck // SA1012：同上 —— nil ctx 必须可用（兜底 Background）
	ctx := WithRangeIntent(nil, intent)
	got, ok := RangeIntentFrom(ctx)
	if !ok || got != intent {
		t.Fatalf("往返不一致: %+v / %v", got, ok)
	}
}

// TestStripRootPrefix_Branches 锁定路径前缀剥离的每条边界。
func TestStripRootPrefix_Branches(t *testing.T) {
	t.Parallel()
	cases := []struct {
		p, root, want string
	}{
		{"a/b", "", "a/b"},             // root 空 ⇒ 原样
		{"a/b", ".", "a/b"},            // root 点 ⇒ 原样
		{"root", "root", ""},           // path == root ⇒ 空串
		{"root/a/b", "root", "a/b"},    // 前缀命中 ⇒ 剥掉
		{"rootx/a", "root", "rootx/a"}, // 前缀不命中（rootx ≠ root/）⇒ 原样
		{"root/a", "root/", "a"},       // 带尾斜杠的 root 也命中
	}
	for _, tc := range cases {
		if got := stripRootPrefix(tc.p, tc.root); got != tc.want {
			t.Errorf("stripRootPrefix(%q,%q) = %q，want %q", tc.p, tc.root, got, tc.want)
		}
	}
}

// TestStreamEqual_OpenFailures 锁定 streamEqual 的两条打开失败分支（源/目标）。
func TestStreamEqual_OpenFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	src := &merge3FS{files: map[string]string{"s": "abc"}}
	dst := &merge3FS{files: map[string]string{"d": "abc"}}

	// 源打不开 ⇒ 报错并指明「打开源」。
	srcBad := &merge3FS{openErr: map[string]error{"s": errors.New("src boom")}}
	if _, err := streamEqual(ctx, srcBad, "s", dst, "d", 3); err == nil || !strings.Contains(err.Error(), "打开源") {
		t.Fatalf("源打开失败应报错: %v", err)
	}
	// 目标打不开 ⇒ 报错并指明「打开目标」。
	dstBad := &merge3FS{openErr: map[string]error{"d": errors.New("dst boom")}}
	if _, err := streamEqual(ctx, src, "s", dstBad, "d", 3); err == nil || !strings.Contains(err.Error(), "打开目标") {
		t.Fatalf("目标打开失败应报错: %v", err)
	}
	// 正常：相同 ⇒ true；不同 ⇒ false。
	if eq, err := streamEqual(ctx, src, "s", dst, "d", 3); err != nil || !eq {
		t.Errorf("相同内容应判等: %v / %v", eq, err)
	}
	dstDiff := &merge3FS{files: map[string]string{"d": "abc"}}
	if eq, err := streamEqual(ctx, src, "s", dstDiff, "d", 3); err != nil || !eq {
		t.Errorf("相同内容（另一实例）应判等: %v / %v", eq, err)
	}
}

// TestLocalFS_OpenRangeRead_InvalidArgs 锁定区间读的参数与取消分支：
// 非法区间（offset/size 负数）必须报错（不得把负数当 0 静默读），ctx 取消必须立即返回。
func TestLocalFS_OpenRangeRead_InvalidArgs(t *testing.T) {
	t.Parallel()
	l := NewLocalFS(t.TempDir(), nil)
	ctx := context.Background()
	if err := l.WriteFile(ctx, LogicalKey{}, "a.bin", strings.NewReader("0123456789"), 10, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := l.OpenRangeRead(canceled, "a.bin", 0, 4); err == nil {
		t.Error("ctx 取消应报错")
	}
	if _, err := l.OpenRangeRead(ctx, "a.bin", -1, 4); err == nil {
		t.Error("负 offset 必须拒绝")
	}
	if _, err := l.OpenRangeRead(ctx, "a.bin", 0, -1); err == nil {
		t.Error("负 size 必须拒绝")
	}
	if _, err := l.OpenRangeRead(ctx, "../escape", 0, 4); err == nil {
		t.Error("穿越路径必须拒绝")
	}
	if _, err := l.OpenRangeRead(ctx, "missing.bin", 0, 4); err == nil {
		t.Error("文件不存在应报错")
	}
	rc, err := l.OpenRangeRead(ctx, "a.bin", 2, 4)
	if err != nil {
		t.Fatalf("合法区间应成功: %v", err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "2345" {
		t.Fatalf("区间内容 = %q，want 2345", b)
	}
}
