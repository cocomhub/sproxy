// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sync

// api_probes_test.go 覆盖 pkg/sync 的**能力探针 / ctx 传参 helper / 展示辅助**（多数此前 0 覆盖）：
// 它们都是纯函数或一行类型断言，但错了会静默降级能力（Assert* 恒 false ⇒ 消费方走回落/503）
// 或丢调用参数（更新模式/随上传 extra 悄悄退回默认）。

import (
	"context"
	"testing"
)

// TestAssertOptionalCapabilities 锁定四个 Assert* 探针的三态：nil 入参 / 无能力实现 / 有实现。
// 判据：nil 入参必须 (nil,false)（不得 panic）；无能力 ⇒ ok=false（调用方据此回落）；
// 有能力 ⇒ 返回同一实现。
func TestAssertOptionalCapabilities(t *testing.T) {
	t.Parallel()
	plain := &fakePlainFS{}

	// 无能力实现 ⇒ 全部 ok=false。
	if ti, ok := AssertTreeInspector(plain); ti != nil || ok {
		t.Errorf("AssertTreeInspector(plain) 应为 (nil,false)，got %v/%v", ti, ok)
	}
	if si, ok := AssertStorageInspector(plain); si != nil || ok {
		t.Errorf("AssertStorageInspector(plain) 应为 (nil,false)，got %v/%v", si, ok)
	}
	if au := AssertMetaAuditor(plain); au != nil {
		t.Errorf("AssertMetaAuditor(plain) 应为 nil，got %v", au)
	}
	if oa := AssertOrphanAuditor(plain); oa != nil {
		t.Errorf("AssertOrphanAuditor(plain) 应为 nil，got %v", oa)
	}
	if a := AssertMetaAuditor(nil); a != nil {
		t.Errorf("AssertMetaAuditor(nil) 应为 nil，got %v", a)
	}
	if o := AssertOrphanAuditor(nil); o != nil {
		t.Errorf("AssertOrphanAuditor(nil) 应为 nil，got %v", o)
	}
	if mu, ok := AssertMetaExtraUpdater(nil); mu != nil || ok {
		t.Errorf("AssertMetaExtraUpdater(nil) 应为 (nil,false)，got %v/%v", mu, ok)
	}

	// 有能力实现 ⇒ 识别并返回非 nil（allCapsFSX 实现审计/审查能力，metaFS 实现 meta 旁路）。
	var allCaps FS = allCapsFSX{}
	if tree, ok := AssertTreeInspector(allCaps); !ok || tree == nil {
		t.Errorf("AssertTreeInspector 应识别 TraceTree 实现，got %v/%v", tree, ok)
	}
	if st, ok2 := AssertStorageInspector(allCaps); !ok2 || st == nil {
		t.Errorf("AssertStorageInspector 应识别 Trace/Explain 实现，got %v/%v", st, ok2)
	}
	if au := AssertMetaAuditor(allCaps); au == nil {
		t.Error("AssertMetaAuditor 应识别 AuditMeta 实现")
	}
	if oa := AssertOrphanAuditor(allCaps); oa == nil {
		t.Error("AssertOrphanAuditor 应识别 OrphanChunks 实现")
	}
	var metaCaps FS = metaFS{}
	if mu, ok5 := AssertMetaExtraUpdater(metaCaps); !ok5 || mu == nil {
		t.Errorf("AssertMetaExtraUpdater 应识别 UpdateMetaExtra 实现，got %v/%v", mu, ok5)
	}
	// 反向：metaFS 不实现审计能力 ⇒ 探测结果必须为 nil（能力探测不得张冠李戴）。
	if AssertMetaAuditor(metaCaps) != nil {
		t.Error("metaFS 不应被判为 MetaAuditor")
	}
}

// TestMetaUpdateModeCtx 锁定 ctx 传参 helper：未携带 / 空值 ⇒ 默认 merge（新增而非覆盖）；
// 已携带 ⇒ 原样返回；未知类型值 ⇒ 回落 merge（不 panic、不返回空串）。
func TestMetaUpdateModeCtx(t *testing.T) {
	t.Parallel()
	if got := MetaUpdateModeFrom(context.Background()); got != MetaUpdateMerge {
		t.Fatalf("未携带应默认 merge，got %q", got)
	}
	for _, mode := range []MetaUpdateMode{MetaUpdateMerge, MetaUpdateReplace, MetaUpdateDelete} {
		ctx := WithMetaUpdateMode(context.Background(), mode)
		if got := MetaUpdateModeFrom(ctx); got != mode {
			t.Errorf("携带 %q 应读回同值，got %q", mode, got)
		}
	}
	// 空串 ⇒ 归一成默认 merge。
	if got := MetaUpdateModeFrom(WithMetaUpdateMode(context.Background(), "")); got != MetaUpdateMerge {
		t.Errorf("空模式应归一 merge，got %q", got)
	}
	// 错误类型的 ctx 值 ⇒ 回落 merge（不得返回空串让调用方误判成 replace/delete）。
	bad := context.WithValue(context.Background(), metaUpdateModeKey{}, 42)
	if got := MetaUpdateModeFrom(bad); got != MetaUpdateMerge {
		t.Errorf("非 MetaUpdateMode 值应回落 merge，got %q", got)
	}
}

// TestUploadMetaExtraCtx 锁定随上传 extra 的 ctx 传参 helper：
// 空/nil ⇒ 不改动 ctx（调用方零回归）；非空 ⇒ 读回同一 map。
func TestUploadMetaExtraCtx(t *testing.T) {
	t.Parallel()
	base := context.Background()
	if got := UploadMetaExtraFrom(base); got != nil {
		t.Fatalf("未携带应为 nil，got %v", got)
	}
	// 空 map 不得入 ctx（返回原 ctx，避免给热路径多分配一层）。
	ctxEmpty := WithUploadMetaExtra(base, map[string]any{})
	if ctxEmpty != base {
		t.Error("空 extra 不应改动 ctx")
	}
	if got := UploadMetaExtraFrom(WithUploadMetaExtra(base, nil)); got != nil {
		t.Fatalf("nil extra 应读回 nil，got %v", got)
	}
	extra := map[string]any{"code": "X"}
	ctx := WithUploadMetaExtra(base, extra)
	got := UploadMetaExtraFrom(ctx)
	if len(got) != 1 || got["code"] != "X" {
		t.Fatalf("应读回同一 extra，got %v", got)
	}
}

// TestPathTrace_DirID 锁定展示辅助：无容器 ⇒ 空串；有容器 ⇒ 取**叶容器**的 dir_id。
func TestPathTrace_DirID(t *testing.T) {
	t.Parallel()
	empty := &PathTrace{}
	if got := empty.DirID(); got != "" {
		t.Fatalf("无容器应空串，got %q", got)
	}
	tr := &PathTrace{Containers: []ContainerRef{
		{RealPath: "root", DirID: "d-root"},
		{RealPath: "root/k1", DirID: "d-leaf"},
	}}
	if got := tr.DirID(); got != "d-leaf" {
		t.Fatalf("应取叶容器 dir_id，got %q", got)
	}
}
