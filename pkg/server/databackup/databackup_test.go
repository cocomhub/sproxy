// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/volume"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

func TestBuildPlan_RootGraphAndOutputConflict(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	storageRoot := filepath.Join(base, "data")
	if err := os.MkdirAll(storageRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(storageRoot, "nested-vol")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(base, "outside-vol")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(base, "cache-disk")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		StorageRoot: storageRoot,
		Volumes: []config.VolumeConfig{
			{Name: "main", Root: storageRoot},
			{Name: "nested", Root: nested},
			{Name: "outside", Root: outside},
			{Name: "remote", Type: "baidupcs", Extra: map[string]any{"bduss": "fake"}},
		},
		CachePools: []config.CachePoolConfig{{Name: "pool", Storages: []config.CacheStorageConfig{{Path: cacheDir}}}},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	byID := map[string]RootSpec{}
	for _, r := range plan.Roots {
		byID[r.ID] = r
	}
	if r := byID["storage"]; r.CoveredBy != "" || !r.Exists {
		t.Fatalf("storage root 应为物理根: %+v", r)
	}
	if r := byID["volume:nested"]; r.CoveredBy != "storage" || r.RelativePath != "nested-vol" {
		t.Fatalf("嵌套静态卷应由 storage 覆盖: %+v", r)
	}
	if r := byID["volume:outside"]; r.CoveredBy != "" || !r.Exists {
		t.Fatalf("外部卷根应为物理根: %+v", r)
	}
	if r := byID["cache:pool:0"]; r.CoveredBy != "" || r.Kind != RootCache {
		t.Fatalf("cache root 应识别: %+v", r)
	}
	if err := plan.CheckOutputPath(filepath.Join(storageRoot, "backup.tar.gz")); err == nil {
		t.Fatal("输出在 storage_root 内应拒绝")
	}
	if err := plan.CheckOutputPath(filepath.Join(base, "backups", "b.tar.gz")); err != nil {
		t.Fatalf("root 外输出应允许: %v", err)
	}
	foundRemote := false
	for _, d := range plan.ExternalDependencies {
		if d.Type == "remote_volume" && d.Name == "remote" {
			foundRemote = true
		}
	}
	if !foundRemote {
		t.Fatalf("外部卷应进入 external_dependencies: %+v", plan.ExternalDependencies)
	}
}

func TestCreateVerify_FullRoundTrip(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "data")
	mustMkdir(t, filepath.Join(root, "alice", "user", "sub"))
	mustWrite(t, filepath.Join(root, "alice", "user", "a.txt"), []byte("hello backup"))
	mustWrite(t, filepath.Join(root, "alice", "user", "sub", "b.bin"), bytes.Repeat([]byte{7}, 1024))
	_ = os.Symlink("../a.txt", filepath.Join(root, "alice", "user", "sub", "link.txt")) // 无权限平台跳过
	hardA := filepath.Join(root, "alice", "user", "hard-a.txt")
	hardB := filepath.Join(root, "alice", "user", "hard-b.txt")
	mustWrite(t, hardA, []byte("same-content"))
	_ = os.Link(hardA, hardB) // 平台不支持硬链接时退化为两普通文件（核心校验仍覆盖）
	if err := os.MkdirAll(filepath.Join(root, internalLockDir), 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(root, internalLockDir, "server.lock"), []byte("lock"))

	cfg := &config.Config{
		StorageRoot:   root,
		ConfigVersion: 1,
		Volumes:       []config.VolumeConfig{{Name: "main", Root: root, Type: volume.TypeLocal}},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	cfgData := []byte("storage_root: " + root + "\n")
	var buf bytes.Buffer
	manifest, err := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: cfg.ConfigVersion, ConfigPath: "sproxy.yaml", ConfigData: cfgData,
	}, &buf)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if manifest.Config == nil || manifest.Config.SHA256 != sha256Hex(cfgData) {
		t.Fatalf("manifest config 记录不符: %+v", manifest.Config)
	}
	for _, e := range manifest.Entries {
		if strings.Contains(e.Path, internalLockDir) {
			t.Fatalf("内部锁目录不应进入归档: %+v", e)
		}
	}
	rep, err := Verify(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if rep.Format != Format || rep.Profile != ProfileFull || rep.Entries != len(manifest.Entries) {
		t.Fatalf("VerifyReport 不符: %+v", rep)
	}
	if rep.ConfigSHA256 != sha256Hex(cfgData) {
		t.Fatalf("ConfigSHA256 不符: %q", rep.ConfigSHA256)
	}
	if _, err := Verify(bytes.NewReader(buf.Bytes()[:buf.Len()/2])); err == nil {
		t.Fatal("截断归档应校验失败")
	}
}

func TestCreateVerify_ConfigProfileAndSymlinkSafety(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := &config.Config{StorageRoot: root, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileConfig)
	if err != nil {
		t.Fatalf("BuildPlan config: %v", err)
	}
	if len(plan.Roots) != 0 {
		t.Fatalf("config profile 不应打包 root: %+v", plan.Roots)
	}
	var buf bytes.Buffer
	_, err = Create(context.Background(), plan, CreateOptions{
		ConfigVersion: 1, ConfigPath: "c.yaml", ConfigData: []byte("addr: ':1'\n"),
	}, &buf)
	if err != nil {
		t.Fatalf("Create config: %v", err)
	}
	rep, err := Verify(bytes.NewReader(buf.Bytes()))
	if err != nil || rep.Profile != ProfileConfig || rep.Entries != 0 {
		t.Fatalf("Verify config: %+v err=%v", rep, err)
	}
	for _, tc := range []struct {
		rel, target string
		ok          bool
	}{
		{"a/b/link", "../c", true},
		{"link", "a/b", true},
		{"a/link", "../../outside", false},
		{"link", "/etc/passwd", false},
	} {
		err := validateSymlinkTarget(tc.rel, tc.target)
		if (err == nil) != tc.ok {
			t.Errorf("validateSymlinkTarget(%q,%q) err=%v want ok=%v", tc.rel, tc.target, err, tc.ok)
		}
	}
}

func TestMetaProfile_IncludesMetadataOnlyAndLocalState(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "data")
	outside := filepath.Join(base, "outvol")
	stateDir := filepath.Join(base, "state")
	cacheDir := filepath.Join(base, "cache")
	mustMkdir(t, filepath.Join(root, "alice", "user"))
	mustMkdir(t, filepath.Join(root, "alice", "meta", "volume"))
	mustMkdir(t, filepath.Join(root, "meta", "state"))
	mustMkdir(t, filepath.Join(root, "state"))
	mustMkdir(t, filepath.Join(root, "state", "user"))
	mustMkdir(t, filepath.Join(root, "state", "share"))
	mustWrite(t, filepath.Join(root, "state", "user", "owner-state-data.txt"), []byte("must-not-backup"))
	mustWrite(t, filepath.Join(root, "state", "share", "token.json"), []byte("{}"))
	mustWrite(t, filepath.Join(root, "alice", "user", "secret.txt"), []byte("user-content"))
	mustWrite(t, filepath.Join(root, "alice", "meta", "volume", "v.json"), []byte(`{"root":"x"}`))
	mustWrite(t, filepath.Join(root, "meta", "state", "pikpak-journal.log"), []byte("wal"))
	mustWrite(t, filepath.Join(root, "state", "local.json"), []byte("{}"))
	mustWrite(t, filepath.Join(root, "LAYOUT_VERSION"), []byte("2\n"))
	mustMkdir(t, filepath.Join(outside, "bob", "user"))
	mustMkdir(t, filepath.Join(outside, "bob", "meta"))
	mustWrite(t, filepath.Join(outside, "bob", "user", "big.bin"), []byte("large"))
	mustWrite(t, filepath.Join(outside, "bob", "meta", "checksums.json"), []byte("{}"))
	mustMkdir(t, stateDir)
	mustWrite(t, filepath.Join(stateDir, "cluster-state.json"), []byte("{}"))
	mustMkdir(t, cacheDir)
	mustWrite(t, filepath.Join(cacheDir, "cached.bin"), []byte("derived"))
	cfg := &config.Config{
		StorageRoot: root,
		Volumes: []config.VolumeConfig{
			{Name: "main", Root: root, Type: volume.TypeLocal},
			{Name: "ext", Root: outside, Type: volume.TypeLocal},
		},
		StateStore: config.StateStoreConfig{Type: "local", Dir: stateDir},
		CachePools: []config.CachePoolConfig{{Name: "pool", Storages: []config.CacheStorageConfig{{Path: cacheDir}}}},
	}
	plan, err := BuildPlan(cfg, ProfileMeta)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Roots) < 2 {
		t.Fatalf("meta root 图不完整: %+v", plan.Roots)
	}
	seenIDs := map[string]bool{}
	for _, r := range plan.Roots {
		seenIDs[r.ID] = true
		if r.Kind == RootCache {
			t.Fatalf("meta profile 不应包含缓存 root: %+v", r)
		}
	}
	if !seenIDs["storage"] || !seenIDs["volume:ext"] || !seenIDs["state_store"] {
		t.Fatalf("meta profile 应枚举 storage/本地卷/state_store: %+v", plan.Roots)
	}
	var buf bytes.Buffer
	m, err := Create(context.Background(), plan, CreateOptions{
		ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: []byte("storage_root: " + root + "\n"),
	}, &buf)
	if err != nil {
		t.Fatalf("Create meta: %v", err)
	}
	got := map[string]bool{}
	for _, e := range m.Entries {
		got[e.Root+"|"+e.Type+"|"+e.Path] = true
	}
	wantIncluded := []string{
		"storage|file|LAYOUT_VERSION",
		"storage|file|alice/meta/volume/v.json",
		"storage|file|meta/state/pikpak-journal.log",
		"storage|file|state/local.json",
		"volume:ext|file|bob/meta/checksums.json",
		"state_store|file|cluster-state.json",
		"storage|file|state/share/token.json",
	}
	for _, k := range wantIncluded {
		if !got[k] {
			t.Fatalf("meta 归档缺少 %s; entries=%v", k, got)
		}
	}
	for k := range got {
		if strings.Contains(k, "owner-state-data.txt") {
			t.Fatalf("meta 归档不应包含 owner=state 的 user 桶数据: %s", k)
		}
		if strings.Contains(k, "user/") || strings.Contains(k, "secret.txt") || strings.Contains(k, "big.bin") || strings.Contains(k, "cached.bin") {
			t.Fatalf("meta 归档不应包含用户/派生内容: %s", k)
		}
	}
	rep, err := Verify(bytes.NewReader(buf.Bytes()))
	if err != nil || rep.Profile != ProfileMeta || rep.Entries != len(m.Entries) {
		t.Fatalf("verify meta: rep=%+v err=%v", rep, err)
	}
}

func TestSidecarAndPathValidation(t *testing.T) {
	t.Parallel()
	archive := filepath.Join(t.TempDir(), "b.tar.gz")
	digest := sha256Hex([]byte("archive"))
	if err := os.WriteFile(archive, []byte("archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := SHA256File(archive)
	if err != nil || got != digest {
		t.Fatalf("SHA256File=%q err=%v", got, err)
	}
	if werr := WriteSHA256Sidecar(archive, digest); werr != nil {
		t.Fatal(werr)
	}
	sd, ok, err := ReadSHA256Sidecar(archive)
	if err != nil || !ok || sd != digest {
		t.Fatalf("sidecar=%q ok=%v err=%v", sd, ok, err)
	}
	if err := validateRelEntryPath("../escape"); err == nil {
		t.Fatal("应拒绝逃逸路径")
	}
	if _, err := cleanArchiveEntryName("sproxy-backup/../x"); err == nil {
		t.Fatal("应拒绝归档路径穿越")
	}
}

func TestBuildPlan_ExternalStateBlockerAndAccept(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := &config.Config{
		StorageRoot: root,
		StateStore: config.StateStoreConfig{
			Type:  "mongo",
			Mongo: config.MongoConfig{URI: "mongodb://127.0.0.1:27017"},
		},
		Cluster: config.ClusterConfig{Enabled: true, NodeID: "node-a", Role: config.ClusterRoleMaster},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	if len(plan.Blockers) < 2 {
		t.Fatalf("应报告 state_store 与 cluster 阻断项: %+v", plan.Blockers)
	}
	hasCluster := false
	for _, d := range plan.ExternalDependencies {
		if d.Type == "cluster" && d.Required {
			hasCluster = true
		}
	}
	if !hasCluster {
		t.Fatalf("cluster 应列为必需外部依赖: %+v", plan.ExternalDependencies)
	}
	var buf bytes.Buffer
	if _, cerr := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf); cerr == nil {
		t.Fatal("未接受外部状态阻断项时 Create 应拒绝")
	}
	buf.Reset()
	if _, cerr := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1, AcceptExternalState: true}, &buf); cerr != nil {
		t.Fatalf("显式接受后 Create 应成功: %v", err)
	}
	// config profile 不含状态数据，不应阻断
	cfgPlan, err := BuildPlan(&config.Config{StorageRoot: root, StateStore: cfg.StateStore, Cluster: cfg.Cluster}, ProfileConfig)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfgPlan.Blockers) != 0 {
		t.Fatalf("config profile 不应有阻断项: %+v", cfgPlan.Blockers)
	}
}

func TestBuildPlan_CachePendingSummary(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache-disk")
	mustMkdir(t, cacheDir)
	stateDir := filepath.Join(root, "meta", "cache")
	mustMkdir(t, stateDir)
	store, err := cache.OpenStore(filepath.Join(stateDir, "pool.json"))
	if err != nil {
		t.Fatal(err)
	}
	if putErr := store.Put(cache.Entry{
		Owner: "alice", Volume: "mydisk", Path: "alice/user/unique.txt",
		Size: 3, State: cache.StateAwaitingUpload, AccessAt: 1,
	}); putErr != nil {
		t.Fatal(putErr)
	}
	if flushErr := store.Flush(); flushErr != nil {
		t.Fatal(flushErr)
	}
	cfg := &config.Config{
		StorageRoot: root,
		CachePools: []config.CachePoolConfig{{
			Name: "pool", Storages: []config.CacheStorageConfig{{Path: cacheDir}},
		}},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.CachePending) != 1 || plan.CachePending[0].Count != 1 ||
		len(plan.CachePending[0].Samples) != 1 || plan.CachePending[0].Samples[0] != "alice/mydisk/alice/user/unique.txt" {
		t.Fatalf("缓存待上传汇总不符: %+v", plan.CachePending)
	}
	var buf bytes.Buffer
	m, err := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.CachePending) != 1 || len(m.Warnings) == 0 {
		t.Fatalf("manifest 应携带缓存待上传汇总/告警: %+v", m)
	}
}

func TestVerifyRejectsTruncatedGzipFooter(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "alice", "user"))
	mustWrite(t, filepath.Join(root, "alice", "user", "a.txt"), []byte("hello"))
	cfg := &config.Config{StorageRoot: root, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := Create(context.Background(), plan, CreateOptions{
		ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: []byte("storage_root: " + root + "\n"),
	}, &buf); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("完整归档应通过: %v", err)
	}
	truncated := append([]byte(nil), buf.Bytes()[:buf.Len()-4]...)
	if _, err := Verify(bytes.NewReader(truncated)); err == nil {
		t.Fatal("截断 gzip 尾部（CRC/ISIZE）应校验失败")
	}
}

func TestVerifyArchive_RejectsHeaderNotFirst(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Name: ArchivePrefix + "roots/storage/x", Typeflag: tar.TypeDir, Mode: 0o755, Format: tar.FormatPAX,
	}); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(bytes.NewReader(buf.Bytes())); err == nil || !strings.Contains(err.Error(), "首条") {
		t.Fatalf("非 header 首条归档应拒绝，got %v", err)
	}
}

func mustMkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWrite(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCheckFileUnchanged_DetectsSizeAndMtimeDrift(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "f.bin")
	mustWrite(t, path, []byte("abc"))
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if cerr := checkFileUnchanged(path, before, before); cerr != nil {
		t.Fatalf("未变化应通过: %v", cerr)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if werr := os.WriteFile(path, []byte("abcd"), 0o600); werr != nil {
		t.Fatal(werr)
	}
	sizeAfter, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if cerr := checkFileUnchanged(path, after, sizeAfter); cerr == nil || !strings.Contains(cerr.Error(), "大小") {
		t.Fatalf("大小变化应拒绝: %v", cerr)
	}
	if werr := os.WriteFile(path, []byte("abcd"), 0o600); werr != nil {
		t.Fatal(werr)
	}
	newMtime := time.Unix(1800000000, 0)
	if cerr := os.Chtimes(path, newMtime, newMtime); cerr != nil {
		t.Fatal(cerr)
	}
	mtimeAfter, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if cerr := checkFileUnchanged(path, sizeAfter, mtimeAfter); cerr == nil || !strings.Contains(cerr.Error(), "mtime") {
		t.Fatalf("mtime 变化应拒绝: %v", cerr)
	}
}

func TestBuildPlanWithOptions_ExternalSnapshotRootClearsStateBlocker(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "data")
	mustMkdir(t, filepath.Join(root, "alice", "user"))
	mustWrite(t, filepath.Join(root, "alice", "user", "a.txt"), []byte("x"))
	snapshot := filepath.Join(base, "mongodump")
	mustMkdir(t, snapshot)
	mustWrite(t, filepath.Join(snapshot, "state.json"), []byte("{}"))
	cfg := &config.Config{
		StorageRoot: root,
		StateStore:  config.StateStoreConfig{Type: "mongo", Mongo: config.MongoConfig{URI: "mongodb://127.0.0.1:27017"}},
	}
	plan, err := BuildPlanWithOptions(cfg, ProfileFull, PlanOptions{ExternalStateSnapshot: snapshot})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range plan.Blockers {
		if strings.Contains(b, "state_store") {
			t.Fatalf("提供外部快照后不应再阻断 state_store: %+v", plan.Blockers)
		}
	}
	found := false
	for _, r := range plan.Roots {
		if r.ID == "external_state_snapshot" && r.Kind == RootStateStore {
			found = true
		}
	}
	if !found {
		t.Fatalf("外部快照应作为 RootStateStore 纳入 root 图: %+v", plan.Roots)
	}
	var buf bytes.Buffer
	m, err := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf)
	if err != nil {
		t.Fatalf("Create with snapshot: %v", err)
	}
	hasEntry := false
	for _, e := range m.Entries {
		if e.Root == "external_state_snapshot" && e.Path == "state.json" {
			hasEntry = true
		}
	}
	if !hasEntry {
		t.Fatalf("manifest 应包含外部快照条目: %+v", m.Entries)
	}
	if _, verr := Verify(bytes.NewReader(buf.Bytes())); verr != nil {
		t.Fatalf("Verify: %v", verr)
	}
	// config profile 不允许
	if _, err := BuildPlanWithOptions(cfg, ProfileConfig, PlanOptions{ExternalStateSnapshot: snapshot}); err == nil {
		t.Fatal("config profile 不应接受外部快照")
	}
}

func TestCanonicalRootPathAndOutputCheckFollowSymlinkAncestors(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	realRoot := filepath.Join(base, "real-root")
	mustMkdir(t, realRoot)
	link := filepath.Join(base, "link-root")
	if err := os.Symlink(realRoot, link); err != nil {
		t.Skipf("当前环境无法创建目录符号链接: %v", err)
	}
	want := filepath.Join(realRoot, "future", "out.tar.gz")
	if got := canonicalRootPath(filepath.Join(link, "future", "out.tar.gz")); got != want {
		t.Fatalf("canonicalRootPath 未解析已存在祖先 symlink: got %q want %q", got, want)
	}
	cfg := &config.Config{StorageRoot: realRoot}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.CheckOutputPath(filepath.Join(link, "future", "out.tar.gz")); err == nil {
		t.Fatal("经 symlink 指向被备份 root 内的输出路径应拒绝")
	}
}

func TestReadSHA256Sidecar_RejectsNonHexDigest(t *testing.T) {
	t.Parallel()
	archive := filepath.Join(t.TempDir(), "a.tar.gz")
	if err := os.WriteFile(archive+".sha256", []byte(strings.Repeat("z", 64)+"  a.tar.gz\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ReadSHA256Sidecar(archive); err == nil || !ok {
		t.Fatalf("非 hex 摘要应报错，got ok=%v err=%v", ok, err)
	}
}

func TestScanAwaitingSidecarFile_WorksWithoutMainManifest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	side := filepath.Join(dir, "pool.awaiting_upload.json")
	body := `{"version":3,"locals_complete":true,"entries":[` +
		`{"Owner":"alice","Volume":"vol","Path":"alice/user/a","State":"awaiting_upload"},` +
		`{"Owner":"bob","Volume":"vol","Path":"bob/user/b","State":"clean"}]}`
	if err := os.WriteFile(side, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	summary, warn := scanPoolPending(dir, "pool")
	if warn != "" || summary.Count != 1 || len(summary.Samples) != 1 || summary.Samples[0] != "alice/vol/alice/user/a" {
		t.Fatalf("仅侧文件时待上传汇总不符: summary=%+v warn=%q", summary, warn)
	}
}

func TestCompareEntries_RejectsModeAndMtimeMismatch(t *testing.T) {
	t.Parallel()
	exp := Entry{Root: "storage", Path: "a.txt", Type: "file", Size: 1, SHA256: "aa", Mode: 0o600, MtimeNS: 100}
	act := exp
	if err := compareEntries(exp, act); err != nil {
		t.Fatalf("相同条目应通过: %v", err)
	}
	act.Mode = 0o644
	if err := compareEntries(exp, act); err == nil {
		t.Fatal("mode 不一致应拒绝")
	}
	act = exp
	act.MtimeNS = 200
	if err := compareEntries(exp, act); err == nil {
		t.Fatal("mtime 不一致应拒绝")
	}
}

func TestBuildPlan_LegacyExtraRootAndSecretsVolume(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "storage")
	keys := filepath.Join(base, "keys")
	mustMkdir(t, filepath.Join(root, "alice", "user"))
	mustWrite(t, filepath.Join(root, "alice", "user", "a.txt"), []byte("x"))
	mustMkdir(t, filepath.Join(keys, "secrets"))
	mustWrite(t, filepath.Join(keys, "secrets", "datakey"), []byte("key"))
	cfg := &config.Config{
		StorageRoot: root,
		Volumes: []config.VolumeConfig{
			{Name: "default", Type: volume.TypeLocal, Extra: map[string]any{"root": root}},
			{Name: "mykeys", Type: "secrets", Extra: map[string]any{"target": "local", "root": keys}},
			{Name: "mydisk", Type: "baidupcs", Extra: map[string]any{"root": "/remote"}},
		},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	var secrets *RootSpec
	for i := range plan.Roots {
		if plan.Roots[i].ID == "volume:mykeys" {
			secrets = &plan.Roots[i]
		}
	}
	if secrets == nil || secrets.Kind != RootSecrets || secrets.OriginalPath != canonicalRootPath(keys) {
		t.Fatalf("静态 secrets 卷 root 应作为 RootSecrets 枚举: %+v", plan.Roots)
	}
	var buf bytes.Buffer
	m, err := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range m.Entries {
		if e.Root == "volume:mykeys" && e.Path == "secrets/datakey" {
			found = true
		}
	}
	if !found {
		t.Fatalf("full 归档应包含 secrets 卷密钥文件: %+v", m.Entries)
	}
	if _, verr := Verify(bytes.NewReader(buf.Bytes())); verr != nil {
		t.Fatalf("Verify: %v", verr)
	}
	metaPlan, err := BuildPlan(cfg, ProfileMeta)
	if err != nil {
		t.Fatal(err)
	}
	var metaBuf bytes.Buffer
	if _, cerr := Create(context.Background(), metaPlan, CreateOptions{ConfigVersion: 1}, &metaBuf); cerr != nil {
		t.Fatal(cerr)
	}
	meta, _, err := VerifyArchive(bytes.NewReader(metaBuf.Bytes()))
	if err != nil {
		t.Fatalf("meta VerifyArchive: %v", err)
	}
	found = false
	for _, e := range meta.Entries {
		if e.Root == "volume:mykeys" && e.Path == "secrets/datakey" {
			found = true
		}
	}
	if !found {
		t.Fatalf("meta 归档应包含 secrets 卷密钥文件: %+v", meta.Entries)
	}
}

func TestCreate_RejectsOutOfRootSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "alice", "user"))
	link := filepath.Join(root, "alice", "user", "escape")
	if err := os.Symlink("../../../outside", link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	cfg := &config.Config{StorageRoot: root, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf); err == nil ||
		!strings.Contains(err.Error(), "不安全") {
		t.Fatalf("越界 symlink 应拒绝归档, got %v", err)
	}
}

func TestCreate_RejectsSpecialFile(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Unix FIFO")
	}
	mkfifo, err := exec.LookPath("mkfifo")
	if err != nil {
		t.Skip("mkfifo not available")
	}
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "alice", "user"))
	fifo := filepath.Join(root, "alice", "user", "pipe.fifo")
	if out, ferr := exec.Command(mkfifo, fifo).CombinedOutput(); ferr != nil {
		t.Skipf("mkfifo failed: %v %s", ferr, out)
	}
	cfg := &config.Config{StorageRoot: root, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf); err == nil ||
		!strings.Contains(err.Error(), "不支持的条目类型") {
		t.Fatalf("FIFO 特殊文件应 fail-closed 拒绝, got %v", err)
	}
}

func TestCreate_RejectsUnixSocket(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Unix socket")
	}
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "alice", "user"))
	sockPath := filepath.Join(root, "alice", "user", "s.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Skipf("unix socket unsupported: %v", err)
	}
	defer ln.Close()
	cfg := &config.Config{StorageRoot: root, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, cerr := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf); cerr == nil ||
		!strings.Contains(cerr.Error(), "不支持的条目类型") {
		t.Fatalf("Unix socket 特殊文件应 fail-closed 拒绝, got %v", cerr)
	}
}

type failingWriter struct {
	remaining int
	err       error
}

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.remaining <= 0 {
		return 0, w.err
	}
	if len(p) > w.remaining {
		n := w.remaining
		w.remaining = 0
		return n, w.err
	}
	w.remaining -= len(p)
	return len(p), nil
}

func TestCreate_PropagatesWriterFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "alice", "user"))
	mustWrite(t, filepath.Join(root, "alice", "user", "a.txt"), []byte("content"))
	cfg := &config.Config{StorageRoot: root, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := errors.New("disk full")
	for _, limit := range []int{0, 1, 16, 128} {
		w := &failingWriter{remaining: limit, err: writeErr}
		if _, cerr := Create(context.Background(), plan, CreateOptions{
			ConfigVersion: 1, ConfigPath: "sproxy.yaml", ConfigData: []byte("storage_root: " + root + "\n"),
		}, w); cerr == nil {
			t.Fatalf("writer limit=%d 应传播写入错误", limit)
		}
	}
}

func TestBuildPlan_ExternalFileDependenciesComplete(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	root := filepath.Join(base, "storage")
	mustMkdir(t, root)
	cfg := &config.Config{
		StorageRoot: root,
		Logging:     config.LoggingConfig{File: "/logs/sproxy.log"},
		TLS: config.TLSConfig{
			CertFile: "/tls/fullchain.pem",
			KeyFile:  "/tls/privkey.pem",
			ClientCA: "/tls/client-ca.pem",
		},
		CredentialStore: config.CredentialStoreConfig{
			MasterKeyFile: "/keys/master.key",
			Vault: config.VaultConfig{
				TokenFile: "/vault/token",
				CAFile:    "/vault/ca.pem",
			},
		},
		Hub: config.HubConfig{
			PersistFile:      "/hub/state.json",
			DHTPersistFile:   "/hub/dht.json",
			XferIdentityFile: "/hub/identity.json",
			Federation: config.FederationConfig{
				PersistFile: "/hub/federation.json",
				Peers:       []config.FederationPeerConfig{{CAFile: "/hub/peer-ca.pem"}},
			},
		},
		Volumes: []config.VolumeConfig{{
			Name: "vaultvol", Type: "local",
			Extra: map[string]any{
				"encrypt_key_file": "/keys/vol.key",
				"binary_path":      "/usr/local/bin/backend",
			},
		}},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"logging.file":                      "/logs/sproxy.log",
		"tls.cert_file":                     "/tls/fullchain.pem",
		"tls.key_file":                      "/tls/privkey.pem",
		"tls.client_ca":                     "/tls/client-ca.pem",
		"credential_store.master_key_file":  "/keys/master.key",
		"credential_store.vault.token_file": "/vault/token",
		"credential_store.vault.ca_file":    "/vault/ca.pem",
		"hub.persist_file":                  "/hub/state.json",
		"hub.dht_persist_file":              "/hub/dht.json",
		"hub.xfer_identity_file":            "/hub/identity.json",
		"hub.federation.persist_file":       "/hub/federation.json",
		"hub.federation.peers[0].ca_file":   "/hub/peer-ca.pem",
		"volume:vaultvol.encrypt_key_file":  "/keys/vol.key",
		"volume:vaultvol.binary_path":       "/usr/local/bin/backend",
	}
	got := map[string]string{}
	for _, dep := range plan.ExternalDependencies {
		if dep.Type != "external_file" {
			continue
		}
		if _, ok := want[dep.Name]; ok {
			got[dep.Name] = dep.Path
		}
	}
	if len(got) != len(want) {
		t.Fatalf("外部文件依赖不完整: got=%v want=%v", got, want)
	}
	for name, path := range want {
		if got[name] != path {
			t.Fatalf("外部文件依赖 %s path=%q want %q", name, got[name], path)
		}
	}
	manifest := Manifest{Format: Format, Profile: ProfileFull, ExternalDependencies: plan.ExternalDependencies}
	rp, err := BuildRestorePlan(filepath.Join(base, "a.tar.gz"), manifest, RestoreOptions{
		JournalPath: filepath.Join(base, "journal.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(rp.Warnings, "\n")
	for _, path := range want {
		if !strings.Contains(joined, path) {
			t.Fatalf("restore plan warnings 缺少外部文件路径 %q: %v", path, rp.Warnings)
		}
	}
}

func TestValidateManifestLimitsAndLongEntryName(t *testing.T) {
	t.Parallel()
	if err := validateManifestLimits(Manifest{Roots: make([]RootSpec, maxArchiveRoots+1)}); err == nil ||
		!strings.Contains(err.Error(), "roots 数量过多") {
		t.Fatalf("超多 roots 应拒绝, got %v", err)
	}
	if err := validateManifestLimits(Manifest{Entries: []Entry{{Root: "storage", Path: strings.Repeat("a", maxArchiveEntryNameBytes+1), Type: "file"}}}); err == nil ||
		!strings.Contains(err.Error(), "路径过长") {
		t.Fatalf("超长条目路径应拒绝, got %v", err)
	}
	if _, err := cleanArchiveEntryName(strings.Repeat("a", maxArchiveEntryNameBytes+1)); err == nil ||
		!strings.Contains(err.Error(), "归档路径过长") {
		t.Fatalf("超长 archive 条目名应拒绝, got %v", err)
	}
	plan := &Plan{Profile: ProfileFull, Roots: make([]RootSpec, maxArchiveRoots+1)}
	if err := validateCreateInput(plan, CreateOptions{}); err == nil ||
		!strings.Contains(err.Error(), "备份 root 数量过多") {
		t.Fatalf("Create 应拒绝超多 roots, got %v", err)
	}
}

func TestMetaProfileLayout_AuthoritativeCoverage(t *testing.T) {
	t.Parallel()
	spec := MetaProfileLayoutSpec()
	if spec.LayoutVersionFile != "LAYOUT_VERSION" || spec.OwnerMetaSubdir != "meta" {
		t.Fatalf("meta layout 常量漂移: %+v", spec)
	}
	if strings.Join(spec.TopLevelRoots, ",") != "meta,state" {
		t.Fatalf("meta layout top roots 漂移: %+v", spec.TopLevelRoots)
	}
	buckets := storage.ReservedBucketNames()
	var excluded []string
	for _, b := range buckets {
		if b != "meta" {
			excluded = append(excluded, b)
		}
	}
	slices.Sort(excluded)
	if strings.Join(spec.ExcludedBuckets, ",") != strings.Join(excluded, ",") {
		t.Fatalf("meta layout 排除桶漂移: got=%v want=%v", spec.ExcludedBuckets, excluded)
	}
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "state"))
	mustMkdir(t, filepath.Join(root, "alice", "meta", "volume"))
	mustMkdir(t, filepath.Join(root, "stranger", "meta", "deep"))
	mustWrite(t, filepath.Join(root, "LAYOUT_VERSION"), []byte("2\n"))
	mustWrite(t, filepath.Join(root, "stranger.txt"), []byte("x"))
	mustWrite(t, filepath.Join(root, "state", "top.json"), []byte("{}"))
	mustWrite(t, filepath.Join(root, "alice", "meta", "volume", "v.json"), []byte("{}"))
	mustWrite(t, filepath.Join(root, "stranger", "meta", "deep", "x.json"), []byte("{}"))
	var include, exclude []string
	for _, b := range buckets {
		mustMkdir(t, filepath.Join(root, b))
		mustMkdir(t, filepath.Join(root, "alice", b))
		mustMkdir(t, filepath.Join(root, "state", b))
		mustMkdir(t, filepath.Join(root, "meta", b))
		mustMkdir(t, filepath.Join(root, "alice", "meta", b))
		mustWrite(t, filepath.Join(root, b, "data.bin"), []byte("x"))
		mustWrite(t, filepath.Join(root, "alice", b, "data.bin"), []byte("x"))
		mustWrite(t, filepath.Join(root, "state", b, "data.bin"), []byte("x"))
		mustWrite(t, filepath.Join(root, "meta", b, "data.bin"), []byte("x"))
		mustWrite(t, filepath.Join(root, "alice", "meta", b, "data.bin"), []byte("x"))
		include = append(include,
			"meta/"+b+"/data.bin",
			"alice/meta/"+b+"/data.bin",
		)
		if b == "meta" {
			include = append(include, "meta/data.bin", "alice/meta/data.bin", "state/meta/data.bin")
			continue
		}
		exclude = append(exclude,
			b+"/data.bin",
			"alice/"+b+"/data.bin",
			"state/"+b+"/data.bin",
		)
	}
	cfg := &config.Config{StorageRoot: root}
	plan, err := BuildPlan(cfg, ProfileMeta)
	if err != nil {
		t.Fatal(err)
	}
	if plan.MetaLayout == nil || strings.Join(plan.MetaLayout.ExcludedBuckets, ",") != strings.Join(spec.ExcludedBuckets, ",") {
		t.Fatalf("plan 应输出权威 meta layout: %+v", plan.MetaLayout)
	}
	var buf bytes.Buffer
	m, err := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf)
	if err != nil {
		t.Fatalf("Create meta: %v", err)
	}
	got := map[string]bool{}
	for _, e := range m.Entries {
		if e.Root == "storage" && e.Type == "file" {
			got[e.Path] = true
		}
	}
	for _, p := range append(include, "LAYOUT_VERSION", "state/top.json", "alice/meta/volume/v.json", "stranger/meta/deep/x.json") {
		if !got[p] {
			t.Fatalf("meta 归档缺少权威路径 %s", p)
		}
	}
	for _, p := range append(exclude, "stranger.txt") {
		if got[p] {
			t.Fatalf("meta 归档不应包含非元数据路径 %s", p)
		}
	}
}

func TestCollectExternalFiles_WarnsExcludedLoggingAndBinary(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "data")
	mustMkdir(t, root)
	cert := filepath.Join(base, "cert.pem")
	mustWrite(t, cert, []byte("CERT"))
	logFile := filepath.Join(base, "sproxy.log")
	mustWrite(t, logFile, []byte("LOG"))
	bin := filepath.Join(base, "plugin.bin")
	mustWrite(t, bin, []byte("BIN"))
	cfg := &config.Config{
		StorageRoot: root,
		Logging:     config.LoggingConfig{File: logFile},
		TLS:         config.TLSConfig{CertFile: cert},
		Volumes: []config.VolumeConfig{{
			Name: "v1", Type: "webdav", Extra: map[string]any{"binary_path": bin},
		}},
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	specs, warnings, err := CollectExternalFiles(cfg, plan)
	if err != nil {
		t.Fatalf("CollectExternalFiles: %v", err)
	}
	if len(specs) != 1 || specs[0].Name != "tls.cert_file" {
		t.Fatalf("仅 TLS 证书应纳入外部文件: %+v", specs)
	}
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, "logging.file") || !strings.Contains(joined, "volume:v1.binary_path") {
		t.Fatalf("应告警未纳入的 logging.file/binary_path: %s", joined)
	}
}

func TestVerifyArchiveFile_ReportsDigestSizeAndMetadata(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := &config.Config{StorageRoot: root, ConfigVersion: 1}
	if err := os.MkdirAll(filepath.Join(root, "user"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "user", "a.txt"), []byte("verify-meta"), 0o600); err != nil {
		t.Fatal(err)
	}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatalf("BuildPlan: %v", err)
	}
	var buf bytes.Buffer
	if _, cerr := Create(context.Background(), plan, CreateOptions{
		ToolVersion: "test", ConfigVersion: cfg.ConfigVersion, ConfigPath: "sproxy.yaml", ConfigData: []byte("storage_root: " + root + "\n"),
	}, &buf); cerr != nil {
		t.Fatalf("Create: %v", cerr)
	}
	archive := filepath.Join(t.TempDir(), "a.tar.gz")
	if werr := os.WriteFile(archive, buf.Bytes(), 0o600); werr != nil {
		t.Fatal(werr)
	}
	_, rep, err := VerifyArchiveFile(archive, nil, "")
	if err != nil {
		t.Fatalf("VerifyArchiveFile: %v", err)
	}
	if rep.ArchiveSHA256 != sha256Hex(buf.Bytes()) {
		t.Fatalf("ArchiveSHA256=%q want %q", rep.ArchiveSHA256, sha256Hex(buf.Bytes()))
	}
	if rep.ArchiveBytes != int64(buf.Len()) {
		t.Fatalf("ArchiveBytes=%d want %d", rep.ArchiveBytes, buf.Len())
	}
	if rep.SourceOS == "" || rep.CreatedAt == "" {
		t.Fatalf("缺少 source_os/created_at: %+v", rep)
	}
}
