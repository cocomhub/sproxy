// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"testing"
	"time"

	"github.com/cocomhub/sproxy/pkg/storage"
	"github.com/cocomhub/sproxy/pkg/testutil"
)

func sealLegacyShare(t *testing.T, fx legacyFixture, token string) {
	t.Helper()
	if err := fx.root.SetSeals([]storage.SealRule{{
		Path: fx.rel + "/" + token + ".json", Wrapper: "w", Mode: storage.SealReadable,
	}}); err != nil {
		t.Fatalf("SetSeals: %v", err)
	}
}

// TestStateBackedStore_ConsumeLegacyOneTimeDeleteFailureFailsClosed 旧 meta 一次性分享删除失败
// （封印/写禁）必须 fail-closed 返回 nil，不得授权后让同一链接可再次消费。
func TestStateBackedStore_ConsumeLegacyOneTimeDeleteFailureFailsClosed(t *testing.T) {
	t.Parallel()
	fx := newLegacyFixture(t)
	link := &Link{Token: "12121212121212121212121212121212", ExpiresAt: time.Now().Add(time.Hour), OneTime: true}
	fx.write(t, link)
	sealLegacyShare(t, fx, link.Token)
	s := NewStateBackedStore(newFakeState(), fx.root, fx.rel, testutil.DiscardLogger())
	if got := s.Consume(link.Token); got != nil {
		t.Fatalf("一次性旧分享删除失败必须 fail-closed，got %+v", got)
	}
	fx.mustExist(t, link.Token)
}

// TestStateBackedStore_RevokeLegacyDeleteFailureReportsError 撤销时旧 meta 文件删除失败必须
// 报错（不得删除 StateStore 后返回成功，却让旧文件经双读回退继续可访问）。
func TestStateBackedStore_RevokeLegacyDeleteFailureReportsError(t *testing.T) {
	t.Parallel()
	fx := newLegacyFixture(t)
	link := &Link{Token: "13131313131313131313131313131313", Owner: "ak-1", ExpiresAt: time.Now().Add(time.Hour)}
	fx.write(t, link)
	sealLegacyShare(t, fx, link.Token)
	f := newFakeState()
	seedStateLink(t, f, link)
	s := NewStateBackedStore(f, fx.root, fx.rel, testutil.DiscardLogger())
	if err := s.Revoke(link.Token, "ak-1"); err == nil {
		t.Fatal("旧 meta 删除失败时 Revoke 必须报错")
	}
	fx.mustExist(t, link.Token)
	if loadStateLink(t, f, link.Token) == nil {
		t.Fatal("旧 meta 删除失败时不得先删 StateStore 条目（否则回退旧文件复活）")
	}
}
