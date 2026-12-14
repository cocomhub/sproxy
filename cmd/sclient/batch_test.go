// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestPrintBatchResults(t *testing.T) {
	tests := []struct {
		name    string
		results []batchOperationResult
	}{
		{
			name: "all_ok",
			results: []batchOperationResult{
				{Name: "file1.txt", Success: true, Message: "OK"},
				{Name: "file2.txt", Success: true, Message: "OK"},
			},
		},
		{
			name: "mixed",
			results: []batchOperationResult{
				{Name: "good.txt", Success: true, Message: "OK"},
				{Name: "bad.txt", Success: false, Message: "not found"},
			},
		},
		{
			name:    "empty",
			results: []batchOperationResult{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf strings.Builder
			printBatchResults(tt.results, &buf)
			// 契约：每条结果一行 `[OK|FAIL] <name>: <message>`；空输入输出为空。
			//
			// 此前这里写 `io.Discard` 且**无任何断言** —— 函数改成什么都不打印也照样绿
			// （`TestPrintBatchResults` 名字承诺的东西从未被验证）。
			got := buf.String()
			if len(tt.results) == 0 {
				if got != "" {
					t.Fatalf("空结果不应打印任何内容，got %q", got)
				}
				return
			}
			for _, r := range tt.results {
				wantStatus := "OK"
				if !r.Success {
					wantStatus = "FAIL"
				}
				want := fmt.Sprintf("[%s] %s: %s", wantStatus, r.Name, r.Message)
				if !strings.Contains(got, want) {
					t.Fatalf("输出缺少 %q，got %q", want, got)
				}
			}
		})
	}
}

func TestCountBatchSuccess(t *testing.T) {
	tests := []struct {
		name  string
		input []batchOperationResult
		want  int
	}{
		{"all success", []batchOperationResult{{Success: true}, {Success: true}, {Success: true}}, 3},
		{"none success", []batchOperationResult{{Success: false}, {Success: false}}, 0},
		{"mixed", []batchOperationResult{{Success: true}, {Success: false}, {Success: true}}, 2},
		{"empty", []batchOperationResult{}, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := countBatchSuccess(tt.input); got != tt.want {
				t.Errorf("countBatchSuccess() = %d, want %d", got, tt.want)
			}
		})
	}
}
