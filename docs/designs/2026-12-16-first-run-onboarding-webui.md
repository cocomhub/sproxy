# 首次使用引导流程 Web UI 设计（v2）

日期：2026-12-16
状态：已确认，P0 实施

## 1. 目标与范围

面向两类用户：
1. **首次部署者**：实例零凭据，需要在服务器本机完成首位管理员注册，再登录 Web UI；
2. **新注册 / 首次登录用户**：已有凭据或刚注册，工作区尚无文件/密钥/用户卷/缓存池，需要知道「存储在哪、如何可选配置加密卷、如何上传第一个文件」。

目标：不读文档完成「身份 → 可用存储 → 首个文件」闭环；全程可跳过、可恢复、不阻断主界面。

范围与边界：
- 仅 **v2 (`/ui/v2/`)**；v1 保持现有指引与登录入口。
- **不新增后端状态机/接口**：步骤完成状态由现有管理 API 推导（`/api/volumes`、`/api/volumes/user`、`/api/secrets`、`/api/cache/pools`、`/api/files?limit=1`）。
- 本地偏好只存「是否已关闭/是否已跳过/是否完成」，**不存任何密钥**，按身份（AK）隔离。
- 不替换既有登录、建卷、缓存池、上传实现；共用 `credentials-flow` 抽取逻辑与现有 schema 驱动弹窗。

## 2. 入口与呈现

### 2.1 未登录 / 零凭据
- 文件页主内容显示**欢迎配置卡**（隐藏文件表格卡片，避免展示冷冰冰的 401 错误）。
- 卡片提供两个主按钮：`已有账号登录`、`首次部署：注册管理员`；两者都打开引导弹层并定位 Step 1。
- 登录/注册成功后若工作区为 **fresh workspace**（满足：无文件、无用户卷、无 secret、无缓存池、配置卷 ≤ 2）且该浏览器身份未关闭/未完成过引导，自动打开引导弹层。

### 2.2 长期入口
- 工作区仍在引导阶段且已认证时，文件页卡片标题栏显示 `首次引导` 按钮（可重新打开）；
- 设置面板底部提供 `重新打开首次使用引导`；
- 已认证且存在未完成验证时，文件页提供低调提示条：`首次引导：上传任意文件即可完成配置`。
- 匿名 loopback 开发/E2E 模式（无真实会话凭据）不自动弹窗、不显示入口，避免遮挡既有页面测试；仅真实凭据会话参与自动引导。

## 3. 向导弹层

复用现有 `.help-sheet` 模态壳层与 `focus-trap.auto()`：
- 顶部：标题 `首次使用引导`、进度 `必做 x/3 · 可选 y/1`、`稍后再说` 关闭按钮；
- 左侧步骤条（桌面）/顶部横向步骤条（窄屏），`nav` + `aria-current="step"`；
- 右侧当前步骤内容；切换步骤后焦点落到步骤标题或首个可操作控件；
- 关闭/「稍后再说」写入 `seen/dismissedAt`，之后不自动弹出；Esc 仅在无内层确认框/卷弹窗时关闭；
- 路由变化通过 `v2dom.onRouteAway` 关闭弹层；关闭后焦点恢复到触发元素；
- 步骤切换/内容动态渲染遵守既有 `v2i18n` 词典（中英覆盖）与 `v2err` 错误映射。

### 步骤定义

| key | 标题 | 必做 | 完成判据 |
|---|---|---|---|
| `identity` | 登录与身份 | 是 | 会话有效（已登录且管理 API 可访问） |
| `storage` | 准备存储 | 是 | `default` 卷存在（可选操作：创建密钥、创建加密卷、管理全部卷） |
| `verify` | 上传第一个文件 | 是 | 任意可读卷存在文件，或用户显式跳过 |
| `cache` | 远程卷本地缓存 | 否 | 已存在缓存池，或用户跳过；可随时从入口配置 |

## 4. 分步交互

### Step 1：登录与身份
- 已登录：显示当前 AK 前缀摘要 + `继续`；可打开设置切换账号。
- 未登录：
  - 两个页签/区：`登录` 与 `首次注册`。
  - 登录：
    - 简单 AK/SK：`AccessKey` / `Secret`（password） / `Key ID`；`登录并继续`；写入 `sessionStorage` 三键并 `GET /api/files?limit=1` 校验；失败自动回滚并显示错误。
    - TOTP：复用 `loginTOTPByCore` 的 `AccessKey 或用户名` + `动态码` 登录。
  - 首次注册：
    - 用户名（可选）+ `注册并获取凭据`；调 `registerTOTPByCore`。
    - 简单 AK/SK 模式：展示一次性 `AccessKey / Secret / Key ID` + 每字段复制按钮；`Secret 只显示这一次` 提示；复用既有保存校验并自动写入会话；展示 `我已备份，继续` 按钮后才进入下一步（不自动覆盖展示框）。
    - TOTP 模式：展示 Base32 / otpauth / 二维码，提示用验证器添加后输入动态码登录；TOTP 登录校验成功后才进入下一步。
    - 回环 403：在结果区渲染 `renderLoopbackHelpHtml` 可执行指引，并给每段命令/URL 增加复制按钮，不出现死路。
    - 响应 `admin: true` 时显示「首位注册用户将成为管理员」。

### Step 2：准备存储
- 卡片显示默认卷状态：
  - `default` 存在：`默认卷 default 已就绪，可直接保存文件`；
  - 缺失：显示原因并引导去 `#/system/volumes` 或重试。
- 可选操作（不阻塞 `继续`）：
  - `创建密钥（可选）`：复用卷管理模块的 Secret 创建弹窗（一次性展示 + 复制），完成后刷新状态；
  - `创建加密卷（可选）`：复用既有 schema 驱动建卷弹窗，预设 `type=secretdata`、`target=default/`（自动补全卷名）（随卷名自动补全为 `default/<卷名>`，如 `default/enc1`）；创建成功后刷新；
  - `管理全部卷`：关闭引导并跳 `#/system/volumes`。
- `继续` → Step 3。

### Step 3：上传第一个文件
- 选择目标卷（来自 `/api/volumes`，默认 `default`；选择显式卷）；
- 主按钮 `去文件页上传`：
  - 记住所选卷到现有文件页 `sproxy_v2_volume` 偏好；
  - 关闭向导、切到 `#/files`，设置 `pendingVerify=true`，文件页出现提示条；
  - 复用既有上传按钮/拖拽/分块/进度/错误处理，不复制上传逻辑。
- `跳过验证` 写入 `skipped.verify=true`。
- 监听文件列表加载事件：任意文件出现且引导处于 pending/fresh 状态时，自动标记 `completedAt`、清除提示条，并 toast `已完成首次配置，可以开始使用 sproxy`。

### Step 4：远程卷本地缓存（可选）
- 说明仅远程卷需要缓存；本地 `default` 无需配置；
- 展示当前池数量；`can_manage=false` 时只读提示，不显示建池按钮；
- 管理员：`去创建缓存池` 跳 `#/system/cache` 或 `暂时跳过`；
- 完成判据：已有缓存池或跳过；不阻塞整体完成。

### 完成状态
- 三项必做完成后，用户主动打开向导显示完成页；完成页汇总：身份、可用卷数量、缓存池数量、首个文件状态；
- 快捷动作：`进入文件管理`（`#/files`）、`管理卷`（`#/system/volumes`）、`缓存池`（`#/system/cache`）、`凭据管理`（`#/system/access`）；
- `完成并进入 sproxy` 关闭弹层并跳文件页；不再自动弹出。

## 5. 状态与持久化

本地 key：`sproxy_v2_onboarding_v1:<encodeURIComponent(ak)>`：

```json
{
  "seen": true,
  "dismissedAt": 0,
  "completedAt": 0,
  "pendingVerify": false,
  "skipped": { "verify": false, "cache": false }
}
```

- 读坏/`localStorage` 不可用：降级为默认内存状态，不抛错。
- `shouldAutoOpen = authenticated && isFreshWorkspace && !seen && !dismissedAt && !completedAt`。
- 进度始终由服务端事实重新推导（刷新/重开不信任旧本地步骤）。
- 切换身份（`v2:identity`）重新读取对应 key 的状态；`401` 回到 Step 1 并提示重新登录。

## 6. 异常与安全

- 网络/管理 API 错误：不误判步骤完成，显示错误与重试；401 显示重新登录。
- 注册/登录按钮使用 `inflightGuard` 并返回 Promise，失败保留输入。
- 一次性凭据仅显示一次，写 `sessionStorage`，不写 `localStorage`/URL；复制走 `v2copy`。
- 敏感凭据不写入指标/日志/提示文案；AK 摘要只显示前缀。
- 步骤按钮均有可访问名称；新增输入控件通过 `aria-label`/`<label>` 关联，动态错误区 `role=alert`。
- 窄屏/200% 缩放不横向溢出；弹层内滚动，背景滚动由焦点陷阱锁管理。

## 7. 模块与复用

- 新增 `web/static/v2/credentials-flow.js`（`v2credflow`）：凭据校验保存、TOTP 登录、注册结果渲染（一次性字段 + 复制 + 管理员提示）、身份变更广播的唯一共用实现；`settings.js` 与 `onboarding.js` 共同调用。
- 新增 `web/static/v2/onboarding.js`（`v2onboarding`）：
  - 纯函数（Node 可测）：`isFreshWorkspace`、`computeSteps`、`progressCounts`、`nextPendingStep`、`shouldAutoOpen`、`readPrefs/writePrefs`、`isLoopbackError` 等；
  - DOM 控制器：欢迎卡、向导弹层、状态拉取（`v2latest` 守卫）、步骤渲染、事件监听与偏好持久化。
- `web/static/v2/volumes-console.js`：暴露可编程入口 `openCreateSecret`、`openCreateVolume`（支持预设类型/目标与完成回调），供引导复用同一弹窗、校验、错误映射。
- `web/static/v2/files-view.js`：文件列表加载成功后派发 `v2:files-loaded` 事件（携带 `total/files`），供引导判定完成；不内嵌引导逻辑。
- `web/static/v2/index.html` / `components.css`：欢迎卡、向导弹层壳、提示条、顶部条目；样式使用新 `onb-*` 类并在 CSS 定义。
- `web/static/v2/i18n.js`：补齐所有新增中英文词条。
- `docs/webui-capabilities.md`：登记 `credentials-flow.js` / `onboarding.js` 能力。

## 8. 测试与验收

Node 单测（`onboarding.test.js`）：
- `isFreshWorkspace`：fresh / 有文件 / 有用户卷 / 有 secret / 有池 / 配置卷 >2 / 未认证；
- `computeSteps`、`progressCounts`、`nextPendingStep`：跳过、完成、可选步骤不计入必做；
- `shouldAutoOpen`：已 seen/dismissed/completed/非 fresh/切换身份；
- `readPrefs/writePrefs`：损坏 JSON、storage 抛错降级；
- `isLoopbackError` 与文案映射。

Playwright e2e（`web/e2e`）：
1. 零凭据首屏出现欢迎卡且不显示 401 空表；点击登录/注册打开向导 Step 1；
2. 简单模式注册 → 展示一次性 Secret/Key ID + 复制 → 继续进入 Step 2 → 刷新恢复状态；
3. 注册回环 403 → 渲染可执行命令与复制按钮；
4. 关闭向导后不自动弹出，入口按钮仍可打开；已有文件用户不自动弹；
5. Step 2 可选创建密钥/加密卷复用既有弹窗成功，状态刷新；
6. 去文件页上传首个文件后自动完成并出现 toast，重新打开显示完成页；
7. 401 凭据失效回 Step 1；切换身份进度隔离；
8. 非管理员缓存步骤只读；
9. EN 文案无中文残留；向导键盘焦点陷阱/关闭焦点恢复/200% 缩放无横向溢出。

验证命令：`make web-test`、`go test ./internal/archcheck/`、`go test ./web/e2e`（或 CI UI E2E）、`golangci-lint`（如涉及 Go）。
