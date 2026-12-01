# 12 · v2 `hidden` 属性被 CSS 压掉（系统性 UI 缺陷）

日期：2026-11-30 · 结论：**真实缺陷，已修**（CSS 兜底 `[hidden]{display:none !important}`）。

## 症状从哪发现

给文件页加「失败可原地重试」按钮时，用 Playwright 断言「鉴权失败（401）时重试按钮应
**隐藏**」——断言失败，但 DOM 里 `hidden` 属性确实是 `true`：

```json
{"state":"加载失败：401 unauthorized（请先在旧版确认登录状态）",
 "retryHidden":true, "boxHidden":false}
```

`hidden=true` 且 `display` 仍为 `inline-flex`。

## 根因

`hidden` 属性只是 UA 样式表里的 `display: none`，**任何作者样式里的显式 `display` 都会覆盖它**
（同权重看来源顺序，UA 样式优先级最低）。而 v2 的组件类都显式写了 display：

| 选择器 | 声明 | 影响 |
|---|---|---|
| `.btn` | `display: inline-flex` | 所有按钮 ——「重试」按钮 hidden 失效 |
| `.empty` | `display: flex` | 所有空态块 —— **恒显示** |
| `.load-more` / `.banner` / `.modal-backdrop` … | 曾逐个补过 `.x[hidden]{display:none}` | 补了 14 处，仍**漏一个就静默出错** |

全仓有 **35 处** `.hidden = true`，其中落在 `.btn` / `.empty` 上的此前**全部静默失效**。

## 更糟的是：它掩盖了两条 e2e 断言本身的错误

修掉 CSS 后，`TestV2Shell_RouteThemeAndEntry` 立刻红 —— 因为它断言：

```go
// 传输页空态必须可见
waitLoc(page, "#v2-tf-empty", WaitForSelectorStateVisible, 5000)
```

而该用例**前面刚创建过云任务**，传输页有 1 行数据 ⇒ 空态**本应隐藏**。
这条断言之所以长期绿，纯粹因为 `.empty{display:flex}` 压掉了 `hidden`（空态永远可见）。

同理「同步任务空态必须可见」——该测试服务端**未装配 sync**，面板实际是失败横幅
（`同步任务加载失败：sync not configured`），空态本也不该出现。

> **这是"缺陷当期望钉住"的又一例**：测试锁的不是产品语义，而是缺陷表现。
> 修 CSS 时才暴露，说明这条 e2e 此前对该面板**没有任何真实约束力**。

## 修法

```css
/* 让 hidden 成为真正的「最终裁决」，不逐个子类补（漏一个就静默出错）。 */
[hidden] { display: none !important; }
```

并用 `!important` 是因为组件类的特异性可能更高（`.btn.btn-primary` 等），逐个算不划算。

## 断言改成什么

不写「空态必须可见」，改写**互斥关系**（真正的产品语义）：

```go
// 有行 ⇒ 空态隐藏；无行 ⇒ 空态可见
rows > 0 ? e.hidden : !e.hidden
```

同步任务面板写成**三态之一**（空态 / 有行 / 失败横幅）—— 因为未装配时既没有行也不该有
「暂无同步任务」的假乐观文案。

## 变异验证（3/3 命中）

| 变异 | 断言红 |
|---|---|
| 恢复 `recoverable = false`（永不显示重试） | 「可恢复失败未提供原地重试按钮」✅ |
| `isAuthError` 恒 `false`（鉴权失败也给重试） | 「鉴权失败不该给「重试」按钮」✅ |
| 删掉 `[hidden]` 兜底 | 「鉴权失败不该给「重试」按钮」（按钮 hidden 又失效）✅ |

## 顺带交付的能力

文件页失败横幅现在有**原地「重试」按钮**：

| 失败类型 | 行为 |
|---|---|
| 网络 / 5xx / 卷不可达 | 显示「重试」，点击原地重拉（不重跑整页初始化，避免再打一次会失败的卷状态请求） |
| 鉴权类（401/403/凭据/签名） | **不给**重试（重试解决不了缺凭据），提示去旧版确认登录状态 |

> 此前两种失败都只有一行红字，唯一出路是**刷新整个页面**。
