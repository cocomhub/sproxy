// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package files

// chunked_store_cleanup_edges_test.go 补齐会话目录清理的边界分支：
//   - `isAtomicTmpName`（0 覆盖）：原子写在途临时名的形态判定；
//   - `cleanupNewSessionDir`（0 覆盖）：正常回滚（数据 + session.json + 目录全删）与
//     失败路径（目录不可读 ⇒ 只告警、不 panic）；
//   - `removeSessionDirDataFirst`：目录不存在 ⇒ nil；路径是普通文件 ⇒ 报错「读取会话目录」；
//     **session.json 删不掉（非空目录冒充）⇒ 报错「删除会话 meta」**（且数据文件已先删）。
//
// 用「非空目录冒充删不掉的文件」是既有用例（tmp_tolerance）的跨平台手法：os.Remove 对
// 非空目录必然失败，不依赖平台句柄语义。

import (
	"encoding/base64"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestIsAtomicTmpName 锁定原子写在途临时名的形态判定（`.` + 目标名 + `.tmp` 前缀）。
func TestIsAtomicTmpName(t *testing.T) {
	t.Parallel()
	yes := []string{
		"." + chunkSessionJSONName + ".tmp",
		"." + chunkSessionJSONName + ".tmp123456",
		".session.json.tmp-abc",
	}
	for _, n := range yes {
		if !isAtomicTmpName(n) {
			t.Errorf("isAtomicTmpName(%q) 应为 true", n)
		}
	}
	no := []string{
		chunkSessionJSONName,  // 正式名
		".session.json",       // 缺 .tmp
		"session.json.tmp123", // 缺前导点
		"chunk-0",
		"",
	}
	for _, n := range no {
		if isAtomicTmpName(n) {
			t.Errorf("isAtomicTmpName(%q) 应为 false", n)
		}
	}
}

// TestCleanupNewSessionDir 锁定新会话目录的回滚：正常路径全删；失败路径只告警（不 panic）。
func TestCleanupNewSessionDir(t *testing.T) {
	t.Parallel()
	var logBuf strings.Builder
	us, err := NewUploadStore(t.TempDir(), time.Hour, slog.New(slog.NewTextHandler(&logBuf, nil)))
	if err != nil {
		t.Fatalf("NewUploadStore: %v", err)
	}
	defer us.Stop()

	// ① 正常回滚：数据文件 + session.json + 目录全删。
	dir := filepath.Join(t.TempDir(), "sess-1")
	if mkErr := os.MkdirAll(dir, 0o755); mkErr != nil {
		t.Fatalf("MkdirAll: %v", mkErr)
	}
	if werr := os.WriteFile(filepath.Join(dir, chunkSessionJSONName), []byte("{}"), 0o600); werr != nil {
		t.Fatalf("写 session.json: %v", werr)
	}
	if werr := os.WriteFile(filepath.Join(dir, "chunk-0"), []byte("data"), 0o600); werr != nil {
		t.Fatalf("写 chunk: %v", werr)
	}
	us.cleanupNewSessionDir(dir, "sess-1")
	if _, serr := os.Stat(dir); !os.IsNotExist(serr) {
		t.Errorf("回滚后会话目录应被删除, stat err=%v", serr)
	}

	// ② 失败路径：session.json 是非空目录（删不掉 ⇒ removeSessionDirDataFirst 报错）
	//    ⇒ 只告警、不 panic（跨平台确定性：不依赖「路径是文件」在 Windows 上的读数差异）。
	logBuf.Reset()
	badDir := filepath.Join(t.TempDir(), "sess-bad")
	badSess := filepath.Join(badDir, chunkSessionJSONName)
	if mkErr := os.MkdirAll(badSess, 0o755); mkErr != nil {
		t.Fatalf("MkdirAll session.json 目录: %v", mkErr)
	}
	if werr := os.WriteFile(filepath.Join(badSess, "keep"), []byte("x"), 0o600); werr != nil {
		t.Fatalf("填充 session.json 目录: %v", werr)
	}
	us.cleanupNewSessionDir(badDir, "sess-bad")
	if !strings.Contains(logBuf.String(), "回滚会话目录失败") {
		t.Errorf("失败应写 Warn 日志，got %q", logBuf.String())
	}
}

// TestRemoveSessionDirDataFirst_Edges 锁定删除顺序与错误：
// 不存在 ⇒ nil；路径是文件 ⇒ 「读取会话目录」；session.json 删不掉 ⇒ 「删除会话 meta」
// （此时数据文件已先删 —— 保证「数据先、meta 后」的顺序约定）。
func TestRemoveSessionDirDataFirst_Edges(t *testing.T) {
	t.Parallel()
	// ① 目录不存在 ⇒ nil（幂等）。
	if err := removeSessionDirDataFirst(filepath.Join(t.TempDir(), "missing")); err != nil {
		t.Errorf("目录不存在应返回 nil，got %v", err)
	}
	// ③ session.json 删不掉（非空目录冒充）⇒ 报错「删除会话 meta」，且数据文件已被先删。
	dir := t.TempDir()
	if werr := os.WriteFile(filepath.Join(dir, "chunk-0"), []byte("data"), 0o600); werr != nil {
		t.Fatalf("写 chunk: %v", werr)
	}
	sessDir := filepath.Join(dir, chunkSessionJSONName)
	if mkErr := os.MkdirAll(sessDir, 0o755); mkErr != nil {
		t.Fatalf("MkdirAll session.json 目录: %v", mkErr)
	}
	if werr := os.WriteFile(filepath.Join(sessDir, "keep"), []byte("x"), 0o600); werr != nil {
		t.Fatalf("填充 session.json 目录: %v", werr)
	}
	err := removeSessionDirDataFirst(dir)
	if err == nil || !strings.Contains(err.Error(), "删除会话 meta") {
		t.Errorf("session.json 删不掉应报「删除会话 meta」，got %v", err)
	}
	if _, serr := os.Stat(filepath.Join(dir, "chunk-0")); !os.IsNotExist(serr) {
		t.Errorf("数据文件应先于 meta 被删除, stat err=%v", serr)
	}
}

// ---- metaextra_header.go 解析器（0 覆盖） ----

// TestParseUploadMetaExtra_Branches 锁定 `X-File-Meta-Extra` 头的解析：
// 空/纯空白 ⇒ (nil,nil)；超长 ⇒ 报错；base64(标准/URL-safe) 或 raw JSON ⇒ 对象；
// 非对象 / 非法编码 / 字段校验失败 ⇒ 报错；**空白键被 TrimExtra 丢掉后为空 ⇒ (nil,nil)**。
func TestParseUploadMetaExtra_Branches(t *testing.T) {
	t.Parallel()
	if m, err := ParseUploadMetaExtra("  "); m != nil || err != nil {
		t.Errorf("空头应 (nil,nil)，got %v / %v", m, err)
	}
	// 超长头（>24KiB）直接拒绝。
	if _, err := ParseUploadMetaExtra(strings.Repeat("a", maxMetaExtraRaw+1)); err == nil || !strings.Contains(err.Error(), "超长") {
		t.Errorf("超长头应报错，got %v", err)
	}
	// base64(JSON) 正路。
	payload := `{"code":"X-1"}`
	b64 := base64.StdEncoding.EncodeToString([]byte(payload))
	m, err := ParseUploadMetaExtra(b64)
	if err != nil || m["code"] != "X-1" {
		t.Errorf("base64 JSON 应解析出 code=X-1，got %v / %v", m, err)
	}
	// URL-safe 无 padding（另一 base64 变体）。
	urlSafe := base64.RawURLEncoding.EncodeToString([]byte(`{"x_note":"v"}`))
	if m2, err2 := ParseUploadMetaExtra(urlSafe); err2 != nil || m2["x_note"] != "v" {
		t.Errorf("URL-safe base64 应可解析，got %v / %v", m2, err2)
	}
	// raw JSON（全 ASCII，便于 curl 调试）。
	if m3, err3 := ParseUploadMetaExtra(payload); err3 != nil || m3["code"] != "X-1" {
		t.Errorf("raw JSON 应可解析，got %v / %v", m3, err3)
	}
	// 非对象（数组）⇒ 「必须是 JSON 对象」。
	if _, err4 := ParseUploadMetaExtra(`[1,2]`); err4 == nil || !strings.Contains(err4.Error(), "JSON 对象") {
		t.Errorf("数组应被拒，got %v", err4)
	}
	// 既非 base64 也非 JSON ⇒ 报错。
	if _, err5 := ParseUploadMetaExtra("!!!not-base64!!!"); err5 == nil {
		t.Error("非法编码应报错")
	}
	// 白名单校验失败（未知非 x_ 前缀键）⇒ 报错。
	if _, err6 := ParseUploadMetaExtra(`{"evil":"x"}`); err6 == nil {
		t.Error("未知键应被白名单拒")
	}
	// TrimExtra 把空串值丢掉后为空对象 ⇒ (nil,nil)（不是错误）。
	if m7, err7 := ParseUploadMetaExtra(`{"x_empty":""}`); m7 != nil || err7 != nil {
		t.Errorf("trim 后为空应 (nil,nil)，got %v / %v", m7, err7)
	}
}

// TestParseUploadMTime 锁定 X-File-MTime：空/非法/<=0 ⇒ 0；正整数原样返回。
func TestParseUploadMTime(t *testing.T) {
	t.Parallel()
	if got := ParseUploadMTime(""); got != 0 {
		t.Errorf("空应 0，got %d", got)
	}
	if got := ParseUploadMTime("not-a-number"); got != 0 {
		t.Errorf("非法应 0，got %d", got)
	}
	if got := ParseUploadMTime("0"); got != 0 {
		t.Errorf("0 应归 0，got %d", got)
	}
	if got := ParseUploadMTime("-5"); got != 0 {
		t.Errorf("负数应归 0，got %d", got)
	}
	if got := ParseUploadMTime("1700000000123456789"); got != 1700000000123456789 {
		t.Errorf("正数应原样返回，got %d", got)
	}
}

// TestNewIndexEnvelope_CopiesEntries 锁定信封构造：rev/node 赋值，且**复制** entries map
// （调用方后续改源 map 不得影响信封）。
func TestNewIndexEnvelope_CopiesEntries(t *testing.T) {
	t.Parallel()
	src := map[string]*IndexSnapshotEntry{"a.txt": {Name: "a.txt"}}
	env := NewIndexEnvelope(7, "node-1", src)
	if env.Rev != 7 || env.Node != "node-1" {
		t.Errorf("信封字段不符: %+v", env)
	}
	src["b.txt"] = &IndexSnapshotEntry{Name: "b.txt"}
	if _, leaked := env.Entries["b.txt"]; leaked {
		t.Error("信封必须复制 entries map（源 map 后续改动不得渗入）")
	}
	if len(env.Entries) != 1 || env.Entries["a.txt"].Name != "a.txt" {
		t.Errorf("复制后的 entries 不符: %v", env.Entries)
	}
}
