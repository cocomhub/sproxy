// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cli"
	"github.com/spf13/cobra"
)

// volume_job_poll_test.go 钉住**异步任务轮询**的输出纪律（meta-audit 与 orphans 共用同一实现）：
// 202 running 期间同一状态只打印一次（真机 2026-12-07：一次审计刷出十几行相同 JSON），
// 终态（done/failed）必须完整打印且只打印一次；解析失败时**原样输出**，绝不吞数据。

func TestJobStatePrinter_DedupesRunning(t *testing.T) {
	t.Parallel()
	var p jobStatePrinter
	running := []byte(`{"success":true,"state":"running","started_at":"2026-12-07T10:14:04Z"}`)
	final := []byte(`{"success":true,"state":"done","report":{"files":3}}`)
	cases := []struct {
		body   []byte
		code   int
		emit   bool
		reason string
	}{
		{running, 202, true, "首次 running 要打印"},
		{running, 202, false, "同一 running 重复轮询不打印"},
		{running, 202, false, "再来一次仍不打印"},
		{final, 200, true, "终态必须打印"},
	}
	for i, c := range cases {
		line, emit := p.Next(c.body, c.code)
		if emit != c.emit {
			t.Fatalf("case %d (%s): emit=%v want %v", i, c.reason, emit, c.emit)
		}
		if emit && !bytes.Contains([]byte(line), c.body[:20]) {
			t.Fatalf("case %d: 输出应含原始 JSON，实际 %q", i, line)
		}
	}
}

// TestJobStatePrinter_StateChangeEmits 状态变化必须各打印一次。
func TestJobStatePrinter_StateChangeEmits(t *testing.T) {
	t.Parallel()
	var p jobStatePrinter
	if _, emit := p.Next([]byte(`{"state":"running","started_at":"A"}`), 202); !emit {
		t.Fatal("首个 running 应打印")
	}
	if _, emit := p.Next([]byte(`{"state":"running","started_at":"B"}`), 202); !emit {
		t.Fatal("started_at 变化 ⇒ 是新任务，应打印")
	}
	if _, emit := p.Next([]byte(`{"state":"failed","message":"x"}`), 503); !emit {
		t.Fatal("failed 应打印")
	}
}

// TestJobStatePrinter_NonJSONPassthrough 非 JSON（或旧版服务端）原样输出，不吞数据。
func TestJobStatePrinter_NonJSONPassthrough(t *testing.T) {
	t.Parallel()
	var p jobStatePrinter
	line, emit := p.Next([]byte("plain text body"), 202)
	if !emit || line != "plain text body" {
		t.Fatalf("非 JSON 应原样输出：emit=%v line=%q", emit, line)
	}
	if _, emit := p.Next([]byte("plain text body"), 202); emit {
		t.Fatal("相同非 JSON 体不应重复打印")
	}
}

// fakeMetaAuditClient 依次返回预设 (body, code)。
type fakeMetaAuditClient struct {
	bodies [][]byte
	codes  []int
	i      int
}

func (f *fakeMetaAuditClient) VolumeMetaAudit(context.Context, string, bool) ([]byte, int, error) {
	if f.i >= len(f.bodies) {
		return nil, 0, errors.New("unexpected call")
	}
	b, c := f.bodies[f.i], f.codes[f.i]
	f.i++
	return b, c, nil
}

// TestPollMetaAudit_PrintsOncePerState 端到端：3 次 running + 1 次 done ⇒ 只输出 2 行。
func TestPollMetaAudit_PrintsOncePerState(t *testing.T) {
	t.Parallel()
	running := []byte(`{"state":"running","started_at":"2026-12-07T10:14:04Z"}`)
	done := []byte(`{"state":"done","report":{}}`)
	c := &fakeMetaAuditClient{
		bodies: [][]byte{running, running, running, done},
		codes:  []int{202, 202, 202, 200},
	}
	var out bytes.Buffer
	ios := cli.IOStreams{Out: &out, ErrOut: io.Discard}
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	if err := pollMetaAudit(cmd, ios, c, "vol", true, true, time.Millisecond); err != nil {
		t.Fatalf("poll: %v", err)
	}
	lines := nonEmptyLines(out.String())
	if len(lines) != 2 {
		t.Fatalf("应只输出 running 一次 + done 一次，实际 %d 行：%q", len(lines), lines)
	}
	if !bytes.Contains([]byte(lines[0]), []byte(`"running"`)) || !bytes.Contains([]byte(lines[1]), []byte(`"done"`)) {
		t.Fatalf("输出顺序/内容错误：%q", lines)
	}
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, ln := range strings.FieldsFunc(s, func(r rune) bool { return r == 0x0a }) {
		if strings.TrimSpace(ln) != "" {
			out = append(out, ln)
		}
	}
	return out
}

// TestPollOrphanAudit_PrintsOncePerState orphans 也复用同一去重实现（真机 2026-12-08：
// 两个命令都曾把同一行 running 刷十几次）。
func TestPollOrphanAudit_PrintsOncePerState(t *testing.T) {
	t.Parallel()
	running := []byte(`{"state":"running","started_at":"2026-12-08T06:04:05Z"}`)
	done := []byte(`{"state":"done","report":{}}`)
	c := &fakeOrphanClient{bodies: [][]byte{running, running, running, done}, codes: []int{202, 202, 202, 200}}
	var out bytes.Buffer
	cmd := newBareCmd(t)
	if err := pollOrphanAudit(cmd, cli.IOStreams{Out: &out, ErrOut: io.Discard}, c, "vol", true, true, time.Millisecond); err != nil {
		t.Fatalf("poll: %v", err)
	}
	if lines := nonEmptyLines(out.String()); len(lines) != 2 {
		t.Fatalf("应只输出 running 一次 + done 一次，实际 %d 行：%q", len(lines), lines)
	}
}

type fakeOrphanClient struct {
	bodies [][]byte
	codes  []int
	i      int
}

func (f *fakeOrphanClient) VolumeOrphans(context.Context, string, bool) ([]byte, int, error) {
	if f.i >= len(f.bodies) {
		return nil, 0, errors.New("unexpected call")
	}
	b, c := f.bodies[f.i], f.codes[f.i]
	f.i++
	return b, c, nil
}

// TestPollMetaAudit_WarnsWhenCached 未加 --refresh ⇒ 必须提示「结果是缓存的」（真机 2026-12-08：
// 看缓存结果误判「仍有缺块/无 owner」，白查半小时）。
func TestPollMetaAudit_WarnsWhenCached(t *testing.T) {
	t.Parallel()
	done := []byte(`{"state":"done","report":{}}`)
	c := &fakeMetaAuditClient{bodies: [][]byte{done}, codes: []int{200}}
	var out, errOut bytes.Buffer
	cmd := newBareCmd(t)
	if err := pollMetaAudit(cmd, cli.IOStreams{Out: &out, ErrOut: &errOut}, c, "vol", false, true, time.Millisecond); err != nil {
		t.Fatalf("poll: %v", err)
	}
	if !strings.Contains(errOut.String(), "上次审计结果") {
		t.Fatalf("未刷新时应提示缓存：stderr=%q", errOut.String())
	}
	// 加 --refresh 则**不得**提示（注意：循环内会把 refresh 置 false，判据必须用进入时的值）。
	running := []byte(`{"state":"running","started_at":"2026-12-08T06:04:05Z"}`)
	c2 := &fakeMetaAuditClient{bodies: [][]byte{running, done}, codes: []int{202, 200}}
	errOut.Reset()
	if err := pollMetaAudit(cmd, cli.IOStreams{Out: &out, ErrOut: &errOut}, c2, "vol", true, true, time.Millisecond); err != nil {
		t.Fatalf("poll: %v", err)
	}
	if strings.Contains(errOut.String(), "上次审计结果") {
		t.Fatalf("刷新时不应提示缓存：stderr=%q", errOut.String())
	}
}
