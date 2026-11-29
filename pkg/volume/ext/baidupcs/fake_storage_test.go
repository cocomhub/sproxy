// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package baidupcs

import (
	"context"
	"crypto/md5" //nolint:gosec // 测试夹具
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"strconv"

	"strings"
	"sync"
	"time"

	bdlib "github.com/qjfoidnh/BaiduPCS-Go/baidupcs"

	syncpkg "github.com/cocomhub/sproxy/pkg/sync"
)

// fakeStorage 是内存版 Storage（实现 Put/Get/Stat/List/Delete/Copy/Move/Exists +
// DirectURL/GetRange 可选接口），供 StorageFS 适配层测试驱动（不依赖真实网盘）。
// dlinkBase 非空时模拟「有直链会话」（httptest.Server 注入）；空 = 无会话（DirectURL
// ok=false，Range 不可用）——模拟 binary-only 模式。
type fakeStorage struct {
	mu        sync.Mutex
	files     map[string]fakeFile // key → 内容
	dirs      map[string]struct{} // 目录标记
	dlinkBase string              // 直链 base（httptest.Server 地址）；空 = 无会话
	// putErr 非 nil 时 Put/PutFromStagedPath 返回该错误（覆盖上传失败收口路径）。
	putErr error
}

type fakeFile struct {
	data  []byte
	mtime time.Time
}

func newFakeStorage() *fakeStorage {
	return &fakeStorage{
		files: map[string]fakeFile{},
		dirs:  map[string]struct{}{},
	}
}

func (f *fakeStorage) Put(ctx context.Context, key string, r io.Reader) (*ObjectMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	f.files[key] = fakeFile{data: data, mtime: time.Now()}
	// 父目录标记（目录语义：key 的父路径隐式建目录）。
	f.markDirs(key)
	return &ObjectMeta{Key: key, Size: int64(len(data)), ModTime: time.Now()}, nil
}

// PutFromStagedPath 复用已暂存文件（fake：读该文件入内存，**不删/不改**调用方文件）。
// hints 忽略（fake 无性能语义；签名对齐 StorageAPI）。
// PutDeferred 只上传不校验（批量延迟校验路径；fake 里与 PutFromStagedPath 等价）。
func (f *fakeStorage) PutDeferred(_ context.Context, key, stagedPath string, size int64, hints *PutHints) error {
	_, err := f.PutFromStagedPath(context.Background(), key, stagedPath, size, hints)
	return err
}

// VerifyMany 批量校验（fake：按内存内容重算 md5 比对）。
func (f *fakeStorage) VerifyMany(_ context.Context, items []syncpkg.VerifyItem) []syncpkg.VerifyResult {
	out := make([]syncpkg.VerifyResult, len(items))
	for i, it := range items {
		res := syncpkg.VerifyResult{Item: it}
		ff, ok := f.files[it.Key]
		if !ok {
			res.State = syncpkg.VerifyInvisible
			res.Reason = "not found"
			out[i] = res
			continue
		}
		sum := md5.Sum(ff.data) //nolint:gosec // 测试夹具
		res.RemoteETag = hex.EncodeToString(sum[:])
		res.RemoteSize = int64(len(ff.data))
		if it.MD5 != "" && !strings.EqualFold(res.RemoteETag, it.MD5) {
			res.State = syncpkg.VerifyMismatch
			res.Reason = "md5 mismatch"
			out[i] = res
			continue
		}
		res.State = syncpkg.VerifyOK
		out[i] = res
	}
	return out
}

func (f *fakeStorage) PutFromStagedPath(_ context.Context, key, stagedPath string, size int64, hints *PutHints) (*ObjectMeta, error) {
	f.mu.Lock()
	putErr := f.putErr
	f.mu.Unlock()
	if putErr != nil {
		return nil, putErr
	}
	data, err := os.ReadFile(stagedPath)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[key] = fakeFile{data: data, mtime: time.Now()}
	f.markDirs(key)
	return &ObjectMeta{Key: key, Size: int64(len(data)), ModTime: time.Now()}, nil
}

// markDirs 为 key 的所有父路径建目录标记。
func (f *fakeStorage) markDirs(key string) {
	dir := path.Dir(strings.TrimSuffix(key, "/"))
	for dir != "/" && dir != "." && dir != "" {
		f.dirs[dir] = struct{}{}
		dir = path.Dir(dir)
	}
	f.dirs["/"] = struct{}{}
}

func (f *fakeStorage) Get(ctx context.Context, key string) (io.ReadCloser, *ObjectMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ff, ok := f.files[key]
	if !ok {
		return nil, nil, ErrNotFound
	}
	return io.NopCloser(strings.NewReader(string(ff.data))), &ObjectMeta{Key: key, Size: int64(len(ff.data))}, nil
}

func (f *fakeStorage) Stat(ctx context.Context, key string) (*ObjectMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// 目录优先（fake dirs 标记）。
	if _, isDir := f.dirs[key]; isDir {
		return &ObjectMeta{Key: key, IsDir: true}, nil
	}
	ff, ok := f.files[key]
	if !ok {
		return nil, ErrNotFound
	}
	return &ObjectMeta{Key: key, Size: int64(len(ff.data)), ModTime: ff.mtime}, nil
}

func (f *fakeStorage) Exists(ctx context.Context, key string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.files[key]
	return ok, nil
}

func (f *fakeStorage) List(ctx context.Context, prefix string) ([]ObjectMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	base := strings.TrimSuffix(prefix, "/")
	if base != "" {
		base += "/"
	}
	out := make([]ObjectMeta, 0)
	seen := make(map[string]bool)
	// 文件（单层：prefix 下的直接子项，key 为完整相对路径）
	for k := range f.files {
		rel, ok := strings.CutPrefix(k, base)
		if !ok || rel == "" || strings.Contains(rel, "/") {
			continue
		}
		if seen[rel] {
			continue
		}
		seen[rel] = true
		out = append(out, ObjectMeta{Key: k, Size: int64(len(f.files[k].data)), ModTime: f.files[k].mtime})
	}
	// 子目录条目（dirs 标记）：单层子目录，key 为完整相对路径
	for d := range f.dirs {
		if d == "/" {
			continue
		}
		rel, ok := strings.CutPrefix(d, base)
		if !ok || rel == "" || strings.Contains(rel, "/") {
			continue
		}
		if seen[rel] {
			continue
		}
		seen[rel] = true
		out = append(out, ObjectMeta{Key: d, IsDir: true})
	}
	return out, nil
}

func (f *fakeStorage) Delete(ctx context.Context, key string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, key)
	return nil
}

func (f *fakeStorage) Copy(ctx context.Context, srcKey, dstKey string) (*ObjectMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ff, ok := f.files[srcKey]
	if !ok {
		return nil, ErrNotFound
	}
	f.files[dstKey] = ff
	return &ObjectMeta{Key: dstKey, Size: int64(len(ff.data))}, nil
}

func (f *fakeStorage) Move(ctx context.Context, srcKey, dstKey string) (*ObjectMeta, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ff, ok := f.files[srcKey]
	if !ok {
		return nil, ErrNotFound
	}
	f.files[dstKey] = ff
	delete(f.files, srcKey)
	return &ObjectMeta{Key: dstKey, Size: int64(len(ff.data))}, nil
}

// DirectURL 实现 directURLer（fake 版）：返回 key 的「直链」——真实请求会打到
// dlinkBase（httptest.Server 注入）。ok=false 于 dlinkBase 空（模拟无会话/二进制-only）。
func (f *fakeStorage) DirectURL(ctx context.Context, key string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dlinkBase == "" {
		return "", false, nil
	}
	if _, ok := f.files[key]; !ok {
		return "", true, ErrNotFound
	}
	return f.dlinkBase + "/" + key, true, nil
}

// GetRange 实现 rangeGetter（fake 版）：对直链发 Range GET，返回区间流。
func (f *fakeStorage) GetRange(ctx context.Context, key string, offset, size int64) (io.ReadCloser, error) {
	f.mu.Lock()
	_, ok := f.files[key]
	base := f.dlinkBase
	f.mu.Unlock()
	if !ok {
		return nil, ErrNotFound
	}
	if size == 0 {
		// 与真实实现同契约（size==0 = 空区间且不发请求）。
		return syncpkg.EmptyRangeReader(), nil
	}
	if base == "" {
		return nil, fmt.Errorf("baidupcs: fake storage 无直链（模拟无会话）")
	}
	req, rerr := http.NewRequestWithContext(ctx, http.MethodGet, base+"/"+key, nil)
	if rerr != nil {
		return nil, rerr
	}
	req.Header.Set("User-Agent", bdlib.NetdiskUA)
	req.Header.Set("Range", "bytes="+strconv.FormatInt(offset, 10)+"-"+strconv.FormatInt(offset+size-1, 10))
	resp, derr := http.DefaultClient.Do(req)
	if derr != nil {
		return nil, derr
	}
	// 与真实实现**共用**同一响应校验（长度契约/钳制判据不再各写一份 ⇒ 杜绝替身漂移）。
	return validateRangeResponse(resp, key, offset, size, nil)
}
