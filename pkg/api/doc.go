// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package api 是**线上契约（wire DTO）的唯一归属地**：HTTP 请求/响应体里被
// 「服务端产出 ↔ SDK 解析 ↔ JS 消费」三方共用的结构都在这里。
//
// 为什么集中成一个包（2026-12-09，替代此前并存的 meshapi / versionapi / secretsapi /
// eventsapi / chunkapi 五个小包）：
//   - **可见域收敛**：`pkg/` 是通用能力命名空间，铺开五个 `*api` 子包会让「这里有什么
//     能力」变得难读；一个 `pkg/api` 的意图自明（"凡在此包即线上契约"）。
//   - **为什么不是 `pkg/server/api/*`**：SDK（`pkg/client`）必须能 import 这些类型，而
//     `pkg/server/**` 属服务端作用域 —— SDK 依赖它即违反 R6（装配层方向），R 层门禁会拦。
//     所以共享 wire 类型只能放在**两侧都能依赖**的中性包。
//   - 服务端与 SDK 两侧都只保留 `type X = api.X` 别名（公开名不变），因此这里改名会
//     立刻体现在两侧编译期，而不是靠「漂移守卫」文本比对。
//
// 纪律：
//  1. **只放数据形状**（struct + json tag），不放方法、不放校验逻辑；
//  2. 新增域在这里加**一个文件**（如 `billing.go`），不要再开 `pkg/xxxapi`；
//  3. 每个域必须有零值/omitempty 的**逐字节形状断言**（`*_test.go`）。
package api
