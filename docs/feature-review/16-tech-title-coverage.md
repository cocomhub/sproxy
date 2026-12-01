# 16 · 技术原文（title）覆盖：toast + 各控制台 banner

日期：2026-11-30 · 结论：#1399 把正文改成人话后，**排障线索只覆盖了一半入口**。

## 缺口

`#1399` 给「横幅」加了 `title`（技术原文），但**三个入口仍丢失原文**：

| 入口 | 之前 | 后果 |
|---|---|---|
| **toast**（写操作失败主通道） | 只有 `kind` + 文案，**无 title 支持** | 用户点「重试任务」失败，看不到 403/500 原因 |
| **各控制台 banner**（审计/通知/巡检/配置/设置/分享/卷抽屉/Mesh/Hub/Secret 卷） | `errText()` 生成了 tech，但 `banner()` **不接收 tech** | 生成了却没地方放 ⇒ 静默丢弃 |
| **secBanner / setPane / preview 文本节点** | 同上 | 同上 |

统计：`banner(errText(...))` 无 tech 的调用点 **20 处**。

## 修法

| 文件 | 改动 |
|---|---|
| `toast.js` | `show(kind, msg, tech)`；失败条挂 `el.title = tech`；**合并时保住已有 tech** |
| 各视图 `toast()` 局部封装 | 透传第三参 |
| `banner()` / `secBanner()` / `setPane()` | 接收 `tech`，写 `box.title`，空时 `removeAttribute` |
| 20 处调用点 | 补 `errTech(e)` |

### 合并时必须保住 tech

同文案合并（2s 内）走的是**已有节点**，若只在新建时挂 title，**第二次失败会把原文丢掉**：

```js
prev.count += 1;
if (tech && !prev.tech) { prev.tech = String(tech); prev.el.title = prev.tech; }
```

## e2e（2 条新用例）

| 用例 | 断言 |
|---|---|
| `TestV2ErrorTech_TitlePresentAcrossConsoles` | 审计 / 通知 / **巡检**（需先点「开始巡检」）三分区注入 500 ⇒ 横幅有用户文案、**无英文原文**、**`title` 非空** |
| `TestV2Toast_CarriesTechTitle` | 失败 toast 正文无原文、`title` 含原文；重复发同文案仍只 1 条（合并）且 tech 保住 |

## 变异（3/3 命中）

| 变异 | 断言红 |
|---|---|
| 审计 `banner()` 不传 tech | 「审计 横幅缺 title（技术原文丢失，排障无从下手）」✅ |
| 通知分区回退 `'通知读取失败：' + e.message` | 「通知 横幅直接显示了服务端原文」✅ |
| **toast 不挂 title** | 「失败 toast 未把技术原文放 title，title=""」✅ |

## 顺带修的

- `mesh-console.js` 的 Hub 失败原来显示 `'Hub 未启用或不可用：' + e.message`（唯一漏网），
  改为 `'Hub 未启用或不可用'` + tech；
- `volumes-console.js` 的 Secret 卷读取同上；
- `console.js` 的 KPI 明细、`preview.js` 的文本节点也补 `title`（否则 `errText` 的 tech 白生成）。

## 边界

- `title` 是**悬停可见**，移动端无 hover —— 但失败 toast 是常驻可关闭的，用户在桌面端能取原文；
  移动端排障依赖控制台日志（后续可加「复制诊断」按钮，本轮不做）；
- 不改服务端错误文案（见 #1396/#1399 边界）。
