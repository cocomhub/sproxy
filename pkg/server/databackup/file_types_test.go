// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package databackup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/server/config"
)

func TestValidateEntrySchema_StandardTypes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		e    Entry
		want string
	}{
		{"file_ok", Entry{Root: "storage", Path: "a.txt", Type: EntryTypeFile}, ""},
		{"file_target", Entry{Root: "storage", Path: "a.txt", Type: EntryTypeFile, Target: "x"}, "不应有 target"},
		{"dir_ok", Entry{Root: "storage", Path: "d", Type: EntryTypeDir}, ""},
		{"dir_size", Entry{Root: "storage", Path: "d", Type: EntryTypeDir, Size: 1}, "不应有 target/size"},
		{"symlink_ok", Entry{Root: "storage", Path: "d/link", Type: EntryTypeSymlink, Target: "a.txt"}, ""},
		{"symlink_backslash", Entry{Root: "storage", Path: "d/link", Type: EntryTypeSymlink, Target: `sub\\a.txt`}, "字段非法"},
		{"symlink_escape", Entry{Root: "storage", Path: "link", Type: EntryTypeSymlink, Target: "../outside"}, "目标不安全"},
		{"symlink_win_abs", Entry{Root: "storage", Path: "link", Type: EntryTypeSymlink, Target: "C:/Windows/win.ini"}, "目标不安全"},
		{"hardlink_ok", Entry{Root: "storage", Path: "b.txt", Type: EntryTypeHardlink, Target: "a.txt"}, ""},
		{"hardlink_self", Entry{Root: "storage", Path: "a.txt", Type: EntryTypeHardlink, Target: "a.txt"}, "不能指向自身"},
		{"hardlink_backslash", Entry{Root: "storage", Path: "b.txt", Type: EntryTypeHardlink, Target: `d\\a.txt`}, "字段非法"},
		{"unknown_type", Entry{Root: "storage", Path: "x", Type: "fifo"}, "类型未知或不受支持"},
	}
	for _, tc := range cases {
		err := validateEntrySchema(tc.e)
		if tc.want == "" {
			if err != nil {
				t.Fatalf("%s: unexpected err %v", tc.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: error should contain %q, got %v", tc.name, tc.want, err)
		}
	}
}

func TestWindowsFileTypeWarnings(t *testing.T) {
	t.Parallel()
	m := Manifest{Entries: []Entry{
		{Root: "storage", Path: "link", Type: EntryTypeSymlink, Target: "a", Mode: 0o777},
		{Root: "storage", Path: "hard", Type: EntryTypeHardlink, Target: "a", Mode: 0o644},
		{Root: "storage", Path: "suid", Type: EntryTypeFile, Mode: 0o4755},
		{Root: "storage", Path: "dir", Type: EntryTypeDir, Mode: 0o755},
	}}
	warnings := windowsFileTypeWarnings(m, "windows")
	joined := strings.Join(warnings, "\n")
	for _, want := range []string{"1 个符号链接", "1 个硬链接", "setuid/setgid/sticky", "1 个条目含可执行位"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("Windows 文件类型告警缺少 %q: %v", want, warnings)
		}
	}
	if got := windowsFileTypeWarnings(m, "linux"); len(got) != 0 {
		t.Fatalf("非 Windows 不应产生 Windows 告警: %v", got)
	}
}

func TestArchiveSymlinkTargetCanonicalSlashAndRestore(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows 符号链接需额外权限")
	}
	root := t.TempDir()
	mustMkdir(t, filepath.Join(root, "alice", "user", "sub"))
	mustWrite(t, filepath.Join(root, "alice", "user", "sub", "file.txt"), []byte("data"))
	link := filepath.Join(root, "alice", "user", "link")
	if err := os.Symlink(filepath.Join("sub", "file.txt"), link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	cfg := &config.Config{StorageRoot: root, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	manifest, err := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	found := false
	for _, e := range manifest.Entries {
		if e.Path != "alice/user/link" {
			continue
		}
		found = true
		if e.Type != EntryTypeSymlink || e.Target != "sub/file.txt" {
			t.Fatalf("manifest symlink entry=%+v", e)
		}
	}
	if !found {
		t.Fatalf("manifest 缺少 symlink 条目: %+v", manifest.Entries)
	}
	// 检查 tar 头 Linkname 也是标准正斜杠形态。
	gz, err := gzip.NewReader(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	tarFound := false
	for {
		hdr, nerr := tr.Next()
		if nerr == io.EOF {
			break
		}
		if nerr != nil {
			t.Fatal(nerr)
		}
		if strings.HasSuffix(hdr.Name, "/alice/user/link") {
			tarFound = true
			if hdr.Typeflag != tar.TypeSymlink || hdr.Linkname != "sub/file.txt" {
				t.Fatalf("tar symlink header=%+v", hdr)
			}
		}
	}
	_ = gz.Close()
	if !tarFound {
		t.Fatal("tar 缺少 symlink 条目")
	}

	// 兼容旧归档 tar 头中的反斜杠目标：恢复时应规范化为当前平台目标并仍与 manifest 对齐。
	outRoot := t.TempDir()
	rootFS, err := os.OpenRoot(outRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rootFS.Close() }()
	hdr := &tar.Header{Typeflag: tar.TypeSymlink, Linkname: `sub\file.txt`, Mode: 0o777}
	exp := Entry{Root: "storage", Path: "link", Type: EntryTypeSymlink, Target: "sub/file.txt", Mode: 0o777}
	if xerr := extractOneRootEntry(rootFS, "storage", "link", hdr, strings.NewReader(""), exp, restoreHooks{}, false); xerr != nil {
		t.Fatalf("extract legacy backslash symlink: %v", xerr)
	}
	gotTarget, err := os.Readlink(filepath.Join(outRoot, "link"))
	if err != nil {
		t.Fatal(err)
	}
	if filepath.ToSlash(gotTarget) != "sub/file.txt" {
		t.Fatalf("restored symlink target=%q want sub/file.txt", gotTarget)
	}
}

func TestVerifyValidateExpectedEntryRejectsUnknownType(t *testing.T) {
	t.Parallel()
	v := &archiveVerifier{roots: map[string]RootSpec{"storage": {ID: "storage"}}}
	err := v.validateExpectedEntry(Entry{Root: "storage", Path: "x", Type: "fifo"})
	if err == nil || !strings.Contains(err.Error(), "类型未知或不受支持") {
		t.Fatalf("verifier 应拒绝未知条目类型, got %v", err)
	}
}

func TestBuildRestorePlan_WindowsFileTypeWarningsWired(t *testing.T) {
	t.Parallel()
	base := canonicalRootPath(t.TempDir())
	manifest := Manifest{
		Format:  Format,
		Profile: ProfileConfig,
		Entries: []Entry{
			{Root: "storage", Path: "link", Type: EntryTypeSymlink, Target: "a", Mode: 0o777},
			{Root: "storage", Path: "hard", Type: EntryTypeHardlink, Target: "a", Mode: 0o644},
		},
	}
	plan, err := BuildRestorePlan(filepath.Join(base, "a.tar.gz"), manifest, RestoreOptions{
		TargetOS:    "windows",
		JournalPath: filepath.Join(base, "journal.json"),
	})
	if err != nil {
		t.Fatalf("BuildRestorePlan: %v", err)
	}
	joined := strings.Join(plan.Warnings, "\n")
	if !strings.Contains(joined, "符号链接") || !strings.Contains(joined, "硬链接") {
		t.Fatalf("plan warnings 未接入 Windows 文件类型告警: %v", plan.Warnings)
	}
}

func TestCanonicalArchiveModeForOS(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name            string
		info            os.FileMode
		entryType, goos string
		want            uint32
	}{
		{"windows_file", 0o666, EntryTypeFile, "windows", 0o644},
		{"windows_readonly_file", 0o444, EntryTypeFile, "windows", 0o444},
		{"windows_dir", 0o777, EntryTypeDir, "windows", 0o755},
		{"windows_readonly_dir", 0o555, EntryTypeDir, "windows", 0o555},
		{"windows_symlink", os.ModeSymlink | 0o777, EntryTypeSymlink, "windows", 0o777},
		{"linux_setuid", os.ModeSetuid | 0o755, EntryTypeFile, "linux", 0o4755},
		{"linux_regular", 0o640, EntryTypeFile, "linux", 0o640},
	}
	for _, tc := range cases {
		if got := canonicalArchiveModeForOS(tc.info, tc.entryType, tc.goos); got != tc.want {
			t.Fatalf("%s: got %o want %o", tc.name, got, tc.want)
		}
	}
	if got := normalizeLegacyWindowsModeForEntry(0o666, EntryTypeFile); got != 0o644 {
		t.Fatalf("legacy windows file mode=%o", got)
	}
	if got := normalizeLegacyWindowsModeForEntry(0o777, EntryTypeDir); got != 0o755 {
		t.Fatalf("legacy windows dir mode=%o", got)
	}
	if got := normalizeLegacyWindowsModeForEntry(0o444, EntryTypeFile); got != 0o444 {
		t.Fatalf("legacy windows readonly mode=%o", got)
	}
}

func TestWindowsSourceModeWarnings(t *testing.T) {
	t.Parallel()
	oldWin := Manifest{SourceOS: "windows", Entries: []Entry{
		{Root: "storage", Path: "f", Type: EntryTypeFile, Mode: 0o666},
		{Root: "storage", Path: "d", Type: EntryTypeDir, Mode: 0o777},
	}}
	warnings := windowsSourceModeWarnings(oldWin, "linux")
	if len(warnings) != 1 || !strings.Contains(warnings[0], "2 个条目") {
		t.Fatalf("旧 Windows 权限位应给出归一化告警: %v", warnings)
	}
	if got := windowsSourceModeWarnings(oldWin, "windows"); len(got) != 0 {
		t.Fatalf("Windows 目标不应告警: %v", got)
	}
	newWin := Manifest{SourceOS: "windows", Entries: []Entry{
		{Root: "storage", Path: "f", Type: EntryTypeFile, Mode: 0o644},
		{Root: "storage", Path: "d", Type: EntryTypeDir, Mode: 0o755},
	}}
	if got := windowsSourceModeWarnings(newWin, "linux"); len(got) != 0 {
		t.Fatalf("新标准化 Windows 归档不应告警: %v", got)
	}
}

func TestRestoreLegacyWindowsModesNormalizedOnPOSIX(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX 权限断言仅 Unix")
	}
	outRoot := t.TempDir()
	rootFS, err := os.OpenRoot(outRoot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rootFS.Close() }()
	fileHdr := &tar.Header{Name: "f.txt", Typeflag: tar.TypeReg, Mode: 0o666, Size: 4}
	fileExp := Entry{Root: "storage", Path: "f.txt", Type: EntryTypeFile, Mode: 0o666, Size: 4, SHA256: sha256Hex([]byte("mode"))}
	if xerr := extractOneRootEntry(rootFS, "storage", "f.txt", fileHdr, strings.NewReader("mode"), fileExp, restoreHooks{}, true); xerr != nil {
		t.Fatalf("extract normalized file: %v", xerr)
	}
	fi, err := os.Stat(filepath.Join(outRoot, "f.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o644 {
		t.Fatalf("legacy Windows 文件恢复权限=%o want 644", fi.Mode().Perm())
	}
	staging := t.TempDir()
	dirPath := filepath.Join(staging, "d")
	if merr := os.Mkdir(dirPath, 0o777); merr != nil {
		t.Fatal(merr)
	}
	if cerr := os.Chmod(dirPath, 0o777); cerr != nil {
		t.Fatal(cerr)
	}
	journal := &RestoreJournal{Targets: []JournalTarget{{RootID: "storage", Staging: staging}}}
	winManifest := &Manifest{SourceOS: "windows", Entries: []Entry{{Root: "storage", Path: "d", Type: EntryTypeDir, Mode: 0o777}}}
	if derr := restoreStagingDirMetadata(journal, winManifest); derr != nil {
		t.Fatalf("restoreStagingDirMetadata: %v", derr)
	}
	di, err := os.Stat(dirPath)
	if err != nil {
		t.Fatal(err)
	}
	if di.Mode().Perm() != 0o755 {
		t.Fatalf("legacy Windows 目录恢复权限=%o want 755", di.Mode().Perm())
	}
}

func TestCreate_RejectsWindowsJunction(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "windows" {
		t.Skip("Windows junction 仅在 Windows 可构造")
	}
	root := t.TempDir()
	realDir := filepath.Join(root, "alice", "user", "real")
	mustMkdir(t, realDir)
	if err := os.WriteFile(filepath.Join(realDir, "data.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	junction := filepath.Join(root, "alice", "user", "junc")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "cmd", "/c", "mklink", "/J", junction, realDir).CombinedOutput()
	if err != nil {
		t.Skipf("mklink /J unsupported: %v %s", err, out)
	}
	cfg := &config.Config{StorageRoot: root, ConfigVersion: 1}
	plan, err := BuildPlan(cfg, ProfileFull)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := Create(context.Background(), plan, CreateOptions{ConfigVersion: 1}, &buf); err == nil ||
		!strings.Contains(err.Error(), "junction") || !strings.Contains(err.Error(), "不支持归档") {
		t.Fatalf("Windows junction 应 fail-closed 并提示不支持归档, got %v", err)
	}
}

func TestAbsArchivedLinkTarget(t *testing.T) {
	t.Parallel()
	for _, target := range []string{`C:\Users\x`, `C:/Users/x`, `\\server\share\x`, `\\?\C:\x`, "/abs/path"} {
		if !isAbsArchivedLinkTarget(target) {
			t.Fatalf("应识别为绝对链接目标: %q", target)
		}
	}
	for _, target := range []string{"sub/file.txt", "../a", "a/b"} {
		if isAbsArchivedLinkTarget(target) {
			t.Fatalf("相对链接目标不应被判绝对: %q", target)
		}
	}
}
