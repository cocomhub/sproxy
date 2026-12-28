// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

import (
	"context"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/testutil"
)

// TestPurgeTrashEntry_RejectsTraversalOutsideTrash 回收站路径必须先做路径归一校验：
// `trash/../user/x.__deleted__1` 经 os.Root 可解析到 user 桶真实文件，旧 PurgeTrashEntry
// 只检查前缀/后缀，会把 trash 外的用户文件当回收站条目删除（路径穿越越权删除）。
func TestPurgeTrashEntry_RejectsTraversalOutsideTrash(t *testing.T) {
	t.Parallel()
	env := newDirsEnv(t)
	env.enableWriteDefaults()
	const name = "x.__deleted__1"
	body := "victim"
	if _, err := env.svc.WriteFile(context.Background(), WriteFileInput{
		Owner: "alice", RemotePath: name,
		ExpectedChecksum: testutil.SHA256Hex([]byte(body)), ClientSize: int64(len(body)),
	}, strings.NewReader(body)); err != nil {
		t.Fatalf("WriteFile victim: %v", err)
	}
	bad := "trash/../user/" + name
	if err := env.svc.PurgeTrashEntry(context.Background(), "alice", "", bad); err == nil {
		t.Fatalf("路径穿越回收站条目应拒绝，实际成功")
	}
	if _, serr := env.tenantFor("alice").Root().Stat("user/" + name); serr != nil {
		t.Fatalf("trash 外用户文件不得被删除: %v", serr)
	}
}
