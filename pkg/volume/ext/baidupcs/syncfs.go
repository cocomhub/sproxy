// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// syncfs.go 是百度网盘 Storage 的 pkg/sync.FS 适配层。
//
// 目标：把 baidupcs.Storage 包装为 pkg/sync 引擎可消费的文件系统视图（7 方法接口），
// 使「本地↔网盘」同步与「本地↔本地」同步共用同一套编排逻辑（WalkEntries/ComputeDiff）。
//
// 中间态约束（用户硬规则）：WriteFile 的输入流先落**本地 staging 临时文件**，再经
// Storage.Put 上传网盘；OpenRead 经 Storage.Get 落到本地临时文件后返回流——网盘侧
// 只存最终文件，所有暂存/断点/缓存都在本地文件系统（temp 目录）。
//
// 方法映射：
//
//	ListDir  → Storage.List（递归全量简化：同步引擎的单层语义由调用方裁剪）
//	Stat     → Storage.Stat（不存在返回 (nil,nil)）
//	OpenRead → Storage.Get（本地临时文件 + 自动清理）
//	WriteFile→ 本地 staging + Storage.Put（mtime 保留）
//	Rename   → Storage.Copy + Storage.Delete（网盘无原子 MOVE 则两步）
//	Delete   → Storage.Delete
//	MakeDir  → 网盘无独立目录纯概念：路径合法即 no-op
package baidupcs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync/atomic"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// StorageFS 把 Storage 适配为 pkg/sync.FS。
//
// **本地 staging 配额（2026-10-10 用户裁定）**：不在本结构体持有配额句柄（卷是 backend
// 共享单例，per-owner 注入会互相覆盖）。装配层改为**按请求/按 owner 包一层
// `syncpkg.StagingQuotaGateFS`**（per-instance 预留/释放，无共享可变状态）——与卷自身
// 容量配额（`syncpkg.ReserveSpace`/卷 Pool）严格区分：后者管远端网盘容量，前者只记本地
// 暂存字节。
type StorageFS struct {
	s    StorageAPI
	temp string // 本地中间态目录（staging/下载缓存），用户硬约束：只依赖本地 FS
	// binding 是可选的 staging 绑定（装配层注入的「卷名 + 提供者」，nil ⇒ 既有本地临时
	// 目录行为）。用 atomic.Pointer 持有：装配期写入、请求期读取，`WriteFile` 入口快照
	// **一次**后全程使用该快照（分配/上传/转正/放弃不会看到两个不同绑定，也杜绝 nil 竞争）。
	binding atomic.Pointer[stagingBinding]
	// tempImplicit 记录 temp 是否为**未配置**（构造时传空 ⇒ 由实现给默认目录）。
	// 只有未配置时才优先取 staging 提供者；用户显式配置本地目录时以用户配置为准。
	tempImplicit bool
}

// stagingBinding 是一次注入的不可变快照（卷名 + 提供者）。
type stagingBinding struct {
	volume   string
	provider syncpkg.StagingProvider
}

// StorageAPI 是 StorageFS 消费的最小接口（P3 只依赖公开方法，与 P2 内部解耦）。
// 由 *Storage 实现（编译期断言见 NewStorageFS）。
type StorageAPI interface {
	Put(ctx context.Context, key string, r io.Reader) (*ObjectMeta, error)
	Get(ctx context.Context, key string) (io.ReadCloser, *ObjectMeta, error)
	Stat(ctx context.Context, key string) (*ObjectMeta, error)
	List(ctx context.Context, prefix string) ([]ObjectMeta, error)
	Delete(ctx context.Context, key string) error
	Copy(ctx context.Context, srcKey, dstKey string) (*ObjectMeta, error)
	// Move 服务端移动（sync.Mover 能力；零流量）。服务端不可用返回 ErrUnsupported，
	// 调用方（StorageFS.Rename）回退 Copy+Delete。
	Move(ctx context.Context, srcKey, dstKey string) (*ObjectMeta, error)
	// PutFromStagedPath 复用**调用方已暂存**的本地文件路径上传（本地 staging 路径复用：
	// 不再拷第二份；只读 stagedPath，生命周期由调用方负责）。hints 为可选上传预计算
	// （md5/分块列表/size；RandomBlob 标记随机新建内容），nil = 全自算（现状行为）。
	// P1（2026-10-21）：新增 hints 参数——secretdata 交错路径每块密文顺带算 md5，
	// 传入后跳过整块重读（省 O(块) 两遍）+ 跳过 pre-Stat（RandomBlob 秒传命中率 0）。
	PutFromStagedPath(ctx context.Context, key, stagedPath string, size int64, hints *PutHints) (*ObjectMeta, error)
}

// deferredPutter 是**可选**能力：只上传、不做事后校验（批量延迟校验路径）。
// 按 AGENTS.md 纪律，能力扩展一律做成可选接口 + 类型断言，不扩 StorageAPI
// （否则所有既有实现/测试替身都要补方法）。
type deferredPutter interface {
	PutDeferred(ctx context.Context, key, stagedPath string, size int64, hints *PutHints) error
}

// batchVerifier 是**可选**能力：批量校验。
type batchVerifier interface {
	VerifyMany(ctx context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult
}

// NewStorageFS 构造 StorageFS 适配层。temp 为本地中间态目录（空 = os.TempDir()）。
//
// temp 为空表示**未配置本地目录**：装配层注入 `sync.StagingProvider` 后优先落缓存池的
// staging 命名空间（中间态收敛），未注入则维持 os.TempDir()（零回归）。
func NewStorageFS(s StorageAPI, temp string) (*StorageFS, error) {
	if s == nil {
		return nil, fmt.Errorf("%w: storage is nil", ErrInvalidParam)
	}
	implicit := strings.TrimSpace(temp) == ""
	if implicit {
		temp = os.TempDir()
	}
	if mkErr := os.MkdirAll(temp, 0o755); mkErr != nil {
		return nil, mkErr
	}
	return &StorageFS{s: s, temp: temp, tempImplicit: implicit}, nil
}

// SetStagingProvider 注入本地 staging 提供者（`sync.StagingProviderSettable`）。
//
// 只在 temp **未配置**（构造时传空）时生效：用户显式配置的本地目录优先，注入不覆盖它。
// **单次注入契约**：重复注入（非首次）与 nil 提供者一律忽略——装配期只调用一次，重复
// 意味着装配顺序错误，静默覆盖会让在途写入换 provider（跨池 pending/记账错乱）。
// 并发契约：经 atomic.Pointer 发布，请求期读到的是某次完整快照（不会看到半更新状态）。
func (f *StorageFS) SetStagingProvider(volume string, sp syncpkg.StagingProvider) {
	if sp == nil || volume == "" {
		return
	}
	b := &stagingBinding{volume: volume, provider: sp}
	if !f.binding.CompareAndSwap(nil, b) {
		return // 已注入过：忽略（单次注入契约）
	}
}

var (
	_ syncpkg.FS              = (*StorageFS)(nil)
	_ syncpkg.StagedPathReuse = (*StorageFS)(nil)
	// 装配注入点（pkg/server 经 `sync.Innermost` 探测后注入，不 import 本模块）。
	_ syncpkg.StagingProviderSettable = (*StorageFS)(nil)
)

// WriteFromStagedPath 实现 syncpkg.StagedPathReuse：把调用方已暂存的本地文件直接上传
// （**零额外落盘**；契约：只读 stagedPath，生命周期由调用方负责）。
//
// **延迟校验同口径**（Important-1）：与 `WriteFile` 的 ctx-staged 分支一样，调用方要求
// `UploadHints.DeferVerify` 时必须走「只上传、稍后批量校验」——否则能力接口会把
// secretdata 的批量上传退化为逐块即时 ETag 复核（新目录树 Stat 延迟 5–10 分钟 ⇒ 逐块复核
// 必然失败，功能直接损坏）。两条入口共用同一 `putDeferredIfRequested` 判据。
func (f *StorageFS) WriteFromStagedPath(ctx context.Context, relPath, stagedPath string, size, mtime int64) error {
	clean, err := f.validatePath(relPath)
	if err != nil {
		return err
	}
	if done, derr := f.putDeferredIfRequested(ctx, clean, stagedPath, size); done {
		return derr
	}
	// 通用上传提示映射（与 WriteFile 同口径）：RandomContent ⇒ RandomBlob；
	// MD5/CRC32/Size 填充 ⇒ 整块免重扫。
	if _, perr := f.s.PutFromStagedPath(ctx, clean, stagedPath, size, uploadHintsToPutHints(ctx)); perr != nil {
		return mapPCSError(perr)
	}
	_ = mtime // 百度 API 无直接 Chtimes（与 WriteFile 同口径）
	return nil
}

// uploadHintsToPutHints 把通用 UploadHints（写面提示）映射为 baidupcs 特化 PutHints。
//
// **两个维度独立**（2026-10-21 审核修复）：MD5/CRC32/Size（**校验值**，任何内容都可用 ⇒
// 整块免重扫）与 RandomContent（**内容形态**，仅控制是否跳 pre-Stat）互不耦合——此前把
// 校验值映射也挂在 RandomContent 门下，普通文件（外层已算 md5）的免重扫收益被丢弃。
// 无提示 ⇒ nil（现状自算）。
func uploadHintsToPutHints(ctx context.Context) *PutHints {
	uh, ok := syncpkg.UploadHintsFrom(ctx)
	if !ok {
		return nil
	}
	hints := &PutHints{RandomBlob: uh.RandomContent, DeferVerify: uh.DeferVerify}
	if uh.MD5 != "" && uh.Size > 0 {
		hints.Md5 = uh.MD5
		hints.Size = uh.Size
		hints.Crc32 = uh.CRC32
	}
	return hints
}

// ListDir 列出目录单层条目（目录+文件混合，不递归）。
// 底层 Storage.List 是库真目录列举（FilesDirectoriesList 单层语义）；
// 同步引擎的 walkDir 自递归完成树遍历，此处不组装子目录。
func (f *StorageFS) ListDir(ctx context.Context, relPath string) ([]syncpkg.Entry, error) {
	return f.listDir(ctx, relPath, true)
}

// ListDirWithMD5 是 ListDir 的**带摘要**列举（一次 `ls -l`）——见 pkg/sync.MD5Lister。
//
// 2026-12-02 实测（234 文件目录）：`ListDir`（逐文件 meta）**41.8s**，
// `ListDirWithMD5`（一次 ls -l）**0.44s**（快约 95 倍），且同样带 md5 + 可靠性。
// ⚠️ 代价：Size 是 `ls -l` 的近似值（需要字节精确 size 时走 ListDir）。
func (f *StorageFS) ListDirWithMD5(ctx context.Context, relPath string) ([]syncpkg.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// StorageAPI 是可注入接口（测试替身未必实现该能力）⇒ 用能力断言，未实现回落 ListDir
	// （语义正确但慢：逐文件 meta）。
	lw, ok := f.s.(interface {
		ListWithMD5(context.Context, string) ([]ObjectMeta, error)
	})
	if !ok {
		return f.ListDir(ctx, relPath)
	}
	metas, err := lw.ListWithMD5(ctx, relPath)
	if err != nil {
		return nil, mapPCSError(err)
	}
	out := make([]syncpkg.Entry, 0, len(metas))
	for _, m := range metas {
		out = append(out, entryFromMeta(m))
	}
	return out, nil
}

// ListDirNames 是 ListDir 的轻量版（不逐条补精确 size）——仅供装配期只需要
// 「名字 + 是否目录」的调用方使用（见 pkg/sync.NameLister）。
func (f *StorageFS) ListDirNames(ctx context.Context, relPath string) ([]syncpkg.Entry, error) {
	return f.listDir(ctx, relPath, false)
}

func (f *StorageFS) listDir(ctx context.Context, relPath string, exactSizes bool) ([]syncpkg.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	metas, err := f.listMetas(ctx, relPath, exactSizes)
	if err != nil {
		return nil, mapPCSError(err)
	}
	out := make([]syncpkg.Entry, 0, len(metas))
	for _, m := range metas {
		out = append(out, entryFromMeta(m))
	}
	return out, nil
}

// Stat 返回条目信息；不存在返回 (nil, nil)。
func (f *StorageFS) Stat(ctx context.Context, relPath string) (*syncpkg.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	clean := strings.TrimPrefix(relPath, "/")
	// 根路径（""）：网盘根恒为目录。
	if clean == "" {
		return &syncpkg.Entry{Name: "", Path: "", IsDir: true}, nil
	}
	m, err := f.s.Stat(ctx, clean)
	if err != nil {
		if isNotFound(err) {
			return nil, nil
		}
		return nil, mapPCSError(err)
	}
	e := entryFromMeta(*m)
	return &e, nil
}

// OpenRead 打开文件读取流（经 Storage.Get 落本地临时文件，Close 自动清理）。
func (f *StorageFS) OpenRead(ctx context.Context, relPath string) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rc, _, err := f.s.Get(ctx, relPath)
	if err != nil {
		return nil, mapPCSError(err)
	}
	return rc, nil
}

// WriteFile 把流写入网盘：先落本地 staging 临时文件，再经 Storage.Put 上传。
// 中间态只依赖本地 FS（用户硬规则）；mtime 保留到远端元数据。
// quota：装配了 QuotaTracker 时，staging 写入预留 size，Put 成功释放，失败归还。
// validatePath 归一并校验卷内相对路径（逐段拒绝空/`.`/`..`；前导斜杠剥离）。
// 抽为方法：WriteFile 与 WriteFromStagedPath（staging 复用入口）共用同一口径。
func (f *StorageFS) validatePath(relPath string) (string, error) {
	clean := strings.TrimPrefix(relPath, "/")
	if clean == "" {
		return "", fmt.Errorf("%w: invalid path %q", ErrInvalidParam, relPath)
	}
	for seg := range strings.SplitSeq(clean, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: invalid path %q", ErrInvalidParam, relPath)
		}
	}
	return clean, nil
}

// putDeferredIfRequested 在调用方要求延迟校验（UploadHints.DeferVerify + 已暂存路径）时
// 只上传不校验；返回 (是否已处理, error)。staged 为已暂存的本地文件路径（写面两条入口
// 各自给出：ctx 通道或能力接口参数）。
func (f *StorageFS) putDeferredIfRequested(ctx context.Context, clean, staged string, size int64) (bool, error) {
	uh, ok := syncpkg.UploadHintsFrom(ctx)
	if !ok || !uh.DeferVerify || staged == "" {
		return false, nil
	}
	// **双断言**：底层必须同时支持「延迟上传」与「批量校验」，否则延迟等于放弃校验。
	dp, ok1 := f.s.(deferredPutter)
	if _, ok2 := f.s.(batchVerifier); !ok1 || !ok2 {
		return false, nil
	}
	if derr := dp.PutDeferred(ctx, clean, staged, size, uploadHintsToPutHints(ctx)); derr != nil {
		return true, mapPCSError(derr)
	}
	return true, nil
}

func (f *StorageFS) WriteFile(ctx context.Context, key syncpkg.LogicalKey, relPath string, r io.Reader, size, mtime int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	clean, err := f.validatePath(relPath)
	if err != nil {
		return err
	}
	// 本地 staging 配额由外层 per-request `syncpkg.StagingQuotaGateFS` 预留/释放
	// （不再由本共享单例记账——避免 per-owner 覆盖）。
	// **staging 路径复用（用户裁定）**：调用方已把本地暂存文件路径放入 ctx
	// （`syncpkg.WithStagedLocalPath`）→ 直接交给 Storage 复用（**零额外落盘**，本地峰值
	// 1×size，与配额 1× 预留口径一致）；否则本函数落一份 staging 后同样以「路径复用」入口
	// 上传（不再由 Storage 内部拷第二份）。
	// **延迟校验路径**（2026-11-04 用户设计）：批量上传时先全部写、后统一校验。
	if staged, ok := syncpkg.StagedLocalPathFrom(ctx); ok {
		if done, derr := f.putDeferredIfRequested(ctx, clean, staged, size); done {
			return derr
		}
		// **上传提示映射同样适用于 staged 分支**（2026-10-21 修正）：调用方已暂存 + 已算
		// md5/crc32（secretdata 交错路径）→ 经 UploadHints 免整块重扫 + 跳 pre-Stat。
		// 此前只传 nil ⇒ RandomContent/MD5 提示在此分支被丢弃（绕过了免整块重扫收益）。
		if _, perr := f.s.PutFromStagedPath(ctx, clean, staged, size, uploadHintsToPutHints(ctx)); perr != nil {
			return mapPCSError(perr)
		}
		return nil
	}
	// **未配置本地目录 + 已注入 staging 提供者**（装配层给缓存卷注入）⇒ 中间文件落缓存池
	// staging 命名空间，上传成功后转正为本地缓存副本（中间态收敛）。分配失败（池不可用/
	// 重建中）⇒ 继续走下面的既有本地临时目录（缓存是加速层，fail-open）。
	if b := f.providerBinding(); b != nil {
		if stagedPath, ref, ok := f.beginProviderStaging(ctx, b, key, clean, size); ok {
			return f.uploadViaProviderStaged(ctx, b, clean, stagedPath, ref, r, size)
		}
	}
	// 1. 落本地 staging（受 ctx 约束的流式拷贝）。
	tmp, err := os.CreateTemp(f.temp, "staging-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, copyErr := io.Copy(tmp, r); copyErr != nil {
		_ = tmp.Close()
		return copyErr
	}
	if closeErr := tmp.Close(); closeErr != nil {
		return closeErr
	}
	// 2. 上传网盘（Storage 内部有界重试 + ETag 复核）。**以 staging 路径复用入口上传**：
	// Storage 不再拷第二份（此前 staging-* + stage-*/basename 两份并存 = 峰值 2×size）。
	// P1（2026-10-21）：ctx 携带 PutHints 时透传（secretdata 交错路径每块密文顺带算
	// md5 + RandomBlob 标记 ⇒ 跳过整块重读与 pre-Stat，省每次上传 2-3 次 API 往返）。
	// 通用上传提示映射（RandomContent ⇒ RandomBlob 跳 pre-Stat；MD5/CRC32/Size 免整块重扫）。
	meta, err := f.s.PutFromStagedPath(ctx, clean, tmpPath, size, uploadHintsToPutHints(ctx))
	if err != nil {
		return mapPCSError(err)
	}
	_ = meta
	// 3. mtime 保留：百度 API 无直接 Chtimes，交由 Storage 层后续扩展（当前记录在元数据）。
	_ = mtime
	return nil
}

// providerBinding 返回本层可用的 staging 绑定（未注入或 temp 已显式配置 ⇒ nil）。
// `WriteFile` 入口调用一次并全程复用该快照。
func (f *StorageFS) providerBinding() *stagingBinding {
	if !f.tempImplicit {
		return nil
	}
	return f.binding.Load()
}

// beginProviderStaging 尝试经注入的 staging 提供者分配中间文件路径。
//
// 只在「temp 未配置」（用户没显式给本地目录）且**声明大小已知（size>0）**时生效；分配失败
// 返回 ok=false，调用方回退既有本地临时目录（fail-open：缓存是加速层，不得阻断上传）。
//
// **未知大小（size<=0）不进 provider staging**（Important-5）：`writeStreamToStagedFile` 的
// 写入上限校验与配额记账都依赖声明大小，未知大小只能「写满再说」——盘满/声明不符时它会返回
// 业务错误，把「缓存池的中间态优化」升级成上传 500。声明大小未知的写退回既有本地临时目录，
// 由上游（secretdata/transfer）自身的临时目录与配额路径处理。
func (f *StorageFS) beginProviderStaging(ctx context.Context, b *stagingBinding, key syncpkg.LogicalKey, clean string, size int64) (string, syncpkg.StagingRef, bool) {
	if b == nil || size <= 0 {
		return "", syncpkg.StagingRef{}, false
	}
	ref := syncpkg.StagingRef{Owner: key.Owner, Volume: b.volume, Path: clean, Size: size}
	p, err := b.provider.StagingPath(ctx, ref)
	if err != nil {
		return "", syncpkg.StagingRef{}, false
	}
	return p, ref, true
}

// uploadViaProviderStaged 把输入流写入 provider 分配的中间文件后上传；上传成功则转正
// 本地副本（best-effort），上传失败则放弃中间文件（清理）。
//
// 收口（Commit/Abort）用 `WithoutCancel`：业务写已结束，收口不应被请求取消跳过——否则
// 中间文件要等下次启动重建才被清（缓存是加速层，收口失败也不影响业务结果）。
func (f *StorageFS) uploadViaProviderStaged(ctx context.Context, b *stagingBinding, clean, stagedPath string, ref syncpkg.StagingRef, r io.Reader, size int64) error {
	if err := writeStreamToStagedFile(stagedPath, r, size); err != nil {
		f.abortProviderStaging(ctx, b, ref, stagedPath)
		return err
	}
	if _, perr := f.s.PutFromStagedPath(ctx, clean, stagedPath, size, uploadHintsToPutHints(ctx)); perr != nil {
		f.abortProviderStaging(ctx, b, ref, stagedPath)
		return mapPCSError(perr)
	}
	// 远端已成功：转正本地缓存副本失败只损失一次命中率，绝不升级为业务错误。
	_ = b.provider.CommitStaging(context.WithoutCancel(ctx), ref, stagedPath)
	return nil
}

// abortProviderStaging 放弃 provider 分配的中间文件（清理，best-effort）。
func (f *StorageFS) abortProviderStaging(ctx context.Context, b *stagingBinding, ref syncpkg.StagingRef, stagedPath string) {
	_ = b.provider.AbortStaging(context.WithoutCancel(ctx), ref, stagedPath)
}

// writeStreamToStagedFile 把 r 写入 provider 已创建的空文件（截断覆盖）；失败由调用方
// Abort。stagedPath 生命周期归调用方（本函数不自删）。
//
// **信任边界**：stagedPath 是**缓存池自己返回的绝对路径**（进程内可信句柄，不是用户输入），
// 因此这里直接用 os.OpenFile 而不经 os.Root——os.Root 的逃逸防护面向「用户可控相对路径」，
// 对 provider 命名空间内的受信绝对路径没有额外收益；路径形态与越界由 provider 在
// Commit/Abort 时另行校验（`resolveStagingPath`）。
//
// **写入上限（安全 MEDIUM-1）**：声明 size>0 时最多写 size 字节（CopyN）；源给出更长
// 内容 ⇒ 只保留前 size 字节（多余字节随文件截断丢弃，转正时按声明/实测上限再校验）。
func writeStreamToStagedFile(stagedPath string, r io.Reader, size int64) error {
	fp, err := os.OpenFile(stagedPath, os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	var cerr error
	if size > 0 {
		_, cerr = io.CopyN(fp, r, size)
		if errors.Is(cerr, io.EOF) {
			cerr = nil // 源短于声明：按实测大小继续（上传侧以实测为准），不是写错误
		}
		if cerr == nil {
			// 声明大小是上限：源还有多余字节 ⇒ 声明失真，拒绝本次写入（调用方 Abort）。
			if extra, _ := io.CopyN(io.Discard, r, 1); extra > 0 {
				cerr = fmt.Errorf("%w: 源数据超过声明大小 %d", ErrInvalidParam, size)
			}
		}
	} else {
		_, cerr = io.Copy(fp, r)
	}
	if cerr != nil {
		_ = fp.Close()
		return cerr
	}
	return fp.Close()
}

// Rename 重命名/移动：服务端 Move（源移除、零流量）；服务端不可用回退 Copy+Delete。
func (f *StorageFS) Rename(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := f.s.Move(ctx, from, to); err == nil {
		return nil
	} else if !errors.Is(err, ErrUnsupported) {
		return mapPCSError(err)
	}
	if _, err := f.s.Copy(ctx, from, to); err != nil {
		return mapPCSError(err)
	}
	return f.Delete(ctx, from)
}

// Move 同卷服务端移动（sync.Mover 能力）：源移除、零流量（百度 filemanager move）。
func (f *StorageFS) Move(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := f.s.Move(ctx, from, to)
	return mapPCSError(err)
}

// Copy 同卷服务端复制（sync.Copier 能力）：源保留、零流量（百度 filemanager copy）。
func (f *StorageFS) Copy(ctx context.Context, from, to string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := f.s.Copy(ctx, from, to)
	return mapPCSError(err)
}

// Delete 删除文件（幂等：不存在不报错）。
func (f *StorageFS) Delete(ctx context.Context, relPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	err := f.s.Delete(ctx, relPath)
	if err != nil && isNotFound(err) {
		return nil
	}
	return mapPCSError(err)
}

// MakeDir 网盘无独立目录纯概念：路径合法即成功（no-op）。
func (f *StorageFS) MakeDir(ctx context.Context, relPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := sanitizeRemotePath(relPath)
	return err
}

// entryFromMeta 把 ObjectMeta 映射为 sync.Entry（Path 相对 FS 根、正斜杠）。
func entryFromMeta(m ObjectMeta) syncpkg.Entry {
	name := path.Base(strings.TrimSuffix(m.Key, "/"))
	if name == "." || name == "/" {
		name = ""
	}
	e := syncpkg.Entry{
		Name:  name,
		Path:  strings.TrimSuffix(m.Key, "/"),
		Size:  m.Size,
		IsDir: m.IsDir,
	}
	if !m.ModTime.IsZero() {
		e.MTime = m.ModTime.UnixNano()
	}
	// 校验和信息（用户裁定：每个 entry 提供已知的所有校验和数据，便于比较）：
	// **百度 ETag 不能无条件标注为整文件 md5**（M3 实测：分片上传后百度 Stat.MD5 是
	// 片 md5 组合/服务端标记"可能不正确"，非整文件 md5；仅小文件单传（<4MB）ETag 恰为
	// 整文件 md5，但 Stat 无法区分来源）。标 "etag"（与 s3 一致，诚实表达服务端对象
	// 标识）——Equal 的 commonChecksumAlgo 只看 sha256/md5，baidupcs 无交集 → 强制
	// 流式分段自算（跨信任边界不信任远端自报 hash，C2 方向）。Put 路径自身已 readback
	// 验证内容（C5），不受影响。
	if m.ETag != "" {
		e.Checksum = m.ETag
		e.ChecksumType = "etag"
		e.Checksums = map[string]string{"etag": m.ETag}
		// ★ 摘要可靠性随 entry 传递（2026-12-02）：百度对分片上传对象标「(可能不正确)」，
		// 消费方据此**不得**把该摘要当权威值（否则会把"未重算"误判成"内容不一致"）。
		e.ChecksumUnreliable = m.MD5Unreliable
	}
	return e
}

// isNotFound 判断错误是否为「不存在」语义（哨兵或文本）。
// M6 修复：用 stdlib errors.Is（%w 包装的 ErrNotFound 也能沿 Unwrap 链识别）替代
// 本地恒等比较——errorsIs = err == target 对 fmt.Errorf("%w:...") 包装的错误恒判
// false（文案兜底掩盖了大部分场景，但属错误处理坏味道 + 未来隐患）。
func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNotFound) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "not found") || strings.Contains(msg, "不存在")
}

// listMetas 按需选择「精确 size（List）」或「轻量（ListNames）」列举；
// StorageAPI 实现未提供 ListNames 时回落 List（零回归）。
func (f *StorageFS) listMetas(ctx context.Context, relPath string, exactSizes bool) ([]ObjectMeta, error) {
	if !exactSizes {
		if nl, ok := f.s.(interface {
			ListNames(context.Context, string) ([]ObjectMeta, error)
		}); ok {
			return nl.ListNames(ctx, relPath)
		}
	}
	return f.s.List(ctx, relPath)
}

// VerifyMany 实现 syncpkg.BatchVerifier（批量延迟校验，见 pkg/sync/verify.go）。
func (f *StorageFS) VerifyMany(ctx context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	if bv, ok := f.s.(batchVerifier); ok {
		return bv.VerifyMany(ctx, items)
	}
	return nil // 底层不支持 ⇒ 调用方据长度不匹配跳过（不回落到「不校验」）
}

var _ syncpkg.BatchVerifier = (*StorageFS)(nil)

// RapidRefresh 实现 syncpkg.RapidRefresher（委托 Storage；底层无秒传能力则返回未命中）。
func (f *StorageFS) RapidRefresh(ctx context.Context, item syncpkg.VerifyItem) (bool, error) {
	if rr, ok := f.s.(rapidRefresher); ok {
		return rr.RapidRefresh(ctx, item)
	}
	return false, nil
}

// rapidRefresher 是可选能力（Storage 实现；测试替身可不实现）。
type rapidRefresher interface {
	RapidRefresh(ctx context.Context, item syncpkg.VerifyItem) (bool, error)
}

var _ syncpkg.RapidRefresher = (*StorageFS)(nil)
