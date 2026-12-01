# 13 · v2 错误文案语义：「能力未启用」被当成「失败」

日期：2026-11-30 · 结论：真实缺陷，已修（统一 `v2errorText.classify`）。

## 实测症状

传输页（真实服务端未装配 sync）横幅显示：

```
同步任务加载失败：sync not configured
```

三个问题叠在一起：

| 问题 | 说明 |
|---|---|
| **语义错** | `not configured` 是「能力未启用」这一**可解释状态**，不是错误 —— 重试一万次都没用（当时还真的给了重试按钮） |
| **不可读** | 英文短语与中文界面混排 |
| **没有出路** | 不告诉用户「怎么才能用」 |

同类还有 `sync conflicts not configured`、`semantic search not configured`、
`URL 解析接口未装配（pikpak 扩展未注册）`、`用户卷功能未装配`。

## 根因

横幅直接拼 `err.message`：

```js
.catch(function (e) { setSyncState('error', '同步任务加载失败：' + (e.message || e)); });
```

服务端错误是**面向开发者**的（日志/CLI 友好），不是面向页面用户的。前端缺少一层
「服务器错误 → 用户语言」的映射。

## 修法：单一实现 `v2/error-text.js`

```js
classify(raw, op) -> { kind, text, hint, tech }
// kind ∈ disabled | auth | notfound | invalid | ratelimit | error
retryable(kind)   // disabled/auth/invalid ⇒ false（重试无意义）
format(info)      // text + " —— " + hint
```

三处横幅（云任务 / 任务组 / 同步任务）+ 文件页统一走它：

| 层 | 内容 |
|---|---|
| 正文 | **用户语言**（`未启用同步任务 —— 如需使用，请在服务端配置 sync 后重启。`） |
| `title` | **技术原文**（`sync not configured`，排障线索不丢） |
| 重试按钮 | `retryable(kind)` 决定 —— disabled/auth/invalid **不给** |

未知错误**保留原文**（`删除失败：<原始消息>`）—— 不编造文案。

## 变异验证（2/2 命中，第 2 个需要覆盖所有调用点）

| 变异 | 断言红 |
|---|---|
| 跳过映射表（回到拼接原文） | 「横幅直接显示了服务端英文原文」✅ |
| 去掉 `title` 技术口径 | 「技术原文未保留在 title（排障线索丢失）」✅ |

> **第 2 个变异第一次只改了一处（`transfer.js:85`），测试仍然绿** —— 因为
> `#v2-sync-state` 用的是 `setSyncState`（另一个函数，第 481 行）。改成全文件替换后即红。
> 这是「**验证某段代码存在，变异必须覆盖所有调用点**」的又一次实例（此前 P2 也踩过）。

## 顺带修

- 文件页原来的**本地启发式** `isAuthError`（正则匹配 401/403/凭据…）收敛到同一实现；
- 文件页「重试」按钮现在也会因 `disabled`/`invalid` 而不出现（此前只排除鉴权）。

## 未做（有意）

- **不改服务端错误文案**：服务端错误同时服务于 CLI / 日志 / SDK，改成中文反而劣化排障；
  分层的正确位置是「展示层映射」。
- **不做 i18n 全量替换**：现有 v2 已有 `i18n.js`，本模块的文案是**语义映射**（带 hint），
  与键值翻译是两个维度；后续若要英文界面，`error-text.js` 的 TABLE 按语言分表即可。
