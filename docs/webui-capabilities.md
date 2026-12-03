<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# v2 前端能力矩阵（**写代码前先查表**）

> 本文件是 `web/static/v2/` 的**能力清单与收敛纪律**，与 `AGENTS.md` 的**后端能力矩阵**同构。
> 目标：**不要重复实现已有能力**。新增视图/功能前先查本表；表里没有、但形态相近的，
> 在**既有能力模块**里加一个方法并补齐所有调用方 —— **不要**另造同形实现。
>
> 判据：**若两个文件出现语义相同的函数/全局，就是重复实现 ✗。**

## 一、能力表（提供方 = 唯一实现）

| 能力 | 提供方 | 关键 API | 约定 / 用法 |
| --- | --- | --- | --- |
| **最新请求胜出**（过期响应丢弃） | `web/static/v2/latest.js` | `v2latest.track(通道)` → `.stale()` / `.current()` | **凡 `api.json('GET')` + `.then(render)` 的加载器必须用**；门禁 `latest-usage-gate.test.js`；**禁止自造 `gen/nextGen/isCurrent`** ✗ |
| **API 请求**（签名 + fetch + JSON 错误） | `web/static/v2/api.js` | `v2api.json` / `.request` / `.ensureOk` | **唯一请求出口**，不要裸 `fetch` |
| **写操作防重复提交** | `web/static/v2/inflight.js` | `v2inflight.guard(btn, fn)` | 所有"点两次会发两次请求"的按钮（保存 / 删除 / 重试） |
| **数量三态语义**（未知 / 0 / 有值） | `web/static/v2/count.js` | `v2count.badge(n)` / `.loaded(meta)` | **未知必须显示 `—`，禁止 `\|\| 0`**（#1493） |
| **分页 / 加载更多** | `web/static/v2/paging.js` | `v2paging.pageURL` / `pageMeta` / `loadedText` / `inferHasMore` | 列表分页统一走它，不要各页面自己算 total |
| **轮询门控**（路由 + 页面可见 + 用户开关） | `web/static/v2/poll-gate.js` | `v2pollGate.shouldPollNow()` | 任何 `setInterval` 轮询都必须先过它（否则后台标签页白耗 QPS） |
| **错误文案**（服务端错误 → 用户语言 + 技术原文） | `web/static/v2/error-text.js` | `v2err.text` / `.tech` / `.classify` / `.describe` | **所有 `catch` 都应经它**；新增映射受 `i18n-coverage` 门禁约束 |
| **中英切换**（文本 + 属性 + 模板 + 前缀匹配） | `web/static/v2/i18n.js` | `v2i18n.t` / `.tp` / `.text` / `.setLang` / `.apply` / `.applyAttrs` | **新增用户可见文案必须进 `ZH2EN`**；门禁 `i18n-coverage.test.js`（字面量）+ `i18n-lookup.test.js`（查表分支）+ e2e `TestV2I18n_*`。**拼接型**三条判据：① 有数字 ⇒ 用 `#` 模板；② 无数字但「固定前缀 + 非中文尾部」（`已上传 <文件名>`）⇒ 前缀拆分（尾部含中文则**放弃**，避免中英混杂）；③ 多项拼接（≥3 段）⇒ **每项独立节点**，拼成一整串必然查不到 |
| **DOM 小工具 + 空态门控** | `web/static/v2/dom.js` | `v2dom.el` / `.sel` / `.all` / `.enc` / `.pct` / `.emptyGate(id).unknown()/rows(n)` | **`emptyGate` 用于区分「失败」与「空」**：失败必须 `.unknown()` 隐藏空态（#1498/#1502） |
| **路径 / 名称校验**（提交前拦截） | `web/static/v2/files-ops.js` | `v2ops.*` | 文件操作前置校验统一走它（与后端校验口径一致） |
| **通知条**（去重合并 / 失败常驻 / `aria-live`） | `web/static/v2/toast.js` | `v2toast(kind, text)` / `v2toastCore` | **不要自己造通知 UI** |
| **内联状态横幅**（就地显示错误 + 技术原文 `title`） | `web/static/v2/banner.js` | `v2banner.show(box, text, {kind, tech})` | **错误必须显示在触发它的视图内**，不要写到全局容器（#1498） |
| **模态对话框**（确认 / 输入 / 只读）+ 焦点陷阱 | `web/static/v2/confirm.js` | `v2confirm(opts, cb)` / `.open(opts, cb)` | **禁止 `window.confirm/prompt/alert`**；破坏性动作必须用它 |
| **模态焦点陷阱**（Tab 循环 + 自动挂载） | `web/static/v2/focus-trap.js` | `v2focusTrap.trap(el)` / `.auto()` | `auto()` 按 `[aria-modal="true"]` **自动**挂载 —— 新模态只要写 `aria-modal` 即可（#1525） |
| **复制诊断信息**（剪贴板 + 降级提示） | `web/static/v2/copy.js` | `v2copy(...)` | 复制类动作统一走它 |
| **事项动作清单**（纯函数判据） | `web/static/v2/issue-actions.js` | `v2issueActions.actionsFor(item)` | 不要在视图里重写"能否重试/打包/预览"的判据 |
| **「下一步」建议**（纯函数） | `web/static/v2/overview-next.js` | `v2next.nextSteps(state, n)` | 只从真实数据推导，**不得编造** |
| **云端任务表格渲染** | `web/static/v2/cloud-table.js` | `v2cloudTable.render(...)` + `ct*` 系列 | 传输页与控制台「云端任务」分区**共用**，改一处即可 |
| **认证**（SproxySig 凭据读写） | `web/static/v2/auth.js` | `v2auth` | 不要绕开它自己拼签名 |
| **上传并发池** | `web/static/v2/upload-pool.js` | `v2uploadPool` | 多文件上传的并发控制 |
| **分块上传**（断点续传） | `web/static/v2/upload-chunked.js` | `v2chunked` | 大文件上传统一走它 |
| **拖拽上传** | `web/static/v2/drop-upload.js` | `v2dropUpload` | 不要自己绑 `dragover`/`drop` |
| **未完成上传本地记录 + 自动续传** | `web/static/v2/pending-upload.js` | `v2pending*` | IndexedDB 记录 + 续传判定 |
| **侧栏徽标**（数量 + 未知态） | `web/static/v2/nav-badges.js` | `v2nav` | 与 `v2count` 配合 |
| **文件列表纯函数**（排序 / 过滤 / 解析 / 格式化） | `web/static/v2/files.js` | `v2files` | 视图只做 DOM，不要在视图里写解析逻辑 |
| **v1 复用模块的文案**（`web/static/cloud-tasks.js` 等） | `web/static/v2/i18n.js` 的 `ZH2EN` | — | v2 页面直接 `<script src="../xxx.js">` 复用 v1 模块 ⇒ 这些文件里的中文**不在** `i18n-coverage` 扫描面内，必须由运行时 e2e `TestV2I18n_NoChineseWithRealDataInEnglish` 兜底（实测抓出云端任务 5 个动作按钮漏翻） |
| **配额与等待队列视图** | `web/static/v2/volumes-console.js` | `renderQuota` / `renderQuotaWait` / `quotaKindLabel` | **三态语义必须保真**：`has_quota=false` ⇒「未知」（不当 0）、`partial=true` ⇒ 标 `≥`、`capacity<=0` ⇒「不限」；`wait.volumes=0` ⇒ **无观测面**（显式说明「未启用等待队列」，绝不渲染 `waiting:0` 冒充「零等待」）；`kind` 是 `storage`/`wrapper` 可读名（控制字符 = 后端把 uint8 枚举当字节串，见 #1573） |
| **链式下载行解析** | `web/static/v2/chain-download.js` | （module.exports） | `URL` / `URL<TAB>文件名` 解析唯一实现 |
| **云任务动作编排** | `web/static/v2/cloud-ops.js` | （module.exports） | 纯函数 + 请求编排 |
| **快捷键 + `aria-live` 播报** | `web/static/v2/keyboard.js` | （module.exports） | `announce()` 是播报唯一入口 |
| **壳层**（路由 / 主题 / 模态自动陷阱 / 导航键盘） | `web/static/v2/shell.js` | （module.exports） | 路由表 `ROUTES` 唯一来源 |
| **工具层装配**（依赖注入） | `web/static/v2/util.js` | `v2util.configure` / `.dep(name)` | 新工具必须经 `v2util.dep()` 取，**不要**直接互相 `window.v2xxx`（网状依赖） |
| **卷设置分区**（按卷型渲染表单） | `web/static/v2/volume-settings.js` | （module.exports） | 新卷型加配置**不改路由/前端**，走后端 `registry.SettingsProvider` |

> **视图文件**（`files-view` / `files-actions` / `files-inspector` / `transfer` / `trash` /
> `console` / `settings` / `preview` / `volume-drawer` / 各 `*-console`）是**消费方**：
> 它们不应包含可复用的通用逻辑 —— 发现可复用的，**上移到上表**。

## 二、收敛纪律（硬规则）

1. **先查表**：动手前确认能力表里是否已有同类实现；有则复用（含"少写一个适配层"）。
2. **缺口的正确姿势 = 扩展能力模块**：在上表对应模块加方法 + 补所有调用方 + 加/扩门禁；
   **不要**在视图里另造一份。
3. **同一语义只留一份实现**：出现第二份就是缺陷（不因"能跑、测试也绿"而合法）。
4. **`aria-*` / `role` 只是声明**：声明了不等于生效 —— 可访问性改动必须**真按键验证**
   （Tab / Shift+Tab / Enter / Esc），并读 `getComputedStyle` / `getClientRects` 判可见性。
5. **错误必须就地显示**；**「失败」与「空」是两个结论**，不得显示成同一个（`emptyGate`）。
6. **未知 ≠ 0**：字段缺失必须显示 `—`，禁止 `|| 0`（除非「字段缺失」与「值为 0」业务等价）。
7. **新增用户可见文案必须进 `ZH2EN`**（门禁会拦）。

## 三、对应门禁（自动强制，不靠记性）

| 门禁 | 守住什么 |
| --- | --- |
| `latest-usage-gate.test.js` | 所有列表加载带「最新请求胜出」守卫；**禁止自造代际计数器** |
| `i18n-coverage.test.js` | v2 全部 JS 的用户可见中文都在词典里；`formatDuration` 不编造数值 |
| `css-class-gate.test.js` | JS 用到的 class 在 CSS 里有定义（防"死类"） |
| `error-impl-single.test.js` | 错误文案等关键能力**只有一份实现** |
| `util-layer.test.js` | 工具依赖必须经 `v2util.dep()`（防网状依赖） |
| `web/e2e` 的 `TestV2A11y_*` / `TestV2I18n_*` / `TestV2Truth_*` / `TestV2Parity_*` | 键盘可达、对比度、焦点陷阱、语言、真值语义、v1↔v2 功能面 |
| `internal/archcheck` R6/R7/R19/R25–R27/R34/R36/R37/R38 | 后端作用域与能力复用（见 `AGENTS.md` 能力矩阵） |

## 四、历史教训（为什么有这张表）

| 事故 | 根因 |
| --- | --- |
| 检查器的 Meta 回读被更早的慢响应覆盖（1/6 flake，真实丢数据） | 列表加载**没有**过期响应守卫；而我修的时候**又造了一份** `gen/nextGen/isCurrent`，无视 `latest.js` 已有的 `track()` |
| 控制台分区读不到数据时一片空白 | 错误写到全局容器（用户看不见）+ 「失败」被显示成「空」 |
| 概览把「未知」显示成 0 | 一律 `|| 0`，把三态压成两态 |
| 7 个模态 Tab 逃出对话框 | `aria-modal` 只声明不强制；且 `trap()` 监听的是容器级（焦点离开后收不到事件） |
| `role="link"` 元素按 Enter 无反应 | 补了 `role` + `tabindex` 却忘了 `keydown` |
| 进度条 5 个视图全部不可见 | `.bar` 在 CSS 里**只有一条** `grid-column`，从未有基础样式 |

> 共同特征：**每一处都是"已有能力没被用上"或"能力有了但只接了一半"**。
> 这张表 + 门禁就是为了让"能力存在"和"能力被用"之间没有缝。
