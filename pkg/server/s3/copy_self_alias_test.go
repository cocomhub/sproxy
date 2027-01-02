// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

// attachDefaultBucket 给夹具挂上「默认卷也作为命名桶可寻址」的卷集合：卷根 = <parent>，
// 租户根 = <parent>/<owner>；同时把夹具 TenantFor 指向该租户根（与原布局同源）。
func attachDefaultBucket(t *testing.T, f *testFixture) {
	t.Helper()
	parent := t.TempDir()
	tenantDir := filepath.Join(parent, testS3Owner)
	if err := os.MkdirAll(tenantDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	volRoot, err := storage.OpenRoot(parent)
	if err != nil {
		t.Fatalf("OpenRoot(vol): %v", err)
	}
	t.Cleanup(func() { _ = volRoot.Close() })
	tenantRoot, err := storage.OpenRoot(tenantDir)
	if err != nil {
		t.Fatalf("OpenRoot(tenant): %v", err)
	}
	t.Cleanup(func() { _ = tenantRoot.Close() })
	tnt, err := storage.NewTenant(testS3Owner, tenantRoot)
	if err != nil {
		t.Fatalf("NewTenant: %v", err)
	}
	set := registry.NewSet([]volume.Volume{{Name: "default"}}, map[string]*storage.Root{"default": volRoot}, nil, nil, "default")
	t.Cleanup(func() { _ = set.Close() })
	f.root = tenantRoot
	f.tenant = tnt
	f.svc.d.TenantFor = func(string) *storage.Tenant { return tnt }
	f.svc.d.Volumes = set
}

// TestCopyAndUploadPartCopy_RejectSameObjectViaDefaultBucketAlias 锁定同对象判据必须
// 规范化默认桶：`/default/self.bin`（显式默认桶）与 `/s3/self.bin`（默认桶隐式）是同一对象，
// 源=目标必须 400；旧实现直接比较 `src.Volume`("default") == `dstVol`("") ⇒ 不相等，静默成功。
func TestCopyAndUploadPartCopy_RejectSameObjectViaDefaultBucketAlias(t *testing.T) {
	t.Parallel()
	f := newTestFixture(t)
	attachDefaultBucket(t, f)
	data := []byte("same-object-data")
	f.writeUserFile("self.bin", data)

	// UploadPartCopy：显式默认桶源路径 vs 隐式默认桶目标。
	uploadID := f.initiate("self.bin")
	rec := f.putPartCopy("self.bin", uploadID, 1, "/default/self.bin", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("UploadPartCopy 默认桶别名同源应 400，got %d body=%q", rec.Code, rec.Body.String())
	}
	if f.exists(f.partRel(uploadID, 1)) {
		t.Fatal("源=目标被拒时不得落 part")
	}

	// CopyObject：同上，且不得覆盖目标。
	rec2 := f.putCopyHeaders("self.bin", map[string]string{"x-amz-copy-source": "/default/self.bin"})
	if rec2.Code != http.StatusBadRequest {
		t.Fatalf("CopyObject 默认桶别名同源应 400，got %d body=%q", rec2.Code, rec2.Body.String())
	}
	if got := f.readUserFile(t, "self.bin"); string(got) != string(data) {
		t.Fatalf("源=目标被拒后目标内容被改写: %q", got)
	}
}
