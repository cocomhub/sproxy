# 21 · 写操作按钮的在途保护（连点 = 重复提交）

日期：2026-11-30 · 结论：真实缺陷（多处），已抽公共实现 + 接入 + e2e 锁定。

## 缺陷

写操作按钮**绝大多数没有**提交期间禁用：

| 症状 | 说明 |
|---|---|
| 连点「恢复版本」 | 发出多次 `POST /api/versions/restore`；后几次可能 404/409 ⇒ toast 报错，**看起来像 bug** |
| 连点「删除版本」/「撤销分享」/「踢出节点」 | 同上，且后两次会拿到「不存在」错误 |
| 慢网络 | **无任何进行中信号** ⇒ 越没反馈越连点（正反馈恶化） |

`#1405` 已解决**对话框内**的这个问题（`v2confirm` 异步期间禁用按钮），但那是对话框专属。
对话框外的大量按钮仍是裸 `addEventListener('click', ...)`。

## 修法：抽 `v2/inflight.js`

```js
btn.onclick = v2inflight.guard(btn, function () {
  return api.json('POST', ...);     // 返回 Promise 才进入保护
}, { label: '处理中…' });            // 可选：执行期间换文案
```

语义（7 例单测覆盖）：

| 行为 | 说明 |
|---|---|
| 执行期间 `disabled=true` + `aria-busy=true` | 视觉与可访问性都给信号 |
| **重复触发直接忽略** | 不只靠 DOM：程序化 `.click()` 也挡住 |
| 结束（成功/失败）恢复 | 含「原本就是 disabled 的按钮不解锁」 |
| 失败**不吞异常** | 原样 reject，由调用方决定提示 |
| 非 Promise 动作不保护 | 纯同步动作可重复（不是写请求） |

### 接入点

| 文件 | 按钮 |
|---|---|
| `files-inspector.js` | 恢复版本 / 删除版本 / 撤销分享 |
| `console.js` | 事项「确认」（标记解决） |
| `mesh-console.js` | 踢出节点（并让 `kickNode` 返回 Promise，失败原因显示在对话框内） |
| `volumes-console.js` | 删除 secret / 删除用户卷（回调返回 Promise） |

> 顺带修：`files-inspector` 的删除/撤销现在**返回** `v2confirm` 的 Promise，因此按钮从「打开确认框」
> 到「请求结束」全程禁用 —— 此前同一行的按钮可以连点弹出多个确认框。

## e2e：`TestV2Inflight_WriteButtonsBlockRepeatSubmit`

真实服务端 + 真实版本历史 + **挂起式 route**（不用 `time.Sleep`，符合 R14/R63 口径）：

| 断言 |
|---|
| 点击后按钮 `disabled` + `aria-busy="true"` |
| 期间连点 3 次 ⇒ **只发出 1 次**请求 |
| 请求放行后按钮恢复可用 |

## 变异（3/3）

| 变异 | 结果 |
|---|---|
| `restore` 去掉 in-flight 保护 | e2e 红（按钮未禁用）✅ |
| `guard` 不真正 `disabled` | e2e 红 ✅ |
| **`busy` 不拦重复触发** | e2e **仍绿**（Playwright `.click()` 在 disabled 按钮上被浏览器丢弃）；单测红（「重复触发必须被忽略」）✅ |

> 第三个变异很值得记：**DOM 层的 `disabled` 已经挡住了真实用户与 Playwright 的 `.click()`**，
> 所以 e2e 抓不到「程序化调用未被 busy 拦住」。这类「第二道防线」必须由**单测**守（本例
> `inflight.test.js` 的「连点 3 次只调用 1 次」正是它）。

## 验证

| 项 | 结果 |
|---|---|
| `node --test inflight.test.js` | 7 pass |
| `make web-test` | 0 fail |
| `internal/archcheck`（R10 新 JS 登记 / R14 / R63） | 全绿 |
| `go test ./web/e2e -run "TestV2\|TestVolume\|TestShare\|TestCloudTasks"` | 全绿（113.6 s） |

## 边界

- 只保护**返回 Promise** 的动作（同步动作不进入 busy，避免把普通按钮锁死）；
- 不改按钮的可见文案（除显式传 `label`），避免与 i18n 冲突；
- 依赖一致性由调用方保证（同一按钮不要混用 `guard` 与裸 handler）。
