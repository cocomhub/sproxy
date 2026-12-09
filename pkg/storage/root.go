// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package storage

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/cipherstream"
)

// LayoutVersion 是当前存储布局版本。OpenRoot 时校验/写入 <root>/LAYOUT_VERSION。
const LayoutVersion = "2"

// layoutVersionFile 是布局版本标记文件名。
const layoutVersionFile = "LAYOUT_VERSION"

// Root 封装 os.Root，附带布局版本校验。所有文件操作相对 root，防穿越/符号链接逃逸由标准库保证。
// os.Root 已覆盖 MkdirAll/Chtimes（Go 1.26），本封装直接委托；Abs 派生绝对路径供 os.SameFile 等。
type Root struct {
	r    *os.Root
	base string // 绝对路径（供 Abs/Chtimes 等派生）
	// enc 是 at-rest 加密态（roadmap P2 残余）：非 nil 时 Open/OpenFile 返回
	// seals 是卷级封印规则（封装卷占用的源卷子路径；装配期经 SetSeals 注入）。
	// **原子指针**：运行期新增/删除封装卷会重设源卷封印（server 侧 Attach/Detach），
	// 与各写面/读面高频的 SealAt 判定并发——普通切片赋值会撕读（数据竞争）。
	// 载荷不可变：SetSeals 每次构造新切片后整体换指针，读者拿到即用。
	seals atomic.Pointer[[]SealRule]
	// sealSource 是**实时封印来源**（仅租户子根使用，见 tenant_resolve.go 的封印传播）：
	// 非 nil 时封印每次判定实时求值（翻译父卷根当前规则），使父根封印的运行期变更立即生效；
	// 该字段只在对象发布前写入（openTenant 内），此后只读 ⇒ 无竞争。
	sealSource func() []SealRule
	// 解密 reader / 加密 writer（透明）。OpenRoot 后经 SetEncryption 注入。
	enc *rootEnc
	// plainSize 缓存「密文尺寸/修改时间 → 明文长度」（评审 R14 NEW-5）：此前每次
	// `OpenDecrypted` 都重跑 `cipherstream.PlaintextSize`（逐块读 4B 头，O(#blocks) syscall），
	// 而分块下载/Range 每个请求都会开一次 ⇒ 大文件重复扫描。
	plainSizeMu sync.Mutex
	plainSize   map[string]plainSizeEntry
	// mutObs 是结构性变异观察者（设计 §4.1；nil = 未装 = 零回归）。
	// 载荷不可变、整体换指针 ⇒ 运行期读无撕裂。
	mutObs atomic.Pointer[mutationObserver]
}

// rootEnc 是加密态（key 32B + GCM 复用 + 分块大小——cipher 选型）。
type rootEnc struct {
	key   []byte
	chunk int
}

// OpenRoot 打开 storage root 目录并校验/写入 LAYOUT_VERSION。
// 版本文件不存在则写入当前 LayoutVersion；存在但内容不匹配则返回错误（迁移钩子）。
// path 必须已存在（由装配层创建），未创建时 os.OpenRoot 报错。
func OpenRoot(path string) (*Root, error) {
	r, err := os.OpenRoot(path)
	if err != nil {
		return nil, fmt.Errorf("storage: OpenRoot(%s): %w", path, err)
	}
	base, err := filepath.Abs(path)
	if err != nil {
		r.Close()
		return nil, fmt.Errorf("storage: Abs(%s): %w", path, err)
	}
	rt := &Root{r: r, base: base}
	if err := rt.ensureLayoutVersion(); err != nil {
		r.Close()
		return nil, err
	}
	return rt, nil
}

// ensureLayoutVersion 读取/写入布局版本标记：不存在则写入，不匹配则报错。
// 走 os.Root.ReadFile/WriteFile 保持 root 相对且符号链接不逃逸。
func (rt *Root) ensureLayoutVersion() error {
	data, err := rt.r.ReadFile(layoutVersionFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return rt.r.WriteFile(layoutVersionFile, []byte(LayoutVersion+"\n"), 0o644)
		}
		return fmt.Errorf("storage: 读取 LAYOUT_VERSION: %w", err)
	}
	if got := strings.TrimSpace(string(data)); got != LayoutVersion {
		return fmt.Errorf("storage: LAYOUT_VERSION 不匹配: 当前 %q 期望 %q", got, LayoutVersion)
	}
	return nil
}

// Open 相对 root 打开文件（原始 *os.File 签名，供 Seek/Stat/Sync 等具体方法）。
func (rt *Root) Open(rel string) (*os.File, error) {
	if err := rt.sealCheck(rel, false); err != nil {
		return nil, err
	}
	return rt.r.Open(rel)
}

// OpenFile 相对 root 打开/创建文件（原始 *os.File 签名）。
func (rt *Root) OpenFile(rel string, flag int, perm os.FileMode) (*os.File, error) {
	if err := rt.sealCheck(rel, isWriteOpenFlag(flag)); err != nil {
		return nil, err
	}
	return rt.r.OpenFile(rel, flag, perm)
}

// OpenDecrypted 打开并解密读取（at-rest 加密卷透明读；非加密态 = Open 等价）。
func (rt *Root) OpenDecrypted(rel string) (io.ReadCloser, error) {
	if err := rt.sealCheck(rel, false); err != nil {
		return nil, err
	}
	f, err := rt.r.Open(rel)
	if err != nil {
		return nil, err
	}
	if rt.enc == nil {
		return f, nil
	}
	dr, derr := cipherstream.NewReader(rt.enc.key, f, encRootCfg(rt.enc.chunk))
	if derr != nil {
		f.Close()
		return nil, derr
	}
	fi, ferr := f.Stat()
	if ferr != nil {
		f.Close()
		return nil, ferr
	}
	// 明文总长（P0）：fi.Size() 是**密文**长度，ServeContent 会用 SeekEnd 取它当
	// Content-Length → 响应头长度 > 实际下发明文长度 → 客户端 unexpected EOF。
	// 不解密，仅走每块长度头累计明文长度（加密格式：[magic][4B chunk] 重复
	// [4B l][nonce|ct|tag]，l = overhead + 明文长）。探测失败回落密文长度（保持旧行为）。
	size := fi.Size()
	if ps, ok := rt.cachedPlaintextSize(rel, fi.Size(), fi.ModTime().UnixNano()); ok {
		size = ps
	}
	return &encReadCloser{r: dr, c: f, size: size, open: func() (io.Reader, error) {
		nf, oerr := rt.r.Open(rel)
		if oerr != nil {
			return nil, oerr
		}
		ndr, nderr := cipherstream.NewReader(rt.enc.key, nf, encRootCfg(rt.enc.chunk))
		if nderr != nil {
			nf.Close()
			return nil, nderr
		}
		return &encReadCloser{r: ndr, c: nf, size: size}, nil
	}}, nil
}

// OpenFileEncrypted 打开并加密写（at-rest 加密卷透明写；非加密态 = OpenFile 等价）。
func (rt *Root) OpenFileEncrypted(rel string, flag int, perm os.FileMode) (io.WriteCloser, error) {
	if err := rt.sealCheck(rel, isWriteOpenFlag(flag)); err != nil {
		return nil, err
	}
	f, err := rt.r.OpenFile(rel, flag, perm)
	if err != nil {
		return nil, err
	}
	if rt.enc == nil {
		return f, nil
	}
	ew, werr := cipherstream.NewWriter(rt.enc.key, f, encRootCfg(rt.enc.chunk))
	if werr != nil {
		f.Close()
		return nil, werr
	}
	return &encWriteCloser{w: ew, c: f}, nil
}

// SetEncryption 注入 at-rest 加密态（key 必须 32B；nil 清除 = 明文）。
func (rt *Root) SetEncryption(key []byte) error {
	if key == nil {
		rt.enc = nil
		return nil
	}
	if len(key) != 32 {
		return fmt.Errorf("storage: 加密卷 key 必须 32B")
	}
	rt.enc = &rootEnc{key: key, chunk: 64 << 10}
	return nil
}

// IsEncrypted 报告卷是否处于 at-rest 加密态（供读写路径分叉：
// chunked_download 等需要感知解密流语义）。
func (rt *Root) IsEncrypted() bool {
	return rt.enc != nil
}

// SetCipher 设置加密卷分块大小（roadmap P2 加密归档插件化残余：
// volumes[].extra.cipher 选型——未来 RegisterCipher 扩展算法时块大小取自注册表；
// 当前仅 aes-256-gcm 64KiB 一种，非法块大小 fail-closed）。
// 必须在 SetEncryption 之后调用；未加密卷（enc==nil）时忽略（零回归）。
//
// 上界 = `cipherstream.MaxHeaderChunk`：读侧按头部声明的块大小做畸形头防护，
// 写入超过该值的块会让**自己写出的文件读不回**（fail-closed 在写入前拦截）。
func (rt *Root) SetCipher(chunk int) error {
	if rt.enc == nil {
		return nil
	}
	if chunk <= 0 || chunk > cipherstream.MaxHeaderChunk {
		return fmt.Errorf("storage: 加密卷块大小非法 %d", chunk)
	}
	rt.enc.chunk = chunk
	return nil
}

// Stat 返回相对路径的文件信息。
func (rt *Root) Stat(rel string) (os.FileInfo, error) {
	if err := rt.sealCheck(rel, false); err != nil {
		return nil, err
	}
	return rt.r.Stat(rel)
}

// LogicalSize 返回文件的**逻辑（用户可见）大小**：at-rest 加密卷为**明文**长度，其余卷
// 等同 Stat().Size()。
//
// 为什么需要它（第 5 轮对抗评审 P1）：`Stat().Size()` 在加密卷上是**密文**长度 C
// （C = P + 每块 28B 头），而 `/download` 下发的是明文 P 字节——任何把 Stat 大小当作
// 响应长度/总量的读面（`/api/files` 列表、`/api/files/stat` 的 `X-File-Size`、
// `/download/chunk` 的 `Content-Range`/截断判据）都会声明 > 实际写出字节，令客户端
// `io.ReadAll` 报 unexpected EOF、WebUI 分块下载按密文 totalChunks 恒判未完成。
//
// 代价：加密卷需顺序走每块长度头（不解密、不做 GCM），O(块数) 次短读。
func (rt *Root) LogicalSize(rel string) (int64, error) {
	if err := rt.sealCheck(rel, false); err != nil {
		return 0, err
	}
	fi, err := rt.r.Stat(rel)
	if err != nil {
		return 0, err
	}
	if rt.enc == nil || fi.IsDir() {
		return fi.Size(), nil
	}
	csize, mtime := fi.Size(), fi.ModTime().UnixNano()
	if psize, ok := rt.lookupPlaintextSize(rel, csize, mtime); ok {
		return psize, nil
	}
	f, oerr := rt.r.Open(rel)
	if oerr != nil {
		return 0, oerr
	}
	defer f.Close()
	psize, perr := cipherstream.PlaintextSize(f, encRootMagic)
	if perr != nil {
		return 0, perr
	}
	rt.storePlaintextSize(rel, csize, mtime, psize)
	return psize, nil
}

// Lstat 返回相对路径的文件信息（不跟随符号链接）。供 rmdir 等检查符号链接，
// os.Root 保证结果不逃逸 root。
func (rt *Root) Lstat(rel string) (os.FileInfo, error) {
	if err := rt.sealCheck(rel, false); err != nil {
		return nil, err
	}
	return rt.r.Lstat(rel)
}

// ReadDir 相对 root 读取目录条目（按名排序）。os.Root 对每路径分量强制 O_NOFOLLOW，
// 中间目录符号链接指向 root 外时返回错误（不逃逸）。
func (rt *Root) ReadDir(rel string) ([]os.DirEntry, error) {
	if err := rt.sealCheck(rel, false); err != nil {
		return nil, err
	}
	f, err := rt.r.Open(rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	entries = rt.sealFilterEntries(rel, entries)
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	return entries, nil
}

// MkdirAll 相对 root 递归创建目录；已存在时幂等。
func (rt *Root) MkdirAll(rel string, perm os.FileMode) error {
	if err := rt.sealCheck(rel, true); err != nil {
		return err
	}
	if err := rt.r.MkdirAll(rel, perm); err != nil {
		return err
	}
	rt.notifyMutation(MutationMkdir, rel, "")
	return nil
}

// Remove 相对 root 删除单个文件/空目录。
func (rt *Root) Remove(rel string) error {
	if err := rt.sealCheck(rel, true); err != nil {
		return err
	}
	// Stat 在操作前判定 IsDir（删除后无法再判定）；失败 ⇒ 保守 false（与既有行为一致）。
	isDir := rt.statIsDir(rel)
	if err := rt.r.Remove(rel); err != nil {
		return err
	}
	rt.notifyMutationKind(MutationRemove, rel, "", isDir)
	return nil
}

// statIsDir 只读判定 rel 是否为目录（失败/不存在 ⇒ false）。
func (rt *Root) statIsDir(rel string) bool {
	fi, err := rt.r.Stat(rel)
	return err == nil && fi.IsDir()
}

// RemoveAll 相对 root 递归删除。
func (rt *Root) RemoveAll(rel string) error {
	if err := rt.sealCheck(rel, true); err != nil {
		return err
	}
	if err := rt.r.RemoveAll(rel); err != nil {
		return err
	}
	rt.notifyMutation(MutationRemoveAll, rel, "")
	return nil
}

// Link 相对 root 创建硬链接（newname 指向 oldname 的同一 inode）。
// 委托 os.Root.Link：两路径均相对 root，符号链接目标不逃逸由标准库保证。
// 硬链接仅同卷内可用（跨物理卷/文件系统会返回 EXDEV）。
func (rt *Root) Link(oldRel, newRel string) error {
	// 封印保护双向：既禁止链接**进入**封印区，也禁止把封印区内容链接出去。
	if err := rt.sealCheck(newRel, true); err != nil {
		return err
	}
	if err := rt.sealCheck(oldRel, true); err != nil {
		return err
	}
	if err := rt.r.Link(oldRel, newRel); err != nil {
		return err
	}
	rt.notifyMutation(MutationLink, oldRel, newRel)
	return nil
}

// Rename 相对 root 重命名/移动。
func (rt *Root) Rename(oldRel, newRel string) error {
	// 封印保护双向：禁止移入/移出封印区（含跨写面 move/copy 的落位）。
	if err := rt.sealCheck(newRel, true); err != nil {
		return err
	}
	if err := rt.sealCheck(oldRel, true); err != nil {
		return err
	}
	// 源在 rename 后已不存在 ⇒ 必须在操作前判定 IsDir（目录 rename 需按子树投影）。
	isDir := rt.statIsDir(oldRel)
	if err := rt.r.Rename(oldRel, newRel); err != nil {
		return err
	}
	rt.notifyMutationKind(MutationRename, oldRel, newRel, isDir)
	return nil
}

// Chtimes 相对 root 修改访问/修改时间。委托 os.Root.Chtimes，随标准库保证 root 内约束。
func (rt *Root) Chtimes(rel string, atime, mtime time.Time) error {
	if err := rt.sealCheck(rel, true); err != nil {
		return err
	}
	if err := rt.r.Chtimes(rel, atime, mtime); err != nil {
		return err
	}
	rt.notifyMutation(MutationChtimes, rel, "")
	return nil
}

// Abs 派生 root 内 rel 对应的绝对路径并确认仍在 base 内（字符串级校验，供 os.SameFile 等）。
// rel 必须相对（拒绝绝对路径与 .. 段，反斜杠视为分隔符）；非法返回 ("", false)。
func (rt *Root) Abs(rel string) (string, bool) {
	if rel == "" {
		return rt.base, true
	}
	norm := strings.ReplaceAll(rel, `\`, "/")
	if strings.HasPrefix(norm, "/") || filepath.IsAbs(norm) {
		return "", false
	}
	if filepath.VolumeName(norm) != "" {
		return "", false
	}
	clean := filepath.Clean(norm)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false
	}
	abs := filepath.Join(rt.base, clean)
	if abs != rt.base && !strings.HasPrefix(abs, rt.base+string(filepath.Separator)) {
		return "", false
	}
	return abs, true
}

// AbsPath 返回 root 基目录的绝对路径（物理路径；供装配层传参给需要落盘路径的
// 组件，如限流协调计数文件目录）。base 在 OpenRoot 时固定为 path 的绝对形式。
func (rt *Root) AbsPath() string { return rt.base }

// Close 释放底层目录句柄（`os.Root` 持有一个打开的目录 fd，且**没有 finalizer**）。
//
// 为什么必须显式关闭（2026-11-27 CI 实测 flake）：不关就持有到进程退出。
// Windows 上这会让 `t.TempDir()` 的 `RemoveAll` 直接失败：
//
//	TempDir RemoveAll cleanup: unlinkat ...: The process cannot access the file
//	because it is being used by another process.
//
// 测试侧统一走 `openTestRoot(t, dir)`（自动 `t.Cleanup(Close)`），避免逐个漏写。
//
// 幂等（重复调用返回 nil）且 nil 接收者安全：测试/装配里常同时写 `t.Cleanup` 与显式 Close。
func (rt *Root) Close() error {
	if rt == nil || rt.r == nil {
		return nil
	}
	err := rt.r.Close()
	// **不置空 rt.r**：置空会把「关闭后再用」从 `os.ErrClosed`（干净错误）变成 nil 指针
	// panic（`os.doInRoot(0x0, …)`）——后台 goroutine（如 checksum 的 savemerger）在测试
	// 清理后仍可能写一次，实测会 panic 整个包。
	if err != nil && !errors.Is(err, os.ErrClosed) {
		return fmt.Errorf("storage: Root.Close: %w", err)
	}
	return nil
}

// encReadCloser 解密流 + 底层文件关闭。
// 实现 io.ReadSeeker 的最小集：Seek 仅支持 0 起（重开解密流）——加密流不可任意 seek
// （块随机存取需重读密文块），Range 语义降级为整读重开（ServeContent 兼容）。
// size 为**明文**总长（由 cipherstream.PlaintextSize 探测）——供 ServeContent 设正确的
// Content-Length（若误用密文长度会导致客户端 unexpected EOF）。
type encReadCloser struct {
	r    io.Reader
	c    io.Closer
	open func() (io.Reader, error) // 重开回调（Seek 0 时重建解密流）
	size int64                     // 文件总大小（明文长度）
	pos  int64                     // 已读位置（Seek End 语义返回）
}

// plainSizeEntry 是明文长度缓存条目（以密文尺寸 + mtime 作为失效键）。
type plainSizeEntry struct {
	csize int64
	mtime int64
	psize int64
}

// plainSizeCacheMax 是缓存条目上限（超出即整体清空：朴素但有界，避免无界增长）。
const plainSizeCacheMax = 4096

// lookupPlaintextSize 返回缓存明文长度；stat 变化（尺寸/mtime）即失效。
func (rt *Root) lookupPlaintextSize(rel string, csize, mtime int64) (int64, bool) {
	rt.plainSizeMu.Lock()
	defer rt.plainSizeMu.Unlock()
	e, ok := rt.plainSize[rel]
	if !ok || e.csize != csize || e.mtime != mtime {
		return 0, false
	}
	return e.psize, true
}

// storePlaintextSize 写入明文长度缓存（有界：满即整体重建）。
func (rt *Root) storePlaintextSize(rel string, csize, mtime, psize int64) {
	rt.plainSizeMu.Lock()
	defer rt.plainSizeMu.Unlock()
	if rt.plainSize == nil || len(rt.plainSize) >= plainSizeCacheMax {
		rt.plainSize = make(map[string]plainSizeEntry, plainSizeCacheMax)
	}
	rt.plainSize[rel] = plainSizeEntry{csize: csize, mtime: mtime, psize: psize}
}

// cachedPlaintextSize 返回明文长度（命中缓存则跳过逐块扫描）；供 OpenDecrypted 使用。
func (rt *Root) cachedPlaintextSize(rel string, csize, mtime int64) (int64, bool) {
	if psize, ok := rt.lookupPlaintextSize(rel, csize, mtime); ok {
		return psize, true
	}

	// 用**独立句柄**探测：cipherstream.PlaintextSize 会 seek 到文件尾，复用调用方的句柄会
	// 打乱其读位置（回归用例 TestEncryptedPhysicalSize_MatchesDiskTruth 抓到过）。
	pf, oerr := rt.r.Open(rel)
	if oerr != nil {
		return 0, false
	}
	psize, perr := cipherstream.PlaintextSize(pf, encRootMagic)
	_ = pf.Close()
	if perr != nil {
		return 0, false
	}
	rt.storePlaintextSize(rel, csize, mtime, psize)
	return psize, true
}

// Stat 返回明文视图的 FileInfo：Size = 明文长度（与 SeekEnd/LogicalSize 同源），
// 其余字段（Mode/ModTime/Name…）透传底层文件。供 archive/volume_export 等读面
// 在加密卷上仍能完成「打开后交叉验证」与 tar header 组装。
func (e *encReadCloser) Stat() (os.FileInfo, error) {
	return &plainFileInfo{base: e.cInfo(), size: e.size}, nil
}

// cInfo 取底层文件的 FileInfo（无则返回 nil——调用方应容忍）。
func (e *encReadCloser) cInfo() os.FileInfo {
	if c, ok := e.c.(interface{ Stat() (os.FileInfo, error) }); ok {
		if fi, err := c.Stat(); err == nil {
			return fi
		}
	}
	return nil
}

// plainFileInfo 包装底层 FileInfo：只覆盖 Size 为明文长度。
type plainFileInfo struct {
	base os.FileInfo
	size int64
}

func (p *plainFileInfo) Name() string       { return p.base.Name() }
func (p *plainFileInfo) Size() int64        { return p.size }
func (p *plainFileInfo) Mode() os.FileMode  { return p.base.Mode() }
func (p *plainFileInfo) ModTime() time.Time { return p.base.ModTime() }
func (p *plainFileInfo) IsDir() bool        { return p.base.IsDir() }
func (p *plainFileInfo) Sys() any           { return p.base.Sys() }

func (e *encReadCloser) Read(p []byte) (int, error) {
	n, err := e.r.Read(p)
	e.pos += int64(n)
	return n, err
}
func (e *encReadCloser) Close() error { return e.c.Close() }

func (e *encReadCloser) Seek(offset int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		if offset == 0 {
			return e.pos, nil
		}
		return 0, fmt.Errorf("storage: 解密流不支持 SeekCurrent(%d)", offset)
	case io.SeekStart:
		return e.seekFromStart(offset)
	case io.SeekEnd:
		if offset == 0 {
			return e.size, nil
		}
	}
	return 0, fmt.Errorf("storage: 解密流仅支持 Seek(0, Start) 与 Seek(0, End)（或正偏移 SeekStart）")
}

// seekFromStart 处理 SeekStart：已在目标位置不动作；刚打开时直接 SeekPlain（省一次重开）；
// 已读后跳转/SeekPlain 不支持时重开解密流定位。
func (e *encReadCloser) seekFromStart(offset int64) (int64, error) {
	if offset < 0 {
		return 0, fmt.Errorf("storage: 解密流非法偏移 %d", offset)
	}
	// http.ServeContent 会先 SeekEnd 取大小再 SeekStart(0)；每次 Range 都重开会让初开的
	// 解密流与头部白读两次。
	if offset == e.pos {
		return offset, nil
	}
	if e.pos == 0 {
		moved, err := e.seekPlainFromCurrent(offset)
		if err != nil {
			return 0, err
		}
		if moved {
			return offset, nil
		}
	}
	// 已读过数据 / SeekPlain 不支持：重开解密流再定位。
	return e.seekStart(offset)
}

// seekPlainFromCurrent 在“尚未读过”的流上做块头跳过；返回 moved=false 表示不支持，
// 交给 seekStart 重开回落。非 ErrSeekUnsupported 错误原样上抛（不掩盖截断/损坏）。
func (e *encReadCloser) seekPlainFromCurrent(offset int64) (bool, error) {
	er, ok := e.r.(cipherstream.PlainSeeker)
	if !ok {
		return false, nil
	}
	serr := er.SeekPlain(offset)
	if serr == nil {
		e.pos = offset
		return true, nil
	}
	if !errors.Is(serr, cipherstream.ErrSeekUnsupported) {
		return false, fmt.Errorf("storage: 解密流 seek 失败 %d: %w", offset, serr)
	}
	return false, nil
}

// seekStart 重开解密流并定位到明文 offset（评审 R14 C10）。
//
// 优先走**块头跳过**（`cipherstream.Reader.SeekPlain`）：只读每块 4 字节长度头并 Seek，不解密前面的
// 块。旧实现 `io.CopyN(io.Discard, r, offset)` 会把前面所有块解密 ⇒ 1 GiB 文件末尾 Range 请求
// 需解密 1 GiB、8 MiB 分块的 1 GiB 下载累计约 64 GiB 解密。底层不可 Seek 时回落复制丢弃。
func (e *encReadCloser) seekStart(offset int64) (int64, error) {
	if e.open == nil {
		return 0, fmt.Errorf("storage: 解密流不支持重开")
	}
	_ = e.c.Close()
	r, err := e.open()
	if err != nil {
		return 0, err
	}
	e.r = r
	e.pos = 0
	if offset == 0 {
		return 0, nil
	}
	if er, ok := r.(cipherstream.PlainSeeker); ok {
		if serr := er.SeekPlain(offset); serr == nil {
			e.pos = offset
			return offset, nil
		} else if !errors.Is(serr, cipherstream.ErrSeekUnsupported) {
			return 0, fmt.Errorf("storage: 解密流 seek 失败 %d: %w", offset, serr)
		}
	}
	n, derr := io.CopyN(io.Discard, r, offset)
	e.pos = n
	if derr != nil {
		return e.pos, fmt.Errorf("storage: 解密流 seek 越界 %d: %w", offset, derr)
	}
	return e.pos, nil
}

// encWriteCloser 加密流 + 底层文件关闭。
type encWriteCloser struct {
	w io.WriteCloser
	c io.Closer
}

func (e *encWriteCloser) Sync() error {
	if c, ok := e.c.(interface{ Sync() error }); ok {
		return c.Sync()
	}
	return nil
}

func (e *encWriteCloser) Write(p []byte) (int, error) { return e.w.Write(p) }
func (e *encWriteCloser) Close() error {
	werr := e.w.Close()
	cerr := e.c.Close()
	if werr != nil {
		return werr
	}
	return cerr
}
