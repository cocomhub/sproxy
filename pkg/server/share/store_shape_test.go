// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package share

import (
	"encoding/json"
	"reflect"
	"testing"
)

// store_shape_test.go 守 `Link` ↔ `LinkPersist` 这对**同字段、不同 JSON 暴露面**的类型。
//
// 为什么不能合并成一个类型（2026-12-09 复评）：两者字段集完全相同，但
// `TenantID` / `Rel` 在**公开 JSON** 里必须是 `json:"-"`（不能泄露租户与域内路径），
// 而落盘必须携带它们。Go 的 json tag 只能属于字段定义本身 ⇒ 无法用别名/嵌入表达
// 「同字段、不同序列化」，故保留两份 + 本守卫。
//
// 守卫两条（这正是「新增字段时最容易漏」的地方）：
//  1. 字段**名 + 类型 + 顺序**逐项一致（加字段漏改一处即红，不会再静默丢）；
//  2. 双向转换 `ToPersist` / `toLink` 逐字段往返无损（含 TenantID/Rel）。
func TestLinkPersist_FieldParity(t *testing.T) {
	t.Parallel()
	lt := reflect.TypeFor[Link]()
	pt := reflect.TypeFor[LinkPersist]()
	if lt.NumField() != pt.NumField() {
		t.Fatalf("字段数漂移：Link=%d LinkPersist=%d（新增字段请两处同时加）", lt.NumField(), pt.NumField())
	}
	for i := range lt.NumField() {
		lf, pf := lt.Field(i), pt.Field(i)
		if lf.Name != pf.Name || lf.Type != pf.Type {
			t.Fatalf("第 %d 个字段漂移：Link=%s(%s) LinkPersist=%s(%s)",
				i, lf.Name, lf.Type, pf.Name, pf.Type)
		}
	}
}

// TestLinkPersist_RoundTripAndJSONExposure 断言：往返无损 + 暴露面差异（公开隐藏租户/rel，落盘携带）。
func TestLinkPersist_RoundTripAndJSONExposure(t *testing.T) {
	t.Parallel()
	l := &Link{
		Token: "t1", Filename: "a.txt", TenantID: "tenant-a", Rel: "user/a.txt",
		Volume: "v1", Owner: "o1", MaxDownloads: 3, Downloads: 1, OneTime: true,
		ReadOnly: true, WatermarkSeed: "seed", PasswordHash: "hash",
	}
	p := l.ToPersist()
	if !reflect.DeepEqual(l, p.toLink()) {
		t.Fatalf("往返丢失字段：\nLink=%+v\n回=%+v", l, p.toLink())
	}

	pub, err := json.Marshal(l)
	if err != nil {
		t.Fatalf("marshal Link: %v", err)
	}
	var pubMap map[string]any
	if uerr := json.Unmarshal(pub, &pubMap); uerr != nil {
		t.Fatalf("unmarshal: %v", uerr)
	}
	for _, k := range []string{"tenant_id", "rel"} {
		if _, ok := pubMap[k]; ok {
			t.Fatalf("公开 JSON 不得包含 %q（会泄露租户/域内路径）：%s", k, pub)
		}
	}

	persisted, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal LinkPersist: %v", err)
	}
	var perMap map[string]any
	if uerr := json.Unmarshal(persisted, &perMap); uerr != nil {
		t.Fatalf("unmarshal: %v", uerr)
	}
	if perMap["tenant_id"] != "tenant-a" || perMap["rel"] != "user/a.txt" {
		t.Fatalf("落盘 JSON 必须携带 tenant_id/rel：%s", persisted)
	}
}
