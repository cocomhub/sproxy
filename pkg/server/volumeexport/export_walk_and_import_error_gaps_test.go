// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumeexport

// export_walk_and_import_error_gaps_test.go 补齐 volumeexport 剩余低覆盖分支：
//   - writeImportBlob（85.7%）：**回归：未注入 fileService 时返回 errNotWired 而非 nil 调用 panic**；
//     blob 打开失败；
//   - importOneFile（71.7%）：非 user/ 前缀、路径非法/父段/缺文件名、manifest checksum/size 不符、
//     blob checksum 失败、localFileExists 未注入/返回错误、已存在跳过、覆盖但未注入服务；
//   - spoolImportEntry / readImportManifest（72.2%/75%）：超上限/负大小/CreateTemp 失败/读失败/短读/成功；
//   - importEntryMTime / manifestChecksumMismatch / manifestSizeMismatch / checksums 访问器；
//   - volumeUserWalker.walk / addFile（66.7%/71.4%）：深度超限 / ReadDir 非不存在错误 / 不存在目录 /
//     DirEntry.Info 失败 / 非 user/ 前缀 / 正常加入；ListSources 未装配分支。

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/storage"
)

func newSpoolTestBlob(t *testing.T, content string) importBlob {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "blob-*")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	path := f.Name()
	if _, werr := f.WriteString(content); werr != nil {
		_ = f.Close()
		t.Fatalf("WriteString: %v", werr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	return importBlob{path: path, size: int64(len(content))}
}

func newImportOneFileCtx(name string, blob importBlob, res *ImportResult) *importEntryCtx {
	r := httptest.NewRequest(http.MethodPost, "/api/volumes/import", nil)
	return &importEntryCtx{
		r: r, owner: "alice", name: name, blob: blob, res: res,
		manifestCS: map[string]string{}, manifestSize: map[string]int64{}, manifestMT: map[string]int64{},
	}
}

func TestWriteImportBlob_NilServiceAndOpenErrors(t *testing.T) {
	t.Parallel()
	blob := newSpoolTestBlob(t, "data")
	// 回归：未注入 fileService 时必须返回 errNotWired（此前直接 nil 调用 panic）。
	if err := (&Service{}).writeImportBlob(context.Background(), blob, files.WriteFileInput{}); !errors.Is(err, errNotWired) {
		t.Fatalf("未注入 fileService 应 errNotWired，got %v", err)
	}
	// blob 打开失败 ⇒ 返回打开错误。
	missing := importBlob{path: filepath.Join(t.TempDir(), "missing.bin"), size: 1}
	if err := (&Service{}).writeImportBlob(context.Background(), missing, files.WriteFileInput{}); err == nil {
		t.Fatal("缺失 spool 文件应报错")
	}
}

func TestImportOneFile_ValidationAndSkipBranches(t *testing.T) {
	t.Parallel()
	blob := newSpoolTestBlob(t, "data")
	okExists := func(string, string, string) (bool, error) { return false, nil }

	// 非 user/ 前缀、缺文件名、父段、路径非法 ⇒ 跳过并记 errors。
	for _, tc := range []struct {
		name string
		want string
	}{
		{"other/a.txt", "必须位于 user/ 下"},
		{"user/", "缺少文件名"},
		{"user/a/../b.txt", "父段"},
		{"user/bad\x00.txt", "路径非法"},
	} {
		res := &ImportResult{Success: true}
		ic := newImportOneFileCtx(tc.name, blob, res)
		if err := (&Service{localFileExists: okExists}).importOneFile(ic); err != nil {
			t.Fatalf("%s: 应跳过返回 nil，got %v", tc.name, err)
		}
		if res.Skipped != 1 || len(res.Errors) != 1 || !strings.Contains(res.Errors[0], tc.want) {
			t.Fatalf("%s: 跳过记账不符: %+v", tc.name, res)
		}
	}

	// manifest checksum 不符 ⇒ 跳过。
	res := &ImportResult{Success: true}
	ic := newImportOneFileCtx("user/a.txt", blob, res)
	ic.haveManifest = true
	ic.manifestCS["user/a.txt"] = "wrong-checksum"
	if err := (&Service{localFileExists: okExists}).importOneFile(ic); err != nil {
		t.Fatalf("checksum 不符应跳过返回 nil，got %v", err)
	}
	if res.Skipped != 1 || !strings.Contains(strings.Join(res.Errors, "\n"), "checksum 与 manifest 不符") {
		t.Fatalf("checksum 不符跳过记账不符: %+v", res)
	}

	// manifest size 不符（checksum 匹配）⇒ 跳过。
	cs, cerr := blob.checksum()
	if cerr != nil {
		t.Fatalf("blob.checksum: %v", cerr)
	}
	res = &ImportResult{Success: true}
	ic = newImportOneFileCtx("user/a.txt", blob, res)
	ic.haveManifest = true
	ic.manifestCS["user/a.txt"] = cs
	ic.manifestSize["user/a.txt"] = blob.size + 1
	if err := (&Service{localFileExists: okExists}).importOneFile(ic); err != nil {
		t.Fatalf("size 不符应跳过返回 nil，got %v", err)
	}
	if res.Skipped != 1 || !strings.Contains(strings.Join(res.Errors, "\n"), "大小与 manifest 不符") {
		t.Fatalf("size 不符跳过记账不符: %+v", res)
	}

	// blob checksum 失败（spool 文件缺失）⇒ 返回错误（不是跳过）。
	missingBlob := importBlob{path: filepath.Join(t.TempDir(), "missing.bin"), size: 1}
	res = &ImportResult{Success: true}
	ic = newImportOneFileCtx("user/a.txt", missingBlob, res)
	if err := (&Service{localFileExists: okExists}).importOneFile(ic); err == nil {
		t.Fatal("blob checksum 失败应返回错误")
	}

	// localFileExists 未注入 ⇒ errNotWired。
	res = &ImportResult{Success: true}
	ic = newImportOneFileCtx("user/a.txt", blob, res)
	if err := (&Service{}).importOneFile(ic); !errors.Is(err, errNotWired) {
		t.Fatalf("localFileExists 未注入应 errNotWired，got %v", err)
	}

	// localFileExists 返回错误 ⇒ 传播。
	boom := errors.New("探测失败")
	res = &ImportResult{Success: true}
	ic = newImportOneFileCtx("user/a.txt", blob, res)
	if err := (&Service{localFileExists: func(string, string, string) (bool, error) { return false, boom }}).importOneFile(ic); !errors.Is(err, boom) {
		t.Fatalf("探测错误应传播，got %v", err)
	}

	// 已存在且未 overwrite ⇒ 跳过。
	res = &ImportResult{Success: true}
	ic = newImportOneFileCtx("user/a.txt", blob, res)
	existsFn := func(string, string, string) (bool, error) { return true, nil }
	if err := (&Service{localFileExists: existsFn}).importOneFile(ic); err != nil {
		t.Fatalf("已存在应跳过返回 nil，got %v", err)
	}
	if res.Skipped != 1 || !strings.Contains(strings.Join(res.Errors, "\n"), "已存在") {
		t.Fatalf("已存在跳过记账不符: %+v", res)
	}

	// overwrite + 已存在但未注入 fileService ⇒ errNotWired（走 resolveWriteError → retryOverwrite 非冲突）。
	res = &ImportResult{Success: true}
	ic = newImportOneFileCtx("user/a.txt", blob, res)
	ic.overwrite = true
	if err := (&Service{localFileExists: existsFn}).importOneFile(ic); !errors.Is(err, errNotWired) {
		t.Fatalf("覆盖写未注入 fileService 应 errNotWired，got %v", err)
	}
}

func TestSpoolImportEntryAndManifestReadErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := spoolImportEntry(bytes.NewReader(nil), maxImportEntryBytes+1, dir); err == nil || !strings.Contains(err.Error(), "超过单文件上限") {
		t.Fatalf("超限应报错，got %v", err)
	}
	if _, err := spoolImportEntry(bytes.NewReader(nil), -1, dir); err == nil || !strings.Contains(err.Error(), "超过单文件上限") {
		t.Fatalf("负大小应报错，got %v", err)
	}
	if _, err := spoolImportEntry(bytes.NewReader([]byte("x")), 1, filepath.Join(dir, "no-such-dir")); err == nil || !strings.Contains(err.Error(), "创建临时文件失败") {
		t.Fatalf("spoolDir 不存在应报错，got %v", err)
	}
	failRead := readerFunc(func([]byte) (int, error) { return 0, errors.New("读失败") })
	if _, err := spoolImportEntry(failRead, 4, dir); err == nil || !strings.Contains(err.Error(), "读取条目失败") {
		t.Fatalf("读失败应报错，got %v", err)
	}
	if _, err := spoolImportEntry(bytes.NewReader([]byte("ab")), 5, dir); err == nil || !strings.Contains(err.Error(), "条目数据不完整") {
		t.Fatalf("短读应报错，got %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("失败后不应残留 spool 文件: %v", entries)
	}
	blob, err := spoolImportEntry(bytes.NewReader([]byte("abc")), 3, dir)
	if err != nil || blob.size != 3 {
		t.Fatalf("成功 spool 不符: %+v err=%v", blob, err)
	}
	data, rerr := os.ReadFile(blob.path)
	if rerr != nil || string(data) != "abc" {
		t.Fatalf("spool 内容=%q err=%v", data, rerr)
	}

	// readImportManifest：超上限/负大小/短读/成功（入参是 *tar.Reader，需构造 tar 条目）。
	emptyTR := tar.NewReader(bytes.NewReader(nil))
	if _, err := readImportManifest(emptyTR, maxImportManifestBytes+1); err == nil || !strings.Contains(err.Error(), "超过上限") {
		t.Fatalf("manifest 超上限应报错，got %v", err)
	}
	if _, err := readImportManifest(emptyTR, -1); err == nil || !strings.Contains(err.Error(), "超过上限") {
		t.Fatalf("manifest 负大小应报错，got %v", err)
	}
	manifestTR := func(content string) *tar.Reader {
		t.Helper()
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if werr := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(content))}); werr != nil {
			t.Fatalf("WriteHeader: %v", werr)
		}
		if _, werr := tw.Write([]byte(content)); werr != nil {
			t.Fatalf("Write: %v", werr)
		}
		if cerr := tw.Close(); cerr != nil {
			t.Fatalf("Close: %v", cerr)
		}
		tr := tar.NewReader(bytes.NewReader(buf.Bytes()))
		if _, nerr := tr.Next(); nerr != nil {
			t.Fatalf("tar.Next: %v", nerr)
		}
		return tr
	}
	if _, merr := readImportManifest(manifestTR("ab"), 5); merr == nil || !strings.Contains(merr.Error(), "条目数据不完整") {
		t.Fatalf("manifest 短读应报错，got %v", merr)
	}
	raw, rerr := readImportManifest(manifestTR("{}"), 2)
	if rerr != nil || string(raw) != "{}" {
		t.Fatalf("manifest 读取不符: %q err=%v", raw, rerr)
	}
}

func TestImportMTimeAndManifestHelpersAndChecksums(t *testing.T) {
	t.Parallel()
	ic := &importEntryCtx{name: "user/a.txt", mtime: 100, haveManifest: true,
		manifestMT: map[string]int64{"user/a.txt": 200}}
	if got := importEntryMTime(ic); got != 200 {
		t.Fatalf("manifest mtime 应优先，got %d", got)
	}
	ic.haveManifest = false
	if got := importEntryMTime(ic); got != 100 {
		t.Fatalf("无 manifest 应回落 header mtime，got %d", got)
	}
	ic.mtime = -5
	if got := importEntryMTime(ic); got != 0 {
		t.Fatalf("负 mtime 应归一 0，got %d", got)
	}

	if manifestChecksumMismatch("user/a.txt", "x", false, map[string]string{"user/a.txt": "y"}) {
		t.Fatal("无 manifest 不应判 mismatch")
	}
	if manifestChecksumMismatch("user/a.txt", "x", true, map[string]string{}) {
		t.Fatal("清单缺条目不应判 mismatch")
	}
	if manifestChecksumMismatch("user/a.txt", "x", true, map[string]string{"user/a.txt": ""}) {
		t.Fatal("空期望不应判 mismatch")
	}
	if !manifestChecksumMismatch("user/a.txt", "x", true, map[string]string{"user/a.txt": "y"}) {
		t.Fatal("期望不符应判 mismatch")
	}
	if manifestChecksumMismatch("user/a.txt", "x", true, map[string]string{"user/a.txt": "x"}) {
		t.Fatal("一致不应判 mismatch")
	}
	if manifestSizeMismatch("user/a.txt", 0, true, map[string]int64{"user/a.txt": 0}) {
		t.Fatal("size=0 一致不应判 mismatch")
	}
	if !manifestSizeMismatch("user/a.txt", 1, true, map[string]int64{"user/a.txt": 2}) {
		t.Fatal("大小不符应判 mismatch")
	}
	if manifestSizeMismatch("user/a.txt", 1, true, map[string]int64{}) {
		t.Fatal("清单缺条目不应判 mismatch")
	}

	// checksums 访问器：nil Service / 未注入 / 注入。
	var nilSvc *Service
	if nilSvc.checksums("alice") != nil {
		t.Fatal("nil Service checksums 应 nil")
	}
	if (&Service{}).checksums("alice") != nil {
		t.Fatal("未注入 checksumStoreFor 应 nil")
	}
	store := &ledgerOnlyGet{}
	s := &Service{checksumStoreFor: func(string) ChecksumStore { return store }}
	if s.checksums("alice") != store {
		t.Fatal("checksums 应委托注入函数")
	}
}

type infoErrDirEntry struct{}

func (infoErrDirEntry) Name() string               { return "x.txt" }
func (infoErrDirEntry) IsDir() bool                { return false }
func (infoErrDirEntry) Type() os.FileMode          { return 0 }
func (infoErrDirEntry) Info() (os.FileInfo, error) { return nil, errors.New("stat 失败") }

type plainDirEntry struct {
	name string
	info os.FileInfo
}

func (e plainDirEntry) Name() string               { return e.name }
func (e plainDirEntry) IsDir() bool                { return false }
func (e plainDirEntry) Type() os.FileMode          { return 0 }
func (e plainDirEntry) Info() (os.FileInfo, error) { return e.info, nil }

func TestWalkerAndListSourcesBranches(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.writeUserFile(t, "a.txt", "alpha")
	w := &volumeUserWalker{root: f.root, volName: "main"}

	if err := w.walk("user", 101); err == nil || !strings.Contains(err.Error(), "目录深度超过限制") {
		t.Fatalf("深度超限应报错，got %v", err)
	}
	if err := w.walk("user/missing", 0); err != nil {
		t.Fatalf("不存在目录应返回 nil，got %v", err)
	}
	closed, oerr := storage.OpenRoot(t.TempDir())
	if oerr != nil {
		t.Fatalf("OpenRoot: %v", oerr)
	}
	t.Cleanup(func() { _ = closed.Close() })
	if cerr := closed.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	if err := (&volumeUserWalker{root: closed}).walk("user", 0); err == nil {
		t.Fatal("根已关闭时 ReadDir 应返回非不存在错误")
	}

	// addFile：Info 失败跳过；非 user/ 前缀跳过；正常加入。
	w.addFile("user/bad.txt", infoErrDirEntry{})
	if len(w.out) != 0 {
		t.Fatalf("Info 失败不应加入: %+v", w.out)
	}
	realInfo, serr := os.Stat(filepath.Join(f.dir, "alice", "user", "a.txt"))
	if serr != nil {
		t.Fatalf("stat 夹具文件: %v", serr)
	}
	w.addFile("other/a.txt", plainDirEntry{name: "a.txt", info: realInfo})
	if len(w.out) != 0 {
		t.Fatalf("非 user/ 前缀不应加入: %+v", w.out)
	}
	w.addFile("user/a.txt", plainDirEntry{name: "a.txt", info: realInfo})
	if len(w.out) != 1 || w.out[0].relName != "a.txt" || w.out[0].size != 5 {
		t.Fatalf("正常文件应加入: %+v", w.out)
	}

	// ListSources 未装配/无权分支。
	if _, err := (*Service)(nil).ListSources("alice", ""); !errors.Is(err, errNotWired) {
		t.Fatalf("nil Service ListSources 应 errNotWired，got %v", err)
	}
	if _, err := (&Service{}).ListSources("alice", "vol"); !errors.Is(err, errVolumeNotAllowed) {
		t.Fatalf("无 volSet 的显式卷应 errVolumeNotAllowed，got %v", err)
	}
	if _, err := (&Service{}).ListSources("alice", ""); err == nil || !strings.Contains(err.Error(), "租户不可用") {
		t.Fatalf("默认分支无租户应报错，got %v", err)
	}
	if out, err := (&Service{}).walkVolumes(nil, "alice"); err != nil || out != nil {
		t.Fatalf("空卷列表应 (nil,nil)，got %v %v", out, err)
	}
}
