// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package notify

// notify_test.go 验证通知中心框架（roadmap P0 通知中心）：
//  1. 规则路由：action glob（* / upload / delete）→ channels 命中。
//  2. 去抖：同 action+object 在窗口内只发一次；窗口外恢复（再触发再发）。
//  3. 历史：记录成功/失败 + 去抖跳过的条目（有界 200）。
//  4. 重试：渠道失败 → 指数退避重试 3 次后失败进历史。
//  5. wecom/serverchan 渠道：真实 HTTP POST（httptest mock 校验载荷）。
