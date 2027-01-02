// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package mcp

// extra_tools.go 提供分享管理、同步任务状态与重复文件报告工具（只读/撤销），
// 复用 pkg/client 既有方法与 GetDedupReport。

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/cocomhub/sproxy/pkg/client"
)

func (t *fileTools) shareList(ctx context.Context, args json.RawMessage) (string, error) {
	if err := parseArgs(args, &struct{}{}); err != nil {
		return "", err
	}
	if t.fc == nil {
		return "", fmt.Errorf("FileClient 未配置")
	}
	shares, err := t.fc.ListShares(ctx)
	if err != nil {
		return "", fmt.Errorf("获取分享列表失败: %w", err)
	}
	b, err := json.Marshal(shares)
	if err != nil {
		return "", fmt.Errorf("序列化失败: %w", err)
	}
	return string(b), nil
}

func (t *fileTools) shareRevoke(ctx context.Context, args json.RawMessage) (string, error) {
	var p struct {
		Token string `json:"token"`
	}
	if err := parseArgs(args, &p); err != nil {
		return "", err
	}
	if err := requireStrings(map[string]string{"token": p.Token}, "token"); err != nil {
		return "", err
	}
	if t.fc == nil {
		return "", fmt.Errorf("FileClient 未配置")
	}
	if err := t.fc.RevokeShare(ctx, p.Token); err != nil {
		return "", fmt.Errorf("撤销分享失败: %w", err)
	}
	return fmt.Sprintf("revoked share %s", p.Token), nil
}

func (t *fileTools) syncStatus(ctx context.Context, args json.RawMessage) (string, error) {
	var p struct {
		ID string `json:"id"`
	}
	if err := parseArgs(args, &p); err != nil {
		return "", err
	}
	if t.fc == nil {
		return "", fmt.Errorf("FileClient 未配置")
	}
	var out any
	if p.ID != "" {
		task, err := t.fc.GetSyncTask(ctx, p.ID)
		if err != nil {
			return "", fmt.Errorf("获取同步任务失败: %w", err)
		}
		out = task
	} else {
		tasks, err := t.fc.ListSyncTasks(ctx)
		if err != nil {
			return "", fmt.Errorf("列举同步任务失败: %w", err)
		}
		out = tasks
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("序列化失败: %w", err)
	}
	return string(b), nil
}

func (t *fileTools) dedupReport(ctx context.Context, args json.RawMessage) (string, error) {
	var p struct {
		Mode     string `json:"mode"`
		Subdir   string `json:"subdir"`
		Owner    string `json:"owner"`
		Volume   string `json:"volume"`
		MaxFiles int    `json:"max_files"`
	}
	if err := parseArgs(args, &p); err != nil {
		return "", err
	}
	if p.MaxFiles < 0 {
		return "", fmt.Errorf("%w: max_files 不得为负", ErrInvalidToolArgs)
	}
	if t.fc == nil {
		return "", fmt.Errorf("FileClient 未配置")
	}
	volume := p.Volume
	if volume == "" {
		volume = t.volume
	}
	rep, err := t.fc.GetDedupReport(ctx, client.DedupReportOptions{
		Mode: p.Mode, Subdir: p.Subdir, Owner: p.Owner, Volume: volume, MaxFiles: p.MaxFiles,
	})
	if err != nil {
		return "", fmt.Errorf("获取重复文件报告失败: %w", err)
	}
	b, err := json.Marshal(rep)
	if err != nil {
		return "", fmt.Errorf("序列化失败: %w", err)
	}
	return string(b), nil
}

const (
	defaultEventsTimeoutMs = 2000
	maxEventsTimeoutMs     = 30000
	defaultEventsMax       = 100
	maxEventsMax           = 1000
)

func (t *fileTools) eventsWatch(ctx context.Context, args json.RawMessage) (string, error) {
	var p struct {
		Owner       string `json:"owner"`
		LastEventID uint64 `json:"last_event_id"`
		TimeoutMs   int    `json:"timeout_ms"`
		MaxEvents   int    `json:"max_events"`
	}
	if err := parseArgs(args, &p); err != nil {
		return "", err
	}
	timeoutMs := p.TimeoutMs
	if timeoutMs == 0 {
		timeoutMs = defaultEventsTimeoutMs
	}
	if timeoutMs < 0 || timeoutMs > maxEventsTimeoutMs {
		return "", fmt.Errorf("%w: timeout_ms 必须在 1..%d 之间", ErrInvalidToolArgs, maxEventsTimeoutMs)
	}
	maxEvents := p.MaxEvents
	if maxEvents == 0 {
		maxEvents = defaultEventsMax
	}
	if maxEvents < 0 || maxEvents > maxEventsMax {
		return "", fmt.Errorf("%w: max_events 必须在 1..%d 之间", ErrInvalidToolArgs, maxEventsMax)
	}
	if t.fc == nil {
		return "", fmt.Errorf("FileClient 未配置")
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	events := make([]client.FileEvent, 0, maxEvents)
	if err := t.fc.WatchEvents(runCtx, client.WatchEventsOptions{Owner: p.Owner, LastEventID: p.LastEventID}, func(ev client.FileEvent) {
		events = append(events, ev)
		if len(events) >= maxEvents {
			cancel()
		}
	}); err != nil {
		return "", fmt.Errorf("订阅文件事件失败: %w", err)
	}
	b, err := json.Marshal(events)
	if err != nil {
		return "", fmt.Errorf("序列化失败: %w", err)
	}
	return string(b), nil
}
