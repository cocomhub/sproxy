// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package cloudtasks

import (
	"os"
	"testing"

	"github.com/cocomhub/sproxy/pkg/cloud"
	"github.com/cocomhub/sproxy/pkg/rootfs"
	"github.com/cocomhub/sproxy/pkg/storage"
)

// TestArchiveTaskSource_UsesPlaintextSizeOnEncryptedCloudBucket 锁定归档源大小口径：
// cloud 桶位于 at-rest 加密卷时 root.Stat().Size() 是密文字节（含每块加密开销），
// 归档总量/配额/cloud_archive_max_bytes 预估必须取用户可见明文长度（rootfs.UserVisibleSize），
// 否则临界大小被误判超限 400 / 多预留。
func TestArchiveTaskSource_UsesPlaintextSizeOnEncryptedCloudBucket(t *testing.T) {
	t.Parallel()
	root, err := storage.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if serr := root.SetEncryption(make([]byte, 32)); serr != nil {
		t.Fatalf("SetEncryption: %v", serr)
	}
	tnt, terr := storage.NewTenant("alice", root)
	if terr != nil {
		t.Fatalf("NewTenant: %v", terr)
	}
	if merr := root.MkdirAll("cloud/t1", 0o755); merr != nil {
		t.Fatalf("MkdirAll: %v", merr)
	}
	rel, ok := tnt.FeatureRel("cloud", "t1/EXAMPLE-file.bin")
	if !ok {
		t.Fatal("FeatureRel failed")
	}
	body := make([]byte, 1000)
	for i := range body {
		body[i] = byte(i)
	}
	w, werr := rootfs.WriteUserVisible(root, rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if werr != nil {
		t.Fatalf("WriteUserVisible: %v", werr)
	}
	if _, werr := w.Write(body); werr != nil {
		_ = w.Close()
		t.Fatalf("Write: %v", werr)
	}
	if cerr := w.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	phys := 0
	if info, serr := root.Stat(rel); serr == nil && info != nil {
		phys = int(info.Size())
	}
	if phys <= len(body) {
		t.Fatalf("夹具前提失败：密文大小 %d 应大于明文 %d", phys, len(body))
	}
	tasks := &stubTasks{tasks: map[string]*cloud.CloudTask{
		"t1": {ID: "t1", Owner: "alice", Filename: "EXAMPLE-file.bin", Status: "completed"},
	}}
	svc := New(Deps{Tasks: tasks, Tenants: perOwnerTenants{"alice": tnt}})
	_, size, skip := svc.archiveTaskSource("alice", "t1")
	if skip {
		t.Fatal("合法加密卷源文件不应被跳过")
	}
	if size != int64(len(body)) {
		t.Fatalf("归档源大小=%d，want 明文长度 %d（旧实现返回密文 %d）", size, len(body), phys)
	}
}
