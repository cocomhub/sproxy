<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# sproxy HTTP API 参考

本文档列出 sproxy 服务端的全部 HTTP 路由，包括请求/响应格式、必填头、错误码。
适用于通过 `pkg/client` 之外的方式调用 sproxy（如 curl、其他语言客户端、运维脚本）。

> **新增/修改路由必须同步本节文档**：每条路由需有 `### METHOD /path` 标题（查询串可附在路径后，
> 不参与校验），实现依据为 `pkg/server` 等处的实际 handler。门禁 **R55**
> （`internal/archcheck/docs_api_gate_test.go`）会比对本文档路径集合与 `route_classes.tsv`：
> 未文档化必须登记驱动清单，文档里出现过期路径即红。

## 通用约定

- **响应格式**：除 `/healthz` `/version`、下载流、stat 之外，所有响应都是 JSON：
  ```json
  {
    "success": true,
    "message": "中文描述",
    "file_checksum": "..."
  }
  ```
- **错误语义 / 状态码**：各失败类别的状态码与用户文案见
  [error-semantics.md](./error-semantics.md)（含「4xx = 客户端 / 5xx = 服务端」划分、
  封印/配额/后端不可达/接口不存在等特殊类别，以及「判定不绑文案」的门禁）。
- **路径校验**：所有 `filename` / `from` / `to` / `dirname` / `subdir` 参数都会经过
  `ValidateFilePath`：拒绝 `..`、绝对路径、空字节、Windows 非法字符 `<>:"|?*`，
  但允许 `/` 作为子目录分隔符（如 `sub/dir/file.txt`）。
- **认证**：当服务端凭据 Ring 非空时（首启自动登记 anonymous 凭据，见 `sclient trust` / `/api/credentials`），除 `/livez`、`/readyz`、`/healthz`、`/version`、`/ui/`、`POST /tunnel` 之外的所有路由都要求 `Authorization: SproxySig v=2 ...`（AccessKey/
  AccessKeySecret + HMAC-SHA256 请求签名；AK/SK 由 `sclient trust ak add` 生成注册，`sclient trust renew` 轮换 SK）。
  详见 CLAUDE.md「认证：SproxySig 请求签名」。
- **隧道**：所有路由（除 `POST /tunnel` 自身）都可以通过 `POST /tunnel` 走 AES-256-GCM
  加密信道访问，sclient 默认就这么做。
- **Gzip 压缩**：服务端自动为 JSON 响应启用 gzip 压缩（当客户端请求头包含
  `Accept-Encoding: gzip` 时）。二进制下载流不做压缩。

## 基础

### GET /livez

存活探针（liveness）：纯进程存活检查，不访问任何外部依赖，进程活着即返回 `OK`（text/plain，200）。无认证。

### GET /readyz

就绪探针（readiness）：检查 per-tenant UploadStore 健康状态，任一 store 停止即返回 503；全部健康返回 `OK`（text/plain，200）。无认证。

### GET /healthz

健康检查（兼容别名，语义等同 `/readyz`）。返回 `OK`（text/plain，200）；任一 UploadStore 停止返回 503。无认证。

### GET /version

返回构建信息。无认证。

```
Version: v0.2.0
BuildAt: 2026-06-01T12:00:00Z
```

### GET /

301 重定向到 `/ui/v2/`（v2 为默认入口；`{$}` 仅精确匹配根路径，未知路径返回 404）。

### GET /ui/

嵌入式 Web UI 静态资源。静态文件来源 `web/static/`；`/ui/` 为挂载前缀，v2 页面经相对路径
`../shared/…` / `../sclient/…` / `../vendor/…` 引用同一静态树下的共享层与第三方库。

### GET /ui/{$}

301 重定向到 `/ui/v2/`（旧版根级页面已下线；`{$}` 仅精确匹配 `/ui/`，不吞 `/ui/v2/`、
`/ui/shared/…` 等真实静态资源）。

### /ui/v2/（新版 Web UI，灰度）

`/ui/v2/` 是**新版 Web UI**。静态文件来源 `web/static/v2/` + 共用 `web/static/shared/` 与
`web/static/sclient/*.js`（不复制实现）。要点：

- **入口**：`/ui/v2/` 为**唯一入口**（`GET /` 与 `GET /ui/{$}` 均 301 至此；旧页根级页面已下线）。
  与 sclient/`sig.js` 共用同一凭据契约（`sessionStorage` 三键）。
- **前端分层**：`shared/`（格式化/凭据等纯逻辑，唯一来源）← `v2/`（视图与壳层）；新增 JS 必须登记
  `make web-test`（门禁 R10）。
- **能力覆盖**：文件（列表/卷过滤+按卷记忆目录/搜索/上传含指定卷与断点续传/预览/检查器含 Meta 编辑、
  版本、分享；文件页深链 `#/files[/<dir>]?volume=<卷>&q=<搜索词>&preview=<文件名>` 支持 URL 显式指定卷与
  自动打开预览）、回收站、传输（云端任务含筛选排序分页深链与 TSV 导入导出、任务组、同步任务含载体列）、
  控制台 11 个分区（概览/任务/事项/审计/配置/通知/巡检/接入/卷/Mesh/Hub）、连接设置（AK 校验、TOTP
  登录与注册含二维码、隧道开关）、键盘（⌘K / g 前缀 / j k x / ? / 密度）。
- **文件页深链**：`/ui/v2/#/files[/<dir>][?volume=<卷>&q=<搜索词>&preview=<文件名>]`。
  `volume` 显式指定目标卷（优先于 `localStorage`，多卷环境无需先手动选卷；深链不覆盖用户保存偏好；
  手动切卷会把 `volume` 写入 URL 与 `localStorage`；不存在的卷在 `/api/volumes` 加载后回落并提示）；
  `q` 回填搜索词并过滤；`preview` 在列表加载完成后自动打开该文件预览（同视图键只自动一次，文件缺失
  toast 提示）；页面内点击文件预览时也会自动写回 `preview=`，关闭预览时移除并保留目录/显式卷/搜索词；
  预览头部提供「复制链接」按钮（仅文件预览模式，云任务预览隐藏）。无 `volume` 的旧链接保持原 localStorage/单卷自动选择行为。
- **对照与下线**：功能对照见 `docs/designs/webui-parity-matrix.md`，旧页 e2e 的等价映射见
  `docs/designs/webui-e2e-migration-map.md`；旧页静态资源与用例已随 v2 切换完成删除
  （2026-12-17，见 `docs/designs/webui-v2-cutover-readiness.md`）。

- **多语言（i18n，roadmap 11.10-H1）**：内置 zh/en 双语（`web/static/v2/i18n.js`）——静态文案经
  `data-i18n` / `data-i18n-placeholder` 批量替换，动态文案经 `I18N.t(key, vars)` 插值；语言解析
  优先级 `localStorage['sproxy_lang']` > `navigator.language` > 默认 `zh`（**zh 为默认与兜底**，
  缺 key 回落 zh，仍缺则返回 key 原文便于定位漏译）；auth-bar 的语言切换器持久化选择并派发
  `i18n:changed` 事件驱动动态视图重渲染。

## 文件

### POST /upload

上传单文件（multipart）。

> 所有写端点的**成功语义（`outcome` / `removed` 等机器字段）汇总见
> [success-contracts.md](./success-contracts.md)** —— 那里是唯一事实源，本节只列该端点细节。

| 项 | 内容 |
|---|---|
| Content-Type | `multipart/form-data` |
| 表单字段 | `file`（文件二进制） |
| 必填请求头 | `X-File-Checksum`（源文件 SHA-256，64 位 hex） |
| 可选请求头 | `X-File-MTime`（UnixNano，保留客户端修改时间） |
| 路径请求头 | `X-File-Path`（明文相对路径，支持 `a/b/c`）/ `X-File-Path-Enc`（**百分号编码**，两者同时出现时以它为准） |
| 大小限制 | 普通上传请求体上限（`max_upload_bytes`，默认 1 GiB；超过 413） |

**路径头的选择（2026-12-12）**：浏览器 `fetch` 的请求头只接受 ISO-8859-1 —— 中文/日文/emoji
文件名放进 `X-File-Path` 会直接抛 `TypeError`（界面只显示浏览器内部错误）。而 multipart 的
`filename` 会被 Go 的 `Part.FileName()` 归一成 `filepath.Base` ⇒ **子目录会丢**。因此：
纯 ASCII 路径用 `X-File-Path`；含非 Latin-1 字符时改用 `X-File-Path-Enc`
（`encodeURIComponent(rel)`，值全是 ASCII），服务端 `url.PathUnescape` 后按原路径落盘。
编码非法 ⇒ **400**（明确拒绝，不静默回退成 base —— 否则文件会落到错误目录）。

响应（成功 200）：
```json
{"success": true, "message": "文件上传成功, size: 12345", "file_checksum": "abc...", "outcome": "created"}
```

**`outcome` 是成功语义的唯一机器可判定字段**（2026-12-04 新增）：

| 值 | 含义 |
|---|---|
| `created` | 新条目（此前该路径不存在） |
| `replaced` | 覆盖既有条目（`versioning.enabled` 为真，旧内容已存版本） |
| `unchanged` | **幂等命中**：已存在且 checksum 一致，**未写盘** |

> 历史缺口：这三种语义此前只能靠中文 `message` 区分，而「覆盖」与「新建」的文案**完全相同**
> ⇒ 客户端只能解析文案（本项目禁止的判定方式），且解析也区分不出覆盖。旧服务端无此字段 ⇒
> 客户端不得把空值当 `created`。

幂等：如果目标已存在且 checksum 一致，返回 200（`outcome=unchanged`）；如果存在且 checksum
不一致：`versioning.enabled` 为真 ⇒ 200 版本化覆盖（`outcome=replaced`），否则 409。

> **`?volume=<卷>` 的语义是「目标卷限定」，不是「必须新文件」**（2026-12-04 修正）：显式卷下
> **同一卷内**的同名文件同样走上面的幂等/版本化判定；只有当同名文件在**别的卷**时才与本卷无关。
> 此前显式卷整段跳过重复检测 ⇒ 重试被 409、版本化覆盖不可用，而唯一 UI 必须带具体卷
> ⇒ 两条既有能力在 UI 上不可达。

| 状态码 | 含义 |
|---|---|
| 200 | 上传成功或文件已存在 checksum 一致 |
| 400 | 文件名无效 / 缺少 X-File-Checksum / SHA-256 校验失败 |
| 401 | 未授权（凭据 Ring 非空时签名缺失/非法/过期/重放） |
| 409 | 文件已存在但 checksum 不一致；或目标路径由**封装卷**管理（封印区间，禁止直连写入） |
| 413 | 请求体超过 `max_upload_bytes` 上限 |
| 500 | 服务端写文件失败 |

### GET /download?filename=...

下载单文件，支持标准 `Range` header。

| 项 | 内容 |
|---|---|
| 查询参数 | `filename`；可选 `ciphertext=1` |
| 响应头 | `X-File-Checksum`、`X-File-MTime`、`Accept-Ranges: bytes`、`Content-Disposition: attachment`、按扩展名派生的媒体 `Content-Type`（见下）；有 checksum 时另带 `ETag: "<sha256>"` |
| Range 支持 | 是（返回 206 + `Content-Range`）；带 `If-Range` 时校验器不匹配 ⇒ 回 **200 全量**（客户端据此判定「文件已换」并从零重下） |

**媒体 `Content-Type`**：按文件名扩展名映射安全媒体类型（如 `.mp4`→`video/mp4`、`.vob/.mpg/.mpeg`→`video/mpeg`、`.avi`→`video/x-msvideo`、`.mkv`→`video/x-matroska`、`.ts/.m2ts`→`video/mp2t`、`.mov`→`video/quicktime`、`.iso`→`application/x-iso9660-image`、常见图片/音频/字幕）；未知或非媒体（HTML/SVG/JS 等）一律回落 `application/octet-stream`，避免浏览器嗅探执行。

**`ciphertext=1`**：at-rest 加密卷（`volumes[].extra.encrypt`）默认返回**明文**（加密只在
存储层，用户访问恒见明文）；带此参数时返回**存储原样密文**（不解密），`Range`/`Content-Length`
按密文坐标——供备份/迁移/带外校验。非加密卷该参数无副作用（原始字节 == 明文）。
密文响应不附 `X-File-Checksum`（台账描述明文，不适用于密文）。

> 适用范围：`ciphertext=1` 仅对**卷根 at-rest 加密**（`storage.Root` 加密态）生效。
> secretdata 保密卷 / 302 直链（B 态外部卷）分支不支持该参数（仍返回解密/直链内容）。

| 状态码 | 含义 |
|---|---|
| 200 | 全量下载 |
| 206 | Partial Content（带 Range 请求时） |
| 400 | filename 无效 |
| 401 | 未授权 |
| 404 | 文件不存在 |
| 416 | Range 越界 |

### POST /delete?filename=...

删除文件。

| 项 | 内容 |
|---|---|
| 必填请求头 | `X-File-Checksum`（防误删） |

| 状态码 | 含义 |
|---|---|
| 200 | 删除成功 |
| 400 | filename 无效 / 缺少 checksum / checksum 不匹配 |
| 404 | 文件不存在（**单条族不伪造幂等成功**） |
| 409 | 外部卷：sidecar 记录的内容校验和与 `X-File-Checksum` 不一致（文件已变更，请刷新后重试）；或未指定 `volume` 且同一路径在多个可见卷同时存在（`reason=volume_required`，要求显式 `?volume=`） |

- 成功响应带 **`outcome`**：`deleted`（真的删了）/ `absent`（本来就不存在 —— 仅批量族
  `AllowMissing` 会出现；单条族对不存在的文件一律 **404**）。

- **作用卷（`?volume=`）**：未指定 → 先在 owner 视图内的**外部卷**上按 rel 查找（删到即返回），
  未命中再走本地卷（跨卷定位）；显式指定外部卷 → 只在该卷上删。
- **配额释放按「用户可见逻辑长度」**（非磁盘字节）：at-rest 加密卷上磁盘是密文（容器头 +
  每分块 tag/padding 膨胀），而写入预留/软删保留的都是逻辑长度 ⇒ 清空回收站/过期清理（下文的
  `EmptyTrash`/`CleanupTrash`）必须用 `Root.LogicalSize` 释放，否则 owner 配额漂移（密文 > 逻辑
  时多释放 → 配额虚低、超限写入通过）。
- **外部卷为「硬删」**（评审 F1）：不经回收站（`?soft=true` 对本地卷生效）、不做本地 quarantine
  （远端后端无原子 rename）。`X-File-Checksum` 与 sidecar **记录**的整文件 SHA-256 交叉比对
  （不重算——远端整文件回读不可接受）；sidecar 缺失则跳过该判据。删除会同时删 sidecar 并释放卷级容量。
  此前外部卷对象**无任何用户可见删除入口**（卷写满后一切写入恒 507），本接口是唯一回收路径。
- **外部卷 `?soft=true` 为 fail-closed（400）**：回收站（trash 桶）落在**本地租户根**，外部卷没有对应
  实现 ⇒ 若静默走硬删，用户**显式**请求的可恢复删除会变成**不可恢复删除**（静默降级 + 数据丢失）⇒
  明确拒绝并提示改用硬删（不带 `soft=true`），**不触碰数据**。外部卷回收站为独立排期项。
  **拒绝判据是「该文件在外部卷上」**（2026-12-14 修正）：未指定 `volume` 时先按本地视图定位，本地
  命中即走本地软删（不再因 owner 视图里存在任一外部卷而无条件拒绝 —— 那会让多卷部署的默认卷
  文件也无法软删）；只有确实由外部卷持有时才 400。

### POST /rename?from=&to=

> `to` 可含子目录 ⇒ 同时完成**移动**（中间目录自动创建）。服务端按 `Lstat(from)` 区分：
> **文件**必须带 `X-File-Checksum`（不符 400）；**目录**不需要 checksum，整棵子树一起搬迁，
> 并联动 `meta/<from>`→`meta/<to>`（可信卷 sidecar）与 checksum 台账前缀
> （`user/<from>/`→`user/<to>/`）。两者目标已存在均 409；**目录不能移动到自身子树内**
> （目标父路径不得位于源目录下，否则 400 且不会创建目标父目录）。
> 目录改名同样覆盖外部卷（经卷 ViewUser 可信链 `Rename`；底层不支持目录改名的外部后端返回 `501`）。

重命名 / 移动文件。`from` 必须存在、`to` 必须不存在；服务端会自动 `mkdir -p`
中间目录。**对称要求 `X-File-Checksum`（源文件当前 SHA-256）**，防误覆盖。

| 状态码 | 含义 |
|---|---|
| 200 | 重命名成功（或源与目标相同的 no-op） |
| 400 | 路径无效 / 缺少 checksum / 本地卷 checksum 不匹配 |
| 404 | 源文件不存在 |
| 409 | 目标已存在（`force=true` 时覆盖文件目标，外部卷同样支持）；外部卷 sidecar 校验和与 `X-File-Checksum` 不一致；或未指定 `volume` 且源路径在多个可见卷同时存在（`reason=volume_required`，要求显式 `?volume=`） |

- 成功响应带 **`outcome`**：`renamed`（真的改名/移动了）/ `unchanged`（源=目标短路，什么都没做）。
  `force=true` 覆盖已存在目标目前仍为 `renamed`（未细分为 replaced —— 不提供未被区分出的值）。

### POST /api/batch/delete

每个成功条目带 **`outcome`**：`deleted` / `absent`（文件本来就不存在，`AllowMissing` 幂等成功）；
批量重命名的成功条目带 `renamed` / `unchanged`（源=目标短路）。失败条目无 `outcome`。


批量删除文件（continue-on-error 模式）。请求体为严格 JSON（未知字段 / 尾部多余内容 ⇒ 400）。请求体 JSON：

```json
{
  "files": [
    {"filename": "file1.txt", "checksum": "abc...", "volume": "default"},
    {"filename": "sub/file2.txt", "checksum": "def...", "volume": "enc1"}
  ]
}
```

| 项 | 内容 |
|---|---|
| Content-Type | `application/json` |
| 每个条目必须含 | `filename`（路径）、`checksum`（当前 SHA-256 hex）；`volume`（可选，显式卷名）——多卷部署/跨卷同名时必须指定，缺省按服务端既有定位语义 |

响应 `200`：
```json
[
  {"filename": "file1.txt", "success": true, "message": "删除成功"},
  {"filename": "sub/file2.txt", "success": false, "message": "checksum 不匹配"}
]
```

- 按数组顺序逐个执行，单个失败不影响后续条目
- 每个条目的校验逻辑与单文件 `POST /delete` 一致
- 显式 `volume` 不存在或无权限 ⇒ 该条目**失败**（`success:false`，「卷不存在或无权访问」），
  不会被幂等 `absent` 吞成成功（真实卷上缺失文件仍 `success:true, outcome:"absent"`）

### POST /api/batch/rename

批量重命名 / 移动文件（continue-on-error 模式）。请求体为严格 JSON（未知字段 / 尾部多余内容 ⇒ 400）。请求体 JSON：

```json
{
  "operations": [
    {"from": "old1.txt", "to": "new1.txt", "checksum": "abc...", "volume": "default"},
    {"from": "old2.txt", "to": "sub/new2.txt", "checksum": "def...", "volume": "enc1"}
  ]
}
```

| 项 | 内容 |
|---|---|
| Content-Type | `application/json` |
| 每个操作必须含 | `from`（源路径）、`to`（目标路径）、`checksum`（源文件当前 SHA-256 hex）；`volume`（可选，显式源卷名）——多卷部署必须指定 |

响应 `200`：
```json
[
  {"from": "old1.txt", "to": "new1.txt", "success": true, "message": "重命名成功"},
  {"from": "old2.txt", "to": "sub/new2.txt", "success": false, "message": "源文件不存在"}
]
```

- 按数组顺序逐个执行，单个失败不影响后续操作（**部分成功**：响应逐条反映每个操作的真实结果，
  不因某条失败回滚已成功条目）
- 每个操作的校验逻辑与单文件 `POST /rename` 一致

### HEAD /api/files/stat?filename=...

查询远端单个文件元信息。**不返回 body**，全部信息在响应头：

| 响应头 | 内容 |
|---|---|
| `X-File-Size` | 字节数 |
| `X-File-MTime` | UnixNano |
| `X-File-Checksum` | SHA-256 hex（目录不返回） |
| `X-File-IsDir` | `true` 仅当目标为目录 |

### POST /api/volumes/{name}/gc

显式触发一次卷内 **GC**（墓碑 meta 收尾 + 孤儿块清扫 + 池引用生命周期）。维护工具：默认不随进程启动跑
（`gc_interval=0`），此端点供运维在确认后主动执行。

**异步语义**（真机实测 1091 容器一次 GC 需 ~5 分钟，同步会撞客户端 300s 超时）：

```json
{}
```

- 首次触发或 `?refresh=1` ⇒ **202** `{state:"running", started_at}`（后台执行，请求立即返回）；
- 再次查询（不带 refresh）⇒ 完成 **200** `{state:"done", deleted:<条目数>, ended_at}`；失败 **503**；
- **卷级互斥**：同卷同一时刻只允许一个维护作业（`gc` / `reclaim-stray` / `reclaim-orphans`）；
  已有其它类型在跑 ⇒ **409**（说明占用者），避免并发全卷扫描互相污染判定；
- 后端不支持 ⇒ `501`；
- **实测成本（2026-12-09，1091 容器 / 3 万 blob 的远端卷）**：一次完整 GC **> 15 分钟**仍在运行
  （锁内逐容器「重确认」+ scrypt 解密，结构性慢）；期间写入路径会被反复短暂阻塞。
  ⇒ **日常清理请优先用 `reclaim-orphans`（并发扫描，实测 ~90s）与 `reclaim-stray`**；
  `gc` 只在需要收尾**墓碑 meta** 时使用，并安排在低峰期。
- 与 `reclaim-orphans` 的分工：后者只删「无引用块」且**支持 dry-run + 清单落盘**；GC 还会收尾墓碑 meta；
- CLI：`sclient volume gc --volume <卷>`。

### POST /api/volumes/{name}/reclaim-orphans

回收**孤儿块**（`GET /api/volumes/{name}/orphans` 列出的「无任何 meta 引用」的分块）。默认 `dry_run`；
写模式必须给 `backup_dir`（删除前把清单落盘为唯一可追溯物）。

```json
{"backup_dir":"/backup","dry_run":true}
```

- 请求体严格校验：空体 ⇒ 默认 dry-run；未知字段 / 畸形 JSON / 尾随多余内容 / 读至 EOF 触发
  SproxySig bodyValidator 哈希校验失败 ⇒ `400`（不触发回收、不改状态）。

- 判据复用只读孤儿审计的 fail-closed 校验：引用集合 = 索引 + 逐容器重读**全部** file meta，
  池引用（dedup）单独保护；引用集合不可信（无 meta / 孤儿占比超阈值）⇒ 拒绝出清单，更拒绝删；
- **异步语义**（与 `/gc`、`/reclaim-stray` 一致）：首触/`?refresh=1` ⇒ **202**；完成 ⇒ **200** `{state:"done", report}`；
  失败 ⇒ **503**；不支持 ⇒ `501`；
- CLI：`sclient volume reclaim-orphans --volume <卷> [--backup-dir <dir> --dry-run=false]`。

### POST /api/volumes/{name}/reclaim-stray

回收**索引外/僵尸 meta**（元数据审计里的 `stray_metas`）：先备份 meta blob，再删 meta，最后删它引用且
**无任何活引用**的分块。默认 `dry_run`；写模式必须给 `backup_dir`。

```json
{"backup_dir":"/backup","dry_run":true}
```

- 请求体严格校验：空体 ⇒ 默认 dry-run；未知字段 / 畸形 JSON / 尾随多余内容 / 读至 EOF 触发
  SproxySig bodyValidator 哈希校验失败 ⇒ `400`（不触发回收、不改状态）。
- 判据（fail-closed，逐条）：索引非空；meta 名不在索引；
  整文件 sha256 **命中某个索引文件 ⇒ 判为冗余 meta**（数据由索引内活文件承载）：**只删 meta blob、不删块**
  （块名由内容派生，很可能正被活文件使用），并在报告里计入 `duplicate_metas` 与 `items[].duplicate`；
  两类都走**同一段删块逻辑**：每块逐个检查活引用，**被任何活文件引用 ⇒ 保留**，否则回收
  （真机实测：冗余 meta 的块常在自己的容器里、活文件用另一容器的同名块 ⇒ 不删会留下 24-33 个孤儿块/文件）；
- 顺序：**先删 meta 再删块**（无主 meta 先删才不会留下「引用缺失块」的 meta；中断最坏只留孤儿块，GC 可清）；
- **异步语义**（全卷扫描 90s~数分钟，与 `/gc` 一致）：首次或 `?refresh=1` ⇒ **202** `{state:"running"}`；
  完成 ⇒ **200** `{state:"done", report:{...}}`；失败 ⇒ **503**；后端不支持 ⇒ `501`；
- CLI：`sclient volume reclaim-stray --volume <卷> [--backup-dir <dir> --dry-run=false]`。

### POST /api/volumes/{name}/repair-chunks

**只修复缺失的数据分块**（不重传整文件；`meta` 不改）。请求体：

```json
{"path":"jav/a/x.mp4","source":"/path/to/original.mp4","backup_dir":"/backup","dry_run":false}
```

- `path`：卷内 rel（`jav/...` 或 `<owner>/user/...`，服务端按调用者 owner 归一）；
  归一后必须通过路径守卫（含 `..` / 内部保留 `.__` 前缀等非法形态 ⇒ `400`，不调用修复后端）；
- `source`：**本机源文件**（只读；大小须与 meta 一致，否则拒绝）；
- `backup_dir`：**非 dry-run 时必填**——服务端先备份该文件的 `meta.blob.bak`（加密 meta 原样）
  + `manifest.json`（CID/salt/分块计划/容器清单），**备份失败即中止**；
- `dry_run=true`：只报告 `missing`，不备份不写。
- 请求体严格解析：未知字段 / 尾部多余 JSON 或垃圾 / 读至 EOF 触发 SproxySig bodyValidator
  哈希校验失败 ⇒ `400`（不调用修复后端、不改状态）。

响应：`{success:true, report:{rel,container,missing,repaired,still_missing,backup_dir,dry_run}}`。
卷不支持该能力 ⇒ **501**（不支持，非无异常）。CLI：`sclient volume repair-chunks <卷>:<路径> --source <本机源> [--backup-dir <dir> --dry-run=false]`。

#### 从 erasure parity 自愈（`from_parity`，2026-12-05）

卷启用 `erasure` 时可用 `from_parity: true`（与 `source` / `source_url` 互斥，三者只能给一个）：

```json
{"path":"jav/a/x.mp4","from_parity":true,"backup_dir":"/backup","dry_run":false}
```

- **无需任何外部源**：parity ^ 其余分块复原缺失块明文 → 重算同名同字节密文 → 写回（先备份）；
- 复原结果必须通过 `OrigSHA256` 校验（XOR 只能恢复**一块**，多块缺失会得到垃圾 ⇒ fail-closed）；
- 未启用 erasure / 文件无 parity 记录 ⇒ 明确报错（不猜、不静默成功）；后端不支持该能力 ⇒ `501`；
- **修复成功即闭环事项**：`repair-chunks` 实际修复了分块且无残留时，对应的
  `blob_chunk_missing` 事项自动标记为 `resolved`（`note` 记录 repaired 数量）；
  dry-run / 未修任何块 / 仍有残留**不闭环**（清单必须反映真实状态）。
- **卷内同内容副本（`from_volume_copy`，2026-12-08）**：卷内还有一份**整文件 sha256 相同**且自身
  完整（无缺失分块）的副本时，可直接从副本读缺失块的明文区间再重算写回——**零外部依赖**
  （不联网盘、不用分享、不需本地原件）。未给 `source`/`source_url` 时服务端**自动**先试这条路；
  无副本或副本自身也缺块 ⇒ `ErrNoVolumeCopy`（不适用 ⇒ 转人工换源），不会静默改选别的内容。
- 事项状态语义：执行器返回「不适用自动处理」（如该卷未启用 erasure 且未开启来源解析）时，
  事项**立即转 `needs_human`**（`last_error` 写明原因），**不消耗重试额度、不计失败**；
- **自动修复**：配置 `repair_auto_backup_dir` 后，元数据审计发现的 `blob_chunk_missing` 事项会
  按既有重试策略自动修复（先备份 → 修复 → 复核；失败达上限转人工）。源优先级：
  ⓪ 卷内同内容副本（`RepairChunksFromVolumeCopy`，零外部依赖）→ ① erasure parity（无需外部源，本路径）
  → ② 配了 `repair_resolve_source` 时，把 meta 记录的
  `source_url` 经解析器换成直链再修（分享含多文件时按 `name+size` **唯一命中**才用，否则拒绝猜）。

#### 远端直链源（`source_url`，2026-12-05）

本地没有原件时可用 `source_url`（与 `source` 互斥，同时给 ⇒ `400`）：

```json
{"path":"jav/a/x.mp4","source_url":"https://example.com/x.mp4","backup_dir":"/backup","dry_run":false}
```

- **安全默认**：服务端必须配置 `repair_source_allow_hosts`（默认空 = **禁用远端源**，fail-closed）；
  只允许 `https`；主机必须命中白名单；
- **只按区间拉取缺失块覆盖的范围**：远端必须返回 `206 Partial Content`，否则报错
  （**绝不静默整文件下载**）；
- 首次探测必须校验远端 `Content-Range` 总长度与 meta 记录一致（不一致 ⇒ 拒绝，防用错源写出错数据）；
- 后端未实现该可选能力 ⇒ `501`（不静默降级成本地源修复）；
- 写回流程与本地源**完全一致**（同一实现）：先备份 → 逐块重算密文 → 写回 → 复核。

### GET /api/volumes/{name}/meta-audit

**只读**审计元数据层（跑 GC 清理墓碑前确认健康）。异步任务，状态码语义与 `/orphans` 一致：

| 情况 | 响应 |
|---|---|
| 首次 / `?refresh=1` / 进行中 | `202` `{"state":"running","started_at":"..."}` |
| 完成 | `200` `{"state":"done","report":{...}}` |
| 失败 | `503` |
| 卷不支持 | `501`（**不得**当作"无异常"） |

`report` 字段：`containers` / `file_metas` / `live` / `tombstones` / `unreadable` /
`dir_metas` / `dir_unreadable` / `missing_chunks` / `missing_samples[]`。

判据：`unreadable` 与 `dir_unreadable` > 0 ⇒ 密钥或数据损坏信号；`missing_chunks` > 0 ⇒ **存活文件缺块（数据缺口）**，
此时**禁止**做任何清理。CLI：`sclient volume meta-audit --volume <卷> [--wait] [--refresh]`。

### GET /api/volumes/{name}/orphans

**只读**列出卷内「未被任何 meta 引用、且非去重池引用」的分块 blob（清理前人工评审）。
**异步任务**：生产卷需约 1800 次外部往返（每容器列举 + 每个 file meta 读取解密），同步请求会超时。

| 情况 | 响应 |
|---|---|
| 首次调用 / `?refresh=1` | `202` `{"state":"running","started_at":"..."}`（后台开始审计） |
| 进行中 | `202` `{"state":"running","started_at":"..."}` |
| 完成 | `200` `{"success":true,"state":"done","started_at":..,"ended_at":..,"report":{"containers":N,"chunks":[{container,name}]}}` |
| 任务失败 | `503` `{"success":false,"state":"failed","message":"..."}`（可 `?refresh=1` 重试） |
| 卷不支持该能力 | `501`（**不得**当作"无孤儿"） |

语义要点：
- **同卷单飞**（运行中重复调用只返回状态，不会重复执行）；结果缓存到下次 `refresh=1`；
  同名用户卷按 `(owner, 卷名)` 隔离作业/结果/维护互斥（互不串卷泄漏）
- 后台任务用**独立 ctx**（客户端断开不中断审计），总时限 2h。
- 引用集合以**磁盘树**为权威（逐 meta 解密），内存索引仅用于省去容器列举；
  任一 meta 读/解密失败 ⇒ 整体 fail-closed（返回 `ErrOrphanAuditUnsafe`，不给可能误导的清单）。

### GET /api/files/locate?checksum=<sha256>&volume=<卷>

按**内容 sha256** 反查卷内路径（返回 `{"paths":[...]}`，卷内相对路径列表）。

**为什么需要**：上传结果/manifest 里记录的 `rel` 是**上传当时的快照**，文件事后可能被
**命名纠正**（`<CODE>.ext` → `<CODE> <标题>.ext`）或**目录搬移**（`<桶>/<目录>/…` →
`<卷内基准>/<桶>/<目录>/…`）⇒ 用旧 `rel` 做 `HEAD /api/files/stat` 会 `not found`。
按**内容**反查即可稳定判定「同一内容现在在哪」，调用方（如"重入校验后清理本地原件"）
据此安全判定，不必依赖易变的路径。

| 情况 | 响应 |
|---|---|
| 命中 1 条或多条 | `200` + `{"paths":["<rel>", ...]}`（字典序，大小写不敏感匹配） |
| 无命中 | `200` + `{"paths":[]}`（**空数组 ≠ 不支持**） |
| 服务端未装配该能力 | `501`（**不得**当作"无命中"处理） |
| 缺 `volume`/`checksum` | `400` |

实现：纯**索引反查**（读热字段整文件 SHA-256）⇒ **不下载任何数据、不加载冷 meta**。
外部卷按 `(owner, 卷名)` 取卷视图（同名用户卷各自反查自己的卷，不因重名歧义误报不支持）。

### GET /api/files?subdir=...

列出指定目录下的文件与子目录。`subdir` 缺省时列出根目录。

**性能（roadmap P0）**：列表走**增量文件索引**（首次使用全量构建 + 写路径增量维护，
与搜索同源），大目录亚秒级；语义与实时扫描逐字一致——目录条目 `IsDir=true`（name 为
basename）、文件条目带 `size/mtime/checksum/volume`、`subdir` 只列直接子项、在途临时文件
不可见、`?volume=` 只列该卷文件（目录条目跨卷聚合仍全列）。索引缓存语义：不经领域写
路径的旁路写（如版本恢复）需使索引失效后才可见（`InvalidateIndex`，装配层自动调用）。

支持分页参数 `offset` 和 `limit`，以及排序参数 `sort` 和 `order`。向后兼容（旧客户端不传分页参数时行为和原来一致）。

| 查询参数 | 默认值 | 描述 |
|---|---|---|
| `subdir` | `""`（根目录） | 列出指定子目录 |
| `offset` | `0` | 跳过前 N 个条目 |
| `limit` | `0`（不限制） | 最多返回 N 个条目 |
| `sort` | `"name"` | 排序字段：`name`、`size`、`time` |
| `order` | `"asc"` | 排序方向：`asc`、`desc` |

响应（分页模式下新增 `total`、`offset`、`limit` 顶层字段）：
```json
{
  "files": [...],
  "total": 10,
  "offset": 0,
  "limit": 10
}
```

- **聚合视图的部分失败**（`partial` + `failed_volumes`，2026-12-04 读面契约）：多卷聚合时若
  **某个卷列举失败**，该卷被跳过（失败隔离：一个坏卷不该藏起其它卷的内容），但响应会带
  `"partial": true, "failed_volumes": ["<卷名>"]` —— 否则「读不到」与「本来没有」在界面上完全
  无法区分（UI 会在列表上方提示「部分卷读取失败，结果可能不完整：<卷名>」）。
  显式 `?volume=<卷>` 的失败**不走**本字段，仍整体 **502**（单卷读不到必须整体失败）。

### GET /api/files/search?q=keyword[&tag=label]

递归搜索文件名中包含 `q` 的文件（不区分大小写）。`q` 为空时返回空列表。
`tag` 非空时**按标签精确过滤**（roadmap 11.10-④）：只返回含该标签的文件，与 `q` AND
组合；`q` 为空 + `tag` 非空 = 按标签过滤全部文件（不退化 400）。

| 查询参数 | 说明 |
|---|---|
| `q` | 搜索关键字（不区分大小写）；与 `tag` 都为空时 400 |
| `tag` | 标签精确过滤（可组合）；非法标签（非 `[A-Za-z0-9_\p{L}-]{1,32}`）不命中 |
| `volume` | 只搜索指定卷（空 = 全卷）；用于避开慢外部卷或只看某卷 |
| `timeout` | 可选单卷遍历上限（Go duration，如 `30s`）；默认 3s，上限 30s；仅影响外部卷慢遍历，非法/≤0 ⇒ 400 |
| `offset` / `limit` | **可选分页**（2026-10-29）：不传 = 返回全部（兼容既有契约）；显式传则按 List 语义（`limit` 缺省 1000、上限 10000），`total` 恒为全部命中数 |

响应格式与 `GET /api/files` 相同 — `{"files": [...]}`，但 `name` 为完整相对路径。

**覆盖范围**（2026-10-30 起为**全卷**）：本地卷走内存增量索引；**外部卷**（S3/WebDAV/baidupcs/
secretdata 等）经**卷状态缓存**（`volumestate`，TTL=0 + 写穿 + `volume refresh`）递归列举后聚合
——首次遍历付出远端成本，之后命中缓存。**secretdata 外部卷**直读其加密索引快照/内存索引
（`ListAllEntries`），不逐目录远端列举。上限：深度 ≤ 16、单请求条目 ≤ 50000、**单卷超时 3s（可用 `timeout` 显式加长，上限 30s）** /
全局默认 10s（显式单卷 timeout 大于 10s 时同步放宽，超限截断）；单卷列举失败被隔离（其它卷结果照常返回）。`tag` 是本地卷元数据，`tag` 非空时
不遍历外部卷（结果只含本地卷）。

- **截断必须显式**（`truncated`，2026-12-04 读面契约）：外部卷遍历触达条目/超时上限时响应带
  `"truncated": true` —— 否则「没读完」与「只有这些命中」在界面上无法区分（UI 提示
  「搜索结果达到上限已截断，可缩小关键词或指定卷后重试」）。
  与 `partial`（某卷**读不到**，见 `/api/files`）区分：`truncated` = 读得到但没读完（成本上限）。
索引失效/重建见 `POST /api/volumes/refresh`（同步全量失效搜索索引 + 卷状态缓存）。

| 状态码 | 含义 |
|---|---|
| 200 | 搜索完成（可能为空结果） |
| 401 | 未授权 |
| 500 | 服务端 WalkDir 失败 |

### GET /api/search/semantic?q=&topk=

语义检索端点（向量索引未装配 → `404`，零回归）。

- 认证：主 mux `reader`（SproxySig）/ 隧道内层 `tunnel`
- query 参数：
  - `q`（必填）：查询文本（trim 后为空 → `400`）
  - `topk`：返回条数（默认 10，上限 50；非法值回落默认）
- 响应：`{"results": [{"file": {…FileInfo…}, "score": 0.83}], "mode": "semantic"}`
  - `mode=semantic`：向量相似度命中；比对范围限于请求者 owner 的向量索引
  - `mode=keyword`：**回退**（装配层未把 `q` 向量化，或检索失败）——按文件名关键词搜索返回，
    `score` 恒 0；不返回 5xx（fail-safe）
- 错误：`400` `q` 为空 / 检索失败；`404` 语义搜索未配置（`vector` 未装配）

### PUT /api/files/meta?filename=

元数据补录（已上传文件的 `extra` 旁路更新：读–校验–合并–写 sidecar，不重算内容哈希）。

- 认证：主 mux `user`（写子组）/ 隧道内层 `tunnel`
- query 参数：`filename`（必填，经 `ValidateFilePath`）
- 请求体（≤ `max_file_meta_bytes`，默认 10 MiB；`extra` 完整 JSON 序列化后的上限同此）：
  ```json
  {"extra": {"code": "EXAMPLE-001", "maker": "STUDIO X"}, "mode": "merge"}
  ```
  - `mode`：`merge`（缺省，新增/覆盖同名键，不删旧键）/ `replace`（整表替换）/ `delete`（删指定键）
  - `extra` 的键值经 `meta.TrimExtra` 清洗 + `meta.ValidateExtraLimit` 校验；`merge`/`replace` 时不得为空，
    `delete` 至少一个键
  - `x_` 自定义扩展允许任意可 JSON 序列化的**嵌套 map/array**（不再限制深度/键数），只受完整序列化
    大小上限约束；白名单字段类型/长度不变
  - 请求体严格解析：未知字段 / 尾部多余 JSON 或垃圾 / 读至 EOF 触发 SproxySig bodyValidator
    哈希校验失败 ⇒ `400`，不调用元数据更新
- 响应：`{"success": true, "message": "meta extra 已更新"}`
- 错误：`400` filename 为空 / 请求体非法 / `mode` 非法 / `extra` 为空或校验失败；
  `503` 元数据能力不可用（`ErrMetaUnavailable`）；`409` 其余域层失败（无 sidecar / 并发覆盖 / 卷不支持 /
  文件不存在或路径非法——handler 把域错误统一映射为状态冲突，按 message 区分原因，可重试）
- 副作用：审计 `file_meta_update`（成功）

### GET /api/files/meta?filename=

读取文件的自定义元数据 `extra` 与原始文件时间。

- 认证：主 mux `reader`（只读子组）/ 隧道内层 `tunnel`
- query 参数：`filename`（必填）
- 响应：`{"extra": {"code": "EXAMPLE-001"}, "mtime": "2026-11-03T12:00:00.000000000Z",
  "ctime": "…"}`
  - 文件存在但无 extra → `extra` 为空对象 `{}`；`mtime`/`ctime`（RFC3339Nano UTC）为附加字段，
    无时间信息时省略
- 错误：`400` filename 为空；`404` 文件不存在（`files.HTTPError` 状态直传）；`500` 读取失败

> additive 字段（2026-12-10）：本地卷额外返回 `tags` / `total_sha256` / `size`（供本地 meta 侧车
> 判断归属与展示标签）；缺失时省略——旧客户端不受影响。
>
> 去冗余（2026-12-10）：标签的存储形态是 `extra.tags`，对外投影只保留**顶层 `tags`** ⇒
> 响应里的 `extra` 会**剔除 `tags` 键**（避免同一事实两份、且可能与合并结果不一致）。
>
> 同源读取（2026-12-10）：顶层 `tags` 由**tag store** 读取（与 `GET /api/tags` 同一实现），
> 不再直接读 meta sidecar 的历史字段——否则 `tag show` 有值而 `meta` 为空。

### GET /api/tags

读取单个文件的用户标签。

- 查询参数：`filename`（必填，用户可见相对路径；支持卷 URI）
- 响应：`{"success":true,"tags":["hot","red"]}`（`tags` 为空数组 = 未打标）
- 只读，不改任何状态；`filename` 缺失 → 400；**文件不存在/未打标返回空数组 200**（仅校验路径合法性，不做存在性探测，避免外部卷刚上传未入索引时误报 404 —— 存在性请用 stat/list 判定）
- 对应 `sclient tag show <file>`

### POST /api/tags

为文件打标签（roadmap 11.10-④）。标签规则：`[A-Za-z0-9_\p{L}-]{1,32}`（1-32
字符），每文件 ≤20 个，自动去重排序。打标/搜索不影响既有语义（索引快照带 tags 字段，
重启不丢；索引失效重建从 meta/tags store 重新合并）。

| 查询参数 | 说明 |
|---|---|
| `filename` | 打标文件名（单文件形态） |
| `tags` | 逗号分隔标签列表（如 `a,b,c`） |

JSON body 批量形态（body 存在且 `files` 非空时优先；严格 JSON：未知字段 / 尾部多余内容 ⇒ 400，
并读至 EOF 触发 SproxySig 哈希校验）：

```json
{"files": ["a.txt", "dir/b.txt"], "tags": ["work", "重要"]}
```

| 状态码 | 含义 |
|---|---|
| 200 | 打标成功（`{"success":true,"message":"标签已更新"}`） |
| 400 | 标签非法/超量/缺参（整批拒绝，不部分成功） |
| 404 | 文件不存在（整批拒绝） |
| 500 | 标签存储写失败（索引不更新，下次构建以 store 为准） |
| 501 | 该卷后端未实现 meta 扩展更新（如 baidupcs 外部卷）⇒ 不支持标签，客户端应跳过 |

> 存储形态（2026-12-10 统一）：标签**只存 `FileMeta.Extra["tags"]`**（原生 meta 卷一直是该形态）；
> 主文件已不存在（残留 sidecar）或大小与 sidecar 不一致（疑并发覆盖）⇒ 拒绝打标（不写孤儿/陈旧 sidecar）；
> 经上传/`meta` 补录直接写 `extra.tags` 时同样受标签规则校验（元素 `[A-Za-z0-9_\p{L}-]{1,32}`、
> 最多 20 个，按字符计长），非法值 ⇒ 拒绝写入。
> `FileMeta.Tags` 为历史字段，仅用于读取旧数据（与 `extra.tags` 合并去重）；写路径不再写入，
> 避免同一语义两份存储漂移。标签顺序按字典序规范化（与「自动去重排序」契约一致）。
> 本地卷若 sidecar 与主文件大小不一致（疑并发覆盖）⇒ 拒绝打标（500，保留旧 sidecar）。

## 分块上传/下载

### POST /upload/init

初始化分块上传会话。请求体为严格 JSON（未知字段 / 尾部多余内容 ⇒ 400）。请求体 JSON：

```jso

> 能力语义（2026-12-10）：底层卷未实现 meta 扩展更新（如 baidupcs 外部卷）⇒ **501**
> （此前 500，误导为服务器故障）；客户端应判定「该卷不支持标签」并跳过。
n
{
  "upload_id": "客户端生成的稳定ID（SHA256(filename|size|mtime|checksum)[:32]）",
  "filename": "sub/dir/file.bin",
  "total_size": 12345678,
  "chunk_size": 4194304,
  "total_chunks": 3,
  "file_checksum": "整个文件的 SHA-256 hex",
  "file_mod_time": 1750000000000000000
}
```

响应 200：
```json
{"success": true, "upload_id": "...", "chunk_size": 4194304, "message": "..."}
```

如果 `upload_id` 存在 → 自动续传，`message` 中说明缺失分块数。

**分块计划上界**：`total_chunks` 不得超过 `65536`（服务端按 `total_chunks` 等长分配两块元数据，
上限用于防内存放大）；超过返回 400。由此可得单文件实际上限 ≈ `65536 × (64 MiB − 4 KiB)`（服务端单块硬限制 `internal/size.DefaultChunkBodyLimit`，**不可配置**）
（默认配置约 **3.999 TiB**）；若客户端把 `chunk_size` 设得很小（如 4 KiB），可上传的单文件
会相应缩小到 256 MiB（协议未定义 `chunk_size` 下界）。默认客户端（sclient / Web UI / SDK）
自适应 4 MiB–64 MiB，单文件 ≤32 GiB 时恒为 ~512 块，不受影响。

> 注意：`chunk_size` 超过服务端上限时会被**裁剪**，此时 `total_chunks` 会被重算并以重算值
> 再校验一次——因此「声明值恰好等于上界」也可能因裁剪后的重算而超出。

### POST /upload/chunk

上传单个分块（multipart）。

| 表单字段 | 内容 |
|---|---|
| `upload_id` | init 时拿到的 ID |
| `chunk_index` | 0-based |
| `chunk_checksum` | **必填**，本块的 SHA-256 hex（64 位） |
| `chunk` | 文件二进制 |

| 状态码 | 含义 |
|---|---|
| 200 success | 接收成功（或幂等）。**持久化契约**：返回 200 时该块的校验值已落盘（每块一个 `chunk-<i>.sha256` sidecar），进程被 kill -9 后重启仍判为已接收（内容校验通过即可续传，无需重传） |
| 200 should_retry | SHA-256 校验失败，客户端应重传 |
| 400 | 缺字段 / chunk_checksum 不是 hex |
| 404 | upload_id 不存在或已过期 |
| 409 should_retry | 该会话正在合并（`complete` 的「全文件校验 → rename」窗口，毫秒级）——**瞬态**，客户端应稍后重试同一分块；不重试会被视为永久失败 |
| 410 | 上传已完成 |
| 413 | 单块超过服务端硬限制 64 MiB（`internal/size.DefaultChunkBodyLimit`，不可配置） |

### GET /upload/status?upload_id=&filename=

查询上传状态。优先按 upload_id 查；如果 upload_id 找不到，可用 filename 查
（用于跨进程恢复客户端 ID 丢失场景）。

### GET /upload/sessions

列出**当前 owner 未完成**的上传会话（`complete` 成功后的已完会话不列出）。

- 认证：主 mux `user`（SproxySig）/ 隧道内层 `tunnel`
- 响应：
  ```json
  {"success": true, "sessions": [{"upload_id": "…", "filename": "dir/a.bin", "total_size": 12345678,
    "received_count": 2, "total_chunks": 3, "file_checksum": "…", "file_mod_time": 1750000000000000000,
    "status": "uploading"}]}
  ```
  - `status` 恒为 `uploading`（已完会话被过滤）；无会话或上传存储未装配 → `{"success": true, "sessions": []}`
  - 会话按租户隔离（per-tenant store 天然只含本 owner 会话）

### POST /upload/complete

合并所有分块。请求体为严格 JSON（未知字段 / 尾部多余内容 ⇒ 400）：`{"upload_id": "..."}`。

服务端会按序读取所有 chunk 文件、流式合并、再次计算完整文件 SHA-256 并与
`file_checksum` 对比。校验失败时**不保留**已合并文件。

> **会话回收与重复 complete 的返回值**：`complete` 成功后服务端会清理该会话（进程内的延迟清理；
> 停机时立即执行一次），并在 TTL（默认 24h）后**兜底回收已完成会话**（此前已完成会话永不回收，
> 表与磁盘会随上传单调增长）。因此对同一 `upload_id` 重复 `complete`：会话仍存在时返回 200
> （幂等）；已被回收后返回 **404**（会话不存在）。
> 另：`upload_id` 已被新会话复用（同 `filename|size|mtime|checksum` 重试即同 id）时，绑定旧会话的
> 清理会**整项跳过**，不会误删新会话的会话目录与在途临时文件。

成功响应体带与单次上传**同一枚举**的 `outcome`（`created` / `replaced` / `unchanged`）：
重复 `complete`（会话已完成）返回 `unchanged`；版本化覆盖返回 `replaced`。

### GET /download/chunk?filename=&offset=&length=

自定义分块下载端点。响应头包含 `Content-Range`、`X-Chunk-Checksum`。

**区间响应契约**（2026-12-04 实测固定）：

| 情形 | 响应 |
| --- | --- |
| 正常分块 | `200` + `Content-Range: bytes <offset>-<end>/<size>` + `X-Chunk-Checksum`（本块 SHA-256）+ `X-File-Checksum`（整文件，若有台账） |
| `length` 超过剩余长度 | 截断到文件尾；`Content-Range` 的 `end` 与**实发字节**一致 |
| `length` 超过服务端上限（`MaxChunkHashBuf`） | 按上限截断 |
| **空文件**（`size=0`） | `200` + `Content-Length: 0`，**不发 `Content-Range`**（`bytes 0--1/0` 非法：first>last 且 `/0`） |
| `offset >= size`（非空文件） | **416** `offset 超出文件大小` |
| `offset < 0` / `length <= 0` / 非数字 | **400** `无效的 offset 或 length` |

> 与标准 `Range` 的关系：`offset >= size` 在 `GET /download`（`http.ServeContent`）同样是 416，
> 但本端点是**自定义参数**（不是 `Range` 头），故错误体是 JSON 而非空体。

支持与 `GET /download` 同名的 `ciphertext=1`：at-rest 加密卷按**密文坐标**
（`offset`/`length`/`size` 均为密文字节）返回存储原样字节；缺省返回明文。

> 推荐：标准 `GET /download` + `Range: bytes=` 与本端点等价，且更易穿越 CDN。
> 本端点保留以维持向后兼容、支持 SHA-256 单块校验场景。

## 目录

### POST /mkdir?dirname=...

创建目录（递归，等价 `mkdir -p`）。

- `dirname`（必填）：相对 user 桶的路径。
- `volume`（可选）：**显式目标卷**。指定时目录建在该卷；不传时按 placement 选
  **首个视图卷（默认卷优先）**——多卷环境下「落哪张卷」对调用方不可预期，
  故 Web UI 在聚合视图（全部卷）禁用建目录并要求先选卷。
- 未知卷 / owner 不在该卷视图（ACL）⇒ fail-closed 报错（**不静默改道默认卷**）。
- 目标路径落在**封装卷占用的源区间**（封印）⇒ **409** `该路径由封装卷管理，禁止直接写入`
  （语义性拒绝，不是 500；upload 走同一映射）。
- 目标路径被**同名文件**占用 ⇒ **409** `目标路径已被同名文件占用`（此前误报 500）。
- **成功语义可机器判定**（与 `POST /upload` 同一枚举）：`outcome=created`（本次真的建了）/
  `outcome=unchanged`（**目录已存在**，`MkdirAll` 幂等，什么都没发生；文案为 `目录已存在: <path>`）。
  此前两者都回「目录已创建」⇒ 用户复用已有目录名时界面声称「创建了」而实际没发生。

### POST /rmdir?dirname=&force=true

删除目录。`force=true` 时递归删除内容；否则仅允许空目录。
同时清理 checksum store 中相同前缀的所有记录。

### GET /api/du?path=&volume=

按目录递归统计（目录数/文件数/字节）。

- 认证：主 mux `reader`（SproxySig）/ 隧道内层 `tunnel`
- query 参数：
  - `path`：目录相对路径（缺省 = 当前卷 user 桶根；前导 `/` 被忽略，`/` 等同缺省）
  - `volume`：卷名（可选；指定后只在该卷定位，未命中/无权限 → 404，不泄卷存在性）
- 响应：
  ```json
  {"success": true, "data": {"path": "user/dir", "dirs": 2, "files": 7, "size": 1048576}}
  ```
- 错误：`400` 路径非法（含非法 filename）/ 租户不可用；`404` 路径或卷不存在（不泄卷存在性）；
  `500` 遍历失败（错误体 `{"success": false, "message": "遍历目录失败"}`——**fail-closed**，
  不把部分结果当完整结果）
- 外部卷（无本地 Root）走同一可信链的外部 FS 递归统计，跳过 `.__` 元数据与
  `checksums.json`/`LAYOUT_VERSION`；响应 `data.path` 归一为 `/` 开头的用户可见路径；
  外部 FS 按 `(owner, 卷名)` 解析（同名用户卷互不串用；重名歧义不再 404）。

### GET /api/dedup/report?mode=&subdir=&max_files=&owner=

重复文件发现（roadmap 11.5-⑦）：找出同内容的多个文件副本，报告可回收空间。

**纯只读**（只遍历读数 + SHA-256，不改文件、不动台账）⇒ GET。

- 认证：主 mux `auth`（SproxySig，已认证运维面，同 `/api/verify`）/ 隧道内层 `tunnel`
- query 参数：
  - `mode`：`ledger`（默认，**瞬时**）或 `scan`（**权威**，重 IO）
  - `subdir`：`scan` 模式下的 user 桶内相对子目录（缺省 = user 桶根）
  - `max_files`：文件数上限提示（缺省/0 = 默认 10 万；负值 → 400）
  - `volume`：目标卷名（缺省 = 请求者默认卷根）。**指定外部卷**（`baidu`/`s3`/`webdav`…）
    时走 FS 抽象扫描；卷不存在 ⇒ **404**（不静默回落默认卷根，否则会扫错目标却显示成功）；
    同名用户卷按 `(owner, 卷名)` 解析（各自扫描自己的卷，不因重名 404/串卷）
  - `owner`：仅 **admin** 可指定（跨租户扫描）；缺省 = 请求者自身
- 两种模式的取舍：

  | 模式 | 耗时 | 给出 size/可回收字节 | 前提 |
  | --- | --- | --- | --- |
  | `ledger` | 毫秒级 | **否**（`duplicate_bytes` 恒 0） | `dedup.enabled=true` 时台账非空 |
  | `scan` | 与文件数成正比（5 分钟硬超时） | **是**（`size × (refs-1)`） | 任意配置可用 |

  **外部卷的关键优化**：`scan` 优先使用远端 `ListDir` 已带的 `sha256`（baidupcs 经
  `metaByExactList` 会带 md5/sha256）⇒ **不必为算哈希把每个文件下载一遍**。只有远端未给哈希时
  才 `OpenRead` 流式计算。对 1.9 TB 的网盘这是"能不能扫"的差别，不是快慢差别。

  台账只存 `checksum → [volume, rel]`，**不含 size**，所以「可回收多少字节」必须走 `scan`。
- 响应：
  ```json
  {
    "mode": "scan", "owner": "alice",
    "groups": [
      {"checksum": "<sha256>", "size": 17,
       "refs": [{"volume": "", "rel": "user/a.txt", "mod_time": 1796000000000000000},
                {"volume": "", "rel": "user/sub/b.txt", "mod_time": 1796000000000000000}]}
    ],
    "scanned_files": 3, "total_bytes": 44, "duplicate_bytes": 17,
    "truncated": false, "errors": []
  }
  ```
- `truncated=true` 表示 ctx 超时/取消（返回**已扫部分**，不当作完整结果）；
  `errors[]` 记录单个文件的读/哈希失败（其余组仍完整）。
- 跳过：symlink（不跟随）、`meta`/`cloud`/`archive`/`chunk`/`version`/`trash` 桶、
  `.__` / `__` 前缀的魔法目录。
- 错误：`400` mode 非法 / `max_files<0` / 租户根不可用；`403` 非 admin 指定他租户；
  `500` 扫描失败（fail-closed，不把部分结果当完整结果）
- 指标：`sproxy_dedup_scan_total{result}`（`ok`/`truncated`/`error`）+
  `sproxy_dedup_duplicate_bytes`（gauge，**从未扫描过则不存在**——`0` 是合法结果「确实没有重复」，
  两者必须可区分）。

## 回收站（trash）

软删（`POST /delete?filename=…&soft=true`）把文件移入**文件所在卷**的 `trash` 桶，可在 TTL 内恢复。
多卷语义：各卷独立管理 + 列表汇总展示（`volume` 字段标识来源）。

- 认证：主 mux `auth`（SproxySig）/ 隧道内层 `tunnel`
- 外部卷软删 **fail-closed**（无回收站实现 → 拒绝）；硬删（不带 `soft`）不受影响。
  多卷部署下本地卷文件的软删不受外部卷存在性影响（先本地定位，命中即软删）。

### GET /api/trash?volume=

列出回收站条目。`volume` 缺省 = 汇总 owner 可见的**全部本地卷**；指定则只列该卷。

```json
{"entries": [{"trash_rel": "trash/user/dir/a.txt.__deleted__", "name": "dir/a.txt", "volume": "main"}]}
```

- `trash_rel`：回收站内路径（恢复时作为 `file` 参数）；`name`：解码后的原相对路径；
  `volume`：条目所在卷
- 只列主文件条目（目录与服务端 `<flat>.meta.__deleted__<nano>` sidecar 条目不列；判定只看条目 basename 后缀，用户目录名含 `.meta` 不影响其下条目）；**无条目时 `entries` 为 `[]`**（不是 `null`）
- 条目路径解析以**最后一个** `.__deleted__` 作为删除后缀分隔（用户目录名可合法包含该串，不影响 `name` 解码/恢复/配额释放）
- **结果完整性**：汇总多卷时若某卷回收站读不到（`Abs` 失败 / 遍历中止），响应仍是 `200`
  并带 `"partial": true` + `"failed_volumes": ["<卷名>", …]`；已读到的条目照常返回。
  回收站是「还剩什么」的唯一视图，漏卷必须让用户看见（不标注 ⇒ 会被读成「已彻底删干净」）。
- 错误：卷不存在/无权限 → 该状态码（错误体 `{"entries": [], "message": "…"}`）；其它失败 `500`

### POST /api/trash/restore?file=&volume=

恢复条目回 `user/` 原路径。

- `file`（必填）：`GET /api/trash` 返回的 `trash_rel`；缺省/非归一形态（含 `..`/`.`/重复斜杠）/meta sidecar ⇒ `400`
- `volume`（可选）：缺省 = **跨卷定位**（条目只存在于软删时所在卷）
- 响应：`{"success": true, "message": "已恢复"}`
- 错误：`400` file 为空；条目不存在/目标已存在等 → `files.HTTPError` 状态直传；其它 `500`
  `{"success": false, "message": "恢复失败"}`（并记服务端 error 日志）
- 事务性：主文件与同代 meta sidecar 一起恢复；sidecar 搬回失败 ⇒ `500` 且主文件回滚到回收站原条目
  （不静默留下无 sidecar 的「半个恢复」，修复后可重试）

### DELETE /api/trash?file=&volume=

**彻底删除单个**回收站条目（回收站内的删除恒为硬删，不受「默认删除方式」配置影响）。

- `file`（必填）：`GET /api/trash` 返回的 `trash_rel`；缺省/非归一形态（含 `..`/`.`/重复斜杠）/meta sidecar ⇒ `400`
- `volume`（可选）：缺省 = **跨卷定位**（条目只存在于软删时所在卷）
- 行为：删除主文件 → 删除**同代** meta sidecar（同代 = 同一 `__deleted__` 后缀的 nano；多代软删不会误删别代 meta）；
  **删除成功后**才按原 rel 释放主文件与已删 meta sidecar 的配额（主删除失败不释放、不双放；meta 删除失败保留其配额并打 WARN）
- 响应：`{"success": true, "message": "已彻底删除"}`；审计动作 `trash_purge`
- 错误：条目不存在 ⇒ `404`；卷无权限/不存在 ⇒ 状态直传；其它 `500`

### POST /api/trash/empty?volume=&all=1

清空回收站。

- `volume=<卷>`：只清该卷；`all=1`：清全部卷；**二者皆无 = 只清默认卷**（破坏性范围不静默扩大）；
  `volume` 与 `all=1` 同时指定 ⇒ `400`（范围冲突，不删除任何条目；旧实现只清该卷却回报「全部卷已清空」）
- 响应：`{"success": true, "message": "已清空 3 个条目", "removed": 3}`
  - **`removed`** 是本次**真正删除的条目数**（口径与 `GET /api/trash` 的条目一致：只数主文件，
    meta sidecar 不计）；
  - `removed=0` ⇒ 文案为「回收站本来就是空的」，**不得**声称「已清空」（用户无从区分
    「本来就没有」与「清了但没生效」）。此前无论 0 条还是 300 条都回同一句。
  - 按范围文案分别为「全部卷回收站已清空（N 个条目）」/「该卷回收站已清空（N 个条目）」。
- 错误：卷无权限/不存在 → 状态直传；其它 `500` `{"success": false, "message": "清空失败"}`
- 周期 GC：`trash.gc_interval > 0` 时按 `trash.ttl`（默认 7 天）过期清理**各卷**（`all=true`）；
  清理为**主文件 → meta sidecar 两遍扫描**：仅当主文件已不存在时才删除过期 meta（主文件未过期或删除失败时保留 meta，避免恢复后丢失完整性 sidecar）；清理计数只数主条目（meta 不计）
- **并发软删除保护**：清空是「快照 → 逐条删 → **只删空目录**」；清空期间别的请求软删进同一 `trash`
  桶的条目（快照里没有它、且其原文件已被移走 ⇒ 是唯一副本）**不会被清空动作删掉**
  （不用 `RemoveAll`，非空的目录整条保留）。

## 待处理事项（issues）

服务端把「无法自主决策、需人工介入」的存储差异（容器 meta 歧义、索引缺失、校验失败等）
登记为**事项**，供 Web UI 概览卡片与事项面板读取；人工处置后标记解决。

> 装配依赖：事项中枢由装配根在卷装配完成后注入（`SetIssueCenter`）。未装配时上述端点
> 返回 **503**；`/issues/scan` 额外依赖存储审查目标（`scanner`），未注入时返回 **501**。
>
> 审计：`resolve` / `scan` 属变更型操作，分别写业务审计 `issue_resolve` / `issue_scan`。

### GET /api/issues?status=&kind=&volume=&unresolved=1&q=&offset=&limit=

列出事项（可按状态 / 类型 / 卷 / 仅未解决 / **文本**筛选，并**分页**）。

- `q=`：在**全量**上做大小写不敏感的子串匹配（`id` / `volume` / `path` / `kind` / `status` /
  `detail` / `last_error`）。**过滤在服务端**——前端只在已取回子集上过滤会变成「假筛选」。
- `offset=` / `limit=`：**过滤之后**再分页；`limit=0` ⇒ 全部（向后兼容），上界 1000；
  显式非法值（非整数 / 负数）⇒ `400`（不静默回落默认/全量）。
- 响应：`{total, stats, items, status?, volume?, kind?, q?, offset, limit, has_more}`。
  `total` 是**匹配总数**（不受分页影响），`has_more` 供分页 UI 判断；`items` 空集合是 `[]` 不是 `null`。
- 导出全量：`?limit=0`（保留筛选参数）——Web UI 的「导出 CSV」即如此取数（否则只导出当前页，
  而提示承诺「含全部」）。

### GET /api/issues/stats

仅返回状态计数（供概览卡片，避免拉全量列表）：

```json
{"stats": {"open": 3, "needs_human": 1, "resolved": 12}}
```

### GET /api/issues/detail?id=<id>

单条详情（含 `detail` / `last_error` / 解决历史），`404` = 事项不存在。

### POST /api/issues/resolve?id=<id>&note=<说明>

人工标记已解决；`note` **必填**（写明处置方式，供审计追溯）。`404` = 事项不存在。

### POST /api/issues/reopen?id=<id>

把事项**重新排队**（`needs_human`/`resolved` ⇒ 可重试，清空 `attempts` 与 `last_error`）。
可选 `force=1`：连「上报时记为不可重试」（`retryable=false`）的过期标记一并清除——
运维补齐能力（配置自动修复/升级版本）后才用；默认不改写该标记，避免把本质上不可自愈的问题变成无限重试。

与 `/issues/resolve` 的语义区别：resolve 表示「问题已处置」；reopen 表示「能力/版本已补齐，
让它再跑一次」（真机 2026-12-07：运维配好自动修复后一键重排，无需先谎报"已解决"再重审计）。

### POST /api/issues/scan

立即触发一次存储审查（只读），把发现的差异登记为事项。
响应：`{ok, volumes, skipped, nodes, reported, truncated, at}`；最长执行 3 分钟。

## 文件变更事件流（events，SSE）

### GET /api/events?owner=<owner>

SSE（Server-Sent Events）文件变更事件流：订阅 upload/delete/rename/mkdir/rmdir/version/share 事件。
Web UI 文件列表实时刷新；sclient/脚本可用 `Last-Event-ID` 头重连回放。

- 响应：`Content-Type: text/event-stream`；每事件 `id:<cursor>\ndata:<json>\n\n`，
  data JSON = `{cursor, action, owner, rel, size?}`（rel 相对 user 桶路径）。
- 动作覆盖：`upload`/`rename`/`delete`/`mkdir`/`rmdir`（文件写路径）、`version`
  （版本恢复/删除，restore 时 `size`=恢复后文件大小，delete 时 `size`=0）、
  `share`（分享链接创建，`size`=分享文件大小；载荷**不含 token/password**）。
- `owner` 参数可选：缺省取请求认证 actor（隧道模式需显式传）；已认证 actor 指定他人 owner ⇒ `403`
  （admin / actor 为空的隧道桥接除外）
- `Last-Event-ID` 头：从指定游标之后回放（游标单调递增，缓冲容量 1000 条/owner；
  满后淘汰最旧事件、保留最近 1000 条且游标严格连续单调；落后过多滚出缓冲则回放失败——
  客户端应全量刷新兜底）。
- 认证：主 mux 经 `authMiddleware`（直连需验签）；隧道内层裸注册（隧道加密即认证）。
- 订阅者慢消费（chan 满）会被断开，客户端重连可回放。
- 事件服务未装配（nil Service）⇒ `503`（不 panic）。

## 参数与实现一致性（门禁 R57）

本文中出现的每个 **query 参数名**（形如 `?参数=` 或 `&参数=`）都必须能在服务端源码里找到读取点
（`Query().Get` / `FormValue` / `PathValue` 等），由门禁 **R57** 静态校验。历史教训（2026-11-25）：
文档写了 `password?` 但服务端从未实现；文档写了分享 `?transform=&watermark=` 但分享面直接
`io.Copy` 忽略参数；v2 传 `ttl: 7`（天数）而后端只认 duration —— 三处都是「文档有、实现无」，
且**没有任何测试会红**。若确有正当例外（参数由通用中间件转发等），登记在
`internal/archcheck/docs_query_params.tsv` 并写理由。

## 文件分享（share）

### POST /api/shares

创建分享链接。请求体：`{filename, volume?, ttl?, max_downloads?, one_time?, readonly?, watermark?, password?}`。

- `filename`：要分享的**文件**相对路径（目录不支持分享，服务端 400）。
- `volume`：源卷名（可选；缺省自动定位，多卷同名时建议显式指定）。
- `ttl`：有效期。**支持三种写法**：Go duration（`24h`/`90m`）、`d`/`w` 后缀（`7d`/`2w`）、
  **纯数字 = 天数**（JSON 数字 `7` 或字符串 `"7"`，均 7 天）。缺省 24h，超过 30 天夹紧到 30 天。非法/非正数 ⇒ 400。到期时刻起即失效（`now >= expires_at`，访问/列表 `expired`/清理统一口径）。
- `max_downloads`：下载次数上限（0 = 不限；负数 ⇒ 400）；`one_time`：下载一次后失效。
- `password`：**访问口令（可选）**。服务端只存 `scrypt` 哈希（随机盐、N=2^15），
  明文不落盘、不入审计；访问时校验，**未通过不消耗下载计数**。
  口令首尾空白按 `TrimSpace` 归一（创建与访问两侧一致；全空白等价未设口令）。
- `readonly` / `watermark`：只读标志（响应头 `X-Share-ReadOnly`）与水印种子（`X-Share-Watermark`）。
- 请求体严格解析（≤ 1 MiB）：未知字段 / 尾部多余 JSON 或垃圾 / 读至 EOF 触发 SproxySig
  bodyValidator 哈希校验失败 ⇒ `400`（不创建分享链接）。
- 响应：`{success, token, filename, created_at, expires_at, ...}`。
- **持久化**：分享链接落 `<默认卷根>/anonymous/meta/share/<token>.json`（原子写，重启恢复未过期链接；
  一次性/计数/撤销/过期同步删文件；纯内存形态 = 未装配持久化目录时）。

### GET /s/{token}

通过分享 token 访问文件（无需认证）。

- **播放友好响应头**：媒体类型按扩展名设置正确 `Content-Type`（范围同 `GET /download`，未知/非媒体回落 `application/octet-stream`）；`Content-Disposition` 使用 `inline`（保留文件名参数），便于 VLC/浏览器内联播放而非强制下载。
- **单/多区间 Range**：支持标准 `Range: bytes=` 请求。单区间（`start-end` / `start-` / `-N`）⇒ **206** + `Content-Range: bytes a-b/size` + `Accept-Ranges: bytes`；多区间 ⇒ **206** + `Content-Type: multipart/byteranges; boundary=...`（每个 part 带各自 `Content-Range`，单个不可满足区间按 RFC 忽略）；全部不可满足或语法非法（含 `bytes=-0`）⇒ **416** + `Content-Range: bytes */size`；无 Range 仍为 200 全量。每次 GET 访问（含 Range 分段/多区间请求）按既有 Consume 语义消耗访问计数；**HEAD、口令校验失败、非法/不可满足 Range（416）、源文件打开失败（500，全量/单区间/多区间/派生 `?transform=`）不消耗计数**（416 不会烧掉 `max_downloads`，也不会删除 `one_time` 链接）。
- **Last-Modified / If-Range**：GET/HEAD 响应带源文件 `Last-Modified`；`If-Range` 日期校验器匹配（源文件未晚于该日期）才按 Range 返回 206，旧日期/未知 ETag/无时间 ⇒ 忽略 Range 回 200 全量。
- **HEAD**：返回与 GET 同口径头（`Content-Length` / `Accept-Ranges` / `Content-Disposition` / `Last-Modified` / 分享头，不读内容），单区间 Range 返回 206 头，多区间返回 `multipart/byteranges` Content-Type，不可满足 416 `bytes */size`；不消耗访问计数，但仍校验链接过期/额度用尽（无效 ⇒ 404/409）。
- 有口令的分享必须提供口令：优先 `X-Share-Password` 请求头（**推荐**，不进 URL/访问日志/Referer），
  也支持 `?password=`（兼容浏览器直达）。缺失或错误 ⇒ **401**，且**不消耗下载计数**。
- **派生内容**：支持 `?transform=thumb&width=N`（缩略图）与 `?watermark=<seed>`（水印）——
  与 `/download` 共用同一派生管线与缓存；仅**本地卷**文件可用（外部卷 ⇒ 501，不静默回原文件，
  且 501 不消耗访问计数/一次性额度）。
  分享级响应头（`X-Share-ReadOnly` / `X-Share-Watermark` / no-store / no-referrer）在派生响应上同样存在。
- **派生资源上限**（2026-12-04）：图片头部声明的像素数 > **50 MP**（或 `width` > **2048**，超出静默夹取）
  ⇒ **413** + 「图片像素过大…」。此前 `image.Decode` 直接按头部声明分配像素缓冲（几 KB 的「解压炸弹」
  图片 ≈ 10 GB 分配），`width` 也无上界。
- 分享文件已删除/移走/卷 ACL 收紧 ⇒ 410；一次性/超额 ⇒ 409。
- 旧持久化布局（`<默认卷根>/anonymous/meta/share/<token>.json`）双读回退：一次性消费删除旧文件
  失败 ⇒ fail-closed（拒绝消费/409，不烧额度）；撤销删除旧文件失败 ⇒ 返回错误且保留 StateStore 条目
  （避免删旧失败后回退旧文件复活已撤销/已消费链接）。

### GET /api/shares

列出当前 owner 的分享链接（`{shares: [...], total, offset, limit, truncated}`）。

- **确定性排序**：创建时间倒序 + token 升序（`share.Store.List` 遍历内存 map，不排序的话每次
  刷新顺序都不同，UI 行会跳）。
- **owner 隔离**：只返回当前 actor 的分享；未认证（actor 为空 → anonymous 租户）只返回
  `Owner` 为空 / `anonymous` 的历史匿名分享，不得借 Store 的「空 owner = 管理全量」语义枚举或撤销
  其他 owner 的分享 token（撤销同理 404）。
- 分页：`limit`（默认 200，上限 1000）+ `offset`；`truncated=true` 表示还有更早的未返回；
  显式 `limit`/`offset` 非法（非整数 / `limit<=0` / `offset<0`）⇒ `400`，不静默回落默认值。
  注意：UI 顶部的状态筛选是**客户端过滤**，只作用于已加载的条目。每项含 `token`/`filename`/`volume`/`created_at`/
`expires_at`/`max_downloads`/`downloads`/`one_time`/`readonly`/`watermark`/`expired` 与
`password_protected`（**只暴露有无口令，绝不返回哈希**）。

### DELETE /api/shares/{token}

撤销分享（幂等）。

## 文件版本管理（versioning，需配置 `versioning.enabled: true`）

### GET /api/versions?filename=...

列出指定文件的历史版本（`{versions: [{filename, version_id, size, created_at, checksum?}], total, offset, limit, truncated}`）。

- `size` 为用户可见（明文）长度（加密卷版本文件按明文计，不是密文物理长度）。
- 分页：`limit`（默认 **200**，上限 1000）+ `offset`；`versions` **最近在前**；
  显式 `limit`/`offset` 非法（非整数 / `limit<=0` / `offset<0`）⇒ `400`，不静默回落默认值。
- `total` = 快照总量；`truncated=true` 表示**还有更早的版本没返回**（`versioning.max_versions=0`
  不限量时列表可以很长）——UI 必须提示，否则用户会以为「历史只有这些」。

### POST /api/versions/restore?filename=&version_id=...

恢复指定版本为当前文件。

- 配额：恢复写回目标卷前按该卷**实际记账口径**（加密卷为物理密文字节，与上传/删除同源）预留并结算；覆盖写只预留**净增量**（新物理大小 − 现有文件物理大小，`max(…,0)`），配额恰好用满时同大小/缩小恢复不会被误拒（缩小结算释放差额）；净增量超出余量返回 `507` 且不写盘。

### DELETE /api/versions?filename=&version_id=...

删除指定版本。

- 配额：删除成功后按版本文件**删除前的物理占用**释放 version 桶 Scope 与所在卷容量池（卷自报实测足迹优先，缺失时回落 `Stat().Size()`——加密卷为密文字节，与 `SaveVersion` 提交口径一致；不得用明文逻辑长度，否则残留 C−P 幽灵占用）。

## URL 解析（resolve）

### GET /api/resolve?url=

通用 URL → 资源信息（大小/类型/文件清单）。扩展按 URL **自动识别**（pikpak 分享等由
`downloader.Registry` 的 `URLResolver` 提供）；未识别 URL 回落通用结果（文件名由路径推导、大小未知）。

- 认证：主 mux `auth`（SproxySig）/ 隧道内层 `tunnel`
- query 参数：`url`（必填；trim 后为空 → `400`）
- 响应（`downloader.ResolveInfo`）：
  ```json
  {"url": "https://example.com/s/EXAMPLE-001", "kind": "pikpak_share", "files": [
    {"id": "file-1", "name": "EXAMPLE-001.mp4", "size": 1048576, "type": "video/mp4",
     "hash": "…", "direct_link": "…"}]}
  ```
  - `kind`：解析扩展名，或 `generic`（回落）；单文件时用 `filename` + `size`，多文件（分享）用 `files`
  - `files[].direct_link` / `hash` 可能缺失（提供方不提供或受限）
- 错误：`400` url 为空；`502` 扩展解析失败（分享不存在/上游网络错误，body 含原因）；
  `503` URL 解析接口未装配

## 云端下载（cloud）

### POST /api/cloud/download

创建云端下载任务。请求体：`{url, filename?}`（严格 JSON：未知字段 / 尾部多余内容 ⇒ 400，并读完 body 触发 SproxySig 哈希校验；批量 `/download/batch` 同）。

- `url`：外部 HTTP/HTTPS URL（SSRF 防护默认开启：解析到私网/内网/回环地址拒绝，
  `cloud_download_allow_private: true` 关闭）；`filename` 可选保存文件名（默认从 URL 提取）。
- 响应：任务对象（见下）。提交后服务端**异步下载**（客户端断连不中断），下载落
  `<storage_root>/<tenant>/cloud/<taskID>/<filename>`。

### PikPak 混合下载：匿名区自动探测 + 进度 WAL

- **匿名区上限自动探测**（`pikpak.hybrid.share_ratio: 0`，默认）：下载前用 Range 请求二分
  探测分享直链的 **416 边界**（`ProbeAnonymousLimit`），`[0, 边界)` 走匿名直链（不耗账号
  配额），其余走账号转存后 FETCH；探测失败回落 50%。显式 `share_ratio > 0` 表示上限（与探测取小）。
- **进度 WAL（`disable_progress_journal: false`，默认启用）**：每个分片完成即写 audit WAL
  （节点本地 `<storage_root>/meta/state/pikpak-journal`，按下载作用域隔离、SyncAlways）；
  进程重启后重放已完成分片（manifest 丢失/被改名也能续传），下载成功后写**提交记录**
  （`MarkDone`）供统一恢复协调器跳过。WAL 源身份（share/file/hash/total）与目标不一致时
  **不合并**旧分片（避免把旧内容当已完成）。

### 字段权威与兼容（2026-12-10 统一，避免同名混淆）

同一「内容摘要」在不同层有不同字段名，**语义分层**如下（不要互相替代）：

| 字段 | 所在层 | 权威性 |
| --- | --- | --- |
| `total_sha256`（`FileMeta.TotalSHA256`） | 卷 meta | **权威**：本机对文件内容计算的 SHA-256 |
| `checksum`（`FileInfo.Checksum`） | `list` / `search` / `stat` 响应 | **列举视图**的内容摘要（本地卷与 `total_sha256` 一致；外部卷可能来自卷的列举摘要/秒传刷新，**未经本机重算**） |
| `extra.checksum` + `extra.checksum_algorithm` | 转存 extra | **来源侧**摘要（来源系统给的），不是本机计算 |
| `extra.authority_hash` + `extra.authority_hash_algorithm` | 转存 extra | 提供方带外权威 hash（如 PikPak GCID） |
| `extra.etag` | 转存 extra | 来源对象 ETag（**不等于**内容摘要） |

用户标签（`tags`）的三层语义：

| 层 | 形态 | 说明 |
| --- | --- | --- |
| 存储 | `extra.tags` | 唯一写入口 `meta.SetTags`（历史 `FileMeta.Tags` 只读兼容） |
| API 投影 | 顶层 `tags` | `GET /api/files/meta` 返回；响应 `extra` 里**剔除**该键 |
| 本地侧车 | `extra.tags` | `download --with-meta` / `upload --meta-sidecar` |

> **能力降级通道（不是冗余）**：`.tags` 文件只在「**没有** meta 通道」的卷上使用
> （未装配 `FileMetaPolicy`/`MetaTagsUpdater` 的本地卷、只读卷、旧部署），此时它是**标签的唯一存储**。
> 有 meta 通道时一律写 `extra.tags`，**同一卷只会走其中一条**（互斥，不是两份并存）。
>
> 判据：`AssertMetaTagsUpdater(policy)` 或卷原生 `meta.Provider + MetaExtraUpdater` 命中 ⇒ 走 meta；
> 否则 ⇒ `.tags`（读+写）。删除 `.tags` 会影响 rename/trash/delete 的标签生命周期语义
> （标签跟随 `rel` 还是跟随内容、trash 中可见性），需产品裁定后再动，**不属于「格式去冗余」范畴**。

### 转存产物 meta（transfer）

`POST /api/cloud/download` 带 `transfer: {volume, path}` 时，服务端把下载产物转存进卷，
并在目标对象 meta.Extra 写入来源与审计键（客户端 `meta_extra` 同名键覆盖服务端值）：

| 键 | 说明 |
| --- | --- |
| `source` | 固定 `transfer`（`ValidateExtra` 白名单枚举含该值） |
| `source_url` | 源 URL（含 `spx_target` 等定位参数，原始编码） |
| `etag` / `checksum` / `checksum_algorithm` | 服务端唯一标识与本地 SHA-256（带算法标识） |
| `authority_hash` / `authority_hash_algorithm` | 提供方带外权威 hash（如 PikPak GCID） |
| `transferred_at` / `downloaded_at` | 转存时刻 / 下载完成时刻（UTC RFC3339） |
| `x_source_created_at` / `x_source_modified_at` | 源文件创建/修改时间（未知不写） |
| `x_download_started_at` / `x_download_finished_at` | 本次下载起止（UTC） |
| `x_download_duration_ms` | 下载耗时（毫秒） |
| `x_download_anonymous_bytes` / `x_download_account_bytes` | 匿名 / 账号通道下载字节 |
| `x_download_bytes_per_sec` | 平均带宽（字节/秒） |

审计键均为 `x_` 自定义扩展（白名单外），客户端读取原始值；`sclient meta` 默认把时间
转本地时区显示，`--json`/`--raw` 输出原始 UTC。

### POST /api/cloud/download/batch

批量创建下载任务。请求体：`{urls: [...]}`（或 `{entries: [{url, filename?}]}`）。部分失败不中断，逐项返回结果。

### GET /api/cloud/tasks

列出当前 owner 的下载任务（`{tasks: [...], total: N}`）；认证用户只看本租户；
回环无认证兜底（actor 空且非 admin）按 `anonymous` 租户隔离，仅 admin 角色（或无 Principal
旧直调）owner 为空 = 全量。
- 分页：`offset` / `limit`；`total` 是**按 status 过滤后的总数**（不受分页影响）。
  只按固定 limit 拉取会静默截断，筛选计数也随之低估 —— UI 必须读 total。
- 状态筛选：`status=` 支持 `pending|downloading|completed|failed|cancelled` 与 `damaged`
  （= 已完成且完整性校验失败的子集，非任务状态）；非法值 ⇒ `400`（不静默返回空列表）。列表**不返回进度采样**。
- 文本搜索：`q=` 在**全量**任务上匹配文件名 / ID / URL / 状态（大小写不敏感），过滤后再分页，
  `total` 是**匹配总数**。前端必须把搜索词下推本参数（只在已加载页内过滤 = 假搜索，2026-12-05 修）。
- 卷 / 大小筛选：`vol=`（`__none__` = 未转存）、`min_size=`/`max_size=`（区间，上界不含；显式非整数/负数 ⇒ `400`）、
  `unknown_size=1`（只匹配大小未知；**未知大小不参与区间判定** —— 把 `TotalSize<=0` 当"小于 100 MiB"
  是编造结论）。响应带 `volume_counts`（按卷计数，忽略 `vol` 本身）供卷筛选条显示真实数字。
  服务端未实现该能力时返回 **501**（fail-closed），绝不静默退化成"只过滤已取回子集"。
- 排序：`sort=updated|created|size|name` + `order=asc|desc`（默认 `updated`/`desc`）。
  **必须在服务端排序**：客户端只能对已取回的一页排序（那只是"这一页的排序"）。
- 时间过滤：`since=`（unix 秒）只保留 `UpdatedAt >= since` 的任务（缺省/非法/≤0 ⇒ 不设时间过滤，不是 1970 过滤）—— 「近 1 小时失败数」这类 KPI
  用它 + `limit=1` 读 `total`，不要在前端对一页计数（会少算）。
管理员可见全部）。

### GET /api/cloud/tasks/{id}

查询单个任务。任务对象字段：

```json
{
  "id": "...", "owner": "...", "url": "...", "filename": "...",
  "status": "pending|downloading|completed|failed|cancelled",
  "total_size": -1, "downloaded": 0, "checksum": "",
  "etag": "...", "file_mtime": 0, "error": "",
  "created_at": "...", "updated_at": "...", "expires_at": "...",
  "download_stats": {
    "started_at": "...", "finished_at": "...", "duration_ms": 0,
    "anonymous_bytes": 0, "account_bytes": 0, "bytes_per_second": 0,
    "source_created_at": "...", "source_modified_at": "..."
  }
}
```

`download_stats` 是下载器的**实测统计**（下载器未统计时字段缺省，服务端不编造）：
分通道字节（匿名直链 / 账号通道）、耗时、起止时刻、平均带宽，以及源文件
创建/修改时间（来自提供方带外元数据，如 PikPak `created_time`/`modified_time`）。

> 时间语义（2026-10-28 裁定）：转存产物的 `mtime` 取**源文件修改时间**；源时间未知时
> 回落到下载**开始**时刻，绝不使用「下载完成时刻」冒充源时间；目标卷 `ctime` 是首次
> 写入时刻，源创建时间见 `download_stats.source_created_at` / meta `x_source_created_at`。

> **创建期校验**（2026-11-26 实测）：`transfer.volume` 必须已装配且可访问，`transfer.path` 必须是合法
> 用户路径（`../` 穿越/绝对路径/非法段 ⇒ **创建即 400**，不会等到下载完成后的转存阶段才失败）。

### GET /api/cloud/tasks/{id}/progress?since=<unix 秒>

返回任务的**进度采样**（增量）：`{task_id, status, samples:[{at, downloaded, total, rate_bps, stage}], now}`。

- 服务端每 10s 采样一次（阶段变化立即采样）；每任务上限 240 点，**满窗后隔点降采样**
  （阶段切换点必留）——长任务（数小时）历史不丢、窗口逐步翻倍（40min→80min→…），仅分辨率变粗；
  采样随任务持久化，重启后历史仍在。
- `since` 省略 = 全量；否则只返回 `at > since` 的新增点（v2 页面按此增量轮询画速率曲线）。
- `rate_bps` 是相邻两次采样的**实测**增量速率（首点为 0，不编造）。
- 任务不存在或不可见 ⇒ 404。

### POST /api/cloud/tasks/{id}/cancel

取消下载任务（幂等）。**取消 = 中断，不是删除**（2026-11-26 裁定）：

- 停止下载并把任务置 `cancelled`，**保留已下载断点**（`.partial` / hybrid manifest），
  `retry_download` 可继续续传；
- **不删除任务文件、不整体归还配额**——账本收敛到磁盘实际占用（断点占的字节继续记账，
  未写出的占位立即归还）；
- 要释放空间并清理残留，请用 `DELETE /api/cloud/tasks/{id}`（删除是唯一的"清理"操作）；
- **保留期**：取消的任务按 `cloud_task_ttl`（默认 24h）过期清理（取消是主动动作，通常当天续传/删除；
  几十 GiB 断点若按失败任务的 7d 保留会长期占配额、把后续任务挤成 507）；失败任务仍按
  `cloud_failed_task_ttl`（默认 7d）保留以便排查/换源。

> 设计原则（用户 2026-11-26）：一个操作只控制一个行为——取消不再顺带"删文件 + 归还配额"，
> 避免副作用影响其它状态流转（续传 / 仅重做转存 / 删除）。

**任务产物在哪、删除后还剩什么**（2026-12-01 明确）：

| 产物 | 位置 | `DELETE /api/cloud/tasks/{id}` 时 | 过期清理时 |
|---|---|---|---|
| 下载产物（cloud 桶副本） | `<storage_root>/<owner>/cloud/<taskID>/<filename>`（及同目录 `.partial`/`.hybrid`） | **删除** | 按产物保留期**删除**（记录保留，见 `cloud_task_record_ttl`） |
| 转存副本（`transfer` 目标） | 目标卷 `<volume>:<path>`（**卷内容，不归任务所有**） | **保留** | **保留** |
| 任务记录 | `<storage_root>/<owner>/meta/cloud/<taskID>.json` | 删除 | 默认**永不删除**（`cloud_task_record_ttl=0`） |

> 因此：只要任务配置了 `transfer`（转存到卷），删除任务**不会**丢失内容——文件在目标卷里
> （任务记录的 `transfer` 字段 / 删除审计的 `transfer`+`saved_in_volume` 可查）。仅 `save=true`
> 而没有转存的任务，其内容只在 cloud 桶临时目录，删除后**不存在任何副本**。
> 删除审计（`action=cloud_delete`）会带一条 JSON 取证摘要：`file/size/status/transfer/saved_in_volume/artifacts_removed`。

#### 请求体新增字段（2026-11-21，成功率闭环）

`POST /api/cloud/download` 与 `POST /api/cloud/download/batch` 支持：

| 字段 | 说明 |
|---|---|
| `expected_checksum` | 期望产物 checksum；非空时**下载完成、转存前**必须一致，否则任务失败并归类 `content_mismatch`（事项中心按"换源"重试） |
| `fallback_urls[]` | 备选源（同内容多条 URL）；主源失败且归类为 `source_unreachable`/`throttled`/`content_mismatch` 时**自动切下一条**重试。每项与主源走同一 SSRF/清洗校验（不合法 ⇒ 400，不提交任何任务）；若同时给 `target_file`，主源与每个备选 URL 都叠加相同 `spx_target`（切源仍选同一目标文件）；服务端保存完整源列表（`fallback_sources` 主源固定 index 0、备选按序去重追加，`source_index` 为当前源游标） |
| `transfer.overwrite` | 允许**覆盖已存在的转存目标**（默认 false = 目标唯一语义）。修复受损文件时必需，否则会因「已存在且幂等」失败（归类 `target_conflict`，需人工） |

CLI 对应 `--expect-checksum`、`--fallback-url`（可重复）、`--transfer-overwrite`。

#### 批量编排与观测（2026-11-21 P5）

- `sclient cloud-download batch --file plan.tsv [--concurrency 2] [--wait] [--timeout 6h]`
  清单为 TSV：`url<TAB>转存目标路径<TAB>期望checksum(可空)`；`#` 开头为注释。
  默认等待全部终态并输出**成功/失败/未完成**汇总（失败附错误类别），单条失败不中断。
- `sclient cloud-download list --watch [--interval 5s]`：持续刷新任务列表。
- 指标：`sproxy_cloud_task_failed_total{reason="<error_class>"}`（source_unreachable / throttled /
  content_mismatch / target_conflict / disk_full / auth / target_unavailable / unknown）。

> **失败归类口径（2026-12-12 修正）**：`source_unreachable` 明确覆盖「源链接失效」——
> `404` / `410` / `451`（以及 `not found` / `gone`）此前落到 `unknown` ⇒ 界面显示
> 「未知（查看错误详情）」**且不进入可退避重试 / 换源分支**（实测真实任务错误原文就是
> `http status 404`）。归类决定重试策略，不是展示细节：改这里等于改重试行为。

### Web UI：云端任务面板

`/ui/v2/` → 控制台 → **云端任务** tab（`web/static/shared/cloud-tasks.js`）：
- 列表显示 状态 / 文件 / 进度 / 阶段 / **失败原因（类别 + 次数）** / 已下载字节；
- 顶部汇总（总数、进行中、完成、失败、取消）并按失败类别聚合；
- 操作：失败/取消行 **一键重试**（`POST /api/cloud/tasks/retry`，body 含 task_id）、进行中行 **取消**、
  **详情展开**（阶段/尝试次数/失败原文/部分产物路径）、**全选失败 + 批量重试**；
- 过滤：只看失败/取消；**自动刷新（5s）**。

### POST /api/cloud/tasks/retry

按条件**重试云端下载任务**（2026-11-21）：不依赖任务存活期，失败任务只要仍在保留期内即可重试。

请求体（至少给一个选择器，否则 `400`——拒绝无条件重试全部任务）：

| 字段 | 说明 |
|---|---|
| `task_id` | 指定任务 |
| `url` | 按源 URL 子串匹配 |
| `transfer_path` | 按转存目标路径**精确**匹配（修复场景常用） |
| `transfer_volume` | 按转存目标卷匹配（必须与 `transfer_path` 同时给出，否则 400） |
| `group_id` | 按任务组 |
| `force` | 透传 `ResumeTask(force)` |
| `limit` | 最多重试数量（0 = 不限；负数 ⇒ 400） |
| `include_completed_damaged` | 是否把 `completed` 且完整性 `damaged` 也纳入（重下自愈） |

请求体按严格 JSON 对象解析（未知字段 / 尾部多余内容 ⇒ 400）。响应：`{"success":bool,"retried":["task-id"...],"errors":{"task-id":"原因"}}`；
`retried` 为空且 `errors` 非空 ⇒ `409`（例如任务仍在运行）。匹配顺序稳定为**创建时间升序**
（同时间按 ID 升序），`limit` 截取最早的前 N 个。审计动作 `cloud_task_retry`。

### POST /api/cloud/tasks/actions/batch

批量执行同一动作：body `{action, url?, ids:[...]}`（`ids` ≤ 50，串行执行；单条/批量动作请求体均按严格
JSON 解析——未知字段 / 尾部多余内容 ⇒ 400，且读完 body 触发 SproxySig 哈希校验）。
返回 `{success, action, succeeded, failed, results:[{task_id, ok, task?, error?}]}`。

> 为什么串行：批量修复场景一次几十个任务，串行可避免瞬间打满下载槽；逐项结果便于定位。
> 动作可用性/前置条件与单条端点完全一致（复用同一内核）。

### POST /api/cloud/tasks/{id}/actions

对**失败/取消**任务执行细粒度人工处理（body：`{"action": "..."}`），返回 `{success, action, task}`。

| action | 语义 | 前置条件 |
| --- | --- | --- |
| `retry_download` | **退回下载阶段续传**：保留 `.partial` / hybrid manifest，从断点继续（不重下已完成块） | 状态 failed/cancelled（或 completed+damaged） |
| `retry_transfer` | **仅重做转存**：产物已完整，跳过下载只重跑转存 | `download_done=true` 且配置了 `transfer` |
| `rotate_source` | **换源重下**：切到下一个 `fallback_urls` 并重新下载 | 完整源列表至少 2 个来源（即至少 1 个备选源） |
| `retry_transfer_overwrite` | **覆盖转存**：目标已存在时覆盖写入（显式 opt-in） | `download_done=true` + 有转存目标（建议仅 `target_conflict` 时用） |
| `retry_from_url` | **换链接重试**：body 带 `url`（走与创建相同的 SSRF/清洗校验），采用新源并保留断点 | 状态 failed/cancelled |
| `discard_partial` | **清残留重下**：删除产物与断点，从零开始 | 状态 failed/cancelled |

> 动作可用性由服务端判定（`PlanTaskActions`）：产物是否完整、是否有备选源只有服务端知道，
> 前端不应重复推断。未知动作或前置条件不满足 ⇒ 400；任务不存在/不可见 ⇒ 404。
>
> `retry_download` 的实际效果取决于断点是否还在：**只有**完整性不符（字节已坏）与磁盘满（留不下）会
> 删除断点并清零诊断；源不可达/限流/认证/**未知错误**一律保留（未知多为瞬态，删掉会白丢可续进度）。
> `cloud_discard_partial_on_transient_failure: true` 可改回"失败即删"（空间优先）。取消会保留断点；
> 无断点时 `actions[].hint` 明确写「从零重新下载（无可续断点）」，不误导用户。
>
> 额外约束（2026-11-26 加固）：`retry_transfer` 执行前会**校验磁盘产物仍存在**——产物已被清理时
> 明确报错（不会静默回落整份下载）；`completed` + `integrity_status=damaged` 的任务也会下发
> `retry_download`（label「修复重下」，先做零尾扫描 + 定点补片）。
>
> 指标：`sproxy_cloud_task_actions_total{action,result}`（观察人工处理动作分布）。
> CLI：`sclient cloud-download actions <task-id>` 列出可用动作与不可用原因。

### POST /api/cloud/tasks/{id}/resume

恢复/重新启动任务（支持续传）。

- 请求体可选（`≤ 1 KiB`）：`{"force": true}`。空体等价 `{}`；非空必须严格解析 JSON：
  畸形 JSON / 未知字段 / 尾部多余内容 ⇒ `400`（不执行恢复，不静默按 `force=false` 触发）。
- 响应：`{"status": "resumed"}`；错误：`404` 任务不存在，其余恢复失败 `400`。

### POST /api/cloud/tasks/{id}/archive

将任务已下载文件打包为 tar.gz（`cloud_archive_max_bytes` 限制原始大小总和）。

请求体可选字段 `target_volume`：非空 = **统一转存**——打包后经可信卷写视图转存到该卷
（**任意存储卷**：本地卷与外部卷皆可——统一卷模型 U3，见 docs/archive/2026-10-28-unified-volume-model.md；
本地卷 target 产物同样走 `<owner>/user/<rel>` 键空间、可经 `/download` 命中），不落租户 archive 桶。
可选 `target_path` 指定目标键（目标卷 **user 桶内**相对路径，可含子目录；空 = 默认 `archive/<archive_name>`，
以 `/` 结尾 = 目录并拼上归档名）。目标键实际为 `<owner>/user/<target_path>`（经 `volume.ResolveUserLocation`
唯一入口，与读路径同键空间；外部卷不走本地文件索引，故不出现在 `/api/files` 列表），响应 `file` 为
**展示用** URL（非归档名；本地卷形态 `local://<卷>/<rel>`，见 U4/R16——注意：本地卷产物
请用 `GET /download?filename=<rel>` 取用，`local://` URL 供标识/trace 展示，不承诺经
`/api/resolve` 解析为可下载资源；外部卷 `scheme://<卷>/<rel>` 语义不变）。空/缺省 = 沿既有
行为落租户 archive 桶。同名目标已存在 → 409（拒绝静默覆盖；最终提交为硬链接 no-clobber，
并发同名请求也只有一个成功，其余 409 且不覆盖已有归档；每个请求使用独立的 `<name>.part.<unique>`
工作文件，避免并发写者共用 `.part` inode 互相覆盖；SIGKILL 遗留的旧工作文件（>24h）在下次同目标
归档时顺带清理，新鲜文件保留给并发写者）。目标卷配额按该卷实际记账口径
（本地加密卷为物理密文字节，与上传/删除同源）。可选 `encrypt`（true = 打包流式加密，密钥来自服务端 `archive.key_file`，
产物命名追加 `.aes`，但以 `target_path`/默认名为准）、`cipher`（默认 aes-256-gcm，**须与 `encrypt`
同用**——单独指定不加密且无效果 → 400，防误信已加密）、`compression`（gzip 默认 / zstd / brotli；
非法值 400）——均仅与 `target_volume` 同用（未指定 target 时设置 `target_path`/`encrypt`/`cipher`/
`compression` → 400，防静默忽略）。CLI 用**卷 URI 路径**（`--target <卷名>:/<路径>`，cd/mv 同规约）
指定，客户端归一为 `target_volume`/`target_path` 后发送（协议层不解析 URI）。

### POST /api/cloud/archive

批量归档（请求体含任务 ID 列表）。支持与单任务相同的 `target_volume` 统一转存语义。
单任务 / 批量 / 组归档三入口请求体均按严格 JSON 解析（未知字段 / 尾部多余内容 ⇒ 400，并读至
EOF 触发 SproxySig 哈希校验）。


### POST /api/cloud/groups/{id}/archive

组归档（打包组内已完成文件）。可选 `require_all`（bool，默认 false）：

- `false`（默认）：既有行为 —— 跳过未完成子任务，响应带 `skipped_tasks`；
- `true`：**全有或全无** —— 组内任一子任务非 `completed` ⇒ **409**
  `{"success":false,"message":"group not fully completed","skipped_tasks":[...]}`，
  且**不产生任何归档文件/不预留配额**（fail-closed，无半成品）。

### DELETE /api/cloud/tasks/{id}

删除任务（含云端文件）。

### POST /api/cloud/groups

创建任务组。请求体：`{name, urls: [...]}`（组内每项独立任务；严格 JSON：未知字段 / 尾部多余内容 ⇒ 400，并读完 body 触发 SproxySig 哈希校验）。

### GET /api/cloud/groups

列出任务组。可选 `status=`（`pending|downloading|running|completed|failed|cancelled`；非法值 ⇒
`400`，不静默返回空列表；`running` 为兼容旧客户端值）。

### GET /api/cloud/groups/{id}

查询组详情（含子任务状态聚合）。

### POST /api/cloud/groups/{id}/cancel

取消整个组（组内未终态子任务一并取消）。

- 认证：主 mux `auth`（SproxySig）/ 隧道内层 `tunnel`；组按 owner 过滤，跨 owner 视为不存在
- 响应：`{"status": "cancelled"}`
- 错误：`404` 组不存在（跨 owner 同此，不区分）；其余失败 `400`（错误体 `{"error": "..."}`）

### POST /api/cloud/groups/{id}/resume

恢复/重新启动整个组：对组内每个子任务调用单任务恢复（续传语义），组内已被单独删除的子任务
跳过（不因此报错），最后刷新组状态。

- 认证：同 `/cancel`
- 请求体（可选，≤1 KiB）：`{"force": true}`——`force` 透传给子任务恢复：`true` = 丢弃已有产物
  （结果文件 + `.partial` + `.partial.etag`）重新下载；`false`/缺省 = 保留 `.partial` 由下载器续传。
  空体等价 `{}`；非空必须严格解析 JSON（畸形/未知字段/尾部多余内容/超限 ⇒ `400`，不调用恢复）
- 响应：`{"status": "resumed"}`
- 错误：`404` 组不存在；`400` 子任务恢复失败（多个错误合并返回）


### POST /api/cloud/groups/{id}/archive

把组内**已完成**子任务的产物打包为单个 tar.gz（未完成/已删除的子任务跳过并计入
`skipped_tasks`）。

- 认证：同 `/cancel`
- 请求体（≤1 MiB，可选）：`{archive_name?, target_volume?, target_path?, encrypt?, cipher?, compression?}`
  - `archive_name`：归档名（默认 `<groupID>-<unix秒>.tar.gz`；取 basename，缺 `.tar.gz` 自动补齐；
    空/`.`/`..`/超 255 字节 → 400）
  - `target_volume`：非空 = 打包后**统一转存**到该卷（任意存储卷，含本地卷；写视图 + owner 前缀键 +
    本地 staging 配额 + `per-(owner,rel)` 写锁）；空 = 落租户 archive 桶
  - `target_path`：目标卷 **user 桶内**相对路径（空 = `archive/<archive_name>`；以 `/` 结尾 = 目录）
  - `encrypt` / `cipher`（默认 `aes-256-gcm`）/ `compression`（`gzip` 默认 / `zstd` / `brotli`）
    仅与 `target_volume` 同用，单独指定 → 400（防静默忽略）
- 响应：`{"success": true, "file": "<归档名或转存 URL>", "size": N, "checksum": "...",
  "task_count": N, "skipped_count": N, "skipped_tasks": ["<taskID>"]}`
- 错误：`404` 组不存在；`400` 无可归档文件 / 请求体或归档名非法 / 选项误用 /
  超过 `cloud_archive_max_bytes`；`403` 目标卷 ACL 拒绝；`409` 同名归档已存在；`507` 配额/容量不足；
  `500` 打包/写盘失败
- 转存成功后组记录 `archive_file`；组删除时联动清理该产物（要求目标卷仍在服务端装配中；卷已移除时
  删除组会 fail-closed 报错，不静默遗留产物）。

### DELETE /api/cloud/groups/{id}

删除组（含云端文件）。

## 存档（archive 压缩/解压缩）

### POST /api/archive

创建存档任务（压缩/解压缩）。请求体含 `{sources: [...], target: "...", action: "compress|decompress"}` 等。

- 请求体严格解析（≤ 1 MiB）：未知字段 / 尾部多余 JSON 或垃圾 / 读至 EOF 触发 SproxySig
  bodyValidator 哈希校验失败 ⇒ `400`（不开始流式归档）。
- `encrypt=true` 的流式归档：响应 `Content-Disposition` 文件名一律追加 `.aes`（单文件与多文件同口径，
  避免密文被命名成 `.tar.gz` 误导客户端按 gzip 解压）。

### GET /api/archive-dir

获取可存档目录列表。

## Hub 中继管理（需配置 `hub.enabled: true` + `RouteTable`）

### GET /api/hub/nodes

列出已注册节点（含 `id`、`virtual_ip`、`services`、`tags`、`quality`、`rtt_ms` 等；SproxySig 签名数据源）。

- `rtt_ms`：该节点最近一次 Ping→Pong 往返延迟（毫秒；**`-1` = 尚无采样**，显式未知不冒充 0），
  与 `/metrics` 的 `sproxy_hub_node_rtt_ms` **同一数据源**（省去 WebUI 再抓 `/metrics`）。
- **Web UI**：Hub 面板节点拓扑图（SVG）以 hub 为中心 + 叶子节点、边色按 RTT 分档
  （`<100ms` 绿 / `<500ms` 黄 / `≥500ms` 红，未知虚线 + `N/A`）渲染，数据源即本端点（轮询 5s）；
  节点数过大时降级为提示不卡渲染。

### GET /api/hub/services

列出所有节点宣告的 mesh 服务（`[{name, node, addr}]`）。

### GET /api/hub/stats

Hub 统计。

### GET /api/stats

服务端统计信息（文件数/大小/存储用量等；隧道内层裸注册，隧道加密即认证）。
- **租户隔离**：认证用户统计本租户；回环无认证兜底（actor 空且合成 user Principal）按
  anonymous 租户隔离（不再误当管理员遍历全局根）；无 Principal（旧单用户直调）或 admin 角色
  返回全局聚合。

- **统计不完整必须显式**（`partial` + `partial_reasons`，2026-12-04 读面契约）：
  - 轻量遍历有路径读不到被跳过 ⇒ `disk_usage.total_files/total_size` **偏小**（未装配配额层时
    的按分类回退遍历同样计入：`storage_user_files` 等分类数字一并偏小，同一 `partial` 标记）；
  - 磁盘容量探测失败 ⇒ `disk_total/disk_free/disk_used` 为零值（**不是真实容量**）。
  两种情形都会置 `"partial": true` 并给出可读原因；UI 在 KPI 上标注「统计不完整，实际可能更多」，
  避免用户拿「少算的数」做配额决策。

### GET /api/hub/federation/nodes

联邦节点表：本 hub 路由表 + 联邦候选（跨 hub 2 级发现）。

### GET /api/hub/federation/services

本 hub 节点宣告的服务（供**联邦对端拉取**，按 mesh 隔离）。

- 认证：主 mux `auth`（SproxySig）；仅当 hub 路由表已装配**且** `hub.federation.enabled: true`
  时注册（否则路由不存在 → `404`）；不注册 localMux（联邦是 hub 间直连 HTTP 同步，不经隧道）
- mesh：取自请求 ctx（认证层注入）；无 mesh 时返回空 mesh 的服务集
- 响应：`[{"node": "node-a", "mesh": "m1", "name": "volread", "addr": "127.0.0.1:19000"}]`
  （`mesh` 为空时省略；无服务时为空数组 `[]`）
- 错误：`404` `hub 未启用`（路由表未装配）；JSON 序列化失败 → `500`

### DELETE /api/hub/nodes/{id}

移除节点（幂等）。

### POST /api/relay/stream

流中继：升级为到目标叶子的双向字节流（`{target, type: "tcp", addr}`），
叶子按 dial 帧出站拨号（出口拨号策略把关）。跨 hub 联邦未命中时链式转发。

- 请求体严格解析（≤ 1 MiB）：未知字段 / 尾部多余 JSON 或垃圾 ⇒ `400`；超限 ⇒ `413`；
  读至 EOF 触发 SproxySig bodyValidator 哈希校验失败仍为 `400`。解析失败不会进入路由/拨号。

## 凭据管理（credentials）

凭据 Ring 由服务端持有（首启自动登记 anonymous 凭据；登记/轮换走 `sclient trust` / 本组端点）。

### POST /api/credentials/register

凭据注册（公开端点，限频；供 `sclient trust register` TOTP 注册）。

- 请求体严格解析（≤ 凭据 body 上限）：未知字段 / 尾部多余 JSON 或垃圾 / 读至 EOF 触发
  SproxySig bodyValidator 哈希校验失败 ⇒ `400`，且不注册凭据；空 body 仍允许。
  （nonce/login 保持既有宽松语义：login 未知字段如 `ttl` 仍被忽略、由服务端控制 TTL。）

### POST /api/credentials/nonce

一次性 nonce（限频）。

### POST /api/credentials/login

登录（限频；TOTP）。

### GET /api/credentials

列出 AccessKey（AK）。

### POST /api/credentials

新增 AK 条目（admin-only，403 否则）。

- 请求体：`{ak, owner?, secret?, role?}`；`secret` 为 64-hex（32B），缺省由服务端生成并**单次回传**。
- `role` 取值：`user`（缺省）/ `node`；**`admin` 拒绝 400**（只能由首次注册原子授予）；
  `reader` 目前也拒绝 400（详见下方「账号角色」）。

### DELETE /api/credentials/{ak}

删除 AK 条目（幂等）。

- admin-only；需 `{confirm: "<目标 AK>", force?: bool}` 二次确认；**`admin` 角色 AK 不可删除**（防唯一
  admin 自删导致接管竞态）；有活跃 SK 且未 `force=true` → 400。

### POST /api/credentials/{ak}/renew

轮换 AK 条目。

- 请求体可选（≤ 1 KiB）：空体等价 `{}`；历史字段（如 `ttl`/`mesh`）仍忽略（TTL 与 wrap context
  由服务端控制）；畸形 JSON / 尾部多余内容 / 超过上限 ⇒ `400`（不执行续租）。

### GET /api/credentials/{ak}/sk

列出某 AK 下的 SK 条目（含 skey-id）。

### DELETE /api/credentials/{ak}/sk/{skID}

删除 SK 条目。

### POST /api/credentials/{ak}/sk/{skID}/expire

使 SK 条目过期。

> 凭据变更请求体（`POST /api/credentials`、`DELETE /api/credentials/{ak}`、
> `POST /api/credentials/{ak}/sk/{skID}/expire`）严格解析：未知字段 / 尾部多余 JSON 或垃圾 /
> 读至 EOF 触发 SproxySig bodyValidator 哈希校验失败 ⇒ `400`（不执行变更）。

### 账号角色（role）

账号级角色持久化在凭据条目（`credentials.json` 的 `role` 字段；缺字段的旧条目载入时归一为
`user`），共**四档**：

| role | 文件组（读） | 文件组（写） | mesh/hub 组 | 管理端点 |
|------|-------------|-------------|-------------|----------|
| `reader` | ✅ | ❌ 403 | ❌ | ❌ |
| `user`（缺省） | ✅ | ✅ | ❌ | ❌ |
| `node` | ❌ | ❌ | ✅ | ❌ |
| `admin` | ✅ | ✅ | ✅ | ✅ |

- 层级：`reader < user < node < admin`（admin 全组放行）；未知角色门限**fail-closed 403**。
- 只读面（`reader` 可读）由**路由表分类**单一事实源给出（`ClassReader` → `requireRole(reader)`）：
  `GET /download`、`GET /download/chunk`、`GET /api/files`、`HEAD /api/files/stat`、
  `GET /api/files/search`、`GET /api/files/meta`、`GET /api/versions`、`GET /api/archive-dir`、
  `GET /api/volumes*`、`GET /api/quota`、`GET /api/backends`、`GET /api/secrets*` 等读端点在列；
  其余文件组端点（upload/delete/rename/mkdir/rmdir/batch*/archive/versions-restore/共享创建/trash 写等）
  需 `user`；隧道内层（`/tunnel` 外解密后的 localMux）同一份分类，reader 写面同样 403。
- **创建入口现状（以代码为准）**：`POST /api/credentials` 只接受 `user`/`node`；TOTP 注册恒产
  `user`（首次注册原子授予 `admin`）。即 `reader` 档位可被**认证/路由层执行**，但**当前没有
  公开创建入口**（直接改凭据 store / Ring 快照属非公开运维面）。`api_keys`（Bearer 多用户）是
  独立特性，恒 `user` 语义，不并入 reader。

## 外部认证登录面（OIDC / LDAP）

外部身份登录（roadmap 11.7-⑥）。仅在 `external_auth.oidc.enabled` / `external_auth.ldap.enabled`
为 `true` 时注册（未启用 = 路由不存在 → `404`，零回归）。

- 认证分类：`public`（主 mux，`ipGate` 白名单——登录前无法做 SproxySig）/ 隧道内层 `tunnel`
- 登录成功后发会话 cookie `sproxy_session`（HttpOnly + SameSite=Lax + `Secure` 由 TLS 开关决定；
  HMAC-SHA256 签名）；后续请求凭 cookie（或 OIDC `Authorization: Bearer <id_token>`）经认证链识别。
  会话密钥 `external_auth.session_secret` 未配置时回落进程内随机密钥——**重启即全员下线**

### GET /auth/oidc/login

发起 OIDC Authorization Code + PKCE 登录。

- 服务端生成 PKCE `code_verifier` + 一次性 `state`（有效期 10 分钟，内存表上限 4096 条），
  然后 `302 Found` 重定向到 issuer 的 `authorization_endpoint`（带 `response_type=code`、
  `client_id`、`redirect_uri`、`scope`、`state`、`code_challenge`+`code_challenge_method=S256`）
- 错误：`503` discovery 不可用（无法获取授权端点）；`500` 随机数/重定向 URL 构造失败

### GET /auth/oidc/callback?code=&state=

OIDC 授权码回调。

- 校验 `state`（**单次使用**，用完即删）→ 用 `code` + `code_verifier` 向 `token_endpoint` 换取
  `id_token` → 验签与 claims（iss/aud/exp）→ 按 `claim_owner`（缺省 `email`，回退 `sub`）映射 owner
  → 发会话 cookie → `302 Found` 到 `/ui/v2/`
- AK 由 `sub` 稳定派生（`oidc-<sha256(sub)[:16hex]>`）
- 错误：`400` 缺 `code`/`state`；`401` state 无效或过期 / token 交换失败 / id_token 校验失败；
  `503` discovery 不可用；`500` 会话签发失败

### POST /auth/ldap/login

LDAP 绑定登录。请求体 JSON：`{"username": "alice", "password": "…"}`。

- 流程：服务账号 bind（`bind_dn` 可空 = 匿名 search）→ 按 `user_filter`（`{{username}}` 占位符，
  LDAP filter 转义）搜用户 DN → 用户 DN bind 验证口令 → 映射 owner（`username_attr` 属性值，回退用户名）
- 成功：`200` + `{"ok": true}`，并下发会话 cookie（AK = `ldap-<sha256(username)[:16hex]>`）
- 错误：`400` 请求体非法 / 缺用户名或口令；`401` bind/search/口令失败（**统一文案**「登录失败」，
  不泄露账号存在性）；`500` 会话签发失败。`ldaps://` 严格校验证书（不支持 InsecureSkipVerify）

## 隧道

### POST /tunnel

AES-256-GCM 加密的转发请求。请求体为帧协议：

```
[4B big-endian metaLen][encrypted metadata][stream chunks...]
```

`metaLen` 上限 1 MiB（`MaxMetadataBytes`），超过返回 400 并立即关闭。

详见 [tunnel.md](./tunnel.md)。

## 跨节点（mesh）

### GET /api/mesh/status

只读运维视图：回答「本机跨节点面/角色起了没、pin 了几个」。**不含任何秘密**（指纹为公开标识，不返回 SK/隧道密钥/信令密钥）。

```json
{
  "remote_read":  {"enabled": true, "addr": "127.0.0.1:19000", "pinned": 2},
  "remote_write": {"enabled": true, "addr": "127.0.0.1:19001", "pinned": 1},
  "node": {"running": true, "node_id": "node-b", "hub_url": "wss://hub.example.com/ws",
           "webrtc": true, "services": ["volread", "volwrite"]},
  "hub_url": "https://hub.example.com:18083",
  "signaling_enabled": true
}
```

- `pinned`：读面 = 全部 `mesh_readers` 指纹数；写面 = **仅 scope 授予写**（`write|rw`）的指纹数；
- `addr` 优先取 **listener 实际监听地址**（配置写 `:0` 时只有 listener 知道真实端口），未启动时回落配置值；
- `node.running = false` 表示**配置启用但角色未启动**（端口占用/凭据缺失等）——便于直接定位；
- 未启用的面/角色**不出现**（`omitempty`）。
- **Web UI**：Hub 面板（Hub tab）以状态卡形式展示本视图，且与 Hub 节点表**各自独立容错**
  （隧道模式下 `/api/hub/*` 404 不影响本卡显示）。

### GET /api/mesh/acl

**跨节点授权只读视图（W3）**：返回**调用者自己 owner** 的跨节点授权（服务端卷 ACL 的 `mesh_readers` 条目）。

```json
{
  "owner": "alice",
  "entries": [
    {"volume": "main",  "node": "node-a", "fingerprint": "sha256:3f2a…", "scope": "rw"},
    {"volume": "share", "node": "node-c", "fingerprint": "sha256:0123…", "scope": "read"}
  ]
}
```

**可见性口径：仅 owner 自身** —— 只返回 `mesh_readers.owner == 调用者 owner` 的条目；别人的授权既
不出现在列表里，**也不通过计数泄露**。owner 口径取自「已认证 actor」，**不接受任何查询参数覆盖**
（`?owner=bob` 无效）。无认证部署下 actor 为空 ⇒ 归入 `anonymous`（该部署只有一个隐式 owner）。

- 无授权时 `entries` 为空数组（`[]`，非 `null`）；未装配配置时同样 200 + 空数组；
- 指纹是**公开标识**（对端节点身份，非秘密），响应不含任何密钥；
- 同 `GET /api/mesh/status` 一样同时注册主 mux（受认证保护）与隧道内 `localMux`；
- 挂载面：主 mux 走 `authMiddleware`（**不挂** `fileRoute` 的角色门禁——owner 过滤本身就是边界，
  且该端点不触碰文件系统）。
- **CLI**：`sclient mesh acl`（见 `docs/cli.md`）。

### GET /metrics

Prometheus 文本格式运行时指标（`text/plain; version=0.0.4`）。

- **默认公开**（便于 Prometheus 直接抓取）；配置 `metrics_token` 后由 `MetricsAuth` 把关：
  `?token=<t>` 或 `Authorization: Bearer <t>`，缺失/不匹配 → `401`（常量时间比较）。
- 分类口径：`route_classes.tsv` 记为 `public`（与实现一致——空 token = 可达）。

指标族见下文各小节（跨节点 / mux 传输质量 / hub 节点质量 / 卷健康 / 派生状态 / 内存观测 / SLO）；
无样本时仍输出 `HELP`/`TYPE` 头（让「一直没数据」与「指标不存在」在面板上可区分）。

### 跨节点指标（`GET /metrics`，W4）

跨节点能力默认关闭，出问题时「谁在被拒、直连到底成不成」需要能长期观测（而非翻日志）。以下三族
指标均为**带标签**计数器，标签基数由配置界定（节点/服务/原因都是小集合）：

```
# 成功建链的实际载体（webrtc=打洞直连 / relay=hub 中继）
sproxy_mesh_dial_total{carrier="webrtc",node="node-a",service="volread"} 12

# 「先尝试打洞、失败后改用中继」的次数（直连成功率的真实分母）
sproxy_mesh_dial_fallback_total{node="node-a",service="volread"} 3

# 写面**授权**拒绝（不含配额超限/校验和不符这类「已授权但业务失败」）
sproxy_remote_write_denied_total{node="node-a",reason="scope_denied"} 1
```

- `carrier` ∈ `webrtc` | `relay`（**只记成功**；失败且未回落没有可用链路，记成任何一种载体都是错的）；
- `reason` ∈ `unauthenticated` | `volume_missing` | `volume_unknown` | `not_pinned` | `scope_denied` |
  `not_assembled`（**稳定取值**，改动即破坏既有面板/告警）；`node` 来自**指纹反查**的绑定节点名
  （不是请求参数），反查不到时为空；
- 标签值按 Prometheus 文本格式转义（`\`、`"`、换行）；无样本时仍输出 `HELP`/`TYPE`
  （让「一直没数据」与「指标不存在」在面板上可区分）；
- 与任务快照的 `carriers` **同源**：任务快照回答「这次任务走了什么」，指标回答「长期直连成功率」。

### Mux 传输质量指标（`GET /metrics`）

`/metrics` 另暴露 mux 层**传输质量**计数器（roadmap §6 P1：面板可见各传输质量），
从 MeshRouteTable 所有已注册 mux 实例聚合（跨全部 mesh 汇总）：

```
# 重传成功次数（数据帧首次 Send 失败入队、退避后重发成功——瞬时故障自愈；持续增长提示连接劣化）
sproxy_mux_retransmits_total 3

# 重传队列满（256 帧上限）而关闭的 mux 数（大量帧 Send 失败 = 连接不可用，fail-closed）
sproxy_mux_retransmit_queue_full_total 1

# 重传重试耗尽而关闭的 mux 数（退避预算用尽，连接不可用）
sproxy_mux_retransmit_exhausted_total 2
```

既有相关指标（传输质量家族）：`sproxy_mux_stream_overflow_spills`（接收背压溢出帧数）、
`sproxy_mux_stream_window_violations`（对端超窗口被 abort 的流数）、
`sproxy_mux_readloop_push_*`（接收背压等待耗时，即传输延迟指标）、
`sproxy_mux_datagram_handler_drops`（数据报丢包数）。

### Hub 节点质量指标（`GET /metrics`）

从已注册节点的 mux 实例聚合的 per-node 质量 gauge（`node` 标签），Hub 面板节点表与
节点拓扑图的数据源（`WriteHubNodeLinkGauge`）：

```
# 该节点 mux 重传成功次数（数据帧首次 Send 失败入队、退避后重发成功；持续增长提示劣化）
sproxy_hub_node_retransmits{node="node-a"} 3

# 该节点 mux 错误数
sproxy_hub_node_errors{node="node-a"} 0

# 该节点连接存活秒数
sproxy_hub_node_connected_seconds{node="node-a"} 7200

# 该节点最近一次 Ping→Pong 往返延迟（毫秒；-1 = 尚无采样）
sproxy_hub_node_rtt_ms{node="node-a"} 12
```

- `sproxy_hub_node_rtt_ms` 由 mux 心跳 Ping/Pong 采样（`mux.Metrics.LastRTTNanos`，**无在途 ping 跳过**
  不冒充）；**`-1` 显式标记无样本**（禁静默当 0 造成假健康）；
- 节点质量分档与 `/api/hub/nodes` 的 `quality` 字段同源：`healthy`/`degraded`/`stale`/**`unknown`**。
  `unknown` = 节点没有 mux（无观测面）：判据（重传/错误计数）完全缺席时不报 `healthy`
  （同一视图的 `rtt_ms = -1` 表达「未采样」，两者口径一致）。v2 界面把四档渲染为
  健康 / 降级 / 陈旧 / 未知。

### 卷健康指标（`GET /metrics`，roadmap §3 P1）

每卷读写延迟/失败率入 `/metrics`（带 `volume`+`op` 标签）——面板可见每卷健康（失败卷告警数据源）：

```
# 该卷该操作（upload/download）的请求总数
sproxy_volume_io_total{volume="main",op="upload"} 42

# 失败数（失败率 = 失败/总数）
sproxy_volume_io_failures_total{volume="main",op="upload"} 1

# 累计延迟（纳秒，成功+失败都计入）
sproxy_volume_io_latency_nanos_total{volume="main",op="upload"} 20000000
```

- `volume` = 落盘/读取定位命中的卷名（upload 成功响应头 `X-Volume` 同源；卷未装配/旧路径回落时为空串）；
- `op` ∈ `upload` | `download`；`ok`（请求成败）只影响失败计数器，总数与延迟都记（失败也耗时）；
- 标签值按 Prometheus 文本格式转义；无样本时仍输出 `HELP`/`TYPE`。

### RangeIntent 优化指标（`GET /metrics`，2026-12-19）

`/download` 与 `/download/chunk` 的请求级 `RangeIntent` 决策可观测（标签值按 Prometheus 转义；无样本仍输出 HELP/TYPE）：

```
# 携带 RangeIntent 的请求数（endpoint=download|download_chunk；mode=exact|promote|normal|unknown）
sproxy_range_intent_total{endpoint="download",mode="exact"} 12
sproxy_range_intent_total{endpoint="download",mode="promote"} 4
# 上述请求携带的显式请求字节数（未知长度/非正字节不计）
sproxy_range_intent_requested_bytes_total{endpoint="download",mode="exact"} 49152
# 未注入 RangeIntent 的原因（endpoint + reason）
sproxy_range_intent_skipped_total{endpoint="download",reason="if_range"} 1
```

- `mode`：`exact`（孤立小范围，精确读）/ `promote`（相邻顺序提升）/ `normal`（超精确阈值或默认缓存路径）/ `unknown`（文件层长度未知，如开放区间；由外部源打开时再归一化）；
- `reason`：`non_get` / `local_volume` / `no_source` / `if_range` / `transform` / `unsupported_range` / `invalid_range`；
- 回填/命中字节仍以缓存池指标（`/api/cache/pools`）为准；本组指标反映 Range 策略是否生效与跳过面。

### 派生状态指标（`GET /metrics`，2026-10-29）

卷状态缓存（list 数据源）与搜索索引（search 数据源）的可观测面——命中率判断缓存是否生效/
被进程外改动打穿，索引规模与重建次数判断内存与陈旧：

```
sproxy_volume_cache_hits_total      # 缓存命中（list 未回源）
sproxy_volume_cache_misses_total    # 未命中（回源到卷 FS）
sproxy_volume_cache_entries         # 内存中缓存条目数（LRU）
sproxy_search_index_owners          # 内存中索引的 owner 数（LRU 上限 128）
sproxy_search_index_entries         # 内存中索引条目总数
sproxy_search_index_rebuilds_total  # 全量重建次数（冷启动/失效/LRU 淘汰后重建）
```

- 未装配缓存/索引时不输出该组（不伪造 0）；
- `rebuilds_total` 持续快速增长 ⇒ 失效过于频繁（检查 refresh/旁路写）或 LRU 过小；
- `misses_total` 持续增长而 `hits_total` 不增 ⇒ 缓存未命中（TTL=0 下多因写穿失效/显式刷新）。

### 内存观测指标（roadmap §6 P2）

`/metrics` 暴露进程级堆分配指标（`runtime.MemStats` 拉取时采样，无标签）：

```
# 当前堆分配字节（HeapAlloc）
sproxy_heap_alloc_bytes 12345678

# 当前堆对象数（HeapObjects）
sproxy_heap_objects 54321

# 已完成的 GC 周期数（NumGC，累计）
sproxy_gc_cycles 42
```

`/debug/pprof/`（heap/goroutine/allocs/block/mutex + cmdline/symbol/trace）受认证保护：
`debug_pprof_enabled: true` 显式开启（默认关 = 404），且必须经 SproxySig/APIKey 认证（未认证 401）。
启用状态启动日志可观测（安全开关铁律）。

### 远程卷本地缓存池指标（`GET /metrics`，2026-11-27）

远程卷本地缓存池（`cache_pools`）的命中率、淘汰量、核对结果与逐池用量。
**前缀刻意用 `sproxy_remote_cache_*`**：与上方 `sproxy_volume_cache_*`（卷状态**内存**缓存，
list 数据源）是**不同子系统**，近名会让面板把两个语义混在一起。

```
sproxy_remote_cache_hits_total            # 命中（读由本地缓存提供）
sproxy_remote_cache_misses_total          # 未命中（回源到远端卷）
sproxy_remote_cache_hit_latency_seconds   # 命中服务延迟直方图（本地打开 + 读）
sproxy_remote_cache_evicted_entries_total # 后台 LRU 淘汰的条目数
sproxy_remote_cache_evicted_bytes_total   # 淘汰释放的字节
sproxy_remote_cache_verify_checked_total  # 与远端核对过的条目数
sproxy_remote_cache_verify_mismatch_total # 核对发现陈旧/远端缺失并被清出的条目数
sproxy_remote_cache_tee_fail_total        # 写穿本地副本落盘失败（远端写不受影响）
sproxy_remote_cache_degraded_total        # 本可缓存但因缓存不可用（无盘/盘满/水位）而直连远端
sproxy_remote_cache_panic_recovered_total # 缓存层 panic 被 recover 并 fail-open 的次数（代码缺陷信号，非容量）
sproxy_remote_cache_total_entries         # 全部池的条目数（完整 + 窗口部分条目）
sproxy_remote_cache_total_awaiting_upload      # 全部池的 awaiting_upload 条数（不可淘汰，待补传）
sproxy_remote_cache_total_used_bytes      # 全部池的记账字节
sproxy_remote_cache_total_capacity_bytes  # 全部固定上限盘的容量合计
```

带标签序列（`pool` / `volume` / `state` / `storage` / `reason`）：

```
sproxy_remote_cache_used_bytes{pool="default"}
sproxy_remote_cache_capacity_bytes{pool="default"}
sproxy_remote_cache_storage_used_bytes{pool="default",storage="0"}
sproxy_remote_cache_storage_capacity_bytes{pool="default",storage="0"}
sproxy_remote_cache_entries{pool="default",volume="media",state="clean"}
sproxy_remote_cache_bytes{pool="default",volume="media",state="awaiting_upload"}
sproxy_remote_cache_awaiting_upload_entries{pool="default",volume="media",reason="remote_existed"}
sproxy_remote_cache_flushes_total{pool="default"}          # 主状态快照落盘次数（合并落盘）
sproxy_remote_cache_access_flushes_total{pool="default"}   # accessAt 侧文件落盘次数（纯读也只动这里）
sproxy_remote_cache_flush_max_nanos{pool="default"}        # 单次落盘峰值耗时
sproxy_remote_cache_snapshot_calls_total{pool="default"}   # 全表 Snapshot() 调用次数
sproxy_remote_cache_snapshot_max_nanos{pool="default"}     # 单次全表快照峰值耗时
sproxy_remote_cache_evict_rounds_total{pool="default"}     # 淘汰轮次
sproxy_remote_cache_evict_max_nanos{pool="default"}        # 单轮淘汰峰值耗时
sproxy_remote_cache_verify_rounds_total{pool="default"}    # 核对轮次
sproxy_remote_cache_verify_max_nanos{pool="default"}       # 单轮核对峰值耗时
```

- 未装配任何缓存池 ⇒ 整段不输出（不伪造 0）；
- 指标是进程内累计，重启归零；命中延迟只统计命中（未命中的远端 RTT 会淹没信号）；
- **命中率口径**：`hits_total`/`misses_total` 按**读调用**计——整文件读每次 `OpenRead` 记一次；
  区间读按 **4 MiB 对齐窗口**计（每个窗口的本地命中或回源各记一次）；被策略判定为 `nocache`
  的读**不进入**命中率统计（它不是「缓存失效」，而是「不缓存」）；
- **条目口径**：`entries`/`bytes` 来自状态库快照（完整条目 + 区间窗口部分条目）；`*_used_bytes`
  是池记账（含在途预留），两者不是同一口径。按卷聚合结果按状态库 generation 缓存，
  条目集不变时抓取**不重建** map（百万级池不会每 15s 重复分配/锁争用）；
- `awaiting_upload_entries` 的 `reason` 与 `GET /api/cache/volumes/{name}` 的 `reasons` 同源
  （`remote_existed` / `rebuilt` / `missing_local_hash` / `pending_upload`）；
- **性能观测族**（`flushes_total`/`access_flushes_total`/`*_max_nanos`/`evict_*`/`verify_*`）
  用于定位「纯读重写整库」「淘汰/核对在池锁内做全表工作」一类回归：`access_flushes_total`
  增长而 `flushes_total` 不动是正常（纯读只推进 LRU 精度）；`snapshot_calls_total` 在读写
  路径上应基本平稳（淘汰/核对候选走不排序遍历与按盘/按文件索引）。这些值也从
  `GET /api/cache/pools` 的 `ops` 分区原样暴露。

### SLO 指标（`GET /metrics`，roadmap 11.10-H3）

请求处理延迟直方图 + Apdex 评分（标准库手写无锁实现，无 prometheus client 依赖）——支撑
PromQL 求 p99 与「SLO 是否达标」判断：

```
# HELP sproxy_request_duration_seconds HTTP request duration histogram
# TYPE sproxy_request_duration_seconds histogram
sproxy_request_duration_seconds_bucket{le="0.1"} 8
sproxy_request_duration_seconds_bucket{le="+Inf"} 10
sproxy_request_duration_seconds_sum 0.42
sproxy_request_duration_seconds_count 10

# TYPE sproxy_http_requests_total counter
sproxy_http_requests_total{route="/api/files",class="2xx"} 128
# TYPE sproxy_http_request_duration_seconds histogram
sproxy_http_request_duration_seconds_bucket{route="/api/files",le="0.005"} 120
sproxy_http_request_duration_seconds_sum{route="/api/files"} 1.234567
# TYPE sproxy_apdex gauge

sproxy_apdex 0.95
sproxy_apdex_satisfied_total 8
sproxy_apdex_tolerated_total 1
sproxy_apdex_frustrated_total 1
```

- 默认桶边界（秒）：`0.005/0.01/0.025/0.05/0.1/0.25/0.5/1/2.5/5/10` + `+Inf`；bucket 为**累计**计数（le 升序）；
  无样本也输出 `HELP`/`TYPE`（与其它族同约定）；
- p99 查询：`histogram_quantile(0.99, sproxy_request_duration_seconds_bucket)`；
- Apdex 分档（阈值 T = `apdex_threshold`，默认 500ms）：`d <= T` satisfied；`T < d <= 4T` tolerated；
  `d > 4T` frustrated；`sproxy_apdex = (satisfied + tolerated/2) / total`（total=0 → 0，不 NaN）；
- 计时口径 = `metricsMiddleware` 包一层 `time.Now()`；`/metrics` 自身请求也计入（如需排除留后续片）。

#### SLO 错误预算（配置 `slo.objectives`；2026-12 新增）

Apdex/p99 回答「**现在好不好**」，错误预算回答「**还剩多少失败额度**」——后者才是发布
前置条件（预算耗尽 ⇒ 停止发布）。配置示例：

```yaml
slo:
  objectives:
    - name: http_availability
      objective: 0.999        # 目标成功率（不是允许失败率）
      window: 720h            # 滚动 30 天；省略 ⇒ 30 天
      steps: 720              # 分桶数；省略 ⇒ 720（1 小时/桶）
```

未配置 `slo.objectives` ⇒ 整组指标**不输出**，且请求热路径零成本（nil registry 空操作）。
任一配置非法（objective 越界 / window 无法解析 / 重名 / steps > 10000）⇒ **启动期 fail-closed
拒绝**（与 `alerts.rules` 的 source 校验同一策略：不允许「配了但永不生效」）。

```
# TYPE sproxy_slo_requests_total counter
sproxy_slo_requests_total{slo="http_availability"} 100000
# TYPE sproxy_slo_failed_total counter
sproxy_slo_failed_total{slo="http_availability"} 250
# TYPE sproxy_slo_error_budget_total gauge
sproxy_slo_error_budget_total{slo="http_availability"} 100
# TYPE sproxy_slo_error_budget_remaining gauge
sproxy_slo_error_budget_remaining{slo="http_availability"} 0
# TYPE sproxy_slo_error_budget_ratio gauge
sproxy_slo_error_budget_ratio{slo="http_availability"} 0
# TYPE sproxy_slo_burn_rate gauge
sproxy_slo_burn_rate{slo="http_availability"} 2.5
# TYPE sproxy_slo_objective gauge
sproxy_slo_objective{slo="http_availability"} 0.999
```

口径（`pkg/server/slo`，改动须同步两处）：

| 字段 | 定义 |
| --- | --- |
| 预算总量 | `(1-objective) × 窗口内请求数`，**向上取整且至少 1**（小额流量也有 1 次容错） |
| `remaining` | `max(0, 预算 - 失败数)` —— **不为负**（超额烧毁不制造"负预算"歧义） |
| `ratio` | `remaining / 预算`；无流量 ⇒ **1**（预算未动，不是 NaN） |
| `burn_rate` | `实际失败率 / 允许失败率`。`1.0` = 正好按预算速度；SRE workbook 的多窗口告警直接用它的阈值（如 1h 窗口 14.4 倍） |

**失败口径**：`statusCode >= 500` 记失败（4xx 是客户端问题，不计服务端失败），与
`sproxy_requests_5xx` / Apdex 同源（同一处 `metricsMiddleware` 记账，保证每请求恰好一次）。

**窗口精度（已用测试钉住，非缺陷）**：滚动窗口是对齐分桶实现的 ⇒ 有效窗口是
`(window-step, window]`，每条观测在窗口内停留恰好 `steps` 个 step（**逐桶阶梯式**推进）。
取舍是内存上界 `O(steps)` 与窗口内预算曲线永不跳变；代价是边界精度等于 `step`
（30 天/720 桶 ⇒ 1 小时）。

#### 预算 → 告警联动（`alerts.rules[].source = slo_error_budget`）

预算曲线本身还需要「什么时候该叫醒人」。接法是把 SLO 的 burn rate 接到既有告警引擎：

```yaml
slo:
  objectives:
    - {name: http_availability, objective: 0.999, window: 720h}
alerts:
  enabled: true
  rules:
    - {source: slo_error_budget, threshold: 5,  channels: [wecom]}   # 缓慢燃烧（约 6 天烧完）
    - {source: slo_error_budget, threshold: 14, channels: [wecom]}   # 快速燃烧（约 2 天烧完）
```

- **`threshold` 是 burn rate 倍数**（不是百分比）：`5` = 以 5 倍预算速度燃烧。
  SRE workbook 的常用分档是 `1 / 2 / 5 / 14.4`（分别对应约 30 / 14 / 6 / 2 天烧完一个 30 天预算）。
- **多阈值是独立告警**：告警状态机的 key 含阈值（`slo_error_budget|<name>|<threshold>`），
  所以「先触发 5、后升级到 14」两条通知都会到 —— 若 key 只带 SLO 名，高阈值会被低阈值的
  firing 状态压住，永远收不到。
- **启动期校验**（fail-closed）：`threshold < 1` ⇒ 拒绝（`burnRate >= 0` 恒真会变成永不停歇的
  告警）；未配 `slo.objectives` ⇒ 拒绝（没有预算可烧，规则会静默永不触发）。
- 检查频率 = `alerts.poll_interval`（默认 60s，与磁盘/配额水位同一 tick）。
- 恢复：burn rate 回落到阈值以下时发恢复通知（每阈值独立去抖）。

### GET /debug/pprof/

Go 标准库 pprof 子树：`heap` / `goroutine` / `allocs` / `block` / `mutex` / `cmdline` /
`symbol` / `trace`。仅在 `debug_pprof_enabled: true` 时挂载（默认关 = `404`，零回归），
且经 `authMiddleware` 认证（SproxySig / APIKey；未认证 `401`）。启用状态在启动日志中可观测
（安全开关铁律）。

## 信令（signal，hub 中转 WebRTC）

Hub 中转 WebRTC 的信令投递面。仅 `hub.enabled` 且路由表装配时注册（否则 `404` `hub 未启用`）。
主 mux `auth` / 隧道内层 `tunnel` 双注册。

**身份绑定（所有信令端点）**：请求头 `X-Node-ID`（声明自身节点）与 `X-Node-Secret`
（B1 下发的 per-node secret，恒定时间比对）必须与路由表登记一致；节点必须与请求 ctx 的 mesh 一致。

- 缺少 `X-Node-ID` → `400`；节点未注册 → `400`；per-node secret 为空或不匹配 → `403`；
  跨 mesh → `403`
- `SignalMsg` 字段：`id`（服务端去重 ID）、`kind`、`from`（服务端从 `X-Node-ID` 派生，**忽略 body 伪造值**）、
  `to`、`sdp`、`cand`（trickle ICE 预留，当前恒空）、`at`（毫秒时间戳，服务端设置）
- 队列容量受限：全局满 / per-sender 配额超 → `429`（调用方需回落重试）；
  `hub.persist_file` 配置时收件箱快照同步落盘

### POST /api/signal/offer

投递一条 `kind=offer` 信令到 `to` 节点收件箱。

- 请求体（≤ 8 KiB）：`{"to": "peer-b", "sdp": "…"}`（`from` 由服务端填充）
- 请求体严格解析：未知字段 / 尾部多余 JSON 或垃圾 / 读至 EOF 触发 SproxySig bodyValidator
  哈希校验失败 ⇒ `400`（不入队/不持久化）
- 响应：`202 Accepted`（空体）
- 错误：`400` 解析失败 / 缺少 `to` / 给自己发 / `to` 节点未注册 / `from` 与 `to` 跨 mesh；
  `413` 消息体超 8 KiB；`429` 队列满

### POST /api/signal/answer

同上，投递 `kind=answer`（请求体与错误码同 `offer`）。

### POST /api/signal/candidate

同上，投递 `kind=candidate`（trickle ICE 预留注入点；当前 ICE 全内联 SDP，保留兼容旧对端）。

### GET /api/signal/poll/{peer}?kind=

长轮询取走**自己**收件箱的一条信令（取走即从队列删除；请求者 `X-Node-ID` 必须等于 `peer`，
否则 `403`）。

- query 参数：`kind`（可选，`offer` / `answer` / `candidate`；非空时只取该 kind，其余 kind 保留在队列）；
  空 = 任意 kind；非法值 ⇒ `400`（不等待 pollTimeout，也不静默按任意 kind 处理）
- 响应：`200` + `[{…SignalMsg…}]`（0 或 1 条）；最长等待 `hub.PollTimeout`（25s），超时返回空数组
- 错误：`400` 缺少 `X-Node-ID` / 节点未注册；`403` `peer` 与调用方身份不一致 / secret 不匹配 / 跨 mesh；
  `404` hub 未启用

## 卷列表（GET /api/volumes）

### GET /api/volumes

列出当前 owner 可见卷（系统盘 + 用户卷，ACL 过滤后视图）。每卷含健康状态 `state`（roadmap 3.3 P1
后端健康探针）：

```json
{"volumes": [{"name": "main", "mode": "", "capacity": 0, "usage": 12345, "allowed": true, "state": "healthy"}]}
```

- `state` 取值：`healthy`（探针通过）/ `degraded`（后端不可达）/ `unknown`（后端未实现探针）
- 本地卷恒 `healthy`；外部卷（baidupcs/webdav/s3/sftp）探针缓存 30s（列表触发惰性探测）；
  探针缓存按 `(owner, 卷名)` 隔离（同名用户卷各自探测，不共享健康状态）
- **`usage_known`**（读面契约，2026-12-04）：`false` ⇒ 该卷**没有任何用量来源**
  （配额层 / 容量池 / 后端 `UsageProvider` 都没报）⇒ `usage` 的 0 是占位值，**未知 ≠ 0**，
  UI 显示「未知（该卷暂无用量来源）」而不是 0%；`/metrics` 的卷用量指标也不输出该卷
  （写 0 会让水位告警误以为卷是空的）。

### 冷热分层（roadmap §3 P1：卷 `tier` + 自动降级 + 读时回迁）

卷配置 `volumes[].tier` 声明 hot/warm/cold（缺省 hot）。冷热分层行为：

- **自动降级**（`tier_policy.interval > 0` 时启用）：周期扫描 hot 卷 user 桶，把 mtime 超过 `max_age_hot` 且 size 超过 `min_size_hot` 的文件迁移到同 owner 视图内第一个 tier=cold 的本地卷（复用 rebalance 原子迁移核心；迁移可中断续跑——任务不持跨 tick 状态）。迁移成功记审计 `volume_tier_downgrade`（detail 形如 `default→cold1`）。
- **读时回迁**：普通下载（`GET /download`）定位命中 cold 卷文件时，自动迁移回同 owner 视图内第一个 tier=hot 的本地卷（API 无感；成功记审计 `volume_tier_promote`）。无 hot 卷/回迁失败 → 直接从 cold 卷读取（尽力而为，不中断下载）。
- cloud_archive / cloud_task 功能桶不参与分层（非 user 桶对象）。

## 卷状态缓存刷新（POST /api/volumes/refresh）

### POST /api/volumes/refresh

强制刷新卷缓存/索引——**默认永不过期**的缓存下，这是感知「进程外改动」的唯一入口
（用户裁定 2026-10-29）。本进程的写由事件写穿（下一次读立即可见），但本机直写盘 / 同根多实例 /
备份恢复 / 网盘 App 直改不会自动收敛。

```bash
POST /api/volumes/refresh                # 清空**全部卷**状态缓存 + 全部搜索索引
POST /api/volumes/refresh?volume=<卷名>   # 只清该卷状态缓存（本地卷同样适用）+ 全部搜索索引
```

**搜索索引同步失效**（2026-10-29）：索引是 owner 维度、无法按卷精确映射 ⇒ 两种形态都**全量失效**
（清内存 + 删除全部 `<meta>/index/<owner>.json` 快照，含本进程未知的 owner）。否则会出现
「列表已更新、搜索仍返回陈旧结果且无任何入口可纠正」。

- 本地卷：清空该卷状态缓存（本地卷自 2026-10-28 起也走缓存）；搜索索引按上述规则全量失效
- 外部卷：清空状态缓存；后端实现 `IndexRefresher`（secretdata）时**额外**重扫内存索引并原子换入
- 落盘快照同步清除（否则重启会复用旧快照）
- 响应：`{"success": true, "message": "..."}`；未知/未授权卷 → 403（防枚举）；未装配缓存且无索引 → 405
- 审计：`action=volume_refresh`（`object` = 卷名，全部卷形态为 `*`）
- 等价入口：CLI `sclient volume refresh [<卷名>]`、Web UI 工具栏「强制刷新」按钮

### GET /api/volumes/refresh/status

异步刷新形态（`POST ...?async=true` ⇒ 202 + 本端点轮询，2026-12-05）。

大卷全量重扫实测 **> 5 分钟**（1451 容器），同步请求会被客户端超时（`Client.Timeout exceeded
while awaiting headers`）误判为失败——服务端仍在跑，审计也不落。因此提供**异步 + 轮询**：

```bash
POST /api/volumes/refresh?volume=<卷名>&async=true      # ⇒ 202，后台执行（同卷单飞）
GET  /api/volumes/refresh/status?volume=<卷名>          # ⇒ 状态，轮询到 running=false 拿最终结果
```

- **202** + `{"success":true,"message":"已开始后台重建卷索引（…轮询）"}`；运行中重复 POST **不并发重扫**
  （单飞：直接返回当前状态，仍 202）
- 状态体：`{success, volume, running, message, status_code, error, started_at, ended_at}`，
  后端实现 `RefreshPhaseReporter` 时额外带 `phase`（`scanning` / `swapping`：把「慢」与「卡住」分开，CLI 会打印阶段变化）；
  `message`/`status_code` 与同步路径**完全一致**（复用同一实现，非两套代码）
- 后台 ctx 与客户端断开解耦（`context.WithoutCancel` 保留 actor/凭据，但客户端断开不中止），
  总时限沿用审计任务的 2 小时上限；**中断后续跑**：重新 POST 即可（重扫幂等）
- 审计仍为 `action=volume_refresh`（详情/结果同同步路径；**提交时**只打服务端日志，**完成**才落审计——
  刷新是纯读重建、不写用户数据 ⇒ 进程中途崩溃**不产生脏数据**，重新 POST 即可；重启后状态端点的
  `started_at/ended_at` 为空即「未运行过」，不会伪造上次结果
- 仅外部卷支持（本地卷刷新只是清缓存，毫秒级）；`async=true` 是 opt-in，缺省仍同步（向后兼容）
- CLI 默认使用异步+轮询（`sclient volume refresh <卷名>`；`--no-wait` 回到同步一次性语义）

## 卷详情与设置分区

通用容器：卷详情列出一个卷的**可调配置分区**，每个分区自带字段 schema 与当前值。当前分区：
secretdata 卷的 `block_policy`（分块规则）、开启缓存池的远程卷的 `cache`（本地缓存开关）。
后续卷型新增配置只需实现后端能力，**路由与前端形态不变**。

### GET /api/volumes/{name}/detail

返回卷基础信息 + 能力列表 + 设置分区（含 schema 与当前值）。

- 可见性：卷必须在请求者可见卷视图内，否则 `404`（不泄露他人私有卷存在性）
- 本地卷（无外部后端）同样返回 200：`settings` 为 `[]`（「此卷暂无可调配置」），不是 404
- `capabilities` 含 `settings` 表示该卷支持设置分区；不支持时 `settings` 为 `[]`
- 后端/缓存分区读取设置失败 ⇒ `500`（不把服务端故障伪装成「没有配置」）
- 路径为三段（`/{name}/detail`）而非 `/{name}`：卷名可合法取 `export`/`user` 等值，两段通配会与
  既有字面路由撞名

```json
{
  "volume": {"name":"vault","type":"secretdata","mode":"","capacity":0,"usage":123,"state":"healthy"},
  "capabilities": ["settings"],
  "settings": [{
    "key": "block_policy", "label": "分块规则", "label_en": "Block policy", "read_only": false,
    "fields": [
      {"key":"rules","label":"规则（按 priority 降序，首命中生效）","label_en":"Rules (priority descending, first match wins)","type":"rules","required":false},
      {"key":"max_size_limit","label":"单条规则块大小上限（字节）","label_en":"Per-rule block size limit (bytes)","type":"number","required":false}
    ],
    "value": {
      "version": 3,
      "rules": [
        {"path_regex": "^archive/.*\\\\.zip$", "max_size": 20971520, "mode": "single", "priority": 100}
      ],
      "baseline_rules": [
        {"path_regex": "^photos/", "max_size": 10485760, "mode": "single", "priority": 50}
      ],
      "effective_source": "runtime",
      "limits": {"hard_max": 67108864, "volume_block_max": 209715200, "effective_max": 67108864}
    }
  }]
}
```

`block_policy.value` 的字段（**示例中的 `baseline_rules` 带 `omitempty`：无静态基线时该键不出现**）：

| 字段 | 含义 |
|---|---|
| `version` | 运行期规则的持久化版本（无运行期规则时为 0） |
| `rules` | **运行期**规则（可编辑；为空表示未覆盖基线） |
| `baseline_rules` | 配置文件静态基线（`extra.block_rules`，只读回显；**可选**） |
| `effective_source` | 实际生效来源：`runtime` / `baseline` / `volume_default` |
| `limits` | `single` 规则的真实上限（`hard_max` 算法硬顶 / `volume_block_max` 卷块上限 / `effective_max` 取小） |

### GET /api/volumes/{name}/settings

只返回 `settings` 数组（卷基础信息不参与，便于大卷型只读配置时减少往返）。可见性同 detail。

```jsonc
{"settings": [ /* 同 detail 的 settings */ ]}
```

### PUT /api/volumes/{name}/settings/{section}

写一个设置分区（当前 `block_policy` 或 `cache`）。

- 权限：**卷所有者（用户卷）或 admin（系统/共享卷）**；他人私有卷 `404`（防枚举），
  系统卷非 admin `403`
- 请求体上限 1 MiB；成功返回 `{"success":true,"version":N}`
- 状态码：校验失败 `400`（错误信息含规则下标）；版本冲突 `409`（并发写，重读后重试）；
  分区不支持 `405`；卷不存在/不可见 `404`
- 审计：`action=volume_settings_update`（`result` = `success`/`denied`/`error`，与全仓审计结果
  取值一致；`detail` 只含条数与载荷摘要，**不含规则全文**；缓存分区未装配 405 同样记 `denied`）

```bash
curl -X PUT "https://host/api/volumes/vault/settings/block_policy" \
  -H 'Content-Type: application/json' \
  -d '{"rules":[{"path_regex":"^archive/.*\\.zip$","max_size":"20MiB","mode":"single","priority":100}]}'
```

**规则语义**（`block_policy`）：

| 字段 | 说明 |
|---|---|
| `path_regex` | 对**用户可见相对路径**（`<owner>/user/` 之后的部分）做**子串匹配**（RE2）。要整串语义自行写 `^...$` |
| `min_size` / `max_size` | 体积**闭区间**（字节，支持 `"20MiB"` 或纯数字）；`0` = 该侧不限 |
| `mode` | `single` = 整文件单块（1 个底层 blob）；`random` = 卷默认变长分块（可用于压制更宽的 single 规则） |
| `priority` | 降序排序键；同值按声明顺序；**首命中即停** |

约束（服务端 fail-closed，错误含规则下标）：

- `mode: single` **必须**给 `max_size`，且 `max_size ≤ min(64 MiB, 卷 block_policy.max)`
  （单块加密整块入内存 ⇒ 无上限即 OOM 通道；超出卷级上限会让物理配额上界被低估）
- 单卷最多 64 条规则；`path_regex` 长度 ≤ 512 且必须可编译
- **只影响新写入的文件**：改规则不重写已落盘文件（文件按自身 meta 读取，永远正确）
- **卷级 `block_policy.mode: single` 会被拒绝**（装配期 fail-closed）：卷级形态无法表达「超过
  64 MiB 怎么办」；请用本分区的规则形态（超限文件自动回落 `random`）
- **回显的 `effective_source`** 是排障第一入口：`runtime` 表示运行期规则生效、`baseline` 表示
  回落到配置文件基线、`volume_default` 表示未配置任何规则
- **多实例收敛**：`POST /api/volumes/refresh?volume=<卷>` 在重建索引之外会**顺带重载本卷设置**
  （响应与审计按实际结果描述；重载失败会在 message/detail 中显式给出）
- 持久化：`state_store` 后端（键 `volume_policy/<卷名>`，CAS 版本）；默认单机部署**惰性绑定本地
  兜底 StateStore**（CAS 仅进程内），只有设置持久化后端不可用（装配异常）时分区才 `read_only`。
  **多实例**须配 `state_store: mongo`，并用 refresh 重载

### 缓存分区（`cache`）

开启缓存池的远程卷多出一个 `cache` 分区：`enabled` 与 `pool` 均可运行期修改（`pool` 为运行期覆盖，
持久化到 `<storage_root>/meta/cache-bindings.ui.yaml`，优先级高于卷配置 `extra.cache.pool`）；
`persist_private` / `purge_on_disable` 属声明式基线，在 `value.baseline` 里**只读回显**：

```json
{
  "key": "cache", "label": "本地缓存", "label_en": "Local cache", "read_only": false,
  "fields": [
    {"key": "enabled", "label": "启用本地缓存", "label_en": "Enable local cache", "type": "bool", "required": false},
    {"key": "pool", "label": "缓存池（运行期覆盖）", "label_en": "Cache pool (runtime override)", "type": "string", "required": false}
  ],
  "value": {
    "enabled": true,
    "pool": "default",
    "pool_source": "baseline",
    "effective_source": "baseline",
    "baseline": {"enabled": true, "pool": "default", "persist_private": false, "purge_on_disable": false},
    "version": 0
  }
}
```

- 写入接受 `{"enabled": true|false}` 与/或 `{"pool": "<池名>"}`（至少提供一个）：
  - `enabled` 即时生效（停止/恢复命中、回填与写穿），默认**不删除**已落盘条目；`awaiting_upload`
    补传不受开关影响。若卷声明 `extra.cache.purge_on_disable: true`，经本接口**显式
    `enabled=false`**（不区分前值）时额外**同步**清理该卷 `clean`/`unverified` 条目（**保留
    `awaiting_upload`**）；启动绑定/重启收敛不触发；清理失败不使本请求失败（审计 `detail` 带
    `purge=error:<类别>`，成功带 `purge=clean:<n>`）。
  - `pool` 运行期切换缓存池：立即生效（不重建卷 FS 链；旧池已落盘条目保留由旧池淘汰/清空处理），
    并写入 `meta/cache-bindings.ui.yaml`（跨重启恢复）；`pool: ""` 清除运行期覆盖、回到
    `extra.cache.pool` 声明式基线。目标池必须存在且已启用；卷必须已被缓存装饰（未声明
    `extra.cache` 的卷需改配置重启或新建卷时选择缓存池）。
  - 同一个缓存池可被多个卷共用（物理路径含卷名段，互不干扰）；无「一池一卷」互斥。
    `persist_private` / `cipher_prefixes` 仍属装配期配置（不在本分区可写）。
- 只有「确实会被缓存装饰」的卷才暴露本分区：本地卷、封装卷自身、池未声明/被禁用/未含本卷
  ⇒ **无该分区**（GET 不列出、PUT 返回 `405`）。私密卷（加密/非直链外部卷）**仍会装饰**
  （密文前缀在请求期实时判定，运行期新建 secretdata 立即生效）⇒ 有该分区；但未
  `persist_private` 且无密文前缀命中时策略对明文路径恒 `nocache`，分区里的 `enabled: true`
  只表示「开关打开」，不表示当前有内容会被缓存。
- 持久化键 `cache/<卷名>`（用户卷命名空间为 `cache/<owner>/<卷名>`，与 `volume_policy/` 分离）；首次读写时**惰性绑定本地兜底 StateStore**
  （默认单机部署即可持久化），只有缓存装配本身不存在时才无该分区。CAS 冲突 `409`。无认证（actor 空）按 `anonymous` 解析卷，GET/PUT 键一致。
- `cache` 分区与装饰器的**存在性判据一致**（含私密卷）：`GET` 列出 ⇔ 装饰器存在 ⇔ 该池
  可用于本卷。私有上下文下策略仍可能对明文路径 nocache（见上条），`enabled` 只表示开关。
- 运营指标与池级视图见下节 `/api/cache` 与 [config.md](./config.md)「远程卷本地缓存池」。

### GET /api/volumes/locate

只读定位：返回指定相对路径（`filename`）在**当前请求者可见卷**中的命中列表（用于显式卷操作与冲突解释）。
不创建任何目录、不修改任何状态。

- 查询参数：`filename`（必填，用户可见相对路径，经 `ValidateFilePath` 校验）
- 鉴权：`reader`（主 mux）/ `tunnel`（隧道内）
- 探测：本地卷经卷根 `Stat`（可命中文件与目录）；外部卷经 `ExternalStat`（文件存在性，目录不保证命中）。
  单个卷探测失败只记录日志并跳过，不阻断其它卷结果。
- 响应 `200`：

```json
{"success": true, "filename": "docs/a.txt", "total": 1,
 "matches": [{"volume": "default", "kind": "local"}]}
```

- 无命中返回 `{"success":true,"filename":"...","total":0,"matches":[]}`（200）；
  缺 `filename` / 路径非法 ⇒ `400`；文件服务未装配 ⇒ `503`。
- 当前实现保持 AD-4：正常情况下至多一个卷命中；多卷同名场景（后续 per-volume 命名空间）
  可返回多个候选，调用方应要求显式 `volume`。

## 远程卷本地缓存池（`/api/cache`）

远程卷开启 `extra.cache` 后，读写经本地缓存池加速（设计 `docs/designs/2026-11-27-remote-cache-volume.md`）。
本节三个端点只服务**运维/诊断**：池与卷的实时用量、`awaiting_upload` 积压原因、以及按卷清空。
鉴权：主 mux `reader`（GET）/`user`（POST），隧道内层 `tunnel`；所有响应经 `internal/httpjson`（R54）。

- `awaiting_upload` = 已落本地、尚未上传远端的**唯一副本**：不可淘汰，只能补传成功或**显式强制清空**；
- 清空默认**拒绝**丢弃 `awaiting_upload`（返回 `409` + 待补传条数）；`force=true` 才连同它一起删——
  这是「写穿时 `RemoteExisted` 保守记 true / 远端后端无 checksum 能力 ⇒ 条目永不收敛」的唯一出口；
- **清空授权**：调用者必须是 **admin** 或该卷在**卷 ACL 中归属调用者**（`volumeAllowedFor`）；
  不满足 ⇒ `403`。**存在性边界（如实标注）**：`404` 表示「该卷未启用缓存或池不可用」；`403`
  只可能出现在「卷已启用缓存但调用者既非归属者也非 admin」⇒ **`403` 透露了「该卷存在且已启用
  缓存」这一事实**（不透露具体内容/统计）。写面分类 `user` 只保证「已认证且非 reader」，
  不足以保护他人卷的 `awaiting_upload` 唯一副本，故 handler 内另有归属校验；集群只读副本由写面
  门禁拒绝清空。
- **已知边界（卷级 ACL，非 per-owner 前缀）**：配置声明的共享卷（ACL 为 deny/零值 = 默认开放）
  上，任何已认证 user 都能通过卷 ACL，从而 force 清空该卷内**他人 owner 前缀**的缓存副本。
  影响面是「他人的缓存副本/待补传副本」，远端源数据不受影响（缓存可重新回源）。需要按 owner
  隔离时请使用 per-owner 用户卷（其 ACL 只放行创建者）。
- **读面无 ACL 过滤**：两个 GET 端点按 `reader` 授权、不按 owner 过滤（池名/卷名/用量对
  reader 可见）；`storages[].root` 已对非 admin 脱敏。

### GET /api/cache/pools

返回各缓存池的用量与条目数（未装配任何池 ⇒ `{"pools": []}`）。

```json
{"can_manage": true,
 "pools": [{"name": "default", "used": 1048576, "capacity": 1073741824,
  "entries": 12, "awaiting_upload": 2, "hits": 941, "misses": 37,
  "storages": [{"index": 0, "root": "/var/cache/sproxy", "used": 1048576,
    "max_bytes": 1073741824, "available": 536870912, "available_known": true,
    "unavailable": false}],
  "volumes": ["mydisk"],
  "config": {"default_action": "nocache", "watermark": 0.9, "reserve_min": 0,
    "max_entry_bytes": 0, "max_bytes": 0, "ttl_verify_seconds": 86400,
    "verify_budget": 0, "policy_rules": 1, "policy_match": ["^s/"], "persisted": "ui"},
  "ops": {"flushes": 3, "access_flushes": 41, "flush_nanos_total": 8123400,
    "flush_nanos_max": 4100200, "snapshot_calls": 6, "snapshot_nanos_max": 1800300,
    "evict_rounds": 5, "evict_entries": 17, "evict_nanos_max": 2044000,
    "verify_rounds": 2, "verify_nanos_max": 1500000}}]}
```

- `disabled` 列出「配置了但装配失败被禁用」的池（`{name, reason}`）：它们**不在 `pools[]` 里**
'
     '  （没有运行时实例），但必须可见 —— 否则运维改了 `cache_pools` 只看到「池不存在」，只能翻可能已
'
     '  轮转的启动日志。典型原因：缓存盘被另一个进程占用（`filelock` 忙）、启动重建失败。
'
     '- `can_manage` 报告当前请求者是否 admin（决定能否 `POST/DELETE /api/cache/pools`、删条目、
  `fs-stat`；UI 据此隐藏管理入口，避免非 admin 填完表单才被 403）；非 admin 时池行的「条目」「文件」「删除」入口**不渲染**（显示「需管理员」），不再出现「按钮可点、接口恒 403」；
- `used` 是池内各盘**记账字节**之和（含在途预留）；`capacity` 只累加固定上限盘
  （动态盘 `max_bytes=0` 按物理可用量选盘，不参与容量合计）；
- `entries` 是完整条目 + 区间窗口部分条目总数；`awaiting_upload` 是其中待补传的条数；
- `hits`/`misses` 是该池**累计**命中/未命中（与 `/metrics` 的
  `sproxy_remote_cache_hits_total`/`misses_total` 同源）；命中率 = `hits/(hits+misses)`，
  Web UI 的缓存池卡片直接由此渲染（2026-12-01 起暴露，此前只能显示「—」）；
- `storages[].available` 仅在 `available_known=true` 时可信（探测失败时保持未知，不伪装 0）；
- `storages[].root` 是服务端物理拓扑，**仅 admin 回显**；其他角色恒为空串（字段保留，形状稳定）；
- `unresolved_reasons` 是未解析条目的**原因分布**（`not_found`/`meta_missing`/
  `too_many_candidates`/`ambiguous`）：只给计数时无法判断是「文件已在远端删除（缓存残留，可清）」、
  「容器 meta 读不到（查卷时空权限）」还是「同层候选超限（加长 `--prefix`）」；
- `volumes` 是引用该池的卷名（声明集合 ∪ 已装饰卷，与删除守卫**同一实现**）——
  删除池会因「仍被引用」返回 `409`，列出引用方后「能不能删 / 删了影响谁」一眼可见；
- `config` 是池的**声明配置回显**（只读，不由 UI 修改）：`default_action`/`watermark`/
  `reserve_min`/`max_entry_bytes`/`ttl_verify_seconds`/`verify_budget`/`policy_rules`+
  `policy_match`；其中 **`persisted` 回答「重启后这个池还在不在」**：`ui` = 由
  `POST /api/cache/pools` 创建、写在 `<storage_root>/meta/cache-pools.ui.yaml`，**重启自动恢复**；
  `yaml` = 配置文件声明（改 `sproxy.yaml` 才生效，且不允许经 API 删除）；`unknown` = 未找到声明。
- `ops` 是性能观测（与 `/metrics` 的 `sproxy_remote_cache_*` 同源，**Web UI 池卡片会渲染成一行诊断文本**）：`flushes`/`access_flushes`
  是主快照与 `accessAt` 侧文件的落盘次数（**纯读只推进后者，不重写主快照**）；
  `flush_nanos_max`/`snapshot_nanos_max` 是单次落盘/全表快照的峰值耗时（`snapshot_calls`
  在正常读写路径上应保持平稳——淘汰/核对候选走不排序的遍历与索引，不做全表快照）；
  `evict_rounds`/`evict_entries`/`evict_nanos_max` 与 `verify_rounds`/`verify_nanos_max`
  是后台淘汰与新鲜度核对的轮次数、累计摘除条数与单轮峰值耗时（纳秒）。

### POST /api/cache/pools

创建缓存池（**admin**）。请求体与 `sproxy.yaml` 的 `cache_pools[]` 同构；未知字段或尾部多余内容 ⇒ 400，
并读完整个 body 以触发 SproxySig 请求体哈希校验。创建成功后立即
`Open → Rebuild → 淘汰 worker` 上线（无需重启），并持久化到
`<storage_root>/meta/cache-pools.ui.yaml`（同名 YAML 声明优先；手工编辑该文件后重启生效）。

```json
{"name": "mydisk-cipher",
 "storages": [{"path": "/var/cache/sproxy", "max_bytes": 536870912}],
 "default_action": "nocache",
 "policy": [{"match": "^s/", "action": "cache", "part": "window"}]}
```

- 校验与 YAML 声明同一条 fail-closed 实现（池名段名合法性/盘路径不得与 `storage_root` 或卷根
  重叠/水位与容量参数/规则语法；负 `ttl_verify_seconds` / 规则负 `ttl_seconds` 同样 **400**，
  不静默按缺省 0 处理）；失败 ⇒ `400` 且**不落盘**；
- 同名池已存在（YAML 或 UI）⇒ `409`；池打开失败（盘被其它进程占用等）⇒ `500` 并回滚
  内存声明与覆盖文件（不会留下「重启才失败」的声明）；
- 成功 ⇒ `{"success":true,"name":"...","overlay_file":"meta/cache-pools.ui.yaml"}`；
- 审计：`cache_pool_create`（成功/拒绝/回滚均记，Detail 只含 storages 数/动作/规则数）。

### DELETE /api/cache/pools/{name}

删除 **UI 创建**的缓存池（**admin**）。`?force=true` 才允许丢弃 `awaiting_upload` 条目（尚未补传
远端的唯一副本）。

- YAML 声明的池 ⇒ `403`（只能改配置文件删除）；
- 仍被卷引用（`extra.cache.pool` 或已装饰卷）⇒ `409`；
- 含 `awaiting_upload` 且未 `force` ⇒ `409`（不删除任何条目）；
- 成功：逐条精确摘除缓存条目 → 停淘汰/核对 worker → 关闭池 → 释放盘锁 →
  **删该池的全部状态产物**（主清单 / `<pool>.d/` 分片目录 / `<pool>.awaiting_upload.json` /
  `<pool>.access.json`）→ 覆盖文件收缩；审计 `cache_pool_delete`。
  只删主清单会留下侧文件 —— **重建同名池**时读到旧 `awaiting_upload.json`，把早已不存在的
  文件当成「待补传唯一副本」，表现为待补传计数虚高、删除守卫永久 409（2026-12-04 生产实测）。

### GET /api/cache/pools/{name}/fs-stat

缓存盘**物理事实自检**（admin；**只读**，不删不修不登记）。

池被禁用（配置存在但装配失败，见 `GET /api/cache/pools` 的 `disabled[]`）⇒ **409**
`{disabled:true, reason}`（不是 404「不存在」，否则会与 `disabled[]` 自相矛盾）；
池名确实不存在 ⇒ 404。

回答「删了缓存之后盘上是否真的干净」：盘上普通文件数 vs 状态库条目数、空目录数、staging 残留。

```json
{"pool": "mydisk-cipher",
 "disks": [{"index": 0, "root": "/home/x/span-cache", "entries": 103, "files": 104,
   "dirs": 21, "empty_dirs": 2, "staging_files": 0, "orphan_files": 1, "walk_errors": 0}],
 "summary": {"entries": 103, "files": 104, "dirs": 21, "empty_dirs": 2,
   "staging_files": 0, "orphan_files": 1}}
```

- `files` **不含**盘根下的内部文件（`.sproxy-cache.lock` 等 `.sproxy-*` 普通文件），也不含符号链接；
- `orphan_files = files - entries`：盘上多余的普通文件。**不要据此自动删除**——可能是历史遗留
  （旧布局迁移失败 / 重建跳过的非法名 / staging 残留），需结合 `cache entries` 与重建日志
  （`skipped_unparsed` / `skipped_invalid`）判断；
- `empty_dirs`：全部空目录数；`anchor_empty_dirs` 是其中**结构锚点**（`<卷名>/`、
  `.sproxy-*/<卷名>/`，设计上永不删除）。**判读「是否收敛」要看 `empty_dirs - anchor_empty_dirs`**
  —— 生产实测收敛后 `empty_dirs=2` 但两者都是锚点，若只看总数会误以为还有残留、反复重启；
- `summary.pruned_dirs` 是**本进程累计自动清理的空目录数**：条目一被删除（淘汰/失效/purge/
  用户删文件/staging 收尾），对应空父目录**当即**逐级删除（无需重启、无需手工清理）；
  该计数用于确认这个自动行为真的发生过；
- `bytes` 是盘上普通文件**总字节**（含 staging，与 `files` 同口径）—— 与 `GET /api/cache/pools`
  的 `used` 对比可发现**记账漂移**（两者应大致相等；差得远说明记账与实际不符）；
- `orphan_files` 是「盘上**多出来**的普通文件数」（`max(0, files - staging_files - entries)`，
  不为负；**staging 残留不算孤儿** —— 它由 `staging_files` 单列，混在一起会让结论需要人工相减）；
  `missing_files` 是「账本有条目但盘上没有文件」的数量（缓存被外部删除/盘部分损坏 ——
  读会 miss 回源自愈，但需可见）；
- `walk_errors > 0` ⇒ 统计不完整（有子树不可读），`files`/`dirs`/`empty_dirs` 都只是**下界**；
  `sclient cache doctor` 此时**不给干净/残留结论**，而是显式声明「统计不完整，勿作定论」。
- **开销 O(盘上文件数)**：只供运维显式调用，不要接进周期巡检；重建中 ⇒ `409`。
- 本端点会回显盘根绝对路径 ⇒ **admin only**。

### GET /api/cache/pools/{name}/entries

列出池内条目（**admin**）。查询参数：`volume`、`state`（`clean|awaiting_upload|unverified`）、
`prefix`、`limit`（默认 50，上限 200）、`offset`；按 `volume,path` 排序。
显式 `limit`/`offset` 非法（非整数 / `limit<=0` / `offset<0`）⇒ `400`，不静默回落默认值。

`state` 是**闭集**：非法值 ⇒ `400` 并在 message 里回显合法值。**不要**静默返回 `total=0`
（2026-12-04 生产实测：那样与「确实没该状态的条目」完全同形，参数拼错会被误判成「缓存是空的」）。
空串 / 不传 = 不过滤。

```json
{"pool": "mydisk-cipher", "total": 2, "offset": 0, "limit": 50,
 "entries": [{"volume": "mydisk", "path": "s/ab/cd/blob", "owner": "alice",
   "size": 262144, "state": "clean", "storage": 0, "access_at": 1794000000,
   "remote_mtime": 1793900000000000000, "window_part": true}]}
```

### GET /api/cache/pools/{name}/entry

查看**单条目的内容片段**（**admin**）。参数：`volume`、`path`（必填），`offset`（默认 0）、
`length`（默认 4 KiB，上限 64 KiB）。返回 hex 与 ASCII 双视图（ASCII 不可打印字节用 `.`）：

```json
{"volume": "mydisk", "path": "s/ab/cd/blob", "size": 262144, "offset": 0, "length": 4,
 "hex": "9f3a01ff", "ascii": "..1.",
 "note": "内容为本地缓存副本的原始字节；密文卷（secretdata）此处即密文，不可直接阅读。"}
```

`offset >= size` ⇒ `200` 且 `length=0`（不报错）；条目不存在 ⇒ `404`；非法 range ⇒ `400`。

### GET /api/cache/pools/{name}/files

**按原始文件聚合**缓存条目（admin）。secretdata 卷的条目是密文 blob；本端点经装配期登记的
`BlobToLogicalResolver` 把它们映射回原始明文文件（**纯算术，不解密**）。查询参数：
`volume`（物理卷）、`prefix`（物理路径前缀）、`limit`（默认 50，上限 200）、`offset`。
显式 `limit`/`offset` 非法（非整数 / `limit<=0` / `offset<0`）⇒ `400`，不静默回落默认值。

```json
{"pool": "mydisk-cipher", "total": 2, "offset": 0, "limit": 50, "files": [
  {"volume": "mydisk", "logical_volume": "baidu",
   "path": "jav/makers/example/EXAMPLE-001/EXAMPLE-001.mp4",
   "size": 199123673, "cached_bytes": 209715200, "coverage_bp": 10000,
   "entries": 12, "unresolved": 0}]}
```

- **分页只投影当前页**：`total` 仍精确（先按过滤条件计数），但只对 `[offset,end)` 构造响应
  对象 —— 内存/分配与页大小相关，与池规模无关（几十万条目的池上翻页不再全量构造）；
- `sort` 控制排序（**默认按 卷 + 路径升序**）：
  `coverage` = 覆盖率升序（最缺的在前；`size<=0` 行排最后）、`size` = 文件大小降序、
  `unresolved` = 未解析条目数降序；未知值退回默认序；排序键相同时回落「卷 + 路径」保证翻页稳定；
- `cached_bytes` / `coverage_bp` 是**并集**口径（与单文件网格 `covered` 逐字节相等）；
- `size_lower_bound: true` 表示 `size` 只是**下界**：无解析器的卷上若只有**满窗**部分条目，
  文件真实长度未知（满窗只能证明「至少到窗口末端」）⇒ `coverage_bp` 是**高估**，按「≥」解读；
  出现**末端窗口**（窗口条目字节数 < 窗口跨度）时文件末端精确可知，不置该字段。

- `coverage_bp` 是覆盖率（万分比）；`entries` 是映射到该文件的物理条目数；
- `unresolved` 是无法映射的条目数（原因见单文件端点；这类条目会以「物理路径自身」为行保留，
  **不静默隐藏**）；
- 非 secretdata 卷（无解析器）：`logical_volume == volume`，按条目路径聚合（窗口条目归入同一文件）。

### GET /api/cache/pools/{name}/file

单文件**分块进度网格**（admin；不是内容视图）。参数：`volume`（物理卷，必填）、`path`
（原始文件路径或物理路径，必填）、`logical_volume`（可选，消歧）、`basis`（单元字节，默认 4 MiB；显式非正整数/溢出 ⇒ 400，不静默回落默认）。

```json
{"volume": "mydisk", "logical_volume": "baidu", "path": "jav/…/EXAMPLE-001.mp4",
 "size": 199123673, "basis": 4194304,
 "grid": {"total": 199123673, "basis": 4194304, "covered": 209715200, "coverage_bp": 10000,
   "cells": [{"index": 0, "offset": 0, "length": 4194304, "filled": 4194304, "state": "done",
     "refs": [{"volume": "mydisk", "path": "s/ab/cd/9f8e…", "offset": 0, "length": 4194304,
       "kind": "window", "state": "clean"}]}],
   "spans": [{"start": 0, "end": 4194304}],
   "truncated": false},
 "unresolved": [{"physical": "s/zz/yy/deadbeef", "reason": "meta_missing"}]}
```

- 单元状态：`done`（整格覆盖）/ `partial`（已完成但未填满，`filled/length` 为填充比例）/
  `pending`（未缓存）/ `active` / `failed` / `skipped` / `unknown`（未解析）；
- 单元上限 8192：超过时服务端**自动放大** `basis`（2× 递增）并置 `truncated=true`；
- **`spans` 是「已缓存逻辑字节区间」的权威口径**（升序、已合并相邻，`[start,end)`）：
  `filled` 只有字节数、**丢失位置**（格中间命中与前缀命中不可区分），而 `refs[].offset` 是
  **物理内偏移**（与逻辑坐标不同坐标系）⇒ 客户端不得用这两者推算已缓存区间。
  服务端不给 `spans` 时客户端只能退化为「格前缀已填 `filled` 字节」的近似；
- `refs` 是物理落点（卷 + 路径 + **物理**区间 + 形态/状态），供 UI 展示「逻辑区间 ↔ 物理位置」；
  **其中的 `offset` 不是逻辑偏移**，不能用来合并「已缓存区间」；
- `unresolved[].reason` ∈ `meta_missing` / `too_many_candidates` / `ambiguous` / `not_found`；
- 文件不在缓存中 ⇒ `404`；缺参数 ⇒ `400`。

- 窗口条目额外带 `window` / `part_off` / `part_end`（窗口号与**blob 内**区间）：
  同一密文 blob 会有多个 4 MiB 窗口条目，只给 `window_part=true` 时它们在列表里完全一样
  （无法判断是否重复/错位）⇒ 运维面必须给区间。

### GET /api/cache/pools/{name}/entries

物理条目列举（**admin**）。参数：`volume`、`state`、`prefix`、`limit`（默认 50、上限 200）、
`offset`、`sort`。

- **分页只投影当前页**：`total` 精确（先按过滤条件计数），但只对 `[offset,end)` 构造响应对象；
- `sort`（**默认按 卷 + 路径升序**）：`access` = 访问时间升序（**最久未访问在前**，即 LRU 尾部、
  最先被淘汰的候选；未记录访问时间的排最前）、`size` = 字节降序、
  `state` = 处置优先级（`awaiting_upload` > `unverified` > `clean`）；未知值退回默认序；
  排序键相同回落「卷 + 路径」保证翻页稳定；
- 窗口条目额外带 `window` / `part_off` / `part_end`（见上）。

### DELETE /api/cache/pools/{name}/entry

删除单条目（**admin**）。参数：`volume`、`path`、可选 `force`。

- **精确匹配**：按 `(volume, path)` 定位（同 owner 同 path 在不同卷的条目互不影响，不误伤同前缀兄弟条目）；
- **先删本地数据文件、最后摘状态记录**：物理删除失败 ⇒ 记录保留并返回错误（可重试），
  不产生无记录的孤儿文件；
- `awaiting_upload` 未 `force` ⇒ `409`（唯一副本）；条目不存在 ⇒ `404`；
- 审计 `cache_entry_delete`（Detail：pool/state/size）。

### GET /api/cache/volumes/{name}

返回单个卷的缓存统计（该卷未启用缓存 / 池不可用 ⇒ `404`，不伪造空结果）。

```json
{"volume": "media", "pool": "default", "entries": 5, "bytes": 10240,
  "states": {"clean": {"entries": 3, "bytes": 6144},
    "awaiting_upload": {"entries": 2, "bytes": 4096},
    "unverified": {"entries": 0, "bytes": 0}},
  "awaiting_upload": {"count": 2, "bytes": 4096,
    "reasons": {"remote_existed": 1, "pending_upload": 1}}}
```

- `reasons` 是**本地可判定**的阻碍原因（按优先级取首个）：
  - `remote_existed`：写穿收口时远端已存在该对象，补传在远端缺失时**不回写**（防复活）；
  - `rebuilt`：条目来自启动重建（来源不可信），同样受幽灵保护约束；
  - `missing_local_hash`：旧快照条目尚无本地内容 hash（下次补传会补算）；
  - `pending_upload`：无阻塞证据，下次补传会尝试上传；
- 「远端后端是否提供 checksum 能力」需远端调用，不在本响应内；长期停留在 `remote_existed`
  且容量吃紧时，确认远端内容后在 **JSON body** 用 `force=true` 调 `POST /api/cache/purge` 显式放弃本地副本。

### POST /api/cache/purge

按卷（可选路径前缀）清空缓存。**变更型**：成功与拒绝均写业务审计 `action=cache_purge`。

```json
{"volume": "media", "path": "alice/user/archive", "force": false}
```

- `volume` 必填；`path` 为空 = 整卷，非空按**路径段边界前缀**匹配：命中该对象本身**及其整棵
  子树**（`a` 命中 `a` 与 `a/b`），但不误伤同级相似名（`a` 不命中 `ab`）；`force` 见下；
- 请求体严格校验：未知字段 / 尾部多余 JSON 或垃圾 / 未读至 EOF 触发 SproxySig bodyValidator
  哈希校验失败 ⇒ `400`（不执行清空、不写 `success` 审计）；
- `force=false` 且命中范围内存在 `awaiting_upload` ⇒ `409`，响应含 `pending`（待补传条数），
  **不删除任何条目**；此时成功响应**不会出现**（请求先被 409 拒绝）；
- `force=true` 才连同 `awaiting_upload` 一起清（**丢弃唯一本地副本**，操作前请确认远端内容正确）。

成功响应（无 `awaiting_upload` 可丢时 `pending=0`）：

```json
{"success": true, "removed": 7, "bytes": 20480, "pending": 0}
```

**部分失败语义**（2026-11-28）：条目摘除（状态库 + 记账）在同一临界区内原子完成；若之后的
**物理文件删除或状态快照落盘**有失败，请求目标已经达成（这些条目不会再被命中/统计）⇒ 仍返回
`200` + `success: true`，并带固定类别告警：

```json
{"success": true, "removed": 7, "bytes": 20480, "pending": 0,
 "warning": "entries_detached_residual_files"}
```

- `warning` 当前只有 `entries_detached_residual_files` 一个取值（表示「已摘除、磁盘/快照有残留」，
  残留由下次启动重建收敛）；审计仍记 `success` 并在 `detail` 附 `warn=` 类别；
- 与之相对，**未执行**（`awaiting_upload` 守卫、池重建中、池已关闭）不会改变任何状态 ⇒ `409`
  （缺参/非法体 `400`、未启用缓存 `404`、其它未执行故障 `500`），审计记 `denied`。

带 `awaiting_upload` 且 `force=true` 的成功响应（`pending` 是**被一并丢弃**的待补传条数）：

```json
{"success": true, "removed": 9, "bytes": 24576, "pending": 2}
```

- `removed` 是本次**原子**清空实际摘除的条目数（完整 + 窗口部分条目）；`bytes` 是这些条目的
  本地字节数。统计、`awaiting_upload` 守卫与摘除在**同一临界区**完成（并发写穿不会造成「检查看不到
  却被删」）；快照之外并发新增的条目不在本次范围；
- `pending` 是本次命中范围内 `awaiting_upload` 的条数：**成功响应仅可能在 `force=true` 时 >0**
  （`force=false` 且有 `awaiting_upload` 时请求已是 409，不会走成功分支）；
- 错误：`400` 缺 `volume`/请求体非法；`403` 非卷归属者且非 admin（仅当卷已启用缓存）；
  `404` 该卷未启用缓存/池不可用；`409` 存在 `awaiting_upload`（body 含 `pending`）或池正在
  重建/已关闭（以上均**未执行**）；`500` 其它未执行的失效失败。已执行但有磁盘/快照残留
  ⇒ `200` + `warning`（见上）。

## 卷运维（move / rebalance / copy / export / import / backup）

以下端点均为写/读卷操作，owner 恒取自请求认证；`from_volume` / `to_volume` 必须在 owner 卷视图内
（否则 `403`，不泄卷存在性）。响应统一形如 `{"success": bool, "message": "…"}`（rebalance/copy
另有结构化字段）。

### POST /api/volumes/move?from_volume=&to_volume=&filename=

跨卷移动同 owner 同 rel 文件（`move` 保留目标、删除源）。

- 认证：主 mux `user`（写子组）/ 隧道内层 `tunnel`
- query 参数：`from_volume`、`to_volume`、`filename`（均必填；缺参 → `400`；`filename` 经
  `ValidateFilePath`）
- 语义：`from==to` = 同卷 no-op 成功（幂等）；跨卷 = 目标侧双账本预留（owner 配额 + 目标卷容量）
  → 流式复制到临时文件 + fsync + 原子 rename → 删源 → 结算；单文件锁与上传共用（同 rel 并发恰一成功）
  - 本地卷→本地卷走路径式原子核心；**含外部/加密/封装卷**时交域侧统一写内核（封装卷不能作 move 目标）
- 错误：`400` 缺参/路径非法/卷未装配/目标卷不支持；`403` 卷不在 owner 视图；`404` 源不存在；
  `409` 目标卷（或视图内其它卷）已存在同 rel / 同文件并发；`507` 配额或容量不足（含目标 meta 配额探测失败）；
  `500` 复制/结算失败
- 审计：`volume_move`（成功含字节数；失败/拒绝也留痕）

### POST /api/volumes/rebalance?from_volume=&to_volume=&max_bytes=

卷再平衡：把 `from` 卷 user 桶文件按大小降序逐文件迁到 `to` 卷，直到 `max_bytes` 用尽或无可迁文件。

- 认证：主 mux `user` / 隧道内层 `tunnel`
- query 参数：`from_volume`、`to_volume`（必填）；`max_bytes`（可选，0/空 = 不限；非整数/负数 → `400`）
- 语义：逐文件复用 move 的原子单文件核心；**单文件失败跳过继续**（尽力而为）；`from==to` = no-op 成功
- 响应：
  ```json
  {"success": true, "message": "卷再平衡完成: 3 个文件、1048576 字节已迁移",
   "moved": 3, "bytes_moved": 1048576, "remaining": 2097152}
  ```
  （`remaining` = 迁移后 `from` 卷容量池 `Usage`；在途进度由 `/metrics` 的
  `sproxy_rebalance_progress{from_volume,to_volume}` 暴露，任务结束后序列消失）
- 错误：`400` 缺参/`max_bytes` 非法/卷未装配；`403` 卷不在 owner 视图；`500` 列举源卷失败
- 审计：`volume_rebalance`（`object` 为 `from→to`）

### POST /api/volumes/copy?from_volume=&to_volume=&filename=

跨卷复制（保留源）。

- 认证：主 mux `user` / 隧道内层 `tunnel`
- query 参数：`from_volume`、`to_volume`、`filename`（必填）；`to`（可选目标路径，缺省 = `filename`）；
  `force=true`（可选，允许覆盖已存在目标）
- 两种形态：
  - **经典跨卷同 rel**（无 `to`/`force`，两侧均本地卷）：双预留 + 流式 + 原子 rename；目标卷已有同 rel
    且 checksum 一致 → `200` 幂等成功（不重复计费），不一致 → `409`（不静默覆盖）
  - **通用复制**（目标路径不同 / `force` / 任一侧外部卷）：交 `files.Service.CopyFile` 统一写内核
    （外部卷→本地卷重新加密；同卷 + 卷支持 blob 直拷时不重新加解密）
- 响应：`{"success": true, "message": "…", "checksum": "…", "size": 1048576}`（幂等命中另带
  `"idempotent": true`）
- 错误：`400` 缺参/路径非法/卷未装配；`403` 卷不在 owner 视图；`404` 源不存在；`409` 目标已存在；
  `507` 配额/容量不足；`500` 读写失败

### GET /api/volumes/export?volume=&strict=true

卷备份导出：流式 `application/x-tar` 响应，逐文件写 `user/<rel>` 条目，末尾附 `manifest.json`。

- 认证：主 mux `reader`（只读子组）/ 隧道内层 `tunnel`
- query 参数：`volume`（可选；**缺省 = owner 可访问的全部卷合并导出**，显式指定则只导该卷）；
  `strict=true`（可选，导出中源文件被并发修改/删除时中止流，缺省宽松：该条目记 warning 继续）
- 响应头：`Content-Type: application/x-tar`、`Content-Disposition: attachment; filename="volume-<卷>-<unix>.tar"`
- `manifest.json`：`{"volume": "main", "files": [{"path": "user/dir/a.txt", "size": 123,
  "mtime": 1750000000000000000, "checksum": "…", "ledger": "…"}], "warnings": ["…"]}`
  （`checksum` = 流式写入 tar 时同步计算（与实际写入字节一致，不二次重读源文件）；`ledger` = 台账登记值，供交叉校验）
- 错误：枚举失败 → `500` `{"success": false, "message": "读取卷文件失败"}`（JSON，在写 tar 头之前）；
  非 strict 下单条目**打开/stat 失败**仅记入 `warnings` 并继续；一旦 tar 条目已开始写内容后失败
  （短读/读错/取消）拖流已损坏 ⇒ 中止导出（不再写后续条目/manifest，不返回残缺成功归档）

### GET /api/volumes/{name}/trace?path=&disk=

**真实存储审查（正向）**：返回逻辑路径在真实存储上的完整落点。仅支持实现了
`volume.StorageInspector` 的卷（当前为 secretdata）；其它卷返回 `501`。

- 认证：主 mux `reader`（只读子组）/ 隧道内层 `tunnel`
- query 参数：`depth`（可选，默认 1 = 单节点；最大 `3`（`MaxTreeDepth`），超出按上限处理；`depth≥2`
  时返回 `children` 子树，节点总数上限 `200`（`MaxTreeNodes`），超出截断并附 `truncated` 异常；
  **子项按索引展开，不做逐节点磁盘探测**——`disk=1` 的核验语义只作用于根节点）；`path`（**用户视角路径**，服务端按卷键空间映射为 `<owner>/user/<path>`；空 = 卷根，不映射；
  封装/加密卷的内部索引键含 owner/bucket 前缀，调用方无需也不应自行拼接）；`disk=1`（可选，默认 0 = 只读索引）
- `mode` 三态：`index`（默认）/ `disk`（`disk=1`）/ **`uploading`**（该路径正在本进程上传：meta 未提交，
  `upload` 字段给出进度；**不是 404**）
- 5s 短时缓存按 `(owner, 卷名, path, mode, depth)` 隔离（同名用户卷跨 owner 不共享缓存条目）
- 响应 `{"trace": {...}}`（`schema_version=1`）：
  ```json
  {"trace": {
    "schema_version": 1, "mode": "index", "rel": "photos/a.jpg", "kind": "file",
    "size": 12900000, "mtime": 1730000000000000000,
    "containers": [{"real_path": "k3f9a", "logical_dir": ""},
                   {"real_path": "k3f9a/8xQ", "logical_dir": "alice/user/photos"}],
    "meta": {"real_path": "k3f9a/8xQ/7xQ...z...", "bytes": 1572864},
    "chunks": [{"index": 0, "blob": {"real_path": "k3f9a/8xQ.../9ab...", "bytes": 4194304, "plain": 4194304}, "blocklets": 1}],
    "parity": {"real_path": "k3f9a/8xQ.../f5d...", "bytes": 4194304},
    "dedup": {"container": "pool", "refs": 3},
    "anomalies": []
  }}
  ```
- `containers` 是容器链（卷根 → 叶）：每层 `real_path` 是**真实随机容器名**，`logical_dir` 是它对应的
  逻辑目录（审计时把「盘上的随机目录」与「用户认识的目录」对上）
- `children`（仅 `depth≥2`）：与根同构的子树节点（含 `mode=uploading` 的在途子项）。
  **子项是纯索引视图**（零后端调用）：子目录不含 `meta` blob 名（定位它需要额外一次 ListDir），
  以 `containers[].dir_id` 标识归属
- 上传中响应示例：`{"trace":{"mode":"uploading","rel":"photos/a.mp4","size":981635072,
  "upload":{"rel":"photos/a.mp4","container":"k3f9a/8xQ","total":981635072,"committed":412000000,
  "chunks":6,"started_at":1730000000000000000}}}`
- `disk=1` 时每个 `blob` 追加 `on_disk`/`disk_bytes`，并输出差异码（见下）
- 错误：`404` 卷不存在 / 逻辑路径不存在；`501` 该卷不支持审查；`403` **路径越出卷根**

### GET /api/volumes/{name}/explain?real=&disk=

**真实存储审查（反向）**：解释卷根相对真实路径（容器目录或单个 blob）的用途与逻辑归属。

- 认证：主 mux `reader`（只读子组）/ 隧道内层 `tunnel`
- query 参数：`real`（必填，卷根相对；绝对路径/`..` 一律 `403`）；`disk=1`（可选）
- 响应 `{"explain": {...}}`：`kind` ∈ `container|dir_meta|file_meta|chunk|parity|unknown`；
  `owner`（逻辑归属，分块带 `chunk_index`、parity 带 `parity:true`）、`container`（逻辑目录/dir_id，
  为**卷键空间**路径，如 `<owner>/user/jav/...`）、`evidence`（判定依据）、
  `entries`（容器内逐条用途；`kind=container` 表示**子容器目录**并带 `container` 归属）、`anomalies`
- `real` 是**封装卷区域相对的真实路径**（容器链），不是用户逻辑路径；两种路径空间不可混用
- 路径不存在 ⇒ `200` + `kind:"unknown"` + `not_found` 异常（审查工具需解释「为什么这里空」，不是 404）
- 差异码（稳定契约）：`blob_missing` / `blob_orphan` / `size_mismatch` / `meta_unreadable` /
  `container_not_indexed` / `parent_unresolved` / `dir_meta_ambiguous` / `not_found` / `truncated` / `dedup_shared`
- `upload_in_progress`：该 blob 属于**本进程在途上传**（meta 尚未提交）⇒ `kind=upload_in_progress`，
  `owner` 指向上传目标 rel；**不是孤儿**（GC 在有在途写时本就不运行）。跨进程/跨实例不可见。
- `probe_failed`（仅 `disk=1`）：探测 blob 时 IO 失败 ⇒ **存在性/大小未知**，与 `blob_missing`
  （明确不存在）区分，避免误判为数据丢失。
- `kind` 完整取值：`container` / `dir_meta` / `file_meta` / `chunk` / `parity` / **`upload_in_progress`** / `unknown`。
- **权限边界**：接口只要求「对该卷有访问权」（路由类 `reader`）。`explain` 暴露的是**存储键空间**
  的目录名与 blob 归属（容器名为随机 5–30 字符，无法通过文件 API 枚举）；多 owner 共享卷的运维
  方本就能读全部数据，故不额外做 per-owner 过滤——若将来出现「共享卷 + 互不可见」需求，需在
  装配层注入 owner 范围后再开放本接口。
- **注意**：差异码是**只读审计结论**，不是删除建议。`blob_orphan` 仅表示「索引无引用」，
  实际回收由 GC 的 re-confirm 流程决定（crash 窗口内可能仍被使用）。

### POST /api/volumes/import?volume=&overwrite=true

卷备份导入：请求体 = `application/x-tar` 流（与 export 产物同构）。

- 认证：主 mux `user` / 隧道内层 `tunnel`
- query 参数：`volume`（可选；缺省 = 默认卷）；`overwrite=true`（可选，允许覆盖同名文件；缺省跳过）
- `overwrite=true` 覆盖校验和不一致的同名文件时，经领域删除先释放旧配额/清理 sidecar/台账再写新内容（不得直接删裸文件导致配额泄漏/陈旧 meta）。
- 导入恢复文件 mtime：优先 manifest 的 `mtime`（UnixNano），无 manifest 条目时回落 tar 条目 header ModTime。
- 语义：先扫描收集 `manifest.json` 与文件条目（普通条目流式暂存到临时目录，不整批驻留内存；导入结束清理）→ 逐条校验路径（**必须位于 `user/` 下**，缺前缀/`user/` 无文件名/含 `..` 父段/`ValidateFilePath` 失败均跳过并记入 errors）→ 配额 Reserve →
  同名存在且未 `overwrite` → 跳过 → 经统一写路径落盘并登记 checksum 台账 → 有 manifest 时校验 checksum 与 size（任一不符 → 该条失败跳过）
- 显式 `volume` 不存在或无权 ⇒ **403**（与导出同 ACL 口径；在读取/暂存请求体之前拒绝，不 spool tar）。
- 单条目上限 1 GiB：扫描阶段超过上限直接记入 `errors` 并跳过（不静默截断数据）；其中
  `manifest.json` 因解析前整段读入内存，独立上限 **64 MiB**（超过拒收不读取）。
- **畸形/不可读 `manifest.json`（存在但解析或读取失败，如超 64 MiB / 截断）⇒ fail-closed**：不写入任何文件（`success:false`、`imported:0`、`failed` 计入失败条目，`errors` 含 manifest 解析失败原因与逐条拒绝记录；审计 `result=error`），不得静默降级为「无清单」跳过校验。
- 响应：
  ```json
  {"success": true, "message": "导入完成", "imported": 2, "skipped": 1, "failed": 0,
   "errors": ["dir/b.txt: checksum 不符"]}
  ```
  （`skipped` = 已存在未覆盖 / 配额不足 / 路径非法 / checksum 不符；单 tar 条目上限 1 GiB）
- 错误：tar 损坏在扫描阶段记入 `errors` 并继续处理已收集条目；响应恒 `200`（部分失败显式化）

### POST /api/backup

卷备份到配置卷（源=本地卷 user 桶，目标=本地卷或外部卷的写面；增量语义由 manifest 比对 size+mtime）。

- 认证：主 mux `auth`（SproxySig / APIKey）/ 隧道内层 `tunnel`
- 请求体（≤ 1 MiB）：
  ```json
  {"target": "backup-vol", "source": "main", "verify": true, "concurrent": 4, "exclude": ["*.tmp"]}
  ```
  - `target`（必填）：目标卷名（ACL 校验；外部卷走其写面）；`source`（可选，空 = 默认卷）
  - `verify`：传输后对目标 `Stat` 校验 size；`concurrent`：并发文件数（≤0 = 引擎默认 4）；
    `exclude`：`path.Match` glob 排除（非法 glob ⇒ 400，不再静默忽略）
  - 请求体严格校验：未知字段 / 尾随多余 JSON ⇒ 400
- 增量语义：manifest（size+mtime）命中后仍 `Stat` 复核目标存在且 size 一致才跳过；目标被删除/截断会重新传输（不因陈旧 manifest 永久漏备份）。
- 目标配额（加密本地卷按物理密文口径记账）：覆盖写只按**净增量**（新物理大小 − 旧物理大小）预留，缩小覆盖释放差额；配额恰好用满时同大小/更小文件覆盖不会被误拒，增长超过余量仍拒绝且不改动既有内容；传给底层写面的 size 仍为源文件逻辑长度。
- manifest 原子写使用唯一临时键（并发备份同一目标不会互相覆盖/误删临时文件）；写/替换失败清理临时文件（清理失败只 Warn，不覆盖主错误）。
- 响应（部分失败也 `200`）：
  ```json
  {"files": 10, "bytes": 10485760, "skipped": 2, "failed": 0, "errors": ["dir/a.txt: …"],
   "truncated": false}
  ```
- 错误：`400` 请求体解析失败 / `target` 为空 / 源与目标同卷（自备份） / 源卷根不可用；
  `403` 源或目标卷不在 owner 视图；`502` 远端写面不可达；`500` 备份执行失败
- 审计：`backup`（`failed>0` 或 `truncated` ⇒ `result=error`）

## 用户卷（per-owner 用户自有卷）

用户自有卷是每个 sproxy 用户独立管理的网盘盘（仅外部类型：`baidupcs` 等已注册 backend）。
存储位置：`<storage_root>/<owner>/meta/volume/<name>.json`（原子写，重启扫描恢复）。
寻址：同步任务 `remote.volume` 填用户卷名，任务 owner 必须匹配卷 owner（跨用户 404 防枚举）。

### POST /api/volumes/user

创建用户卷。请求体（JSON）：

```json
{"name": "my-disk-1", "type": "baidupcs", "capacity": 0, "unlimited": false, "extra": {"bduss": "...", "baidu_root": "/disk1"}}
```

```json
{"name": "my-webdav", "type": "webdav", "capacity": 0, "extra": {"url": "https://nextcloud.example.com/remote.php/webdav", "username": "alice", "password": "..."}}
```

- `type` 须服务端已注册 backend（未注册 → 400）；`extra` 为类型特有配置（baidupcs 支持
  `bduss`/`baidu_root`/`binary_path`/`local_root`；webdav 支持 `url`（必填 http(s) 根）、
  `username`+`password`（Basic）或 `token`（Bearer，优先））
- 请求体严格解析（≤ 1 MiB）：未知字段 / 尾部多余 JSON 或垃圾 / 读至 EOF 触发 SproxySig bodyValidator
  哈希校验失败 ⇒ `400`（不创建卷、不落容量状态）
- `capacity` 独立卷容量（不计 owner 配额）。**语义（F6）**：
  - `capacity > 0`：显式声明上限（可改大/改小；改小会把已用钳到新上限）；
  - `capacity == 0` 且 `unlimited != true`：**继承同名卷已持久化的上限**。删除用户卷时刻意保留
    计数快照（远端已写入的字节仍在，本系统不删远端内容），若不继承，`delete + recreate` 写
    `capacity:0` 即把上限变「不限」——该绕过已被堵住；
  - `capacity == 0` 且 `"unlimited": true`：**显式不限**（0）；
  - `capacity < 0` 或 `unlimited=true` 同时给正数 `capacity` ⇒ **400**（不静默当作不限/上限）。
- 生效上限在**创建期即落盘**（计数快照 + 卷元数据）并回填**运行时卷描述**（`/api/volumes` 与 `/api/volumes/user` 显示同一上限），重启 restore 后保持一致；**创建失败**（重名/存储/注册失败）不落容量状态文件，不污染同名后续创建（`capacity:0` 不会继承失败请求的上限/基线）
- 认证：SproxySig / api_keys（owner 从请求派生）；**用户维度命名空间**：同 owner 重名 → 409，与全局配置卷同名 → 409（保留名），不同 owner 可各自创建同名用户卷且互不可见（路径/列表/读写按 `(owner, volume)` 隔离）
- 响应：`{"success": true}`
- **异步形态（`?async=true`，2026-12-26）**：远程加密卷（secretdata）首次注册/无快照时需扫描全部容器与 meta，可达数分钟。`POST /api/volumes/user?async=true` 立即返回 **202** 并启动后台作业（同 `(owner, name)` 单飞；重复请求复用同一任务）；**扫描成功后卷才落盘并进入卷集**（扫描期间 `GET /api/volumes/user` 不列出该卷，读面不会看到不完整视图）；失败不创建卷。
  - 202 响应体：`{success:true, name, running, message, status_code?, error?, started_at?, ended_at?}`；`running=true` 时前端应轮询状态端点。
  - 同步创建/异步建卷的 secretdata 卷：扫描中断后可基于 `.scan` 断点续扫（与 `pkg/audit` WAL 作用域配合）；
    启动时持久化用户卷的后台恢复也使用同一机制（`GET /api/volumes/user` 显示 `state=scanning`）。
  - 后台创建进行中：同名的同步创建（无 `async=true`）以及 `DELETE /api/volumes/user` 均返回 **409**（防重复扫描/删除后突然出现）。
  - 默认不传 `async=true` 保持原同步语义（200 + 立即完成，零回归）。

### GET /api/volumes/user/status

查询本 owner 的异步用户卷创建任务状态（与 `POST /api/volumes/user?async=true` 配对）。

- query：`name=<卷名>`（必填；缺/非法卷名 → 400）。
- owner 从认证派生：查询其它 owner 的同名任务只会得到「无任务」，不泄露任务存在性。
- 响应（HTTP 200）：

```json
{"success": true, "name": "my-enc", "running": true, "message": "正在后台创建用户卷（扫描中）: my-enc"}
```

- `running=false` 且失败：带 `error`（失败原因）与 `status_code`（同步路径本会返回的 HTTP 状态码，如 400）；此卷未创建，可重新发起 `POST /api/volumes/user?async=true` 重试。
- `running=false` 且成功：`message` 为创建成功文案（`status_code=200`）；卷已可在 `GET /api/volumes/user` 查到。
- 无任务时：若 store 已有该卷则 `message` 提示已存在；否则提示未找到任务。

### GET /api/volumes/user

列出当前 owner 的用户自有卷（按认证过滤，只返回自己的；`extra` 递归脱敏凭据键，含嵌套对象/数组，
键名大小写/分隔符/驼峰写法（如 `privateKey`、`accessKey`）同样剔除；内部持久化字段 `extra_enc`
（凭据密文信封）不回显）。

每条带**运行时装配状态**：`state` ∈ {`active`, `scanning`, `disabled`}（状态按 `(owner, 卷名)` 隔离；删除/重建成功会清除旧状态残留）；`disabled` 表示记录存在但本次启动装配
失败，`reason` 给出原因（如源路径与其它封装卷冲突）；`scanning` 表示重启后的后台扫描恢复进行中
（2026-12-27：远程加密卷首次/中断扫描不阻塞服务启动；扫描完成前数据面 fail-closed，HTTP 写/读请求不得访问该卷，
完成后自动转 `active`，失败先转 `disabled` 并在记录仍存在时立即后台退避重试（30s→10m，不等待其它慢卷；重试中回 `scanning`，
成功后 `active`；记录被删除则停止不复活））。

> 为什么必须有（2026-12-05 生产实测）：卷 `vault` 声明 `target: mydisk/s`，与 YAML 卷 `baidu` 争同一源目录
> ⇒ 恢复流程只打一条启动 WARN 就跳过，而本端点仍把它列出来 ⇒ 运维看到「卷存在」却读不到数据，
> 且日志可能已轮转。

```json
{"volumes": [{"name": "my-disk-1", "type": "baidupcs", "capacity": 0, "extra": {...},
  "state": "active"},
 {"name": "vault", "type": "secretdata", "extra": {"target": "mydisk/s"},
  "state": "disabled", "reason": "封装卷装配失败：同一源路径被多个封装卷声明"}]}
```

### DELETE /api/volumes/user?name=<name>

删除用户卷。

- owner 校验：跨 owner 404（防枚举）；被**活跃同步任务引用**（pending/syncing/retrying）→ 409
- 删除成功同步清理该卷缓存事实/条目与**运行期缓存池绑定**（不残留绑定阻塞删池／同名重建继承旧池）
- 响应：`{"success": true}`

### Web UI

卷面板（`/ui/v2/` → 卷 tab）内置「我的用户卷」区：创建表单（卷名 / 类型下拉 / 容量 / extra JSON）
+ 列表（卷名/类型/容量 + 删除按钮）。创建走异步入口（`POST /api/volumes/user?async=true`）：
扫描期间在列表显示「扫描中…」临时行并轮询 `GET /api/volumes/user/status`，完成后自动刷新为正式行；
失败在列表区横幅提示原因。删除前确认；被活跃同步任务引用时 409 提示先取消任务。
类型下拉经 `GET /api/backends` 动态填充（未来任何新 backend 自动出现，无需改前端）。

## 文件同步（sync /api/sync/tasks）

服务端文件同步任务 API（需配置 `sync.max_concurrent` 或 `sync_remotes`，否则 400 `sync not configured`）。

### POST /api/sync/tasks

创建并启动同步任务。请求体 JSON（对齐 `syncmgr.CreateRequest`）：

```json
{"direction": "push", "remote": "r1", "src": "", "dst": "", "recursive": true,
 "conflict_policy": "skip", "delete_policy": "skip", "sync_empty_dirs": false, "follow_symlinks": false}
```

```json
{"direction": "push", "remotes": ["r1", "r2"], "src": "", "dst": ""}
```

- `direction`：`push`（本地→远程）/ `pull`（远程→本地）/ `both`（双向：一次任务内先 push 再 pull，两端一致）
- `remote`：`sync_remotes` 配置的远程节点名（与 `remotes` 二选一；未配置/缺凭据 → 400 fail-closed）
- `remotes`：**多节点扇出**（roadmap 4.3 P2）——一次提交创建多个 remote 子任务，逐节点独立执行/独立失败（单目标失败不阻塞其它）；响应为父任务（聚合视图）
- `conflict_policy`：`skip`（默认）| `overwrite` | `lww` | `conflict_rename`
- `delete_policy`：`skip`（默认，源删除不传播，零回归）| `propagate`（源端删除经一次任务反映到目标，幂等）
- `src`/`dst`：FS 根相对路径（默认 `""` = 整个根）；`include`/`exclude`：glob 过滤器
- 请求体严格解析（≤ 1 MiB）：未知字段 / 尾部多余 JSON 或垃圾 / 读至 EOF 触发 SproxySig bodyValidator
  哈希校验失败 ⇒ `400`（不创建任务）；`owner` 字段兼容放行但一律忽略（服务端以请求认证 actor 覆盖）
- `owner` 由请求认证派生（客户端不可伪造；回环无认证兜底 actor 空且非 admin ⇒ `anonymous`，
  仅 admin 角色或无 Principal 旧直调保留空 owner 全量）；201（新建）/ 200（去重复用活跃任务）
- 响应：SyncTask JSON（含 `id`/`direction`/`status`/`files_total`/`files_done`/`bytes_total`/`bytes_done`/`files_deleted`/`results` 等）

### GET /api/sync/tasks

列出当前 owner 的同步任务元信息（`{success, tasks: [SyncTaskMeta]}`；含 `files_deleted` 删除传播计数）。
认证用户只看本租户；回环无认证兜底按 `anonymous` 隔离；仅 admin 角色（或无 Principal 旧直调）可看全量。

### GET /api/sync/tasks/{id}

查询单个任务详情（含逐文件 `results`）。跨 owner 404。
**扇出父任务**（`remotes` 创建）返回聚合视图 `FanoutSummary`：`{parent_id, direction, total, completed, failed, pending, children:[{remote,status,error}]}`——每 remote 子任务状态一目了然。

### POST /api/sync/tasks/{id}/retry

对任务的失败文件发起单文件重试（roadmap 4.3 P1「失败可重试单个文件」）。请求体 JSON：

```json
{"files": ["dir/a.txt", "b.txt"]}
```

- `files`：要重试的失败文件路径列表；`[]`/缺省 = 重试任务 Results 中全部失败
  （`error`/`verify_failed`）文件
- 请求体严格解析（≤ 1 MiB）：未知字段 / 尾部多余 JSON 或垃圾 / EOF 哈希校验失败 ⇒ `400`（不触发重试）
- 语义：服务端构造重试子任务（方向/remote/src/dst 与源任务一致，Include 精确限定失败文件），
  复用同步引擎单文件路径重新执行——**不重跑整个任务**（原任务状态不变）；重试结果回写
  原任务 Results 对应条目
- 幂等：指定了非失败/不存在的文件 → 跳过（不进重试）
- 响应：`{retried: [{path, action, error}], skipped: [path...]}`（`retried` 是重试后的
  逐文件动作：updated/created/verify_failed/error）
- 跨 owner 404（防枚举）

### POST /api/sync/tasks/{id}/cancel

取消进行中任务（pending/syncing/retrying）。跨 owner 404。

### DELETE /api/sync/tasks/{id}

删除任务（终态清理）。跨 owner 404。

## 同步冲突（sync conflicts）

三方合并（merge3）产生的冲突索引（未装配冲突索引 → 响应 `400` `sync conflicts not configured`）。
所有端点：主 mux `auth` / 隧道内层 `tunnel`；`ActorFrom(ctx)` 作为 owner 边界。

### GET /api/sync/conflicts

列出当前 owner 的**未解决**冲突（时间升序）。

- 响应：`{"success": true, "conflicts": [ConflictItem…]}`
- `ConflictItem` 字段：`id`、`path`（同步相对路径）、`hunk_count`、`base_sha` / `ours_sha` / `theirs_sha`、
  `ours` / `theirs`（行快照）、`ts`（毫秒时间戳）；已解决条目不在列表出现

### GET /api/sync/conflicts/{id}

单条冲突详情（包含已 `resolved` 的历史条目）。

- 响应：`ConflictItem`（另带 `resolved` / `resolve_at`）
- 错误：`404` `{"error": "conflict not found"}`；未装配 `400`

### POST /api/sync/conflicts/{id}/resolve

解决冲突并把结果写回冲突文件路径（替换带冲突标记的文件）。

- 请求体：`{"choice": "ours|theirs|manual", "content": "…"}`（≤ 1 MiB；严格解析：未知字段 /
  尾部多余 JSON 或垃圾 / 读至 EOF 触发 SproxySig bodyValidator 哈希校验失败 ⇒ `400`，不标记 resolved）
  - `ours` / `theirs`：取对应侧快照写回；`manual`：必须显式提供 `content`
- 写回目标：**请求者 owner** 的租户 `user` 桶（经租户 `Root` 的 `WriteUserVisible` 落盘；
  加密卷透明加密写密文，不得写到 anonymous 或裸写明文）；sidecar 重建同 owner
- 响应：`{"success": true, "path": "dir/a.txt"}`
- 错误：`400` 请求体非法 / `choice` 不支持 / `manual` 缺 content / 取快照失败；`404` id 不存在；
  `500` 写回文件失败（文案含原因）
- 副作用：条目标记 `resolved`（不再出现在列表）；重建目标文件 sidecar；审计 `sync_conflict_resolve`
  （detail `choice=<choice> id=<id>`）

## secrets 卷管理（/api/secrets）

per-owner 默认 secrets 卷的管理面（存储：`<storage_root>/<owner>/meta/secrets/<name>`，租户首次使用自动派生）。
服务端只做「校验 + 落盘」，**不参与口令/密钥派生**，原始口令永不传输到本层。

- 认证：主 mux 写面 `user` / 读面 `reader`（SproxySig）；隧道内层 `tunnel`
- 失败形态：请求者租户不可用 → 纯文本 `503` `secrets 卷不可用（请求者租户未装配存储根）`
  （非 JSON）；内部 IO 失败 → `500`。审计动作：`secret_create` / `secret_export` / `secret_delete`

### POST /api/secrets

创建（追加/覆盖）一个 secret。请求体（≤ 1 MiB）：

```json
{"name": "main-key", "mode": "random", "value": "", "origin": "random"}
```

- `name`：secret 名（trim 后使用；非法名/路径穿越 → `400`）
- `mode`：`random`（缺省；服务端 `crypto/rand` 生成 32B→hex）| `import` / `passphrase`
  （客户端传 `value`，服务端校验 64 位 hex 后落盘）
- `origin`：来源标注（信息性，不影响落盘内容）
- 请求体严格解析：未知字段 / 尾部多余 JSON 或垃圾 / 读至 EOF 触发 SproxySig bodyValidator
  哈希校验失败 ⇒ `400`，不创建/覆盖 secret
- 响应：`{"name": "main-key", "value": "…", "origin": "random", "message": "ok"}`
  （`value` **仅 random 模式返回**，供创建后立即备份；import/passphrase 不回显）
- 错误：`400` 请求体解析失败 / 未知 mode / 非法名或非法 value；`500` 落盘失败

### GET /api/secrets

列出 owner 默认 secrets 卷内全部 secret 名（排序）。

- 响应：`{"secrets": ["main-key", "other"]}`
- 错误：`500` 列举失败

### GET /api/secrets/{name}

导出 secret 内容（**明文 hex 文本**，供备份/迁移；安全敏感，恒记审计）。

- 响应：`{"name": "main-key", "value": "<hex>", "origin": "export"}`
- 错误：`400` 非法名；`404` 不存在（fail-closed）；`500` 读取失败

### DELETE /api/secrets/{name}

删除 secret（不存在 → `404`，不静默 no-op）。

- 响应：`{"name": "main-key", "deleted": "true"}`
- 错误：`400` 非法名；`404` 不存在；`500` 删除失败

## 卷后端类型（GET /api/backends）

### GET /api/backends

返回服务端已注册的卷后端类型 + 每类型的建卷表单 schema（动态，随 `RegisterBackend` 注册变化）。

```json
{"backends": [{"type": "s3", "category": "linked", "label": "",
  "fields": [{"key": "endpoint", "label": "S3 服务地址", "label_en": "S3 endpoint", "type": "text", "required": true}]}]}
```

- `category` ∈ `linked`（外部后端）/ `wrapper`（封装/密钥类，如 `secrets`/`secretdata`/`egress`）/
  `mt-local`（本地）；`fields[].type` ∈ `text` / `volume-select` / `enum` / `bool` / `number`；
  `options` 仅 `enum` 有值；`required=true` 的键必填。未实现 `SchemaProvider` 的后端 `fields` 为空数组
  （前端只填卷名）
- `fields[].label_en`（可选）：英文界面展示用的字段标签；缺省回落 `label`。前端按当前语言选择
  （v2 `labelFor` / v1 `formFieldHtml`），因此英文界面不会残留中文 schema 标签
- 供 Web UI 类型下拉 / sclient 提示已注册类型
- 新增外部后端 = 新 backend 包 `RegisterBackend(type, factory)` 注册，前端自动感知
  - `s3`：`endpoint`/`bucket`/`access_key`/`secret_key`（必填），`region`/`use_ssl`/`local_root`（可选）；大文件分片上传（roadmap 3.3 P1）：`multipart_threshold`（分片阈值，默认 64MiB）、`multipart_part_size`（分片大小，默认 16MiB，minio 5MiB 下限钳制）、`upload_retries`（失败重试次数，默认 3）
  - `sftp`：`url`（`sftp://user@host[:port][/root-path]`，必填）+ `private_key` 或 `password`（二选一），`root`（远端根，可选）
  - `ftp`：`url`（`ftp://user@host[:port][/root-path]`，必填，scheme 必须 `ftp`）+ `password`（必填），`root`（远端根，可选）；仅被动模式（PASV），无 FTPS/EPSV

### POST /api/backends/{type}/presign

预签名直传 URL 签发（服务端持凭据代签）。

> **卷上默认禁（2026-10-18，#44① (b)）**：`method=PUT` 且目标命中**已配置卷**时，服务端
> **默认拒绝（403）** —— PUT 由客户端直传对象存储，服务端**看不到那次写**；`presign/complete`
> 只是事后登记 ⇒ 客户端可 PUT 后不调 complete，在卷内留下**未记账对象**（owner 配额永不收敛）。
> 需在该卷配置显式开启 `extra.allow_presign: true` 才放行（默认禁 + 按卷豁免）。
> `method=GET`（读）不受限；无已配置卷的裸后端不受影响。

服务端持凭据为客户端签发对象存储直传 URL（当前 `s3`），客户端 PUT 后经登记端点确认。

query 参数：`path`（卷内相对路径，必填）、`method`（`PUT`/`GET`，必填）、`expires`（正整数秒，可选）。

- **路径 owner 收敛（硬性）**：`path` 由服务端重绑到**调用者**的键空间——
  裸相对路径（`dir/a.txt`）与 `user/dir/a.txt` 均归一为 `<owner>/user/dir/a.txt`；
  已带 `<owner>/…` 前缀时 owner 必须等于调用者。**越权（他人 owner 前缀 / 非 `user` 桶 /
  `meta` 功能桶）→ 403**。这样对象落点与文件 API 一致（此前落裸 key、文件 API 不可见）。
- 响应 `{"url": "…"}`；未注册类型 → 404；后端不支持预签名 → 405；`method`/`expires` 非法 → 400。

### POST /api/backends/{type}/presign/complete

可选请求头：`X-File-Meta-Extra`（随登记写入 FileMeta.Extra）、`X-File-MTime`
（UnixNano，写入 FileMeta.MTime）。外部卷按客户端声明的 size+整文件 sha256 生成单块
FileMeta；secretdata 等无法用明文 hash 生成卷内 meta 的后端不支持直传登记。

预签名直传完成后的登记（服务端校验对象存在 + 记账）。

> **登记是义务，不是可选**：complete 经**统一写内核**（`ContentPresent` 模式）完成存在性/size
> 校验（fail-closed）+ **双账本结算**（owner 配额 + 卷容量池）+ 元数据/台账 —— 与普通上传同一套
> 记账原语。客户端须声明 `size` 与 `sha256`（服务端无法在直传后廉价读取对象内容）；缺任一 ⇒ 400。

客户端直传完成后**登记**：服务端按上述同一 owner 收敛路径校验对象存在且大小与声明一致，并经
**统一写内核**（内容已在位模式）完成登记。

query 参数：`path`（必填）、**`size`**（直传对象字节数，非负整数，必填）、**`sha256`**
（整文件 SHA-256，64 位十六进制，必填）。

- **记账（2026-10-14 P0 收口）**：登记走与上传**同一套**双账本原语（owner Scope + 卷容量池
  预留→结算）并写 checksum 台账（本地卷另写完整性 sidecar、更新搜索索引、发布 upload 事件）。
  ⇒ 直传对象与上传对象在容量/配额/元数据上**同口径**，不再有旁路。
- 错误：缺 `size`/`sha256` 或格式非法 → **400**；对象不存在 → **404**；**大小与声明不符 → 409**
  （fail-closed，宁可拒绝也不记错账）；配额/容量不足 → 403/507；越权路径 → 403；未注册类型 → 404。
- **已知边界（明示）**：直传内容不经服务端 ⇒ ① 服务端**不重算** `sha256`（重算需完整下载对象），
  只记录客户端声明值；② 账本按**新对象**记账（`prev=0`）——若同路径此前已经内核写入并记账，
  本次会重复计一次（容量池由周期对账收敛，owner 配额侧偏高）。**覆盖既有文件请走上传 API**
  （同一套记账原语，按差分结算）。设计残余见 `docs/archive/2026-10-10-trusted-volume.md` §8。

## 审计（audit /api/audit）

审计日志查看与导出（敏感运维面，主 mux 需 SproxySig/APIKey 认证；隧道内层裸注册，隧道加密即认证）。

> **访问模型（重要）**：审计读面是**全系统视图**，因此**仅管理员可读**
> （主体自身 `Role == "admin"` 优先，其次按 AK 查角色环；未认证/非管理员一律 `403`）。
> 裁决函数 `auditReadAllowed` 是**唯一**权限点，且**不接受任何请求参数放宽**
> （门禁 R35-e 机械保证：`/api/audit`、`/api/audit/export`、`/api/audit/cold/seg` 同一裁决）。
> 条目已含 `owner`（归属租户）与 `volume`（卷维度）字段；将来开放「用户维度自视图」时必须在
> 同一裁决函数内改为「该 owner 的过滤视图 + 脱敏」。

### GET /api/audit

返回最近审计事件（按时间倒序，最新在前）：

```json
{"events": [{"action": "delete", "actor": "ak-…", "owner": "alice", "mesh": "", "volume": "vault",
             "object_type": "file", "object": "file.txt", "result": "success", "detail": "…",
             "request_id": "…", "source_ip": "10.0.0.2", "ts": "2026-09-01T12:00:00Z"}], "total": 1}
```

**上传记录（`action=upload`）额外字段**（可选，普通事件省略）：

```json
{"action": "upload", "object_type": "file", "object": "big.bin", "result": "success",
 "volume": "baidu3", "step": "upload", "start_ms": 1766074842000,
 "dur_ms": 314200, "bytes": 2147483648, "bw_bps": 6834000,
 "meta": {"upload_trace": {
   "version": 1, "mode": "chunked", "status": "completed",
   "started_at": "2026-12-19T00:20:42+08:00", "total_ms": 314200,
   "bytes": 2147483648, "bw_bps": 6834000,
   "phases": [
     {"name": "ingest", "start_ms": 0, "dur_ms": 25200, "bytes": 2147483648},
     {"name": "merge", "start_ms": 25200, "dur_ms": 1200},
     {"name": "encrypt", "start_ms": 26400, "dur_ms": 140000, "bytes": 2147483648},
     {"name": "remote_upload", "start_ms": 26400, "dur_ms": 230000, "bytes": 2147483648},
     {"name": "verify", "start_ms": 256400, "dur_ms": 52000},
     {"name": "write", "start_ms": 26400, "dur_ms": 287800}
   ],
   "md5": {"status": "pending", "total_files": 1, "converged_files": 0,
           "first_pass_converged": false, "total_blobs": 26,
           "converged_blobs": 8, "pending_blobs": 18}
 }}}
```

- `phases` 为受控枚举（`ingest` / `merge` / `route` / `encrypt` / `remote_upload` / `verify` / `write` / `commit`）；阶段可重叠（`encrypt` 与 `remote_upload` 块级并发），**总耗时看 `dur_ms`，不可把阶段相加**。
- `md5.status=converged` 且 `first_pass_converged=true` 表示首次上传完成时该文件全部 blob 的远端 md5 已权威且一致（必须计入收敛数，不能只统计后台修复）；`pending` 时 `converged_files=0`，并给出 `pending_blobs`。
- **上传记录聚合统计**：当查询带 `action=upload` 时，响应额外返回 `upload_summary`（覆盖全部匹配记录，不受 `limit` 截断影响）：
  ```json
  {"upload_summary": {"total_files": 3, "converged_files": 2,
    "first_pass_converged_files": 1, "pending_files": 1,
    "total_blobs": 40, "converged_blobs": 22, "pending_blobs": 18,
    "untracked_files": 0}}
  ```
  按 `(owner, volume, object)` 去重并取最新一条上传记录统计；`converged_files` 为上传记录 `md5.status=converged` 的文件数（首次上传即收敛已计入），`first_pass_converged_files` 单列首次即收敛；`untracked_files` 为无 `upload_trace` 的旧版记录（不计入 `total_files`）。后台 `blob_md5_unconverged` 修复进度仍以 `GET /api/issues` 为准（不回写历史上传记录）。
- **卷归属**：上传成功审计把结构化 `Volume` 写入事件（不再只拼在 `detail`）；旧条目 `volume` 为空时，读面投影、按卷筛选与上传聚合回退解析 `detail` 中的 `volume=<name>` 词元（避免多卷同名文件碰撞 / 按卷筛选漏旧记录）。
- **Web UI**：`#/system/audit` 页签在 `action=upload` 时展示上传专用视图（汇总 KPI / 状态 chip / 阶段迷你条 / 行内阶段瀑布 + MD5 收敛卡，旧记录默认折叠）；`action` 非 `upload` 时仍为通用审计事件表。

- **历史不完整必须显式**（`partial` + `partial_reasons`，2026-12-04 读面契约）：
  热段（journal）或冷段（归档）读取失败会被跳过（失败隔离），响应置 `"partial": true` 并给出原因。
  审计尤其危险：**少一段历史会被当成「当时没发生」**（UI 在列表上方提示）。
  `GET /api/audit/export` 是流式数组、无法塞字段 ⇒ 用响应头 `X-Audit-Partial: 1` 标注。
- **limit 截断必须显式**（`truncated`，2026-12-04）：`total` 是**本次返回条数**，不等于历史总数；
  当还有更早的事件未返回时响应带 `"truncated": true`（实现：内部多读 1 条判断，再裁回 limit）。
  审计面板据此提示「还有更早的历史（增大 limit 或缩小 since）」，而不是让人以为事件只有这些。

query 参数：
- `limit`：非负整数（缺省 100，>500 clamp 到 500；`0` 返回空页且仍有历史时 `truncated=true`；
  非整数/负数 ⇒ `400`，不再静默回落默认）
- `action` / `actor` / `mesh` / **`volume`**：过滤（`action` 支持前缀匹配，其余精确相等；空值不过滤）；`volume` 筛选兼容旧条目：条目 `volume` 为空时回退匹配 `detail` 中的 `volume=` 归属
- `since`：RFC3339 时间，仅返回该时刻之后（`TS.After`）的事件；解析失败 400

`volume` 语义：审计条目的**卷维度**——显式值 > 请求 `?volume=` 绑定 > 单卷部署补默认卷名；
多卷部署中自动放置且未绑定时为**空**（不猜默认卷，避免记错归属）。

### GET /api/audit/export

导出审计事件为 JSON 数组（按 `ts` 升序，时间正序；供日志 collector 顺序回放）。

query 参数：`action` / `actor` / `volume`（同上）、`after_ts`（RFC3339，仅导出该时刻之后；解析失败 400）。

- 未启用审计时返回空数组 200
- 审计默认落盘（`<默认卷根>/audit/audit.log`）：导出全量历史（含重启前事件）；冷段（归档）合并进结果
- 读面方向：`newest-first + limit` 走**冷段尾读**（只读最新段尾部），升序导出走按时间扫描

### GET /api/audit/cold/seg

按区间读取**已归档冷段**（取证式随机读：管理员按需取任意区间，不必整段下载）。

query 参数：
- `path`：冷段键（**必须来自服务端冷段清单白名单**；不在白名单 ⇒ `404`，防目录穿越/探测）
- `offset`：起始字节偏移（默认 `0`；非法 400；超出大小则夹紧为空区间）
- `length`：读取长度（默认 `64KiB`，上限 `4MiB`；超出自动夹紧）

响应：`200` + `application/x-ndjson` 原始字节，带 `X-Audit-Segment-Size` 与
`Content-Range: bytes <off>-<end>-1/<size>`（便于客户端续读）；空区间（`offset` 超出大小或
`length=0`）⇒ `200` + `Content-Length: 0`，**不设** `Content-Range`（避免倒置区间）。
归档未启用 ⇒ `404`。区间流读失败/短读（不足请求长度）⇒ `500`（不先写 `200` 下发残缺字节，
错误响应不带区间 Content-Type/Content-Length）。

## 计量报告（usage）

### GET /api/usage/report?owner=&from=&to=&format=

per-owner 周期用量（upload/download 字节）导出。数据源为日桶累计的 `usageStore`；
`usage.enabled=false`（未装配 store）→ `400` `usage 未启用`。

- 认证：主 mux `auth` / 隧道内层 `tunnel`；权限矩阵：
  - `owner` 非空：管理员可查任意 owner，普通主体只能查自己（否则 `403`）；未认证主体归一
    `anonymous`，显式 `owner=anonymous` 视为查询自己
- query 参数：
  - `owner`（可选；空 = 全部，仅 admin）
  - `from` / `to`（可选，`YYYY-MM-DD`；缺省 `from=2000-01-01`、`to=今天`；非法或 `from>to` → `400`）
  - `format`：`json`（缺省）/ `csv`（其它值 → `400`）
- 响应（JSON）：
  ```json
  {"from": "2026-11-01", "to": "2026-11-03",
   "reports": [{"owner": "alice", "from": "2026-11-01", "to": "2026-11-03", "days": 3,
                "kinds": {"upload_bytes": 1048576, "download_bytes": 2048}}]}
  ```
  - `owner` 不存在/无数据 → `200` + `reports: []`（报告语义不 404）
- CSV 响应：`text/csv; charset=utf-8` + `Content-Disposition: attachment; filename="usage-report.csv"`
  （RFC 4180 转义；表头 `owner,from,to,days,kind,value`，每 kind 一行）
- 错误：`400` `usage 未启用` / from-to 非法 / format 非法；`403` 越权查询

## AI 洞察与配额（ai）

AI 端点默认关闭（`notify.ai_insight.enabled` / `notify.ai_quota.enabled` /
`notify.ai_privacy.enabled`），未启用时返回 400 并给出明确文案，不静默降级。

**认证差异（重要）**：

- `POST /api/ai/summarize` / `POST /api/ai/tag`：**仅隧道内层**（localMux `tunnel`），主 mux
  **未注册**——必须经 `POST /tunnel` 访问（owner 由隧道身份注入）。
- `GET /api/ai/quota` / `GET /api/ai/privacy` / `POST /api/ai/privacy/purge`：主 mux `public`
  裸注册（无 SproxySig；handler 内按请求身份**自查询/自删除**，看不到他人数据）+ 隧道内层 `tunnel`。

### POST /api/ai/summarize?filename=&volume=

读取文件首 4KiB 抽样后调用 LLM 生成摘要；结果按 `(owner, 卷:路径, mtime)` 缓存（mtime 未变即命中）。

- query 参数：`filename`（必填，经 `ValidateFilePath`）；`volume`（可选，外部/加密卷定位）
- 响应：`{"summary": "..."}`（最多 2000 个 rune，超出截断）
- 错误：`400` AI 洞察未启用 / filename 必填 / 路径非法 / **非文本文件**（抽样为空）；
  `404` 文件不存在；`429` AI 配额超限（`notify.ai_quota.enabled`，审计 `result=quota_exceeded`）；
  `502` AI 网关失败

### POST /api/ai/tag?filename=&volume=

同上（同一抽样/缓存/配额门），响应：`{"tags": ["..."]}`——按逗号/分号/换行切分并去重，
每个标签截断到 20 个 rune，最多 10 个。

### GET /api/ai/quota?owner=

返回 AI 调用配额用量（per-owner **进程内内存**计数：重启清零；按本地日跨天惰性重置）。

- 租户口径：owner 取请求身份并归一为空 ⇒ `anonymous`（与 privacy 一致）；query `owner`（可选）与自身不同时，
  仅请求主体 `Principal.Role == admin` 可查看他人 → 否则 `403`
- 响应：
  ```json
  {"owner": "alice", "usage": {"day": "2026-11-03", "calls": 3, "tokens": 1200,
    "limit": {"DailyCalls": 100, "DailyTokens": 100000}}}
  ```
  （`limit` 内部字段无 JSON tag ⇒ 键名为 `DailyCalls` / `DailyTokens`；0 = 不限）
- 错误：`400` AI 配额未启用；`403` 无权查看他人配额

### GET /api/ai/privacy

列出当前 owner 的 AI 派生数据（向量/摘要/标签）可见性清单。owner 取请求身份（未认证归一为
`anonymous`）；AI 派生数据**只允许落 at-rest 加密卷**（fail-closed）。

- 响应：
  ```json
  {"enabled": true, "key_source": "volume-master-key",
   "artifacts": [{"kind": "vectors", "rel": "dir/a.txt", "bytes": 128, "ts": "2026-11-03T12:00:00Z"}]}
  ```
  `kind` ∈ `vectors` / `insight` / `tags`；`bytes` 为密文大小
- 错误：`400` AI 隐私未启用；`500` 存储不可用

### POST /api/ai/privacy/purge

删除当前 owner 的**全部** AI 派生数据（用户行使删除权），记审计 `ai.privacy_purge`。

- 响应：`{"deleted": N}`
- 错误：`400` AI 隐私未启用；`500` 存储不可用 / 清除失败

## 通知中心（notify）

需配置 `notify` 段（未启用时下列端点返回 400，纯文本 `notify 未启用`）。

### GET /api/notify/history?limit=N

返回通知历史（最近在前；中心内部为有界 ring，最多保留 200 条）。

- 认证：主 mux `auth`（SproxySig）/ 隧道内层 `tunnel`
- query 参数：`limit`（默认 100；仅接受正整数，非法/非正回落默认）
- 响应：`{"entries": [...], "total": N, "truncated": bool}`；`entries` 恒为数组（空 ⇒ `[]`）。
  `total` 是**快照总量**，`truncated=true` 表示本次被 `limit` 截断（更早的记录未返回）。
  条目字段**无 JSON tag**，键为 Go 字段名：
  `TS`（RFC3339）、`Action`、`Object`、`Channel`、`Status`（`sent`/`debounced`/`failed`/`skipped`）、`Detail`

### POST /api/notify/test?channel=

触发通知渠道自检（会真实外发一条 `[sproxy] 通知渠道自检` 消息），记审计 `notify_test`。

- 认证：同 `/history`
- query 参数：`channel`（可选；缺省 = 全部已注册渠道；不存在的渠道 → `404`）
- 响应：`{"results": {"<channel>": "ok"}}`；发送失败为 `"failed: <error>"`（逐渠道独立，不整体失败）
- 审计 `notify_test`：**任一路发送失败 ⇒ `result=error`**（`detail` 记录 `channels=N failed=M`）；全部成功才记 `success`

### GET /api/notify/feed?format=rss|atom&token=

通知历史 RSS/Atom 订阅源。

- 认证：主 mux `public` 裸注册（阅读器抓取不带业务凭据）/ 隧道内层 `tunnel`
- query 参数：`format`（默认 `rss`；仅 `rss`/`atom`，非法 → `400`）；`token`（见下）
- **token 门禁**：`notify.feed_token` 非空时必须携带 `?token=<t>` 或
  `Authorization: Bearer <t>`（常量时间比较），否则 `401` 空 body（不区分未提供/错误，防枚举）；
  空 = 公开（默认零回归）
- 条目上限：`notify.feed_max`（默认 20，上限 50）
- 响应：`200` + `Content-Type: application/rss+xml; charset=utf-8`（或
  `application/atom+xml; charset=utf-8`）；渲染失败 `500`

## 运行时配置（config）

### GET /api/ui/prefs

返回请求者 owner 的**用户维度页面配置**（按功能类别分组）。未配置时返回**安全默认**。

```json
{"prefs": {"delete": {"default_mode": "soft", "skip_confirm": false}},
 "defaults": {"delete": {"default_mode": "soft", "skip_confirm": false}}}
```

- `delete.default_mode`：`soft`（缺省，删除进回收站可恢复）/ `hard`（默认直接硬删）。
- `defaults` 回显服务端安全默认，前端据此标注「未设置」。
- 认证：主 mux `auth` / 隧道内层 `tunnel`（owner 取请求身份）。
- 存储：`<租户根>/meta/ui/prefs.json`（经 Root 用户可见入口 tmp→rename 原子写：加密卷密文落盘、封印生效）；
  文件缺失/损坏/超过 64 KiB ⇒ 回落 `soft`（不把截断内容当有效配置）。

### PUT /api/ui/prefs

设置用户维度页面配置（**部分更新**：只改请求体里出现的字段；`delete` 里一个字段都没有 ⇒ 400）。

```json
{"delete": {"default_mode": "hard"}}
```

- `default_mode` ∈ `soft` / `hard`（大小写不敏感）；其它值 ⇒ **400 且不落盘**（破坏性语义不接受含糊值）。
- 请求体严格解析（≤ 4 KiB）：未知字段 / 尾部多余 JSON 或垃圾 / 读至 EOF 触发 SproxySig bodyValidator 哈希校验失败 ⇒ **400 且不落盘**。
- 响应：`{"prefs": {"delete": {"default_mode": "<生效值>"}}}`；审计动作 `ui_prefs_update`。
- 语义边界（**重要**）：本配置**不改变任何 API 默认语义**——`POST /delete` 不带 `soft` 仍是硬删、
  `/api/batch/delete` 不带 `soft` 仍是硬删（CLI/脚本零回归）。配置只决定 **Web 页面**删除时
  显式传 `soft=true` 还是 `soft=false`。回收站内的删除恒为硬删（「彻底删除」不受影响）。

### GET /api/config

返回当前**脱敏**运行时配置（认证：主 mux `auth` / 隧道内层 `tunnel`）。

```json
{
  "log_level": "info", "log_format": "text", "access_keys_set": true,
  "rate_limit_requests": 100, "rate_limit_window": "1m0s",
  "bandwidth_enabled": false, "bandwidth_per_owner_bps": 0,
  "max_storage_bytes": 0, "max_upload_bytes": 1073741824, "max_file_meta_bytes": 10485760,
  "chunk_size": 4194304, "upload_session_ttl": "24h0m0s",
  "versioning_enabled": false, "versioning_max_versions": 0,
  "cloud_max_concurrent": 3, "cloud_transfer_concurrency": 3,
  "cloud_sync_threshold": 104857600, "hub_enabled": false,
  "tls_enabled": true, "addr": ":18083", "storage_root": "/var/lib/sproxy",
  "web_tunnel": true, "trash_retention": "168h0m0s"
}
```

`access_keys_set` = 凭据 Ring 是否非空；`cloud_transfer_concurrency` 是**实际生效值**
（配置 <1 时按并发上限归一）。`trash_retention` 是回收站**实际生效**保留期
（`trash.ttl` 未配置/<=0 时按 7 天默认；UI 据此显示真实天数，不写死）。不返回任何凭据/密钥。

### PUT /api/config

热更新运行时配置（认证：主 mux `auth` / 隧道内层 `tunnel`；请求体 ≤1 KiB）。只更新请求体中出现的
字段，未指定字段保持不变。

```json
{"log_level": "debug", "log_format": "json", "log_file": "/var/log/sproxy/sproxy.log",
 "rate_limit_requests": 200, "rate_limit_window": "30s", "max_storage_bytes": 10737418240,
 "max_upload_bytes": 209715200, "max_file_meta_bytes": 10485760, "web_tunnel": true}
```

- 校验：`log_level` ∈ debug/info/warn/error；`log_format` ∈ text/json；`log_file` 为空串表示
  **回切到仅 stdout**（非空时目录必须可创建、文件必须可打开，否则 `400` 且**不提交**配置）；
  `rate_limit_requests`
  > 0；`rate_limit_window` 为合法 duration 且 > 0；`max_storage_bytes`/`max_upload_bytes`/`max_file_meta_bytes` ≥ 0
- 空请求体 `{}`（无任何字段）→ `400`；任一字段非法 → `400`（`{"success": false, "message": "..."}`）；
  请求体严格解析（未知字段 / 尾部多余 JSON 或垃圾 / 读至 EOF 触发 SproxySig bodyValidator 哈希校验失败 → `400`）；
  日志管线拒绝导致失败时整次更新不提交，所有副作用（含 `max_storage_bytes` 到 `storageMgr`/`globalPool`）均不应用
- 响应：`{"success": true, "changed": true}`
- 生效范围：日志级别/格式/落盘路径立即生效（级别对新旧 logger 都生效；格式或落点变更会重建
  内部 handler/sink，日志不断流；`log_file` 目标不可打开时返回 `400` 且配置不提交）；限流参数与 `max_storage_bytes` 热更新到现有实例；
  **限流中间件在启动时未挂载则 PUT 不能开启**（无 handler 链可挂，只更新配置值）
- 审计：`config_update`（成功 success；校验失败/空请求记 `denied` 并带原因）

## 集群节点（cluster）

需配置 `cluster.enabled`（未启用 → `400` `{"error": "集群未启用"}`）。

### GET /api/cluster/nodes

列出集群节点注册表。

- 认证：主 mux `public` 裸注册（无 SproxySig）/ 隧道内层 `tunnel`
- 响应：
  ```json
  {"nodes": {"node-1": {"role": "master", "status": "active",
    "joined_at": 1767225600000000000, "last_seen": 1767225600000000000}}}
  ```
  `status` ∈ `joining`/`active`/`draining`/`leaving`；`joined_at`/`last_seen` 为 Unix 纳秒
- 错误：`400` 集群未启用（注册表未装配）

### GET /api/cluster/self

返回本节点身份（来自 `cluster.node_id` / `cluster.role` 配置）。

- 认证：主 mux `public` / 隧道内层 `tunnel`
- 响应：`{"node_id": "node-1", "role": "master"}`
- 错误：`400` 集群未启用

## 一致性巡检与台账（verify / checksums）

### POST /api/verify

按 checksum 台账巡检文件一致性（读文件重算并与台账比对；不一致的文件被隔离）。

- 认证：主 mux `auth`（SproxySig）/ 隧道内层 `tunnel`
- 请求体（≤4096 字节，JSON）：`{"volume": "", "force": true}`
  - `volume` 非空 = 只核该卷视图（台账卷维度键中其它卷的条目——包括其缺失条目——不计入
    本次 total/missing）；空 = 全部视图
  - `force` 保留给客户端语义扩展（当前实现不改变行为：巡检重叠时直接返回 `concurrent`）
  - owner 由请求身份派生：认证用户只核本租户；回环无认证兜底（actor 空且合成
    `Principal.Role=user`）归一 `anonymous` 租户（不得当管理员全租户扫描/隔离他人文件）；
    仅 `Principal.Role=admin`（或旧单用户直调无 Principal）⇒ 全租户巡检
  - 请求体严格解析：未知字段（如 `volumne` 拼错）/ 尾部多余 JSON 或垃圾 / 读至 EOF 触发
    SproxySig bodyValidator 哈希校验失败 ⇒ `400`（不会静默退化成全卷巡检）
- 响应：`200` + `Report`
  ```json
  {"total": 10, "ok": 8, "mismatched": [{"path": "user/a.txt", "expected": "...", "actual": "..."}],
   "missing": ["user/b.txt"], "errors": ["..."], "skipped": 1, "concurrent": false}
  ```
  `ok` = 与台账一致的**已核对文件数**；`mismatched` = checksum 不符（已隔离）；`missing` = 台账有但文件缺失；
  `errors` = 读/隔离失败（与不符区分）；`skipped` = 台账为空/损坏被跳过的租户数；
  `concurrent=true` = 与上一次巡检重叠被跳过（提示重跑，不堆叠）
- 错误：`400` 请求体解析失败 / 请求体哈希校验失败
- 副作用：审计 `verify`（detail 汇总计数）；`mismatched+missing > 0` 时联动告警引擎
  （`source=checksum_mismatch`）

### POST /api/checksums/rebuild?owner=

从对象 meta sidecar 回填 checksum 台账（运维修复面：台账「存在但部分缺失」不会触发读自愈，需显式重建）。

- 认证：主 mux `auth` / 隧道内层 `tunnel`
- query 参数：`owner`（可选；缺省 = 请求身份，未认证归一为 `anonymous`）；指定**他人** owner 需
  `admin` 角色，否则 `403`
- 响应：`{"success": true, "owner": "alice", "entries": 42}`（`entries` = 回填条数）
- 错误：`403` 非 admin 指定他人 owner；`503` 台账存储不可用；`500` 其它重建失败
- 审计：`checksum_rebuild`（detail `entries=N`）

## 协议挂载面（WebDAV / S3）

以下两个前缀不是 JSON API，而是**协议端点**（供标准客户端直接读写）：

### GET /dav/

WebDAV 子树挂载（RFC 4918）：把请求者 owner 的 `user` 桶暴露为 WebDAV 端点，任意 WebDAV
客户端（curl / 文件管理器 / rsync / 编辑器）可直接读写。

- 启用：仅 `webdav.enabled: true` 时注册（默认关 = `404`，零回归）
- 认证：`authMiddleware`（SproxySig / APIKey；未认证 `401`）——**不是**无认证裸挂
- 选卷：`?volume=<卷名>`（经 ACL 校验，不可用 → `403`）；缺省走默认卷（同样校验默认卷 ACL）。
  选卷作用于该请求全部方法（含 `PUT` 写入与 `COPY`/`MOVE` 目标），写面经统一写内核传入所选卷，不落默认卷。
- 方法：`OPTIONS` / `PROPFIND` / `GET` / `HEAD` / `PUT` / `DELETE` / `COPY` / `MOVE` / `MKCOL` /
  `LOCK` / `UNLOCK`（经 `golang.org/x/net/webdav`；不支持的方法 `405`）
  - `LOCK` 锁系统按 `(owner, 卷名)` 隔离并在进程内跨请求共享：持锁后无 token 的 `PUT`/写操作返回 **423 Locked**，
    `UNLOCK` 后恢复；重启/多实例持久化锁仍属 roadmap P3（单进程内有效，跨实例未共享）。
- 路径语义：`/dav/<rel>` 即 owner `user/<rel>`；经 `storage.Root` 适配 ⇒ 加密卷透明解密/加密、
  封装卷封印生效（被封源目录直连读写恒拒 409 / 读视为 404）
- `PUT` 覆盖写刷新 mtime 为当前时间（不再沿用旧条目的 mtime；`Last-Modified` / 弱 ETag 会随写入更新）。
- 元数据 sidecar 随操作重链：`COPY` / 硬链接只为目标重建 sidecar 并**保留源 sidecar**；`MOVE` 才迁移源 sidecar（源清除、目标重建）。
- 删除走统一删除内核：`DELETE` 文件释放主文件配额/卷池、清理 checksum 台账/标签/事件并联动 sidecar（不再裸 FS 删除只清 sidecar）。
- `MOVE` 走统一重命名内核：checksum 台账/标签/版本/meta sidecar/配额转移/事件同步迁移（WebDAV 无 checksum 头，协议面走 `SkipChecksumVerify`）。
- `MKCOL` / 目录 `DELETE` 走统一目录内核（目录足迹配额、审计、mkdir/rmdir 事件与清理）。
  未认证（owner 为空 → anonymous 租户）同样走统一写/删/改名/目录内核，不回落裸 FS（配额/台账/事件一致）。
- 错误：`400` 卷集未装配 / 卷不存在；`403` 卷不可用（ACL）；`500` user 桶预建失败；其它状态码由
  WebDAV handler 按 RFC 4918 返回
- `COPY`/`MOVE` 目标非法 ⇒ **403**：源自身 / 源集合子树 / 源的祖先（含根）——不递归自复制、
  不先 `RemoveAll(dst)` 删源（避免数据丢失）；缺源 404、目标父缺失 409。
- **条件请求**（2026-12-04 补齐）：写方法（`PUT`/`DELETE`/`COPY`/`MOVE`/`PROPPATCH`/`MKCOL`）
  支持 `If-Match` / `If-None-Match` / `If-Unmodified-Since`，不满足 ⇒ **412**；`If-Match` 存在时按 RFC 7232 忽略 `If-Unmodified-Since`。
  `If-Match` 走**强比较**（弱校验器 `W/"..."` 永不匹配）；存在性探测出错（非 NotExist）⇒ fail-closed **412**；
  `If-None-Match` 的通配符仅在独立 token `*` 时生效（含 `*` 的普通实体标签按字面比较）。
  > 上游 `golang.org/x/net/webdav` 的 PUT **不处理**这两个头（源码 TODO）⇒ 客户端用 `PROPFIND`
  > 的 `getetag` 做乐观并发会**静默失效**（后写者覆盖前写者、双方都成功）。本面在 handler 外包一层
  > 条件校验，并让 `getetag` 与条件请求**用同一 ETag**：条目有内容校验和时用**强 ETag**
  > （`"<sha256>"`，来自 sidecar），否则回退上游 `mtime+size` 启发式。
  >
  > **强 ETag 仍需 `MetaChecksum`**：历史上 DAV 覆盖写曾保留旧 mtime（2026-12-28 已修复为刷新 mtime），
  > 但 `mtime+size` 粒度有限、同刻同大小覆盖仍可能碰撞；装配层注入 `MetaChecksum`
  > （读 sidecar 的 `total_sha256`）让 `getetag` 成为内容强校验器。
- **内存边界**（2026-12-04 修复）：读路径**流式**（后端可随机读就直通 `http.ServeContent`；
  只能顺序读时用 `Entry.Size` 回答总长、向前 `Seek` 用丢弃实现 ⇒ 内存 O(1)，`Range` 仍按
  RFC 返回 206/416）；写路径小对象内存缓冲、**超过 1 MiB spool 到临时文件**。此前两侧都
  `io.ReadAll`/`bytes.Buffer` 整对象 ⇒ 一次大文件读写就是同等大小的堆（外部可触发 OOM）。

### GET /s3/

S3 兼容网关（SigV4 验签）：bucket = 已装配卷名（映射该卷 user 桶），未命中的首段视为普通 key
（默认卷）。mux 层 `public`（`/s3/` 无限 SproxySig），验签在 handler 内完成。

- 认证：`Authorization: AWS4-HMAC-SHA256 …`，AccessKey = sproxy 凭据 AK → 凭据 Ring 查 SK
  → HMAC 重算签名恒定时间比对；缺失 `Authorization` → `401`；验签失败 → `403`
- 支持的操作：
  - `GET /s3/`：ListBuckets（`ListAllMyBucketsResult` XML，枚举请求者 ACL 可见本地卷）。
    注意：`/s3/<已装配卷名>` 单段路径被识别为**桶级请求**（不是默认桶里的对象键）——
    卷名优先于同名对象键（与多段路径的 `bucket/key` 语义一致）。
  - `HEAD /s3/` / `HEAD /s3/<bucket>`：桶存在性（`200`）。
  - `GET /s3/<bucket>`（无 `list-type`，即 ListObjects v1）：列该桶对象（复用 v2 渲染）；
    v1 分页用 `marker` ⇒ 响应回 `<Marker>` / 截断时 `<NextMarker>`（v2 用 `continuation-token` /
    `<NextContinuationToken>`，两套字段不混用）；`encoding-type=url` 时 `<Marker>`/`<NextMarker>`
    与 `<Key>`/`<Prefix>` 同口径 URL 编码（客户端 paginator 会 unquote NextMarker 再回传）。
  - `PUT` / `DELETE /s3/<bucket>`：**`501`** —— 不支持 CreateBucket / DeleteBucket
    （桶 = 已装配卷，生命周期由卷管理负责）。其它桶级方法 ⇒ `405`。
  - `GET /s3/?list-type=2[&prefix=][&delimiter=][&max-keys=][&continuation-token=][&start-after=]`：
    ListObjectsV2（`ListBucketResult` XML）。**键空间扁平且递归**（无 delimiter ⇒ 子目录对象也在结果里）；
    `delimiter=/` ⇒ 目录聚合为 `<CommonPrefixes>`；`start-after`/`continuation-token`（与 v1 `marker`）
    均按**聚合后的项键**比较（游标 `dir/` 不会再次返回同一公共前缀）；`max-keys` 默认/上限 1000，
  显式 `max-keys=0` 返回空页（`MaxKeys=0`/`KeyCount=0`/`IsTruncated=false`，无续页 token）；截断时
    `IsTruncated=true` + `NextContinuationToken`（= 上页最后一个键，客户端原样回传即可）。
    单次扫描上限 20 万条：超过时按游标从后续键继续扫描并保持 `IsTruncated=true`，不静默漏键。
    `KeyCount` = Contents + CommonPrefixes 条目数。
    `encoding-type=url` ⇒ 键/前缀按 **S3 口径的 URL 编码**（RFC 3986，保留 `/`，空格 = `%20`），
    并回显 `<EncodingType>url</EncodingType>`——不带该参数则原样返回（客户端解码会破坏含 `%` 的键）；
    非空且非 `url`（含大小写不符）⇒ `400`，不静默原样返回并回显未支持的编码值。
  - `GET` / `HEAD` / `PUT` / `DELETE /s3/<bucket>/<key>`：对象读/元信息/写/删；
    单对象 `DELETE` 幂等（对象不存在也返回 **204**，带 `If-Match` 且不匹配/不可知 ⇒ 412）
  - **对象属性**：`GET /s3/<bucket>/<key>?attributes` + `x-amz-object-attributes`
    （`ETag`/`ObjectSize`/`StorageClass`/`ObjectParts`/`Checksum`，必填逗号列表）→
    `200 <GetObjectAttributesOutput>` + `Last-Modified` 头；`ObjectSize` 为明文长度、`ETag` 与 HEAD 同源、
    `StorageClass=STANDARD`、multipart 对象 `ObjectParts` 给 `TotalPartsCount`/`IsTruncated=false`；
    请求 `Checksum` 且对象 sidecar 存有整文件 SHA-256 时返回 `<Checksum><ChecksumSHA256>…</ChecksumSHA256></Checksum>`；
    未存 checksum 时省略不伪造；缺头/未知属性 400、对象不存在 404。条件头与 HEAD/GET 同口径：
    `If-None-Match` 命中/`If-Modified-Since` 未变 ⇒ 304；`If-Unmodified-Since` 已修改 ⇒ 412
    （`If-Match` 也在 dispatch 前置校验）。
  - 分块上传：`POST ?uploads`（init）/ `PUT ?partNumber=&uploadId=`（part）/ `POST ?uploadId=`（complete）/
    `DELETE ?uploadId=`（abort）
  - **列举分块会话**：`GET /s3/<bucket>/<key>?uploadId=<id>`（`ListParts`）与 `GET /s3/<bucket>?uploads`
    （`ListMultipartUploads`）。前者给出已上传 part 的 `PartNumber`/`ETag`/`Size`/`LastModified`
    （`ETag` 与当初 `PUT ?partNumber=` 返回的**一致**；`max-parts` + `part-number-marker` 分页），
    是**断点续传的判定依据**；后者列出本 owner 的在途会话（`prefix`/`max-uploads`/`key-marker` +
    `upload-id-marker` 复合游标；截断时给 `NextKeyMarker`/`NextUploadIdMarker`，同 key 多会话续页不丢）。
    会话不存在或**不属于本 owner**：ListParts / UploadPart / Abort ⇒ 404（不泄露他人会话存在性）；
    CompleteMultipartUpload 会话无效（meta 缺失 / 非本 owner / key 不匹配）⇒ 409；
    ListParts 请求 key 与会话 key 不匹配 ⇒ 400。
  - **服务端复制**：`PUT /s3/<bucket>/<key>` + `x-amz-copy-source: /<srcBucket>/<srcKey>`（键为 URL 编码）。
    200 + `<CopyObjectResult>`（`ETag` 可用时）+ 目标写入/源保留；**默认覆盖**目标（与 PutObject 一致）；
    源存在 `s3_etag` sidecar 时继承到目标（CopyObjectResult / 目标 HEAD / 条件请求同一校验器）；
    支持复制源条件头：`x-amz-copy-source-if-match` / `-if-none-match`（源 ETag）与
    `x-amz-copy-source-if-modified-since` / `-if-unmodified-since`（源 Last-Modified），不满足 ⇒ **412**
    且不创建目标/part（CopyObject 与 UploadPartCopy 同语义）；源 `if-match` 存在时按 RFC/AWS 优先级
    忽略 `if-unmodified-since`；源 `if-none-match` 存在时忽略 `if-modified-since`；
    目标条件头 `If-Match` / `If-None-Match: *` 同样在 CopyObject 生效（不满足/目标已存在 ⇒ 412 不覆盖）；
  - **分块服务端复制（UploadPartCopy）**：`PUT /s3/<bucket>/<key>?partNumber=<N>&uploadId=<id>` +
    `x-amz-copy-source: /<srcBucket>/<srcKey>`（可选 `x-amz-copy-source-range: bytes=<first>-<last>`）
    → 200 `<CopyPartResult>`（`<ETag>` + `<LastModified>`）；源区间作为该 part 落盘（复用 part 配额双账本
    与 ETag sidecar，可与普通 UploadPart 混用后 Complete）。仅支持单区间、范围 ≤ 64 MiB（超限 413），
    格式非法 400、越界 416、源不存在 404。
    源不存在 404、**源=目标 400**（AWS 语义，不静默成功）。复制语义全部复用领域层 `CopyFile`
    （卷内 blob 直拷 / 跨卷重加密 / 双账本 / 唯一性查重）。
  - **批量删除**：`POST /s3/<bucket>?delete`（`DeleteObjects`，≤ 1000 键）。响应恒 **200** + `<DeleteResult>`：
    成功键 `<Deleted>`（`Quiet=true` 时省略）、失败键 `<Error>`（**部分成功是合法结果**，不影响其它键）；
    **不存在的键按成功处理**（DeleteObject 幂等）；**目录前缀键不是对象**（与单对象 DELETE 同一扁平键空间
    语义）⇒ 按幂等成功 `<Deleted>` 且绝不删除目录内容。空列表 / 畸形 XML / 超 1000 键 ⇒ 400。
    这是 `aws s3 rm --recursive` / `rclone purge` / `mc rm --recursive` 的必需入口。
- 语义：写路径经统一写内核（配额双账本 + 元数据/台账）；加密卷透明加解密，`HEAD`/`GET` 的 size 为
  **用户可见（明文）长度**；加密卷 `GET` 与明文卷共用 `ServeContent` 出口（`Range` 206/416、
  `Content-Length`、`ETag`、`If-None-Match`/`If-Modified-Since` 304、`If-Match`/`If-Unmodified-Since` 412 语义一致）；
  不支持 CreateBucket / DeleteBucket
- 错误：`400` key 为空 / 卷不可用；`403` 验签失败；`500` 列目录/读写失败

### S3 网关单对象读写（Range / ETag / 空对象）

| 情形 | 响应 |
| --- | --- |
| `PUT` 对象（含 0 字节） | `201` + **`ETag: "<内容 md5>"`**（空对象即 `d41d8cd98f00b204e9800998ecf8427e`） |
| `GET` 无 `Range` | `200` 全量 + `Accept-Ranges: bytes` |
| `GET` 命中 `Range` | **`206`** + `Content-Range: bytes a-b/size`（只下发该段） |
| `GET` `Range` 不可满足 | **`416`** + `Content-Range: bytes */size` |
| `GET` 空对象 + 任意 `Range` | **`416`** + `Content-Range: bytes */0`（0 字节对象没有可满足区间） |
| 读校验失败 | 连接中断（`http.ErrAbortHandler`）—— 避免 `200` + 静默截断对象 |
| `HEAD` 对象 | `200` + `Content-Length` + **`Last-Modified`** + `Accept-Ranges: bytes` + `ETag`（仅当写过 sidecar `s3_etag`） |
| 条件请求（GET/HEAD） | `If-None-Match` 命中（`*` 匹配任意存在对象，不依赖 ETag 已存；**弱比较 `W/"..."` 与同 ETag 匹配**；GET/HEAD 同语义）或 `If-Modified-Since` 未变（按对象 Last-Modified 判定）⇒ **`304`**（无 body）；`If-Match` 不匹配/无可信 ETag ⇒ **`412`**；`If-Unmodified-Since` 显示对象已修改 ⇒ **`412`**（`If-Match` 存在时按 RFC 忽略该时间条件；非法日期头忽略） |
| 条件写（PUT，含 CopyObject） | `If-None-Match: *` ⇒ **仅当对象不存在时创建**（已存在 ⇒ **412**，不覆盖）；`If-Match: "<etag>"` 不匹配/不可知 ⇒ **412**；`If-None-Match: "<etag>"` 在目标存在但 ETag 不可知（无 sidecar）时同样 fail-closed ⇒ **412**（不覆盖） |
| 条件删除（DELETE） | `If-Match: "<etag>"` 不匹配 ⇒ **412**（不静默删掉别人刚写的新版本） |
| 请求体摘要（PUT / UploadPart / DeleteObjects） | 携带 `Content-MD5` 时写/删前校验：非 base64/长度非 16 字节 ⇒ **400**（`Content-MD5 非法`）；摘要不匹配 ⇒ **400**（`Content-MD5 不一致`），不落盘/不覆盖/不删除；未携带头则跳过（兼容既有客户端） |

> **条件写的原子性**：`If-None-Match: *` 走写内核 `Exclusive`（`O_EXCL` 新建，由内核保证），
> 成功后补写 sidecar（含 `s3_etag`）。`If-Match` 读 sidecar ETag 比对后再写；**ETag 不可知时
> fail-closed 拒绝**（无法证明匹配时放行等于放弃并发保护）。

> 2026-12-04 修正（两轮）：
> ① GET 此前**完全忽略 `Range`**（一律 200 全量），SDK 分段下载/断点续传会拿到全量；`PUT` 也不设 `ETag`。
> ② `HEAD` 此前只有 `Content-Length` ⇒ `rclone` / `aws s3 sync` 这类「size + modtime 决定是否复制」的工具
> 拿不到时间（表现为每次重传 / no modtime 警告），也拿不到与 PUT 一致的 ETag；`If-None-Match` /
> `If-Modified-Since` 一律 200。
>
> 都按 AWS 语义补齐。**ETag 的来源**：写侧（单 PUT / multipart complete）把 ETag 落进 sidecar 的
> `extra.s3_etag`，读侧（HEAD / GET）取用 —— 不现算（现算要读全对象，且派生值与 multipart 的复合
> ETag `<md5>-<n>` 不一致，会给客户端一个与 PUT 响应矛盾的校验器）。未经 S3 写入的对象没有该字段
> ⇒ HEAD **省略** ETag（不猜不造）。由 `empty_boundary_test.go` 锁定。

### S3 分块上传语义（Multipart）

`POST ?uploads`（init）→ `PUT ?partNumber=&uploadId=`（part）→ `POST ?uploadId=`（complete）→
`DELETE ?uploadId=`（abort）；编码与响应 XML 遵循 S3 协议，下面只列额外语义。

- **uploadId 由服务端生成**（init 响应里的 `<UploadId>`；客户端传入的值被忽略）。
- **part 上传要求会话存在且属于本 owner、且 key 一致**，否则 **404**。缺这条校验时，任意
  `uploadId` 都会写出 part，而这些 part 不与任何会话 meta 关联 ⇒ **永久残留**（孤儿清扫与
  abort 都以 meta 为入口，没有任何路径能回收）。
- 参数非法（缺 `partNumber`/非正整数/超 `MaxParts`）仍回 **400**（参数错误优先于存在性）。

- **part**：`partNumber` ∈ `[1, 10000]`，非法 → `400`；part 落 chunk 桶；响应 `ETag` 为该 part
  内容的 MD5（带引号）。**在途 part 当场入双账本**（owner 配额 Scope + 卷容量池：写前按**净增量**
  `max(newSize − prevSize, 0)` `TryReserve`、写成功 `Commit`（缩小则释放差额）、写失败释放本次预留；
  同 partNumber 同大小重传净增量为 0，配额恰好用满时也不误 `507`）——额度/容量不足时 **`507`
  `s3: 配额不足`**（不落盘）。
- **complete**：
  - body 有界（超限 `413`）；XML 解析失败 / 无 `<Part>` / `PartNumber` 越界或重复 → `400`；
  - **会话归属校验**：会话 meta 缺失、或 meta 记录的 key 与本次请求 key 不一致 → **`409`
    `s3: 会话无效或 key 不匹配`**（防「借自己的上传会话写别人的 key」）；
  - **逐 part ETag 校验**：客户端回传 ETag（去引号后）必须等于**落盘 part 内容的 MD5**，
    不匹配 → `400`（防伪造/篡改 ETag）；引用的 part 不存在 → `400`；
  - 成功 → 按 `PartNumber` 升序拼接为目标对象，响应 XML 含 `<Key>` 与**复合 ETag**
    （`hex(md5(concat(md5(p1), …)))-N`，S3 分块标准形态）；
  - **失败不变量**：任何 `400`/`500` 返回前清理「半截目标对象 + 其旧 sidecar」（不残留部分内容），
    **parts 保留**（可重试 complete；包括目标原子替换失败时也不得先删 part，否则故障排除后无法重试）；
    **仅当目标替换成功后**才删除各 part、其 ETag sidecar 与会话 meta，并逐个释放 part 记账；
    个别 part 删除失败时保留会话 meta 待 24h 孤儿清扫回收（不丢记账）。
- **abort**：删 parts + 会话 meta（删除成功的 part 逐个释放记账）；任一部分 part 删除失败 ⇒
  **500** 且保留会话 meta 与失败 part（供 24h 孤儿清扫重试，不丢记账/不产生无主残留）；
  孤儿会话超 24h TTL 由清扫任务回收（清扫遇 part 删除失败同样保留 meta，下次继续重试）。
- **配额是「转移」不是「再预留」**：这批字节在 **part 上传时**已预留+提交（上传期即强制额度），
  complete 只把账从 parts 转到目标对象——覆盖写按 `prev → 落盘真值` 差分（`Adjust`），新文件按
  `0 → 落盘真值`；若在 complete 再预留会**双计**（使「配额刚好等于文件大小」的上传恒被 507 拒绝）。
  未装配配额/卷池时跳过记账（旧行为零回归）。

## 错误码附录

| HTTP | 业务原因（示例） |
|---|---|
| 400 | 路径无效、缺必填头、checksum 不匹配、chunk_checksum 不是 hex |
| 401 | SproxySig 校验未通过（凭据 Ring 非空时） |
| 404 | 文件不存在、upload_id 不存在 |
| 409 | 文件 / 目录已存在 |
| 410 | 上传会话已完成 |
| 413 | 请求体超过限制 |
| 416 | Range 越界 |
| 500 | 服务端写文件、目录失败 |
| 507 | 配额/卷容量不足（S3 `InsufficientStorage`；`s3: 配额不足`） |

## 配额与等待（`GET /api/quota`）

### GET /api/quota

返回**认证用户自己**的跨卷配额视图（owner 恒取自请求认证，不接受请求参数指定 owner）。

```json
{
  "owner": "alice",
  "used": 1048576,
  "capacity": 1073741824,
  "unlimited": false,
  "partial": false,
  "volumes": [
    {"volume": "main", "kind": "storage", "used": 1048576, "capacity": 1073741824, "has_quota": true}
  ],
  "wait": {
    "volumes": 1, "waiting": 0, "max_waiting": 3,
    "acquired": 42, "timed_out": 1, "canceled": 0,
    "queue_full": 0, "too_large": 2, "total_wait_ms": 1200
  }
}
```

字段语义（`used` / `capacity` 只是「Σ 有权威卷」的**下界**，`partial=true` 表示含未知部分）：

- `kind` 是卷分类的**可读名**：`storage`（存储卷）或 `wrapper`（封装卷），取自
  `registry.KindOf(v).String()`；**不填**时省略该键（`omitempty`）；
- 逐卷配额层按 `(owner, 卷名)` 解析（不同 owner 的同名用户卷各自独立，不串账/不按名
  错配全局卷）；`has_quota=false` ⇒ 该卷**无每用户权威** ⇒ `used`/`capacity` **未知**
  （禁当 0 消费）；
- `capacity=0` 且 `unlimited=true` ⇒ 该卷对该用户**不限**（不是「零配额」）；
- **`wait`（S4 等待可观测）**：跨**有配额池**的可访问卷汇总的等待队列统计 ——
  `volumes` 为参与卷数（0 ⇒ 该账户可访问卷未启用等待队列），`waiting` 当前等待者、
  `max_waiting` 历史峰值、`acquired`/`timed_out`/`canceled` 结果计数、
  `queue_full` 背压拒绝（对应 429）、`too_large` 超容量立即拒绝（不排队）、
  `total_wait_ms` 成功获取者累计等待。
  无配额池的卷**不计入**（不伪造「零等待」）。

#### 控制台（Web UI）能力速查（2026-11-22）

| 分区 | 能力 |
|---|---|
| 概览 | 概览卡片：云端失败 / 进行中 / 待处理事项 / 需人工（0 也显示，红/黄/绿/蓝区分） |
| 云端任务 | 汇总（按失败类别聚合）、列表（状态/进度/阶段/失败原因+次数/已下载）、**详情展开**（失败原文/部分产物）、行内重试/取消/复制ID、**卷+关键字筛选**、全选失败**批量重试**、自动刷新 |
| 待处理事项 | 状态/卷/仅未解决筛选、标记已解决、云端下载失败项**重试下载**、全选/批量重试/批量解决 |
| 其他 | 审计 / 卷 / 卷管理 / 凭据 / Secret / 同步冲突 / Mesh / Hub / 配置 |
| 交互 | 全屏控制台（96vw×92vh）、左侧分区导航、深链 `#/console/<tab>` 与 `#/system/<tab>`（2026-12-09 两域拆分；任务表在 `#/transfer`）、Esc 关闭、≤820px 响应式 |
