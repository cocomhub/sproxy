// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"

	"github.com/cocomhub/sproxy/pkg/server/databackup"
)

// loadArchiveKey 读取 32B 原始归档加密密钥（空路径 ⇒ nil）。Unix 下要求文件权限不向组/其他开放。
func loadArchiveKey(path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("读取加密密钥文件 %q 失败: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("加密密钥文件必须是普通文件: %s", path)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("加密密钥文件 %s 权限过宽（要求 0600）", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("读取加密密钥文件 %q 失败: %w", path, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil {
		return nil, fmt.Errorf("读取加密密钥文件 %q 失败: %w", path, err)
	}
	if len(data) != 32 {
		return nil, errors.New("加密密钥文件必须是 32 字节原始 AES-256 密钥（不做 KDF）")
	}
	return data, nil
}

type archiveReadCloser struct {
	io.Reader
	closer io.Closer
}

func (a *archiveReadCloser) Close() error { return a.closer.Close() }

func openArchiveForRead(path string, key []byte) (io.ReadCloser, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("打开归档 %q 失败: %w", path, err)
	}
	rd, err := databackup.OpenArchiveReader(f, key)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &archiveReadCloser{Reader: rd, closer: f}, nil
}
