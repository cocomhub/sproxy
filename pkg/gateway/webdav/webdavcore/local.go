// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package webdavcore 提供仅依赖 pkg/sync 的 WebDAV 适配（NewHandler + webdavFS）。
// 与 pkg/gateway/webdav（含 remote:// 客户端适配）分离：pkg/server 无法 import
// 含 pkg/remote 的包（client e2e_test import server 构成测试期环）。
package webdavcore

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/webdav"

	"github.com/cocomhub/sproxy/pkg/sync"
)

// NewHandler 返回桥接 fs 的 WebDAV http.Handler。
// fs 为 nil 时返回 nil（调用方负责非空校验）。
func NewHandler(fs sync.FS) http.Handler {
	return NewHandlerWithLockSystem(fs, webdav.NewMemLS())
}

// NewHandlerWithLockSystem 同 NewHandler，但使用调用方提供的 LockSystem。
// ls 为 nil 时回落独立内存锁（与 NewHandler 行为一致）；同一 ls 跨请求共享即可让
// WebDAV LOCK 在多请求间生效。
func NewHandlerWithLockSystem(fs sync.FS, ls webdav.LockSystem) http.Handler {
	if fs == nil {
		return nil
	}
	if ls == nil {
		ls = webdav.NewMemLS()
	}
	base := &webdav.Handler{
		FileSystem: &webdavFS{fs: fs},
		LockSystem: ls,
	}
	// 上游 handler **不处理** `If-Match`/`If-None-Match`（源码里是 TODO）⇒ 包一层条件校验，
	// 否则客户端用 PROPFIND 的 ETag 做乐观并发会**静默失效**（后写者覆盖前写者）。
	return conditionalHandler{next: base, fs: fs}
}

// webdavFS 把 sync.FS 桥接为 x/net/webdav 的 FileSystem。
type webdavFS struct {
	fs sync.FS
}

// 编译期断言：webdavFS 实现 webdav.FileSystem。
var _ webdav.FileSystem = (*webdavFS)(nil)

// Mkdir 创建目录（sync.FS.MakeDir）。
// RFC 4918 要求 MKCOL 对已存在资源返回 405：sync.FS.MakeDir 幂等（已存在返回 nil），
// 故此处先 Stat 存在性——已存在返回 os.ErrExist（webdav handler 非 NotExist 错误 → 405）。
func (w *webdavFS) Mkdir(ctx context.Context, name string, _ os.FileMode) error {
	rel := cleanRel(name)
	// RFC 4918 MKCOL：父集合不存在 ⇒ 409（上游 handler 把 os.ErrNotExist 映射为 409）。
	// sync.FS.MakeDir 是 MkdirAll（递归建父），不先校验父目录会静默创建多级。
	if parent := path.Dir(rel); parent != "." && parent != "" {
		pe, perr := w.fs.Stat(ctx, parent)
		if perr != nil && !os.IsNotExist(perr) {
			return perr
		}
		if pe == nil || !pe.IsDir {
			return os.ErrNotExist
		}
	}
	entry, err := w.fs.Stat(ctx, rel)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if entry != nil {
		return os.ErrExist
	}
	return w.fs.MakeDir(ctx, rel)
}

// RemoveAll 删除文件/目录树。DELETE 集合按 RFC 4918 是 Depth: infinity（递归）：
// sync.FS.Delete 只删单条（目录非空会失败 → 上游映射 405），故先递归删子项再删自身。
func (w *webdavFS) RemoveAll(ctx context.Context, name string) error {
	rel := cleanRel(name)
	if rel == "" {
		return os.ErrInvalid // 根由挂载层保护
	}
	entry, err := w.fs.Stat(ctx, rel)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if entry == nil {
		return nil
	}
	if entry.IsDir {
		if derr := w.removeDirChildren(ctx, rel); derr != nil {
			return derr
		}
	}
	return w.fs.Delete(ctx, rel)
}

// removeDirChildren 递归删除目录的所有子项。
func (w *webdavFS) removeDirChildren(ctx context.Context, rel string) error {
	children, err := w.fs.ListDir(ctx, rel)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, child := range children {
		if cerr := w.RemoveAll(ctx, path.Join(rel, child.Name)); cerr != nil {
			return cerr
		}
	}
	return nil
}

// Rename 重命名/移动（sync.FS.Rename）。
func (w *webdavFS) Rename(ctx context.Context, oldName, newName string) error {
	return w.fs.Rename(ctx, cleanRel(oldName), cleanRel(newName))
}

// Stat 返回文件元信息；不存在时返回 os.ErrNotExist（webdav handler 依赖它判 404）。
func (w *webdavFS) Stat(ctx context.Context, name string) (os.FileInfo, error) {
	entry, err := w.fs.Stat(ctx, cleanRel(name))
	if err != nil {
		return nil, err
	}
	if entry == nil {
		return nil, os.ErrNotExist
	}
	return &webdavFileInfo{entry: *entry}, nil
}

// OpenFile 按 flag 分派读写。
//   - 读（无 O_CREATE/O_TRUNC/O_WRONLY）：文件**流式**返回（见 openStream），
//     目录返回目录条目快照（PROPFIND 列举用 Readdir）。
//   - 写（含 O_CREATE/O_TRUNC/O_WRONLY 之一）：返回 writeFile（小对象内存缓冲，
//     超过阈值落临时文件），io.Copy 写入后由 Stat()/Close() 经 fs.WriteFile 落盘
//     （sync.FS 语义为全量覆盖）。
func (w *webdavFS) OpenFile(ctx context.Context, name string, flag int, _ os.FileMode) (webdav.File, error) {
	rel := cleanRel(name)
	isWrite := flag&(os.O_CREATE|os.O_TRUNC|os.O_WRONLY|os.O_RDWR) != 0

	entry, err := w.fs.Stat(ctx, rel)
	if err != nil {
		return nil, err
	}

	if !isWrite {
		// 读路径：目录（PROPFIND 列举）或文件（GET）。
		if entry == nil {
			return nil, os.ErrNotExist
		}
		if entry.IsDir {
			return newDirFile(ctx, w.fs, rel, *entry), nil
		}
		return w.openStream(ctx, rel, *entry)
	}

	// 写路径：内存缓冲，Stat()/Close() 时落盘。
	return &writeFile{ctx: ctx, fs: w.fs, rel: rel}, nil
}

// openStream 以**流式**方式返回可读文件（2026-12-04 审计修复）。
//
// 缺陷：此前读路径 `io.ReadAll(rc)` 把整个对象读进内存再交给 `http.ServeContent` ——
// 一次 6 GiB 的 DAV 下载 = 6 GiB 堆（外部可触发 OOM），而且「Range 只取 1 MiB」也要先
// 把全文件读完。DAV 是**挂载面**（Explorer / rclone mount / 编辑器都会整目录读），
// 这条路径的可被触发性很高。
//
// 现在的两条分支：
//   - 后端支持随机读（本地卷 `*os.File` 等）⇒ 直接转交（ServeContent 自己 Seek，
//     206/416/Content-Range 全按 RFC，零拷贝）；
//   - 只能顺序读 ⇒ 包成 streamFile：用 `Entry.Size` 回答「总长」探测，向前的 Seek 用
//     **丢弃**实现（内存 O(1)，代价是区间起点之前的字节要读过去）。
func (w *webdavFS) openStream(ctx context.Context, rel string, entry sync.Entry) (webdav.File, error) {
	rc, err := w.fs.OpenRead(ctx, rel)
	if err != nil {
		return nil, err
	}
	info := &webdavFileInfo{entry: entry}
	if rs, ok := rc.(io.ReadSeeker); ok {
		return &seekFile{ReadSeeker: rs, closer: rc, info: info}, nil
	}
	return &streamFile{c: rc, size: entry.Size, info: info}, nil
}

// seekFile 是「后端本身可随机读」的直通包装（Close 交回底层）。
type seekFile struct {
	io.ReadSeeker
	closer io.Closer
	info   os.FileInfo
}

func (f *seekFile) Stat() (os.FileInfo, error)           { return f.info, nil }
func (f *seekFile) Close() error                         { return f.closer.Close() }
func (f *seekFile) Write(_ []byte) (int, error)          { return 0, fmt.Errorf("webdav seekFile: 只读") }
func (f *seekFile) Readdir(_ int) ([]os.FileInfo, error) { return nil, os.ErrInvalid }

// streamFile 把**顺序读**流伪装成可 Seek 的文件（http.ServeContent 需要 io.Seeker）：
//   - `Seek(0, io.SeekEnd)` 直接回答已知总长（不读流）；
//   - 向前 Seek 用 `io.CopyN(io.Discard, …)` 丢弃中间字节（内存恒定，无缓冲）；
//   - 向后 Seek 返回 `os.ErrInvalid`（ServeContent 的调用序列不会向后，除非上面的总长
//     探测被误当成真实位置——本实现探测不移动 pos，所以不会发生）。
type streamFile struct {
	c    io.ReadCloser
	size int64
	pos  int64
	info os.FileInfo
}

func (f *streamFile) Read(p []byte) (int, error) {
	n, err := f.c.Read(p)
	f.pos += int64(n)
	return n, err
}

func (f *streamFile) Stat() (os.FileInfo, error)           { return f.info, nil }
func (f *streamFile) Close() error                         { return f.c.Close() }
func (f *streamFile) Write(_ []byte) (int, error)          { return 0, fmt.Errorf("webdav streamFile: 只读") }
func (f *streamFile) Readdir(_ int) ([]os.FileInfo, error) { return nil, os.ErrInvalid }

func (f *streamFile) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekEnd:
		if offset == 0 {
			return f.size, nil // 总长探测：回答元信息，且**不改变读取位置**
		}
		return 0, os.ErrInvalid
	case io.SeekStart:
		return f.seekTo(offset)
	case io.SeekCurrent:
		return f.seekTo(f.pos + offset)
	default:
		return 0, os.ErrInvalid
	}
}

func (f *streamFile) seekTo(target int64) (int64, error) {
	if target < 0 {
		return 0, os.ErrInvalid
	}
	if target == f.pos {
		return f.pos, nil
	}
	if target < f.pos {
		return 0, os.ErrInvalid // 顺序流不可回退
	}
	skip := target - f.pos
	if _, err := io.CopyN(io.Discard, f.c, skip); err != nil {
		return f.pos, err
	}
	f.pos = target
	return f.pos, nil
}

// cleanRel 归一 WebDAV 路径为 sync.FS 相对路径（去掉前导 /，拒绝空与 .. 逃逸）。
// 返回 "" 表示根。
func cleanRel(name string) string {
	clean := path.Clean("/" + strings.TrimPrefix(name, "/"))
	trimmed := strings.TrimPrefix(clean, "/")
	if trimmed == "." || trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "../") || trimmed == ".." {
		return "" // 越界路径按根处理（webdav handler 已做 stripPrefix 防穿越，此处兜底）
	}
	return trimmed
}

// webdavFileInfo 实现 os.FileInfo（webdav handler 用 Name/Size/IsDir/ModTime）。
type webdavFileInfo struct {
	entry sync.Entry
}

func (f *webdavFileInfo) Name() string       { return f.entry.Name }
func (f *webdavFileInfo) Size() int64        { return f.entry.Size }
func (f *webdavFileInfo) Mode() os.FileMode  { return modeOf(f.entry) }
func (f *webdavFileInfo) ModTime() time.Time { return time.Unix(0, f.entry.MTime) }
func (f *webdavFileInfo) IsDir() bool        { return f.entry.IsDir }
func (f *webdavFileInfo) Sys() any           { return nil }

// ETag 实现上游 `webdav.ETager`：有内容校验和时给**强 ETag**（PROPFIND 的 `<getetag>` 与
// 条件请求用同一值）；没有则返回 ErrNotImplemented，回退上游 `mtime+size` 启发式。
func (f *webdavFileInfo) ETag(ctx context.Context) (string, error) {
	return webdavETag{entry: f.entry}.ETag(ctx)
}

// modeOf 由 Entry 派生 os.FileMode（目录加 ModeDir 位）。
func modeOf(e sync.Entry) os.FileMode {
	if e.IsDir {
		return 0o755 | os.ModeDir
	}
	return 0o644
}

// dirFile 表示目录条目的读打开（PROPFIND 列举）。
type dirFile struct {
	//nolint:containedctx // S8242 已评估：webdav.File 无 ctx 参数，存储请求 ctx 是唯一实现途径——与下行 NOSONAR 双抑制
	ctx   context.Context // NOSONAR: S8242 — webdav.File 接口方法无 ctx 参数，存储请求 ctx 是实现该接口的唯一途径
	fs    sync.FS
	rel   string
	info  os.FileInfo
	ents  []os.FileInfo // 一次性快照
	index int
}

func newDirFile(ctx context.Context, fs sync.FS, rel string, e sync.Entry) *dirFile {
	return &dirFile{ctx: ctx, fs: fs, rel: rel, info: &webdavFileInfo{entry: e}}
}

func (d *dirFile) Stat() (os.FileInfo, error) { return d.info, nil }
func (d *dirFile) Write(_ []byte) (int, error) {
	return 0, os.ErrInvalid // 目录不可写
}
func (d *dirFile) Read(_ []byte) (int, error) { return 0, os.ErrInvalid } // 目录不可读
func (d *dirFile) Seek(_ int64, _ int) (int64, error) {
	return 0, os.ErrInvalid
}
func (d *dirFile) Close() error { return nil }

// Readdir 返回目录条目（webdav walkFS 用；count<=0 时全部返回）。
func (d *dirFile) Readdir(count int) ([]os.FileInfo, error) {
	if d.ents == nil {
		entries, err := d.fs.ListDir(d.ctx, d.rel)
		if err != nil {
			return nil, err
		}
		infos := make([]os.FileInfo, 0, len(entries))
		for _, e := range entries {
			infos = append(infos, &webdavFileInfo{entry: e})
		}
		sort.Slice(infos, func(i, j int) bool { return infos[i].Name() < infos[j].Name() })
		d.ents = infos
	}
	if count <= 0 {
		out := d.ents[d.index:]
		d.index = len(d.ents)
		return out, nil
	}
	if d.index >= len(d.ents) {
		return nil, io.EOF
	}
	end := min(d.index+count, len(d.ents))
	out := d.ents[d.index:end]
	d.index = end
	return out, nil
}

// davWriteMemLimit 是写路径的内存缓冲阈值：小于它留在内存（DAV 客户端大量写小文件），
// 超过即**落临时文件**（否则一次 6 GiB 的 PUT 会把整个对象放进 RSS —— 与读路径同一类缺陷）。
const davWriteMemLimit = 1 << 20

// writeFile 是写路径的缓冲文件：小对象在内存、大对象 spool 到临时文件，
// Stat()/Close() 时经 fs.WriteFile 落盘（sync.FS.WriteFile 为全量覆盖语义）。
type writeFile struct {
	flushed bool
	//nolint:containedctx // S8242 已评估：同 dirFile——webdav.File 无 ctx 参数，双抑制
	ctx context.Context // NOSONAR: S8242 — webdav.File 接口方法无 ctx 参数，存储请求 ctx 是实现该接口的唯一途径
	fs  sync.FS
	rel string
	buf bytes.Buffer
	// spool 非 nil 表示已溢出到临时文件（此时 buf 已被清空，唯一副本在 spool）。
	spool *os.File
	size  int64
}

func (w *writeFile) Write(p []byte) (int, error) {
	w.size += int64(len(p))
	if w.spool == nil && w.buf.Len()+len(p) <= davWriteMemLimit {
		return w.buf.Write(p)
	}
	if err := w.spill(); err != nil {
		return 0, err
	}
	return w.spool.Write(p)
}

// spill 把内存缓冲转入临时文件（幂等）。临时文件在 flush 结束时删除。
func (w *writeFile) spill() error {
	if w.spool != nil {
		return nil
	}
	f, err := os.CreateTemp("", "sproxy-dav-put-*")
	if err != nil {
		return err
	}
	if _, err := f.Write(w.buf.Bytes()); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return err
	}
	w.buf.Reset()
	w.spool = f
	return nil
}

func (w *writeFile) Read(_ []byte) (int, error) { return 0, os.ErrInvalid }
func (w *writeFile) Seek(offset int64, whence int) (int64, error) {
	if offset == 0 && whence == io.SeekStart {
		return 0, nil
	}
	return 0, fmt.Errorf("webdav writeFile: seek 仅支持起点")
}
func (w *writeFile) Readdir(_ int) ([]os.FileInfo, error) { return nil, os.ErrInvalid }

// Stat 返回写后元信息；尚未落盘时先 flush（webdav handler 在 io.Copy 后先 Stat 再 Close）。
func (w *writeFile) Stat() (os.FileInfo, error) {
	if err := w.flush(); err != nil {
		return nil, err
	}
	entry, err := w.fs.Stat(w.ctx, w.rel)
	if err != nil {
		return nil, err
	}
	if entry == nil {
		return nil, os.ErrNotExist
	}
	return &webdavFileInfo{entry: *entry}, nil
}

// Close 落盘缓冲内容（幂等：已 flush 过则不再重复写）。
func (w *writeFile) Close() error {
	return w.flush()
}

// flush 把缓冲内容经 fs.WriteFile 落盘（sync.FS.WriteFile 为全量覆盖，与 PUT 幂等一致）。
func (w *writeFile) flush() error {
	if w.flushed {
		return nil
	}
	w.flushed = true
	// mtime 传 0：PUT 覆盖写应刷新为当前时间（不得沿用旧条目 MTime，否则
	// Last-Modified / mtime+size 回退 ETag / If-Unmodified-Since 停留在旧版本）。
	if w.spool == nil {
		return w.fs.WriteFile(w.ctx, sync.LogicalKey{}, w.rel, bytes.NewReader(w.buf.Bytes()), w.size, 0)
	}
	// 大对象：从临时文件流式转写（内存恒定）。
	name := w.spool.Name()
	defer func() {
		_ = w.spool.Close()
		_ = os.Remove(name)
		w.spool = nil
	}()
	if _, err := w.spool.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return w.fs.WriteFile(w.ctx, sync.LogicalKey{}, w.rel, w.spool, w.size, 0)
}

// 编译期断言。
var _ webdav.File = (*seekFile)(nil)
var _ webdav.File = (*streamFile)(nil)
var _ webdav.File = (*dirFile)(nil)
var _ webdav.File = (*writeFile)(nil)
