# 23 · 剪贴板：三处重复实现 + 失败无处可复制

日期：2026-11-30 · 结论：同类重复实现**第 3 次**，已收敛 + 门禁。

## 缺陷一：剪贴板三份实现，其中两份**没有失败分支**

| 位置 | 写法 | 问题 |
|---|---|---|
| `console.js` | 自建 `copyText`（含 fallback 提示） | 第三份实现 |
| `files-inspector.js`（复制分享链接） | 裸 `navigator.clipboard.writeText(...)` | 失败只把**链接原文** toast 出来 —— 用户不知道能做什么 |
| `shares-console.js`（复制分享 URL） | 同上 | 同上 |
| 旧页 `app.js` | 3 处裸调用 | 保留（旧页仅兼容） |

在 **http 页面 / 未授权 / 非用户手势** 等情况下点了**毫无反应**（用户以为按钮坏了）。

## 修法：`v2/copy.js`（唯一实现）

```js
v2copy.text(body, { okMsg, silent })     // → Promise<boolean>，四种结局都有提示
v2copy.diagnostic(err, op, { extra })    // 多行可粘贴文本
v2copy.copyDiagnostic(err, op, { extra })
```

| 结局 | 提示 |
|---|---|
| 成功 | `okMsg`（默认「已复制」） |
| **文本为空** | 「没有可复制的内容」（不误报成功） |
| **无剪贴板 API** | 「当前环境不允许访问剪贴板（需 https 或浏览器授权），请手动选择文本复制」 |
| **被拒（NotAllowedError 等）** | 「复制失败：<原因>，请手动选择文本复制」 |

### 缺陷二：一个动作失败后**没有可复制的原始原因**

此前只有「事项」有诊断文本（`issue-actions.diagnosticText`）。上传失败 / 列表加载失败 /
保存失败的用户**无从把原始错误交给同事**（只能用手机拍屏）。

`v2copy.diagnostic` 输出（示例）：

```
操作: 同步任务加载
用户可见: 未启用同步任务 —— 如需使用，请在服务端配置 sync 后重启。
技术原文: sync not configured
分类: disabled
卷: main
位置: #/transfer
时间: 2026-11-30T07:12:33.000Z
```

> 「用户可见」与「技术原文」同时保留 —— 前者是用户看到的，后者是排障需要的。

## 收敛

| 位置 | 改动 |
|---|---|
| `console.js` | 删本地 `copyText`（40 行 → 4 行委托） |
| `files-inspector.js` / `shares-console.js` | 改走 `v2copy.text`（失败分支从「输出链接原文」变成「说明原因 + 指引」） |
| `issue-actions.diagnosticText` | 委托 `v2copy.diagnostic`，只补事项专属字段 |

## 门禁与验证

| 项 | 结果 |
|---|---|
| `copy.test.js` | **9 pass**（成功/空/无 API/被拒/silent/诊断字段/映射装配/复制诊断/**裸调用门禁**） |
| 门禁「视图不得裸调 `navigator.clipboard`」 | 变异（在 `shares-console` 加一行裸调用）⇒ **红** ✅ |
| e2e `TestV2Copy_ShareLinkAndDiagnostic` | 桩替换剪贴板，验「调了什么」：文本写入 / 诊断含操作+技术原文+时间 / **无剪贴板时给提示** |
| e2e 变异 | 诊断不写技术原文 ⇒ 红 ✅；无剪贴板静默 ⇒ 红 ✅ |
| `make web-test` / e2e / lint | 0 fail / 全绿（184 s）/ 0 issues |

## 顺带修的一条 e2e

`TestV2Issues_HasActionablePerItem` 原来断言诊断文本含 `"事项:"` / `"尝试:"` / `"路径:"` ——
那是**旧实现的格式**。改为断言「含操作名与定位字段」，不锁具体前缀（格式属于实现细节，
锁死会让重构每次都改断言）。

> 这是「**断言锚语义，不锚文案格式**」的实例：诊断文本的契约是「能定位问题」，
> 而不是「第一行必须叫 事项:」。

## 复用要点（第 3 次同型）

> 剪贴板、toast、banner、错误映射 —— **同类能力在本会话被重复实现了 4 次**。
> 每次都是「为了少改文件结构」而各写一份。
>
> 收敛的代价（改 4 个文件）远小于漂移的代价（改判据要改 N 处 + 某处缺分支无人发现）。
> 判断标准仍然是：**同一语义出现第二份实现，就停下来问能不能提成共享**。
