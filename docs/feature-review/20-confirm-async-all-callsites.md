# 20 · 异步确认纪律推广到全部调用点 + 结构级门禁

日期：2026-11-30 · 结论：#1405 只修了 1 个调用点，本片补齐其余并加门禁。

## #1405 覆盖了什么，漏了什么

`#1405` 给 `confirm.js` 加了「异步 onOk 期间保持框打开」，但只把 **`createSecret`** 改成了
回调形态。其余调用点仍可能是 Promise 形态：

```js
v2confirm.input({...}).then(function (url) {
  runAction(kind, t, url);      // ← 框已关，失败看不见；用户再点一次 ⇒ 同一任务重试两次
});
```

## 修法

### 1. `transfer.js` 的「换链接重试」改回调形态

```js
v2confirm.open({..., mode: 'input', validate}, function (url) {
  return runAction(kind, t, url);   // 返回 Promise ⇒ 框保持打开、按钮禁用、失败原因在框内
});
```

### 2. `runAction` 改为**返回并重新抛出**失败

`v2cloudTable.perform` 把错误 catch 掉了（只回调 `done(false, e)`）。若不重新抛，确认框会
以为成功而关掉 —— 用户看不到原因。改为包一层 Promise：成功 `resolve`，失败 `reject`。

### 3. `files-inspector.js` 的 `setPane` 委托 `v2banner.show`

`#1404` 把 13 个 banner 收敛了，但**检查器**的 `setPane` 是漏网的（它管 3 个面板状态条）。

## 门禁：`confirm-async.test.js`（3 条）

| 用例 | 判据 |
|---|---|
| 扫描面下限 | ≥20 个 v2 源文件 |
| **确认框必须用回调形态** | 出现 `v2confirm.(input|open)(` ⇒ 找同语句的 `}).then(`；两者之间**没有** `}, function` ⇒ 违规 |
| 判据自检 | 夹具（Promise 形态 / 回调形态）必须分别判对 |

### ★ 判据为什么不能锚「块里有没有写请求」

第一版是「块内有 `api.json('POST'` 才算违规」。变异时我把「换链接重试」改回 Promise 形态
—— **门禁仍绿**：

```js
}).then(function (url) { runAction(kind, t, url); });
//                        ^^^^^^^^^^ 请求封装在 runAction 里，文本层面看不到 api.json
```

实测漏报。改为**纯结构判据**（`v2confirm.X({...})` 后面直接跟 `.then` 而没有回调参数）后
才命中。

> 与 R62-b（把任意 append 当深拷贝信号）同型：**门禁判据要锚结构形态，不要锚"我猜的语义特征"**。
> 这是本会话第 6 次靠变异发现门禁失效。

## 变异（1/1 命中）

把「换链接重试」回退成 Promise 形态 ⇒

```
✖ 确认框必须用回调形态 … : transfer.js:159
```

## e2e：`TestV2Confirm_RetryFromURLKeepsDialogOnFailure`

真实服务端 + 真实失败任务（回环不可达端口）+ 409 注入：

| 断言 |
|---|
| 非法协议（`ftp://`）被**本地校验**挡在框内（不发请求） |
| 合法链接 → 服务端 409 ⇒ **框仍开**、**框内显示原因**、**输入值保留** |

## 验证

| 项 | 结果 |
|---|---|
| `make web-test` | 0 fail（含 confirm-async 3 例） |
| `go test ./web/e2e -run "TestV2\|TestCloudTasks\|TestVolume\|TestCache\|TestShare"` | 全绿（130.6 s） |

## 边界

- 门禁只看**结构**，不看语义（`runAction` 内部到底发不发请求无法静态判定）；
- 仍用 Promise 形态的调用点若**不发写请求**（纯读取/只展示）不受影响 —— 它们不需要保持框；
- `confirm.js` 自身不在扫描面（它是实现，不是调用点）。
