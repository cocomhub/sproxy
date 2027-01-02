// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackupRestoreCLI_ProgressToSeparateWriter(t *testing.T) {
	t.Parallel()
	root, cfgPath := writeBackupFixture(t)
	base := filepath.Dir(root)
	archive := filepath.Join(base, "progress.tar.gz")
	var jsonOut, progressOut bytes.Buffer
	if err := runBackupCreate(context.Background(), cfgPath, backupCreateOptions{
		Profile: "full", Output: archive, Offline: true, AllowPlaintext: true, JSON: true,
		Progress: true, ProgressOut: &progressOut,
	}, &jsonOut); err != nil {
		t.Fatalf("create: %v", err)
	}
	var created map[string]any
	if err := json.Unmarshal(jsonOut.Bytes(), &created); err != nil {
		t.Fatalf("create stdout 应保持纯 JSON: %v\n%s", err, jsonOut.String())
	}
	if strings.Contains(jsonOut.String(), "进度：") {
		t.Fatalf("进度不应污染 JSON stdout: %s", jsonOut.String())
	}
	if !strings.Contains(progressOut.String(), "进度：entries=") || !strings.Contains(progressOut.String(), "current=") {
		t.Fatalf("create 未输出进度行: %s", progressOut.String())
	}
	var verifyOut, verifyProgress bytes.Buffer
	if err := runBackupVerify(backupVerifyOptions{Archive: archive, JSON: true, Progress: true, ProgressOut: &verifyProgress}, &verifyOut); err != nil {
		t.Fatalf("verify: %v", err)
	}
	var verified map[string]any
	if err := json.Unmarshal(verifyOut.Bytes(), &verified); err != nil {
		t.Fatalf("verify stdout 应保持纯 JSON: %v\n%s", err, verifyOut.String())
	}
	if strings.Contains(verifyOut.String(), "进度：") {
		t.Fatalf("verify 进度不应污染 JSON stdout: %s", verifyOut.String())
	}
	if !strings.Contains(verifyProgress.String(), "进度：entries=") {
		t.Fatalf("verify 未输出进度行: %s", verifyProgress.String())
	}
	// restore plan --progress：校验阶段进度输出到独立 writer，JSON stdout 保持纯净。
	planBase := filepath.Join(base, "plan-only")
	var planJSON, planProgress bytes.Buffer
	if err := runRestorePlan(restorePlanOptions{
		Archive: archive, TargetBase: planBase, ConfigOut: filepath.Join(planBase, "sproxy.yaml"),
		Journal: filepath.Join(planBase, "journal.json"), JSON: true, Progress: true, ProgressOut: &planProgress,
	}, &planJSON); err != nil {
		t.Fatalf("restore plan: %v", err)
	}
	var planResp map[string]any
	if err := json.Unmarshal(planJSON.Bytes(), &planResp); err != nil {
		t.Fatalf("restore plan stdout 应保持纯 JSON: %v\n%s", err, planJSON.String())
	}
	if strings.Contains(planJSON.String(), "进度：") {
		t.Fatalf("restore plan 进度不应污染 JSON stdout: %s", planJSON.String())
	}
	if !strings.Contains(planProgress.String(), "进度：entries=") {
		t.Fatalf("restore plan 未输出校验进度行: %s", planProgress.String())
	}
	newBase := filepath.Join(base, "restored")
	jsonOut.Reset()
	progressOut.Reset()
	if err := runRestoreApply(context.Background(), restoreApplyOptions{
		Archive: archive, TargetBase: newBase, ConfigOut: filepath.Join(newBase, "sproxy.yaml"),
		Journal: filepath.Join(newBase, "journal.json"), Offline: true, JSON: true,
		Progress: true, ProgressOut: &progressOut,
	}, &jsonOut); err != nil {
		t.Fatalf("restore: %v", err)
	}
	var restored map[string]any
	if err := json.Unmarshal(jsonOut.Bytes(), &restored); err != nil {
		t.Fatalf("restore stdout 应保持纯 JSON: %v\n%s", err, jsonOut.String())
	}
	if strings.Contains(jsonOut.String(), "进度：") {
		t.Fatalf("restore 进度不应污染 JSON stdout: %s", jsonOut.String())
	}
	if !strings.Contains(progressOut.String(), "进度：entries=") {
		t.Fatalf("restore 未输出进度行: %s", progressOut.String())
	}
}
