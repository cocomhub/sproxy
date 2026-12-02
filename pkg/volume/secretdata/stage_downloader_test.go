// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package secretdata

// stage_downloader_test.go —— 窗口级缓存下载器的正确性锁定（2026-10-25 v2；
// 2026-11-27 v3：落盘收敛到 `pkg/volume/cache` 的 Part 条目）。
//
// 背景（真机实测）：百度网盘账号级限速 ~7.8MB/s；读路径按 blocklet 聚合窗口独立下载
// 可跳读、且窗口粒度让首窗命中无需等整块。落盘/淘汰/恢复由缓存池唯一实现承担。
//
// 断言（各用例）：
//   - 首轮读**触发**目标窗口下载并回源；窗口就绪后二轮**零远端**；
//   - 缓存条目内容 = 底层原始密文（**不落明文**）；
//   - 窗口条目被篡改 ⇒ 校验失败 ⇒ 失效并回源（fail-closed）；
//   - 未装配（无池/无卷名）⇒ 零回归；
//   - 覆盖写后该 blob 的窗口条目全部失效（对象精确失效 + 在途回填代际）。

import (
	"bytes"
	"context"
	"io"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/cryptox/shardseal"
	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
	"github.com/cocomhub/sproxy/pkg/testutil"
	"github.com/cocomhub/sproxy/pkg/volume/cache"
)

// waitWindows 轮询等待条件成立（staging 后台下载完成）。
// 用 testutil.WaitFor（条件轮询 2ms）替代手写 Sleep 循环：满足即返回（快），
// 且受 R14 睡眠棘轮约束（手写 Sleep 顶高全仓计数会被 archcheck 拦）。
func waitWindows(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	testutil.WaitFor(t, testutil.ScaleTimeout(10*time.Second), cond, msg)
}

// newTestCachePool 构造一个**真实缓存池**（单盘 = 临时目录），并注册清理关闭。
func newTestCachePool(t *testing.T) *cache.Pool {
	t.Helper()
	dir := t.TempDir()
	store, err := cache.OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	pool, err := cache.Open(cache.Config{
		Storages: []cache.Storage{{Index: 0, Root: filepath.Join(dir, "disk")}},
		Store:    store,
		Volumes:  []string{"sd-test"},
	})
	if err != nil {
		t.Fatalf("cache.Open: %v", err)
	}
	if rerr := pool.Rebuild(); rerr != nil {
		t.Fatalf("Rebuild: %v", rerr)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

// newStageEnv 构造带真实窗口缓存的夹具（关闭明文块 L1，只测窗口缓存）。
func newStageEnv(t *testing.T) (*SecretdataFS, *cacheProbeFS, []byte, *cache.Pool) {
	t.Helper()
	fs, inner, content := newCacheEnv(t, -1)
	pool := newTestCachePool(t)
	fs.opts.VolumeName = "sd-test"
	fs.opts.CachePool = pool
	fs.stageDL = newStageDL(pool, "sd-test", fs)
	if fs.stageDL == nil {
		t.Fatal("stageDL 装配失败")
	}
	return fs, inner, content, pool
}

// blobOf 返回测试文件第一个块的 blob 相对路径。
func blobOf(t *testing.T, fs *SecretdataFS) string {
	t.Helper()
	fs.mu.RLock()
	e := fs.index["big.bin"]
	fs.mu.RUnlock()
	if e == nil || e.meta == nil || len(e.meta.Chunks) == 0 {
		t.Fatalf("条目缺失")
	}
	return path.Join(fs.dataSeg(e), e.meta.Chunks[0].FileName)
}

// windowEntries 统计池中该 blob 的窗口条目数。
func windowEntries(t *testing.T, pool *cache.Pool, fs *SecretdataFS) int {
	t.Helper()
	blob := blobOf(t, fs)
	n := 0
	for _, ent := range pool.Entries() {
		if ent.Volume == "sd-test" && ent.Path == blob && ent.Part != nil {
			n++
		}
	}
	return n
}

// poolWindowEntries 统计池中**任意**窗口条目数（不限定 blob：用于「其它窗口已落池」的状态）。
func poolWindowEntries(pool *cache.Pool) int {
	n := 0
	for _, ent := range pool.Entries() {
		if ent.Volume == "sd-test" && ent.Part != nil {
			n++
		}
	}
	return n
}

// readWindow 读 [off, off+size) 并断言内容正确。
func readWindow(t *testing.T, fs *SecretdataFS, content []byte, off, size int64) {
	t.Helper()
	rc, err := fs.OpenRangeRead(context.Background(), "big.bin", off, size)
	if err != nil {
		t.Fatalf("OpenRangeRead(%d): %v", off, err)
	}
	b, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil {
		t.Fatalf("ReadAll(%d): %v", off, rerr)
	}
	if !bytes.Equal(b, content[off:off+size]) {
		t.Fatalf("窗口 %d 内容错误", off)
	}
}

// TestWindowCacheReadinessIsNotEntryCount 是 master 上
// `TestWindowCacheReadinessIsNotFileNameCount` 的**等价确定性回归锁**（2026-11-28 rebase
// 重写时被删，按现有「缓存池 Part 条目」实现补回）：
//
// 旧判据「缓存目录里有任意文件 / 池里有任意窗口条目」与「读路径所需的目标窗口可读」
// **没有蕴含关系**：并发下载下先落盘的是别的窗口、或本窗口尚未完成，都能让计数判据为真
// 而 `windowReadyProbe` 仍为假 ⇒ 二轮读回源一次 ⇒ 「二轮零远端」偶发失败。
//
// 本用例构造出「池里已有窗口条目、但首窗口仍未就绪」这一确定状态：8MiB 夹具（≥2 窗口），
// 先读**后一窗口**使其落池，断言计数 >0 而首窗口就绪判据为 false。若有人把就绪判据改成
// 「池里有条目即可」（回归旧 bug），本用例变红。
func TestWindowCacheReadinessIsNotEntryCount(t *testing.T) {
	t.Parallel()
	fs, _, _, pool := newStageEnv(t)

	// 夹具：8MiB（块 2MiB ⇒ ≥2 个窗口）；覆盖写入以固定本用例的内容/分块形状。
	big := data(8 << 20)
	if err := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "big.bin",
		bytes.NewReader(big), int64(len(big)), 0); err != nil {
		t.Fatalf("写入 8MiB 夹具: %v", err)
	}
	fs.mu.RLock()
	e := fs.index["big.bin"]
	fs.mu.RUnlock()
	if e == nil || e.meta == nil {
		t.Fatal("条目缺失")
	}
	windows := 0
	for _, ci := range e.meta.Chunks {
		windows += len(fs.stageDL.planFor(e, ci))
	}
	if windows < 2 {
		t.Fatalf("夹具必须至少 2 个窗口（实际 %d）：本用例以「先读后一窗口」构造部分就绪", windows)
	}

	// 前置：首窗口此刻既未下载也不应就绪。
	if windowReadyProbe(fs, "big.bin", 0, 4096)() {
		t.Fatal("前置失败：未读之前首窗口不应就绪")
	}

	// 读**后一窗口**（文件后半，与首窗口不同）⇒ 只有它落池。
	readWindow(t, fs, big, 4<<20, 4096)
	waitWindows(t, func() bool { return poolWindowEntries(pool) > 0 }, "后一窗口条目落池")

	if windowReadyProbe(fs, "big.bin", 0, 4096)() {
		t.Fatal("池中存在其它窗口条目时，首窗口就绪判据不得为真（判据退化为条目计数，旧 bug 回归）")
	}
}

// TestStageDL_WindowCachedThenAllLocal：窗口下载后二轮零远端。
func TestStageDL_WindowCachedThenAllLocal(t *testing.T) {
	t.Parallel()
	fs, inner, content, pool := newStageEnv(t)

	// 首轮：4 个窗口（全部回源，因为窗口缓存未就绪；触发下载）。
	for off := int64(0); off < 1<<20; off += 256 << 10 {
		readWindow(t, fs, content, off, 256<<10)
	}
	firstRound := inner.reads.Load()
	if firstRound == 0 {
		t.Fatal("首轮应回源（窗口未就绪）")
	}

	// 等**目标窗口就绪**（与读路径同一语义，而非「池里有任意条目」）。
	waitWindowReady(t, fs, "big.bin", 0, 1<<20)
	if n := windowEntries(t, pool, fs); n == 0 {
		t.Fatal("窗口下载后池内应有 Part 条目")
	}

	// 二轮：同一批窗口应完全命中本地（零新增远端 Range）。
	for off := int64(0); off < 1<<20; off += 256 << 10 {
		readWindow(t, fs, content, off, 256<<10)
	}
	if inner.reads.Load() != firstRound {
		t.Fatalf("二轮应零远端：Range 次数 %d → %d", firstRound, inner.reads.Load())
	}
}

// TestStageDL_StoresCiphertextNotPlaintext：池内窗口条目是**密文**（盘上不落明文）。
func TestStageDL_StoresCiphertextNotPlaintext(t *testing.T) {
	t.Parallel()
	fs, _, content, pool := newStageEnv(t)

	readWindow(t, fs, content, 0, 4096)
	waitWindows(t, func() bool { return windowEntries(t, pool, fs) > 0 }, "窗口条目落池")

	blob := blobOf(t, fs)
	plainSample := content[:4096]
	checked := 0
	for _, ent := range pool.Entries() {
		if ent.Volume != "sd-test" || ent.Path != blob || ent.Part == nil {
			continue
		}
		rc, ok := pool.OpenEntry(ent.Ref())
		if !ok {
			continue
		}
		raw, rerr := io.ReadAll(rc)
		_ = rc.Close()
		if rerr != nil {
			t.Fatalf("读池条目: %v", rerr)
		}
		checked++
		if bytes.Contains(raw, plainSample) {
			t.Fatalf("池条目含明文样本 ⇒ 明文落盘违反安全纪律（part=%+v）", *ent.Part)
		}
	}
	if checked == 0 {
		t.Fatal("应至少读到一个窗口条目")
	}
}

// TestStageDL_TamperedFallsBackToRemote：窗口条目被篡改 ⇒ 校验失败 → 失效并回源（fail-closed）。
func TestStageDL_TamperedFallsBackToRemote(t *testing.T) {
	t.Parallel()
	fs, _, content, pool := newStageEnv(t)

	readWindow(t, fs, content, 0, 4096)
	waitWindowReady(t, fs, "big.bin", 0, 4096)

	// 找到窗口条目的物理文件（池根内的 Part 命名空间）并篡改中间字节。
	root := pool.Root(0)
	if root == "" {
		t.Fatal("池根不可用")
	}
	var target string
	for _, ent := range pool.Entries() {
		if ent.Volume != "sd-test" || ent.Part == nil {
			continue
		}
		cand := filepath.Join(root, filepath.FromSlash(ent.Ref().LocalName()))
		if _, serr := os.Stat(cand); serr == nil {
			target = cand
			break
		}
	}
	if target == "" {
		t.Fatal("未找到窗口条目物理文件")
	}
	raw, rerr := os.ReadFile(target)
	if rerr != nil {
		t.Fatalf("读条目: %v", rerr)
	}
	raw[len(raw)/2] ^= 0xFF
	if werr := os.WriteFile(target, raw, 0o600); werr != nil {
		t.Fatalf("写回篡改内容: %v", werr)
	}
	// 同步丢弃进程内 L1（否则篡改被内存命中掩盖）。
	if fs.stageDL.blobCache != nil {
		fs.stageDL.blobCache.Clear()
	}

	readWindow(t, fs, content, 0, 4096)
}

// TestStageDL_DisabledZeroRegression：未装配 stageDL ⇒ 读路径零回归。
func TestStageDL_DisabledZeroRegression(t *testing.T) {
	t.Parallel()
	fs, inner, content := newCacheEnv(t, -1)
	if fs.stageDL != nil {
		t.Fatal("未配置缓存池时 stageDL 应为 nil")
	}
	before := inner.reads.Load()
	readWindow(t, fs, content, 0, 256<<10)
	if inner.reads.Load() == before {
		t.Fatal("未装配缓存时应走既有远端路径（零回归）")
	}
}

// TestStageDL_AttachRequiresPoolAndVolume：装配条件（池 + 卷名）缺一不装配。
func TestStageDL_AttachRequiresPoolAndVolume(t *testing.T) {
	t.Parallel()
	fs, _, _ := newCacheEnv(t, -1)
	pool := newTestCachePool(t)
	// 无卷名 ⇒ 不装配（条目身份不明 ⇒ fail-open）。
	attachStageDownloader(fs, Options{Algorithm: testAlgo, CachePool: pool})
	if fs.stageDL != nil {
		t.Fatal("缺卷名时不应装配窗口缓存")
	}
	// 无池 ⇒ 不装配。
	attachStageDownloader(fs, Options{Algorithm: testAlgo, VolumeName: "sd-test"})
	if fs.stageDL != nil {
		t.Fatal("缺池时不应装配窗口缓存")
	}
}

// TestStageDL_OverwriteInvalidates：覆盖写后该 blob 的窗口条目全部失效（对象精确失效）。
func TestStageDL_OverwriteInvalidates(t *testing.T) {
	t.Parallel()
	fs, _, content, pool := newStageEnv(t)
	readWindow(t, fs, content, 0, 256<<10)
	waitWindowReady(t, fs, "big.bin", 0, 256<<10)
	if n := windowEntries(t, pool, fs); n == 0 {
		t.Fatal("首读应落窗口条目")
	}

	newContent := data(4 << 20)
	if werr := fs.WriteFile(context.Background(), syncpkg.LogicalKey{}, "big.bin",
		bytes.NewReader(newContent), int64(len(newContent)), 0); werr != nil {
		t.Fatalf("覆盖写: %v", werr)
	}
	if n := windowEntries(t, pool, fs); n != 0 {
		t.Fatalf("覆盖写后该 blob 的窗口条目应失效：仍有 %d 条", n)
	}
}

// _ 编译期断言：shardseal 在窗口规划用例中被间接使用（保持 import 稳定）。
var _ = shardseal.SaltLen

// TestStageDL_WindowCacheHitIsFinalPlaintext 锁定「窗口缓存命中」的返回契约：
// 命中时拿到的是**已解密且已裁剪到 [offset,end) 的明文**，调用方不得再当密文跨度二次解密。
//
// 为什么需要它（2026-11-26 实测）：`segmentSpanFetch` 命中窗口缓存时返回
// `(明文, spanOff=0, ok=true)`，而调用方无条件走 `decryptSegmentWindows(span, spanOff, …)` ⇒
// 把 4 KiB 明文当密文跨度、按 blocklet 的 EncOffset(≈214) 越界的密文长度(262172) 校验 ⇒
// 「blocklet 段 0 越出合并区间」。触发条件是「第一次读时后台窗口下载已完成」（竞态），
// 故表现为偶发 flake（整包并发跑必现、单跑常常不现）。
func TestStageDL_WindowCacheHitIsFinalPlaintext(t *testing.T) {
	t.Parallel()
	fs, _, content, _ := newStageEnv(t)

	// 第一轮：触发后台窗口下载并等它落池。
	rc, err := fs.OpenRangeRead(context.Background(), "big.bin", 0, 4096)
	if err != nil {
		t.Fatalf("OpenRangeRead #1: %v", err)
	}
	if _, rerr := io.ReadAll(rc); rerr != nil {
		t.Fatalf("ReadAll #1: %v", rerr)
	}
	_ = rc.Close()
	// 等到**窗口就绪**（windowCacheRead 真的命中），而不是只等「有任意条目」。
	waitWindowReady(t, fs, "big.bin", 0, 4096)

	// 第二轮：此时窗口已就绪 ⇒ 走缓存命中路径，必须返回正确明文且不报错。
	rc2, err := fs.OpenRangeRead(context.Background(), "big.bin", 0, 4096)
	if err != nil {
		t.Fatalf("OpenRangeRead #2: %v", err)
	}
	defer rc2.Close()
	got, rerr := io.ReadAll(rc2)
	if rerr != nil {
		t.Fatalf("窗口缓存命中后读应成功（不得把明文当密文跨度二次解密）: %v", rerr)
	}
	if !bytes.Equal(got, content[:4096]) {
		t.Fatalf("缓存命中返回内容不符：len=%d want=%d", len(got), 4096)
	}
}

// waitWindowReady 等到**该范围所需的窗口**在窗口缓存中真正就绪（与读路径同一语义）。
func waitWindowReady(t *testing.T, fs *SecretdataFS, rel string, off, end int64) {
	t.Helper()
	waitWindows(t, windowReadyProbe(fs, rel, off, end), "目标窗口就绪")
}

// windowReadyProbe 返回「目标窗口是否就绪」的判定闭包（与读路径同一语义：windowCacheRead）。
// 抽出来是为了让判据本身可被测试锁定（变异「只看池里条目数」必须变红）。
func windowReadyProbe(fs *SecretdataFS, rel string, off, end int64) func() bool {
	return func() bool {
		fs.mu.RLock()
		e := fs.index[rel]
		fs.mu.RUnlock()
		if e == nil || e.meta == nil {
			return false
		}
		key, salt, kerr := fs.fileLevelKey(e)
		if kerr != nil {
			return false
		}
		o := chunkRangeOpts{e: e, rel: rel, ci: e.meta.Chunks[0], keyBytes: key, salt: salt}
		_, ok := fs.windowCacheRead(o, off, end)
		return ok
	}
}
