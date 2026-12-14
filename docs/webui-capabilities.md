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
| **卷索引重建的异步轮询** | `web/static/v2/refresh.js` | `v2refresh.poll(vol, doneMsg)` | **唯一实现**（文件页 `pollRefresh` 与控制台「刷新卷」共用）；调用方先发 `?async=true`（服务端异步只支持单卷），本模块只负责轮询到 `running=false` + 结果 toast；上限 600×3s，超时只提示不重试 |
| **数量三态语义**（未知 / 0 / 有值） | `web/static/v2/count.js` | `v2count.badge(n)` / `.loaded(meta)` | **未知必须显示 `—`，禁止 `\|\| 0`**（#1493） |
| **分页 / 加载更多** | `web/static/v2/paging.js` | `v2paging.pageURL` / `pageMeta` / `loadedText` / `inferHasMore` | 列表分页统一走它，不要各页面自己算 total |
| **轮询门控**（路由 + 页面可见 + 用户开关） | `web/static/v2/poll-gate.js` | `v2pollGate.shouldPoll({prefix, hash, hidden, enabled})` / `.shouldRefreshOnVisible({wasHidden, …})` | 任何 `setInterval` 轮询都必须先过它（否则后台标签页白耗 QPS） |
| **错误文案**（服务端错误 → 用户语言 + 技术原文） | `web/static/v2/error-text.js` | `v2err.text` / `.tech` / `.classify` / `.describe` / `v2err.message(status, body)` | **所有 `catch` 都应经它**。`api.js` 用 `messageFrom` 归一响应体（JSON 的 `message`/`error` 优先；框架样板体 `404 page not found` / `405 method not allowed` → `HTTP <status>`），映射表给结论 + 下一步：`HTTP 404`⇒「该接口不存在（版本旧或未启用）」/`405`/`501`⇒「未启用」/`502`⇒「外部存储不可达」（可重试）/`503`/`500`；框架状态行（`404 page not found` / `502 Bad Gateway` …）一律降级为 `HTTP <status>`。**kind 决定行为**：`disabled`/`auth`/`invalid`/**`quota`**/**`unsupported`** 一律**不给「重试」**（重试必然同样失败）。`unsupported` 专指「接口不存在」（HTTP 404/405/501 归一而来）—— 与数据层面的 `notfound`（文件/任务不见了，刷新后可能就有）**必须分开**；写路径冲突（`目标路径已存在` / `目标路径已被同名文件占用`）归 `invalid` 并给出「换名或先删目标」的下一步。边界：**服务端手写的中文提示保留原文**（不编造）；**面向用户的错误文案必须是中文**（`pkg/server/errors.go` / `cloudtasks` 的消息常量 -- 门禁 `TestUserFacingErrorMessages_AreChinese`），仅日志专用的可保留英文；**状态码/行为判定不得依赖文案匹配**（哨兵 + `errors.Is`：`cloud.ErrTaskNotFound` / `ErrGroupNotFound` / `ErrFilenameConflict` / `ErrDuplicateURL` / `ErrNoOutput` / `ErrVolumeNotAssembled` / `ErrVolumeProtocolUndeclared` / `ErrSecretsVolumeTarget` / `ErrCannotCancel`；sclient 的纯 ECDH 告警是 `meshconn.ErrPureECDHOnly`）。门禁 **R72** `error_text_decision_gate_test.go`（例外只允许上游无类型化错误 + `sproxy:errtext-ok` 标记；含**自测**：合成样本断言识别 5 种形态、不误报 4 种安全写法）。另：`client.NotFoundError` 让「目标不存在」保留用户文案的同时满足 `errors.Is(err, ErrNotFound)`；同步失败分类 `sync.ClassifyError(err) → FileResult.ErrClass`（network/fatal）让「整批失败是否可重试」读字段而不是文案（历史持久化任务 `ErrClass` 为空 ⇒ 回落文本启发式）。视图侧的别名**兜底不得伪造结果**（不得硬编码 `retryable: true`，缺依赖时 throw）—— 否则加载顺序出错就会复活「给了假出路」缺陷。门禁 `i18n-coverage.test.js` + `error-status.test.js` + `error-impl-single.test.js`。 |
| **中英切换**（文本 + 属性 + 模板 + 前缀匹配） | `web/static/v2/i18n.js` | `v2i18n.t` / `.tp` / `.text` / `.setLang` / `.apply` / `.applyAttrs` | **新增用户可见文案必须进 `ZH2EN`**；门禁 `i18n-coverage.test.js`（字面量）+ `i18n-lookup.test.js`（查表分支）+ e2e `TestV2I18n_*`。**拼接型**三条判据：① 有数字 ⇒ 用 `#` 模板；② 无数字但「固定前缀 + 非中文尾部」（`已上传 <文件名>`）⇒ 前缀拆分（尾部含中文则**放弃**，避免中英混杂）；③ 多项拼接（≥3 段）⇒ **每项独立节点**，拼成一整串必然查不到 |
| **用户输入保护**（异步回填不得冲掉未保存编辑） | `web/static/v2/dirty-guard.js`（**唯一实现**；消费方：`files-inspector.js` / `config-console.js` / `settings.js`） | `v2dirty.allowPrefill(isDirty, {value, prefilled, force})` / `v2dirty.track()` → `mark()`/`reset()`/`dirty()` | **「框是空的」≠「没人正在动它」**：异步回填（GET 响应 / 迟到渲染）判据 = 「用户没动过 + 本次没预填过 + 当前为空」，显式 `force`（重新载入 / 保存后刷新）才覆盖。新增可编辑面板一律 `track()` + `allowPrefill`，**不得**再手写 dirty 判断 |
| **DOM 小工具 + 空态门控 + 表格体验** | `web/static/v2/dom.js` | `v2dom.el` / `.sel` / `.all` / `.enc` / `.pct` / `.emptyGate(id).rows(n)/unknown()` / `.emptyFilterHint` / `.scrollListIntoView` / `.syncTableLabels` / `.autoLabelTables` | **`emptyGate` 用于区分「失败」与「空」**：失败必须 `.unknown()` 隐藏空态（#1498/#1502），门禁 `empty_state_gate.test.js` 扫「catch 里设 error 却无 unknown()」。`emptyGate` 的 `subtext` 覆盖副说明（`.muted`）。**筛选后无结果 ≠ 没有数据**：`emptyFilterHint(label,{query,filtered})` 给出「没有匹配的结果 / 清除搜索或筛选条件」（文案不含变量 —— i18n 是整串查表）。**替换型列表操作（翻页/排序/筛选/搜索）必须 `scrollListIntoView`**（追加型「加载更多」不滚）。**窄屏卡片列名**：`autoLabelTables()` 在 `shell.wireUtils` 启动，按**表头**给 `cards-narrow` 的每格补 `data-label`（显式值优先、`.actions` 与空表头跳过、MutationObserver 只读结构只写属性） |
| **路径 / 名称校验**（提交前拦截） | `web/static/v2/files-ops.js` | `v2ops.*` | 文件操作前置校验统一走它（与后端校验口径一致） |
| **通知条**（去重合并 / 失败常驻 / `aria-live`） | `web/static/v2/toast.js` | `v2toast(kind, text)` / `v2toastCore` | **不要自己造通知 UI** |
| **内联状态横幅**（就地显示错误 + 技术原文 `title` + 可选「重试」） | `web/static/v2/banner.js` | `v2banner.show(box, text, {kind, tech, retry, fieldId})` | **错误必须显示在触发它的视图内**，不要写到全局容器（#1498）。`kind: 'warn'` 与 `'error'` 是**同一语义的两种写法**（都渲染警示样式 + `aria-live=assertive`）；`retry` 渲染行内「重试」按钮（失败后不必切页）；`fieldId` 关联到具体输入（`aria-invalid` + `aria-describedby`）。**所有视图的横幅必须委托它**（手写 `className='banner'` 会被 `error-impl-single.test.js` 按行为拦下，2026-12-05 由「按函数名」改为「按行为」判定 —— 此前 `setState`/`setGroupState` 等名字全部逃逸） |
| **模态对话框**（确认 / 输入 / 只读）+ 焦点陷阱 | `web/static/v2/confirm.js` | `v2confirm(opts, cb)` / `.open(opts, cb)` | **禁止 `window.confirm/prompt/alert`**；破坏性动作必须用它。**回调速必须返回 Promise**（`return api.json(...)`）—— 只有见到 Promise 才保持对话框打开、Ok 变「处理中…」并阻止二次提交；不返回 ⇒ 框秒关、慢操作无反馈且可重复提交（本会话返工 4 次，门禁 `confirm_promise_gate.test.js`）。**输入校验错误**：`#v2-confirm-err` 是 `role=alert` + `aria-live=assertive`，同时给输入框设 `aria-invalid`/`aria-describedby`（只说「哪个错」不够，还要说「哪个字段」） |
| **模态/浮层契约**（焦点陷阱 + 遮罩 + 焦点归还 + 背景滚动锁） | `web/static/v2/focus-trap.js` | `v2focusTrap.trap(el, doc, restoreTo)` / `.auto()` / `.markRestore(overlay)` / `.clearRestore(overlay)` / `.lockScroll(doc)` / `.unlockScroll(doc)` | `auto()` 按 `[aria-modal="true"]` **自动**挂载焦点陷阱，**并按声明同步遮罩**：`data-modal-backdrop="<selector>"`（与容器同生同灭）、`data-modal-restore="<selector>"`（关闭后焦点归还；三个静态对话框 `.modal-backdrop` 里的 `.modal` 也用它）。触发器不是固定元素时（预览由链接、帮助由快捷键触发）用 `markRestore()` 在「变可见之前」记录当前焦点。**声明不等于生效**：必须有 e2e `TestV2Overlays_BackdropFocusAndEsc`（遮罩覆盖视口 / 焦点进层 / Esc 归还 / 点层外关闭）。坑：`auto()` 的 `sync()` 会写 `hidden`，而 `hidden` 在观察列表里 ⇒ **只在值变化时写**，否则会自激微任务把主线程打满（页面 load 永不触发）。 **背景滚动锁**：`trap()` 建立时 `lockScroll`、`release()` 解锁（**按 document 引用计数**，`release` 幂等）—— 模态打开时背景不得滚动（触控板在模态内滚动会滚走背后页面）。 |
| **复制诊断信息**（剪贴板 + 降级提示） | `web/static/v2/copy.js` | `v2copy(...)` | 复制类动作统一走它 |
| **事项动作清单**（纯函数判据） | `web/static/v2/issue-actions.js` | `v2issueActions.actionsFor(item)` | 不要在视图里重写"能否重试/打包/预览"的判据 |
| **「下一步」建议**（纯函数） | `web/static/v2/overview-next.js` | `v2next.nextSteps(state, n)` | 只从真实数据推导，**不得编造** |
| **云端任务表格渲染** | `web/static/v2/cloud-table.js` | `v2cloudTable.render(...)` + `ct*` 系列 | 传输页与任务表引擎**共用**（控制台已无「云端任务」分区），改一处即可 |
| **认证**（SproxySig 凭据读写） | `web/static/v2/auth.js` | `v2auth` | 不要绕开它自己拼签名 |
| **注册与凭据录入**（简单 AK/SK / TOTP） | `web/static/v2/settings.js`（v2）+ `web/static/login.js`（v1） | `renderRegisterResultHtml(data)` / `applyWebLoginKeys` / `saveCreds` | **按响应分流**：`data.sk` 存在即简单模式（默认 `force_totp=false`）⇒ 必须展示**只返回一次**的 Secret + Key ID 并立即保存（v1 自动 `applyWebLoginKeys`，v2 自动 `saveCreds`）；**Key ID（skey_id）是 v2 签名必传**，手动 AK/SK 登录缺它只会得到 401；登录/保存后必须广播 `v2:identity` 让账户卡刷新（`nav-badges.js` 的 `refreshAccount`）。门禁 `login.test.js` + `nav-badges.test.js` |
| **删除降级（无回收站的卷）** | `web/static/v2/files-actions.js` | `deleteSingleWithHardFallback` / `batchDeleteWithHardFallback` / `askHardDelete` | 加密/远端卷没有回收站（服务端 `soft=true` 为 400）⇒ 页面必须**显式确认**（「该卷不支持回收站…是否彻底删除？」）后以 `soft=false` 重试；**禁止静默降级**（软删→硬删 = 不可恢复）。批量只重试「卷不支持回收站」的条目，其余结果原样保留。确认框用回调形态（`confirm-async` 门禁）。门禁 `v2_modal_dialog` e2e。 |
| **建卷表单（schema 驱动）** | `web/static/v2/volumes-console.js` + 后端 `GET /api/backends` | `fieldsForType` / `collectSchemaExtra` / `buildVolumeDialog` | **类型与字段必须来自 `/api/backends`**（静态列表仅首屏兜底）：写死类型会让 secretdata/secrets/ftp 在 v2 选不到；必填字段前端先拦一次（框内报错 + `aria-invalid` + 聚焦），高级 `key=value` 仍可覆盖。门禁 `volumes-console.test.js` + e2e `v2_volume_types_from_backends` |
| **上传并发池** | `web/static/v2/upload-pool.js` | `v2uploadPool` | 多文件上传的并发控制 |
| **分块上传**（断点续传） | `web/static/v2/upload-chunked.js` | `v2chunked` | 大文件上传统一走它 |
| **拖拽上传** | `web/static/v2/drop-upload.js` | `v2dropUpload` | 不要自己绑 `dragover`/`drop` |
| **未完成上传本地记录 + 自动续传** | `web/static/v2/pending-upload.js` | `v2pending*` | IndexedDB 记录 + 续传判定 |
| **侧栏徽标**（数量 + 未知态） | `web/static/v2/nav-badges.js` | `v2nav` | 与 `v2count` 配合 |
| **文件列表纯函数**（排序 / 过滤 / 解析 / 格式化） | `web/static/v2/files.js` | `v2files` | 视图只做 DOM，不要在视图里写解析逻辑 |
| **v1 复用模块的文案**（`web/static/cloud-tasks.js` 等） | `web/static/v2/i18n.js` 的 `ZH2EN` | — | v2 页面直接 `<script src="../xxx.js">` 复用 v1 模块 ⇒ 这些文件里的中文**不在** `i18n-coverage` 扫描面内，必须由运行时 e2e `TestV2I18n_NoChineseWithRealDataInEnglish` 兜底（实测抓出云端任务 5 个动作按钮漏翻） |
| **JSON 集合契约**（空集合是 `[]` 不是 `null`） | 后端 `pkg/files`（`paginateEntries`）/ `pkg/server`（各列表 handler） | — | 所有列表类响应必须序列化成数组。**已修 8 处**（2026-12-03 独立端口部署实测，空实例）：`/api/files`、`/api/trash`、`/api/volumes/user`、`/api/secrets`、`/api/cloud/tasks`、`/api/cloud/groups`、`/api/sync/conflicts`（+ `paginateEntries` 出口统一）。**门禁**：`TestCollectionEndpoints_EmptyIsArrayNotNull`（空实例逐个端点断言 ⇒ 表驱动，新增列表端点要加进 `collectionEndpoints` 表）+ 逐点单元用例 `TestPaginateEntries_EmptySliceIsNotNull` / `TestTrashList_EmptyIsEmptyArrayNotNull` / `TestListUserVolumes_EmptyIsEmptyArrayNotNull` / `TestSyncConflicts_EmptyIsEmptyArrayNotNull`。**踩坑**：夹具里「永远有数据」或「走了错误分支提前回 `[]`」都会让这类缺陷假绿 —— 必须用**空目录 + 真实装配**（`newTestServerWithAllRoutes`），部署实测是最省力的发现方式。 |
| **配额与等待队列视图** | `web/static/v2/volumes-console.js` | `renderQuota` / `renderQuotaWait` / `quotaKindLabel` | **三态语义必须保真**：`has_quota=false` ⇒「未知」（不当 0）、`partial=true` ⇒ 标 `≥`、`capacity<=0` ⇒「不限」；`wait.volumes=0` ⇒ **无观测面**（显式说明「未启用等待队列」，绝不渲染 `waiting:0` 冒充「零等待」）；`kind` 是 `storage`/`wrapper` 可读名（控制字符 = 后端把 uint8 枚举当字节串，见 #1573） |
| **链式下载行解析** | `web/static/v2/chain-download.js` | （module.exports） | `URL` / `URL<TAB>文件名` 解析唯一实现 |
| **云任务动作编排** | `web/static/v2/cloud-ops.js` | （module.exports） | 纯函数 + 请求编排 |
| **快捷键 + `aria-live` 播报 + 命令面板** | `web/static/v2/keyboard.js` | （module.exports） | `announce()` 是播报唯一入口。命令面板是 combobox 模式：`role=combobox` + `listbox`/`option` + **`aria-activedescendant` 指向当前高亮项**（只设 `aria-selected` 读屏不会朗读，按 ↑↓ 等于无反馈）；空结果给 `role=status` |
| **长文本适配容器宽度**（不产生横向滚动） | `web/static/v2/components.css` `.table td.clip` + 各视图 | `td.clip`（`overflow-wrap:anywhere` + 子元素 `max-width:100%`） | **四张表的用户长文本单元格都必须带 `clip`**：文件表名称、任务表名称、回收站名称、事项表「路径/说明」。判据：`scrollWidth <= clientWidth + 1`（实测缺陷：204 字符 URL 把事项表撑到 2038px／容器 1082，控制台出现横向滚动条）。**禁止**把断行规则写在媒体查询里（桌面端同样需要）。门禁 `longtext_wrap.test.js` + e2e `v2_longtext_wrap`。 |
| **事项「说明」限 3 行** | `web/static/v2/console.js` + `components.css` `.ipath-detail` | `-webkit-line-clamp: 3` + `title` 全文 | 长 detail 会把一行撑到 312px（7 行要滚两屏）；完整内容走 `title` 与「复制诊断」。 |
| **预览标题换行 + `title`** | `web/static/v2/preview.js` `setTitle` + `components.css` `.preview header b` | `flex: 0 1 auto`（**不 grow**）+ `overflow-wrap:anywhere` | 127 字符文件名在 1400px 下仍被裁 158px 且无 `title` ⇒ 全名无处可看。标题**不得 grow**：grow 会把头部按钮推到最右、压住 `#v2-pv-float-close` ⇒ 头部「关闭 ✕」点不到；头部右侧留 `58px` 给浮动关闭。 |
| **详情面板「点击即反馈」** | `web/static/v2/console.js` `showTaskDetail` | 面板先开 + `pre=加载中…` + 栅格清空 | 此前 `box.hidden = false` 要等响应回来 ⇒ 慢后端点「详情」几秒无反应；失败时栅格仍显示**上一条任务**的字段（张冠李戴）。 |
| **卷详情「失败 ≠ 暂无可调配置」** | `web/static/v2/volume-drawer.js` `clearDetail()` | 清概览 kv + 分区卡片 + 隐藏空态 | 失败分支原调 `renderDetail({})` ⇒ 渲染「此卷暂无可调配置」+「容量 不限」，与错误横幅同时出现（两处说不同的事，且后者是编造的）。 |
| **加载占位行标记 `data-loading`** | `web/static/v2/dom.js` `showTableLoading` | `tr[data-loading="1"]` | 占位行也是 `<tr>` ⇒ 「等到某行出现」的等待条件会被它立刻满足（实测 12 个 e2e 因此假失败）。e2e 一律用 `tr:not([data-loading])` 等真实数据行。 |
| **列表「加载中…」占位（唯一实现）** | `web/static/v2/dom.js` | `showTableLoading` / `clearTableBody` / `loadingState(tbody, emptyId, cols)` | 首帧 tbody 空 + 空态 hidden = **纯空白**（用户以为「没有数据」）；先渲染空态又会在慢网络闪「暂无…」。`loadingState` 只在**表体还没有行**时插占位（轮询视图保留旧数据、不闪），并隐藏空态；失败分支 `render([])` 清掉占位。已接入 8 个列表（shares/audit/notify/access/volumes(system)/trash/tasks/issues）+ 控制台卷表（`console.js` 只委托）。门禁 `loading_states.test.js` + e2e `v2_loading_states`。 |
| **配置保存的字段摘要 + 基线规范化** | `web/static/v2/config-console.js` | `formatDiffSummary` / `FIELD_LABELS` / `fill()` 基线取 `collect()` | 保存成功后横幅列出「已提交：日志级别…（共 N 个字段）」、toast 带数量（此前只有一句「配置已更新」，改错字段无从察觉）。**基线必须是「表单此刻显示的规范化值」**：服务端对未配置项返回空串（如 `log_format:""`）而表单显示默认 `text`，用原始 JSON 当基线会把「没配置」当改动 —— 实测只改日志级别却连带提交 `log_format`。摘要文案走**整句模板**（`{{names}}（共 {{n}} 个字段）`），拼接会被 i18n-coverage 报碎片。门禁 `config_diff_summary.test.js` + e2e `v2_config_diff_summary`。 |
| **配置分区「未保存的改动」标记** | `web/static/v2/config-console.js` | `markDirty()` / `clearDirty()` / `syncDirtyBadge(on)` + `data-dirty` | 编辑任一字段 ⇒ 保存按钮旁立刻显示「未保存的改动」（pill）+ 分区 `data-dirty=1`；保存成功 / 「重新载入」/ 成功回填 ⇒ 清除。**记脏/清脏只有这两个出口**（直接改 `cfgEdits` 会与标记脱节，门禁按出现次数拦）。此前 dirty 只用于阻断异步回填，用户改完界面毫无变化。门禁 `config_dirty.test.js`。 |
| **能力未启用 / 读取失败的单一口径** | `web/static/v2/mesh-console.js`（Hub） | `loadHub` 失败分支 | 失败时**只留横幅**并隐藏空态与统计：横幅区分「未启用」（404/501/503，附 `hub.enabled: true` 出路）与真失败；空态「没有已注册节点」只在**已启用且确实无节点**时出现（不得与横幅同时出现，也不得把「读不到」说成「没有节点」）。RTT 同一含义只一种写法（`rttLabel`：`null`/负数一律「未采样」）。门禁 `hub_states.test.js`。 |
| **窄屏分区左栏 = 抽屉（关闭态 `inert`）** | `web/static/v2/console-nav.js` | `syncRailInert()` | ≤899px 时左栏用 `transform: translateX(-100%)` 移出屏幕，但 **transform 不影响 Tab 序列** ⇒ 关闭态必须 `inert`（否则 Tab 走进 x≈-288 的不可见按钮，「焦点消失」）；桌面常驻 ⇒ 移除 `inert`。顺序纪律：打开时 `st.openDomain → syncRailInert → focus`；关闭时 `releaseTrap → openDomain=null → syncRailInert → 还焦点给切换按钮`。MQ 跨断点重算。门禁 `nav_focus.test.js` + e2e `v2_nav_focus`。 |
| **路由 / 分区切换后焦点归位** | `shell.js` `restoreFocusOnRoute` + `console.js` `restorePaneFocus` | 焦点丢失判定 + 目标可见性检查 | 单页应用切路由只是切 `hidden` ⇒ 键盘用户按 `g c` / `Alt+1…9` / 命令面板跳转后焦点掉回 `<body>`，下一次 Tab 从文档开头重来。**只在焦点确实丢了**时接管（`body` / 已隐藏面板内 / 停在页面标题上）；鼠标点导航时焦点在导航按钮上 ⇒ 不抢焦点。目标必须**此刻可见**（跨域跳转时本域 panel 可能还没显示，对隐藏元素 focus 会被丢弃 ⇒ 兜底页面标题）。 |
| **卡片内动作按钮左对齐** | `web/static/v2/components.css` | `.table.cards-narrow td.actions { justify-content: flex-start }` | 桌面动作列是 `flex-end` 右对齐；卡片态只写 `text-align: left` **对 flex 无效** ⇒ 768px 卡片里按钮贴右、与卡片其它行不一致（实测按钮左偏移 = 单元格宽-按钮宽）。门禁 `cards_layout.test.js` 断言该规则。 |
| **紧凑布局单一断点（≤899px）** | `web/static/v2/components.css` | 卡片化媒体块 | 卡片化断点从 760 提到 **899**，与「左栏变抽屉」同阈值：761–899（iPad 竖屏 768 就在这段）此前既非卡片也非宽松桌面 ⇒ 云任务表 6 列被迫横向滚动 **130px** 才看得到操作列。顶栏收紧/隐藏密度切换仍留 ≤760（与卡片无关）。 |
| **表格主信息列最小宽 + 动作列折行** | `web/static/v2/components.css` + `index.html`（任务表动作列 `width:1%`） | `td.name{min-width:180px}`、`td.actions{flex-wrap:wrap;min-width:220px}` | 动作列 `nowrap` + 按钮多（任务行最多 6 个）时，auto 布局把「任务」列抢成竖条：实测 **1400px 下只剩 64px**、1024px 下 36px 且整表溢出 98px。折行后（1400）名称 64→**384px**、1024 整表不再溢出，行高 101px。 |
| **接入指引长值断行** | `web/static/v2/components.css` | `.kv-list .kv > code/span:not(.k)` | 值是一长串（`sclient --server https://…`、WebDAV URL），flex 子项按内容硬撑 ⇒ 平板两列时整块溢出 **55px**。`min-width:0` + `overflow-wrap:anywhere`。 |
| **状态色文字变体（`--ok-text` / `--warn-text` / `--bad-text` / `--info-text`）** | `web/static/v2/tokens.css` + `components.css` | pill / 进度格 / 阶段条 / 徽标 | 状态色当**小字**压在同色 12–18% 混色底上，浅色主题实测只有 **4.01–4.30**（hover 行最差）⇒ 不合格。浅色四值按「pill 12% × 三种底色 + 进度格 16–18% × surface-2 全部 ≥4.6」反算；深色沿用（已 ≥4.71）。**背景/边框仍用原始状态色**（非文字 3:1）。门禁 `tokens_contrast.test.js` 用 `mixHex` 复算并禁止 `color: var(--ok)` 这类回退。 |
| **焦点环对比度（`--ring` 内圈实色）** | `web/static/v2/tokens.css` | `--ring` | **内圈必须实色**：此前是 22%（浅）/32%（深）半透明强调色 —— 与底色对比仅 **1.33 / 1.66**（WCAG 1.4.11 / 2.4.11 要求非文字指示器 ≥3:1）⇒ 键盘用户其实看不清焦点。现为 `0 0 0 2px <实色>, 0 0 0 5px <柔光>`：浅色内圈 `--accent-text`（6.02）、深色 `--accent`（5.99）。门禁 `tokens_contrast.test.js` 解析 `--ring` 首色标并断言 ≥3:1 + 禁止退回半透明内圈。 |
| **文字对比度 token（`--accent-text`）** | `web/static/v2/tokens.css` + `components.css` | `--accent-text` | **小号强调文字**必须用它：浅色主题 `--accent` 在 hover 行（`--surface-3`）只有 **4.19**、`--surface-2` 上 4.46（< 4.5）；`--accent-text`（#4a52d8）在四种底色 5.27–6.02。图标/边框/背景仍用 `--accent`（非文字只需 3:1）。`.sort-mark` 与 `.pg-unknown`（强调字压 accent 混色底仅 3.54）已改。门禁 `tokens_contrast.test.js` 直接**解析 tokens.css 十六进制**算对比度，改色值即红。 |
| **任务行「产物已清理」徽标** | `web/static/v2/cloud-table.js` `artifactsBadge` + `web/static/cloud-tasks.js`（文案唯一来源） | `ctArtifactsLabel` / `ctArtifactsTitle`（`var`，classic script 顶层 `const` 不挂 window） | 产物按保留策略清理后记录仍在、状态仍「已完成」⇒ 列表里看不出内容已没（服务端 plan 只剩「换链接重下」，解释只在详情）。行内徽标 + `title` 说明；文案/提示复用同一份来源，禁止两处措辞漂移。门禁 `artifacts_badge.test.js` + e2e `v2_artifacts_badge`。 |
| **文件页搜索词入 URL** | `web/static/v2/files-view.js` | `queryFromHash` / `hashForSubdir(subdir, q)` / `syncSearchHash` / `applyQueryFromHash` | 搜索 = `#/files[/<dir>]?q=…`（`replaceState`，与任务表/事项表同一口径）：刷新、复制链接、回退都还过滤得住。**`subdirFromHash` 必须先剥 `?q=`**（否则查询串污染目录段）。此前文件页是唯一「搜索词只存内存」的列表。门禁 `files_search_hash.test.js` + e2e `v2_files_search_hash`。 |
| **HTML 转义（唯一实现）** | `web/static/shared/html.js` | `sharedHtml.esc(s)`（转义 `& < > " '`） | 收敛前：旧版页面有 **8 份** `escHtml`，且语义分裂 —— 4 份转义 5 个字符、4 份**漏单引号**（属性用单引号包裹时会注入）。现在两个页面都在**最早**加载该脚本；各文件只做一行绑定（浏览器取 `window.sharedHtml`，node 取 `require`）。门禁 `convergence.test.js`（扩展）。 |
| **写操作在途保护（唯一实现）** | `web/static/v2/inflight.js`（`guard`）+ `v2/dom.js`（`inflightGuard` 委托） | `dom.inflightGuard(btn, fn, opts)` | 收敛前：9 个视图各写一份「有 v2inflight 就用 guard，否则直接执行」——容错策略分散 ⇒ 「未装配时是否仍执行」会漂移。容错统一在 dom（经 `v2util.dep('inflight')` 取，符合 L0b 工具依赖纪律）。 |
| **批量写操作的逐项结果** | `web/static/v2/files-ops.js`（`batchFailSummary`）+ `files-actions.js` | `batchFailSummary(results, max)` | 批量重命名部分失败此前只 toast「成功 1/2」——**知道有一项没过，却不知道是哪一项、什么原因**。现在气泡列前 3 条「文件名（原因）」+「另有 N 项」，完整清单进 `title`。**踩坑**：调用方曾用 `var ops = items.map(...)` 遮蔽模块级 `ops`（`window.v2ops`）⇒ `ops.batchFailSummary is not a function`，整个批量重命名失败；门禁锁「不得用 `ops` 做局部名」。 |
| **状态横幅渲染（唯一实现）** | `web/static/v2/banner.js` | `show(box,text,opts)`（原语）/ `bind(id)`（固定目标）/ `writeById(id,text,kind,tech,extra)`（运行时目标） | 收敛前：**12 份实现**（9 个视图各抄一份 `banner(text,kind,tech)` 只差 boxId，另有 3 处直接 `show(el(id),…)`）、**三种参数顺序**（`(kind,text,…)` / `(id,text,kind,tech)` / `(text,kind,tech,boxId)`）。视图里再出现 `v2banner.show(`＝又抄一遍「查元素 + 造 opts」。`kind:'error'` 与 `'warn'` 同义（show 内统一），`retry`/`fieldId` 经第 4 参传入。门禁 `convergence.test.js` + `error-impl-single.test.js`。 |
| **模板替换（唯一实现）** | `web/static/v2/dom.js`（`tp`）+ `v2i18n.tp`（权威） | `dom.tp(tpl, params)` | 收敛前：`config-console.tp` / `trash.tpText` / `cache-pools.cacheTp` 三份同形实现。`dom.tp` 优先委托 `v2i18n.tp`，缺失时（node 单测 / v1 页面）本地替换。**`cache-pools.js` 被 v1 页面共享**，保留唯一兜底但优先委托 `dom.tp`。 |
| **动态模态的「对话框契约」** | `web/static/v2/files-actions.js`（`buildDialog` / 批量重命名）+ `volumes-console.js`（创建用户卷） | `role=dialog` + `aria-labelledby`（或 `aria-label`）；Esc 关闭；校验/服务端失败写**框内** `role=alert` + `aria-invalid` + 聚焦字段 | 三条实测缺陷（2026-12-13）：①`role=dialog` 无可访问名 ⇒ 读屏只报「对话框」；②「批量重命名」「创建用户卷」**Esc 关不掉**；③创建卷的校验与 400 都写页面级 `banner`，被模态遮罩挡住 ⇒ 点「创建」后框内一片安静。**模态内的错误不得用页面横幅承载**（用户看不到，且同一错误两处呈现）。门禁 `modal_dialog_contract.test.js` + e2e `v2_modal_dialog`。 |
| **任务详情必须给出「记录保留至」** | `web/static/cloud-tasks.js`（`ctDetailFields` + `ctTimeOr`，纯函数） | `ctTimeOr(v)`：零值（Go `0001-01-01`）与缺失一律 `-` | 缺陷（2026-12-13 实测）：详情里只有「产物保留（按保留期自动清理）」，**用户无法知道还能存在多久**（服务端 `expires_at` 明明有值）。现在固定字段补「记录保留至」；零值必须显式判掉，否则「从未设置」会显示成 `0001-01-01`（假时间）。门禁 `cloud-tasks.test.js` + e2e `v2_task_detail_ttl`。 |
| **浮层统一跟路由关闭 + `v2confirm` 回车必须真的提交** | `web/static/v2/dom.js`（`onRouteAway`，**唯一实现**）+ `files-inspector.js` / `settings.js` / `keyboard.js`（cmdk）/ `confirm.js` | `v2dom.onRouteAway(fn)`（hash 真变化才回调） | 缺陷（2026-12-13 实测）：设置面板 / 命令面板 / 确认框打开后切路由**都留在新页面上**（上批只修了抽屉）；另 `confirm.js` 写的是 `d.activeElement`（`d` 未声明）⇒ **每次回车抛 ReferenceError**，带输入框的确认框（新建 Secret）**回车不提交**。现在四处统一走 `v2dom.onRouteAway`；确认框回车判断改用 `document.activeElement`。L1 工具经 `v2util.dep('dom')` 取依赖（不直连 `window.v2dom`）。门禁 `overlay_route_away.test.js` + e2e `v2_overlay_route_away`。 |
| **200% 文字缩放可达性（实测基线）** | — | — | 2026-12-13 实测：`html{font-size:32px}`（默认 16px 的 200%）下**12 个路由页面/表格横向溢出均为 0**；812×375 视口下设置面板 `.sheet-body` 可滚动（clientH 247 / scrollH 804）⇒ 保存按钮可达；抽屉 meta 面板控件与保存按钮均在视口内。 |
| **路由离开时关闭浮层（详情抽屉）** | `web/static/v2/files-inspector.js`（`onRouteAway`）+ `focus-trap.release` + `v2dom.focusRegion` | `hashchange` 监听；`#/files` 前缀内保留 | 缺陷（2026-12-13 实测）：文件页打开「详情」后切到回收站/控制台，**抽屉仍然开着**（遮罩盖住新页面），焦点还被放到它的关闭按钮。现在离开文件视图即 `close(true)`；有未保存 Meta 修改时 toast **明确告知已丢弃**（不静默）；`releaseTrap` 会把焦点还给已隐藏的行内按钮 ⇒ 用壳层同一兜底 `dom.focusRegion(#v2-title)`。门禁 `drawer_route_away.test.js` + e2e `v2_drawer_route_away`。 |
| **筛选状态进 URL（三页同口径）** | `web/static/v2/console.js`（`taskParams`/`issueParams` + `syncTaskHash`/`syncIssueHash` + `applyTaskParams`/`applyIssueParams`）、`audit-console.js`（`syncHash`/`applyParams`） | `paneHash(section)` 按分区带参数；交互后 `history.replaceState`；深链进来先回填再**规整** | 缺陷（2026-12-13 实测）：只有传输页把筛选写进 URL，**事项页**刷新/后退/分享会丢筛选（两页都有「筛选无结果」空态，行为却不一致）。现在 `paneHash('issues')` 带 `q`/`status`；筛选变化与「清除筛选」都同步；从深链进来先回填控件再 `syncIssueHash()` 规整（空参数/非法值不留在地址里）。门禁 `issues_filter_hash.test.js` + e2e `v2_issues_filter_hash`。 |
| **筛选无结果时的「清除筛选」出路** | `web/static/v2/dom.js`（`emptyFilterHint` + `applyEmptyHint`，**唯一实现**） | `emptyFilterHint(label, {query, filtered, onClear})` → `applyEmptyHint(el, hint)` 渲染 `[data-empty-clear]` | 缺陷（2026-12-13 实测）：传输页 / 事项页 / 回收站三处空态的副说明都写着「清除搜索或筛选条件可查看全部」，**却没有按钮** —— 用户得自己挨个清搜索框和下拉。现在 `onClear` 存在时渲染按钮（每次重建、无 action 时移除残留）；清除必须同时复位**状态 + 控件显示值 + URL**（筛选进 URL ⇒ 不清就与界面不一致）。门禁 `empty_filter_clear.test.js` + e2e `v2_empty_filter_clear`。 |
| **命令面板键盘（combobox 全套）** | `web/static/v2/keyboard.js`（`onKeyDown` / `closePalette`） | ↑↓ 环绕、**Home/End**、`aria-activedescendant`、Esc 关闭 | 缺陷（2026-12-13 实测）：① 只有 ↑↓，长列表要按十几次；② 关闭时 `palette.restore` 常是 `<body>`（Ctrl+K 打开无触发元素）⇒ `focus()` 静默失败、焦点掉到 body。现在 Home/End 跳首末项；关闭时 `restore` 为 body/已卸载/不可见 ⇒ 兜底到 `#v2-cmdk-open`。门禁 `palette_keys.test.js`。 |
| **空目录可执行出路（上传 / 新建目录）** | `web/static/v2/files-view.js`（`setState` 判据）+ `files-actions.js`（委托）+ `index.html`（`#v2-files-empty-upload`/`#v2-files-empty-mkdir`） | 只在「真的空」（`empty` 且无 tech 标记）显示 | 缺陷（2026-12-13 实测）：空目录只有一句「此目录为空，可上传文件或新建目录。」**却没有任何按钮** —— 首次使用最容易卡住（`0 / 0 项` + 一大片空白）。按钮**委托**到工具栏既有动作（`#v2-upload-open` / `#v2-mkdir`），不新增第二套实现；搜索 0 匹配时**不显示**（用户该改关键词/重建索引）。门禁 `files_empty_actions.test.js` + e2e `v2_empty_dir_actions`。 |
| **编辑面「有改动才可保存」+ 保存后回到禁用** | `web/static/v2/dirty-guard.js`（`track`/`allowPrefill`）+ `settings.js`（`syncSaveByDirty`/`syncTunnelSave`/`syncPrefsSave`）+ `inflight.js`（`opts.afterRestore`） | `syncSaveByDirty(btn, dirty)`；`inflightGuard(btn, fn, {label, afterRestore})` | 缺陷（2026-12-13 实测）：设置面板的「保存隧道开关/保存删除设置」**恒可点** ⇒ 没改也提交 + toast「已保存」= 虚假反馈。现在判据是**「当前值是否偏离基线」**（改一下再改回去不算改动），基线在回填/保存后跟进。★ `inflightGuard` 的 `restore()` 会用点击时记录的 `prevDisabled` 无条件写回 ⇒ 保存成功后按钮又变可点 ⇒ 必须传 `afterRestore` 再同步一次。回填走 `allowPrefill(dirty, prefilled)`，挡住「保存前发出、保存后才回来」的 GET。门禁 `settings_dirty.test.js` + e2e `v2_settings_dirty`。 |
| **批量写操作的逐项结果（两处共用一份）** | `web/static/v2/files-ops.js`（`batchFailSummary`）+ `files-actions.js`（文件批量重命名）+ `console.js`（`finishBatch`，云端任务批量动作） | `batchFailSummary(results, max)` 兼容 `{filename,success,message}` 与 `{task_id,ok,error}` | 缺陷（2026-12-13 实测）：云端任务批量重试部分失败只给「已处理 1/2 个任务（首个原因）」——**看不出是哪一条**失败。现在保留服务端 `results[].task_id`，走同一份汇总输出「…；失败 cloud-B（状态不允许重试）」。**「最近操作」改存模板 + 参数**（`recordOp(tpl, params)`），切语言时重渲染 ⇒ 英文模式不再残留中文。门禁 `files-ops.test.js` + `batch_result_summary.test.js` + `i18n_dup_keys.test.js`（重复键棘轮 30→28）+ e2e `v2_batch_partial_fail`。 |
| **「加载更多」后焦点落在新行** | `web/static/v2/files-view.js` | `state.focusAfterAppend` + `dom.setRowFocus` | 缺陷（2026-12-13 实测，243 项列表）：点「加载更多」后按钮随「没有更多」隐藏 ⇒ 焦点掉到 `<body>`，键盘用户要从页首重新 Tab。现在：点击时记录「焦点是否在按钮上 + 新数据起始索引」，追加完成后把焦点放到**新加载的第一行**（行已不存在时 `setRowFocus` 自返回 false，不抢焦点）。门禁 `load_more_focus.test.js` + e2e `v2_load_more_focus`。 |
| **深色主题的页面级对比度（实测口径）** | `web/static/v2/tokens.css`（token 层）+ 各视图 | 探针：`getComputedStyle` 取前景、沿祖先合成实际背景（alpha 混合）算 WCAG 对比度 | 2026-12-13 逐路由实测：**15 个路由 × 深色主题 0 处不达标**（此前 #2287/#2294/#2301 的 token 修复在页面级得到确认）。口径：背景必须**逐层合成**（`rgba` 叠加、hover 换 surface），不能用「最近的非透明背景」。 |
| **上传的暂停/继续/取消要播报 + 状态诚实** | `web/static/v2/files-actions.js`（`uploadChunkedFile` 的 pause/cancel 与 `run()`） | `announceUpload(uploadSay('正在暂停 {{name}}'))` 等 | 缺陷（2026-12-13 实测）：暂停/继续/取消**全都没播报**；且点「暂停」立刻把按钮写成「已暂停」——而取消要等当前分块返回（算校验和阶段甚至不可中断），实测点完 6 秒仍在跑 ⇒ **虚假状态**。现在：点击即播「正在暂停」并把按钮显示为「暂停中…」，真实进入 paused 才变「继续」并播「已暂停」；恢复播「继续上传」；取消播「已取消上传」。门禁 `upload_announce.test.js`。 |
| **文件页勾选「刷新保留 / 导航清空」** | `web/static/v2/files-view.js`（`load()` 的 `viewKey` / `renderRows` / `buildRow` / `pruneSelection`） | `state.selected` + `state.viewKey`（`子目录|搜索|排序`） | 缺陷（2026-12-13 实测）：`renderRows` 无条件 `state.selected = {}` ⇒ 勾 2 项后点「刷新」或上传一个文件，选中被**静默清空**（勾 10 项准备批量删除，中间刷新一下就白勾）。现在：指纹**变化**（换目录/搜索/排序）⇒ 清空；**不变**（纯数据刷新）⇒ 保留，并在 `buildRow` 里把勾选状态画回来；保留后 `pruneSelection()` 剔除已被删/改名的幽灵项。**指纹不能含 `volume`**（它由 `loadVolumes` 异步确定，首次为空、之后变 `default` ⇒ 假变化导致误清空）；切卷属于导航，在 `#v2-volume` 的 change 里显式清空。门禁 `file_selection_persist.test.js` + e2e `v2_selection_persist`。 |
| **重渲染后焦点回到「同一控件」**（不是降级成整行） | `web/static/v2/dom.js`（`captureRowFocus` / `restoreRowFocus` / `elemSignature`） | 记「行键 + 行内控件签名（tag\|id\|data-action\|class + 序号）」 | 传输页 5s 轮询、事项表刷新都会**整表重建**：此前只记行键 ⇒ 焦点从行内「详情」按钮**降级成整行**（再按 Enter 触发的是行主操作，不是刚才那个按钮）。文件页刷新同理（此前掉到 `<body>`）。行/控件已消失 ⇒ **不抢焦点**。门禁 `row_focus_restore.test.js` + e2e `v2_focus_persistence`（三个用例都用 MutationObserver/真实预览路径确保「确实重渲染过」，否则变异测不出来）。 |
| **媒体控件自己吃方向键** | `web/static/v2/preview.js` | keydown 里先排除 `VIDEO`/`AUDIO` | `<video controls>` 的 ←/→ 是快退/快进；被预览的「上一张/下一张」抢走会**直接换文件**（实测：聚焦视频按 ←，当前视频丢了）。排除判断必须早于切换分支。门禁同上。 |
| **文件选择入口必须键盘可达（真实按钮）** | `web/static/v2/index.html`（`#v2-upload-open` / `#v2-cs-tasks-import-open`）+ `files-actions.js` / `console.js` 接线 | 触发器 = `<button>` → `input.click()` | 判据：**`<label for>` 代理 hidden file input 等于键盘不可达**（label 不在 Tab 序列、input 是 hidden）⇒ 文件页「上传」与传输页「导入 TSV」此前**完全无法用键盘触发**（2026-12-13 逐路由按 Tab 实测）。禁用态用 `aria-disabled`（不是原生 `disabled`：后者会把按钮移出 Tab，读屏听不到原因），点击时给理由 toast。门禁 `file_trigger_focusable.test.js` + e2e `v2_file_triggers`。 |
| **英文模式不得残留中文（拼接句 / 整句错误）** | `web/static/v2/error-text.js`（整句优先）、`v2/trash.js` + `web/static/cache-pools.js`（`tpText`/`cacheTp`）、`web/static/cloud-tasks.js`（`ctStageName`） | `format()` 先查 `text —— hint` 整句；计数/耗时用**整句模板 + 命名占位符**；阶段名渲染期取语言（`v2:lang` 后重渲染详情并重跑 `v2i18n.apply()`） | 判据：**拼接句在英文模式下永远命中不到词典**（`1 / 1 项（卷 default）`、`落盘 0 次（峰值 …）`、`○ 解析`）。阶段条不能靠「符号 × 阶段」组合词条，也不能用 `data-i18n`（会与通用词条如 `"校验": "Checksum"` 互相覆盖）。错误横幅分段翻译会产出中英混排 ⇒ **整句优先**。门禁 `en_leftovers.test.js` + e2e `v2_en_leftovers`。 |
| **终态任务的阶段字段叫「最后阶段」** | `web/static/cloud-tasks.js` | `ctStageFieldLabel(status)` | 失败/已取消任务的 `diagnostics.stage` 是**最后一次运行**留下的记录；此前沿用「当前阶段」⇒ 详情里同时出现「状态 失败」与「当前阶段 下载中」，自相矛盾。 |
| **非 Latin-1 文件名的上传路径头** | `web/static/v2/files-ops.js`（`uploadHeaders` / `isHeaderSafe`）+ 服务端 `pkg/files/write.go`（`uploadTargetPath`） | `X-File-Path` / `X-File-Path-Enc` | 浏览器请求头只接受 ISO-8859-1：中文/日文/emoji 名放进 `X-File-Path` 会让 `fetch` 抛 TypeError（界面只显示浏览器内部错误，而中文是主要文件名语言）。纯 ASCII 仍用明文头；否则改发 `X-File-Path-Enc`（`encodeURIComponent`），服务端解码后落盘（**保留子目录** —— multipart 的 `filename` 会被 Go 归一成 base）。编码非法 ⇒ 400，不静默回退。门禁 `files-ops.test.js` + Go `TestUploadPathEnc*` + e2e `v2_unicode_names`。 |
| **分享链接只有一处呈现** | `web/static/v2/files-inspector.js`（`createShare` / `loadShares`） | `#v2-share-list [data-share-token]`（含「复制 / 撤销」）；`#v2-share-result` 不再重复同一 URL | 创建后同一链接曾同时出现在「已创建：<url>」和列表项里，而没有按钮的那一条更显眼（用户只能手动选文本）。现在：toast + 播报「已创建分享」，链接只在列表；**焦点直接落到新链接的「复制」按钮**（创建 → 回车即复制）。有效期走 `formatTime` 本地化（此前直接显示 RFC3339 `2026-12-19T21:28:55+08:00`）。 |
| **深链与界面必须一致（跨域分区纠正）** | `web/static/v2/console.js` | `parseConsoleHash()` 的 `redirect` + `queryOf(params)` | 分区属于**另一个域**时（`#/console/cache`、`#/console/config`、`#/console/verify`）必须跨域纠正到 `#/system/<section>` 并**保留查询参数**；此前静默回落本域默认值 ⇒ 界面是「概览」而 URL 停在错地址，刷新/收藏/分享全部指向与所见不符的页面。入口两处（`hashchange` + 首帧）都走同一条纠正。门禁 `deeplink_consistency.test.js` + e2e `v2_deeplink_consistency`。 |
| **审计筛选进 URL** | `web/static/v2/audit-console.js` | `syncHash()` / `applyParams(params)`；`setPane` 传 params | 与文件搜索（#2276）、传输筛选同口径：`#/system/audit?action=…&limit=…`。此前筛选只在内存 ⇒ 刷新/复制链接/后退全丢，用户以为「筛选没生效」。「重置」也要同步 URL，否则刷新把旧筛选带回来。默认值（`limit=100`）不入 URL，保持短链。门禁同上。 |
| **动作失败必须可归因** | `web/static/v2/audit-console.js` | 导出失败 → `导出失败：{{msg}}`（整句模板） | `errText` 对 403 会归一成同一句权限提示，与「进页面加载失败」一字不差 ⇒ 点了「导出 JSON」看不出发生了什么。凡**用户显式动作**的失败，文案必须带动作前缀。门禁同上。 |
| **分页禁用箭头自解释** | `web/static/v2/console.js` | `renderPager()`（任务）与事项分页 | 禁用时 `title="已在第一页 / 已是最后一页"`，可用时清掉 —— 灰箭头不给原因，用户分不清「到边界 / 加载中 / 分页未启用」。 |
| **快捷键的作用域按路由声明** | `web/static/v2/keyboard.js` | `listSpec()`（行集合 + `selectAll` + `batchDelete` + `scope`） | 唯一声明处：`activeRows()` 与按键处理**共用同一份**。没有全选/批量删除语义的页（回收站、事项表）**不做**——此前 Ctrl+A 会勾中**隐藏的文件表**并播报「已全选」，Delete 更会弹出「删除所选」删掉文件页里选中的文件（2026-12-12 实测）。`x` 在没有复选框的表里必须播报「当前列表不支持选择」（不得静默）。门禁 `keyboard_lists.test.js` + e2e `v2_keys_scope`。 |
| **命令面板选项不进 Tab 序列** | `web/static/v2/keyboard.js` + `web/static/v2/focus-trap.js` | `row.tabIndex = -1` + `focusables()` 排除 `[tabindex="-1"]` | combobox 模式：焦点留在输入框，靠 ↑↓ + `aria-activedescendant` 移动高亮。陷阱的 `FOCUSABLE` 里 `button:not([disabled])` 曾把 21 条命令都算进来 ⇒ 要按 21 次 Tab 才能走出去；`tabindex="-1"` 必须在陷阱里也排除（= 不进 Tab 序列）。门禁 `keyboard_lists.test.js` + `focus-trap.test.js` + e2e `v2_keys_scope`。 |
| **`/` 聚焦「本页」搜索框** | `web/static/v2/keyboard.js` + 页面声明 `data-page-search` | `focusSearch()` | 页面用 `data-page-search` 声明自己的筛选框（传输页 `#v2-cs-tasks-q`）；没有声明的页才回落文件页搜索。此前 `/` 在传输页会把用户**踢到另一个页面**。门禁 `keyboard_lists.test.js` + e2e `v2_keys_scope`。 |
| **整块替换必须播报**（排序 / 抽屉 / 页签） | `web/static/v2/files-view.js`、`files-inspector.js` | `applySort` 的「已按{{col}}升序排序」；`announcePane`（抽屉「文件详情已打开：{{name}}」、页签「已切换到 {{tab}}」，`showTab(..., quiet)` 避免与打开重复） | 列表顺序、`aria-sort`、抽屉内容、页签 `aria-selected` 都在变，但**不播报 = 读屏用户按了没反应**。列名先 `tp()` 再填模板（否则英文模式留中文列名）。排序表头保持 `th`（columnheader）语义：`aria-sort` 只对 columnheader 有效，故**不得**给 `th` 写 `role="button"`（键盘可达性由 `tabindex=0` + Enter/Space 保证）。门禁 `files_pane_feedback.test.js` + e2e `v2_pane_feedback`。 |
| **编辑面按「有没有改动」启用保存** | `web/static/v2/files-inspector.js` | `syncMetaSave()` | Meta 编辑器恒可点时，对**没有 extra 的文件**点保存得到「extra 不能为空」（用户什么都没改却被当成清空）。未改动 ⇒ 禁用 + `title="没有需要保存的修改"`；打开/回填/保存成功/关闭/输入 全部同步基线。门禁 `files_pane_feedback.test.js` + e2e `v2_pane_feedback`。 |
| **菜单按钮的 AT 提示与空菜单反馈** | `web/static/v2/index.html` + `files-actions.js` | `aria-haspopup="menu"` / `menuItems()` | 「更多」是 menu（↓/↑/Home/End/Esc + 焦点归还已实现）；三项全禁用时要播报「菜单里没有可用项（先勾选文件）」，否则只展开不解释＝按了没反应。 |
| **行键盘导航**（`j/k`、`↑/↓`、`Home/End`、`x`、`Enter`） | `web/static/v2/keyboard.js` | `activeRows` / `moveRow` / `focusRowAt` / `openRow` | 覆盖**四张表**：文件页 `#v2-file-body tr[data-name]`、传输页 `#v2-cs-tasks tr[data-task-id]`、事项表 `#v2-cs-issues tr[data-issue-id]`、回收站 `#v2-trash-body tr[data-name]`。↑/↓/Home/End **只在已有键盘行时接管**（无行焦点时把 ↑/↓ 留给页面滚动）；Enter 只触发**无副作用或可逆**的主操作（事项=复制诊断、回收站=恢复），破坏性动作必须显式点按钮。帮助面板由 `SHORTCUTS` 单一来源渲染。门禁 `keyboard_rows.test.js` / `console_row_keys.test.js`。 |
| **行焦点跨重渲染保留** | `web/static/v2/dom.js` | `rowFocusKey(tbody, attr)` / `setRowFocus(tbody, attr, key)` | 轮询/动作会**整体重建**行 ⇒ 键盘行位置被周期性抹掉（传输页 5s 一次，实测焦点掉回 `<body>`、`j` 又从第 1 行开始）。渲染前记行键、渲染后恢复（`.row-focus` + `tabindex=-1` + `focus({preventScroll:true})`）；**只在焦点原本就在表内时**恢复（否则后台刷新会抢走搜索框焦点）；行已不在当前页则不抢焦点。 |
| **关闭态模态不可 Tab 进入**（`inert`） | `web/static/v2/index.html` + `files-inspector.js` / `volume-drawer.js` | `inert` 属性开关 | `aria-hidden` **不移出 Tab 序列** ⇒ 抽屉关着时 Tab 仍会走进屏幕右侧（x≈1797）的不可见按钮，焦点「消失」。抽屉默认 `inert`，`open()` 先解除再 trap/focus，`close()` **先 releaseTrap（焦点还给触发者）再 inert**（反过来焦点丢到 body）。 |
| **壳层**（路由 / 主题 / 模态自动陷阱 / 导航键盘） | `web/static/v2/shell.js` | （module.exports） | 路由表 `ROUTES` 唯一来源 |
| **分区左栏（控制台 / 系统两域共用）** | `web/static/v2/console-nav.js` | `v2sectionRail.init/syncCurrent/close/toggle/sectionOrder/setCollapsed` | **唯一实现**，两域各一条左栏：`#/console…` 与 `#/system…`。形态：**可折叠左栏**（展开 216px / 折叠 56px 仅图标，`data-rail-collapsed` + `localStorage` 记忆；`≥1280` 默认展开、`900–1279` 默认折叠）；窄屏（`<900`）**抽屉**（遮罩 + `v2focusTrap` + Esc 关闭归还焦点）。结构门禁 `console-nav.test.js`（两域分组非空 / 分组成员与 IA 一致 / **文案 span** 带 `data-i18n`、按钮本身不得带 / 入口与面板一一对应）。折叠按钮：`aria-expanded` + `aria-label`（收起/展开侧栏）+ 字形 `«`/`»` 跟随状态；折叠后只留图标 —— 所以 `data-i18n` **绝不能挂在按钮上**（`applyTexts` 用 `textContent=` 会把图标 span 删掉，实测整条左栏变空白按钮），由 `i18n_textcontent_gate` 的「叶子元素」断言兜底。**信息架构（2026-12-09 完成）**：控制台=运营（概览/分享/事项），系统=基础设施（卷/缓存池/Mesh/Hub/巡检/审计/接入/配置/通知）；**云端任务已并入传输页**（唯一入口 `#/transfer`，旧 `#/console/tasks` 不兼容）。
| **云端任务表（宿主=传输页，引擎=console.js）** | `web/static/v2/console.js` + `web/static/v2/cloud-table.js` | `window.v2console.loadTasks/setTaskStatus`、`v2cloudTable.perform` | **单一实现**（2026-12-09 片 4）：任务表 DOM 在传输页（`#/transfer`，hash 携带 q/status/vol/size/sort/order/page），但筛选/分页/跨页选择/批量动作/`retry_from_url` 对话框**都只在 console.js 一处**；传输页的 chips/自动刷新只**触发**引擎（`refreshAll`），不再自己取 `/api/cloud/tasks`。控制台左栏已无「云端任务」。服务端缺 `total` 时文案退化为「已加载 N 项」（不得编造总数）。 |
| **任务表全选（范围=当前页）** | `web/static/v2/console.js` | `syncTaskSelectAll` / `#v2-cs-tasks-all` | 三态（全选/部分/未选）由当前页 `tasks.items` 计算，`aria-label` 写明范围「共 N 项」；勾选后必须调 `syncTaskActions()`（渲染只重画表格，不重算按钮 ⇒ 全选后批量按钮仍是灰的）。`Ctrl+A` 在传输页选任务、在文件页选文件；`Delete` 仅文件页（任务没有「删除所选」的批量语义）。门禁 `tasks_select_all.test.js`。 |
| **配置保存的字段级校验** | `web/static/v2/config-console.js` | `collect()` / `markFieldError(id)` | 失败时返回 `field` 并把 `aria-invalid`/`aria-describedby="v2-cfg-state"` 标到该输入框并聚焦（此前只在横幅里说一句，读屏不知道哪栏错）。门禁 `config_field_error.test.js`。 |
| **上传面板的状态播报（不播百分比）** | `web/static/v2/files-actions.js` | `announceUpload` / `uploadSay` | `#v2-uploads` **不得**带 `aria-live`（进度文案每几百毫秒变一次 ⇒ 读屏刷屏）；只播状态迁移「开始上传/已上传/上传失败 + 文件名」，整句模板 + 命名占位符。门禁 `upload_announce.test.js`。 |
| **预览媒体的可访问名** | `web/static/v2/preview.js` | `<video>` / `<img>` | 视频 `aria-label`、图片 `alt` 都用**文件名**（预览的是具体文件，不是装饰图）；切换/关闭时在 `resetStage` 清掉，避免把上一个文件名念给下一个文件。门禁 `preview_media_labels.test.js`。 |
| **事项诊断文本（复制诊断）** | `web/static/v2/issue-actions.js` | `diagnosticText(it)` | 结构：`事项: <中文标签>（kind） · <状态>（status）` + ID/卷/路径/错误/任务/尝试/重复发现/首次发现/下次重试/最近/解决于/处置说明/来源/位置/时间。**错误文本只出现一次**（此前 detail 在「用户可见/技术原文/说明」重复三遍 ⇒ 粘贴上千字）；长字段 `clip()` 标注「已截断」，整体上限 1600；字段标签走 `v2i18n.tp`（英文模式不粘中文）。门禁 `issue-actions.test.js`。 |
| **事项 CSV 导出列** | `web/static/v2/console.js` | `writeIssuesCSV` | 15 列：id/kind/volume/path/status/**retryable**/attempts/**occurrences**/**first_seen**/last_seen/**next_retry_at**/**resolved_at**/**resolution**/**last_error**/detail（排障要「存在多久/会不会自动重试/底层错误/处置说明」）。 |
| **事项「立即扫描」忙碌态** | `web/static/v2/console.js` | `triggerScan` | 全量存储审查可能几十秒 ⇒ 按钮「扫描中…」+ `aria-busy` + 禁用；结束复位并 `v2dom.announce` 结果（不能只靠 toast）。 |
| **事项表窄屏「路径/说明」跨整行** | `web/static/v2/console.js` + `components.css` | `td.ipath` | 路径是主信息（126px 会折 6 行），卡片模式跨整行；`overflow-wrap: anywhere` 处理无空格长 token；单元格 `title` 给全路径。 |
| **搜索空结果的重建出路** | `web/static/v2/files-view.js` | `#v2-files-reindex` | 搜索走内存索引、列表走实时扫描 ⇒ 刚上传/非正常退出后索引可能落后（列表看得见、搜索「没有匹配」）。空搜索给「重建索引并重试」（复用 `forceRefresh`，保留搜索词自动重搜）+ 一句原因说明。门禁 `files_search_reindex.test.js`。 |
| **异步加载不得覆盖更新的横幅** | `web/static/v2/config-console.js` | `bannerSeq` | `load()` 早发起、晚落地时会用「有未保存的改动…」覆盖**更新**的校验错误横幅（实测）。用写入序号：若加载发起后有更新的横幅，直接放弃本次写入。 |
| **读屏播报（唯一出口）** | `web/static/v2/dom.js` | `v2dom.announce(text)` | 只允许这里写 `#v2-live`；`console/keyboard/preview/shell/verify-console` 全部委托（此前 5 份同义实现）。门禁 `aria_live_gate.test.js`。**内容整块替换**（路由/分页/筛选/预览切换/巡检结果）必须播报。 |
| **状态切换按钮（主题/密度）** | `web/static/v2/i18n.js` | `syncToggleLabels()` | 两个按钮都暴露 `aria-pressed`（主题曾缺失）且 `aria-label` 描述「按下去会变成什么」并随状态翻转；切换后调 `applyAttrs()` 重算。门禁 `toggles_aria.test.js`。 |
| **拖拽投放层语义** | `web/static/v2/files-actions.js` | `show(on)` | 可见时 `aria-hidden="false"`（HTML 默认 true），否则读屏永远读不到「松开即上传 / 上传到哪」。 |
| **归档/打包下载的在途保护** | `web/static/v2/files-actions.js` | `guardArchive(btn, fn)` | 服务端**现场打包**（大目录分钟级）⇒ 按钮禁用 + 「打包中…」；`archiveSelected/archiveDir` 返回 Promise。门禁 `archive_inflight.test.js`。 |
| **写操作在途保护（唯一实现 + opts 透传）** | `web/static/v2/inflight.js` | `v2inflight.guard(btn, fn, opts)` | 视图里的本地包装**必须** `(btn, fn, opts)` 并透传（6 处曾写成 2 参 ⇒ `{label:'刷新中…'}` 被静默丢弃，按钮只变灰不变文案，用户以为没反应就继续点；卷「刷新」= 重复全量重扫）。门禁 `inflight_opts_gate.test.js`。 |
| **命令面板分区项（从 DOM 生成）** | `web/static/v2/keyboard.js` | `sectionCommandItems()` | 分区命令由两条左栏**运行时**生成（域名取自顶部导航、分区名取自 `.rail-txt`），不再手写清单（旧表全部标「控制台 · X」、还留着已迁走的云端任务、缺十几个分区）。门禁 `keyboard.test.js` + e2e `v2_palette_sections`。 |
| **模态/抽屉的 aria-modal 与滚动锁** | `web/static/v2/focus-trap.js` | `auto()` / `trap()` | 模态可以**动态声明/移除** `aria-modal`（抽屉开时写、关时删）⇒ auto() 用 Map 跟踪已挂陷阱，属性移除或祖先隐藏时**先删记录再同步释放**（否则释放→focus→mutation 重入会抖动甚至卡死页面）。抽屉标 `data-focus-trap="manual"`，由 `open()/close()` 自己 trap/release（避免双陷阱互相覆盖焦点归还）。门禁 e2e `v2_drawer_modality`。 |
| **窄屏分区抽屉（≤900px）** | `web/static/v2/components.css` + `console-nav.js` | `.shell > .rail` / `[data-rail-open]` | 窄屏只隐藏**顶层**导航（改横向条），分区左栏走**抽屉**（`transform: translateX(-100%)` ⇄ `[data-rail-open="true"]`）。曾因 `.rail{display:none}` 把分区左栏一起隐藏 ⇒ 移动端无法切换分区（`aria-expanded` 变了但列表仍 display:none）。门禁 `mobile_drawer_css.test.js` + e2e `v2_mobile_drawer`。 |
| **页副标题（域 / 分区，唯一位置标签）** | `web/static/v2/console.js` | `setPaneSubtitle` / `paneSubtitleText` | 控制台/系统的副标题 = 「域 / 分区」，名字从**已渲染 DOM**（`.nav [data-route] [data-i18n]` / `.rail [data-cs] .rail-txt`）取；`dataset.dynamic` 防 i18n 用静态说明覆盖。**重复的面包屑已删除**（此前同一处两个说法且副标题恒为「/ 概览」）。`v2:lang` 时**按当前 hash** 重算（否则离开控制台后仍会写旧域）。壳层 `renderRoute` 对这两个路由不覆盖副标题。门禁 `pane_subtitle_lang.test.js`。 |
| **表头排序的 aria-label（动态）** | `web/static/v2/files-view.js` | `renderSortMarks()` | 整句模板 + 命名占位符（`按{{col}}升序排序` / `{{col}}当前升序，按下改为降序`），列名走 **`v2i18n.tp()`**（尊重当前语言）；`text()` 是 zh→en 查表、不看当前语言 ⇒ 中文模式会拼出「按Size升序排序」（实测）。首屏 `init` 即渲染（不等数据），否则读屏首帧拿到 HTML 静态文案。 |
| **深层路径面包屑（折叠 + 悬停全名）** | `web/static/v2/files-view.js` | `renderCrumbs` / `.crumb-more` | 段数 > 5 时保留「全部卷 + … + 最后两段」，中间折叠成可点的「…」（`aria-expanded` + «展开全部 N 层路径»）；点开后焦点落在首个被揭示的段。段名 `title` 带全名且标 `data-i18n-skip`（路径是**数据**，不能被语言切换改写）；根段「全部卷」是界面文案，`title` 走 `v2i18n.tp`。门禁 `crumbs_deep.test.js`。 |
| **窄屏卡片布局（≤760px）** | `web/static/v2/components.css` | `.table.cards-narrow` + `td.name` | 卡片内**多列**排布（`repeat(auto-fit, minmax(120px,1fr))`），名称/操作按类名跨整行（三张表列数不同，禁止按列序号）；`td.clip` 可任意断行。此前每格独占一行 ⇒ 6 列卡片 190px 高。门禁 `cards_layout.test.js`。 |
| **文件详情页签（ARIA tabs）** | `web/static/v2/index.html` + `files-inspector.js` | `showTab(tab, focusTab)` | `role=tablist/tab/tabpanel` + `aria-controls`/`aria-labelledby` + roving `tabindex`；←/→/Home/End 切换并把焦点搬到新页签。门禁 `drawer_tabs_aria.test.js`。 |
| **复选框命中区（≥24×24）** | `web/static/v2/components.css` | `.cb-hit`（`label` 包裹） | 视觉仍 15px，命中区 24×24（WCAG 2.5.8）；文件/任务/回收站行与表头全选统一。门禁 `cb_hit_target.test.js`。 |
| **i18n 属性纪律（用户数据不翻译）** | `web/static/v2/i18n.js` | `data-i18n-skip` / `applyAttrs` | 动态**数据**（文件名/路径/任务名）放进 `title`/`aria-label` 时必须标 `data-i18n-skip`，否则英文模式会「翻译文件名」。另：`applyTexts` 对 `[data-i18n]` 用 `textContent=` ⇒ **只能挂纯文本叶子**，带控件的标签把文案放 `<span data-i18n>`。门禁 `i18n_textcontent_gate.test.js`。 |
| **读屏播报用可见名字** | `web/static/v2/keyboard.js` | `labelOf(sel, fallback)` / `say(text, params)` | 路由/分区切换播报读**导航与左栏的渲染文本**（不念 `system`/`shares` 这类内部键名），并跳过计数徽标与 `aria-hidden` 图标；整句走 `v2i18n.tp`。门禁 `announce_label.test.js`。 |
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

## 二·补、控制台分区归属判据（2026-12-03 重分类）

控制台不是「杂物间」：每个分区必须能回答「**谁在什么场景会来这一栏**」。按此把 13 个分区
分成 6 组（`console-nav.test.js` 把归属写死为断言，改动必须同步本表）：

| 组 | 分区 | 判据（来这里的动机） |
| --- | --- | --- |
| **总览** | 概览 | 「现在整体怎么样」—— 唯一的聚合读面，其余分区都是单一维度 |
| **业务** | 云端任务、分享链接 | **用户自己的数据**：我发起的下载、我发出去的链接 |
| **存储** | 卷、缓存池 | **容量与落点**：卷的状态/配额、远程卷的本地缓存 |
| **健康** | 待处理事项、巡检、审计 | **需要人工介入或追溯**：异常清单、checksum 一致性、操作留痕 |
| **网络** | Mesh、Hub | **节点与中继**：隧道组网、中继拓扑 |
| **设置** | 配置、通知、接入 | **改行为、改出口**：运行时配置、通知渠道、凭据 |

判断新分区该放哪组，依次问：① 它是不是「用户自己的业务数据」？→ 业务；
② 是不是「容量/落点」？→ 存储；③ 是不是「异常/留痕」？→ 健康；
④ 是不是「节点/链路」？→ 网络；⑤ 都不是，是「配置类」→ 设置。

同时修掉一个**说谎的交互**：那个写着「概览」的工具栏原本在**所有分区**都显示，而它的
「刷新」只重载概览数据 —— 在「通知」分区点刷新什么也不会变。现已移进概览分区内。

## 三、对应门禁（自动强制，不靠记性）

| 门禁 | 守住什么 |
| --- | --- |
| `latest-usage-gate.test.js` | 所有列表加载带「最新请求胜出」守卫；**禁止自造代际计数器** |
| `i18n-coverage.test.js` | v2 全部 JS 的用户可见中文都在词典里；`formatDuration` 不编造数值 |
| `css-class-gate.test.js` | JS 用到的 class 在 CSS 里有定义（防"死类"） |
| `error-impl-single.test.js` | 错误文案等关键能力**只有一份实现** |
| `util-layer.test.js` | 工具依赖必须经 `v2util.dep()`（防网状依赖）；取 `window.v2dom` 必须**按行**带 `typeof window !== 'undefined'` 守卫（写成局部变量，跨行三元/`if` 会误判） |
| `confirm_promise_gate.test.js` | 确认框里发写请求的回调**必须返回 Promise**（否则对话框秒关、可重复提交） |
| `empty_state_gate.test.js` | 列表加载失败（catch 里设 `error`）**必须** `emptyGate(...).unknown()`，不许「加载失败 + 暂无数据」并存 |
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
| 枚举的中文展示（审计 result） | `/audit-console.js` | `window.v2audit.resultLabel` / `.resultClass` | 协议枚举（`pkg/audit` 的 success/denied/error/pending）翻中文；**未知结果按失败着色**（fail-loud）；汇总表与控制台审计表共用同一判据 |
| 枚举的中文展示（事项 kind/status） | `/issue-labels.js` | `window.v2issueLabels.kind` / `.status` | 协议枚举**不得**直接上界面；未登记取值原样返回（新增 Kind 立刻可见）；与后端 `pkg/server/issues` 的双向一致性由 Go 门禁 `issues_kind_label_gate_test.go` 守护 |
| 枚举的中文展示（卷 state / 节点 quality） | `volumes-console.js#stateLabel`（+ 卷详情复用）/ `mesh-console.js#qualityLabel` | `stateLabel(q)` / `qualityLabel(q)` | 机器枚举**不得**直接上界面；**缺字段 ⇒ unknown**（不得默认 healthy/active）；未登记取值原样返回（新增分档立刻可见） |
| 巡检「被跳过」与「通过」可区分 | `/verify-console.js` | `isSkippedReport(rep)` | 服务端 busy 返回 `concurrent:true` 的**空报告**，与「0 个核对项、全部一致」数据同形 ⇒ 必须隐藏 KPI 网格并给「已有巡检在进行中」提示（空 ≠ 干净） |

> 共同特征：**每一处都是"已有能力没被用上"或"能力有了但只接了一半"**。
> 这张表 + 门禁就是为了让"能力存在"和"能力被用"之间没有缝。
