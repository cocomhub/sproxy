// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package s3

// s3_fs_core_ops_test.go 用**最小 S3 HTTP 假端点**覆盖核心 FS 操作（此前 0 覆盖）：
// `ListDir` / `listEntryFromObject` / `Stat` / `Delete` / `MakeDir`。
//
// 为什么不用 MinIO：e2e/integration 用例需要真实容器（CI 外不可跑）。
// 这里实现 S3 的**最小子集**（ListObjectsV2 / HEAD / PUT / DELETE 的 XML 与状态码契约），
// 让核心路径在任意机器上可回归 —— 同时把这些路径与 S3 协议语义**绑定**（外部依赖纪律）。

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeS3 是内存对象存储的最小 S3 兼容端点。
type fakeS3 struct {
	mu   sync.Mutex
	objs map[string][]byte
}

func newFakeS3(t *testing.T) (*fakeS3, *S3FS) {
	t.Helper()
	f := &fakeS3{objs: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(srv.Close)
	fs, err := NewS3FS(ClientConfig{
		Endpoint:  srv.URL,
		AccessKey: "test-key",
		SecretKey: "test-secret",
		Bucket:    "test-bucket",
		Region:    "us-east-1", // 非空 ⇒ minio 跳过 getBucketLocation 探测
		UseSSL:    false,
	})
	if err != nil {
		t.Fatalf("NewS3FS: %v", err)
	}
	return f, fs
}

func (f *fakeS3) handle(w http.ResponseWriter, r *http.Request) {
	// path = /<bucket>/<key...>
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)
	key := ""
	if len(parts) > 1 {
		key = parts[1]
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	switch r.Method {
	case http.MethodGet:
		if r.URL.Query().Get("location") != "" {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(xmlLocationUSEast1))
			return
		}
		if _, ok := r.URL.Query()["list-type"]; ok {
			f.listObjects(w, r, key)
			return
		}
		data, ok := f.objs[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		_, _ = w.Write(data)
	case http.MethodHead:
		data, ok := f.objs[key]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.Header().Set("ETag", `"etag-stub"`)
		w.WriteHeader(http.StatusOK)
	case http.MethodPut:
		if src := r.Header.Get("X-Amz-Copy-Source"); src != "" {
			srcKey := strings.TrimPrefix(strings.TrimPrefix(src, "/test-bucket/"), "/")
			data, ok := f.objs[srcKey]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.objs[key] = append([]byte(nil), data...)
			_, _ = w.Write([]byte(`<CopyObjectResult><ETag>"etag-stub"</ETag></CopyObjectResult>`))
			return
		}
		buf := make([]byte, 0, 64)
		tmp := make([]byte, 512)
		for {
			n, err := r.Body.Read(tmp)
			buf = append(buf, tmp[:n]...)
			if err != nil {
				break
			}
		}
		f.objs[key] = buf
		w.WriteHeader(http.StatusOK)
		w.Header().Set("ETag", `"etag-stub"`)
	case http.MethodDelete:
		// S3 语义：删除不存在的键仍返回 204（幂等）。
		delete(f.objs, key)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// listObjects 返回 ListObjectsV2 XML：delimiter="/" 单层（Contents + CommonPrefixes）。
func (f *fakeS3) listObjects(w http.ResponseWriter, r *http.Request, _ string) {
	q := r.URL.Query()
	prefix := q.Get("prefix")
	delimiter := q.Get("delimiter")

	type objXML struct {
		Key          string `xml:"Key"`
		Size         int64  `xml:"Size"`
		LastModified string `xml:"LastModified"`
	}
	var contents []objXML
	dirs := map[string]bool{}

	keys := make([]string, 0, len(f.objs))
	for k := range f.objs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		rest := strings.TrimPrefix(k, prefix)
		if delimiter != "" {
			if i := strings.Index(rest, delimiter); i >= 0 {
				// 归入 CommonPrefixes（目录占位）。
				dirs[prefix+rest[:i+len(delimiter)]] = true
				continue
			}
		}
		contents = append(contents, objXML{Key: k, Size: int64(len(f.objs[k])),
			LastModified: time.Now().UTC().Format(time.RFC3339)})
	}

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	b.WriteString(`<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
	b.WriteString(`<Name>test-bucket</Name><Prefix>` + xmlEscape(prefix) + `</Prefix>`)
	fmt.Fprintf(&b, `<KeyCount>%d</KeyCount><MaxKeys>1000</MaxKeys><IsTruncated>false</IsTruncated>`, len(contents)+len(dirs))
	for _, c := range contents {
		fmt.Fprintf(&b, `<Contents><Key>%s</Key><Size>%d</Size><LastModified>%s</LastModified><ETag>"e"</ETag><StorageClass>STANDARD</StorageClass></Contents>`,
			xmlEscape(c.Key), c.Size, c.LastModified)
	}
	dirNames := make([]string, 0, len(dirs))
	for d := range dirs {
		dirNames = append(dirNames, d)
	}
	sort.Strings(dirNames)
	for _, d := range dirNames {
		b.WriteString(`<CommonPrefixes><Prefix>` + xmlEscape(d) + `</Prefix></CommonPrefixes>`)
	}
	b.WriteString(`</ListBucketResult>`)

	w.Header().Set("Content-Type", "application/xml")
	_, _ = w.Write([]byte(b.String()))
}

// xmlEscape 转义 XML 文本（测试夹具用；路径里可能有 & 等）。
func xmlEscape(s string) string {
	var buf strings.Builder
	_ = xml.EscapeText(&buf, []byte(s))
	return buf.String()
}

// TestS3FS_MakeDirStatDelete 锁定「建目录 = 占位对象」的往返语义：
// MakeDir 写 `key/`；Stat 能识别为目录；Delete 后 Stat 返回 (nil,nil)（sync.FS 契约）。
func TestS3FS_MakeDirStatDelete(t *testing.T) {
	t.Parallel()
	f, fs := newFakeS3(t)
	ctx := context.Background()

	if err := fs.MakeDir(ctx, "dir/sub"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if _, ok := f.objs["dir/sub/"]; !ok {
		t.Fatalf("MakeDir 必须写占位对象 key+/，got %v", keysOf(f.objs))
	}
	e, err := fs.Stat(ctx, "dir/sub")
	if err != nil || e == nil || !e.IsDir {
		t.Fatalf("Stat(dir) = %+v err=%v，want IsDir", e, err)
	}

	// 文件：写入内容后 Stat 给 Size。
	f.objs["dir/a.txt"] = []byte("hello")
	e2, err := fs.Stat(ctx, "dir/a.txt")
	if err != nil || e2 == nil || e2.IsDir || e2.Size != 5 {
		t.Fatalf("Stat(file) = %+v err=%v", e2, err)
	}

	// 删除文件 ⇒ Stat 返回 (nil,nil)（不存在不是错误）。
	if err := fs.Delete(ctx, "dir/a.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if e3, err := fs.Stat(ctx, "dir/a.txt"); e3 != nil || err != nil {
		t.Fatalf("删除后 Stat 应 (nil,nil)，got %+v err=%v", e3, err)
	}

	// 根路径恒为目录。
	if root, err := fs.Stat(ctx, ""); err != nil || root == nil || !root.IsDir {
		t.Fatalf("根 Stat 应 IsDir，got %+v err=%v", root, err)
	}
}

// TestS3FS_ListDir_DirsAndFiles 锁定 delimiter 单层列举：文件进 Contents、子目录进 CommonPrefixes，
// 且**自身目录占位被跳过**（否则列 "dir" 会看到 "dir" 自己）。
func TestS3FS_ListDir_DirsAndFiles(t *testing.T) {
	t.Parallel()
	f, fs := newFakeS3(t)
	f.objs["dir/"] = nil // 自身占位
	f.objs["dir/a.txt"] = []byte("a")
	f.objs["dir/sub/"] = nil
	f.objs["dir/sub/b.txt"] = []byte("bb")

	entries, err := fs.ListDir(context.Background(), "dir")
	if err != nil {
		t.Fatalf("ListDir: %v", err)
	}
	got := map[string]bool{}
	for _, e := range entries {
		got[e.Name] = e.IsDir
	}
	if isDir, ok := got["a.txt"]; !ok || isDir {
		t.Fatalf("应含**文件** a.txt（IsDir=false），got %v（全部 %+v）", got, entries)
	}
	if isDir, ok := got["sub"]; !ok || !isDir {
		t.Fatalf("应含目录 sub，got %v", got)
	}
	if _, ok := got["dir"]; ok {
		t.Fatalf("不得把自身目录占位列成条目，got %v", got)
	}
}

// TestS3FS_Delete_IsIdempotentOnMissing 锁定 S3 语义：删除不存在的键**不报错**
// （S3 DeleteObject 幂等返回 204；上层据此安全重试/对账）。
func TestS3FS_Delete_IsIdempotentOnMissing(t *testing.T) {
	t.Parallel()
	_, fs := newFakeS3(t)
	if err := fs.Delete(context.Background(), "nope.bin"); err != nil {
		t.Fatalf("删除不存在的键不应报错（S3 幂等），got %v", err)
	}
}

// keysOf 返回 map 键（断言失败时便于排障）。
func keysOf(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
