# 19 · 确认框「先关框再执行」⇒ 用户以为没生效，重复提交

日期：2026-11-30 · 结论：真实缺陷，已修（含 Promise/callback 两种调用形态）。

## 缺陷

`confirm.js` 原来是：

```js
function submit() { ... close(value); }      // ① 先关框
function close(v) { ...; if (cb) cb(); }     // ② 再同步调用 onOk
```

而在**确认框里直接发写请求**的场景（新建 Secret、新建用户卷等）：

| 用户视角 | 实际 |
|---|---|
| 点「创建」→ 框立刻消失 | 请求已发出，但**没有任何进行中反馈** |
| 「是不是没生效？」→ **再点一次** | **重复提交**：建两个 secret / 两个卷 |
| 失败了也看不见 | 框已关，只有页面角落一行 banner；**输入值也丢了** |

更糟的是同名 secret 第二次才报「已存在」——**看起来像随机失败**，用户更可能反复重试。

## 修法

### 1. `confirm.js` 支持**异步 onOk**

```js
setBusy(true);            // 先禁用（按钮变「处理中…」）
var out = cb(value);      // 回调常同步发出请求并返回 Promise
if (!out.then) { setBusy(false); close(value); return; }
out.then(() => { setBusy(false); close(value); },
         (e) => { setBusy(false); showErr(映射后的原因); });  // 失败：框留着、输入不丢
```

两个细节都是**实测踩出来的**：

| 细节 | 原因 |
|---|---|
| `setBusy(true)` 必须在 `cb()` **之前** | 回调同步发请求时，若先调用后置 busy，自动化（与手快的用户）能在同一 tick 内连点，disabled 来不及生效 |
| 失败**不关框** | 关了就丢输入 → 用户从头再填一遍，且很可能改名后重试（正是我们想要的路径） |

`close()` 里那段 `if (value === true && cb) cb()` 已删除 —— 否则异步场景会**执行两次**。

### 2. 把「框里发请求」的调用点改成**回调形态**

`createSecret()` 原来是 `v2confirm.input(...).then(name => 发请求)` —— Promise 形态在点确定的
瞬间就 resolve 并关框，新机制用不上。改为 `v2confirm.open(opts, function (name) { return api.json(...) })`：
回调返回 Promise，失败时 `throw e` 让对话框留在原地显示原因。

### 3. 自建对话框也要防二次提交

`volumes-console.js` 的「新建用户卷」用的是文件内的 `buildVolumeDialog`（不是 `v2confirm`），
原来也是**先 `close()` 再发请求**。改为：按钮禁用 + 「创建中…」，失败留在框里（输入不丢）。

### 4. `files-actions.js` 的 `confirmDanger` 透传回调返回值

`window.v2confirm({...}, function () { cfg.onOk(...) })` 丢了返回值 ⇒ 异步确认拿不到 Promise。
改成 `return cfg.onOk(...)`。

## e2e：`TestV2Confirm_AsyncSubmitStaysOpenOnFailure`

真实服务端 + 真实 409 注入（`POST /api/secrets`）：

| 断言 | 说明 |
|---|---|
| 提交中框**仍可见** + 按钮 **disabled** | 防连点 |
| 连点 3 次后**只发出 1 次请求** | 重复提交的直接证据 |
| 失败后框**仍开** + **框内显示原因** | 可改输入重试 |
| 输入值仍在 | 不丢用户输入 |

另：`TestV2Confirm_BusyBlocksCancel`（慢响应注入）锁「提交中 Esc/取消/点遮罩都无效」。

## 变异（2/2 命中）

| 变异 | 断言红 |
|---|---|
| 恢复「先关框再执行」 | 「提交中确认框应先保持打开且禁用按钮」✅ |
| 失败后关闭框 | 「失败后应在框内显示原因」✅ |
| **三处取消拦截一起去掉** | 「提交中按 Esc/取消不应关闭确认框」✅ |
| 只去掉 `click` 那一处 | **仍绿**（Esc 路径还在拦）—— 见上文 |

### 5. 提交中禁止取消 / Esc / 点遮罩

请求已发出时关框，用户会以为「取消了、没生效」，而服务端其实已经执行（例如卷已建好）。
故 `busy` 期间三条取消路径全部拦住。

> 这个补丁**单独写 e2e 是抓不到的**：第一版变异只去掉 `click` 那一处，用例仍绿 ——
> 因为 Esc 那条独立路径还在拦。**把三处拦截点一起去掉才红**。
> 又一次印证「验证某段代码存在，变异必须覆盖所有调用点」。

## 验证

| 项 | 结果 |
|---|---|
| `make web-test` | 0 fail |
| `go test ./web/e2e -run "TestV2\|TestCache\|TestVolume\|TestShare\|TestCloudTasks\|TestNotify"` | 全绿（121.8 s） |
| `golangci-lint run web/e2e/...` | 0 issues |

## 复用要点

> **「关框 → 再执行」是确认框最容易犯的错**：用户把「框消失」理解为「操作完成」，
> 于是没反馈时自然再点一次。凡确认框里的回调**可能异步**，就必须
> **保持框开着 + 禁用按钮 + 失败留在框内**。
>
> 反直觉的一点：**失败留在框里比关框友好得多** —— 用户改一个字符就能重试，
> 而关框后要重走「打开→填→提交」三步，且很容易以为是自己操作失误。
