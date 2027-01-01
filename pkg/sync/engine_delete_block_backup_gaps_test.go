// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// engine_delete_block_backup_gaps_test.go 补齐引擎剩余低覆盖分支：
//   - `deletePropagated`：目标在枚举与删除之间消失（FS 契约「不存在 = (nil,nil)」）、
//     Stat 真实失败（不得当已删成功）、mtime 变化（保留目标）、Delete 失败；
//   - `propagateDeletes`：ctx 取消、目标枚举失败、源 stat 失败（记 ActionError 不中止）；
//   - `syncDir`：SyncEmptyDirs 关闭、新建目录、目录覆盖文件（先删）、冲突改名、失败路径；
//   - `pruneBackups`：KeepMax 上限修剪最旧、<= 上限不动、列目录失败只告警、删除失败继续删其余；
//     以及引擎端到端（KeepMax=2 时覆盖分歧备份后修剪到 2）；
//   - `readDiffBlock` / `writeBlockDiffs`：差异块读源、相同块读旧目标与各自失败回退；
//   - `syncFileBlock`：双方 BlockAccessor 探针各失败点均回退整文件（return false）。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
)

// errFS 是可注入指定方法失败的 mockFS 包装。
type errFS struct {
	*mockFS
	listErr   error
	statErr   error
	deleteErr error
	renameErr error
	mkdirErr  error
}

func (f *errFS) ListDir(ctx context.Context, p string) ([]Entry, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.mockFS.ListDir(ctx, p)
}
func (f *errFS) Stat(ctx context.Context, p string) (*Entry, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return f.mockFS.Stat(ctx, p)
}
func (f *errFS) Delete(ctx context.Context, p string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	return f.mockFS.Delete(ctx, p)
}
func (f *errFS) Rename(ctx context.Context, from, to string) error {
	if f.renameErr != nil {
		return f.renameErr
	}
	return f.mockFS.Rename(ctx, from, to)
}
func (f *errFS) MakeDir(ctx context.Context, p string) error {
	if f.mkdirErr != nil {
		return f.mkdirErr
	}
	return f.mockFS.MakeDir(ctx, p)
}

// TestDeletePropagated_States：并发已删（Stat=(nil,nil)）、Stat 真实错误、mtime 冲突、正常删除、删除失败。
func TestDeletePropagated_States(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := newMockFS()
	e := &Engine{Logger: slog.New(slog.DiscardHandler)}

	// ① 目标已被并发删除：FS 契约「不存在」= (nil, nil) ⇒ 幂等按已删成功，不得 nil 解引用 panic。
	{
		var got []FileResult
		job := &Job{}
		d := &DiffEntry{Path: "gone.txt", Dst: &Entry{Path: "gone.txt", MTime: 100}}
		e.deletePropagated(ctx, base, job, d, func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionDeleted {
			t.Fatalf("并发已删应按幂等成功记 ActionDeleted，got %+v", got)
		}
		if job.Stats.FilesDeleted != 1 {
			t.Fatalf("并发已删应计 FilesDeleted=1，got %d", job.Stats.FilesDeleted)
		}
	}

	// ② Stat 真实失败（非「不存在」）⇒ 不得当成功删除（不得虚增计数/漏报），记 ActionError。
	{
		broken := &errFS{mockFS: newMockFS(), statErr: errors.New("io timeout")}
		var got []FileResult
		job := &Job{}
		d := &DiffEntry{Path: "a.txt", Dst: &Entry{Path: "a.txt", MTime: 100}}
		e.deletePropagated(ctx, broken, job, d, func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionError || got[0].Error == "" {
			t.Fatalf("Stat 失败必须记 ActionError 并带原始错误，got %+v", got)
		}
		if job.Stats.FilesDeleted != 0 {
			t.Fatalf("Stat 失败不得计删除数，got %d", job.Stats.FilesDeleted)
		}
	}

	// ③ mtime 变化（期间被改）⇒ 保留目标，记 ActionSkippedConflict。
	{
		dst := newMockFS()
		dst.setFile("a.txt", []byte("changed"), 200)
		var got []FileResult
		job := &Job{}
		d := &DiffEntry{Path: "a.txt", Dst: &Entry{Path: "a.txt", MTime: 100}}
		e.deletePropagated(ctx, dst, job, d, func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionSkippedConflict || got[0].MTime != 200 {
			t.Fatalf("mtime 变化应保留并记冲突，got %+v", got)
		}
		dst.mu.Lock()
		_, exists := dst.entries["a.txt"]
		dst.mu.Unlock()
		if !exists {
			t.Fatal("冲突目标不得被删除")
		}
	}

	// ④ mtime 一致 ⇒ 删除成功并计数。
	{
		dst := newMockFS()
		dst.setFile("a.txt", []byte("old"), 100)
		var got []FileResult
		job := &Job{}
		d := &DiffEntry{Path: "a.txt", Dst: &Entry{Path: "a.txt", MTime: 100}}
		e.deletePropagated(ctx, dst, job, d, func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionDeleted || job.Stats.FilesDeleted != 1 {
			t.Fatalf("一致 mtime 应删除并计数: got=%+v deleted=%d", got, job.Stats.FilesDeleted)
		}
		if ent, serr := dst.Stat(ctx, "a.txt"); serr != nil || ent != nil {
			t.Fatalf("删除后目标应不可见: ent=%+v err=%v", ent, serr)
		}
	}

	// ⑤ Delete 失败 ⇒ ActionError，不计数。
	{
		dst := &errFS{mockFS: newMockFS(), deleteErr: errors.New("disk full")}
		dst.setFile("a.txt", []byte("old"), 100)
		var got []FileResult
		job := &Job{}
		d := &DiffEntry{Path: "a.txt", Dst: &Entry{Path: "a.txt", MTime: 100}}
		e.deletePropagated(ctx, dst, job, d, func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionError {
			t.Fatalf("Delete 失败应记 ActionError，got %+v", got)
		}
		if job.Stats.FilesDeleted != 0 {
			t.Fatalf("Delete 失败不得计数，got %d", job.Stats.FilesDeleted)
		}
	}
}

// TestPropagateDeletes_Branches：ctx 取消 / 目标枚举失败 / 源 stat 失败 / 正常删除。
func TestPropagateDeletes_Branches(t *testing.T) {
	t.Parallel()
	e := &Engine{Logger: slog.New(slog.DiscardHandler)}

	// ctx 已取消 ⇒ 立即返回 ctx.Err()。
	{
		cctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := e.propagateDeletes(cctx, newMockFS(), newMockFS(), &Job{}, func(FileResult) {}); !errors.Is(err, context.Canceled) {
			t.Fatalf("ctx 取消应返回 context.Canceled，got %v", err)
		}
	}

	// 目标枚举失败 ⇒ 包装错误返回。
	{
		bad := &errFS{mockFS: newMockFS(), listErr: errors.New("boom")}
		err := e.propagateDeletes(context.Background(), newMockFS(), bad, &Job{}, func(FileResult) {})
		if err == nil || !strings.Contains(err.Error(), "枚举目标目录失败（删除传播）") {
			t.Fatalf("目标枚举失败应返回包装错误，got %v", err)
		}
	}

	// 正常删除：源无此文件 ⇒ 删；源仍有 ⇒ 留。
	{
		src := newMockFS()
		src.setFile("keep.txt", []byte("k"), 100)
		dst := newMockFS()
		dst.setFile("keep.txt", []byte("k"), 100)
		dst.setFile("gone.txt", []byte("g"), 100)
		var got []FileResult
		job := &Job{Recursive: true, DeletePolicy: DeletePropagate}
		if err := e.propagateDeletes(context.Background(), src, dst, job, func(r FileResult) { got = append(got, r) }); err != nil {
			t.Fatalf("propagateDeletes: %v", err)
		}
		if len(got) != 1 || got[0].Action != ActionDeleted || got[0].Path != "gone.txt" {
			t.Fatalf("应只删除 gone.txt，got %+v", got)
		}
		if job.Stats.FilesDeleted != 1 {
			t.Fatalf("FilesDeleted=%d want 1", job.Stats.FilesDeleted)
		}
		if ent, serr := dst.Stat(context.Background(), "gone.txt"); serr != nil || ent != nil {
			t.Fatalf("gone.txt 应已删除: ent=%+v err=%v", ent, serr)
		}
		if ent, serr := dst.Stat(context.Background(), "keep.txt"); serr != nil || ent == nil {
			t.Fatalf("keep.txt 不得被删除: ent=%+v err=%v", ent, serr)
		}
	}

	// 源 stat 失败 ⇒ 产出 ActionError 结果（不中止整轮），且返回 nil（best-effort）。
	{
		src := &errFS{mockFS: newMockFS(), statErr: errors.New("src down")}
		dst := newMockFS()
		dst.setFile("a.txt", []byte("a"), 100)
		var got []FileResult
		job := &Job{Recursive: true, DeletePolicy: DeletePropagate}
		if err := e.propagateDeletes(context.Background(), src, dst, job, func(r FileResult) { got = append(got, r) }); err != nil {
			t.Fatalf("源 stat 失败不应中止（应记 error 结果）: %v", err)
		}
		if len(got) != 1 || got[0].Action != ActionError || got[0].Error == "" {
			t.Fatalf("源 stat 失败应记 ActionError，got %+v", got)
		}
	}
}

// TestSyncDir_Branches：SyncEmptyDirs 关闭 / 新建 / 目录覆盖文件 / 冲突改名 / 失败路径。
func TestSyncDir_Branches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := &Engine{Logger: slog.New(slog.DiscardHandler)}

	// SyncEmptyDirs 关闭 ⇒ skipped，不建目录。
	{
		dst := newMockFS()
		var got []FileResult
		e.syncDir(ctx, dst, &Job{}, &DiffEntry{Path: "d", Action: ActionCreated}, "d", func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionSkipped {
			t.Fatalf("关闭空目录同步应记 skipped，got %+v", got)
		}
		if ent, serr := dst.Stat(ctx, "d"); serr != nil || ent != nil {
			t.Fatalf("关闭时不得创建目录: ent=%+v err=%v", ent, serr)
		}
	}

	// 开启：ActionCreated ⇒ MakeDir + 记原 action。
	{
		dst := newMockFS()
		var got []FileResult
		job := &Job{SyncEmptyDirs: true}
		e.syncDir(ctx, dst, job, &DiffEntry{Path: "d", Action: ActionCreated}, "d", func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionCreated {
			t.Fatalf("建目录应记原 action，got %+v", got)
		}
		ent, _ := dst.Stat(ctx, "d")
		if ent == nil || !ent.IsDir {
			t.Fatalf("目录应已创建: %+v", ent)
		}
	}

	// ActionUpdated 且目标是文件 ⇒ 先删文件再建目录。
	{
		dst := newMockFS()
		dst.setFile("d", []byte("f"), 10)
		var got []FileResult
		job := &Job{SyncEmptyDirs: true}
		d := &DiffEntry{Path: "d", Action: ActionUpdated, Dst: &Entry{Path: "d", IsDir: false}}
		e.syncDir(ctx, dst, job, d, "d", func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionUpdated {
			t.Fatalf("目录覆盖文件应记 updated，got %+v", got)
		}
		ent, _ := dst.Stat(ctx, "d")
		if ent == nil || !ent.IsDir {
			t.Fatalf("覆盖后应为目录: %+v", ent)
		}
	}

	// ActionUpdated 删除冲突文件失败 ⇒ ActionError，且不建目录。
	{
		dst := &errFS{mockFS: newMockFS(), deleteErr: errors.New("nope")}
		dst.setFile("d", []byte("f"), 10)
		var got []FileResult
		job := &Job{SyncEmptyDirs: true}
		d := &DiffEntry{Path: "d", Action: ActionUpdated, Dst: &Entry{Path: "d", IsDir: false}}
		e.syncDir(ctx, dst, job, d, "d", func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionError {
			t.Fatalf("删冲突文件失败应 ActionError，got %+v", got)
		}
		if ent, serr := dst.Stat(ctx, "d"); serr != nil || (ent != nil && ent.IsDir) {
			t.Fatalf("删除失败不得继续建目录: ent=%+v err=%v", ent, serr)
		}
	}

	// ActionConflictRenamed：旧条目改名后建目录。
	{
		dst := newMockFS()
		dst.setFile("d", []byte("old"), 10)
		var got []FileResult
		job := &Job{SyncEmptyDirs: true}
		d := &DiffEntry{Path: "d", Action: ActionConflictRenamed, RenameDstTo: "d.conflict-1"}
		e.syncDir(ctx, dst, job, d, "d", func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionConflictRenamed {
			t.Fatalf("冲突改名应记原 action，got %+v", got)
		}
		if ent, _ := dst.Stat(ctx, "d.conflict-1"); ent == nil || ent.IsDir {
			t.Fatalf("旧条目应改名到 d.conflict-1: %+v", ent)
		}
		if ent, _ := dst.Stat(ctx, "d"); ent == nil || !ent.IsDir {
			t.Fatalf("改名后应建目录 d: %+v", ent)
		}
	}

	// ActionConflictRenamed 失败（旧条目不存在）⇒ ActionError。
	{
		dst := newMockFS()
		var got []FileResult
		job := &Job{SyncEmptyDirs: true}
		d := &DiffEntry{Path: "missing", Action: ActionConflictRenamed, RenameDstTo: "x"}
		e.syncDir(ctx, dst, job, d, "missing", func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionError {
			t.Fatalf("冲突改名失败应 ActionError，got %+v", got)
		}
	}

	// MakeDir 失败 ⇒ ActionError。
	{
		dst := &errFS{mockFS: newMockFS(), mkdirErr: errors.New("perm")}
		var got []FileResult
		job := &Job{SyncEmptyDirs: true}
		e.syncDir(ctx, dst, job, &DiffEntry{Path: "d", Action: ActionCreated}, "d", func(r FileResult) { got = append(got, r) })
		if len(got) != 1 || got[0].Action != ActionError {
			t.Fatalf("MakeDir 失败应 ActionError，got %+v", got)
		}
	}
}

// TestPruneBackups_DirectAndEndToEnd：KeepMax 修剪最旧、<= 上限不动、列目录失败只告警、删失败继续删其余。
func TestPruneBackups_DirectAndEndToEnd(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// KeepMax <= 0 ⇒ 不修剪。
	{
		dst := newMockFS()
		for _, n := range []string{"a.txt.conflict-0001", "a.txt.conflict-0002", "a.txt.conflict-0003"} {
			dst.setFile(n, []byte("x"), 1)
		}
		e := &Engine{KeepMax: 0, Logger: slog.New(slog.DiscardHandler)}
		e.pruneBackups(ctx, dst, "a.txt")
		if got := len(conflictBackupsOf(dst, "a.txt")); got != 3 {
			t.Fatalf("KeepMax=0 不得修剪，剩 %d", got)
		}
	}

	// KeepMax=2，4 个副本 ⇒ 删最旧两个（按名字节序）；无关条目不动。
	{
		dst := newMockFS()
		for _, n := range []string{
			"docs/a.txt.conflict-0001", "docs/a.txt.conflict-0002",
			"docs/a.txt.conflict-0003", "docs/a.txt.conflict-0004",
			"docs/b.txt.conflict-0001", "docs/a.txt", "docs/a.txt.other",
		} {
			dst.setFile(n, []byte("x"), 1)
		}
		e := &Engine{KeepMax: 2, Logger: slog.New(slog.DiscardHandler)}
		e.pruneBackups(ctx, dst, "docs/a.txt")
		left := conflictBackupsOf(dst, "docs/a.txt")
		if len(left) != 2 || left[0] != "docs/a.txt.conflict-0003" || left[1] != "docs/a.txt.conflict-0004" {
			t.Fatalf("应保留最新两个副本，got %v", left)
		}
		for _, keep := range []string{"docs/b.txt.conflict-0001", "docs/a.txt", "docs/a.txt.other"} {
			if ent, _ := dst.Stat(ctx, keep); ent == nil {
				t.Fatalf("无关条目不得被删: %s", keep)
			}
		}
	}

	// 副本数 <= KeepMax ⇒ 不动。
	{
		dst := newMockFS()
		dst.setFile("a.conflict-0001", []byte("x"), 1)
		dst.setFile("a.conflict-0002", []byte("x"), 1)
		e := &Engine{KeepMax: 5, Logger: slog.New(slog.DiscardHandler)}
		e.pruneBackups(ctx, dst, "a")
		if got := len(conflictBackupsOf(dst, "a")); got != 2 {
			t.Fatalf("未超 KeepMax 不得删除，剩 %d", got)
		}
	}

	// 列目录失败 ⇒ 只告警不 panic。
	{
		dst := &errFS{mockFS: newMockFS(), listErr: errors.New("list down")}
		e := &Engine{KeepMax: 1, Logger: slog.New(slog.DiscardHandler)}
		e.pruneBackups(ctx, dst, "a.txt")
	}

	// 删除最旧失败 ⇒ 仍继续删其余超量副本（best-effort）。
	{
		inner := newMockFS()
		for _, n := range []string{"a.conflict-0001", "a.conflict-0002", "a.conflict-0003"} {
			inner.setFile(n, []byte("x"), 1)
		}
		dst := &delOneFailFS{mockFS: inner, failPath: "a.conflict-0001"}
		e := &Engine{KeepMax: 1, Logger: slog.New(slog.DiscardHandler)}
		e.pruneBackups(ctx, dst, "a")
		// excess = 2：删 0001（失败保留）与 0002（成功）；最终剩 0001 + 0003。
		left := conflictBackupsOf(inner, "a")
		if len(left) != 2 || left[0] != "a.conflict-0001" || left[1] != "a.conflict-0003" {
			t.Fatalf("删失败应告警继续删其余，got %v", left)
		}
	}

	// 端到端：覆盖分歧 + KeepMax=2 ⇒ 旧副本被修剪到 2 个（最旧的移除）。
	{
		src := newMockFS()
		src.setFile("a.txt", []byte("v2-src"), 2000)
		dst := newMockFS()
		dst.setFile("a.txt", []byte("v1-dst"), 1000)
		// 用定宽 19 位名字模拟真实 unixnano（与实产备份名同宽才有字典序=时间序）。
		dst.setFile("a.txt.conflict-0000000000000000100", []byte("old1"), 0)
		dst.setFile("a.txt.conflict-0000000000000000200", []byte("old2"), 0)
		job := &Job{Direction: DirectionPush, Src: "", Dst: "", Recursive: true, ConflictPolicy: ConflictOverwrite}
		eng := &Engine{Concurrency: 1, BackupLoser: true, KeepMax: 2, Logger: slog.New(slog.DiscardHandler)}
		if err := eng.Sync(ctx, src, dst, job); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		left := conflictBackupsOf(dst, "a.txt")
		if len(left) != 2 {
			t.Fatalf("KeepMax=2 应修剪到 2 个副本，got %v", left)
		}
		if left[0] != "a.txt.conflict-0000000000000000200" {
			t.Fatalf("最旧副本 100 应被删除，got %v", left)
		}
		if got := readMockFS(dst, "a.txt"); got != "v2-src" {
			t.Fatalf("主路径应更新为源内容，got %q", got)
		}
		if got := readMockFS(dst, left[1]); got != "v1-dst" {
			t.Fatalf("新备份应保留旧目标内容，got %q", got)
		}
	}
}

// delOneFailFS 对指定路径的 Delete 返回错误（其余透传）。
type delOneFailFS struct {
	*mockFS
	failPath string
}

func (f *delOneFailFS) Delete(ctx context.Context, p string) error {
	if p == f.failPath {
		return errors.New("delete denied")
	}
	return f.mockFS.Delete(ctx, p)
}

// conflictBackupsOf 列出 base 的 `.conflict-*` 副本名（排序）。
func conflictBackupsOf(m *mockFS, base string) []string {
	var out []string
	for _, k := range mockKeys(m) {
		if strings.HasPrefix(k, base+".conflict-") {
			out = append(out, k)
		}
	}
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

// errReaderAt 在 ReadAt 时返回错误。
type errReaderAt struct{ err error }

func (e errReaderAt) ReadAt([]byte, int64) (int, error) { return 0, e.err }

// errWriterAt 在 WriteAt 时返回错误。
type errWriterAt struct{ err error }

func (w errWriterAt) WriteAt([]byte, int64) (int, error) { return 0, w.err }

// TestReadDiffBlock_AndWriteBlockDiffs：差异块读源 / 相同块读旧目标 / 各读失败与写失败返回 false。
func TestReadDiffBlock_AndWriteBlockDiffs(t *testing.T) {
	t.Parallel()
	e := &Engine{Logger: slog.New(slog.DiscardHandler)}
	ctx := context.Background()

	data := bytes.Repeat([]byte("A"), int(defaultBlockSize))
	data = append(data, bytes.Repeat([]byte("B"), 10)...)
	srcR := bytes.NewReader(data)
	dstR := bytes.NewReader(bytes.Repeat([]byte("C"), len(data)))

	// readDiffBlock：差异块从源读；相同块从旧目标读。
	buf := make([]byte, defaultBlockSize)
	if !e.readDiffBlock(buf, 0, true, "s", "t", srcR, dstR) || !bytes.Equal(buf, bytes.Repeat([]byte("A"), int(defaultBlockSize))) {
		t.Fatal("差异块应从源读")
	}
	if !e.readDiffBlock(buf, 0, false, "s", "t", srcR, dstR) || !bytes.Equal(buf, bytes.Repeat([]byte("C"), int(defaultBlockSize))) {
		t.Fatal("相同块应从旧目标读")
	}
	// 读失败：差异块读源失败 / 相同块读旧目标失败 ⇒ false。
	if e.readDiffBlock(buf, 0, true, "s", "t", errReaderAt{errors.New("src read")}, dstR) {
		t.Fatal("差异块读源失败应返回 false")
	}
	if e.readDiffBlock(buf, 0, false, "s", "t", srcR, errReaderAt{errors.New("dst read")}) {
		t.Fatal("相同块读旧目标失败应返回 false")
	}

	// writeBlockDiffs 成功：diff=[0] ⇒ 块0 源 A、块1（尾 10 字节）旧目标 C；返回 true。
	f := &fileTransfer{ctx: ctx, srcPath: "s.bin", tmpPath: "t.tmp", dstPath: "d.bin", srcE: &Entry{Size: int64(len(data))}}
	out := make([]byte, len(data))
	wr := &sliceWriterAt{buf: out}
	if !e.writeBlockDiffs(f, srcR, dstR, wr, []int{0}) {
		t.Fatal("writeBlockDiffs 应成功")
	}
	wantHead := bytes.Repeat([]byte("A"), int(defaultBlockSize))
	wantTail := bytes.Repeat([]byte("C"), 10)
	if !bytes.Equal(out[:defaultBlockSize], wantHead) || !bytes.Equal(out[defaultBlockSize:], wantTail) {
		t.Fatalf("写入内容不符: head=%q tail=%q", out[:4], out[defaultBlockSize:])
	}

	// 差异块读源失败 ⇒ false；相同块读旧目标失败 ⇒ false；WriteAt 失败 ⇒ false。
	out2 := make([]byte, len(data))
	if e.writeBlockDiffs(f, errReaderAt{errors.New("src read")}, dstR, &sliceWriterAt{buf: out2}, []int{0}) {
		t.Fatal("差异块读源失败应返回 false")
	}
	if e.writeBlockDiffs(f, srcR, errReaderAt{errors.New("dst read")}, &sliceWriterAt{buf: out2}, []int{0}) {
		t.Fatal("相同块读旧目标失败应返回 false")
	}
	if e.writeBlockDiffs(f, srcR, dstR, errWriterAt{errors.New("write fail")}, []int{0}) {
		t.Fatal("WriteAt 失败应返回 false")
	}
}

// sliceWriterAt 基于切片模拟 WriterAt（越界返回错误）。
type sliceWriterAt struct{ buf []byte }

func (s *sliceWriterAt) WriteAt(p []byte, off int64) (int, error) {
	if off < 0 || off+int64(len(p)) > int64(len(s.buf)) {
		return 0, io.ErrShortWrite
	}
	copy(s.buf[off:], p)
	return len(p), nil
}

// blkStubFS 是可注入 BlockAccessor 各探针失败的 mockFS 包装。
type blkStubFS struct {
	*mockFS
	readerAt io.ReaderAt
	rErr     error
	rClose   io.Closer
	wrAt     io.WriterAt
	wErr     error
	wrClose  io.Closer
}

func (b *blkStubFS) OpenReaderAt(context.Context, string) (io.ReaderAt, io.Closer, error) {
	if b.rErr != nil {
		return nil, nil, b.rErr
	}
	return b.readerAt, b.rClose, nil
}
func (b *blkStubFS) OpenWriterAt(context.Context, string, int64, int64) (io.WriterAt, io.Closer, error) {
	if b.wErr != nil {
		return nil, nil, b.wErr
	}
	return b.wrAt, b.wrClose, nil
}

// closeErrCloser 关闭时返回错误。
type closeErrCloser struct{ err error }

func (c closeErrCloser) Close() error { return c.err }

// TestSyncFileBlock_ErrorBranches：BlockAccessor 探针各失败点均返回 false（回退整文件）。
func TestSyncFileBlock_ErrorBranches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := &Engine{Logger: slog.New(slog.DiscardHandler)}
	srcData := bytes.Repeat([]byte("X"), int(defaultBlockSize)+5)
	dstData := bytes.Repeat([]byte("Y"), int(defaultBlockSize)+5)
	newF := func(src, dst FS) *fileTransfer {
		return &fileTransfer{
			ctx: ctx, src: src, dst: dst, job: &Job{}, rec: func(FileResult) {}, mu: new(sync.Mutex),
			srcE: &Entry{Size: int64(len(srcData)), MTime: 1}, d: &DiffEntry{},
			srcPath: "s.bin", tmpPath: "t.tmp", dstPath: "d.bin",
		}
	}

	// 仅一端实现 BlockAccessor（旧 mockFS 未实现）⇒ 回退。
	if e.syncFileBlock(newF(newMockFS(), newMockFS())) {
		t.Fatal("双方非 BlockAccessor 应返回 false")
	}

	// 源打开失败。
	if e.syncFileBlock(newF(
		&blkStubFS{mockFS: newMockFS(), rErr: errors.New("src open")},
		&blkStubFS{mockFS: newMockFS(), readerAt: bytes.NewReader(dstData)},
	)) {
		t.Fatal("源 OpenReaderAt 失败应返回 false")
	}

	// 旧目标打开失败。
	if e.syncFileBlock(newF(
		&blkStubFS{mockFS: newMockFS(), readerAt: bytes.NewReader(srcData)},
		&blkStubFS{mockFS: newMockFS(), rErr: errors.New("dst open")},
	)) {
		t.Fatal("旧目标 OpenReaderAt 失败应返回 false")
	}

	// BlockDiff 失败（源读取报错）。
	if e.syncFileBlock(newF(
		&blkStubFS{mockFS: newMockFS(), readerAt: errReaderAt{errors.New("diff read")}},
		&blkStubFS{mockFS: newMockFS(), readerAt: bytes.NewReader(dstData)},
	)) {
		t.Fatal("BlockDiff 失败应返回 false")
	}

	// 内容相同（无差异）⇒ 回退 false。
	if e.syncFileBlock(newF(
		&blkStubFS{mockFS: newMockFS(), readerAt: bytes.NewReader(srcData)},
		&blkStubFS{mockFS: newMockFS(), readerAt: bytes.NewReader(srcData)},
	)) {
		t.Fatal("无差异应返回 false（回退整文件）")
	}

	// OpenWriterAt 失败。
	if e.syncFileBlock(newF(
		&blkStubFS{mockFS: newMockFS(), readerAt: bytes.NewReader(srcData)},
		&blkStubFS{mockFS: newMockFS(), readerAt: bytes.NewReader(dstData), wErr: errors.New("writer open")},
	)) {
		t.Fatal("OpenWriterAt 失败应返回 false")
	}

	// writeBlockDiffs 失败（writerAt 报错）。
	if e.syncFileBlock(newF(
		&blkStubFS{mockFS: newMockFS(), readerAt: bytes.NewReader(srcData)},
		&blkStubFS{mockFS: newMockFS(), readerAt: bytes.NewReader(dstData), wrAt: errWriterAt{errors.New("write")}},
	)) {
		t.Fatal("写块失败应返回 false")
	}

	// 成功路径：差异块写源、相同块写旧目标；wrClose.Close 错误 ⇒ false。
	if e.syncFileBlock(newF(
		&blkStubFS{mockFS: newMockFS(), readerAt: bytes.NewReader(srcData)},
		&blkStubFS{mockFS: newMockFS(), readerAt: bytes.NewReader(dstData), wrAt: &sliceWriterAt{buf: make([]byte, len(srcData))},
			wrClose: closeErrCloser{errors.New("close fail")}},
	)) {
		t.Fatal("WriterAt Close 失败应返回 false（回退整文件）")
	}
}
