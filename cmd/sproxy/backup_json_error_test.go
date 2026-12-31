// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func assertJSONErrorOutput(t *testing.T, out bytes.Buffer) {
	t.Helper()
	var body map[string]any
	dec := json.NewDecoder(bytes.NewReader(out.Bytes()))
	if err := dec.Decode(&body); err != nil {
		t.Fatalf("错误输出应为 JSON: %v body=%q", err, out.String())
	}
	if ok, _ := body["success"].(bool); ok {
		t.Fatalf("错误输出 success 应为 false: %s", out.String())
	}
	if msg, _ := body["error"].(string); strings.TrimSpace(msg) == "" {
		t.Fatalf("错误输出缺少 error: %s", out.String())
	}
}

func TestBackupRestoreCLI_JSONErrors(t *testing.T) {
	t.Parallel()
	t.Run("backup plan", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		if err := runBackupPlan("/nonexistent/config.yaml", backupPlanOptions{Profile: "bad", JSON: true}, &out); err == nil {
			t.Fatal("应报错")
		}
		assertJSONErrorOutput(t, out)
	})
	t.Run("backup create", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		if err := runBackupCreate(context.Background(), "/nonexistent/config.yaml", backupCreateOptions{JSON: true}, &out); err == nil {
			t.Fatal("应报错")
		}
		assertJSONErrorOutput(t, out)
	})
	t.Run("backup verify", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		if err := runBackupVerify(backupVerifyOptions{JSON: true}, &out); err == nil {
			t.Fatal("应报错")
		}
		assertJSONErrorOutput(t, out)
	})
	t.Run("restore plan", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		if err := runRestorePlan(restorePlanOptions{JSON: true}, &out); err == nil {
			t.Fatal("应报错")
		}
		assertJSONErrorOutput(t, out)
	})
	t.Run("restore apply", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		if err := runRestoreApply(context.Background(), restoreApplyOptions{JSON: true}, &out); err == nil {
			t.Fatal("应报错")
		}
		assertJSONErrorOutput(t, out)
	})
	t.Run("restore recover", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		if err := runRestoreRecover(restoreRecoverOptions{JSON: true}, &out); err == nil {
			t.Fatal("应报错")
		}
		assertJSONErrorOutput(t, out)
	})
}
