// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package selfupdate

// selfupdate_edges_test.go 补齐本轮发现的未覆盖分支（76.5%）：
//   - `Checksums`（0 覆盖）：下载并解析 checksums.txt（200 / 非 200 / 网络错误）；
//   - `ExtractBinaryFromFile`（0 覆盖）：从归档文件路径解包（成功 / 文件缺失）；
//   - `getRelease`：响应体非 JSON、非 200（非 404）；
//   - `extractTarGz` / `extractZip` 的失败态：坏 gzip、无 sclient 条目、
//     目标条目是符号链接/目录、坏 zip、zip 内无 sclient.exe；
//   - `writeExtracted`：目标目录不存在 / 写入读流失败；
//   - `SwapBinary`（0 覆盖）：直接覆盖成功路径（不注入 rename）。

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// badReader 立刻返回错误（模拟读流失败）。
type badReader struct{ err error }

func (r badReader) Read([]byte) (int, error) { return 0, r.err }

// TestChecksums_DownloadsAndParses 锁定 checksums.txt 下载解析（含 URL 形态与 fail-closed）。
func TestChecksums_DownloadsAndParses(t *testing.T) {
	t.Parallel()
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if r.URL.Path != "/download/v1.2.3/checksums.txt" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, "abc123  sproxy_v1.2.3_linux_amd64.tar.gz\n")
	}))
	defer ts.Close()

	c := New(ts.URL)
	c.ReleaseBase = ts.URL // 覆盖 ReleaseBase（测试用同一假服务端）
	sums, err := c.Checksums(context.Background(), "v1.2.3")
	if err != nil {
		t.Fatalf("Checksums: %v", err)
	}
	if gotPath != "/download/v1.2.3/checksums.txt" {
		t.Errorf("请求路径 = %q", gotPath)
	}
	if sums["sproxy_v1.2.3_linux_amd64.tar.gz"] != "abc123" {
		t.Errorf("解析结果不符: %v", sums)
	}

	// 非 200 ⇒ 报错（不得返回空 map 当成功）。
	ts2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer ts2.Close()
	c2 := New(ts2.URL)
	c2.ReleaseBase = ts2.URL
	if _, cerr := c2.Checksums(context.Background(), "v1.2.3"); cerr == nil {
		t.Error("非 200 应报错")
	}
}

// TestGetRelease_BadPayloadAndStatus 锁定 getRelease 的两条失败分支：
// 响应体不是 JSON ⇒ 解析错误；HTTP 500 ⇒ 明确状态错误（不返回空 Release）。
func TestGetRelease_BadPayloadAndStatus(t *testing.T) {
	t.Parallel()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad-json":
			_, _ = io.WriteString(w, "{not-json")
		default:
			http.Error(w, "boom", http.StatusInternalServerError)
		}
	}))
	defer ts.Close()
	c := New(ts.URL)

	if _, err := c.getRelease(context.Background(), ts.URL+"/bad-json"); err == nil || !strings.Contains(err.Error(), "解析") {
		t.Errorf("畸形 JSON 应报解析错误，got %v", err)
	}
	if _, err := c.getRelease(context.Background(), ts.URL+"/boom"); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Errorf("HTTP 500 应报状态错误，got %v", err)
	}
}

// TestExtractBinaryFromFile 锁定从归档**文件**解包（CLI 接线用）：
// 成功路径提取出目标二进制；文件不存在 ⇒ 报错。
func TestExtractBinaryFromFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	archive := filepath.Join(dir, "a.tar.gz")
	if err := os.WriteFile(archive, makeTarGz(t, map[string]string{"sclient": "bin-data"}), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	dest := filepath.Join(dir, "sclient-out")
	if err := ExtractBinaryFromFile(archive, "linux", dest); err != nil {
		t.Fatalf("ExtractBinaryFromFile: %v", err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "bin-data" {
		t.Fatalf("解包内容 = %q / %v", got, err)
	}
	if err := ExtractBinaryFromFile(filepath.Join(dir, "missing.tar.gz"), "linux", dest); err == nil {
		t.Error("归档文件不存在应报错")
	}
}

// TestExtractBinary_TarGzFailureBranches 锁定 tar.gz 提取的失败态：
// 坏 gzip / 无 sclient 条目 / 目标条目是符号链接 / 目标条目是目录。
func TestExtractBinary_TarGzFailureBranches(t *testing.T) {
	t.Parallel()
	dest := filepath.Join(t.TempDir(), "out")

	// ① 不是合法 gzip。
	if err := ExtractBinary(bytes.NewReader([]byte("not gzip")), "linux", dest); err == nil {
		t.Error("坏 gzip 应报错")
	}
	// ② 归档内无 sclient ⇒ ErrPlatformNoAsset。
	if err := ExtractBinary(bytes.NewReader(makeTarGz(t, map[string]string{"other": "x"})), "linux", dest); !errors.Is(err, ErrPlatformNoAsset) {
		t.Errorf("无 sclient 应 ErrPlatformNoAsset，got %v", err)
	}

	// ③ 目标条目是符号链接 ⇒ 拒绝。
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{Name: "sclient", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd", Mode: 0o777}); err != nil {
		t.Fatalf("WriteHeader symlink: %v", err)
	}
	_ = tw.Close()
	_ = gw.Close()
	if err := ExtractBinary(bytes.NewReader(buf.Bytes()), "linux", dest); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Errorf("符号链接条目应被拒绝，got %v", err)
	}

	// ④ 目标条目是目录（非普通文件）⇒ 拒绝。
	buf.Reset()
	gw = gzip.NewWriter(&buf)
	tw = tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{Name: "sclient", Typeflag: tar.TypeDir, Mode: 0o755}); err != nil {
		t.Fatalf("WriteHeader dir: %v", err)
	}
	_ = tw.Close()
	_ = gw.Close()
	if err := ExtractBinary(bytes.NewReader(buf.Bytes()), "linux", dest); err == nil || !strings.Contains(err.Error(), "类型非法") {
		t.Errorf("非普通文件条目应被拒绝，got %v", err)
	}
}

// TestExtractBinary_ZipFailureBranches 锁定 zip 提取的失败态：坏 zip / 无 sclient.exe。
func TestExtractBinary_ZipFailureBranches(t *testing.T) {
	t.Parallel()
	dest := filepath.Join(t.TempDir(), "out.exe")

	if err := ExtractBinary(bytes.NewReader([]byte("not a zip")), "windows", dest); err == nil {
		t.Error("坏 zip 应报错")
	}
	// 合法 zip 但无 sclient.exe ⇒ ErrPlatformNoAsset。
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, werr := zw.Create("other.exe")
	if werr != nil {
		t.Fatalf("zip create: %v", werr)
	}
	_, _ = w.Write([]byte("x"))
	if cerr := zw.Close(); cerr != nil {
		t.Fatalf("zip close: %v", cerr)
	}
	if err := ExtractBinary(bytes.NewReader(buf.Bytes()), "windows", dest); !errors.Is(err, ErrPlatformNoAsset) {
		t.Errorf("zip 无 sclient.exe 应 ErrPlatformNoAsset，got %v", err)
	}
}

// TestWriteExtracted_FailureBranches 锁定解包落盘的失败态：
// 目标目录不存在（CreateTemp 失败）⇒ 报错；读流失败 ⇒ 报错。
func TestWriteExtracted_FailureBranches(t *testing.T) {
	t.Parallel()
	// ① 目标目录不存在。
	missing := filepath.Join(t.TempDir(), "no-such-dir", "sclient")
	if err := writeExtracted(strings.NewReader("x"), missing); err == nil {
		t.Error("目标目录不存在应报错")
	}
	// ② 读流失败。
	dest := filepath.Join(t.TempDir(), "sclient")
	boom := errors.New("copy boom")
	if err := writeExtracted(badReader{err: boom}, dest); err == nil || !errors.Is(err, boom) {
		t.Errorf("读流失败应报错，got %v", err)
	}
	if _, serr := os.Stat(dest); !os.IsNotExist(serr) {
		t.Errorf("失败后不得留下目标文件: %v", serr)
	}
}

// TestSwapBinary_DirectOverwrite 锁定 SwapBinary 的**直接覆盖**成功路径（此前 0 覆盖）：
// 临时文件 rename 到目标（原子替换旧二进制），临时文件随后不再存在。
func TestSwapBinary_DirectOverwrite(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "sclient")
	if err := os.WriteFile(target, []byte("old-binary"), 0o755); err != nil {
		t.Fatalf("WriteFile target: %v", err)
	}
	tmp := filepath.Join(dir, "new-binary")
	if err := os.WriteFile(tmp, []byte("new-binary"), 0o644); err != nil {
		t.Fatalf("WriteFile tmp: %v", err)
	}
	if err := SwapBinary(tmp, target); err != nil {
		t.Fatalf("SwapBinary: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "new-binary" {
		t.Fatalf("替换后内容 = %q / %v", got, err)
	}
	if _, serr := os.Stat(tmp); !os.IsNotExist(serr) {
		t.Errorf("替换后临时文件应被移走: %v", serr)
	}
	// 升级锁必须已释放（否则下次升级永远「另一升级正在进行中」）。
	if _, lerr := os.Stat(target + ".upgrade.lock"); !os.IsNotExist(lerr) {
		t.Errorf("升级锁未释放: %v", lerr)
	}
}
