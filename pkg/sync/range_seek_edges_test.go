// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// range_seek_edges_test.go 覆盖 RangeSeeker/StreamSeeker 的**边界与错误分支**
// （NewRangeSeekerWithHint 0 覆盖，handleWindowEOF 54.5%，growWindow/clampRangeWant 66~71%）：
// 这些都是「窗口续读」与「请求终点裁剪」的判据，错了表现为少读/多读/死循环重开。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
)

// TestNewRangeSeekerWithHint_ForcesWindow 锁定 winHint>0 时**强制固定窗口**
// （服务端 /download 外部卷靠它把窗口提升到 4MiB 以减小重开次数）。
func TestNewRangeSeekerWithHint_ForcesWindow(t *testing.T) {
	t.Parallel()
	content := bytes.Repeat([]byte("x"), 1024)
	cfs, rel := newRangeSeekerEnv(t, content)

	rs, err := NewRangeSeekerWithHint(context.Background(), cfs, rel, int64(len(content)), 256)
	if err != nil {
		t.Fatalf("NewRangeSeekerWithHint: %v", err)
	}
	defer rs.Close()
	if rs.window != 256 {
		t.Fatalf("窗口应为 hint 值 256，got %d", rs.window)
	}
	buf := make([]byte, 1)
	if _, rerr := rs.Read(buf); rerr != nil {
		t.Fatalf("Read: %v", rerr)
	}
	if len(cfs.rangeSizes) == 0 || cfs.rangeSizes[0] != 256 {
		t.Fatalf("首次 OpenRangeRead 应以 hint 窗口发起，got %v", cfs.rangeSizes)
	}

	// winHint<=0 ⇒ 走默认按本地性选窗（本地卷 4MiB）。
	rs2, err2 := NewRangeSeekerWithHint(context.Background(), cfs, rel, int64(len(content)), 0)
	if err2 != nil {
		t.Fatalf("hint=0 应回落默认窗口: %v", err2)
	}
	defer rs2.Close()
	if rs2.window != int64(rangeWindow) {
		t.Fatalf("hint=0 本地卷应取默认窗口 %d，got %d", rangeWindow, rs2.window)
	}
}

// TestClampRangeWant 锁定窗口按请求终点裁剪的四条分支。
func TestClampRangeWant(t *testing.T) {
	t.Parallel()
	cases := []struct {
		want, off, readEnd, got int64
	}{
		{100, 0, 0, 100},   // readEnd<=0 ⇒ 不限制
		{100, 0, 999, 100}, // 请求终点更远 ⇒ 原样
		{100, 0, 50, 50},   // 请求终点更近 ⇒ 裁剪到剩余
		{100, 50, 50, 0},   // 已达终点 ⇒ 0（调用方给空流）
		{100, 60, 50, 0},   // 越过终点 ⇒ 0
	}
	for _, tc := range cases {
		if got := clampRangeWant(tc.want, tc.off, tc.readEnd); got != tc.got {
			t.Errorf("clampRangeWant(%d,%d,%d) = %d，want %d", tc.want, tc.off, tc.readEnd, got, tc.got)
		}
	}
}

// TestRangeIntentReadEnd_Invalid 锁定不合法的意图一律**不裁剪**（返回 0）：
// 后缀区间（Offset<0）、长度未知（<=0）、溢出都不能算出错误的终点。
func TestRangeIntentReadEnd_Invalid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if got := rangeIntentReadEnd(ctx); got != 0 {
		t.Errorf("未携带意图应 0，got %d", got)
	}
	bad := []RangeIntent{
		{Offset: -1, Length: 10},            // 后缀区间
		{Offset: 0, Length: 0},              // 长度未知
		{Offset: 10, Length: math.MaxInt64}, // 溢出
	}
	for _, in := range bad {
		if got := rangeIntentReadEnd(WithRangeIntent(ctx, in)); got != 0 {
			t.Errorf("非法意图 %+v 应返回 0，got %d", in, got)
		}
	}
	if got := rangeIntentReadEnd(WithRangeIntent(ctx, RangeIntent{Offset: 10, Length: 20})); got != 30 {
		t.Errorf("合法意图应返回 offset+length=30，got %d", got)
	}
}

// TestRangeSeeker_HandleWindowEOF 锁定段流 EOF 的处置：
//   - 到达请求终点且本次读到字节 ⇒ (n, nil)（由上层继续调 Read 才拿 EOF）；
//   - 到达请求终点但本次 0 字节 ⇒ (0, io.EOF)；
//   - 未到文件尾（还有下一窗口）⇒ (n, nil) 续读；
//   - 到文件尾 ⇒ (n, io.EOF)。
func TestRangeSeeker_HandleWindowEOF(t *testing.T) {
	t.Parallel()

	// ① 到请求终点且 n>0 ⇒ (n, nil)，并关掉当前段流。
	s1 := &RangeSeeker{size: 100, off: 60, readEnd: 60}
	s1.rc = io.NopCloser(strings.NewReader(""))
	if n, err := s1.handleWindowEOF(5); n != 5 || err != nil {
		t.Errorf("到终点且 n>0 应 (5,nil)，got (%d,%v)", n, err)
	}
	if s1.rc != nil {
		t.Error("到终点后应关闭段流")
	}
	// ② 到请求终点且 n==0 ⇒ (0, io.EOF)。
	s2 := &RangeSeeker{size: 100, off: 60, readEnd: 60}
	if n, err := s2.handleWindowEOF(0); n != 0 || !errors.Is(err, io.EOF) {
		t.Errorf("到终点且 n==0 应 (0,EOF)，got (%d,%v)", n, err)
	}
	// ③ 未到文件尾（rcEnd<size）⇒ (n,nil) 续读；自适应窗口翻倍。
	s3 := &RangeSeeker{size: 100, rcEnd: 50, window: 50, initialWindow: 50, maxWindow: 200, adaptive: true}
	if n, err := s3.handleWindowEOF(3); n != 3 || err != nil {
		t.Errorf("未到文件尾应 (3,nil)，got (%d,%v)", n, err)
	}
	if s3.window != 100 {
		t.Errorf("自适应窗口应翻倍到 100，got %d", s3.window)
	}
	// ④ 到文件尾 ⇒ (n, io.EOF)。
	s4 := &RangeSeeker{size: 100, rcEnd: 100}
	if n, err := s4.handleWindowEOF(7); n != 7 || !errors.Is(err, io.EOF) {
		t.Errorf("到文件尾应 (7,EOF)，got (%d,%v)", n, err)
	}
}

// TestRangeSeeker_GrowWindow 锁定窗口翻倍的三条分支：封顶不再增 / 折半越界直接取上限 / 常规翻倍。
func TestRangeSeeker_GrowWindow(t *testing.T) {
	t.Parallel()
	s := &RangeSeeker{window: 200, maxWindow: 200}
	s.growWindow()
	if s.window != 200 {
		t.Errorf("已达上限不应再增，got %d", s.window)
	}
	s2 := &RangeSeeker{window: 150, maxWindow: 200} // > max/2 ⇒ 直接取上限（不超）
	s2.growWindow()
	if s2.window != 200 {
		t.Errorf("越过半程应直接取上限 200，got %d", s2.window)
	}
	s3 := &RangeSeeker{window: 50, maxWindow: 200}
	s3.growWindow()
	if s3.window != 100 {
		t.Errorf("常规应翻倍到 100，got %d", s3.window)
	}
}

// nonSeekReadFS 的 OpenRead 返回**不可 Seek** 的流（模拟流式后端：io.NopCloser 隐藏 Seeker）。
type nonSeekReadFS struct {
	bareCapsFS
	content string
}

func (f *nonSeekReadFS) OpenRead(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.content)), nil
}

// TestStreamSeeker_EdgeBranches 锁定整流 seeker 的边界：负 size 归一成 0、
// 非法 whence / 负偏移报错、ctx 取消时打开失败、Read 的前缀丢弃失败要关流并返回错误。
func TestStreamSeeker_EdgeBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	l := NewLocalFS(root, nil)
	if err := l.WriteFile(ctx, LogicalKey{}, "f.bin", strings.NewReader("0123456789"), 10, 0); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// 负 size ⇒ 归一成 0（不 panic、不让 ServeContent 拿到负数长度）。
	if ss := NewStreamSeeker(ctx, l, "f.bin", -5); ss.size != 0 {
		t.Errorf("负 size 应归一成 0，got %d", ss.size)
	}

	ss := NewStreamSeeker(ctx, l, "f.bin", 10)
	defer ss.Close()
	if _, err := ss.Seek(0, 99); err == nil {
		t.Error("非法 whence 应报错")
	}
	if _, err := ss.Seek(-1, io.SeekStart); err == nil {
		t.Error("负偏移应报错")
	}

	// ctx 取消 ⇒ 打开失败（Read 返回错误）。
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	ssBad := NewStreamSeeker(canceled, l, "f.bin", 10)
	defer ssBad.Close()
	if _, err := ssBad.Read(make([]byte, 4)); err == nil {
		t.Error("ctx 取消后 Read 应报错")
	}

	// 前缀丢弃失败（不可 Seek 的流且比要跳过的偏移短）⇒ 报错且关闭已打开的流。
	// 注：本地 *os.File 是 io.Seeker，SkipPrefix 走 Seek 不会报错（越界也算成功）；
	// 只有流式后端（io.NopCloser 包住 strings.Reader，不暴露 Seek）才会走 CopyN 并短读报错。
	ssShort := NewStreamSeeker(ctx, &nonSeekReadFS{content: "0123456789"}, "f.bin", 10)
	if _, err := ssShort.Seek(100, io.SeekStart); err != nil {
		t.Fatalf("Seek: %v", err)
	}
	if _, err := ssShort.Read(make([]byte, 4)); err == nil {
		t.Error("前缀丢弃失败应报错")
	}
	if ssShort.rc != nil {
		t.Error("前缀丢弃失败后应关闭并清空流")
	}

	// 正常读取跳转后的内容正确。
	ssOK := NewStreamSeeker(ctx, l, "f.bin", 10)
	defer ssOK.Close() // Windows：不关句柄 t.TempDir 清理会失败
	if _, err := ssOK.Seek(6, io.SeekStart); err != nil {
		t.Fatalf("Seek: %v", err)
	}
	buf := make([]byte, 2)
	if n, err := ssOK.Read(buf); err != nil || n != 2 || string(buf) != "67" {
		t.Fatalf("跳转后读取 = %q / %d / %v", buf, n, err)
	}
}
