// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package volumesettings

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/cocomhub/sproxy/pkg/volume/registry"
)

type memSettingsStore struct{ m map[string]memSetting }

type memSetting struct {
	raw json.RawMessage
	ver int64
}

func (s *memSettingsStore) Load(_ context.Context, key string) (json.RawMessage, int64, error) {
	v, ok := s.m[key]
	if !ok {
		return nil, 0, nil
	}
	return v.raw, v.ver, nil
}

func (s *memSettingsStore) Save(_ context.Context, key string, payload json.RawMessage, expectedVersion int64) (int64, error) {
	cur := s.m[key]
	if cur.ver != expectedVersion {
		return 0, registry.ErrSettingsVersionConflict
	}
	if expectedVersion == 0 && cur.ver != 0 {
		return 0, registry.ErrSettingsVersionConflict
	}
	nv := cur.ver + 1
	s.m[key] = memSetting{raw: append(json.RawMessage(nil), payload...), ver: nv}
	return nv, nil
}

func (s *memSettingsStore) Delete(_ context.Context, key string) error {
	delete(s.m, key)
	return nil
}

// TestOwnerScopedSettingsStore_IsolatesSameNamedUserVolumes 锁用户维度设置隔离：不同 owner
// 同名用户卷的 block_policy 等配置互不覆盖；同时兼容旧按名键读取（version 返回 0）。
func TestOwnerScopedSettingsStore_IsolatesSameNamedUserVolumes(t *testing.T) {
	t.Parallel()
	base := &memSettingsStore{m: map[string]memSetting{}}
	alice := ownerScopedSettingsStore{inner: base, scope: "alice"}
	bob := ownerScopedSettingsStore{inner: base, scope: "bob"}
	ctx := context.Background()
	pA := json.RawMessage(`{"rules":[{"path_regex":"^a/"}]}`)
	pB := json.RawMessage(`{"rules":[{"path_regex":"^b/"}]}`)
	if _, err := alice.Save(ctx, "shared", pA, 0); err != nil {
		t.Fatalf("alice save: %v", err)
	}
	if _, err := bob.Save(ctx, "shared", pB, 0); err != nil {
		t.Fatalf("bob save: %v", err)
	}
	gotA, verA, errA := alice.Load(ctx, "shared")
	gotB, verB, errB := bob.Load(ctx, "shared")
	if errA != nil || errB != nil || string(gotA) != string(pA) || string(gotB) != string(pB) || verA != 1 || verB != 1 {
		t.Fatalf("同名卷设置串扰: alice=%s/%d/%v bob=%s/%d/%v", gotA, verA, errA, gotB, verB, errB)
	}
	// CAS 冲突隔离：alice 以旧版本写自己的 key 不能覆盖 bob，也不能用 bob 的版本。
	if _, err := alice.Save(ctx, "shared", json.RawMessage(`{}`), 9); !errors.Is(err, registry.ErrSettingsVersionConflict) {
		t.Fatalf("CAS 冲突应返回 ErrSettingsVersionConflict，got %v", err)
	}
	// 旧按名键回落：carol 的 shared 在 base 旧键上有值 ⇒ load 可读（version=0 以便写 scoped）。
	if _, err := base.Save(ctx, "shared", pA, 0); err != nil {
		t.Fatalf("legacy seed: %v", err)
	}
	carol := ownerScopedSettingsStore{inner: base, scope: "carol"}
	raw, ver, lerr := carol.Load(ctx, "shared")
	if lerr != nil || ver != 0 || string(raw) != string(pA) {
		t.Fatalf("legacy 回落失败: raw=%s ver=%d err=%v", raw, ver, lerr)
	}
	if InjectKeyFor("alice", "shared", nil) == InjectKeyFor("bob", "shared", nil) {
		t.Fatal("InjectKeyFor 必须包含 owner（不同 owner 同名卷注入缓存互不覆盖）")
	}
	// Delete 只清本人 scoped 键（另清旧按名键），不影响他人同名卷。
	if err := alice.Delete(ctx, "shared"); err != nil {
		t.Fatalf("alice delete: %v", err)
	}
	if raw, _, err := alice.Load(ctx, "shared"); err != nil || raw != nil {
		t.Fatalf("alice 删除后应无记录: raw=%s err=%v", raw, err)
	}
	if raw, _, err := bob.Load(ctx, "shared"); err != nil || string(raw) != string(pB) {
		t.Fatalf("alice 删除不得影响 bob: raw=%s err=%v", raw, err)
	}
}
