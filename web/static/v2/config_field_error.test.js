// Copyright (c) 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// config_field_error.test.js：配置保存的校验错误必须**关联到出错的输入框**。
//
// 缺陷背景（2026-12-10 真实浏览器实测）：非法值只在页面横幅里说一句
// 「存储上限：必须是纯字节数」，输入框既没有 `aria-invalid` 也没有 `aria-describedby`、
// 焦点也没移过去 ⇒ 读屏用户不知道哪一栏错了，键盘用户还得自己找。

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const src = fs.readFileSync(path.join(__dirname, 'config-console.js'), 'utf8');

test('collect 失败时返回出错的字段 id', () => {
  const m = src.slice(src.indexOf('function collect()'), src.indexOf('function clearFieldMarks'));
  const fields = [...m.matchAll(/field: '([^']+)'/g)].map((x) => x[1]);
  for (const id of ['v2-cfg-max-storage', 'v2-cfg-max-upload', 'v2-cfg-max-meta', 'v2-cfg-rl-req']) {
    assert.ok(fields.includes(id), `collect 缺 field: ${id}（否则无法把错误关联到输入框）`);
  }
});

test('save 失败时标记 aria-invalid + aria-describedby 并聚焦该字段', () => {
  assert.match(src, /function markFieldError\(id\)/);
  assert.match(src, /n\.setAttribute\('aria-invalid', 'true'\)/);
  assert.match(src, /n\.setAttribute\('aria-describedby', 'v2-cfg-state'\)/);
  assert.match(src, /if \(n\.focus\) \{ n\.focus\(\); \}/);
  // save 里必须先清旧标记再标新的（否则上一次的错误会残留）。
  const i = src.indexOf('var collected = collect();');
  const seg = src.slice(i, i + 400);
  assert.match(seg, /clearFieldMarks\(\);/);
  assert.match(seg, /markFieldError\(collected\.field\)/);
});

test('再次保存成功路径会清掉旧的字段标记', () => {
  assert.match(src, /if \(!collected\.ok\) \{[\s\S]*?return;[\s\S]*?\}\n    clearFieldMarks\(\);/);
});
