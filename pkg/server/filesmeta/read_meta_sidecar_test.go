// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package filesmeta

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files/meta"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// newRawMetaFixture 建一个最小卷根 + 已写 sidecar，返回 (root, mrel)。
func newRawMetaFixture(t *testing.T) (*storage.Root, string, string) {
	t.Helper()
	dir := t.TempDir()
	root, err := storage.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	const rel = "user/a.bin"
	mrel := meta.MetaPath(rel)
	if wErr := os.MkdirAll(dir+"/meta/user", 0o755); wErr != nil {
		t.Fatalf("MkdirAll: %v", wErr)
	}
	if wErr := os.WriteFile(dir+"/"+mrel, []byte("{}"), 0o644); wErr != nil {
		t.Fatalf("WriteFile: %v", wErr)
	}
	return root, mrel, dir
}

// TestReadMetaSidecarBytes_Guards 钉住**唯一实现**的四个前置语义：
//   - ctx 已取消 ⇒ 立即返回 ctx 错误（不白读一遍 sidecar）；
//   - root 为 nil ⇒ os.ErrNotExist（未持存储不是「读失败」）；
//   - 真缺失 ⇒ os.ErrNotExist；
//   - 超上限 ⇒ 报错且**不截断**（限读上限+1 才能判定，截断会静默产出畸形 meta）。
func TestReadMetaSidecarBytes_Guards(t *testing.T) {
	t.Parallel()
	root, mrel, dir := newRawMetaFixture(t)

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ReadMetaSidecarBytes(canceled, root, mrel); !errors.Is(err, context.Canceled) {
		t.Fatalf("ctx 取消时必须返回 context.Canceled，got %v", err)
	}

	if _, err := ReadMetaSidecarBytes(context.Background(), nil, mrel); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("root 为 nil 时必须返回 os.ErrNotExist，got %v", err)
	}

	if _, err := ReadMetaSidecarBytes(context.Background(), root, meta.MetaPath("user/none.bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sidecar 缺失时必须返回 os.ErrNotExist，got %v", err)
	}

	// 恰好等于上限 ⇒ 成功（边界不算超限）。
	exact := bytes.Repeat([]byte("x"), int(meta.MaxMetaSidecarBytes()))
	if wErr := os.WriteFile(dir+"/"+mrel, exact, 0o644); wErr != nil {
		t.Fatalf("WriteFile: %v", wErr)
	}
	got, err := ReadMetaSidecarBytes(context.Background(), root, mrel)
	if err != nil {
		t.Fatalf("恰好等于上限必须成功，got %v", err)
	}
	if !bytes.Equal(got, exact) {
		t.Fatalf("内容被截断/改写：len=%d want=%d", len(got), len(exact))
	}

	// 上限 +1 ⇒ 报超限错误（不是静默截断）。
	over := bytes.Repeat([]byte("y"), int(meta.MaxMetaSidecarBytes())+1)
	if wErr := os.WriteFile(dir+"/"+mrel, over, 0o644); wErr != nil {
		t.Fatalf("WriteFile: %v", wErr)
	}
	_, oerr := ReadMetaSidecarBytes(context.Background(), root, mrel)
	if oerr == nil || !strings.Contains(oerr.Error(), "上限") {
		t.Fatalf("超过上限必须报错并说明上限，got %v", oerr)
	}
}
