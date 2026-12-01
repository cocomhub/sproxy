# Web UI v2 工具层（tool layer）

日期：2026-11-30 · 状态：已落地（`web/static/v2/util.js` + 门禁 `util-layer.test.js`）

## 问题（本会话实际付出 4 次代价）

| 重复实现 | 份数 | 后果 |
|---|---|---|
| 错误文案映射 | **16** | 改判据要改 16 处；漏改即用户看到英文原文 |
| 状态横幅渲染 | **13** | `#1399` 加 title 只改 8 份，其余静默丢原文 |
| toast | 2（`files-actions` + `toast.js`） | 失败提示 4s 消失，等价于没提示 |
| 剪贴板 | 3（+ 旧页 3） | 两份**没有**失败分支，http 页面点了没反应 |

同时工具之间**直接互引全局**，导致：

```
copy.js    → window.v2toast、window.v2err
confirm.js → window.v2err、window.v2focusTrap
```

后果 ①**加载顺序变成隐式契约**；②工具 A 用一次 toast 就拖入整个 toast 模块；
③单个工具无法在 node 里独立测试。

## 分层与纪律

| 层 | 工具 | 依赖规则 |
|---|---|---|
| **L0 纯函数** | `banner` `inflight` `latest` `paging` `poll-gate` `error-text` | **零依赖**（不读任何 `window.v2*` / `document`），可任意顺序加载、可 node 直接 require |
| **L0b 浏览器工具** | `dom`（`el`/`sel`/`all`/`enc`/`pct`/`bannerOf`） | 允许用 `document`，但**只能**经 `v2util.dep()` 取别的工具（不得直连 `window.v2banner`） |
| **L1 组合** | `toast` `copy` `confirm` `focus-trap` | 依赖**只能**经 `v2util.dep('名字')` 取；取不到就降级（不抛错） |
| **装配** | `util.js`（装配器）+ `shell.js`（唯一装配点） | `shell.js` 在 `init()` 里一次 `configure` |

```js
// L1 工具内部
var t = U() ? U().dep('toast') : null;   // ✅
var t = window.v2toast;                  // ❌ 门禁拦
```

```js
// shell.js
v2util.configure({ toast: window.v2toast, err: window.v2err,
                   focusTrap: window.v2focusTrap, banner: window.v2banner });
```

### 为什么装配在 shell.js

`shell.js` 是**最后加载**的视图脚本，其 `init()` 在所有脚本求值之后执行 —— 正好满足
「依赖都已在全局、视图还没开始用」的时点。放在加载期（模块求值）会踩到脚本顺序。

### 为什么 `dep()` 保留 legacy 回落

单独 `require('./copy.js')` 或某个工具页面独立打开时，`v2util` 可能还没装配；
回落同名全局再降级（不抛错）才能让**工具可独立使用 / 可单测**。

## 门禁 `util-layer.test.js`（6 条）

| 用例 | 判据 |
|---|---|
| 清单文件都存在 + 清单不太小 | 防「把清单改窄 = 全绿」 |
| **L0 不得引用 `window.v2*` / `document`** | 零依赖 |
| **L1 不得直连其它工具全局**（自身导出与 `v2util` 除外） | 必须 `v2util.dep` |
| **新增工具文件必须登记** | 否则绕开纪律（事实上的多份实现温床） |
| `shell.js` 必须 `v2util.configure` 且含 toast/err | 装配点存在 |
| `index.html` 中 `util.js` 先于所有工具 | 加载顺序 |

### 变异（2/2 命中）

| 变异 | 结果 |
|---|---|
| `copy.js` 加 `window.v2toast ||` 回落 | `copy.js: window.v2toast` 红 ✅ |
| 新建未登记的 `banner-extra.js` | `banner-extra.js` 红 ✅ |

## 已知豁免

- L0 的 `error-text.js` 自己挂 `window.v2err`（视图层别名入口），属**自导出**，白名单放行；
- `poll-gate.js` 的 `document.hidden` 只出现在**注释**里（代码读 `s.hidden` 入参），
  判据先剥注释，避免误报。

## 已收进工具层（第二轮）

`el()` 在 **22 个视图**各写过一份，`enc()` 4 份、`pct()` 3 份、`banner()` 包装 12 份 ⇒ 全部
收敛到 **`v2dom`**（L0b）：

| API | 替代了 |
|---|---|
| `el(id)` | 22 份 `function el(id) { return document.getElementById(id); }` |
| `enc(s)` | 4 份 `encodeURIComponent` 包装 |
| `pct(used,total)` | 2 份同义实现（`console.js` 用量、卷水位） |
| `bannerOf(boxId,{kindMap})` | 12 份各自带「无 v2banner 时内联降级」的 `banner()` |

规范化：两处**语义不同**的同名函数已改名消歧 ——
`transfer.js` 的 `pct(t)`（任务进度）→ `progressPct(t)`；
`confirm.js` 的 `el(id)`（模态内查找）→ `boxEl(id)`。

## 门禁续（+3 条）

| 用例 | 判据 |
|---|---|
| **L0b 不得直连其它工具全局** | 只能 `v2util.dep()`（变异：`g().v2banner` ⇒ 红） |
| **视图不得自定义 `el`/`enc`/`pct` 实现** | 必须用 `v2dom`（变异：视图内写回 `function el` ⇒ 红） |
| 视图的 `v2dom` 别名必须带 `typeof window` 守卫 | node 侧 require 不能炸 |

★ 判据踩坑记录：`globalsIn` 最初用 `//` 词界 —— 但**经 shell/heredoc 写文件时 `` 会变成
退格符（0x08）**，正则静默失效、门禁永远绿。改用**显式字符类边界** `(?:[^A-Za-z0-9_]|$)`。

## 后续（可选）

- 旧页 `app.js` 的 3 处裸剪贴板调用不动（旧页仅兼容，双轨期不改行为）。
