// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// repairFakeAdapter 是 RepairUnreliableMD5 的**最小**测试替身：
// 只实现 Enumerate / Download / Upload / Meta 四条路径（其余嵌入接口即 panic）。
//
// 语义设计要点：
//   - `unreliable[k]=true` 表示该对象远端 md5 被标「可能不正确」；
//   - `Upload` 成功后**清掉**该标志（模拟"同名覆盖后百度重建可信 md5"）；
//   - `reliableAfter` 可以让某个 key 前 N 次上传仍不可靠（模拟"需要传两次"）。
type repairFakeAdapter struct {
	Adapter
	// mu 保护下列 map：RepairUnreliableMD5 用 Concurrency 并发调用
	// Download/Upload/Meta（CI -race 实测数据竞争）⇒ 替身必须自己加锁。
	mu         sync.Mutex
	files      map[string][]byte
	dirs       map[string]bool
	unreliable map[string]bool
	uploadCnt  map[string]int
	// reliableAfter[key]=n ⇒ 该 key 前 n 次 Upload 后仍 unreliable，第 n+1 次才转可靠。
	reliableAfter map[string]int
	downloadErr   map[string]error
	uploadErr     map[string]error
	// 调用计数：锁定 RepairUnreliableMD5 走 ListWithMD5（ls -l 一次拿全）而非 List。
	listWithMD5Calls atomic.Int32
	listCalls        atomic.Int32
}

func newRepairFake() *repairFakeAdapter {
	return &repairFakeAdapter{
		files:         map[string][]byte{},
		dirs:          map[string]bool{"/": true, "/baidu": true},
		unreliable:    map[string]bool{},
		uploadCnt:     map[string]int{},
		reliableAfter: map[string]int{},
		downloadErr:   map[string]error{},
		uploadErr:     map[string]error{},
	}
}

// addFile 造一个对象；unreliable=true 时标记为「md5 不可靠」。
func (f *repairFakeAdapter) addFile(dir, name string, data []byte, unreliable bool) string {
	// 补齐**所有父目录**（Storage.List 逐层下钻，缺一层就枚举不到）。
	for d := dir; d != "" && d != "/"; {
		f.dirs[d] = true
		d = parentDir(d)
	}
	f.dirs[dir] = true
	p := dir + "/" + name
	f.files[p] = data
	if unreliable {
		f.unreliable[p] = true
	}
	return p
}

func (f *repairFakeAdapter) List(ctx context.Context, remotePath string) ([]ObjectMeta, error) {
	f.listCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []ObjectMeta
	prefix := remotePath
	if prefix != "/" {
		prefix += "/"
	}
	for p, data := range f.files {
		if len(p) > len(prefix) && p[:len(prefix)] == prefix {
			rest := p[len(prefix):]
			if containsSlash(rest) {
				continue // 只返回直接子项
			}
			out = append(out, ObjectMeta{
				Key: p, Size: int64(len(data)), MD5Unreliable: f.unreliable[p],
			})
		}
	}
	for d := range f.dirs {
		if d == remotePath || d == "/" {
			continue
		}
		// 目录无尾部斜杠 ⇒ 用 "<prefix 去尾斜杠>/" 比较，再取剩余段。
		base := remotePath
		if base != "/" {
			base += "/"
		}
		if len(d) > len(base) && d[:len(base)] == base && !containsSlash(d[len(base):]) {
			out = append(out, ObjectMeta{Key: d, IsDir: true})
		}
	}
	if len(out) == 0 && !f.dirs[remotePath] {
		return nil, errNotFound
	}
	return out, nil
}

func (f *repairFakeAdapter) Move(context.Context, string, string) error {
	return errors.New("unsupported")
}

func (f *repairFakeAdapter) Copy(context.Context, string, string) error {
	return errors.New("unsupported")
}

// parentDir 返回上一级目录（"/a/b" ⇒ "/a"；"/a" ⇒ "/"）。
func parentDir(p string) string {
	for i := len(p) - 1; i > 0; i-- {
		if p[i] == '/' {
			if i == 0 {
				return "/"
			}
			return p[:i]
		}
	}
	return "/"
}

// uploadTimes 线程安全地读取某对象的累计上传次数（用例断言用）。
func (f *repairFakeAdapter) uploadTimes(p string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.uploadCnt[p]
}

// isUnreliable 线程安全地查询是否仍标记为「md5 不可靠」。
func (f *repairFakeAdapter) isUnreliable(p string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.unreliable[p]
}

// fileCount / fileData 线程安全读取（用例断言用）。
func (f *repairFakeAdapter) fileCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.files)
}

func (f *repairFakeAdapter) fileData(p string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]byte(nil), f.files[p]...)
}

func containsSlash(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			return true
		}
	}
	return false
}

// ListWithMD5 让替身满足该能力探测（真实 binaryAdapter 走 `ls -l` 一次拿全 md5）。
func (f *repairFakeAdapter) ListWithMD5(ctx context.Context, remotePath string) ([]ObjectMeta, error) {
	f.listWithMD5Calls.Add(1)
	return f.List(ctx, remotePath)
}

func (f *repairFakeAdapter) Download(ctx context.Context, remotePath, localPath string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if e, ok := f.downloadErr[remotePath]; ok {
		return e
	}
	data, ok := f.files[remotePath]
	if !ok {
		return errNotFound
	}
	return os.WriteFile(localPath, data, 0o644)
}

func (f *repairFakeAdapter) Upload(ctx context.Context, localPath, targetPath string, overwrite bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if e, ok := f.uploadErr[targetPath]; ok {
		return e
	}
	data, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	f.files[targetPath] = data
	f.uploadCnt[targetPath]++
	// 传够次数后转「可靠」：模拟百度同名覆盖会重建可信 md5。
	if f.uploadCnt[targetPath] > f.reliableAfter[targetPath] {
		delete(f.unreliable, targetPath)
	}
	return nil
}

func (f *repairFakeAdapter) Meta(ctx context.Context, remotePath string) (*ObjectMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, ok := f.files[remotePath]
	if !ok {
		if f.dirs[remotePath] {
			return &ObjectMeta{Key: remotePath, IsDir: true}, nil
		}
		return nil, errNotFound
	}
	return &ObjectMeta{
		Key:           remotePath,
		Size:          int64(len(data)),
		MD5Unreliable: f.unreliable[remotePath],
	}, nil
}

// testBlobName 生成一个**合法的 sproxy blob 文件名**（35–43 字符 base64url）。
//
// 为什么测试夹具必须用合法形态（2026-12-03）：`filterUnreliable` 现在按 blob 形态过滤
// （防把用户的人类命名文件当 blob 读回重传）。夹具若用 `"a"` / `"good"` 这类短名，
// 会被正确拒绝 ⇒ 用例测的是「夹具不合法」而不是被测逻辑。
func testBlobName(seed int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 0, 39)
	b = append(b, 'A', 'A', 'A') // 固定前缀，便于识别
	n := seed
	for len(b) < 39 {
		b = append(b, alphabet[n%len(alphabet)])
		n = n/len(alphabet) + 7 // 简单打散，保证不同 seed 得到不同名字
	}
	return string(b)
}

// TestRepairUnreliableMD5_FixesAllBadBlobs 锁定核心行为：
// 只处理「md5 不可靠」的对象，重传后清掉标志，可靠对象不被动。
func TestRepairUnreliableMD5_FixesAllBadBlobs(t *testing.T) {
	t.Parallel()
	f := newRepairFake()
	bad1 := f.addFile("/baidu/c/a", "AAABCJuGuaiE3I7xZMVbLLozhAI1ssjejQpProD", []byte("content-1"), true)
	bad2 := f.addFile("/baidu/c/a", "BAAPPavSQrBEbBvUjs5oAATpbMyUyhuZhRyN", []byte("content-2"), true)
	good := f.addFile("/baidu/c/b", "CCCDEFxhpbiF4J8yANWcMMpaiBJ2ttkfkQqRsE", []byte("content-3"), false)

	s := newTestStorage(t, f)
	rep, err := s.RepairUnreliableMD5(context.Background(), RepairMD5Options{Prefix: "/"})
	if err != nil {
		t.Fatalf("RepairUnreliableMD5: %v", err)
	}
	if rep.Bad != 2 || rep.Repaired != 2 || rep.Failed != 0 {
		t.Fatalf("期望 Bad=2 Repaired=2 Failed=0，实际 Bad=%d Repaired=%d Failed=%d (%v)",
			rep.Bad, rep.Repaired, rep.Failed, rep.Errors)
	}
	for _, p := range []string{bad1, bad2} {
		if f.isUnreliable(p) {
			t.Fatalf("%s 应已修复（md5 可靠）", p)
		}
	}
	if f.uploadTimes(good) != 0 {
		t.Fatal("可靠对象不应被重传")
	}
	if string(f.fileData(bad1)) != "content-1" {
		t.Fatalf("内容必须保持不变（同名覆盖，blob 名=内容哈希）：got %q", f.files[bad1])
	}
}

// TestRepairUnreliableMD5_RetriesTwice 锁定「一次不成就再传一次」：
// reliableAfter=1 ⇒ 第 1 次上传后仍不可靠，第 2 次才转可靠。
//
// 依据（用户 2026-12-01）：实测「上传两次（第 2 次秒传）后 md5 才权威」。
func TestRepairUnreliableMD5_RetriesTwice(t *testing.T) {
	t.Parallel()
	f := newRepairFake()
	p := f.addFile("/baidu/c/a", "AAABCJuGuaiE3I7xZMVbLLozhAI1ssjejQpProD", []byte("x"), true)
	f.reliableAfter[p] = 1 // 第 1 次后仍不可靠

	s := newTestStorage(t, f)
	rep, err := s.RepairUnreliableMD5(context.Background(), RepairMD5Options{Prefix: "/"})
	if err != nil {
		t.Fatalf("RepairUnreliableMD5: %v", err)
	}
	if rep.Repaired != 1 || rep.Failed != 0 {
		t.Fatalf("应通过第二次上传修复，实际 Repaired=%d Failed=%d (%v)", rep.Repaired, rep.Failed, rep.Errors)
	}
	if f.uploadTimes(p) < 2 {
		t.Fatalf("应至少上传 2 次，实际 %d", f.uploadCnt[p])
	}
}

// TestRepairUnreliableMD5_DryRunDoesNotUpload 锁定：DryRun 只统计不重传。
func TestRepairUnreliableMD5_DryRunDoesNotUpload(t *testing.T) {
	t.Parallel()
	f := newRepairFake()
	p := f.addFile("/baidu/c/a", "AAABCJuGuaiE3I7xZMVbLLozhAI1ssjejQpProD", []byte("x"), true)

	s := newTestStorage(t, f)
	rep, err := s.RepairUnreliableMD5(context.Background(), RepairMD5Options{Prefix: "/", DryRun: true})
	if err != nil {
		t.Fatalf("RepairUnreliableMD5: %v", err)
	}
	if rep.Bad != 1 || rep.Repaired != 0 || rep.Skipped != 1 {
		t.Fatalf("DryRun 期望 Bad=1 Repaired=0 Skipped=1，实际 Bad=%d Repaired=%d Skipped=%d",
			rep.Bad, rep.Repaired, rep.Skipped)
	}
	if f.uploadTimes(p) != 0 {
		t.Fatal("DryRun 不得上传")
	}
}

// TestRepairUnreliableMD5_DownloadFailureDoesNotAbort 锁定：单条失败不中断整批。
func TestRepairUnreliableMD5_DownloadFailureDoesNotAbort(t *testing.T) {
	t.Parallel()
	f := newRepairFake()
	bad1 := f.addFile("/baidu/c/a", "AAABCJuGuaiE3I7xZMVbLLozhAI1ssjejQpProD", []byte("x"), true)
	bad2 := f.addFile("/baidu/c/a", "BAAPPavSQrBEbBvUjs5oAATpbMyUyhuZhRyN", []byte("y"), true)
	f.downloadErr[bad1] = errors.New("dlink 不可用")

	s := newTestStorage(t, f)
	rep, err := s.RepairUnreliableMD5(context.Background(), RepairMD5Options{Prefix: "/"})
	if err != nil {
		t.Fatalf("整批不应失败: %v", err)
	}
	if rep.Failed != 1 || rep.Repaired != 1 {
		t.Fatalf("单条失败应不影响其它条：期望 Failed=1 Repaired=1，实际 Failed=%d Repaired=%d (%v)",
			rep.Failed, rep.Repaired, rep.Errors)
	}
	if f.isUnreliable(bad2) {
		t.Fatal("可修复的对象应被修复")
	}
}

// TestRepairUnreliableMD5_LimitForBatching 锁定 Limit（分批执行入口）。
func TestRepairUnreliableMD5_LimitForBatching(t *testing.T) {
	t.Parallel()
	f := newRepairFake()
	for i := range 5 {
		f.addFile("/baidu/c/a", testBlobName(i), []byte{byte(i)}, true)
	}
	s := newTestStorage(t, f)
	rep, err := s.RepairUnreliableMD5(context.Background(), RepairMD5Options{Prefix: "/", Limit: 2})
	if err != nil {
		t.Fatalf("RepairUnreliableMD5: %v", err)
	}
	if rep.Bad != 5 || rep.Repaired != 2 || rep.Skipped != 3 {
		t.Fatalf("Limit=2 期望 Bad=5 Repaired=2 Skipped=3，实际 Bad=%d Repaired=%d Skipped=%d",
			rep.Bad, rep.Repaired, rep.Skipped)
	}
}

// TestRepairUnreliableMD5_Idempotent 锁定幂等：修复后再跑一次应无 Bad。
func TestRepairUnreliableMD5_Idempotent(t *testing.T) {
	t.Parallel()
	f := newRepairFake()
	f.addFile("/baidu/c/a", "AAABCJuGuaiE3I7xZMVbLLozhAI1ssjejQpProD", []byte("x"), true)
	s := newTestStorage(t, f)
	if _, err := s.RepairUnreliableMD5(context.Background(), RepairMD5Options{Prefix: "/"}); err != nil {
		t.Fatalf("首次: %v", err)
	}
	rep, err := s.RepairUnreliableMD5(context.Background(), RepairMD5Options{Prefix: "/"})
	if err != nil {
		t.Fatalf("二次: %v", err)
	}
	if rep.Bad != 0 || rep.Repaired != 0 {
		t.Fatalf("幂等：第二次应 Bad=0，实际 Bad=%d Repaired=%d", rep.Bad, rep.Repaired)
	}
}

// TestRepairUnreliableMD5_CorrectnessGuardedBySameNameOverwrite 锁定**安全前提**（2026-12-01）：
// 修复靠「同名覆盖」——前提是**对象名 = 内容哈希**（内容寻址）⇒ overwrite 零副作用。
// 这里断言重传用的就是**同一个 key**（不新建对象），且内容逐字节保持不变。
//
// 若将来有非内容寻址的对象走该路径，会破坏数据 —— 该用例是这条假设的回归锁。
func TestRepairUnreliableMD5_CorrectnessGuardedBySameNameOverwrite(t *testing.T) {
	t.Parallel()
	f := newRepairFake()
	payload := []byte("blob-content-must-not-change")
	p := f.addFile("/baidu/c/a", "AAAcontenthashBBBDEFxhpbiF4J8yANWcMMpaiB", payload, true)

	s := newTestStorage(t, f)
	if _, err := s.RepairUnreliableMD5(context.Background(), RepairMD5Options{Prefix: "/"}); err != nil {
		t.Fatalf("RepairUnreliableMD5: %v", err)
	}

	// ① 对象集合必须不变（没有新增/改名对象）
	if f.fileCount() != 1 {
		t.Fatalf("覆盖写不得新增对象：期望 1 个，实际 %d 个", len(f.files))
	}
	// ② 内容逐字节不变
	if got := f.fileData(p); string(got) != string(payload) {
		t.Fatalf("内容不得改变：got %q want %q", got, payload)
	}
	// ③ md5 已转可靠
	if f.isUnreliable(p) {
		t.Fatal("修复后 md5 应可靠")
	}
}

// TestMergeExactSizes_KeepsMD5Unreliable 锁定 P1（2026-12-01 审查缺口）：
// `List(exactSizes=true)` 的批量精确化（`mergeExactSizes`）**必须保留 `MD5Unreliable`**。
//
// 为什么：`ls -l` 行本身不含 md5 列，只有这里补的 `meta` 才知道是否「(可能不正确)」；
// 丢弃它 ⇒ `RepairUnreliableMD5` 等批量路径**永远发现不了坏 blob**（Bad 恒 0 ⇒ 静默无效）。
func TestMergeExactSizes_KeepsMD5Unreliable(t *testing.T) {
	t.Parallel()
	entries := []ObjectMeta{
		{Key: "blob-bad"},
		{Key: "blob-good"},
	}
	metas := map[string]*ObjectMeta{
		"/root/blob-bad":  {Key: "/root/blob-bad", Size: 10, ETag: "aa", MD5Unreliable: true},
		"/root/blob-good": {Key: "/root/blob-good", Size: 20, ETag: "bb"},
	}
	// 直接验证合并逻辑（不经子进程）：合并后的条目必须带过来 MD5Unreliable。
	mergeMetaIntoTargets(entries, []int{0, 1}, []string{"/root/blob-bad", "/root/blob-good"},
		func(paths []string) map[string]*ObjectMeta { return metas })

	if !entries[0].MD5Unreliable {
		t.Fatal("mergeExactSizes 必须保留 bad 对象的 MD5Unreliable（否则批量修复永远发现不了它）")
	}
	if entries[1].MD5Unreliable {
		t.Fatal("good 对象不得被误标为 MD5Unreliable")
	}
}

// TestRepairUnreliableMD5_UsesListWithMD5 锁定性能关键路径（2026-12-02）：
// 必须走 `ListWithMD5`（`ls -l` 一次拿全 md5+可靠性），而不是 `List`
// （exactSizes=true ⇒ 每 50 个文件一次 `meta` ⇒ 3 万 blob 需 600+ 次调用、实测 20+ 分钟未完成）。
func TestRepairUnreliableMD5_UsesListWithMD5(t *testing.T) {
	t.Parallel()
	f := newRepairFake()
	f.addFile("/baidu/c/a", "AAABCJuGuaiE3I7xZMVbLLozhAI1ssjejQpProD", []byte("x"), true)

	s := newTestStorage(t, f)
	if _, err := s.RepairUnreliableMD5(context.Background(), RepairMD5Options{Prefix: "/"}); err != nil {
		t.Fatalf("RepairUnreliableMD5: %v", err)
	}
	if f.listWithMD5Calls.Load() == 0 {
		t.Fatal("必须走 ListWithMD5（ls -l 一次拿全）；走 List 会对每个文件发 meta")
	}
}

// TestScanUnreliableMD5_ReturnsOnlyBad 锁定存量扫描（只扫描不修）：
// 返回的 key 只包含「远端 md5 不可靠」的对象，且**不做任何上传**。
func TestScanUnreliableMD5_ReturnsOnlyBad(t *testing.T) {
	t.Parallel()
	f := newRepairFake()
	bad1 := f.addFile("/baidu/c/a", testBlobName(11), []byte("x"), true)
	bad2 := f.addFile("/baidu/c/b", testBlobName(12), []byte("y"), true)
	good := f.addFile("/baidu/c/a", testBlobName(13), []byte("z"), false)

	s := newTestStorage(t, f)
	keys, err := s.ScanUnreliableMD5(context.Background(), "/")
	if err != nil {
		t.Fatalf("ScanUnreliableMD5: %v", err)
	}
	got := map[string]bool{}
	for _, k := range keys {
		got[k] = true
	}
	// 返回的是**卷内相对 key**（Storage 会剥掉 root 前缀）。
	if !got[strings.TrimPrefix(bad1, "/baidu/")] || !got[strings.TrimPrefix(bad2, "/baidu/")] {
		t.Fatalf("应返回两个 bad key（卷内相对），实际 %v", keys)
	}
	if got[strings.TrimPrefix(good, "/baidu/")] {
		t.Fatal("可靠对象不得出现在扫描结果里")
	}
	if f.uploadTimes(bad1) != 0 || f.uploadTimes(bad2) != 0 {
		t.Fatal("扫描不得上传（只登记，修复交给执行器）")
	}
}

// TestRepairOne_WorksWithoutLocalCopy 锁定存量对象的修复路径（2026-12-02）：
// **存量对象没有本地副本**（`RetryBlobMD5Reconcile` 因此不可用），
// `RepairOne` 必须自带「读回密文 → 同名覆盖 → 复验」。
func TestRepairOne_WorksWithoutLocalCopy(t *testing.T) {
	t.Parallel()
	f := newRepairFake()
	p := f.addFile("/baidu/c/a", "AAABCJuGuaiE3I7xZMVbLLozhAI1ssjejQpProD", []byte("content"), true)

	s := newTestStorage(t, f)
	if err := s.RepairOne(context.Background(), strings.TrimPrefix(p, "/baidu/")); err != nil {
		t.Fatalf("RepairOne（无本地副本）应成功: %v", err)
	}
	if f.isUnreliable(p) {
		t.Fatal("修复后 md5 应可靠")
	}
	if string(f.fileData(p)) != "content" {
		t.Fatalf("内容不得改变，got %q", f.fileData(p))
	}
}

// TestFilterUnreliable_OnlySproxyBlobs 存量扫描**只登记 sproxy 自己的 blob**。
//
// WSL 真实 baidu 卷实测（2026-12-03）：用户网盘上有普通文件（人类命名，如 `B8867` 1.82GB、
// `Houkago 2.7` 456MB），百度对它们同样标 `(可能不正确)`。旧 `filterUnreliable` 只判
// `IsDir || !MD5Unreliable`，**不看文件名形态** ⇒ 这些用户文件会被登记为
// `blob_md5_unconverged`，然后 `RepairOne` 会**读回整个文件再覆盖重传**
// （1.82GB + 456MB + 4.57GB ≈ 6.8GB 下载 + 6.8GB 上传）。
//
// 后果有两层：
//  1. 巨量流量（且百度对高频大流量会风控 —— 实测见过 31034「未知错误」）；
//  2. **改写用户文件**（内容相同，但 sproxy 本不该碰非自己写的数据）。
func TestFilterUnreliable_OnlySproxyBlobs(t *testing.T) {
	t.Parallel()
	// sproxy blob 名：35–43 字符 base64url（27 core + 8–16 随机段）。
	// 用 WSL 真实 baidu 卷 issues 里的**真实 blob 名**（第一次我用错的夹具长度 34 ⇒ 被正确拒绝，
	// 反过来证明判据生效）。
	blob35 := "AAABCJuGuaiE3I7xZMVbLLozhAI1ssjejQpProD"
	blob43 := "BAAPPavSQrBEbBvUjs5oAATpbMyUyhuZhRyN"
	objs := []ObjectMeta{
		{Key: blob35, MD5Unreliable: true},
		{Key: blob43, MD5Unreliable: true},
		{Key: "B8867", MD5Unreliable: true, Size: 1_820_000_000}, // 人类命名
		{Key: "Houkago 2.7", MD5Unreliable: true, Size: 456_000_000},
		{Key: "m1g0t27", MD5Unreliable: true, Size: 4_570_000_000},
		{Key: "blob但可靠", MD5Unreliable: false},
	}
	got := filterUnreliable(objs)
	if len(got) != 2 {
		names := make([]string, 0, len(got))
		for _, o := range got {
			names = append(names, o.Key)
		}
		t.Fatalf("只应登记 sproxy blob（2 条），got %d: %v\n"+
			"非 blob 的用户文件被登记 ⇒ RepairOne 会把它们读回并覆盖重传（GB 级流量 + 改写用户数据）",
			len(got), names)
	}
	if got[0].Key != blob35 || got[1].Key != blob43 {
		t.Fatalf("保留的应是两条 blob，got %v", []string{got[0].Key, got[1].Key})
	}
}
