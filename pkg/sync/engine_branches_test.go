// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// engine_branches_test.go 覆盖 Engine 的**失败/边界分支**（此前多为 13~72% 覆盖）：
//   - pruneBackups：KeepMax 语义、列目录失败、删除失败（best-effort 不中断同步）；
//   - syncDir：SyncEmptyDirs 关闭、冲突改名、目录覆盖文件、建目录失败；
//   - propagateDeletes：ctx 取消、枚举失败、源 stat 失败（记 error 结果）、实际删除；
//   - readDiffBlock：差异块读源失败 / 相同块读旧目标失败（回退整文件复制）；
//   - diffErrString：nil 错误 ⇒ 空串。
//
// 这些分支决定了「同步遇到异常时是回退还是中断」，写错会让一轮同步在不该失败的地方中断。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---- 小替身 ----

// pruneFS 用假列表/假删除驱动 pruneBackups（并记录 Delete 调用）。
type pruneFS struct {
	FS
	listErr   error
	deleteErr error
	entries   []Entry
	deleted   []string
}

func (f *pruneFS) ListDir(context.Context, string) ([]Entry, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.entries, nil
}

func (f *pruneFS) Delete(_ context.Context, path string) error {
	f.deleted = append(f.deleted, path)
	return f.deleteErr
}

// dirRecordFS 记录 syncDir 的 Rename/Delete/MakeDir 调用，并可注入错误。
type dirRecordFS struct {
	FS
	renameErr error
	deleteErr error
	mkdirErr  error
	calls     []string
}

func (f *dirRecordFS) Rename(_ context.Context, from, to string) error {
	f.calls = append(f.calls, "Rename:"+from+"->"+to)
	return f.renameErr
}

func (f *dirRecordFS) Delete(_ context.Context, p string) error {
	f.calls = append(f.calls, "Delete:"+p)
	return f.deleteErr
}

func (f *dirRecordFS) MakeDir(_ context.Context, p string) error {
	f.calls = append(f.calls, "MakeDir:"+p)
	return f.mkdirErr
}

var _ FS = (*dirRecordFS)(nil)

// ---- pruneBackups ----

// TestEngine_PruneBackups 锁定修剪语义：保留最新 KeepMax 份（名字节序 = unixnano 时间序），
// 删最旧；KeepMax<=0 ⇒ 不限制（no-op）。
func TestEngine_PruneBackups(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// KeepMax 0 ⇒ 不删任何副本。
	noKeep := &pruneFS{entries: []Entry{{Name: "a.txt.conflict-1"}, {Name: "a.txt.conflict-2"}, {Name: "a.txt.conflict-3"}}}
	(&Engine{}).pruneBackups(ctx, noKeep, "a.txt")
	if len(noKeep.deleted) != 0 {
		t.Fatalf("KeepMax<=0 不得修剪，got %v", noKeep.deleted)
	}

	// 3 份保留 1 份 ⇒ 删最旧的两个（名字节序）。
	f := &pruneFS{entries: []Entry{
		{Name: "a.txt.conflict-300"},
		{Name: "a.txt.conflict-100"},
		{Name: "other.txt"}, // 非备份，不参与
		{Name: "a.txt.conflict-200"},
	}}
	(&Engine{KeepMax: 1}).pruneBackups(ctx, f, "dir/a.txt")
	want := []string{"dir/a.txt.conflict-100", "dir/a.txt.conflict-200"}
	if strings.Join(f.deleted, ",") != strings.Join(want, ",") {
		t.Fatalf("修剪了 %v，want %v", f.deleted, want)
	}

	// 数量不超过 KeepMax ⇒ 一个都不删。
	f2 := &pruneFS{entries: []Entry{{Name: "a.txt.conflict-1"}}}
	(&Engine{KeepMax: 3}).pruneBackups(ctx, f2, "a.txt")
	if len(f2.deleted) != 0 {
		t.Fatalf("未超额不得修剪，got %v", f2.deleted)
	}
}

// TestEngine_PruneBackups_ErrorBestEffort 锁定「修剪是 best-effort」：列目录失败 / 删除失败
// 都只告警，绝不 panic 也不返回错误（不阻断同步主流程）。
func TestEngine_PruneBackups_ErrorBestEffort(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := &Engine{KeepMax: 1}

	(&Engine{KeepMax: 1, Logger: nil}).pruneBackups(ctx, &pruneFS{listErr: errors.New("list boom")}, "a.txt")
	e.pruneBackups(ctx, &pruneFS{
		entries:   []Entry{{Name: "a.txt.conflict-1"}, {Name: "a.txt.conflict-2"}},
		deleteErr: errors.New("delete boom"),
	}, "a.txt")
}

// ---- syncDir ----

// TestEngine_SyncDir_Branches 锁定目录条目的四类分支：
// SyncEmptyDirs 关闭 ⇒ skipped；冲突改名（成功/失败）；目录覆盖文件先删（成功/失败）；建目录失败。
func TestEngine_SyncDir_Branches(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// ① SyncEmptyDirs 关闭 ⇒ 直接 skipped，不触碰 dst。
	f1 := &dirRecordFS{}
	var got []FileResult
	(&Engine{}).syncDir(ctx, f1, &Job{}, &DiffEntry{Action: ActionUpdated}, "d", func(r FileResult) { got = append(got, r) })
	if len(got) != 1 || got[0].Action != ActionSkipped || len(f1.calls) != 0 {
		t.Fatalf("关闭同步空目录时应 skipped 且不动 dst: %v / %v", got, f1.calls)
	}

	// ② ActionConflictRenamed ⇒ 先改名再建目录。
	f2 := &dirRecordFS{}
	got = nil
	(&Engine{}).syncDir(ctx, f2, &Job{SyncEmptyDirs: true},
		&DiffEntry{Action: ActionConflictRenamed, RenameDstTo: "d.conflict-1"}, "d", func(r FileResult) { got = append(got, r) })
	if strings.Join(f2.calls, ",") != "Rename:d->d.conflict-1,MakeDir:d" {
		t.Fatalf("冲突改名+建目录调用顺序不符: %v", f2.calls)
	}
	if len(got) != 1 || got[0].Action != ActionConflictRenamed {
		t.Fatalf("结果应为 conflict_renamed: %+v", got)
	}

	// ③ 冲突改名失败 ⇒ 记错误结果（不再建目录）。
	f3 := &dirRecordFS{renameErr: errors.New("rename boom")}
	got = nil
	(&Engine{}).syncDir(ctx, f3, &Job{SyncEmptyDirs: true},
		&DiffEntry{Action: ActionConflictRenamed, RenameDstTo: "d.conflict-1"}, "d", func(r FileResult) { got = append(got, r) })
	if len(got) != 1 || got[0].ErrClass != ErrClassFatal || !strings.Contains(got[0].Error, "冲突改名失败") {
		t.Fatalf("改名失败应记 fatal 错误结果: %+v", got)
	}
	if len(f3.calls) != 1 {
		t.Fatalf("改名失败后不得再建目录: %v", f3.calls)
	}

	// ④ 目录覆盖同名文件 ⇒ 先删文件再建目录。
	f4 := &dirRecordFS{}
	got = nil
	(&Engine{}).syncDir(ctx, f4, &Job{SyncEmptyDirs: true},
		&DiffEntry{Action: ActionUpdated, Dst: &Entry{IsDir: false}}, "d", func(r FileResult) { got = append(got, r) })
	if strings.Join(f4.calls, ",") != "Delete:d,MakeDir:d" {
		t.Fatalf("目录覆盖文件应先删后建: %v", f4.calls)
	}

	// ⑤ 删冲突文件失败 ⇒ 错误结果。
	f5 := &dirRecordFS{deleteErr: errors.New("delete boom")}
	got = nil
	(&Engine{}).syncDir(ctx, f5, &Job{SyncEmptyDirs: true},
		&DiffEntry{Action: ActionUpdated, Dst: &Entry{IsDir: false}}, "d", func(r FileResult) { got = append(got, r) })
	if len(got) != 1 || !strings.Contains(got[0].Error, "删除冲突文件失败") {
		t.Fatalf("删冲突文件失败应报错: %+v", got)
	}

	// ⑥ 建目录失败 ⇒ 错误结果。
	f6 := &dirRecordFS{mkdirErr: errors.New("mkdir boom")}
	got = nil
	(&Engine{}).syncDir(ctx, f6, &Job{SyncEmptyDirs: true},
		&DiffEntry{Action: ActionUpdated, Dst: &Entry{IsDir: true}}, "d", func(r FileResult) { got = append(got, r) })
	if len(got) != 1 || !strings.Contains(got[0].Error, "创建目录失败") {
		t.Fatalf("建目录失败应报错: %+v", got)
	}
}

// ---- propagateDeletes ----

// TestEngine_PropagateDeletes_Branches 锁定删除传播的失败分支：
// ctx 取消 ⇒ 立即返回错误；目标枚举失败 ⇒ 包装错误；源 stat 失败 ⇒ 记 error 结果（不中断）；
// 源已无的同名文件 ⇒ 实际删除。
func TestEngine_PropagateDeletes_Branches(t *testing.T) {
	t.Parallel()
	e := &Engine{}

	// ① ctx 取消 ⇒ 立即返回（不枚举）。
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := e.propagateDeletes(canceled, NewLocalFS(t.TempDir(), nil), NewLocalFS(t.TempDir(), nil),
		&Job{DeletePolicy: DeletePropagate}, func(FileResult) {}); err == nil {
		t.Fatal("ctx 取消应返回错误")
	}

	// ② 目标枚举失败 ⇒ 包装错误（含「枚举目标目录失败」）。
	//    WalkEntries 先 Stat 根（须返回目录），再 ListDir（此处注入失败）。
	dstErr := &walkErrFS{}
	if err := e.propagateDeletes(context.Background(), NewLocalFS(t.TempDir(), nil), dstErr,
		&Job{DeletePolicy: DeletePropagate}, func(FileResult) {}); err == nil || !strings.Contains(err.Error(), "枚举目标目录失败") {
		t.Fatalf("目标枚举失败应包装返回，got %v", err)
	}

	// ③ 源 stat 失败 ⇒ 记 ActionError 结果（不返回错误，derr 只告警）。
	dstRoot := t.TempDir()
	dst := NewLocalFS(dstRoot, nil)
	if err := dst.WriteFile(context.Background(), LogicalKey{}, "extra.txt", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("WriteFile dst: %v", err)
	}
	badSrc := &statErrorFS{}
	var results []FileResult
	job := &Job{Src: "", Dst: "", Recursive: true, DeletePolicy: DeletePropagate}
	if err := e.propagateDeletes(context.Background(), badSrc, dst, job, func(r FileResult) { results = append(results, r) }); err != nil {
		t.Fatalf("源 stat 失败不应让传播整体报错: %v", err)
	}
	if len(results) != 1 || results[0].Action != ActionError || !strings.Contains(results[0].Error, "stat boom") {
		t.Fatalf("源 stat 失败应记 error 结果: %+v", results)
	}

	// ④ 源已不存在 ⇒ 删除目标多余文件。
	srcRoot := t.TempDir()
	dst2Root := t.TempDir()
	dst2 := NewLocalFS(dst2Root, nil)
	if err := dst2.WriteFile(context.Background(), LogicalKey{}, "gone.txt", strings.NewReader("x"), 1, 0); err != nil {
		t.Fatalf("WriteFile dst2: %v", err)
	}
	results = nil
	if derr := e.propagateDeletes(context.Background(), NewLocalFS(srcRoot, nil), dst2, job,
		func(r FileResult) { results = append(results, r) }); derr != nil {
		t.Fatalf("删除传播失败: %v", derr)
	}
	if _, serr := os.Stat(filepath.Join(dst2Root, "gone.txt")); !os.IsNotExist(serr) {
		t.Fatalf("源已不存在时目标应被删除: %v", serr)
	}
	if len(results) != 1 || results[0].Action != ActionDeleted {
		t.Fatalf("应记 ActionDeleted: %+v", results)
	}
}

// walkErrFS 的根 Stat 是目录、ListDir 恒失败（模拟目标枚举失败）。
type walkErrFS struct{ FS }

func (walkErrFS) Stat(context.Context, string) (*Entry, error) {
	return &Entry{Path: "", IsDir: true}, nil
}

func (walkErrFS) ListDir(context.Context, string) ([]Entry, error) {
	return nil, errors.New("walk boom")
}

// statErrorFS 的 Stat 恒失败（模拟源端不可读）。
type statErrorFS struct{ FS }

func (statErrorFS) Stat(context.Context, string) (*Entry, error) {
	return nil, errors.New("stat boom")
}

// ---- readDiffBlock / diffErrString ----

// failingReaderAt 的 ReadAt 恒失败（模拟块读失败 ⇒ 必须回退整文件复制）。
type failingReaderAt struct{}

func (failingReaderAt) ReadAt([]byte, int64) (int, error) { return 0, errors.New("read boom") }

// TestEngine_ReadDiffBlock 锁定块级读的两条失败分支：差异块读源失败 / 相同块读旧目标失败
// ⇒ 返回 false（调用方回退整文件复制）。
func TestEngine_ReadDiffBlock(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	buf := make([]byte, 4)
	good := bytes.NewReader([]byte("abcd"))

	if ok := e.readDiffBlock(buf, 0, true, "src", "tmp", failingReaderAt{}, good); ok {
		t.Error("差异块读源失败应返回 false")
	}
	if ok := e.readDiffBlock(buf, 0, false, "src", "tmp", good, failingReaderAt{}); ok {
		t.Error("相同块读旧目标失败应返回 false")
	}
	if ok := e.readDiffBlock(buf, 0, true, "src", "tmp", good, failingReaderAt{}); !ok {
		t.Error("差异块读源成功应返回 true")
	}
	if ok := e.readDiffBlock(buf, 0, false, "src", "tmp", failingReaderAt{}, good); !ok {
		t.Error("相同块读旧目标成功应返回 true")
	}
}

// TestEngine_DiffErrString 锁定 nil 错误 ⇒ 空串（供失败结果拼装使用）。
func TestEngine_DiffErrString(t *testing.T) {
	t.Parallel()
	if got := diffErrString(&DiffEntry{}); got != "" {
		t.Errorf("nil Err 应空串，got %q", got)
	}
	if got := diffErrString(&DiffEntry{Err: errors.New("boom")}); got != "boom" {
		t.Errorf("错误文本不符: %q", got)
	}
}

var _ io.ReaderAt = failingReaderAt{}

// ---- syncFileBlock 回退分支 ----

// fakeBAFS 实现 FS 基础面 + BlockAccessor，并可按需注入读/写打开错误与关闭错误。
type fakeBAFS struct {
	bareCapsFS
	openReadErr  error
	openWriteErr error
	reader       io.ReaderAt
	writer       io.WriterAt
	closeErr     error
}

func (f *fakeBAFS) OpenReaderAt(context.Context, string) (io.ReaderAt, io.Closer, error) {
	if f.openReadErr != nil {
		return nil, nil, f.openReadErr
	}
	return f.reader, closerFunc{nil}, nil
}

func (f *fakeBAFS) OpenWriterAt(context.Context, string, int64, int64) (io.WriterAt, io.Closer, error) {
	if f.openWriteErr != nil {
		return nil, nil, f.openWriteErr
	}
	w := f.writer
	if w == nil {
		w = &bufWriterAt{buf: &bytes.Buffer{}}
	}
	return w, closerFunc{f.closeErr}, nil
}

// closerFunc 把「关闭函数可能返回错误」包成 io.Closer（nil 函数 = no-op）。
type closerFunc struct{ err error }

func (c closerFunc) Close() error { return c.err }

// failingWriterAt 的 WriteAt 恒失败（模拟目标写失败 ⇒ 回退整文件复制）。
type failingWriterAt struct{}

func (failingWriterAt) WriteAt([]byte, int64) (int, error) { return 0, errors.New("write boom") }

// TestEngine_SyncFileBlock_FallbackBranches 锁定块级增量复制的每条**回退**分支：
// 任一端不支持 BlockAccessor / 打开源读失败 / 打开旧目标失败 / 块比对失败 /
// 无差异块 / 打开写失败 / 写块失败 / 关闭失败 —— 全部必须返回 false（调用方回退整文件复制），
// 不得 panic、不得返回 true 假装已写完。
func TestEngine_SyncFileBlock_FallbackBranches(t *testing.T) {
	t.Parallel()
	e := &Engine{}
	ctx := context.Background()
	srcData := bytes.NewReader([]byte("hello"))
	dstData := bytes.NewReader([]byte("world"))
	ft := func(src, dst FS) *fileTransfer {
		return &fileTransfer{ctx: ctx, src: src, dst: dst,
			srcPath: "src.bin", tmpPath: "tmp.bin", dstPath: "dst.bin",
			srcE: &Entry{Path: "src.bin", Size: 5}}
	}

	// ① 任一端不支持 BlockAccessor ⇒ 回退。
	ba := &fakeBAFS{reader: srcData}
	if e.syncFileBlock(ft(&bareCapsFS{}, ba)) {
		t.Error("源不支持 BlockAccessor 应返回 false")
	}
	if e.syncFileBlock(ft(ba, &bareCapsFS{})) {
		t.Error("目标不支持 BlockAccessor 应返回 false")
	}

	// ② 打开源读失败 ⇒ 回退。
	if e.syncFileBlock(ft(&fakeBAFS{openReadErr: errors.New("open src boom")}, ba)) {
		t.Error("打开源读失败应返回 false")
	}
	// ③ 打开旧目标读失败 ⇒ 回退。
	dstOpenErr := &fakeBAFS{openReadErr: errors.New("open tmp boom")}
	if e.syncFileBlock(ft(&fakeBAFS{reader: bytes.NewReader([]byte("hello"))}, dstOpenErr)) {
		t.Error("打开旧目标失败应返回 false")
	}
	// ④ 块比对失败（长度探测失败）⇒ 回退。
	if e.syncFileBlock(ft(&fakeBAFS{reader: failingReaderAt{}}, &fakeBAFS{reader: failingReaderAt{}})) {
		t.Error("块比对失败应返回 false")
	}
	// ⑤ 无差异块（内容一致）⇒ 回退整文件复制（overwrite 语义要求新文件存在）。
	identical1 := bytes.NewReader([]byte("same"))
	identical2 := bytes.NewReader([]byte("same"))
	if e.syncFileBlock(ft(&fakeBAFS{reader: identical1}, &fakeBAFS{reader: identical2})) {
		t.Error("无差异块应返回 false 回退整文件")
	}
	// ⑥ 打开写失败 ⇒ 回退。
	dstWriteErr := &fakeBAFS{reader: dstData, openWriteErr: errors.New("open write boom")}
	if e.syncFileBlock(ft(&fakeBAFS{reader: srcData}, dstWriteErr)) {
		t.Error("打开写失败应返回 false")
	}
	// ⑦ 写块失败 ⇒ 回退。
	dstBadWriter := &fakeBAFS{reader: bytes.NewReader([]byte("world")), writer: failingWriterAt{}}
	if e.syncFileBlock(ft(&fakeBAFS{reader: bytes.NewReader([]byte("hello"))}, dstBadWriter)) {
		t.Error("写块失败应返回 false")
	}
	// ⑧ 关闭失败 ⇒ 回退。
	var out bytes.Buffer
	bufWriter := &bufWriterAt{buf: &out}
	dstCloseErr := &fakeBAFS{reader: bytes.NewReader([]byte("world")), writer: bufWriter, closeErr: errors.New("close boom")}
	if e.syncFileBlock(ft(&fakeBAFS{reader: bytes.NewReader([]byte("hello"))}, dstCloseErr)) {
		t.Error("关闭失败应返回 false")
	}
}

// bufWriterAt 把 WriteAt 落到内存 buffer（供块级写成功路径用）。
type bufWriterAt struct {
	buf *bytes.Buffer
}

func (b *bufWriterAt) WriteAt(p []byte, _ int64) (int, error) { return b.buf.Write(p) }
