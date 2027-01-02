// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package uiprefs

import (
	"bytes"
	"os"
	"testing"
)

// TestStore_EncryptedRootWritesCiphertextAndRoundTrips 加密租户根上的页面配置必须以密文落盘
// （经 Root 的透明加密入口），且读回（透明解密）值一致。
func TestStore_EncryptedRootWritesCiphertextAndRoundTrips(t *testing.T) {
	t.Parallel()
	s, tnt := newStoreFixture(t, "alice")
	root := tnt.Root()
	if err := root.SetEncryption(bytes.Repeat([]byte{0x42}, 32)); err != nil {
		t.Fatalf("SetEncryption: %v", err)
	}
	if err := s.Save("alice", UIPrefs{Delete: UIDeletePrefs{
		DefaultMode: UIDeleteModeHard, SkipConfirm: true,
	}}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	abs, ok := root.Abs(uiPrefsRel)
	if !ok {
		t.Fatal("Abs 解析失败")
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if bytes.Contains(raw, []byte("default_mode")) {
		t.Fatalf("加密卷上页面配置不得明文落盘，raw=%q", raw)
	}
	got := s.Load("alice")
	if got.Delete.DefaultMode != UIDeleteModeHard || !got.Delete.SkipConfirm {
		t.Fatalf("加密卷往返后 = %+v, want hard/true", got.Delete)
	}
}

// TestStore_LoadRejectsOversizedFile 文件超过上限（即使前 64KiB 已含合法 JSON）必须回落安全默认。
func TestStore_LoadRejectsOversizedFile(t *testing.T) {
	t.Parallel()
	s, tnt := newStoreFixture(t, "bob")
	root := tnt.Root()
	if err := root.MkdirAll("meta/ui", 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	f, err := root.OpenFile(uiPrefsRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("OpenFile: %v", err)
	}
	payload := append([]byte(`{"delete":{"default_mode":"hard","skip_confirm":true}}`),
		bytes.Repeat([]byte(" "), 70<<10)...)
	if _, werr := f.Write(payload); werr != nil {
		f.Close()
		t.Fatalf("Write: %v", werr)
	}
	if cerr := f.Close(); cerr != nil {
		t.Fatalf("Close: %v", cerr)
	}
	got := s.Load("bob")
	if got.Delete.DefaultMode != UIDeleteModeSoft || got.Delete.SkipConfirm {
		t.Fatalf("超限文件必须回落安全默认，得到 %+v", got.Delete)
	}
}
