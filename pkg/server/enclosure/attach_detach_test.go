// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package enclosure

// attach_detach_test.go 覆盖运行期装配/拆除的**数据安全边界**（`AttachEnclosureVolume`
// 与 `DetachEnclosureVolume` 此前 0% 覆盖）。
//
// 两条红线：
//   - **装配前必须确认足迹区间可独占**：owner 限定声明的足迹可能正好覆盖用户真实数据区
//     （`target: <卷>/<owner>/user/<目录>`）。缺这一步校验时，覆盖既有目录后删除该封装卷会
//     `eraseEnclosureRegion` 擦掉整个区间 ⇒ **用户数据损失**；
//   - **拆除必须只擦自己的区间**：整卷封装（footprint 为空）不得擦除源卷内容，区间外数据
//     必须保留（否则删一个封装卷会清空别人的数据）。

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/sproxy/pkg/quota"
	"github.com/cocomhub/sproxy/pkg/volume"
)

// encVolume 构造一个**已翻译**的封装卷声明：`extra.source = "<源卷>:<子路径>"`。
//
// 注意：`Parse` 只认装配词汇 `source`（用户面的 `extra.target` 由
// `TranslateNestedVolume` 在装配前翻译），所以夹具必须直接给 `source`。
func encVolume(name, source string) volume.Volume {
	// `Parse` 只认**已注册**的 wrapper 名（`LookupWrapper`），故先注册测试替身。
	registerTranslateWrapper(encWrapperName)
	return volume.Volume{
		Name:    name,
		Type:    encWrapperName,
		RootDir: "",
		Extra:   map[string]any{"source": source},
	}
}

// encWrapperName 是测试用封装处理层名（`registerTranslateWrapper` 注册）。
const encWrapperName = "enc-test-wrapper"

// TestAttachEnclosureVolume_RejectsNilSet：卷集未装配 ⇒ 明确错误（不 panic）。
func TestAttachEnclosureVolume_RejectsNilSet(t *testing.T) {
	t.Parallel()
	err := AttachEnclosureVolume(t.Context(), nil, encLogger(), t.TempDir(), encVolume("enc", "main:vault"))
	if err == nil {
		t.Fatal("nil 卷集必须返回错误")
	}
}

// TestAttachEnclosureVolume_RejectsOccupiedFootprint **防数据损失红线**：
// 足迹区间已存在且含用户内容 ⇒ fail-closed 拒绝装配（否则删卷会擦除用户数据）。
func TestAttachEnclosureVolume_RejectsOccupiedFootprint(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	// 用户真实数据落在将要被封印的区间里。
	if err := os.MkdirAll(filepath.Join(dir, "vault"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "vault", "user-data.bin"), []byte("precious"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	err := AttachEnclosureVolume(t.Context(), set, encLogger(), dir, encVolume("enc", "main:vault"))
	if err == nil {
		t.Fatal("足迹区间已被占用时必须拒绝装配（否则删卷会擦除用户数据）")
	}
	// 拒绝后不得留下副作用：数据仍在、卷未登记。
	if _, serr := os.Stat(filepath.Join(dir, "vault", "user-data.bin")); serr != nil {
		t.Fatalf("拒绝装配后用户数据必须原样保留: %v", serr)
	}
	if _, ok := set.ByName("enc"); ok {
		t.Fatal("拒绝装配时不得登记该卷")
	}
}

// TestDetachEnclosureVolume_NilSetIsNoop：nil 卷集 ⇒ 静默返回（不得 panic）。
func TestDetachEnclosureVolume_NilSetIsNoop(t *testing.T) {
	t.Parallel()
	DetachEnclosureVolume(nil, encLogger(), encVolume("enc", "main:vault"))
}

// TestDetachEnclosureVolume_ErasesOwnRegionOnly：拆除只擦本声明区间，区间外数据保留。
func TestDetachEnclosureVolume_ErasesOwnRegionOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// 调用约定：拆除发生在「卷已从卷集移除」之后 —— 函数内部用「当前集合 + 本卷」重解析足迹。
	set := encTestSet(t, dir)

	nested := filepath.Join(dir, "vault", "deep")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(nested, "cipher.bin"), []byte("ciphertext"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	other := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(other, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write other: %v", err)
	}

	DetachEnclosureVolume(set, encLogger(), encVolume("enc", "main:vault"))

	if _, err := os.Stat(filepath.Join(dir, "vault")); !os.IsNotExist(err) {
		t.Fatalf("本声明区间应被擦除, stat err = %v", err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("区间外数据不得被删: %v", err)
	}
}

// TestDetachEnclosureVolume_UnknownVolumeKeepsData：集合里没有该声明 ⇒ 足迹为空 ⇒
// **不得**擦除任何内容（"不认识它" 不等于 "可以清空源卷"）。
func TestDetachEnclosureVolume_UnknownVolumeKeepsData(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	victim := filepath.Join(dir, "important.bin")
	if err := os.WriteFile(victim, []byte("must-survive"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	DetachEnclosureVolume(set, encLogger(), encVolume("ghost", "main:vault"))

	if _, err := os.Stat(victim); err != nil {
		t.Fatalf("声明未知时不得擦除任何内容: %v", err)
	}
}

// TestDetachEnclosureVolume_ReleasesPool：拆除时归还并摘除该卷容量池（防源卷池永久虚高）。
func TestDetachEnclosureVolume_ReleasesPool(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	set := encTestSet(t, dir)
	pool := quota.NewPool(1000)
	pool.Adjust(0, 300) // 模拟已占用 300 字节
	if pool.Usage() != 300 {
		t.Fatalf("前置：池占用应为 300，got %d", pool.Usage())
	}
	set.SetPool("enc", pool)

	DetachEnclosureVolume(set, encLogger(), encVolume("enc", "main:vault"))

	if p := set.Pool("enc"); p != nil {
		t.Fatalf("拆除后必须摘除容量池登记，got %v", p)
	}
	if got := pool.Usage(); got != 0 {
		t.Fatalf("拆除必须归还已占用额度（否则源卷池永久虚高），Usage=%d", got)
	}
}
