<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# sproxy 配置参考

sproxy 的运行参数由 4 个来源合并而成，**优先级从高到低**：

1. CLI 旗标（`--addr`、`--storage-root`）
2. 环境变量（前缀 `SPROXY_`，例如 `SPROXY_ADDR=":18083"`）
3. 配置文件 YAML（`--config sproxy.yaml`，默认 `sproxy.yaml`）
4. Default()（`pkg/server/config/config.go`）

配置文件不存在时不报错，仅使用环境变量与默认值。

**环境变量覆盖全部配置项**（2026-12 起）：键名归一规则是把配置路径的 `.` 换成 `_` 并大写，
例如 `logging.max_size` → `SPROXY_LOGGING_MAX_SIZE`、`tls.enabled` → `SPROXY_TLS_ENABLED`。
集合字段（`volumes` / `alerts.rules` / `api_keys.keys` 等）不支持 env 展开，唯一例外是
`SPROXY_API_KEYS`（`name:key[:permission]` 逗号分隔，供 Helm Secret / compose 注入）。
形态保证由 `cmd/sproxy/internal/sproxycfg/env_override_test.go` 的
`TestEnvOverridesEveryConfigField` 锁定（遍历 300+ 个标量字段逐个断言 env 生效）。
实现见 `cmd/sproxy/internal/sproxycfg/env_override.go` 的包注释（含 viper `AutomaticEnv`
为何只对「已知键」生效的实测分析）。

## 路径变量与 `base_dir`（跨平台路径配置）

服务端配置支持把**逻辑配置**与**机器物理路径**分离，避免 Linux / macOS / Windows 迁移时满篇绝对路径：

```yaml
base_dir: ${BASE_DIR}
storage_root: data
volumes:
  - name: main
    root: data
  - name: keys
    type: secrets
    extra:
      root: keys
cache_pools:
  - name: main
    storages:
      - path: ${CACHE_ROOT}
tls:
  cert_file: ${CERTS_ROOT}/cert.pem
  key_file: ${CERTS_ROOT}/key.pem
```

- `base_dir`：路径锚点（绝对路径，或相对配置文件目录解析）；**不调用 `chdir`**，启动时一次性把白名单路径字段解析为绝对规范路径。未配置 `base_dir` 时保持旧相对路径语义（相对进程工作目录）。
- 变量语法：仅支持 `${NAME}`（`NAME` 须匹配 `[A-Z][A-Z0-9_]*`）与字面量转义 `$$`；不支持 shell/命令替换、`~` 家目录缩写或 Windows `%NAME%` 语法。操作系统环境变量（如 `HOME`/`USERPROFILE`）不会自动暴露为路径变量，需要以 `SPROXY_PATH_HOME=...` 形式提供或写入 paths 文件（避免无意展开敏感环境变量）。
- 相对值解析：`base_dir` 本身若为相对路径，相对**配置文件所在目录**解析；其他路径字段（以及路径变量展开后的相对值）在设置 `base_dir` 时相对 `base_dir` 解析，未设置 `base_dir` 时保持旧语义（相对进程工作目录）。`base_dir` 解析为绝对规范路径，不调用 `chdir`。
- 变量只展开**已知路径字段**：`storage_root`、`logging.file`、TLS 证书/私钥/CA、凭据 master key / Vault token/CA、Hub / federation 持久化文件与 peer CA、`state_store.dir`、`audit.archive_dir`、`archive.key_file`、`pikpak.*` 目录/路径、`repair_auto_backup_dir`、`resolve_ffprobe_path`、卷 `root` 与 `extra` 中 `root`/`local_root`/`index_snapshot_path`/`meta_cache_dir`/`encrypt_key_file`/`binary_path`、`cache_pools[].storages[].path`。**非路径字段（密钥、token、`secret_url`、未知 extra 等）不展开**。
- 变量来源与优先级（低 → 高）：
  1. 配置文件 `path_vars`（键大小写归一为大写）；
  2. 机器本地路径变量文件：
     - 显式 `SPROXY_PATHS_FILE=/path/to/file`（缺失/读失败即报错）；
     - 否则自动查找配置目录下的 `sproxy.paths.yaml` / `sproxy.paths.yml` / `sproxy.paths.env`（同时存在多个会报错）；
  3. 环境变量 `SPROXY_PATH_<NAME>=...`；
  4. 以内置/配置 `base_dir` 作为相对路径解析锚点（`SPROXY_PATH_BASE_DIR` 可作为 `base_dir`/`BASE_DIR` 来源）。
- `sproxy.paths.yaml` 格式：

  ```yaml
  variables:
    BASE_DIR: /Users/me/sproxy
    CACHE_ROOT: /Volumes/ExternalSSD/sproxy-cache
  ```

- `sproxy.paths.env` 格式（UTF-8、无 BOM；支持 `#` 整行注释、`export ` 前缀、单/双引号去除；不做 shell 展开；兼容 CRLF；引号内 Windows 反斜杠按字面保留，不当作转义符；仅支持整行注释，值中的 `#` 保留）：

  ```dotenv
  # Linux
  BASE_DIR=/home/alice/sproxy
  CACHE_ROOT=/mnt/external/sproxy-cache

  # macOS
  # BASE_DIR=/Users/alice/sproxy
  # CACHE_ROOT=/Volumes/ExternalSSD/sproxy-cache

  # Windows
  # BASE_DIR=C:\Users\alice\sproxy
  # CACHE_ROOT=E:\sproxy-cache
  ```

  推荐把仓库/主配置中的 `sproxy.yaml` 只保留逻辑结构，把每台机器不同的 `sproxy.paths.yaml` / `sproxy.paths.env` 放在配置同目录（不提交到共享仓库，权限建议 0600）；也可用 `SPROXY_PATHS_FILE=/abs/path/to/file` 显式指定，或用 `SPROXY_PATH_<NAME>` 环境变量覆盖单个值。路径含空格/中文时 `.env` 建议用双引号包裹；Windows 路径可写 `C:\Users\...` 或 `C:/Users/...`，两者在 Windows 均可解析。

- 未定义变量、非法变量名、循环引用、未闭合占位符均 fail-closed；变量值可嵌套引用变量（最大深度 16）。
- 推荐跨平台做法：主配置只写 `base_dir` + 相对路径 + 外部挂载点变量；各机器仅维护自己的 `sproxy.paths.yaml` / `sproxy.paths.env` 或环境变量；外部挂载盘使用真实绝对路径，**不建议用 symlink 挂载缓存池/外部卷**。
- 备份/恢复：`backup plan/create` 在路径表达式实际使用变量时把 `path_base_dir` / `path_variables` 快照写入 manifest；`restore plan/apply` 先按旧 `base_dir`+变量把配置路径还原为旧绝对路径，再按 root 映射/`--target-base` 改写为新绝对路径，并从输出配置移除 `base_dir`/`path_vars`（避免新环境缺变量启动失败）。使用 `--portable-config --paths-out` 时保留 `base_dir: ${BASE_DIR}` 与相对字段/单变量模板；映射后落在新 `base_dir` 内的绝对路径字段会改写为相对路径，已被 paths-out 接管的变量以及 `path_vars` 中的绝对旧路径默认值会被移除并写入 paths-out，避免旧主机绝对路径残留。无变量/base_dir 的旧配置行为保持不变。
- `config migrate` 对原始 YAML 做模板语法校验（占位符闭合/变量名）但不要求本机已提供路径变量值，因此可在生成/分发跨平台主配置时安全使用；启动/备份仍 fail-closed 解析所有被引用的变量。

### 跨平台迁移使用建议（实测经验）

- **主配置只写逻辑路径**：`base_dir: ${BASE_DIR}` + 相对字段（`storage_root: data`、卷 `root: data`）；真正随机器变化的目录/外接盘放 `sproxy.paths.env`（或 `.yaml`）或 `SPROXY_PATH_*`，**不要**把 `paths` 文件提交到共享仓库，建议权限 0600。
- **跨系统备份/恢复流程**：在源机器 `backup create`（自动记录 manifest `source_os` 与 `path_base_dir`/`path_variables`）→ 复制归档到目标机器 → `restore apply --target-base <新机器目录> --portable-config --paths-out <目标机器 paths 文件>`。Windows↔Linux/macOS 互转已验证：旧 Windows 路径按 Windows 语义匹配根目录映射（大小写不敏感、`/` 与 `\` 兼容），旧 POSIX 路径按大小写敏感匹配；恢复后配置保留 `base_dir: ${BASE_DIR}`、相对字段与 `${VOL_ROOT}`/`${CACHE_ROOT}` 模板，新绝对路径只落在生成的 paths 文件中。
- **旧的纯绝对路径配置也能 portable 化**：归档配置未使用 `base_dir`/`path_vars` 时，给出 `--target-base` 即可让 `--portable-config` 合成 `base_dir: ${BASE_DIR}`，并把落在目标 base 内的绝对字段（如 `storage_root`、卷 root、cache 池）改写为相对路径；不在新 base 内的外部绝对路径保持绝对，需要在目标机器手工确认/调整。
- **外部文件（TLS/密钥等）**：`--include-external-files` 归档的外部文件恢复到目标 base 下的 `external/files/NNNN`；portable 模式下若原表达式（如 `${CERTS_ROOT}/cert.pem`）无法保留原后缀，会改写成相对路径 `external/files/NNNN` 并输出 warning，不再把新绝对路径写进主配置；真实跨系统 TLS 恢复已实测 HTTPS `/healthz=OK`。
- **Windows 目录联接（junction）/reparse point**：备份时按不安全绝对链接目标 fail-closed 拒绝并提示（junction 不支持归档；请移除或替换为普通目录/相对符号链接）；普通 Windows 符号链接（相对目标）可归档，恢复权限限制见下。
- **归档加密密钥的跨平台权限**：Windows 创建归档时使用 `--encrypt-key-file`，把同一 32B 密钥文件拿到 Linux/macOS 恢复时，需先放到 POSIX 文件系统并 `chmod 600`（WSL 从 `/mnt/c` 看到的 drvfs 文件常呈 0666，会触发“权限过宽”拒绝；直接复制到 Linux 文件系统后 chmod 即可）。错误信息会提示 `chmod 600 <path>`；密钥文件禁止位于备份 root 内且必须恰好 32 字节。
- **`restore apply` 单次完整预校验**：`restore apply` 在 prepare/plan 阶段完成一次完整归档校验与摘要核对后，使用该 plan 直接进入事务提取（`ApplyRestoreWithPlan`）；提取阶段仍逐条校验 tar 结构、大小、sha256、mtime、config 摘要与 gzip 尾部，避免大归档被完整预校验读取两遍（提取仍需读取归档内容一次）。
- **备份一致性边界**：备份是离线文件级拷贝而非文件系统原子快照（不使用 VSS/LVM）；复制时校验大小/mtime 未变并在提取/校验阶段按 manifest 校验大小/sha256/mtime，但**无法检测**「大小与 mtime 完全相同且备份过程中被原地改写」的极端并发写；严格一致场景请先停写/静默存储与外部挂载再执行 `backup create --verify`。外部 StateStore/集群状态需由运维独立生成快照并通过 `--external-state-snapshot` 纳入；特殊文件/junction 等不支持条目会 fail-closed 拒绝，不会静默遗漏。
- **`restore apply` 报告**：`--json` 报告包含 `archive_sha256`（提供 sidecar/`--sha256` 时）与 `paths_out` 字段，文本输出打印 `sha256：...`（如有）与 `paths-out -> <路径>`；若数据/配置已成功切换但随后写 `--paths-out` 失败，错误会明确说明恢复已完成并列出 bindings，便于人工补写。
- **restore 辅助路径互斥**：`restore plan/apply` 拒绝归档、`--config-out`、`--journal`、`--paths-out` 任意两者使用同一路径（避免恢复时互相覆盖，特别是 `--force` 下 paths-out 覆盖配置/归档）；并校验它们都不位于任何恢复目标 root 内。
- **restore 目标/辅助路径父目录可写预检**：`restore plan/apply` 预检除挂载点/剩余空间外，还会在 POSIX 平台检查目标、`--config-out`、`--journal`、`--paths-out` 的父目录（最近存在祖先）是否可写/可访问（`W_OK|X_OK`），避免归档校验与解包完成后才因只读父目录失败；Windows ACL 无法由权限位可靠判断，仍由 staging 实际写入时报错。
- **restore journal 路径唯一性与互斥校验**：读取 journal 时拒绝重复、冲突或互相包含/重叠的路径（任意 target / staging / pre_restore / config 路径不得相等也不得互相嵌套），防止被篡改或损坏的 journal 让回滚误删/误移其它目标；同时预校验所有 target/config 的 state 是否合法（未知状态直接拒绝，不进入会部分回滚的流程）。
- **`restore recover --dry-run`**：只读校验并读取 journal，输出 archive/archive_sha256/目标数/是否含配置摘要，不修改目标、staging、journal，也不创建锁文件；用于崩溃后确认回滚对象，确认后再执行真实 `restore recover`。
- **`.pre-restore-*` 备份保留策略**：`restore plan/apply --pre-restore-keep N`（默认 0 = 保留全部不清理）在成功恢复后，对每个目标/配置路径旁的历史 `.pre-restore-*` 备份仅保留最新 N 份（按 `.pre-restore-<时间戳>` 排序，当前新备份计入 N），其余安全删除（只读目录树先解除只读，仅处理严格匹配命名且时间戳可解析的条目）；恢复失败/回滚不清理，清理失败只写 warning 不改变恢复成功状态。
- **进度输出 `--progress`**：`backup create --progress`、`backup verify --progress`、`restore plan --progress` 与 `restore apply --progress` 会向 stderr（独立于 `--json` stdout）按约 1 秒节流输出进度行（entries/files/dirs/symlinks/hardlinks/total_bytes/current=root/path）；首次事件立即输出，短任务也能看到；大文件（≥8 MiB）复制/校验期间按约 8 MiB 步长额外回调字节进度；回调仅报进度，失败/错误不影响归档、校验或恢复结果。
- **`backup verify` 报告元信息**：`VerifyReport`（JSON/文本）新增 `source_os`、`created_at`、`archive_sha256`（实际磁盘摘要，即使 `--allow-no-sha256` 也输出）与 `archive_bytes`，与 `backup create --json` 口径一致；文本输出打印 `sha256` 与 `archive_bytes`。
- **`backup create --verify`**：归档写入提交后立即用 `VerifyArchiveFileWithOptions` 完整校验内容/manifest/sha256（多读一遍归档，默认关闭）；自检失败会删除刚提交的归档且不落 sidecar，避免把损坏归档当成功结果。
- **`backup create` 告警输出**：`--include-external-files` 未纳入的外部文件（如 `logging.file`、卷 `binary_path`）、动态卷/缓存池缺失等 plan warnings 会随 `backup create --json` 的 `warnings` 字段及文本输出 `warning:` 行显式呈现（不再只在 verify/manifest 中可见）。
- **备份/校验/恢复摘要统计**：`backup create --json` 增加 `archive_bytes`、`source_os`、`created_at` 与 `stats`（`entries/files/dirs/symlinks/hardlinks/total_bytes`）；`backup verify --json`、`restore plan --json` 与 `restore apply --json` 均输出同一口径 `stats`，文本输出也打印统计行，便于大备份核对与审计（`total_bytes` 为归档内普通文件内容字节数，硬链接不重复计数）。
- **文件类型标准化（跨平台）**：归档 manifest 条目类型只允许 `file`/`dir`/`symlink`/`hardlink`；符号链接目标统一存为正斜杠相对路径并做越界/绝对路径校验（Windows 的 `C:\...`/UNC 目标拒绝），旧的带反斜杠目标归档在恢复时自动规范化；FIFO/socket/设备等特殊文件在备份时 fail-closed 拒绝，不进入归档。
- **权限位跨平台归一化**：Windows 不提供 POSIX 权限语义，Windows 源归档统一记录普通文件 `0644`（只读 `0444`）、目录 `0755`（只读 `0555`）、符号链接 `0777`，避免把 `0666`/`0777` 带到 Linux/macOS；旧 Windows 归档（manifest 仍为 `0666`/`0777`）恢复到 POSIX 时按同口径归一化并在 `restore plan` 输出 warning；POSIX 源文件的可执行位在恢复到 Windows 时不保留（plan 会告警）。
- **目标平台限制（`restore plan` 告警，不静默降级）**：`--target-os windows`（或 Windows 本机恢复）发现符号链接会告警需管理员/开发者模式权限；硬链接要求目标文件系统支持硬链接（NTFS/ReFS；FAT/exFAT 会失败）；setuid/setgid/sticky 特殊权限位在 Windows 不保留语义会告警。跨系统迁移含链接/特殊权限的目录前先看 plan warnings。
- **沿用 `.env` paths 输出**：`--paths-out` 建议命名为 `sproxy.paths.env`（Linux/Windows/macOS 通用，含空格/中文路径用双引号）；换行等无法安全表达的路径值会 fail-closed，请改用 `.yaml/.yml`。
- **直接使用 `sproxy` 服务时**：启动参数用 `--config <主配置>`；同目录自动发现 `sproxy.paths.env`，也可以 `SPROXY_PATHS_FILE` 或环境变量覆盖；切换机器只替换 paths 文件/env，不改主配置。
- **不要依赖**：`~`、`%USERPROFILE%`、shell 环境变量展开、symlink 挂载外部盘；外部盘直接写真实挂载路径变量（如 `VOL_ROOT=/Volumes/ExternalSSD/...`、`C:\Volumes\...`），未挂载时 restore 的目标预检会 fail-closed。

## 服务端配置（`sproxy.yaml`）

完整字段一览：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `addr` | string | `:18083` | HTTP 监听地址（`host:port` 或 `:port`） |
| `config_version` | int | `1` | 配置 schema 版本（缺省/历史无此键 = 1）；高于当前二进制支持版本时拒绝启动；升级用 `sproxy config migrate` |
| `base_dir` | string | (空) | 可选路径锚点；设置后配置白名单路径字段的相对路径按它解析为绝对路径（不 chdir）；未设置保持旧 cwd 语义；可用 `SPROXY_PATH_BASE_DIR` / `${BASE_DIR}` |
| `path_vars` | map[string]string | (空) | 路径变量默认值（键归一为大写）；可被机器本地 paths 文件与 `SPROXY_PATH_<NAME>` 环境变量覆盖 |
| `storage_root` | string | `./storage` | 多租户存储根目录，自动创建。同一 `storage_root` 同一时刻仅允许一个服务实例：启动时持有 `<storage_root>/.__locks/server.lock` 排他进程锁（`.__` 内部目录不参与租户扫描；优雅重启经 fd 继承锁） |
| `owner_quotas` | map[string]ByteSize | (空) | 按 owner 配额上限：显式 owner > `"*"` 默认 > 0（不限制）。值支持人类可读大小（`"5GiB"`/`"2GB"`）或纯数字字节 |
| `meta_audit_interval` | duration | `0`（关闭） | **周期元数据审计**间隔：>0 时调度器按周期对每个支持 `MetaAuditor` 的卷跑 `meta-audit`，把 `missing_chunks`（数据分块在远端丢失）/`unreadable` 结论登记为事项（`blob_chunk_missing`，`needs_human`）。**默认关闭**：全卷审计要遍历所有容器 meta，外部网盘上有分钟级成本。典型值 `24h` |
| `max_upload_bytes` | ByteSize | `1 GiB` | 普通（非分块）上传请求体上限（roadmap P0 恢复可配；`0`/缺省 = 1 GiB 默认，超过 413） |

| `resolve_ffprobe_path` | string | 空（走 PATH 的 `ffprobe`） | `/api/resolve` 媒体探测所用的 ffprobe 路径；探测失败只让 `width/height/resolution` 留空，**不影响**解析 |
| `disable_resolve_probe` | bool | false（= **默认启用**） | 显式关闭解析时的媒体探测；用 `disable_` 反义命名以保证零值即默认开启 
| `repair_resolve_source` | bool | `false` | 自动修复时允许把 `meta.source_url` **解析成直链**（需注册解析器，如 pikpak）。仅当 `repair_auto_backup_dir` 非空时生效 |
| `issues.tick_budget` | int | `0`（⇒ 20） | 待处理事项**单轮**最多执行多少条（与按 kind 轮转共同保证公平） |
| `issues.item_timeout` | duration | `0`（⇒ 3m） | 待处理事项**单条**执行超时：一条卡住不得吃掉整轮（2026-12-08 真机教训：单条超时缺失时 tick 从 5min 涨到 45min） |
| `issues.max_attempts` | int | `0`（⇒ 5） | 单条重试上限，达上限转人工 |
| `repair_account_area` | bool | `false` | 修复缺失分块时走 **pikpak 账号区**（转存分享 → 取直链 → 修完删副本）。匿名分享直链只开放部分数据（实测 56.9%）故需要它。**会临时占用网盘空间**；转存是异步的，服务端轮询定位（详见 `docs/cli.md`「账号区修复的内部序列」） |
| `repair_auto_backup_dir` | string | 空（**关闭自动修复**） | 缺失分块自动修复的备份根目录；非空时**所有来源**（审计 / 读路径 / 写后断言）发现的 `blob_chunk_missing` 事项都标记 `retryable`（先备份再写）；卷不支持自愈时执行器返回「不适用」⇒ 立即转人工、不消耗重试额度 |
| `repair_source_allow_hosts` | []string | `[]`（禁用） | 允许作为「补缺失分块」远端源的主机白名单；空 = 禁用（fail-closed），只允许 https 且必须支持 Range |
| `max_file_meta_bytes` | ByteSize | `10 MiB` | 文件自定义 meta（`FileMeta.Extra`）完整 JSON 序列化后的上限；`x_` 自定义字段支持嵌套 map/array，只受此大小限制；`0`/缺省 = 10 MiB |
| `registration` | {disable: bool} | `disable: false` | 注册开关：`false`=允许注册（默认）；`true`=禁止注册（仅存量用户，无法新增） |
| `registration.force_totp` | bool | `false` | `true` 时 register 走 TOTP 分支——注册不生成 SK 条目，用户须经 `sclient trust login` 录入 GA 密钥后登录拿短命 session SK（DEC-B） |
| `registration.session_ttl` | duration | `7d` | TOTP 登录（`login_type=web`，缺省）签发的 session SK 有效期（D3 服务端控） |
| `registration.cli_ttl` | duration | `7d` | TOTP 登录（`login_type=cli`，`sclient trust login` 回填场景）的 session SK 有效期（D3） |
| `registration.login_fail_limit` | int | `5` | per-AK TOTP 登录失败锁定阈值（U4）：连续失败达此数即进入锁定窗口 |
| `registration.login_fail_window` | duration | `15m` | per-AK 登录失败锁定期（U4）：达阈值后锁定该时长，到期自动解锁 |
| `allow_insecure_loopback` | bool | `false` | 无任何凭据时（ring 空）放行 loopback 来源的 GET/HEAD（仅本地调试；生产勿开） |
| `auth.allow_ips` | []string | (空) | 来源 IP 白名单（CIDR 列表；纯 IP 归一 `/32`、`/128`）。非空 = **认证前 IP 门**：真实客户端 IP 不在任一网段 → `403 forbidden: ip not allowed`（Warn 日志，不落审计）。空 = 不启用（零回归）。生效范围见下方说明 |
| `auth.trusted_proxies` | []string | (空) | 信任的反向代理来源 IP/CIDR（同支持纯 IP）。**仅**命中时才解析 `X-Forwarded-For`（从右向左取首个非信任项）供 IP 门与 per-IP 限流桶键共用；空 = 一律忽略 XFF（防伪造）；畸形/超长/全信任链 → 回落 `RemoteAddr`（fail-closed） |

> **认证前 IP 门生效范围**（`auth.allow_ips` 非空时）：
> - **覆盖**：所有经 `authMiddleware` 的路由（文件组、cloud/audit/config/hub/凭据管理/`/tunnel`、`/dav/` 等）
>   在**认证链最前**先判 IP（未授权来源含合法签名/Bearer 也直接 403，不泄露认证面）；
>   公开凭据端点 `POST /api/credentials/{register,nonce,login}` 与 OIDC/LDAP 登录面同样挂门。
> - **不覆盖**：`/livez`、`/readyz`、`/healthz`、`/version`、`/metrics`、`/ui/`（探活与静态资源须可达）
>   与 `/s3/`（自带 SigV4 验签、不经 `authMiddleware`，打到 `/s3/` 的请求不受本门约束）。
> - **回环不自动放行**：白名单必须显式包含 `127.0.0.1`/`::1`，否则运维本机来源恒 403；
>   启动时对「已启用但未含回环」打印响亮警告（区分于 `allow_insecure_loopback` 语义）。
> - 非法 CIDR → **启动校验拒绝**（fail-closed，不静默忽略）；反向代理部署必须同时配 `auth.trusted_proxies`，
>   否则白名单按直连 IP 判定（代理来源恒 403）。
| `credential_ttl` | duration | `720h` (30d) | 新建 SK 条目有效期（renew 新 SK 用，服务端控 TTL；默认 30d） |
| `credentials.rotation.interval` | duration | `0`（关闭） | 凭据定期自动轮换调度周期：`> 0` 时启用（如 `24h`），`0`/缺省 = 关闭（零回归）。变更需重启进程生效（与 SIGHUP 硬配置同语义） |
| `credentials.rotation.notify_before` | duration | `168h` (7d) | 到期前提前轮换的提前量：SK 到期时间 ≤ now+此值即触发 renew（避免到期当天才换的断链窗口） |
| `credentials.rotation.keep_old` | int | `2` | 轮换后保留的旧 SK 数：>1 时新 SK 生效后旧 SK 在宽限期内仍可用（客户端配置回填前不断签）；超出部分由调度器裁剪删除 |
| `credential_store.encrypt` | bool | `false` | 凭据静态存储加密：`true` = `<tenant>/meta/credentials.json` 以密文落盘（EncryptingStorer 装配）；`false`/缺省 = 明文 JSON（零回归） |
| `credential_store.backend` | string | `aesgcm` | 加密后端枚举：`aesgcm`（缺省，本地 master key AES-256-GCM）或 `vault`（HashiCorp Vault Transit，密钥永不出 Vault）。非法值启动校验拒绝 |
| `credential_store.master_key_file` | string | (空) | aesgcm 专用 master key 文件路径（base64 32B 或 raw 32B）；为空时回落环境变量 `SPROXY_CREDENTIAL_MASTER_KEY`（base64 32B）。`encrypt=true` + backend=aesgcm 且两者皆无时启动失败。生成：`openssl rand -base64 32` |
| `credential_store.vault.addr` | string | (空) | backend=vault 时 Vault 服务地址（http/https，必须）。`encrypt=true` + backend=vault 时缺失启动失败 |
| `credential_store.vault.mount` | string | `transit` | transit engine 挂载路径 |
| `credential_store.vault.key_name` | string | (空) | backend=vault 时 transit 加密 key 名（必须）。`encrypt=true` + backend=vault 时缺失启动失败。**key 需以 `derived=true` 创建**（AAD context 绑定文件身份才生效；非 derived key 忽略 context，见装配冒烟注释） |
| `credential_store.vault.token_file` | string | (空) | Vault token 文件路径（读取后 trim）；为空时回落 `token_env` 环境变量 |
| `credential_store.vault.token_env` | string | `VAULT_TOKEN` | Vault token 环境变量名。`encrypt=true` + backend=vault 且 token_file 与环境变量皆无时启动失败 |
| `credential_store.vault.ca_file` | string | (空) | Vault 自签 CA PEM 路径（可选，默认系统证书池） |
| `credential_store.vault.timeout` | duration | `10s` | Vault HTTP 超时 |
| `credential_store.vault.cache_ttl` | duration | `30s` | decrypt 结果缓存 TTL。设 `0` 无效回落 `30s`（viper 零值歧义——config 层缓存恒默认开，不可显式关；`VaultOptions.CacheTTL` 内部 API 可传 0 关闭，供测试） |
| **logging** | object |  | 进程日志管线（2026-12 新增，**取代**旧的顶层 `log_level`/`log_format`：旧键已删除，不兼容；带旧键的配置需改用本段，启动时会打印 `stale_keys` 迁移告警但**不中断启动**） |
| `logging.level` | string | (空→`info`) | `debug` / `info` / `warn` / `error`；空 = `info`（`debug` 同时打开进程内 telemetry span 调试行——默认 Info 级下 span 静默，见 `docs/architecture.md`「客户端追踪」） |
| `logging.format` | string | (空→`text`) | `text` 或 `json`；空 = `text` |
| `logging.file` | string | (空) | **日志落盘路径**（相对路径按进程工作目录解析）；空 = 仅 stdout（默认）。目录不存在自动创建（0750）、文件 0640。**打开失败是致命启动错误**（fail-closed：绝不静默退回只写 stdout）。配它解决「`nohup ./sproxy &` 后终端日志丢失、无法查看」 |
| `logging.max_size` | ByteSize | `0`（不轮转） | 按大小轮转阈值（如 `"100MiB"` 或纯字节 `104857600`）；`0` = 不轮转。>0 时粒度受 lumberjack 限制为 **MiB**（不足 1MiB 按 1MiB）。**不得写空串**（`""` 会被字节解析器拒绝） |
| `logging.max_archives` | int | `0` | 保留归档份数；**`max_size>0` 时必须 `>=1`**（`0` 会让归档无界增长 ⇒ 拒绝启动）；`max_size=0` 时无意义 |
| `logging.keep_stdout` | bool | `false` | `true` = 文件 + stdout **双写**（前台调试）；`false` = 配了 `file` 就只写文件 |
| `logging.compress` | bool | `false` | `true` = 归档 gzip 压缩（仅 `max_size>0` 有意义） |
| `logging.slow_request_threshold` | duration | `0`（关闭） | 慢请求阈值：请求耗时 ≥ 该值时**无条件**打一条 Info 级「请求完成」。`0`/缺省 = 关闭（仅 5xx 打 Info）。用于在高 QPS 下保留「逐请求 Info」把落盘日志冲掉的问题（设计 §2.3） |
| `max_header_bytes` | int | `1048576` (1 MiB) | HTTP 请求头大小上限 |
| **server_timeouts** | object |  | http.Server 各阶段超时 |
| `server_timeouts.read_header` | duration | `0` | ReadHeader 超时（`"5s"` 风格） |
| `server_timeouts.read` | duration | `0` | 整个请求读取超时 |
| `server_timeouts.write` | duration | `0` | 响应写出超时。**长时流式响应（下载、`/tunnel`、SSE、S3/WebDAV GET）按「单次写入的停滞窗口」生效**：只要持续有写出进展，响应总时长可超过该值；该值内无任何写进展才切断（保留停滞保护）。不要把它当成下载总时长上限——那样会掐断大文件下载，客户端表现为 `decrypt stream: read chunk: unexpected EOF`）。内部实现：`pkg/server.WithSlidingWriteDeadline` |
| `server_timeouts.idle` | duration | `0` | keep-alive 空闲超时 |
| `server_timeouts.shutdown` | duration | `30s` | graceful shutdown 等待活跃请求结束的最长时间 |
| **state_store** | object |  | 状态存储后端（statestore.md §5.3；默认 local 单节点零回归） |
| `state_store.type` | string | `local` | 后端类型：`local`（缺省，单节点私有 JSON，零回归）/ `mongo`（集群共享 DB，F3 片）/ `raft`（未实现，装配拒绝）。集群模式（`cluster.enabled` 或 `type != local`）下凭据等状态切 StateStore（主写副本读，见 cluster-state-migration.md）；`type` 未注册/未实现 → 启动失败（fail-closed，不回落 local） |
| `state_store.dir` | string | (空) | local 专属状态根（`<root>/state` 分片目录）；空 = `<storage_root>/state` |
| `state_store.mongo.uri` | string | (空) | mongo 后端连接串（`type=mongo` 必填，F3 MongoStateStore 消费） |
| `state_store.mongo.database` | string | (空) | mongo 数据库名（F3 默认 `sproxy`） |
| `state_store.mongo.collection` | string | (空) | mongo 集合名（F3 默认 `sproxy_state`） |
| **cluster** | object |  | 集群节点配置（cluster-scaling.md §2.1；空 = 单节点零回归） |
| `cluster.enabled` | bool | `false` | 启用集群节点注册表（共享外部卷形态；true 时 `node_id` 必填，且凭据切 StateStore 后端） |
| `cluster.node_id` | string | (空) | 本节点唯一 ID（`enabled` 时必填；跨节点唯一） |
| `cluster.role` | string | `master` | 节点角色：`master`（主写面，默认）| `replica`（只读副本，需外部共享卷 + 非 local state_store） |
| `cluster.index_resync_interval` | duration | `5m` | 集群索引同步的 resync 兜底周期（Watch 丢事件时全量比对）。`0`/缺省 = 5m；**负值 = 显式关闭 resync**（仅保留 Watch）。未装配 `state_store`（单节点）时整条同步链 no-op |
| `cluster.credential_sign_key` | string | (空) | 集群出口凭证**签发**密钥（64-hex 32B，仅配置凭证时必填）——签发仅持有节点持有；目标节点持同 key 验签授权（出口节点不持有，评审 I1）。签发入口：`sclient cluster credential issue`（本地签发输出 encoded 串） |
| `cluster.credentials` | []object | 空 | 目标节点侧凭证池（`{encoded: "<Credential.Marshal 串>"}`）：按出口节点指纹（Recipient）索引，验签 + 时效 + volume/path 范围授权（替代静态 mesh_readers；空 = 零回归仅静态） |
| **tls** | object |  | TLS 配置 |
| `tls.enabled` | bool | `true` | 启用 TLS。关闭且监听非回环时启动日志会输出「明文暴露」WARN（不阻断，见 `docs/deploy.md` §5） |
| `tls.cert_file` | string | (空) | 证书路径（启用 TLS 时生效） |
| `tls.key_file` | string | (空) | 私钥路径 |
| `tls.auto_tls` | bool | `true` | `true` 时证书/私钥缺失自动生成 ECDSA P-256 自签证书 |
| `tls.cipher_order` | []string | (空) | 被动伪装层（roadmap §5.3 P1）：TLS 握手 cipher 顺序对齐主流 HTTP 栈（如 `[TLS_AES_128_GCM_SHA256 TLS_AES_256_GCM_SHA384]`）。空 = 不覆盖（Go 默认，零回归）；非空生效且启动日志输出启用状态（禁静默降级） |
| `tls.alpn` | []string | (空) | 被动伪装层：ALPN 协议列表（如 `[http/1.1 h2]`）。空 = 不覆盖；非空生效 |
| `idle_padding` | bool | `false` | 被动伪装层：连接空闲填充开关（与 30s 心跳 Ping 独立共存，DPI 难判断连接空闲）。默认关零回归；开启后 mux 周期发填充帧 |
| `tunnel_egress_allow_cidrs` | []string | (空) | **隧道外部转发**（`POST /tunnel` 绝对 URL 分支）的额外 CIDR/IP 白名单。空 = 仅公网单播（回环/私网/链路本地/CGNAT/TEST-NET/保留段一律拒绝，防认证后 SSRF）。需要转发到本机/内网调试服务时显式加入（如 `127.0.0.1/32`）；非法条目启动期 fail-closed。不影响本地路由分支与 relay 出口策略（后者用 `--dial-allow`） |
| `archive.key_file` | string | (空) | 归档加密密钥文件（base64 32B 或 raw 32B，同 credential master key 语义）；`POST /api/archive` 带 `encrypt:true` 时输出 `.tar.gz.aes`（AES-256-GCM 流式分块加密，roadmap P2 加密归档插件化）。空 = 加密归档请求报错（fail-closed） |
| `debug_pprof_enabled` | bool | `false` | 内存观测（roadmap §6 P2）：受认证保护的 `/debug/pprof` 端点开关。默认关零回归（404）；显式开启才暴露 pprof 索引/profile（heap/goroutine/allocs/block/mutex + cmdline/symbol/trace），且必须经 SproxySig/APIKey 认证（未认证 401）——启用状态启动日志可见（安全开关可观测铁律） |
| `metrics_token` | string | (空) | `/metrics` 端点可选访问令牌（roadmap §6 P1 指标深化）：空 = 匿名可读（默认零回归）；非空 = GET /metrics 必须带 `?token=<t>` 或 `Authorization: Bearer <t>`（常量时间比较），否则 401。仅门 /metrics（其它端点不受影响）；token 不随 SIGHUP 重载（重启生效） |
| `apdex_threshold` | duration | `500ms` | Apdex 满意阈值 T（roadmap 11.10-H3 SLO）：`0`/缺省 = 默认 500ms。请求延迟分档 `d <= T` satisfied / `T < d <= 4T` tolerated / `d > 4T` frustrated，输出 `sproxy_apdex` gauge（见 `docs/api.md` §SLO 指标）；启动装配（`SetApdexThreshold`），**SIGHUP 不热载**（重启生效） |
| **rate_limit** | object |  | 速率限制（仅限制 `POST /tunnel` 入口） |
| `rate_limit.enabled` | bool | `false` | 启用 |
| `rate_limit.requests` | int | `10` | 窗口内允许请求数 |
| `rate_limit.window` | duration | `1s` | 滑动窗口大小 |
| `rate_limit.coordinated` | bool | `false` | 多实例协调（共享配额）。开启后按 `backend` 装配共享计数，多个 sproxy 实例共享同一限额，防分散绕过 |
| `rate_limit.backend` | string | `local` | 协调后端：`local`（每实例独立计数，默认）/ `file`（storage 根下 `ratelimit/` 目录原子计数文件，多实例共享；跨进程协调语义在 Linux 上验证，Windows 降级为尽力而为） |
| `rate_limit.endpoints` | map[path]→object | (空) | **per-endpoint 限流**（roadmap 12.1-6）：path → `{limit, window}` 规则表；空 = 不启用（零回归）。精确匹配优先 + `/` 段边界前缀最长匹配（如 `/download` 命中 `/download` 与 `/download/deep`，不命中 `/downloadx`）；无匹配规则透传（只限显式配置的端点，不误伤 hub/mux 长连）。规则非法值（limit≤0 / window≤0）沿用默认化（归 5 / 1s） |
| `rate_limit.endpoints.<path>.limit` | int | (必填) | 该端点在窗口内允许请求数 |
| `rate_limit.endpoints.<path>.window` | duration | (必填) | 该端点滑动窗口大小 |
| `rate_limit.endpoint_default` | object | (空) | 未匹配任何端点规则时的兜底 `{limit, window}`；零值（limit≤0 且 window≤0）= 无兜底（透传） |
| `rate_limit.max_concurrent` | int | `0` | 全局并发上限（同时处理中请求数）；`0` = 不启用（零回归）。并发闸满立即 429，不消耗 per-IP/全局/endpoint 配额。热更新仅生效于新请求，在途请求继续归还旧配额（不泄漏） |
| `rate_limit.bandwidth.enabled` | bool | `false` | 文件级带宽限速（upload/download 传输路径 per-owner 令牌桶）；默认关零回归 |
| `rate_limit.bandwidth.per_owner_bps` | int64 | `0` | 每 owner 限速（bytes/sec）；`<=0` = 不限速（启用时需 >0） |
| `rate_limit.bandwidth.burst` | int64 | `per_owner_bps` | 令牌桶容量（单次突发字节）；`<=0` 回落 = 每 owner 限速（1 秒配额） |

> **空闲信用封顶**（2026-12-31 修）：令牌桶的空闲累积**封顶在 `burst`**（不再无界累积）。
> 此前 refill 不封顶，空闲 0.8s 后可让 4KB/s + `burst=1` 的 4KB 请求只等 ~178ms —— 限速被
> 「空闲时间」免费补回来（CI 上表现为 `TestBandwidthThrottlesDownload` 偶发假缺陷）。
> 需要 `n > burst` 的大额申请仍可一次完成：不足时预支并睡够缺口（不依赖空闲累积）。
| `rate_limit.bandwidth.coord_backend` | string | `local` | 带宽限速跨实例协调后端：`local`（每实例独立 token 桶，默认，零回归）/ `file`（storage 根下 `bandwidth/` 目录原子计数文件，多实例共享 per-owner 字节配额）。**等待语义**：配额耗尽时传输等待窗口刷新（有界 5s，超时按未限速继续，不拒绝请求——与单实例 token 桶慢速行为一致）。跨进程协调在 Linux 上验证，Windows 降级为尽力而为 |
| **审计** |  |  |  |
| `audit.buffer_size` | int | `2048` | 有界内存环形审计缓冲条数（`GET /api/audit` 回看最近操作）；`0` = 关闭（返回空表）；负值非法 |
| `audit.max_size` | ByteSize | `0`（关闭） | 审计日志轮转阈值（roadmap 11.5-⑥，如 `"10MiB"`）：>0 时按文件大小轮转（`audit.log` → `audit.log.1` … `audit.log.N`，保留 `max_archives` 份归档）；`0`/缺省 = 关闭轮转（零回归） |
| `audit.max_archives` | int | `3` | 轮转保留归档份数（`audit.log.1` … `audit.log.N`）；`0` = 轮转即删不留档 |
| `audit.max_total_bytes` | ByteSize | `1GiB` | 审计**全部段（热 + 归档）总字节硬上限**（设计 M1-8 / T8，防磁盘打满）：达上限先删**最旧归档**（有界保留）；删尽仍放不下则有界丢弃新条目（计入 `audit_dropped`，**绝不阻塞业务**）。`0` = 不限（不推荐） |
| `audit.archive_dir` | string | `` | **冷段归档目录**（M4）：非空时**启动期 + 每次轮转后**把**封段**归档到该目录并回收本地封段（可指向挂载的冷卷目录；加密卷由卷自身提供 at-rest 加密）。归档**失败不丢段**（本地保留、下轮重试）。空 ⇒ 不归档 |
| `audit.archive_keep` | int | `0` | 本地**保留**的最新封段数（便于近期查询/排障；`0` = 全部归档） |
| `audit.archive_volume` | string | `` | **冷段归档卷**（M4，优选于 `archive_dir`）：非空时封段写入该卷的 `audit-archive/` 前缀 —— 加密/封装卷 ⇒ 冷段自带 at-rest 加密，容量/配额与普通卷一致；卷名须为**外部/封装/加密卷**（经 `Set.External` 解析；普通本地卷请用 `archive_dir`）。与 `archive_dir` 同时配置 ⇒ **以卷为准**；卷不存在 ⇒ 跳过归档并告警（不静默回落目录）。冷段**读侧**使用同一解析 ⇒ 归档后仍可查询 |
| `audit.disabled` | bool | `false` | 显式关闭审计：读面返回空表、写入 no-op，且**不创建**任何审计目录/文件（与 `buffer_size=0` 的区别：后者只关内存环形缓冲，落盘仍在） |
| `audit.startup.fail_fast` | bool | `false` | 审计落盘/服务装配失败时是否**中止启动**（`true` ⇒ panic ⇒ 进程退出，用于「合规要求审计必须可用」的部署）；**默认 `false` = 降级为仅内存 + Error 告警**（审计绝不阻断启动）。开启可避免「以为有审计、实际没落盘」的静默失效 |
| `audit.enabled` | bool | `false` | **预留（未接线）**：通用 span 审计开关（`pkg/audit`，云下载/转存/加密阶段）；默认关。span sink 目录当前不可配（见下行；默认**用户私有缓存目录**） |
| `audit.dir` | string | (空) | **预留（未接线）**：通用 span 审计 sink 根目录 |
| `audit.archive.enabled` | bool | `false` | **预留**：span 审计**归档默认关**（规格 §4.5 未来扩展——`Archiver` 接口已预留、配置暂未接线）；开启需同时配置 `volume` + `path` |
| `audit.archive.volume` | string | (空) | **预留**：归档目标卷（如 `secretdata://audit`） |
| `audit.archive.path` | string | (空) | **预留**：归档目标卷内路径 |
| `notify.enabled` | bool | `false` | 通知中心开关（roadmap P0）：`true` + 至少一条 rules 时装配（事件 → 渠道路由 + 去抖 + 重试 + 历史）。默认关零回归 |
| `alerts.enabled` | bool | `false` | 阈值告警引擎开关：`true` + 至少一条 rules 时装配（复用 NotifyCenter 渠道；规则 source 匹配 → 状态机去抖 + 恢复通知）。默认关零回归 |
| `alerts.rules[]` | array |  | 告警规则：`{source: "disk_watermark"\|"quota_watermark"\|"volume_degraded"\|"sync_failed"\|"login_locked"\|"nat_failure"\|"checksum_mismatch"\|"slo_error_budget", threshold: 80, channels: ["wecom"]}`——**source 与 channels 均启动期校验（fail-closed）**：`source` 必须是上述 8 个之一（拼错或不存在的 source 会被拒绝——否则规则照常装配、轮询照跑，却永不匹配任何事件）；`channels` 不得为空（否则 `channelsFor` 返回空 ⇒ 永不投递）。`threshold` 的**语义随 source 变**：两个水位源是使用百分比；`slo_error_budget` 是 **burn rate 倍数**（>=1；1.0 = 按预算速度燃烧，需同时配 `slo.objectives`，否则启动期拒绝）；`channels` 名对应 `notify.channels.*`。`nat_failure` = NAT/中继拨号失败（per-peer 去抖，同 peer 后续拨号成功自动发恢复通知） |
| `alerts.poll_interval` | duration | `60s` | 磁盘/配额水位轮询间隔（0 = 关闭轮询只走事件驱动） |
| `slo.objectives[]` | array | (空) | **SLO 错误预算**（2026-12）：`{name, objective, window, steps}`。`objective` 是**目标成功率**（`0.999` = 99.9%，必须 `0 < objective < 1`）；`window` 是滚动窗口（Go duration，如 `720h`；省略 ⇒ 30 天）；`steps` 是分桶数（省略 ⇒ 720，即 1 小时/桶；上限 10000）。**空 ⇒ 不装配**（`/metrics` 整组不输出，请求热路径零成本）；**任一非法 ⇒ 启动期 fail-closed 拒绝**（objective 越界 / window 无法解析 / 重名 / steps 超限）。指标与口径见 `docs/api.md` §SLO 错误预算 |
| `notify.rules[]` | array |  | 路由规则：`{action: "upload"|"*"|..., object: "", channels: ["wecom"]}`——action 精确或 `*`（全部），object 空 = 全部对象 |
| `notify.debounce` | duration | `1m` | 同 action+object+渠道 去抖窗口：窗口内重复事件只发一次（恢复后再次触发再发） |
| `notify.retry` | int | `3` | 渠道发送失败指数退避重试次数（1s/2s/4s...） |
| `notify.ai_advisor.enabled` | bool | `false` | 告警根因建议（LLM）：`true` 且 `api_key_ref` 解析出非空 key 才装配；未解析到 key → Warn 一次并降级固定模板（fail-closed，AI 失败/未启用不影响告警投递）。**重启生效**（SIGHUP 不热载） |
| `notify.ai_advisor.provider` | string | `openai` | `openai` / `anthropic`（Anthropic 走同一 OpenAI 兼容 JSON 形状；未知值回落 `openai`） |
| `notify.ai_advisor.base_url` | string | (空) | 空 = provider 默认（`openai`: `https://api.openai.com/v1`、`anthropic`: `https://api.anthropic.com/v1`）；自建网关可配 |
| `notify.ai_advisor.api_key_ref` | string | (空) | **存放 key 的环境变量名**（如 `SPROXY_OPENAI_API_KEY`）；`enabled=true` 时非法环境变量名启动校验拒绝；key 本体不落 yaml/日志（`api_key` 字段 `yaml:"-"`，仅装配期内存持有） |
| `notify.ai_advisor.model` | string | (空) | 空 = provider 默认（`gpt-4o-mini`） |
| `notify.ai_advisor.timeout` | duration | `10s` | 单次 LLM 请求超时；`<=0` 回落 `10s`（响应体读取上限 64 KiB） |

> `notify.ai_advisor` 生效形态：告警 fire/recover 通知组装后**同步**追加「【AI 建议】」段（建议截断 ≤1000 字）；
> 建议为空（未启用 / 无 key / 网关失败 / 超时）即固定模板原样，绝不吞掉告警。出口走 `pkg/llmgate`
> （`pkg/server/alerts.NewAIAdvisorFromConfig` 装配，`AlertEngine.SetAdvisor` 注入）。
| `notify.channels.wecom.webhook` | string | (空) | 企业微信机器人 Webhook URL（配置后启用 wecom 渠道；markdown 消息） |
| `notify.channels.serverchan.sct_key` | string | (空) | Server 酱 SCT Key（配置后启用 serverchan 渠道） |
| `notify.channels.email.smtp_host` | string | (空) | 邮箱渠道 SMTP 主机（配置 + from/to 后启用 email 渠道；net/smtp 纯标准库） |
| `notify.channels.email.port` | int | `465` | SMTP 端口（465 隐式 TLS） |
| `notify.channels.email.from` | string | (空) | 发件人地址 |
| `notify.channels.email.to[]` | array |  | 收件人列表 |
| `notify.channels.email.username`/`.password` | string | (空) | SMTP 认证（PlainAuth；空 = 匿名） |
| `notify.channels.webhook.url` | string | (空) | 通用 Webhook URL（配置后启用 webhook 渠道；POST JSON `{title,text,object,action}`） |
| `notify.channels.webhook.secret` | string | (空) | Webhook 出站 HMAC 签名共享密钥（roadmap 11.10-⑤）：空 = 不签名（零回归，仅建议内网/受信网络）；非空 = 出站携带 `X-Sproxy-Signature: sha256=<ts>.<hex>` + `X-Sproxy-Timestamp` 头（防伪造回调/篡改；接收侧用同密钥验签）。**仅配置注入，不入审计日志** |
| `notify.channels.webhook.sign_header` | string | `X-Sproxy-Signature` | 签名头名（自定义覆盖） |
| `notify.channels.webhook.timestamp_header` | string | `X-Sproxy-Timestamp` | 时间戳头名（自定义覆盖） |
| `notify.feed_max` | int | `20` | `/api/notify/feed` 最大条目数（roadmap 11.7-⑦）：`<=0` 默认 20，上限 50 |
| `notify.feed_token` | string | (空) | `/api/notify/feed` 可选访问令牌（roadmap 11.7-⑦）：空 = 公开可读（默认零回归）；非空 = GET /api/notify/feed 必须带 `?token=<t>` 或 `Authorization: Bearer <t>`（常量时间比较），否则 401 空 body（防 token 枚举）。feed 会暴露审计信息——生产建议配置。token 不随 SIGHUP 重载（重启生效） |
> 审计**默认落盘**：`RecordAudit` append JSON lines 到 `<默认卷根>/audit/audit.log`（合适位置自动选择，无需配置目录），重启后 `/api/audit` 可查历史；打开失败降级为仅内存（审计绝不阻断启动）。明文 JSON（审计行不含密钥/凭据）
> 通用 span 审计（`pkg/audit`，云下载/转存/加密阶段耗时与字节）与上表并列：每任务独立 sink 文件（`<scopeID>.audit.log` 每行一行 JSON，权限 0600），随任务持久化（`CloudTask.audit`）；归档默认关（`audit.archive.*` 预留未接线，见上表）
>
> span sink 目录 = **用户私有缓存目录** `<UserCacheDir>/sproxy/audit`（Linux 通常 `~/.cache/sproxy/audit`），目录以 0700 创建、拒绝符号链接与非私有权限；取不到私有目录时**审计禁用并告警**（不回落共享 `/tmp`——共享路径可预测，同机他人可预置目录/软链读取或篡改审计）。
| **分块上传** |  |  |  |
| `chunk_size` | int64 | `4194304` (4 MiB) | 服务端推荐分块大小 |
| `max_chunk_size` | int64 | `0` | 仅客户端配置，服务端忽略 |
| `upload_session_ttl` | duration | `24h` | 未完成会话保留时间 |

> **单块请求体上限不可配置**：服务端硬限制为 64 MiB
> （`internal/size.DefaultChunkBodyLimit`，超过返回 413）。
> 此前文档列出的 `max_chunk_upload_bytes` 配置项**从未实现**（config 无此字段、服务端直接使用该常量），
> 且原文档写的默认值 8 MiB 也与实际 64 MiB 不符 —— 2026-12 文档—实现核对后删除该条目。
> 硬限制的理由：防误配导致 413（配小）或 OOM（配大）。
| **cache_pools** | []object | (空) | 远程卷本地**内容**缓存池（静态配置，改动需重启）：池 = 一组本地目录 + 统一水位/淘汰/策略。未声明 = 不启用缓存（零回归）。卷级经 `volumes[].extra.cache` 引用，见「远程卷本地缓存池（cache_pools / extra.cache）」 |

### 多卷存储（volumes / placement）

可选。配置 `volumes` 后启用多卷存储；**不配置 = 单卷零回归**（`storage_root` 单根，
`volumes[0]` 自动合成为默认卷，卷名 `default`）。多卷模式文件寻址 = `(卷, owner, 相对路径)`，
读路径跨卷定位、写路径自动路由、owner 全局配额跨卷合计。

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `placement` | string | `prefer-default` | 自动路由策略：`prefer-default`（默认卷优先，容量满则换下一候选）或 `spread`（卷用量最少优先）。显式 `--volume` / `volume` 参数时忽略 |
| `volumes` | []object | (空) | 卷集合。`volumes[0]` 为默认卷（root 缺省取 `storage_root`；第二卷起必须显式 root） |
| `volumes[].name` | string | (必需) | 卷名（owner 视图/API 中可见标识） |
| `volumes[].root` | string | (卷0=`storage_root`) | 卷物理根目录（装配时自动 `MkdirAll` + `storage.OpenRoot` LAYOUT_VERSION 校验） |
| `volumes[].vol_capacity` | int64 | `0` | 本卷容量上限（0 = 不限）。auto 路由按容量换卷（每卷独立容量池）。值支持人类可读大小（`"100GiB"`）或纯数字字节 |
| `volumes[].acl.mode` | string | `deny` | 卷 ACL 模式：`deny`（黑名单，`owners` 列出的 owner 禁止）或 `allow`（白名单，仅列出的 owner 允许）。缺省 `deny` + 空 `owners` = 默认开放（兼容旧单根） |
| `volumes[].acl.owners` | []string | (空) | ACL 名单。空名单在 `deny` 下全部放行、在 `allow` 下全部拒绝 |
| `volumes[].mirror_to` | string | (空) | 镜像目标卷名（可选，单目标兼容，仅本地卷）：非空时本卷 user 桶内容按 `mirror_interval` 周期复制到该目标卷（源保留、目标幂等覆盖一致副本；不一致覆盖收敛）。指向自身/不存在卷/成环 → 配置校验拒绝 |
| `volumes[].mirror_targets` | []string | (空) | 多副本镜像目标卷列表（roadmap 3.3 P2 多副本演进）：一个源卷周期复制到 N 个目标卷（多副本冗余）。与 `mirror_to` 互斥（同时设置 → 校验拒绝）；每目标要求存在/非自身/不重复/无环。空 = 关闭（零回归） |
| `volumes[].tier` | string | `hot` | 冷热分层（roadmap 3.3 P1）：`hot`（热卷，新文件默认落位）/ `warm`（中间档：hot 卷超龄/超大的文件先降到这里，再按 warm 档**独立阈值**（`max_age_warm`/`min_size_warm`）继续降到 `cold`；warm 卷文件被读时自动回迁 hot）/ `cold`（冷卷，自动降级目标 + 读时回迁源）。缺省空串 = `hot`（零回归）。非法值 → 配置校验拒绝 |
| `volumes[].retention.version_ttl` | duration | `0`（关闭） | 卷级版本保留期（roadmap 11.7-⑨）：> 0 时按版本创建时间清理本卷 version 桶超龄版本（只读/清理本卷，不跨卷合并），优先于全局 `versioning.retention`。`0`/缺省 = 关闭（版本清理仍随全局配置，零回归） |
| `volumes[].retention.share_ttl` | duration | `0`（关闭） | 卷级分享过期兜底：> 0 时按分享创建时间清理本卷超龄分享（即使 expire_at 未到），与 share-cleanup 的 expire_at 语义并存。`0`/缺省 = 关闭 |
| `volumes[].retention.audit_ttl` | duration | `0`（关闭） | 审计日志保留期（**仅默认卷生效**）：> 0 时按龄截断默认卷审计内存 + 落盘窗口（非默认卷配置 → 装配 Warn + 忽略）。`0`/缺省 = 关闭 |
| `volumes[].retention.gc_interval` | duration | `0`（关闭） | 卷级保留期清理周期：> 0 且至少一个 TTL 非零时启动周期任务（与 `mirror_interval` 同构；取各启用卷最小间隔）。全 TTL 零而仅配 gc_interval → 配置校验拒绝（空转任务）。`0`/缺省 = 关闭周期 GC（可手动触发） |
| `mirror_interval` | duration | `0`（关闭） | 卷镜像周期任务间隔：`> 0` 且任一卷配了 `mirror_to` 时启用（ticker + 停止通道，与 `versioning.gc_interval` 同构）；`0`/缺省 = 关闭（零回归） |
| `index_save_interval` | duration | `5m` | 搜索索引快照**周期全量**保存间隔（roadmap 2.3 P0 持久化增强）：`> 0` 时周期落盘 `<meta>/index/<owner>.json`（重启载入免全量 WalkDir）；`0` = 关闭周期全量保存（零回归）。**注意**：与写后 debounce（固定 1s 只落变更 owner，崩溃窗口 ≤1s）独立——关闭本项不影响 debounce 落盘 |
| `tier_policy.interval` | duration | `0`（关闭） | 冷热分层自动降级扫描间隔：`> 0` 时启用周期任务（ticker + 停止通道，与 `mirror_interval` 同构），按两级链降级：hot 卷满足条件 → warm 卷（无 warm 卷则直降 cold），warm 卷再按自身阈值 → cold；`0`/缺省 = 关闭（零回归） |
| `tier_policy.max_age_hot` | duration | `0`（不限龄） | hot 卷文件最大存活时间：mtime 超过此值且 size ≥ `min_size_hot` 才降级。`0` = 不限龄（仅按大小降级） |
| `tier_policy.min_size_hot` | size | `0`（不限大小） | hot 卷文件最小大小阈值：size 超过此值且 age ≥ `max_age_hot` 才降级。`0` = 不限大小（仅按龄降级）。**至少一个阈值非零**降级才可能发生 |
| `tier_policy.max_age_warm` | duration | `0`（不限龄） | **warm 卷专属**最大存活时间：mtime 超过此值且 size ≥ `min_size_warm` 才从 warm 降到 cold。`0` = 不限龄（仅按大小降级）。与 `max_age_hot` 相互独立（warm 档**不会**复用 hot 阈值） |
| `tier_policy.min_size_warm` | size | `0`（不限大小） | **warm 卷专属**最小大小阈值：size 超过此值且 age ≥ `max_age_warm` 才降级。`0` = 不限大小（仅按龄降级） |
| `volumes[].extra.encrypt` | bool | `false` | **卷根 at-rest 加密**（仅本地卷）：`true` = 落盘字节经 AES-256-GCM 分块加密（覆盖**文件内容**与**经 `storage.Root` 落盘的卷内元数据台账**——搜索索引快照、用户标签、校验和台账、云任务状态、分享与计量台账；加密卷上由**该卷**透明加密、封印区间写入恒拒，逐项见设计 §8.17 起；`meta/` 桶的 **sidecar** 记录密文哈希，保持明文），用户访问恒见**明文**——`/download`（含 Range）、`/download/chunk`、S3 网关 GET/HEAD/PUT/multipart、WebDAV、分享、整文件上传、分块上传（finalize 单遍加密落位）统一透明加解密；**块写**是随机定位写、与 GCM 不兼容 ⇒ 加密卷显式拒绝（替代路径：分块上传/整文件上传）。`encrypt=true` 但缺 `encrypt_key_file` → 启动 fail-closed。**卷内 `secrets/` 目录（含 per-owner 默认 secrets 桶 `<owner>/meta/secrets/`、显式声明的 secrets 卷、pikpak 主密钥）同样经 Root 加密落盘**；`?ciphertext=1` 可按需导出**存储原样密文**（此时 size/`Content-Range` 按密文坐标，且不回明文 checksum；备份/迁移/带外校验） |
| `volumes[].type`（wrapper 类型，如 `secretdata`/`secrets`）+ `extra.source` | string | — | **封装卷**（通用封装机制）：声明占用某个已装配卷的根/子目录，并由注册的**封装处理器（wrapper）**提供变换后的访问（如 `secretdata` 加密）。封装后**源目录在源卷侧被封印**：任何直连写操作（建/写/删/改名/链接，含移入移出）恒拒（409），默认读按「不存在」处理（404）且父目录列举过滤；封装卷自身经服务器处理读写（不受封印影响）。**源可为本地卷或外部/远端卷**（`s3`/`baidupcs`/`pikpak`/`cluster`/`secretdata`…）：外部源卷的封印经 FS 级封印装饰器套在**装配处**（所有 `be.FS()` 调用者自动继承），封装卷自身取未封印特权视图。**owner 限定声明**（`<owner>/<bucket>/<sub>`）在源卷上的封印**足迹覆盖全部保留功能桶**（user/meta/cloud/archive/chunk/version/trash/backup 的同名子树全部封印）——封装卷的 sidecar/版本等写入落在这些桶，足迹与「封装卷可触达的键集合」同源。**enclosure 是内部装配机制，不是一种对外卷类型**：唯一声明形态是 **wrapper 类型 + `extra.source`**（`extra.wrapper` 缺省 = 卷类型本身）；用户面推荐写**嵌套语法**（wrapper 类型 + `extra.target: "<卷>/<子目录>"`，见 §3.8/Web UI 建卷表单），装配层翻译出上述声明词汇后走同一装配路径，**卷描述 Type 保持 wrapper 类型** ⇒ 协议（`SchemeOf`）/分类（wrapper）/API 回显全部按 wrapper 语义。**`volumes[].type: enclosure` 不是可写类型**：配置校验（`Config.Validate`）与建卷 API（`POST /api/volumes/user`）均 fail-closed 拒绝并提示改用 wrapper 类型 + source/target |
| `volumes[].extra.source` | string | (空) | 封装源声明 `"<源卷名>:<子路径>"`（**子路径可空 = 整卷封装**：空子路径产生**整卷封印**——源卷内任意路径的直连读写被拒（写 409 / 读按 hidden 404，`source_read_mode: readable` 时为只读透视），封装卷经服务器处理照常读写；因整卷封印也覆盖服务端内部桶（meta/secrets 等），**整卷封装只应指向专用卷**）。**子路径为卷根相对**：客户端可达路径恒为 `<卷根>/<owner>/<bucket>/<rel>`，故要保护客户端可达区间须写 `"<源卷>:<owner>/user/<子路径>"`；封印按声明注入卷根，并在每个租户子根按等价翻译注入（首段等于该租户 owner 时剥去）。首段不得为保留功能桶名（user/meta/…）。源卷必须已装配（本地卷或另一个封装卷=嵌套；跨外部卷当前装配期显式拒绝）；同一 `<源卷>:<子路径>` 不得被两个封装卷声明、不得自封装/成环（嵌套深度上限 8）——违反均启动失败 |
| `volumes[].extra.wrapper` | string | (空) | 封装处理器（wrapper）注册名。**冗余键：恒等于卷类型本身**——唯一声明形态是「wrapper 类型 + `extra.source`」（`type: secretdata` 的封装卷 wrapper 恒为 `secretdata`）。装配层翻译（`pkg/server.TranslateNestedDecl`）**不再书写该键**；显式写出时须与卷类型一致，否则启动失败（`ErrWrapperMismatch`，fail-closed：不允许「卷描述类型」与「实际处理层」分裂）。未注册 / 不匹配均 fail-closed。处理层只改字节，不承担封印与配额：封印由源卷注入、配额由装配层 `capacity.WrapBackend` 包装（封装卷链上最外层实现者即物理字节报告者 ⇒ 封装卷上限按**真实物理占用**判定，不受逻辑大小放大绕过） |
| `volumes[].extra.source_read_mode` | string | `hidden` | 源卷侧读语义：`hidden`（默认，404 + 列举过滤）或 `readable`（**只读透视**：可读原始存储形态，便于卷迁移/带外核对；**写仍绝对禁止**） |
| `volumes[].extra.allow_direct_url` | bool | `false` | 是否允许封装卷视图透传后端 302 直链。默认 `false`：**禁止客户端直连源存储**（直链会绕过服务器处理，读到密文/原始形态） |
| `volumes[].extra.max_bytes` | size | `0` | 封装卷自身上限（`0` = 不设自身上限，**继承源卷池约束**）。封装卷容量池挂在有效源卷池之下（父链聚合、同一字节不双计） |
| `volumes[].extra.encrypt_key_file` | string | (空) | at-rest 加密密钥文件路径（raw 32B 或 base64 32B）。`encrypt=true` 时必填（缺失启动失败）；与 `credential_store.master_key_file` 同语义，`openssl rand -base64 32` 生成 |
| `volumes[].extra.cipher` | size | `64KiB` | at-rest 加密的分块大小（仅 `encrypt=true` 时生效；非法值 fail-closed）。预留给未来多算法选型——当前仅 `aes-256-gcm` 一种 |
| `volumes[].extra.*` | object | (空) | 后端类型特有配置（外部后端构造器读取，如 baidupcs 的 `bduss`/`baidu_root`/`binary_path`/`upload_core`（后者：空=auto 内核优先；legacy=只用既有路径；nucleus=只用内核；`upload_concurrency`：每卷同时进行的上传动作数上限，**缺省/0=不启用（不额外限流）**，显式 1..32 才启用，越界 fail-closed——防"块级并发 × 分片并发 × 卷数"叠乘触发网盘风控（建议值 4））、s3 的 `endpoint`/`bucket`/`access_key`/`secret_key`）。**含凭据的键在 `GET /api/volumes` / `GET /api/volumes/user` 回显时被打码** |

配置示例见 `config.example.yaml`。

**API / 客户端**：

- `GET /api/volumes`（auth + per-owner）→ `{volumes: [{name, mode, capacity, usage, allowed}]}`
  仅返回当前 owner 允许的卷（ACL 收紧卷绝不列出）。
- `POST /api/volumes/move?from_volume=<v>&to_volume=<v>&filename=<rel>`（同 owner 同相对路径跨卷迁移）。
- `POST /api/volumes/copy?from_volume=<v>&to_volume=<v>&filename=<rel>`（同 owner 同相对路径跨卷复制，**保留源**；目标同 rel 已存在且 checksum 一致 → 200 幂等，不一致 → 409 不覆盖）。
- `POST /api/volumes/rebalance?from_volume=<v>&to_volume=<v>&max_bytes=<n>`（卷再平衡：把 from 卷文件按大小降序逐文件迁到 to 卷，直到 max_bytes 用尽或无可迁文件；max_bytes 缺省=0 不限。单文件失败跳过，尽力而为；同 rel 并发由 uploadingFiles 锁串行化）。
- upload / download / list / stat / delete / rename 支持可选 `volume` 参数（upload 表单字段、
  其余 query）；缺省 = auto（无卷语义 / 服务端自动路由）。
- 上传成功响应头 `X-Volume` 标识落盘卷；`/api/files` 列表文件条目带 `volume` 字段。
- sclient：`volumes` 子命令（可见卷 + 用量）、`upload --volume` / `list --volume` /
  `download`/`delete`/`meta` 可选 `--volume`、`mv --to-volume <卷>`（跨卷 move）。
- WebUI：文件行卷 badge + 监控弹窗「卷」仪表 + 上传「卷」下拉（`/api/volumes` 驱动；
  未配 AK/SK 时仪表优雅降级，不破坏无认证浏览）。

**版本管理与多卷注意**：`versioning.max_versions` 按**卷目录**独立计数——跨卷 `move`
后，留在源卷的版本仍然可见（版本字节不随文件迁移），但不会被源卷的新覆盖写触发修剪，
故可见版本数可能超过 `max_versions`。如需收紧请手工 `DELETE /api/versions` 清理。

`versioning.retention`（保留期，duration）可按版本创建时间清理历史版本：超过保留期的
版本在每次写路径清理（`SaveVersion`/restore 顺带执行）时删除；`versioning.gc_interval`
（周期 GC 间隔）可额外启动一个周期任务，按保留期扫描 owner 视图各本地卷版本目录（含
非默认卷；owner 发现覆盖仅在非默认卷落盘的租户）（两者默认 0 = 关闭，零行为变化）。

### 远程卷本地缓存池（cache_pools / extra.cache）

> 2026-11-27 落地。设计：`docs/designs/2026-11-27-remote-cache-volume.md`（历史设计；本文是现行事实源）。
> 与 `volume_state`（list 目录视图 / checksum 派生值缓存）是**两个不同子系统**：本节的缓存是
> **文件内容**副本，`volume_state` 是**元数据/目录视图**缓存。指标前缀也刻意区分
> （`sproxy_remote_cache_*` vs `sproxy_volume_cache_*`，见 [api.md](./api.md)）。

远程卷（webdav / sftp / ftp / s3 / baidupcs / federated 等）开启后，文件读写经本地缓存池加速：
完整条目与远端路径 1:1 落盘，区间读按 4 MiB 对齐窗口落部分条目；本地空间不足按 LRU 淘汰。
**核对判据保守**：**否定结论一律需要连续两轮核对佐证**——「远端不存在」（`MissingRounds`）
与「远端内容已变」（`StaleRounds`，判据是后端报的 size / mtime 偏离基线）各自首轮只计数、
**不删**，成功核对即把两者一起清零（交替抖动不会互相抵消）。后端 `Stat` 返回**空条目**按
「不可判定」处理（保留条目）。理由：外部网盘的元信息查询与大小都可能瞬时不可靠/滞后
（启动期索引未就绪尤甚），一轮判定即删会清空有效缓存（2026-11-30 生产实测：5 条被误删 4 条；
2026-12-01 起陈旧路径同样改为双轮，此前它仍是单轮判定）；
**缓存是加速器、不是真相源**：打开/写盘失败、容量不足、淘汰中、策略拒绝等一律回源或直传
（fail-open），不中断业务；**区间读越出「远端 Stat 报的大小」同样 fail-open 直读**；**远端大小探测（Stat）失败且 inner
具备区间能力时也 fail-open 直读**（外部网盘大小可能滞后/近似、直接 Stat 甚至不可靠，缓存不得
据此把本来可读的读变成失败；无区间能力时保留原错误，不做整文件放大。2026-11-30 生产实测修正）；后台核对按远端大小（及可得的 mtime）判陈旧（两轮后清出）。**本地副本不做
内容级校验**（读命中不重算摘要）——字节级损坏靠远端核对/`pkg/files` 巡检发现，属已知边界。

**直传成功后的缓存失效**：本层放弃写穿、把内容交给底层直传且远端已成功的分支
（容量预检/选盘失败、策略 `nocache`）会**连同 `awaiting_upload` 一起**清掉该对象的整份缓存条目
（对象精确，不误伤 `p/xxx`）——本次字节已决定远端内容，旧 `awaiting_upload` 描述的是被覆盖的
数据。这与「写事务失败时保留 `awaiting_upload`」不矛盾：后者远端没变。副作用之一是该分支不再
让外层可信卷的写后交叉校验读到合成大小（否则会删掉刚落的 sidecar，使该对象从此无校验）。

**无主状态产物会被告警**（2026-12-04）：启动时扫描 `<storage_root>/meta/cache/`，把**基名不属于任何
已声明池**的状态文件（`<base>.json` / `<base>.d/` / `<base>.awaiting_upload.json` /
`<base>.access.json`）汇总成一条 WARN。只报告不删除 —— 删除由「用同名重建池时自动清理」
（`CreatePoolRuntime`）或人工完成。

**静态池配置**（`cache_pools`，改动需**重启进程**）：

> **Web UI 创建/删除池**（2026-12-01）：控制台「缓存池」分区的「新建缓存池 / 删除」经
> `POST /api/cache/pools`、`DELETE /api/cache/pools/{name}`（**admin**）完成，**立即生效**
> （Open → Rebuild → 淘汰 worker，无需重启）。UI 创建的池持久化到
> `<storage_root>/meta/cache-pools.ui.yaml`（声明式，0600，原子写），启动时在 YAML 之后合并、
> **同名 YAML 声明优先**；因此 YAML 池不能经 API 删除（403，必须改配置文件）。
> 运行期新建的池立即登记声明卷集合并可被随后创建的卷（含 `extra.cache.pool` 用户卷）直接引用；
> 运行期绑定 `PUT /api/volumes/{name}/settings/cache` 的 `pool` 覆盖写入
> `<storage_root>/meta/cache-bindings.ui.yaml`（独立于池声明的卷绑定覆盖，重启自动恢复）。
> 删除池的守卫：仍被卷引用（含运行期绑定）⇒ 409；池内存在 `awaiting_upload`（唯一副本）且未 `force` ⇒ 409。
> 同一分区还提供**条目浏览器**：按卷/状态/路径前缀过滤、查看单条目内容片段（hex + ASCII，
> 任意 `offset`/`length`，上限 64 KiB；密文卷此处即密文）、删除单条目（精确匹配，
> `awaiting_upload` 需 force）。全部操作仅 admin 可见/可调用，变更均写业务审计。


| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `cache_pools[].name` | string | (必填) | 池唯一标识，同时是状态库文件名（`<storage_root>/meta/cache/<name>.json`）⇒ 必须是合法路径段名（拒绝空/分隔符/Windows 保留名/`..`） |
| — | — | — | **缓存盘根独占要求**（启动强校验，2026-11-29）：读路径在 Windows/js 上是 `Lstat → Open`（无 openat 等价物），其「检查后换成链接」窗口由「盘根只允许服务账号写」兜底。**Unix**：目录权限不得含 group/other 写（推荐 `0700`）；**Windows**：DACL 不得向「宽派主体」（Everyone / Users / Authenticated Users / INTERACTIVE / LOCAL / 任意域 Domain Users·Domain Computers）授予写类访问，且 sproxy **自建**目录时会写入 protected DACL（仅当前账号 + SYSTEM）阻断继承。**升级前手工创建的目录**（`umask 022` ⇒ `0755` / 普通用户默认 ACL）会被判不可用 ⇒ 该池降级为**无缓存**并记 Warn，请先 `chmod 0700`（Unix）或收紧 ACL（Windows，可用 `icacls <path> /inheritance:r /grant:r "<服务账号>:(OI)(CI)F" "SYSTEM:(OI)(CI)F"`）。**父目录亦须独占**（可被整体替换根目录的写者同样绕过校验）；sproxy **自建**目录时会一并收紧**本次新建的祖先链**（Unix 由 `MkdirAll(0700)` 保证，Windows 逐个写入 protected DACL），但**预先存在**的祖先不在校验/收紧范围内，须由部署方保证。**覆盖边界**：Windows 校验识别的是常见宽派用户主体（World / Users / Authenticated Users / INTERACTIVE / LOCAL / 任意域 Domain Users·Domain Computers），**不覆盖**自定义域组（RID>1000）、AppContainer（`S-1-15-2-*`）与 capability（`S-1-15-3-*`）的写授权（把它们也判为宽派会对运维预建的合法 ACL 大面积误伤）。**运维警示**：自建目录（含自建公共父目录）的 DACL 绑定**首启账号**，**更换运行账号后，旧的自建缓存根对新账号不可写（该盘降级为无缓存并 Warn，fail-open 非业务中断），请删除并重建缓存根**或手工收紧 ACL；**多实例/多账号共享同一父目录时，须由运维预先创建该父目录并授予各实例访问权**（预先存在的祖先不会被收紧；否则后来实例在该父目录下新建盘根会被前者的独占 DACL 挡住而静默无缓存）。 |
| `cache_pools[].storages[].path` | string | (必填) | 本地缓存盘**绝对路径**：必须是真实目录（符号链接拒绝）；不存在时要求最近的已存在上级是目录（可创建）。**不得与 `storage_root` 或任何卷根重叠**（防缓存文件落进卷命名空间被当成用户内容）；同一物理目录不得被两块盘/两个池共用或互相嵌套（启动校验 fail-closed）。**另须由服务账号独占**（见下方「缓存盘根独占要求」条目） |
| `cache_pools[].storages[].max_bytes` | ByteSize | `0` | 该盘缓存占用硬上限；`0` = **动态盘**（按物理可用量选盘，`watermark` 不适用；每 1m 探测一次可用量，探测失败按「未知」处理而非「已满」） |
| `cache_pools[].max_bytes` | ByteSize | `0` | **池级总量口径**（0 = 各固定盘之和）：**仅用于 `max_entry_bytes` 的缺省推导**（池容量 1/4），**不进选盘、也不参与用量展示**——`GET /api/cache/pools` 的 `capacity` 按各盘 `max_bytes` 累加。需要池总量硬约束时请把额度分摊到各盘 |
| `cache_pools[].watermark` | float | `0.9` | 每块**固定盘**水位（已用/上限）：选盘要求 `< watermark`，淘汰目标 = `floor(max_bytes × watermark) − reserve_min`。必须 ∈ (0,1)（显式 `0` 与「未配置」不可区分 ⇒ 归一为 0.9） |
| `cache_pools[].storages[].max_bytes`（满水位） | — | — | 选盘要求 `Used+size+reserve_min ≤ max_bytes×watermark`；**达到水位后新窗口不落盘**（读取仍回源，后台淘汰 1m 周期释放后再回填），日志每分钟 WARN「无可写缓存盘」。未配置 `reserve_min` 时淘汰 worker 预留 **10% 头部空间**（`used > limit−headroom` 即淘汰到 `limit−headroom`），避免「正好卡在水位、既不能分配也不触发淘汰」的死区。真机案例（2026-12-06）：512 MiB 池用到 90% 后重复 4 MiB 读恒 miss；把 `max_bytes` 提到 8 GiB 后第 2 次读命中（5.37 s → 0.57 s）。 |
| `cache_pools[].reserve_min` | ByteSize | `0` | 每次分配额外保留字节（非负）。每块固定盘还要求 `reserve_min < floor(max_bytes × watermark)`（否则淘汰目标为 0 = 会清空该盘，启动 fail-closed） |
| `cache_pools[].max_entry_bytes` | ByteSize | `0` | 单条目上限；`0` = 池容量 1/4（池容量为 0 = 全动态盘 ⇒ 不限）。超限条目**直传不缓存** |
| `cache_pools[].ttl_verify` | duration | `24h` | 后台抽样核对周期（worker ticker）；`0`/缺省 = 24h，负值非法。**没有「关闭核对」的零值语义**（显式 0 无法与缺省区分）。条目级 `policy[].ttl` 只改变「该条目何时到期核对」，worker 仍按本周期巡检 ⇒ **短 TTL（< `ttl_verify`）最多晚一个周期**才被核对 |
| `cache_pools[].verify_budget` | int | `0` | 每轮最多核对的条目数；`0` = 按条目数自动（以 24h 覆盖全量、速率上限 8/s），负值非法 |
| `cache_pools[].default_action` | string | `cache` | 未命中任何用户规则时的动作：`cache` / `nocache` |
| `cache_pools[].policy[]` | []object | (空) | 用户规则（内置规则**恒先生效且不可覆盖**：非 `user` 桶（meta/trash/version/chunk/…）、`.meta` sidecar、配额账本、`.sproxy-` 预留前缀一律 `nocache`）。字段见下 |
| `policy[].match` | string | (必填) | RE2 表达式，**子串匹配**（要整串语义自行写 `^...$`）。**空串当前不报错**：空正则匹配一切路径（等价 catch-all 规则，优先级按 `priority`）——校验只要求可编译，**当前不收紧**（空正则匹配全部路径；`pkg/volume/cache` 侧同样不拒绝） |
| `policy[].min_bytes` / `.max_bytes` | ByteSize | `0` | 体积**闭区间**（0 = 该侧不限；负值非法） |
| `policy[].action` | string | (继承) | `cache` / `nocache`（空 = 继承 `default_action`） |
| `policy[].part` | string | `window` | 缓存粒度：`window`（4 MiB 对齐窗口，区间读用）/ `whole`。**`whole` = 只缓存完整条目**：整文件 `OpenRead` 仍缓存完整条目；Range 读**不再新建**窗口 Part 条目，miss 时**直读请求区间**（不整文件回填、不落盘）。**已存在的 Part 条目仍可命中**（历史 `window` 写入或 secretdata 窗口直写的内容有效）——`whole` 只停新建、不废读。密文源（secretdata 目标卷）建议保持 `window`（`whole` 会让窗口级缓存退化为直读，装配期一次性 Warn）。**无 `RangeReader` 的后端**上，`whole` 的每次窗口 miss 都会整文件 `OpenRead` + 跳过前缀（不落盘），重复 Range 读的成本随文件增大而线性上升 |
| `policy[].priority` | int | `0` | 降序排序键；同值按声明顺序；首命中即停 |
| `policy[].ttl` | duration | `0` | **条目级核对到期时间**（0 = 不额外限制：每轮都是候选，节流由池 `ttl_verify` 的 worker ticker 承担；负值非法）。语义：条目在 `LastVerifyAt + ttl` 之前**跳过**后台核对，到期后进入候选并按**到期时间**优先核对（`verify_budget` 截断时先核最早到期者）。核对一致刷新 `LastVerifyAt`；不一致/远端不存在走既有陈旧/缺失处置。**TTL 不是硬删除定时器**——删条目仍只由核对不一致 / LRU / 显式 purge 触发；`awaiting_upload` 豁免 |

路径/水位/规则校验全部 **fail-closed**（非法配置拒绝启动，不静默归一）：缓存目录落到卷根或
`storage_root` 内、淘汰目标退化为 0 等错误配置的后果分别是「用户可见污染」与「清空整盘」。

**卷级开关 `volumes[].extra.cache`**：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `extra.cache.enabled` | bool/null | 声明即开启 | `extra.cache` 段存在但**未写** `enabled`（或写 `null`）= **声明即开启**；显式 `enabled: false` 才是初始「纯透传」（装饰器仍存在，可运行期再开启）。`enabled: true` 必须同时给 `pool` |
| `extra.cache.pool` | string | (必填) | 引用的池名，必须已在 `cache_pools` 声明（悬空引用启动 fail-closed）；可被运行期设置 `PUT /api/volumes/{name}/settings/cache` 的 `pool` 覆盖（覆盖优先，`pool: ""` 恢复基线；覆盖写入 `meta/cache-bindings.ui.yaml`） |
| `extra.cache.persist_private` | bool | `false` | 允许**私密卷**（加密卷 / 非直链外部卷）内容落本地明文缓存。`false` 时该卷仍保留装饰器但策略对明文路径**恒 nocache**（读透传）——密文前缀子树（secretdata 目标）在请求期实时判定，运行期新建/删除 secretdata 立即生效 |
| `extra.cache.cipher_prefixes` | []string | (空) | **显式声明「只有密文」的子树前缀**（如 `["s"]`）。用途：`secretdata` 的内容目标不在 `<owner>/user/...` 之下时（既有布局 `target: <卷>/s`），自动推导的密文放行判据恒不命中 ⇒ 该卷缓存永不生效。校验 **fail-closed**：每个前缀必须落在某个 `secretdata` 卷的**封印子树**内（enclosure 封印后只有 wrapper 能写 ⇒ 内容只能是密文）；卷不是任何 wrapper 的内容目标、或前缀落在封印子树之外 ⇒ **拒绝启动**。结构约束：非空、相对路径（无 `.`/`..`）、不以 `.meta` 结尾、不命中 `.sproxy-` 预留段；空前缀（整卷）不放行（整卷请用 `persist_private`）。 |
| `extra.cache.purge_on_disable` | bool | `false` | 运行期经 `PUT .../settings/cache` **显式 `enabled=false`**（不区分前值，重复关闭同样触发）时**同步**清理该卷 `clean`/`unverified` 条目，**保留 `awaiting_upload`**（唯一本地副本，只能补传或 `POST /api/cache/purge` force 处置）；用户卷条目按 `(owner,name)` 哈希物理段匹配（不再漏清）。启动绑定/重启收敛**不触发**；清理失败不使 PUT 失败（告警 + 审计 `purge=error:<类别>`）。不配置时关闭不删条目（重新开启即复用） |

- **未接线声明**：无。`purge_on_disable`、`policy[].part` 与 `policy[].ttl` 均已接线
  （语义见上表；关闭开关的清理行为与 PartWhole / TTL 的运行时语义以表格为准）。
- **`extra.cache.pool` 缺省**：段存在但没写 `pool` 且没写 `enabled: true` 时**启动不报错**，
  但该卷不会被装饰（引用不到池 ⇒ 不缓存）；`enabled: true` 缺 `pool` 则启动 fail-closed 拒绝。
- 本地卷忽略 `extra.cache`（本身已是本地 I/O，无收益）；未知卷 / 包装卷（`secretdata` / `secrets`
  等封装卷自身）不装饰——封装卷对外是解密视图，缓存会落明文；请把 `extra.cache` 配到其**源卷**。
- **secretdata 源卷的密文放行**：从 `type: secretdata` 的 `extra.target`（`<卷>/<子路径>`）
  与 `extra.source`（`<卷>:<子路径>`）自动推导「密文可缓存」的前缀，**无需 `persist_private`**，
  但**只接受非空且自身属于 `user` 桶的路径前缀**；`extra.secret_url` 指向的密钥卷**永不**登记
  （那里是密钥材料，缓存它=复制密钥明文）。登记是**请求期实时判据**（不固化在装饰时刻），
  运行期新建 secretdata 立即生效、删除 wrapper 立即撤销该前缀（同一前缀被多个 wrapper 引用时
  按引用计数，删光最后一个才撤销）。用户面（用户卷）声明的前缀**首段必须等于调用者 owner**，
  跨租户前缀 fail-closed（一次性 Warn + 不登记）。**整卷 target / `source: "<卷>:"` 不自动放行**——封装
  足迹对整卷跳过形态校验，无法证明该卷密文专用 ⇒ 需要整卷缓存时对该目标卷显式
  `extra.cache.persist_private: true`（否则装配期一次性 Warn 并忽略）。
- **多卷共池：受支持**（布局 v1 起，2026-11-30）。缓存物理路径**含卷名段**：
  完整条目 `<盘根>/<卷名>/<owner>/...`、部分条目 `<盘根>/.sproxy-parts/<卷名>/<路径>.W...`、
  中间文件 `<盘根>/.sproxy-staging/<卷名>/...` ⇒ 同池多卷写同一相对路径互不覆盖、互不串读。
  - 撤销了历史限制：静态校验的「一池一卷」（`validateOneVolumePerCachePool`）与运行期
    装饰守卫（`poolOccupiedByOtherVolume`）、开启路径的同池互斥 409 均已移除。
  - 卷名不得命中缓存保留前缀（`.sproxy-`，大小写不敏感）：`EntryRef.Validate` 拒绝，避免
    卷名别名到 `.sproxy-parts/` / `.sproxy-staging/` 内部命名空间。
- **目录清理是自动行为**（2026-12-03）：**每次**删除条目文件（淘汰 / 失效 / purge / 用户删文件 /
  staging 收尾 / 重建清理残留）之后**当即**逐级删除空父目录 —— 无需重启、无需手工清理、无需
  额外的运维步骤。池计数 `EmptyDirsPruned`（`GET /api/cache/pools` 的 `ops.empty_dirs_pruned`、
  `fs-stat` 的 `summary.pruned_dirs`、`sclient cache doctor` 输出）给出累计清理数，便于确认
  自动行为真的在发生。
  清理边界：停在
  `<卷名>/` 或 `.sproxy-*/<卷名>/`，命名空间根与卷段保留）。删目录只用 `Remove`（非空即停）
  ——并发写入可能刚在同一目录建了新条目，`RemoveAll` 会连带删除（数据丢失）。
  **历史残留由启动重建自动回收**（重建期池拒绝写入 ⇒「目录为空」的判定是确定的；运行期做
  `find -type d -empty -delete` 反而可能删掉并发刚建的空目录）。重建日志的
  `empty_dirs_pruned=N` 给出本轮回收到数量。staging 命名空间内**容器路径链**的空目录同样回收
  （历史中间文件删除后留下的壳），但末段形如 `*.sproxy-staging.<nonce>.tmp` 的目录**保留**
  —— 那不是本层创建的，重建对 staging 的既有语义是「只清形状匹配的普通文件，其余原样」。

- **`.sproxy-parts/` 是正常缓存内容，不是临时文件**：策略 `part: window` 的池里，**全部**
  条目都是部分（窗口）条目 ⇒ 该目录含有缓存主体（生产实测 115 文件 / 442 MB，与状态库
  115 条一一对应）。判断「是否有垃圾」看的是状态库条目数与文件数是否一致，而不是目录名。
  真正会被反复创建/删除的是 `.sproxy-staging/`（上传中间文件，正常时为空）。

- **旧布局迁移**（从「物理名不含卷名」升级）：状态库清单带 `layout` 字段（缺省 0 = 旧布局，
  1 = 卷名段布局）。`Rebuild` 在 `layout==0` 时执行一次性迁移：
  - 状态库每条记录：新路径不存在且旧路径文件存在 ⇒ 同盘 rename 到新路径。
    `clean`/`unverified` rename 失败 ⇒ 丢弃记录（可重建）；`awaiting_upload` rename 失败 ⇒
    **保留旧文件**并在记录上标 `LegacyPath`（读路径与补传对这类条目**先试新路径、再试旧路径**
    双路径兜底），旧文件不丢；下次启动重试搬正。
  - 盘上无记录的旧布局文件：按声明卷尽力归属（单卷池直接归属，多卷池只接受唯一可推断者），
    可归属则迁到新路径并登记 `unverified`；不可归属删除（缓存盘根是专有目录）。
  - 全部相关盘成功处理后才写 `layout=1`；存在不可用盘（含本次未挂载的盘）、子目录不可读
    或状态库缺失/损坏（布局不可判定）时保持 0，下次启动重试，且**不按启发式删除盘上文件**
    （安全侧）。迁移幂等。
  - **已知残留风险**：`declared==0` 的用户卷专用池若状态库**丢失了某卷的全部记录**且盘上
    仍有 `<卷名>/...` 文件，这些文件首段不在可接受卷名集合内 ⇒ 常规扫描按孤儿删除
    （缓存内容可自愈重填，不丢远端真相）。旧布局下「owner 名恰与某卷名相同」时 likewise
    可能被误认作新布局（无记录佐证）——升级前建议确认状态库健康。
- **核对 worker 的条件**：后台新鲜度核对回调以 `cache.EntryRef`（含 Owner/Volume/Path）为参数，
  实现按 `ref.Volume` 经 `VolumeView` 解析对应卷视图 ⇒ **同池实际被装饰卷 ≥1 即启动**，多卷共池
  （含运行期用户卷）同样能收敛 `unverified → clean`（旧实现回调只有 rel，多卷只能停核对、容量
  只增不减）。卷视图不可用时该条目不判定（保留记录），绝不用别的卷的远端事实判它。
- **池不可用语义**：池重建失败、或缓存盘被其它进程占用（Unix 非阻塞 `flock` 命中即**禁用整池**）
  ⇒ 引用该池的卷继续**直连远端**（fail-open）；此时该卷不暴露 `cache` 设置分区，写分区返回 `405`。
  缓存盘全部打不开时池降级为「零可用盘」，服务照常启动。Windows 无跨进程文件锁实现（启动日志
  显式 Warn，仅进程内互斥）。
- **关闭语义**：`enabled: false` 立即停止命中/回填/写穿（读透传）；默认**不删除**已落盘
  条目，`awaiting_upload` 补传不受开关影响。若卷声明 `extra.cache.purge_on_disable: true`，经
  `PUT .../settings/cache` **显式 `enabled=false`**（不区分前值）时额外**同步**清理该卷
  `clean`/`unverified` 条目（保留 `awaiting_upload`，条目多时请求会较慢）；启动绑定/重启收敛
  不触发清理，清理失败不影响设置生效（告警 + 审计 `purge=error:<类别>`）。

**运行期开关（通用卷设置分区）**：

- `GET /api/volumes/{name}/settings` 的 `cache` 分区回显 `enabled`（实际生效值）、`pool`、
  `effective_source`（`runtime` / `baseline`）与 `baseline{enabled,pool,persist_private,purge_on_disable}`。
- `PUT /api/volumes/{name}/settings/cache` **只接受 `enabled`**（body `{"enabled": true|false}`）；
  `pool` / `persist_private` 是**声明式基线**——它们在构造装饰链时固化，热改需重建装饰链 ⇒
  以只读基线条目展示，修改需改配置并**重启**。持久化键 `cache/<卷名>`（与 `volume_policy/` 分离）；
  首次读写设置时会**惰性绑定本地兜底 StateStore**（默认单机部署即可持久化），只有缓存装配本身
  不存在时该分区才不暴露。CAS 冲突返回 `409`。
- 详见 [api.md](./api.md)「卷详情与设置分区」与「远程卷本地缓存池（`/api/cache`）」。

**状态与恢复**：

- 状态库为**多文件快照**（节点本地；各文件均 `tmp`+rename 原子写；可丢弃、启动重建）：
  `<pool>.json` 是清单（版本 + 代数 `gen` + `locals_complete` + 分片名单；只对分片名集合构成
  提交点），`<pool>.d/<N>.json` 是按盘索引分片的主快照（**独立子目录**，与任何池的主文件名
  不同域），`<pool>.awaiting_upload.json` 是 `awaiting_upload` 条目的**该代完整键集**独立小文件（主库再大/
  再损坏也不影响补传依据），`<pool>.access.json` 是 `accessAt` 侧文件。写序恒为
  **awaiting_upload → 分片 → 清单**；载入仅在「清单健康 + 声明 `locals_complete` + 侧文件健康且
  代数相同」时以侧文件为权威（缺席 = 非 `awaiting_upload`，相关记录降为 `unverified`），其余组合
  一律**保守合并**（出现即 `awaiting_upload`），绝不丢弃非空侧文件。载入采用**流式解码**并按
  200 万条数上限截断：任何超限/中途损坏都保留已解出的条目并告警（**绝不**整库丢弃——旧单文件
  实现在 40 万条目（约 78 MiB）时会整库丢弃，导致 `awaiting_upload` 被重建登记为
  `unverified(Rebuilt)` 后永不补传）。v2 平铺分片布局（`<pool>.s<N>.json`）升级时按不兼容处理：
  缓存元数据由启动重建恢复，`awaiting_upload` 由侧文件保守合并保护（一次性换取代价）；旧平铺分片
  由本池清单点名，在升级后**首次成功落盘**时一次性删除并 Warn（不永久占用状态目录）。启动重建
  的临时文件清理同时覆盖状态库目录与 `<pool>.d/` 分片子目录，且只命中本池前缀。持久状态只有
  `clean`（与远端一致，可淘汰）/ `unverified`（重建后未核对，**不可淘汰**）/ `awaiting_upload`
  （已落本地、远端未成功，**不可淘汰、必须补传**）。
- 启动重建：状态库记录与物理事实一致（索引 + size + mtime）时**保留原状态**（含 `clean`）；
  快照丢失/损坏、记录与物理不一致、或盘上有文件而库中无记录时才建为 `unverified`（**绝不假定
  `clean`**）。中间文件（`.sproxy-staging/`）在重建时清理；`unverified` 由后台核对收敛。
- **落盘节奏**：变更默认**合并落盘**（标脏 → 30s flusher 一份快照），但 `awaiting_upload` 提交
  **同步落盘**——它是唯一本地副本，若等合并窗口，进程在窗口内崩溃会使快照缺该记录，重启重建把
  物理文件登记为 `unverified(Rebuilt)`，核对 salvage 后仍受幽灵保护 ⇒ 永不补传。`awaiting_upload`
  是低频路径（仅远端写入失败时），热路径（读回填 / 写穿成功）收益不受影响。**纯读命中只推进
  `accessAt`**（写 `access.json` 侧文件，丢失只影响 LRU 精度），不重写主快照——
  `GET /api/cache/pools` 的 `ops` 分区与 `/metrics` 的 `sproxy_remote_cache_*` 可验证
  「access 落盘增长而主快照落盘不动」。
  退出与运维入口（`Pool.Close`、`PurgePrefix`、`Rebuild`、核对/补传的状态迁移）一律同步收尾。
- `awaiting_upload` 补传经**完整装饰链**的卷视图反向上传：容量账本、可信卷 sidecar、volumestate 失效齐全；
  **不产生 files 域 checksum 台账 / 审计事件**（补传不经 `pkg/files`；台账由后续读路径/巡检回填）。
- **已知边界：部分 `awaiting_upload` 可能永久滞留**。写穿收口时 `RemoteExisted` **保守记 true**（远端
  `Stat` 错误一律按「可能存在」），且多数远端后端不提供 checksum 能力 ⇒ 这类条目既不会收敛为
  `clean`、也不可被淘汰。运维出口：`GET /api/cache/volumes/{name}` 看 `awaiting_upload` 条数与**原因**
  （`remote_existed` / `rebuilt` / `missing_local_hash` / `pending_upload`），确认远端内容正确后
  调 `POST /api/cache/purge`，**JSON body** 写 `{"volume": "<卷名>", "force": true}` 显式丢弃本地副本
  （`force` 只从 body 解码，query 参数不被解析）。
- **staging 与瞬时占用**：`StagingProvider`（中间文件落缓存池 `.sproxy-staging/`）当前只在
  `baidupcs` 且其 `extra.local_root` **未配置**时注入；同时外层写穿 tee 也会回填缓存 ⇒ 外部上传
  场景存在**瞬时 2× 池占用与写放大**（已知取舍，消除需后续把 provider 与 CachedFS 收口到同一
  staging，未排期）。cloud 转存 / 备份 / 归档转存 / 分块上传在途文件**未接入**该 provider（仍用
  各自既有临时目录）。`CommitStaging` 的语义前提是**远端写入已成功**（与写穿一致）。
- **新鲜度边界**：读命中不回源校验；后台按 `ttl_verify` 抽样 `Stat` 比对——大小（及可得的远端
  mtime 基线）不一致 ⇒ 成组删条目，远端 **明确不存在** ⇒ 删除（`rebuilt` 且从未核对过的完整
  条目改写为 `awaiting_upload` 保留，可能是唯一副本），`Stat` 真错误 ⇒ 条目保留（远端抖动不得删缓存）。
  跨节点/外部工具修改在 TTL 窗口内可能读到旧副本。presign/直传完成后由装配层显式失效对应前缀
  （避免直传覆盖后读到旧副本，最长 `ttl_verify`）。
- **`span_cache_dir` 迁移**：secretdata 旧键 `span_cache_dir` / `span_cache_bytes` 已从库 API 删除
  （BREAKING）；启动期仅在**内存**映射为专用池 `legacy-<密文目标卷>`（单盘 = 旧目录，预算缺省
  512 MiB，与旧实现同值）并为目标卷派生 `extra.cache{enabled:true,pool:"legacy-…"}`（不写回配置）。
  目标卷已有显式 `extra.cache` ⇒ 新配置优先；整卷密文目标**不自动开启**（安全默认，需显式
  `persist_private`）。旧目录内容**不迁移、不删除**，仅作为新池盘位；旧格式条目在重建时跳过。
- 观测：`/metrics` 的 `sproxy_remote_cache_*`（与 `sproxy_volume_cache_*` 不同子系统）、
  `GET /api/cache/pools`、`GET /api/cache/volumes/{name}`、`POST /api/cache/purge`，见
  [api.md](./api.md)。`cache_pools` 与 `extra.cache` 均**不随 SIGHUP 热载**（需重启；
  运行期仅 `enabled` 可经设置分区切换）。

### 统一任务调度器（`scheduler`）

可选（默认关闭，零回归）：version-gc / trash-gc 两个**维护型**周期任务收敛到统一
调度器（`pkg/server/scheduler.go`），upload 清理 / share 清理同样经它装配（间隔
1:1 保留：upload 10m / share 5m / trash `gc_interval` 默认 1h / version
`gc_interval`）。

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `scheduler.maintenance_window.enabled` | bool | `false` | 维护窗口开关（默认关 = 恒执行，零回归） |
| `scheduler.maintenance_window.start` | string | (空) | 窗口开始 `"HH:MM"`（24h）；`end <= start` 视为跨午夜 |
| `scheduler.maintenance_window.end` | string | (空) | 窗口结束 `"HH:MM"`（24h）；`end <= start` 视为跨午夜 |

维护窗口语义：窗口外 `MaintenanceOnly` 任务（version-gc / trash-gc）跳过执行；
upload 清理（防泄漏优先级高）与 share 清理不受窗口限制。启用后 start/end 必须为
合法 `HH:MM`（非法值配置校验拒绝，fail-closed）；未启用时非法值被忽略（零回归）。

### 内容寻址去重（`dedup`）

可选（默认关闭，零回归）：`dedup.enabled: true` 时，上传按 SHA-256 checksum 查重——
同 owner 同卷已有同内容 → **硬链接零拷贝** + 引用计数台账（`<meta>/dedup.json`，原子
持久化，重启恢复）。

| 字段 | 类型 | 默认值 | 说明 |
|------|------|--------|------|
| `dedup.enabled` | bool | `false` | 内容寻址去重开关：`true` 时同内容上传硬链复用（配额只计首份物理占用）；`false`/缺省 = 每份独立存储（零回归） |

- **安全边界**：台账 per-tenant（owner 隔离，跨 owner 不合并）；只同卷硬链（跨卷不合并）
- **删除语义**：删除一个引用 → 摘除台账引用（inode 链接数 -1，其余引用数据保留）；
  引用计数归零才真正释放 inode 与配额
- **覆盖写**：覆盖旧内容先摘旧引用，再登记新 checksum 引用（旧内容若仍有其它引用则
  inode 保留）
- **硬链接限制与回退**：硬链接依赖文件系统支持（本地卷均支持；FAT/exFAT 等不支持硬链接的
  文件系统上，去重命中时 **自动回退普通复制**——内容完整复制、台账仍登记引用计数、配额按
  实际占用量计（复制形态 = 每文件独立物理，双计），上传不报错；下次同内容上传仍尝试硬链接
  （FAT 持续失败则持续回退复制，幂等）

### Gzip 压缩

服务端自动为 JSON 响应启用 gzip 压缩（当客户端 `Accept-Encoding` 包含 `gzip` 时），
无需额外配置。二进制文件下载流不做压缩。

### 云端下载（cloud_download_*）

服务端离线下载任务（`POST /api/cloud/download` 等，见 [api.md](./api.md)「云端下载」）配置：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `cloud_sync_threshold` | int | `20971520` (20 MiB) | 同步模式阈值（当前 handler 提交时大小未知恒异步，字段保留供未来按大小同步） |
| `cloud_downloader` | string | `http` | 云端下载器名称（当前仅内置 http 实现） |
| `cloud_max_concurrent` | int | `3` | 最大并发下载数 |
| `cloud_transfer_concurrency` | int | `3` | 转存并发上限（独立于下载槽；0/缺省 = 与 cloud_max_concurrent 相同） |
| `cloud_max_batch_urls` | int | `100` | 批量/组下载单次最大 URL 数，超过服务端返回 400 |
| `cloud_task_ttl` | duration | `24h` | 完成任务保留时间，过期自动清理 |
| `cloud_task_record_ttl` | duration | `0`（永不删除） | **任务记录**保留期（与产物保留期分离）：产物按上面两项到期清理后，记录（session JSON，体积极小）仍可列表/查询（大小/校验和/来源/结果）；置 `artifacts_removed` 标记后只剩「换链接重下」可用（下载端点返回 410）。显式设为 >0 时按「产物清理时刻 + 该值」删记录 |
| `cloud_failed_task_ttl` | duration | `7d` | **失败**任务保留时间（可长期复查/换源重试；取消任务改用 `cloud_task_ttl`）。与 `pkg/cloud` 的零值回落同口径，别调短——1h 会让失败任务无从重试 |
| `cloud_download_timeout` | duration | `30m` | 单次下载尝试整体超时（超时后自动重试续传） |
| `cloud_download_idle_timeout` | duration | `1m` | 响应体读取空闲超时：超过该时长未收到数据即中断本次尝试 |
| `cloud_max_retries` | int | `10` | 瞬时失败（网络/5xx/超时）最大重试次数 |
| `cloud_retry_delay` | duration | `10s` | 重试间隔 |
| `cloud_download_allow_private` | bool | `false` | 允许下载私有 IP 地址（默认关闭，SSRF 防护） |
| `cloud_download_exit_node` | string | (空) | 云端下载经 mesh 出口节点 ID（空=服务端本地直连）。非空时下载器 Transport.DialContext 指向「本地直连优先→失败回退经出口（hub 中继 RelayStream）」拨号；需 mesh.hub_url + mesh.access_key/secret（fail-closed） |
| `cloud_archive_max_bytes` | int | `0` | 单次云归档允许的原始文件大小总和（0 = 不限制，仍受 `max_storage_bytes` 兜底） |

### 可信卷（`trusted_volume`）

外部卷上传/转存默认包**可信卷装饰器**：写侧为文件生成隐藏 `FileMeta` sidecar（整文件 sha256/md5 + 逐分块 sha256/md5，落独立 meta 功能桶 `<owner>/meta/<rel>.meta`），读侧（下载、云转存读回）按 `FileMeta` 逐分块校验，跨信任边界（外部网盘）静默损坏 fail-closed。**默认开启**；本地卷恒建 meta（`skip_verify` 只关读侧校验，不关 meta 生成；meta 桶对业务层结构性不可达）。

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `trusted_volume.staging_quota_bytes` | int | `0` | 本地 staging（外部卷上传/转存暂存）配额**独立根池**容量；`0` = 不限（仅记账）。**不再计入 `max_storage_bytes`**（2026-10-11 起：独立池避免慢速外卷上传抬高全局 usage 而误拒无关 owner）；如需防本地盘打满，请显式设置本项（建议按本地盘余量） |
| `trusted_volume.skip_verify` | bool | `false` | `true` = 跳过下载/转存读侧数据校验（显式放宽，仅极端性能场景）；meta 生成与 meta 桶隔离不受影响。**同时是 302 直链的前置**：见下 |

**完整性承诺与两个「放宽」开关的边界（2026-10-11 第 7 轮对抗评审后收敛）**：

- **sidecar 缺失**（旁路写/升级前存量）→ 放行但记 Debug（本路径不提供服务端校验，运维可区分）；
  **sidecar 存在但损坏**（读失败/超解析上限/JSON 或校验失败）→ 下载**fail-closed 拒绝**
  （此前静默直通：后端同时坏 sidecar + 数据时损坏内容会被下发）。
- **`direct_link: true` 的明文外部卷**：仅当 `trusted_volume.skip_verify=true`（显式放弃服务端校验）
  时才走 302 直链；默认校验开启时**强制服务端转发**并告警一次（302 让客户端直连后端、
  绕过逐分块校验）。**出口卷（`type=egress`）例外**：其 302 指向出口节点自身，二次进入由
  `egress_forward=1` 强制服务端转发，校验仍在服务端完成。
| `trusted_volume.chunk_size` | ByteSize | `0` | 分块大小；`0` = 按文件大小自适应（1MiB~32MiB）；小于下界 1MiB 时钳到 1MiB（防百万分块 meta DoS） |
| `trusted_volume.staging_quota_bytes` | ByteSize | `0` | 本地 staging（上传暂存）每-owner 配额上限；`0` = 不限制但记账。**独立记账**（与网盘 `owner_quotas` 分离）但挂在全局池之下——受 `max_storage_bytes` 约束（staging 实占本地盘，防打满）。所有外部卷写前预留/写后释放；s3 流式直传显式豁免、baidupcs 由 per-request 门卫包装记账 |

### 卷状态缓存（`volume_state`）

卷的 **list 目录视图**与 **checksum 派生值** 的统一缓存层（设计
[2026-10-28-volume-state-maintenance](./archive/2026-10-28-volume-state-maintenance.md)）。
**默认开启**（`disable: true` 才关闭）。语义契约（用户裁定 2026-10-28）：

- **作用范围**：**所有存储卷**（含本地卷）。本地卷的对外 list 仍走搜索索引（后续片迁移），
  但同步/镜像/备份等 `FS.ListDir` 消费方已享受缓存。
- **读**：目录列举命中缓存（外部卷不再每次全量远端往返）；`Stat` 恒回源（checksum 安全判定
  必须新鲜 —— 卷是真相源，缓存只加速）。
- **写**：经卷视图的写（上传/删除/改名/跨卷移动/转存）**自动失效**对应目录，无需调用方登记。
- **收敛**：本进程写由事件**写穿**（下一次读立即可见，含本地卷经 `storage.Root` 的内核写）。
  **进程外**改动（运维直写盘/同根多实例/备份恢复/网盘 App 直改）**不会自动收敛**（默认永不过期，
  用户裁定 2026-10-29）——需要可见时显式强制刷新：
  - CLI：`sclient volume refresh [卷名]`（无参 = 全部卷）
  - Web UI：工具栏「强制刷新」按钮（清缓存 + 重新列举）
  - API：`POST /api/volumes/refresh[?volume=<卷>]`（无 `volume` = 全部卷）
  需要时间兜底的部署可显式配 `ttl`（>0 过期）；负值 = 每次回源（调试/强一致）。
- **落盘**：节点本地受管 staging 目录 `<storage_root>/meta/state/<卷>/…`（与容量账本
  `<root>/meta/quota/<卷>` 同约定）；不进卷、不进网盘。

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `volume_state.disable` | bool | `false` | 显式**关闭**卷状态缓存（默认 false = **启用**；强一致/调试时置 true） |
| `volume_state.ttl` | duration | `0` | 缓存有效期；**`0` = 永不过期（默认）**，进程外改动只能靠 `sclient volume refresh` / Web UI「强制刷新」/ `POST /api/volumes/refresh` 感知；`>0` = 时间兜底；**负值 = 每次回源**（调试/强一致） |
| `volume_state.disable_remote_search` | bool | `false`（= **默认搜索远端卷**） | 关闭「对远端卷做递归搜索」。**默认开启**：远端卷文件必须能被搜到（否则用户误判「文件不存在」）；成本由目录缓存（`volumestate.CacheFS` TTL=0 写穿）+ 深度 16 / 条目 50000 / 超时 10s 三重上限控制。仅在远端桶极大且明确不需要跨卷搜索时显式关闭 |
| `volume_state.max_bytes` | ByteSize | `256MiB` | 落盘 staging 上限；**`0` = 仅内存不落盘** |
| `volume_state.persist_private` | bool | `false` | 允许**保密卷**（加密/私密外部卷）的元数据快照落节点磁盘；默认 false = 只内存（避免文件名/校验和明文落盘） |

### 文件同步（sync.*）

服务端文件同步任务（`/api/sync/tasks`，见 [api.md](./api.md)「文件同步」）配置：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `sync.max_concurrent` | int | `3` | 最大并发同步任务数 |
| `sync.task_ttl` | duration | `24h` | 完成任务保留时间，过期自动清理 |
| `sync.max_retries` | int | `10` | 瞬时失败（网络/5xx/超时）最大重试次数 |
| `sync.retry_delay` | duration | `10s` | 重试间隔（指数退避基准） |
| `sync.retry_backoff` | float | `2` | 重试退避倍率（封顶 `retry_delay*10`） |

同步任务方向支持 `push` / `pull` / `both`（双向：一次任务内先 push 再 pull，两端一致）；
删除传播 `delete_policy=skip|propagate`（默认 `skip` 零回归）。

### Hub 中继与传输（hub.*）

mesh / relay / p2p 的中继与传输配置：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `hub.enabled` | bool | `false` | 启用 Hub 中继（注册/寻址/信令/兜底中继） |
| `hub.node_id` | string | (空) | 本节点 ID |
| `hub.virtual_subnet` | string | `100.64.0.0/10` | 虚拟 IP 子网（CGNAT；mesh connect `--virtual-subnet` 需一致） |
| `hub.transports.ws.enabled` | bool | `false` | WebSocket 传输 |
| `hub.transports.ws.listen` | string | (空) | WS 监听地址 |
| `hub.transports.ws.path` | string | `/ws` | WS 升级路径（roadmap §5.3 P1 被动伪装层：形态对齐贴近业务路径，如 `/api/v1/stream`）。默认 `/ws` 零回归；自定义时 sclient relay 须 `--ws-path` 同步 |
| `hub.transports.ws.upgrade_header` | string | (空) | WS 升级**附加校验头**（roadmap §5.3 P1 形态对齐）：非空时服务端校验客户端 `X-WebSocket-Profile` == 值（不匹配 400），sclient relay 须 `--ws-upgrade-header` 同步；默认空 = 不校验零回归。标准 `Upgrade: websocket` 由库校验，此配置只加自定义指纹头 |
| `hub.transports.tcp.enabled` | bool | `false` | 裸 TCP 中继传输（独立端口，loopback 默认） |
| `hub.transports.tcp.listen` | string | `127.0.0.1:18084` | TCP 中继监听地址；远程可达需显式配置（安全边界：默认 loopback） |
| `hub.transports.quic.enabled` | bool | `false` | QUIC 中继传输（UDP 形态，独立端口；复用 `ext/quic`，自带 TLS/ALPN `sproxy-quic`） |
| `hub.transports.quic.listen` | string | `127.0.0.1:18088` |
| `hub.transports.grpc.enabled` | bool | `false` | gRPC 中继传输（roadmap P2 gRPC 传输装配）：HTTP/2 形态独立端口监听，`sclient relay --transport grpc` 抗 DPI |
| `hub.transports.grpc.listen` | string | `127.0.0.1:18090` | gRPC 中继监听地址（loopback 默认；远程可达需显式配置） | QUIC 中继监听地址；远程可达需显式配置（安全边界：默认 loopback）。生产应显式配置 `SPROXY_QUIC_CERT_FILE`/`SPROXY_QUIC_KEY_FILE`（监听证书），客户端经 `SPROXY_QUIC_CA_CERT`（或系统 CA 池）校验；未配置时回落开发用自签证书 |

### 高级与子结构配置（TLS / 认证 / 集群 / mesh / AI / PikPak）

> 2026-12 文档—实现逐字段核对后补齐：下列字段此前在代码中存在但**本文档未记录**。
> 语义取自 `pkg/server/config/` 的结构体注释，默认值取自 `Default()`。

#### TLS 进阶

| 字段 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `tls.client_ca` | string | (空) | mTLS：客户端 CA 证书路径。配置后要求客户端出示由该 CA 签发的证书（双向认证）；空 = 不启用 |
| `tls.acme.enabled` | bool | `false` | 启用 ACME 自动证书（Let's Encrypt 等）；与 `tls.auto_tls`（自签）互斥于实际使用路径 |
| `tls.acme.domains` | []string | (空) | 申请证书的域名列表（ACME 要求可从公网校验） |
| `tls.acme.email` | string | (空) | ACME 账户邮箱（到期提醒/恢复） |
| `tls.acme.cache_dir` | string | (空) | 证书与账户缓存目录（空 = 实现默认位置） |
| `tls.acme.http01` | bool | `false` | 使用 HTTP-01 挑战（否则走 TLS-ALPN-01） |
| `tls.acme.http01_port` | string | (空) | HTTP-01 挑战监听端口（空 = 80） |

#### 外部认证（`external_auth`）

`external_auth` 段启用 OIDC / LDAP 登录（两个子段缺省均 `enabled: false`，零回归）。

| 字段 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `external_auth.oidc.issuer` | string | (空) | OIDC discovery 基址（`http(s)://…`，追加 `/.well-known/openid-configuration`） |
| `external_auth.oidc.client_id` | string | (空) | OIDC 客户端 ID（Authorization Code + PKCE） |
| `external_auth.oidc.client_secret` | string | (空) | OIDC 客户端密钥（敏感：只放配置文件，勿入库） |
| `external_auth.oidc.redirect_url` | string | (空) | 授权码回调地址，必须是本服务可达的 `/auth/oidc/callback` |
| `external_auth.oidc.claim_owner` | string | `email` | 映射本地 owner 的 claim（缺省 email，回退 sub） |
| `external_auth.oidc.auto_provision` | bool | `false` | **预留（未接线）**：声明「首次登录自动建本地凭据」的意图，但 OIDC 回调**从不读取**该值、也无建凭据实现（认证器无 credential store 依赖）⇒ 当前行为恒为「仅映射既有 owner」。启用需单独 PR（注入凭据存储 + 首次登录建条目 + 安全评审）。此前文档误写默认 `true` |
| `external_auth.ldap.bind_dn` | string | (空) | 服务账号绑定 DN（空 = 匿名 search） |
| `external_auth.ldap.bind_password` | string | (空) | 服务账号密码（敏感） |
| `external_auth.ldap.base_dn` | string | (空) | 用户搜索基 DN |
| `external_auth.ldap.user_filter` | string | `(&(objectClass=inetOrgPerson)(uid={{username}}))` | 用户搜索过滤器；`{{username}}` 替换为登录名 |
| `external_auth.ldap.username_attr` | string | `uid` | 用户名属性 |
| `external_auth.session_secret` | string | (空) | 会话 cookie HMAC 密钥（32B）。**空 = 进程内随机 ⇒ 重启即全员下线**；生产请持久化 |

#### Hub / 联邦 / 传输

| 字段 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `hub.max_connections` | int | `0`（= 256） | Hub 同时处理的中继节点连接数上限 |
| `hub.max_streams` | int | `0`（= 256） | 每条 xfer 隧道连接的并发流上限（达上限暂停 Accept 背压；防单连接无限开流） |
| `hub.dht_seeds` | []string | (空) | DHT 引导种子地址（仅 `dht: kad` 时消费；空 = 不引导） |
| `hub.xfer_identity_file` | string | (空) | 服务端 xfer listener 的 Ed25519 身份文件（握手指纹 pinning）。空 = `<os.UserConfigDir()>/sproxy/server-identity.json`（**绝不放 storage_root**） |
| `hub.federation.peers` | []object | (空) | 联邦对端 hub 列表（出站拉取）；空 = 本 hub 仅作被拉取方 |
| `hub.federation.peers[].insecure_skip_verify` | bool | `false` | 跳过对端 TLS 校验；**仅允许 loopback peer**（远程 peer 配此项会被 Validate 拒绝），远程自签请用 `ca_file` |
| `hub.transports.xfer_tcp.enabled` / `.listen` | bool/string | `false`/(空) | 明文 xfer listener（接 `sclient tunnel --xfer tcp`） |
| `hub.transports.xfer_tcp.tls_enabled` | bool | `false` | 把 xfer_tcp 升级为 TLS |
| `hub.transports.xfer_tls.enabled` / `.listen` | bool/string | `false`/(空) | TLS xfer listener |

#### 跨节点只读/写面

| 字段 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `mesh.dial_allow_cidrs` | []string | (空) | 出口拨号额外放行网段；`remote_read`/`remote_write` 的 loopback 地址已自动精确放行，无需重复 |
| `remote_read.handshake_timeout` | duration | 实现内定 | 远程只读面隧道握手超时（对端一建连即握手，故远小于 Tunnel 默认 30s） |
| `remote_write.handshake_timeout` | duration | 实现内定 | 远程写面隧道握手超时 |

#### 通知 / CORS / AI（`notify.*` / `cors.*` / `ai_*`）

| 字段 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `notify.retry_base` | duration | 实现内定 | 通知重试退避基数（配合 `notify.retry` 次数） |
| `notify.feed_max` | int | `20`（上限 50） | `GET /api/notify/feed` 最大条目数 |
| `notify.feed_token` | string | (空) | feed 访问令牌：空 = 公开；非空则须带 `?token=` 或 `Authorization: Bearer`（常量时间比较）。feed 含审计信息，生产建议配置。**不随 SIGHUP 重载** |
| `notify.channels.alertmanager.url` | string | (空) | Alertmanager 接收端点（以 webhook v2 `alerts` 数组格式 POST） |
| `notify.channels.grafana.url` | string | (空) | Grafana 标注 API URL（通知落面板 annotation） |
| `notify.channels.grafana.token` / `.user` / `.password` | string | (空) | Grafana 认证（token 或 basic auth 二选一） |
| `notify.ai_advisor.enabled` | bool | `false` | 告警根因建议（AI） |
| `ai_insight.enabled` | bool | `false` | AI 文件洞察（摘要/建议） |
| `ai_search.enabled` / `.topk` | bool/int | `false`/`10` | 语义搜索开关与**默认返回条数**（`<=0` 用内置 10，上限 50；请求参数 `?topk=` 优先覆盖） |
| `ai_quota.daily_calls` / `.daily_tokens` | int | `0`（不限） | 单 owner AI 每日配额 |
| `ai_quota.overrides` | map[string]object | (空) | 按 owner 覆盖配额（键 = owner，值 = `{daily_calls, daily_tokens}`） |
| `ai_privacy.*` | — | 默认关 | AI 派生数据隐私策略 |
| `ai_events.enabled` / `.queue_size` / `.dedup_window` | bool/int/duration | `false`/`256`/`5m` | 变更事件去重入队 → AI 处理队列 |
| `otel.sample_ratio` | float64 | `1.0` | OTLP 追踪采样率（ParentBased(TraceIDRatioBased)，∈ (0,1]） |
| `otel.otlp_endpoint` | string | (空) | OTLP 导出端点（空 = 用标准环境变量 `OTEL_EXPORTER_OTLP_ENDPOINT`） |
| `cors.allowed_origins` | []string | (空) | 允许的跨域来源；`["*"]` = 任意；空 = 中间件直接透传 |
| `cors.allowed_headers` | []string | (空) | 允许的请求头（空 = 默认集合） |
| `cors.max_age` | int | `86400` | 预检缓存秒数 |
| `registration.download_token_ttl` | duration | `1h` | 「URL 票」形态 SproxySig 的有效期（`?spx_sig=`：浏览器标签无法自定义头，只能用 URL 承载授权）。**实际生效值**经 `GET /api/config` 的 `download_token_ttl_ms` 暴露给前端；前端签票按该值（≤ 自身 3h 策略上限），不得硬编码——服务端上限更短时会 `ErrTTLTooLong` ⇒ 预览全量 401 |

#### 顶层运维项

| 字段 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `protocol_salt_key` | string | (空) | 协议域分离盐（64 hex）。⚠️ 必须与握手对端一致，否则 ECDH 派生不一致 → 握手失败 |
| `metrics_port` | int | `0` | >0 = 额外监听该端口**仅暴露 `/metrics`**（令牌门，不挂业务路由）；0 = 关闭（`/metrics` 仍走主端口） |
| `api_keys.enabled` / `.keys[]` | bool/[]object | `false` | 多用户 API 密钥（独立 Bearer 特性）；`keys[].permission` ∈ `read`/`write`（空按 write） |
| `operational_reserve_bytes` | int64 | `0` | **运维余量**：全局池可用上限 = `max_storage_bytes` − 本值 ⇒ 保证「绝不磁盘打满」。0 = 不保留 |
| `cloud_discard_partial_on_transient_failure` | bool | `false` | 瞬态失败（源不可达/限流/认证失败）时**丢弃**已下载字节；默认 false = 保留断点以便续传（空间优先时置 true） |
| `cloud_check_mem_bytes` | ByteSize | `512 MiB`（`<=0` 一律按默认） | 完整性校验内存配额：校验器按估算内存排队，并发总估算 ≤ 本值（防 OOM） |

#### PikPak 后端（`pikpak.*`）

| 字段 | 类型 | 默认 | 说明 |
|---|---|---|---|
| `pikpak.gateway_proxy` | string | (空) | 「URL 拼接式」前置转发器（`http://host:port/`）：目标 `https://host/path` → `<forwarder>/host/path`。空 = 直连 |
| `pikpak.install_dir` | string | (空) | 官方 CLI 自动安装目录（空 = `~/.local/bin` 或 `%LOCALAPPDATA%\pikpak-cli`） |
| `pikpak.auto_install` | bool | `false` | 是否允许自动下载官方 CLI |
| `pikpak.download_dir` | string | (空) | 下载落盘目录（空 = 系统临时目录） |
| `pikpak.auto_delete` | bool | `false` | 下载完成后删除网盘转存文件（节省网盘空间） |
| `pikpak.secrets_dir` | string | (空) | 多账号会话凭据的**加密卷**本地根（空 = `<storage_root>/pikpak-secrets`） |
| `pikpak.accounts[]` | []object | (空) | 多账号池：`name` + `daily_quota`（字节，>0 覆盖默认 20GiB）。会话凭据由 `sproxy pikpak account add` 写入 secrets 卷 |
| `pikpak.hybrid.share_ratio` | float64 | `0`（= auto） | 匿名分享区比例上限：0 = 以 416 边界探测结果为准（探测失败回落 50%）；>0 = 显式上限（与探测取小） |
| `pikpak.hybrid.disable_progress_journal` | bool | `false` | 关闭下载进度 WAL（默认启用；启用时分片完成即落 `meta/state/pikpak-journal`，重启可续传） |
| `pikpak.hybrid.disable_reset_on_gcid_mismatch` | bool | `false` | 关闭「GCID 失配 ⇒ 清续传状态重下」自愈（默认启用） |

### 时长字段格式

所有 `*_timeouts.*` 与 `*_ttl` / `window` 字段都使用 Go duration 字符串：
`"5s"`、`"30s"`、`"5m"`、`"24h"` 等。

### tunnel_key 已废除

旧版由配置文件/环境变量提供 `tunnel_key`（64 hex）再随配置写回 YAML 的行为**已移除**：
服务端启动不再读取或生成 `tunnel_key`。隧道密钥现在由凭据 Ring 中条目的 SK 经
`tunnel.DeriveTunnelKey`（HKDF）自动派生——无需手动配置，也无需在客户端配置
`tunnel_key`（该键被忽略，仅历史兼容）。

## SIGHUP 热重载

对运行中的 sproxy 发送 SIGHUP，会触发部分配置热重载。**以下字段在 SIGHUP 后生效**：

- `logging`（**整段**：`level` / `format` / `file` / `max_size` / `max_archives` / `keep_stdout` / `compress`）
- `notify.alerts.rules`（告警规则热加载：规则集原子替换，保留既有 firing 状态；
  渠道实例不重建——渠道配置变更与 `alerts.enabled` 翻转需重启进程）

其他字段（`addr`、`storage_root`、`owner_quotas`、`bucket_limits`、`rate_limit`、
`server_timeouts`、`max_header_bytes`、`tls.enabled`、`cache_pools`、`volumes[].extra.cache`）需要
**重启进程**。SIGHUP 会对其中的 `addr`/`storage_root`/`owner_quotas`/`bucket_limits`/`rate_limit`/
`server_timeouts`/`max_header_bytes`/`tls.enabled` 打印警告；`cache_pools` 与 `volumes[].extra.cache`
**不热载也不告警**（改动被静默忽略，务必改配置后重启进程）。

远程卷缓存的**运行期**部分不受重启约束：`PUT /api/volumes/{name}/settings/cache` 接受
`enabled` 与 `pool`（运行期覆盖、持久化到 `meta/cache-bindings.ui.yaml`、跨重启生效；`pool: ""`
清除覆盖回到 `extra.cache.pool` 基线）即时生效；`persist_private` / `cipher_prefixes` 属声明式
基线，改配置后仍需重启（见「远程卷本地缓存池」）。

凭据已 store 化（`<storage_root>/<owner>/meta/credentials.json`），不再经配置文件——
SIGHUP 与凭据无关；轮换/管理凭据请用 `sclient trust renew` / `/api/credentials`。

## 优雅重启（SIGUSR2，roadmap 11.6-②）

`kill -USR2 <pid>` 触发**零停机重启**：旧进程把已绑定的 TCP listener 经 `ExtraFiles` 传给新进程
（环境变量 `SPROXY_INHERIT_FD` = fd 3），新进程 `net.FileListener` 重建同一监听（nginx 风格，
同端口、无内核依赖，TLS 握手仍在新进程内完成）→ 旧进程探到新进程 `/readyz` 就绪后 drain
（复用 `handleSignalShutdown`，语义与 SIGTERM 完全一致）→ 退出，已建连接不中断。

- **失败安全**：spawn 失败 / `/readyz` 超时（默认 `max(60s, shutdownTimeout)`）⇒ 记 Error 并
  **中止重启，旧进程继续服务**（不自杀，禁静默降级）。
- **仅 Unix**（Linux/macOS）：Windows 无 SIGUSR2 投递且 `ExtraFiles` 不支持跨进程套接字继承
  ⇒ 特性天然关闭，行为零变化。
- **旁路监听不继承**：hub TCP/QUIC/gRPC/xfer 等由新进程自行重建（接受短暂重建窗口）。
- **TLS 注意**：新进程独立跑 certmgr，`tls.auto_tls` 自签证书会重新生成 ⇒ 客户端 pin 证书指纹
  会失效；生产建议固定 `tls.cert_file`/`tls.key_file`。
- 实现：`cmd/sproxy/graceful_restart_unix.go`（`inheritRestartFd` / `startRestartChild` /
  `waitRestartReady` / `handleSignalRestart`）、`cmd/sproxy/restart_signal_{unix,windows,stub}.go`。

## 全仓 checksum 巡检

`POST /api/verify` 执行全卷一致性审计（运维审计面，SproxySig 认证；body `{volume?, force?}`）：
重算全部文件 SHA-256 比对 per-tenant checksum 台账（`<tenant meta>/checksums.json`），
坏文件默认**隔离**（rename 到 `<tenant meta>/quarantine/` 保留现场，**不删除**——人工确认后再删），
响应 `{total, ok, mismatched: [{path, expected, actual}], missing, errors, skipped, concurrent}`。

- `verify_interval`：周期巡检间隔（如 `"24h"`）；`>0` 时经统一调度器周期执行（单飞防重入，
  busy 时跳过本 tick），`0` = 关闭周期任务（默认，手动端点恒可用）。
- 巡检发现不一致（mismatched+missing > 0）→ 审计 `action=verify` + 告警引擎
  `source=checksum_mismatch` 挂点（需 `alerts.enabled` 且配置对应规则）。
- 台账损坏/缺失的租户记 `skipped` 跳过（不因单租户失败中止全卷巡检）；
  巡检进行中并发上传可能瞬时不一致（报告标注 `concurrent` 提示重跑）。

## 配置 schema 版本与迁移

- `config_version` 当前为 `1`；历史配置未写该键按 `1` 处理。新版本二进制遇到更高的
  `config_version` 拒绝启动（fail-closed，防止旧/新 schema 静默混用）。
- `sproxy config migrate` 只操作**原始配置文件 YAML**（保留注释/格式），不读取/写回
  CLI 旗标、环境变量或 Viper 生效后的覆盖值：

```bash
# 只检查并输出迁移报告（不写文件）
sproxy config migrate --config sproxy.yaml --check
# 输出到新文件（已有目标会先写备份 <target>.bak-<timestamp>）
sproxy config migrate --config sproxy.yaml --output sproxy.upgraded.yaml
# 就地升级（原文件自动备份 .bak-<timestamp>；配置文件为 symlink 时更新真实目标并保留 symlink，备份在真实目标旁）
sproxy config migrate --config sproxy.yaml
```

- 默认遇到当前配置模型不认识的 YAML 键会 fail-closed（避免迁移写回时静默丢配置）；
  确认需要保留时显式 `--keep-unknown`。已知历史废弃顶层键（`access_keys`/`tunnel_key`/`log_level`/`log_format`）与嵌套键（`trusted_volume.direct_download`）会告警并原样保留，不当作未知键拒绝。
- 需要数据动作的升级（例如此前静态 `volumes[]` 废弃迁移）不会由 `config migrate` 自动执行，
  应在迁移链中输出 blocker 并交由专用数据迁移命令处理。

## 备份与恢复

### 离线备份归档计划/创建/校验（Phase 1 当前切片）

```bash
# 1) 只读计划：root 图（含嵌套覆盖）、外部依赖、排除项与警告
sproxy backup plan --config sproxy.yaml [--profile full|meta|config] [--external-state-snapshot /path/to/dump] [--cache-scope full|pending|config] [--include-external-files] [--json]

# 2) 离线创建（要求服务已停止 + 存储根进程锁；含配置需 --encrypt-key-file 或显式 --allow-plaintext）
sproxy backup create --config sproxy.yaml --output /backup/sproxy.tar.gz   --offline [--encrypt-key-file /secure/archive.key | --allow-plaintext] [--profile full|meta|config]    [--external-state-snapshot /path/to/dump] [--accept-external-state] [--cache-scope full|pending|config] [--include-external-files]

# 3) 校验（自动读取 <archive>.sha256 sidecar；也可 --sha256 显式指定；加密归档需 --encrypt-key-file；文本输出含 manifest warnings）
sproxy backup verify --archive /backup/sproxy.tar.gz [--encrypt-key-file /secure/archive.key] [--json]
```

- 归档资源上限：roots ≤ `1024`、manifest entries ≤ `1,000,000`、单条归档路径 ≤ `8192` 字节（`Create` 与 `VerifyArchive` 双侧强制）。
  - backup plan/create/verify 与 restore plan/apply/recover 在 `--json` 模式失败时向 stdout 输出 `{"success":false,"error":"..."}`（错误仍返回非零退出码）；`restore recover --json` 成功为 `{"success":true,"journal":"..."}`。
- 归档格式 `sproxy-backup/v1`：流式 tar.gz，内含 `header.json`、各 root 相对条目、`config/sproxy.yaml`、
  末尾 `manifest.json`；条目记录 size/sha256/mode/mtime 与 symlink/hardlink 关系（Unix mode 记录 12 位
  `07777`，恢复时保留 setuid/setgid/sticky；Windows 仅恢复 `os.Chmod` 支持的属性；兼容旧归档仅含 `0777` 的 manifest）；
  `sproxy backup verify` 逐条复核 manifest 与内容哈希。
- `full` 枚举 `storage_root`、静态本地卷 root（兼容旧 `extra.root`）、静态 `type: secrets` 卷 root（`secrets_root`，包含 `secrets/**` 密钥文件）、`<storage_root>/<owner>/meta/volume/*.json` 中 `type=local` 的动态本地用户卷 root（逻辑 ID `user:<owner>:<name>`，嵌套于 storage_root 内的自动由外层覆盖）、本地自定义 `state_store.dir`、缓存池 storages；用户卷元数据解析失败会进入 `warnings`；嵌套 root 由外层覆盖并记录
  - 动态 UI 缓存池（`<storage_root>/meta/cache-pools.ui.yaml`）的外部盘路径同样纳入 `full` 备份 root（逻辑 ID `cache:<pool>:<index>`；同名 YAML 池优先；覆盖文件损坏 fail-closed）；另有待上传条目扫描汇总。
- `--cache-scope full|pending|config`（默认 `full`）：`full` 迁移全部缓存物理文件；`pending` 仅迁移 `awaiting_upload` 唯一副本物理文件（clean/派生缓存不归档）；`config` 仅迁移缓存配置/状态、不归档缓存物理内容，存在 `awaiting_upload` 时 `create` 拒绝。`cache-scope` 仅对独立 cache root 生效（缓存盘位于 storage_root 内时仍随 storage root 完整归档）。
  `covered_by` 供后续恢复映射；内部运行锁目录 `.__locks` 不进入归档。archive 内 root 路径段对含 `:` 等字符的逻辑 ID
  （如 `volume:<name>`、`cache:<pool>:<i>`）使用 `~base64url` 安全编码，恢复时还原。
- `meta` profile 只打包配置 + 小体积权威元数据（各 root 的 `<owner>/meta/**`、顶层 `meta/**`/`state/**`、 权威布局在 `backup plan --profile meta` 的 `meta_layout` 输出（`layout_version_file`/`top_level_roots`/`owner_meta_subdir`/`excluded_reserved_buckets`），由 `MetaProfileLayoutSpec` 单一事实源生成。
  `LAYOUT_VERSION`，以及本地 `state_store.dir` 全部内容），不含用户数据桶与缓存盘内容；适用于配置升级/回滚快照。
  动态本地用户卷的外部物理 root 不在 meta 归档内时，plan/manifest `warnings` 会逐项列出，恢复后需单独恢复/映射该卷数据。
- `config` profile 只打包原始配置与 manifest；恢复时不会自动改写 `storage_root`/卷/cache/state_store 等绝对路径，`restore plan` 会在 warnings 中提示按新环境手工调整。
- 输出同时生成 `<archive>.sha256`（0600）；输出路径不得位于任何被备份 root 内；归档或 `.sha256` sidecar 已存在时均拒绝覆盖；提交归档时以原子不覆盖方式（硬链接占位优先，不支持硬链接的文件系统在复核目标不存在后回落 rename）拒绝覆盖并发出现的同名文件；sidecar 提交失败会回滚本次已提交归档并清理临时文件。
- `full` 的阻断项（`plan.blockers`）：`state_store.type != local` 或 `cluster.enabled=true` 时默认拒绝创建；
  可传 `--external-state-snapshot <目录>`（如 mongodump 输出目录）将快照作为 `RootStateStore` 纳入归档并自动豁免
  state_store 阻断项，或先用独立工具快照后显式 `--accept-external-state` 确认（cluster 仍建议显式确认）。
- 外部文件依赖清单（`plan.external_dependencies`，并进入 manifest / restore plan warnings）覆盖：
  `logging.file`、`credential_store.master_key_file`/`vault.token_file`/`vault.ca_file`、
  `tls.cert_file`/`key_file`/`client_ca`、`hub.persist_file`/`dht_persist_file`/`xfer_identity_file`/
  `federation.persist_file`/`federation.peers[].ca_file`、`volumes[].extra.encrypt_key_file`/`binary_path`；
  这些文件不默认入归档，跨机恢复需手工复制并调整配置路径。
- `backup create --include-external-files`（显式 opt-in）：把 TLS cert/key/client_ca、credential master key、
  Vault token/CA、Hub persist/dht/xfer identity/federation persist/peer CA、卷 `extra.encrypt_key_file`
  等普通外部文件以 0600 复制进归档（位于已备份 root 内的跳过；缺失/非普通文件/复制期间变化 fail-closed；
  `logging.file` 与 `binary_path` 仍不纳入）；归档新增 `external_files` root（`files/NNNN`）与 收集外部文件时对这两类未纳入项输出 warning，提示需按新环境人工处理。
  `manifest.external_files` 映射；恢复必须 `--target-map external_files=<目录>`，配置中等于旧路径的标量会
  自动改写为 `<目标>/files/NNNN`（已纳入的文件不再重复 warning）。
- 归档创建对每个普通文件复制后复查 size/mtime，备份期间文件被并发修改即失败（不静默产出不一致归档）；
  恢复计划拒绝 `LAYOUT_VERSION` 与当前支持版本不一致的归档（Phase 1 不做跨布局静默降级）。
- 缓存池存在 `awaiting_upload`（唯一本地副本）时计划/告警会列出计数与样例；当前 `full` 保守包含整个缓存
  root 以免静默丢失这些条目（`plan.cache_pending` 同时写入 manifest 供审计）。
- 离线恢复到新路径（事务 staging + journal；目标/配置已存在需 `--force`，旧目标先备份 `.pre-restore-*`）：

```bash
# 恢复计划（只读；校验归档/映射/冲突）
sproxy restore plan --archive /backup/sproxy.tar.gz   --target-map storage=/new/storage --config-out /new/sproxy.yaml --journal /tmp/restore.json [--encrypt-key-file /secure/archive.key]

# 执行恢复（要求 --offline；失败自动回滚；多 root 通过 journal 两阶段切换）
sproxy restore apply --archive /backup/sproxy.tar.gz   --target-map storage=/new/storage --config-out /new/sproxy.yaml   --journal /tmp/restore.json --offline [--force] [--keep-unknown] [--encrypt-key-file /secure/archive.key]

# 崩溃后按 journal 回滚/清理（journal 为信任的恢复元数据，勿对不可信来源 journal 执行）
sproxy restore recover --journal /tmp/restore.json
```

- 恢复输出安全：归档、`--config-out`、`--journal` 不得位于任何恢复目标 root 内（避免 staging 提前创建目标父目录或切换时移走归档/journal）；配置输出与 journal 不得同路径。
- `restore plan/apply --target-base <绝对目录>`：为未显式 `--target-map` 的物理 root 自动推导目标（`storage→<base>/data`、`volume:<name>→<base>/volumes/<name>`、`cache:*→<base>/cache/<safeID>`、`state_store→<base>/state`、`external_files→<base>/external`、其他→`<base>/roots/<safeRootID>`）；`--target-map` 优先于 `--target-base`，覆盖/重叠仍 fail-closed。
- `restore plan/apply --target-os linux|darwin|windows`：指定目标平台预检口径（默认当前平台）；Windows 拒绝非法字符/保留设备名，macOS/darwin 拒绝大小写折叠冲突、Unicode NFC/NFD 归一化冲突、路径总长 >1024 字节/单段 >255 字节，并对 setuid/setgid 条目输出告警。
- 恢复目标预检：目标最近已存在祖先必须是目录；Unix（`statfs`）与 Windows（`GetDiskFreeSpaceEx`）均按 manifest 条目大小汇总校验目标文件系统可用空间（不足 fail-closed）；`--target-os darwin` 且目标位于 `/Volumes/<卷>/...` 时要求该卷目录存在，在真实 macOS 运行时进一步比较设备号拒绝“未挂载的根盘普通目录”。
- `restore plan/apply --portable-config --paths-out <绝对路径>`：保留配置中的 `base_dir`/相对路径与单变量 `${VAR}` 模板，输出配置不再写死新绝对路径；同时生成机器本地路径变量文件（`.yaml/.yml` 为 YAML `variables:`，其它扩展名为 dotenv 格式，0600）。新 base_dir 由 `--target-base` 推导，或从 storage 目标与旧 base_dir 的相对关系推导；复杂表达式/冲突回退绝对路径并输出 warning。已存在 `--paths-out` 默认拒绝覆盖（`--force` 允许覆盖）；归档配置未使用 `base_dir`/`path_vars` 时拒绝 portable 模式。
- 归档摘要一致性：`backup verify` / `restore plan` / `restore apply` 均在打开归档的同一次读取流中同时完成内容校验与磁盘字节 sha256 核对（期望值来自 `--sha256` / `.sha256` sidecar；无 sidecar 需 `--allow-no-sha256`）；`restore apply` 复用计划阶段解析并固定的期望摘要，在写入目标前再次同流核对（不重新读取 sidecar），即使归档与 sidecar 被同时替换也会拒绝。
- 并发互斥：`restore apply` / `restore recover` 会为目标 root、配置输出与 journal 获取进程级排他锁（临时目录下 `sproxy-restore-locks/`）；同一路径已有恢复/回滚进行中时 fail-closed 拒绝，避免两个恢复进程互相 rename/回滚破坏目标。
- 失败回滚会清理本次为 staging/配置输出新建的空父目录（记录于 journal `created_dirs`，仅逆序删除仍为空者）；journal 恢复时校验 `created_dirs` 必须是目标父目录祖先，拒绝外部目录。
- 恢复计划会提示目标/配置旁已存在的历史 `.pre-restore-*` 备份数量（不会自动清理，需人工确认/清理）。
- 属性保留边界：仅保留文件类型（常规/目录/符号链接/硬链接）、低 12 位 Unix 权限（含 setuid/setgid/sticky，Windows 按 `os.Chmod` 能力）、size、mtime、SHA-256；不保留 `uid/gid`、ACL、xattr、Windows ADS、稀疏文件布局。
- `logging.file` 与外部卷 `extra.local_root` 若位于被映射 root 外：恢复时 `logging.file` 重定位到 `<config-out 同目录>/logs/<原文件名>`（若该路径落在恢复目标 root 内则改用 `logs-1`、`logs-2`…），`extra.local_root` 移除（回落后端默认临时目录），并在恢复报告 `warnings` 中显式列出；相对路径保持不变。
- `restore recover` 会校验 journal 内 staging/pre-restore 路径结构（同父目录、内部命名模式、禁止文件系统根）后才执行回滚；同时要求 journal 为普通文件（拒绝符号链接/目录），Unix 下要求权限 0600（宽权限拒绝）；journal 大小上限 4 MiB、targets/created_dirs 各上限 4096 条；journal 文件本身仍应来自可信恢复现场。
- 恢复只支持物理 root 映射；嵌套 `covered_by` root 自动按外层目标推导；配置中的 `storage_root`、静态卷 root、
  `local_volume_roots`、`state_store.dir`、缓存池 storages、`volumes[].extra.root` 与 `meta/volume/*.json` 的 `root` 字段会按同一映射改写
  （保留 `extra_enc`/未知字段）；用户卷记录解析失败/root 非字符串会 fail-closed 中止恢复并回滚；
  配置文件同时执行 `config_version` 迁移与校验。
- 加密归档：`--encrypt-key-file` 接受 **32 字节原始 AES-256 密钥**（Unix 要求权限 0600，密钥文件不得位于被备份 root 内；
  不做 KDF/不写入归档）；外层格式 `SPBK1 ` + 版本/算法/块大小/随机前缀，分块 AES-256-GCM 的
  AAD 绑定完整头+块号+末块标志，读取端强制认证末块并拒绝尾随字节/重排/截断；`backup verify`、`restore plan/apply`
  均需同一 `--encrypt-key-file`（或等价 32B key）。`.sha256` sidecar 计算的是磁盘密文归档的哈希。
- 新归档格式与旧 `scripts/sproxy-restore.sh` 不兼容，勿用旧脚本恢复新归档。

### Makefile 与旧脚本（已弃用）

`make backup` / `make restore` 已指向新 CLI（见上）；可用变量：
`CONFIG_FILE`、`BACKUP_ARCHIVE`、`BACKUP`、`STORAGE_ROOT`、`RESTORE_CONFIG`、`RESTORE_FORCE=--force`。

旧 `scripts/sproxy-backup.sh` / `scripts/sproxy-restore.sh` 保留用于兼容**旧归档格式**并打印弃用告警；
其归档（裸 tar + 根 manifest.json）不能由 `sproxy restore` 读取，新归档也不能由旧脚本恢复。

- 备份包含全部桶（含 meta 桶的凭据 store 与分享持久化文件）；`--include-audit` 可显式带上审计导出。
- 恢复前校验备份 manifest 版本与当前版本一致，**拒绝跨版本恢复**（防旧布局覆盖新布局）。
- 脚本测试：`make test-backup-restore`（纯 bash 夹具，无网络）。

### Federated 后端配置（volumes[] type=federated）

federated 外部后端（pkg/volume/federated，roadmap 3.3 P2 联邦卷）：把远端 mesh 节点的卷
**只读挂载**到本地卷视图（经 hub 中继数据面，mesh 加密链路）。

```yaml
volumes:
  - name: remote-fed
    type: federated
    extra:
      node: "node-id"        # 远端 mesh 节点 ID（hub 服务发现表）
      volume: "remote-vol"   # 远端节点卷名
      path: ""               # 卷内子路径（可选；空 = 卷根）
      writable: false        # 默认 false = 只读挂载（写操作 ErrReadOnly，fail-closed）
      conflict_mode: lww     # 仅 writable=true 时有意义：lww（默认）/ version / conflict
```

- **写面（`extra.writable`）**：`false`/缺省 = **只读**（写方法恒 `ErrReadOnly`，fail-closed）；
  `true` = 注入远端写面，`WriteFile/Rename/Delete/MakeDir` 转发到远端（经远端 volwrite 面）。
- **写冲突策略（`extra.conflict_mode`，仅写面存在时生效）**：
  - `lww`（缺省，含空值）：直转写面，**远端以最后写入者胜**（零回归）；
  - `version`：写前 `CheckVersion` 取当前版本 → `WriteFileVersioned(expected=当前)` 远端 **CAS**
    （当前版本 == expected 才写并 +1），不匹配 → 版本冲突错误（对应 409 + 当前版本号，客户端重取重试）；
  - `conflict`：写前发现远端已存在 → 旧文件改名 `<path>.conflict-<unixNano>` **保留双方**，
    再以「期望不存在」写新内容；改名失败则整次写入失败（不写新内容，防丢旧内容）。
  - 值大小写不敏感；**非法值启动即报错**（禁静默回落 lww）。
  - `version`/`conflict` 要求 `writable=true` **且**写面实现版本感知写入（`VersionedWriter`），
    不满足 → **装配报错**（fail-closed：禁静默降级回 lww）。
- 健康探针：`registry.HealthProbe`（拨号 + 建链到 node），`GET /api/volumes` 的
  `state` 可观测（healthy/degraded/unknown）
- 前置：`mesh.hub_url`/凭据已配置（hub 中继 Dialer 装配）；hub 服务发现表含目标节点

### WebDAV 网关（`sproxy dav`）

`remote://<node>/<vol>[/<path>]` 远端卷可暴露为本地 WebDAV 端点，任意工具（curl / rsync /
编辑器 / 文件管理器）直接读写，无需了解 mesh 内部寻址：

```bash
sproxy dav --listen 127.0.0.1:8080 remote://nodeA/main
```

- `--listen` 默认 `127.0.0.1:8080`（仅回环）；WebDAV 协议（RFC 4918：PROPFIND/PUT/GET/
  MKCOL/DELETE/MOVE/COPY）。
- 子路径起点：`remote://nodeA/main/subdir` 把 WebDAV 根对准卷内 `subdir`。
- 凭据复用主配置 `mesh.hub_url` / `mesh.access_key` / `mesh.access_key_secret`；
  hub 地址为空时指向本机 HTTP 面。
- 权限：WebDAV 端点本身不带额外鉴权（监听仅回环时依赖回环安全；暴露到非回环需自行加
  反向代理鉴权——当前版本建议仅回环使用）。


### sclient trust register（注册：简单 AK/SK 或 TOTP）与 trust login（TOTP 登录回填）

- **默认（`force_totp: false`，简单 AK/SK）**：`sclient trust register [username]` 调
  `POST /api/credentials/register` 拿到 `{ak, sk, skey_id}`（`sk` **只返回一次**）；命令打印
  Secret/Key ID 一次并把三者**全部回填**到当前 context 的 user 段，随后直接可用，无需 `trust login`。
- **零配置引导**：无 `config.yaml` 时可用 `sclient --server https://host:19000 [--insecure|--ca-file <pem>] trust register <用户名>`；
  命令会自动初始化 `environment=default` / 用户 / `context=default`（TLS flag 写入新 env），
  再注册并回填凭据。直接执行 `sclient trust register` 但没有任何 server_url 时，错误信息会给出这条命令。
- **TOTP 模式（`force_totp: true`）**：用户先 `sclient trust register` 注册（打印 AK / TOTP 密钥，
  不建 SK 条目），录入 Authenticator 后再 `sclient trust login` 完成登录绑定。

- **`trust register [username]`**：调 `POST /api/credentials/register` 注册（用户名
  即 owner，位置参数可选，默认=AK），打印 `ak` / `base32_secret`（**只展示这一次**）
  / `otpauth_uri`；响应 `admin:true` 时额外提示「您是首个注册用户，将成为 admin」
  （S2）。回填配置 `access_key`（供后续 login 默认使用；无 session SK 故不回填
  secret/id），并提示用 `trust login <用户名>` 完成绑定。**不读动态码、不登录**。
- **`trust login [username]`（推荐，用户名直接作为位置参数，免记 AK）**：登录身份
  = 位置参数 <username>（owner 反查 AK）> 配置 `access_key` > `--ak <AK>`；三者都
  没有 → 报错指引 `trust register`（**不再隐式注册新账号**，注册由 register 子命令
  承担）。已注册 → 提示输入 6 位动态码。
- `RequestTOTPNonce` → `LoginTOTP(..., "cli")`（`login_type=cli`，D3）→ 服务端签发
  短命 session SK（`KindTOTPWrap` 信封，`registration.cli_ttl` 默认 7d）→ 客户端解开后
  回填 `access_key` / `access_key_secret` / `access_key_id`。
- 回填前 D4 覆盖确认：已有 `access_key_secret`（可能来自 renew 的长命 SK）时提示并
  交互确认（y/N），`--overwrite` 跳过；拒绝覆盖 → 非零退出（独立哨兵
  `errLoginOverwriteDenied`）。
- register 无 flags（用户名位置参数）；login flags：`--ak`（仅需要时手动指定）、
  `--overwrite`。
- TOTP 注册/登录走**显式无凭据客户端**（M14）：公开端点直达，不携带签名头。

## 客户端多环境多用户（context 模型，v2）

sclient 从单份平铺配置升级为 kubectl 式 **environments / users / contexts 三件套**：

```yaml
# ~/.config/sproxy/config.yaml
apiVersion: sclient/v1
kind: Config
current-context: sg-prod
environments:
  - name: sg-prod
    server_url: https://hub.example.com:18083
    hub_url: wss://hub.example.com:18083/ws
    node_id: home
    turn: [{uri: "turn:turn.example.com:3478", user: u, pass: p}]
    stun: []
    virtual_subnet: "100.64.0.0/10"
users:
  - name: alice
    access_key: ak-xxx
    access_key_secret: <64hex>
    access_key_id: skey-xxx
    owner: alice
contexts:
  - name: sg-prod
    environment: sg-prod
    user: alice
```

- **environments[]**：连接面（server_url / hub_url / node_id / TLS / TURN / STUN / virtual_subnet）——mesh/relay/p2p/socks 从当前 env 回落连接参数。
- **users[]**：凭据面（access_key / access_key_secret / access_key_id / owner）——明文 + 文件 600。
- **contexts[]**：env+user 组合 + 卷覆盖；`current-context` 指针写在本文件。
- **解析优先级**：`--context` > `--env`+`--user` > `current-context` > 旧 `SCLIENT_ENV` 映射。
- **脚本化**：`sclient --env sg-prod --user alice upload big.bin`；环境变量 `SCLIENT_CONTEXT` / `SCLIENT_ENV` / `SCLIENT_USER` 同效。

**迁移（一次性）**：启动时检测到旧 `~/.config/sproxy/sclient.yaml` 且无 config.yaml → 自动导入为 context（名 = default 或 `--env` 指定），打印「已导入为 context <name>；旧文件保留可删」。迁移后**不再读取旧文件**。

**上下文切换命令**：

```bash
sclient context list              # 列出全部 context（标 * 当前）
sclient context use sg-prod       # 切换 current-context
sclient context get [name]        # 显示解析后合并视图（secret 脱敏）
sclient context set demo --env-name sg-prod --user-name alice   # 创建/更新 context
sclient context delete <name>     # 删除（current 拒绝）
sclient context rename <old> <new>
sclient env list / env use <name>     # 切环境
sclient user list / user use <name>   # 切用户
```

**凭据命令作用于当前 context**：`trust register [username]` 用当前 env 注册并**自动切到该用户**；`trust login [username]` / `trust renew` 作用于当前 context 的 env/user 段。

## 客户端配置（sclient，统一 context 模型）

**唯一配置文件 = config.yaml**（environments/users/contexts 三件套，context 模型单一
事实源），默认路径基于 XDG：

| 平台 | 路径 |
|---|---|
| Linux | `~/.config/sproxy/config.yaml` |
| macOS | `~/Library/Application Support/sproxy/config.yaml` |
| Windows | `%LOCALAPPDATA%/sproxy/config.yaml` |

`--config` flag 可覆盖默认路径（指向任意 config.yaml）。旧平铺 `sclient.yaml` 只在
**首次运行**（无 config.yaml 时）自动迁移一次；迁移后不再读取，旧文件保留可删。
历史路径 `~/.sclient.yaml` 仅提示不再使用。

**SCLIENT_ENV 仅作 `--env` 默认值**（覆盖 current-context 的 environment），不再选择
配置文件路径（v1 曾按 `SCLIENT_ENV=prod → sclient.prod.yaml` 切换文件，已废除）。

**无 config.yaml 时**：需要 server_url/凭据的命令（上传/下载/trust/config 等）
fail-closed 报错并指引 `sclient context set` 创建；本地命令（version/sealfile/
genkey/identity 等）不受影响。

**凭据写入唯一路径**：`trust login` / `trust renew` / `trust register` 回填
config.yaml 的 user 段（不再有平铺形态）。

完整字段：

| 字段 | 类型 | 默认值 | 说明 |
|---|---|---|---|
| `server_url` | string | `https://127.0.0.1:18083` | sproxy 服务端地址 |
| `timeout` | int | `300` | HTTP 客户端超时（秒） |
| `tunnel_key` | string | (空) | **已废除**（被忽略，仅历史兼容）；隧道密钥现由凭据 SK 经 HKDF 自动派生，无需配置 |
| `chunk_size` | int64 | `4194304` (4 MiB) | 默认分块大小 |
| `max_chunk_size` | int64 | `0` | 自适应分块上限；0 = fallback 到 64 MiB |
| `access_key` | string | (空) | SproxySig 认证 AccessKey（服务端凭据 Ring 中的 AK，见首启日志 / `sclient trust` 登记的 AK） |
| `access_key_secret` | string | (空) | SproxySig 认证 AccessKeySecret（对应 AK 的 SK——本地密钥，仅计算签名，永不上线） |
| `allow_transport_fallback` | bool | `false` | 允许隧道/xfer 初始化失败时回退直连 |
| `hub_url` | string | (空) | mesh/relay/p2p 共用的 hub 地址（http(s) 或 ws(s)，可带 /ws 路径）。为空时各命令按自身语义回落（mesh→server_url，p2p→报错，relay→本地默认） |
| `relay_token` | string | (空) | **已废除**（不再有该配置键）：hub 注册准入由服务端凭据 Ring 的 SproxySig AK+HMAC proof 提供；配置该键不生效 |
| `node_id` | string | (空) | 本节点默认 ID（mesh/p2p/relay 信令来源与寻址目标；为空回落主机名） |
| `peer_fingerprints` | []string | (空) | 对端身份指纹 pinning 列表（64 hex 或 `sha256:<64 hex>`，逗号分隔）。仅 `sclient tunnel --xfer <name>`（xfer/mux 隧道）消费：握手时 fail-closed 校验对端 Ed25519 身份指纹，防 MITM。对端指纹取 `sclient identity fingerprint` 带外固化；本端身份由 `sclient identity generate` 生成（XDG 目录 `sproxy/identity.json`）。需配置 `access_key`/`access_key_secret`（派生隧道密钥使握手执行；缺 key 但配置了身份/指纹时 fail-closed 报错）。传统隧道/文件直连命令不走 xfer 握手，配置此项会 fail-closed 报错（指引使用 `--xfer`），不静默跳过 |
| `xfer_ca_file` | string | (空) | 受信 CA 文件路径（PEM；等价 `--ca-file`；来自环境 `ca_file`）。**统一 TLS 策略**：经 `rootPreRunE` 回落注入全局 `--ca-file`，覆盖 HTTP 直连/传统 `/tunnel` 隧道/xfer `tcp+tls` 以及 mesh/relay/p2p/trust 等全部出站 TLS 面。为空时用系统根池严格校验（服务端自签证书时报 `x509: certificate signed by unknown authority`） |
| `xfer_insecure` | bool | `false` | 跳过 TLS 证书校验（等价 `--insecure`；来自环境 `insecure`）。**统一 TLS 策略**：经 `rootPreRunE` 回落注入全局 `--insecure`，覆盖全部出站 TLS 面（HTTP 直连/传统隧道/xfer 及 mesh/relay/p2p/trust）。xfer `tcp+tls` 面**仅限 loopback hub**（远程 fail-closed 拒绝，需改用 `xfer_ca_file`）；与 `xfer_ca_file` 互斥 |

> **TURN 中继配置（CLI flag，非配置键）**：TURN 凭据只在 sclient 发起 webrtc 打洞时
> 本地使用，**服务端无 TURN 配置**。动态 TURN REST 短期凭证（coturn 标准）通过 CLI
> flag 传入：`--turn-rest <url> --turn-rest-user <user> [--turn-rest-service <svc>]`
> （`--turn-rest-user` **必填**：配 `--turn-rest` 时缺省会命令终止），
> 支持命令为 `mesh connect` / `p2p connect` / `socks` / `udp map` / `mesh node`。REST 优先于
> 静态 `--turn`/`--turn-user`/`--turn-pass`；失败降级回落静态凭据（若有）/仅 STUN
> （不 panic）。安全边界：
> 端点默认强推 `https://`，明文 `http://` 仅限 loopback；URL/username/service 上限 512
> 字符。详见 [cli.md](./cli.md) 的「TURN 中继」段落。

> **mesh 端到端加密（L↔T 数据面，与 SproxySig SK 解耦）**：数据面加密**与 SproxySig SK 解耦**——
> 会话密钥由 ECDH（L/T 各自的 Ed25519 身份经握手派生，前向保密）+ 公开指纹派生的静态密钥
> 构成，**不是**由 SK 派生（SK 是群准入凭证：L/X/T 三节点都持有；中间节点即使持有 SK
> 也无法派生会话密钥，读不到 L⇄T 明文，只能透传密文）。**默认启用**（`sclient mesh connect`
> 不传 flag 即开；`--no-e2e` 关闭，旧脚本 `--e2e=false` 亦生效）+ 本端身份
> （`--e2e-identity`，默认 XDG 目录 `sproxy/identity.json`，或 `NodeConfig.Identity` 字段）
> + 对端指纹 pinning（`--e2e-peer-fp` 白名单；无 pin = 纯 ECDH 防窃听、无 MITM 防护并告警，
> 显式 pinning 防 MITM——安全开关生效状态可观测，禁静默降级）。升级顺序：先升级所有 T/叶子
> 节点，再升级发起端 L（新叶子兼容旧客户端的明文）。X 侧只做
> 字节泵（`ServeE2ERelayStream` / `ServeE2ERelay`），不建隧道不解密。当前接入范围
> （#406/#408/#410/#412 已全量落地，覆盖全部选路路径）：**① hub 中继 L 直连 T**
> （mesh.Dial + DialE2EStream + leaf.go DetectE2E + Result.EndToEnd）；**② via-relay:X
> 多跳**（X 中间节点持 SK 也只透传密文：leaf.go 识别 `Path="via-relay"` 不透传解密，
> 拨目标 T 后把 Path 置空的 e2e 帧写回，T 据此识别自己是对端再解密）；**③ webrtc/mDNS
> 直连**（DialWebRTC 配 E2E 时跳过普通 dial 帧防帧序冲突，包 DialE2EStream）。
> **④ via-direct:X 出口拨号失败即失败**（X 未在 egress 超时内回结果帧 → fail-closed，
> 出口未确认就绪不假成功）。

### Hub 中继配置（服务端）

服务端 `sproxy.yaml` 支持以下 hub 配置段：

```yaml
hub:
  enabled: true                      # 启用 Hub 中继模式（默认关闭）
  node_id: "sproxy-node-1"           # 节点标识，空串自动生成
  dht: ""                            # 节点发现表：""= 内置内存 DHT（默认）；"kad" = Kademlia
  dht_persist_file: ""               # kad k-bucket 落盘路径（仅 dht: kad 时消费；空 = 关闭）
  federation:
    enabled: true                    # 启用 hub 联邦（hub-to-hub peering）
    persist_file: ""                 # 联邦候选节点表持久化路径（空 = 关闭）
  transports:
    ws:
      enabled: true                  # 启用 WebSocket 传输监听
      listen: ":18084"               # WebSocket 监听地址
      path: "/ws"                    # WebSocket 升级路径
    tcp:
      enabled: false                 # 裸 TCP 中继传输（默认关；显式开启才生效）
      listen: "127.0.0.1:18084"      # TCP 中继监听地址（默认 loopback，远程需显式配置）
    quic:
      enabled: false                 # QUIC 中继传输（UDP 形态，默认关；显式开启才生效）
      listen: "127.0.0.1:18088"      # QUIC 中继监听地址（默认 loopback，远程需显式配置）
```

- `transports.quic`：QUIC 中继复用 `ext/quic`（quic-go，UDP）。连接接入后走与
  WS/TCP 完全相同的注册/鉴权/中继路径（`xfer.Listener` 抽象传输无关）。QUIC 自带
  TLS（ALPN `sproxy-quic`）：生产应显式配置环境变量 `SPROXY_QUIC_CERT_FILE` +
  `SPROXY_QUIC_KEY_FILE`（监听证书），客户端经 `SPROXY_QUIC_CA_CERT`（或系统 CA
  池）完成真实校验；未配置时回落开发用自签证书（同 `ext/quic` 语义）。

- `dht_persist_file`：非空且 `dht: kad` 时启用 k-bucket 落盘，重启后恢复上次发现缓存
  （不冷启动）。快照只存 id/route_id/addr（发现缓存无 secret）；损坏/缺失/超限文件按
  空桶启动。路由表仍 hub 权威，DHT 持久化是**缓存语义**。缺省关闭（零行为变更）。
- `federation.persist_file`：非空时把联邦候选节点表持久化，重启后恢复上次同步的候选。
  快照只存 id/addr/mesh（发现缓存无 secret）；损坏/缺失文件按空候选启动。缺省关闭
  （零行为变更）。文件均 0600 权限 + temp/rename 原子写。

### 跨节点同步（`sync_remotes` / `mesh`）

`sync_remotes` 描述「有哪些远端」，`mesh` 段描述「A 侧怎么接触 hub 与信令」。两个载体：

```yaml
sync_remotes:
  - name: "node-a"            # direct：HTTP 直连（必须有 url + access_key/access_key_secret）
    url: "https://192.168.1.10:18083"
    access_key: "ak-…"
    access_key_secret: "…"
  - name: "node-b-mesh"       # mesh：经 mesh 隧道（必须有 node/volume/peer_pins；不需要 url/凭据）
    kind: "mesh"
    node: "node-b"
    volume: "main"
    peer_pins: ["sha256:…"]
    transport: "auto"         # relay | auto | webrtc

mesh:
  hub_url: ""                 # 空 = 本机 hub（自连）；非空 = **远端 hub**（需凭据，见下）
  node_id: ""                 # WebRTC 信令用的本节点 ID；transport=webrtc 时必需
  access_key: ""              # 远端 hub 的 SproxySig 凭据（hub_url 留空时无需配置）
  access_key_secret: ""
  skey_id: ""
  insecure_tls: false
  stun: ["stun:stun.l.google.com:19302"]   # 实例级 ICE（本进程独享，不污染 CLI 全局）
  turn: []
  turn_user: ""
  turn_password: ""
```

**`transport` 选路矩阵**（`kind: mesh` 时生效）：

| 值 | 打洞 | 回落 hub 中继 | 前置 |
|---|---|---|---|
| `relay` | ✗ | ✓（唯一路径） | — |
| `auto`（缺省） | 尝试 | ✓ | 无（无 `mesh.node_id` ⇒ 退化为纯中继） |
| `webrtc` | 必须 | **✗**（失败即报错） | `mesh.node_id`（配置期与运行期**双重** fail-closed） |

**启动期校验（fail-fast）**：`hub_url` 非空时必须有 `access_key`/`access_key_secret`/`skey_id`
且 URL 为 http(s)；`transport: webrtc` 必须有 `mesh.node_id`；两者都只在**确有 `kind: mesh` 远端**时校验。

**B 侧形态（两种，二选一）**：对端 sproxy 的 `remote_read.listen` / `remote_write.listen` 强制
loopback，跨节点可达性由 mesh 提供 ⇒ B 侧必须把这两个地址**宣告**为服务并允许出口拨号：

1. **进程内角色（推荐，`mesh.node.enabled: true`）**：由 sproxy 自身承担，部署形态收敛为单进程。
   服务声明按 `remote_read`/`remote_write` 的**监听地址自动派生**（`volread`/`volwrite`），
   并自动精确放行这些 loopback 地址；`mesh.node.webrtc: true` 时同时接受 WebRTC 直连。
   `node_id` 回落链：`mesh.node.node_id` → `mesh.node_id` → `hub.node_id`。

   ```yaml
   mesh:
     node:
       enabled: true
       webrtc: true          # 接受直连；false = 只提供中继
       # hub_url: ""         # 空 = mesh.hub_url；再空 = 本机 hub
       # extra_services: ["ssh:127.0.0.1:22"]
   ```

2. **外部 sidecar**（不在服务端进程内跑 mesh node 时）：

   ```bash
   sclient mesh node --hub wss://hub.example.com/ws --node-id node-b      --service volread:127.0.0.1:19000 --service volwrite:127.0.0.1:19001 --dial-allow
   ```

**安全说明（重要）**：WebRTC 直连**只是数据面**（绕过 hub 中继，不绕过授权）。授权仍逐请求在隧道层
生效：A 侧必须通过双向 Ed25519 指纹 pin（`peer_pins`）握手，B 侧再做 `mesh_readers` 的
**scope 校验**（`read`/`write`/`rw`，读不隐含写）+ 卷 ACL + 文件级锁。出口拨号另有白名单
（`--dial-allow` / 服务宣告地址），是 B 侧的第二道闸。

### 当前目录（cd / pwd）

sclient 支持工作目录概念，持久化到 XDG cache（`~/.cache/sproxy/current_dir`）。
详见 [cli.md](./cli.md)。

## 示例

### 服务端

```yaml
# sproxy.yaml
addr: ":18083"
storage_root: "/var/lib/sproxy/storage"
owner_quotas:
  "*": "10GiB"        # 默认每租户 10 GiB（人类可读，= 10737418240 字节）
  alice: "20GiB"       # alice 20 GiB（人类可读）

`owner_quotas` 对**外部卷同步的 staging 中间态**同样生效（P5，quota per-owner）：同步任务
（push 到 baidupcs/WebDAV/S3 卷，或用户卷）写本地 staging 时按任务 owner 分桶预留——
owner 配额不足则该文件失败（任务不中止，记 ActionError），上传完成立即释放。未配置
owner 的配额（scopeFor 返回 nil）→ 不装配 staging 配额（兼容旧装配）。
# max_upload_bytes：普通上传请求体上限（可配置；0 = 默认 1 GiB）
# max_file_meta_bytes：文件自定义 meta（FileMeta.Extra）完整 JSON 上限（默认 10 MiB；
#   x_ 自定义字段支持嵌套 map/array，只限制序列化后大小）
# 凭据不再写在配置文件：**零凭据启动**（U3）——首个注册者必须是服务端本机回环
# （POST /api/credentials/register 来源为 loopback；远程首注册被 403 拒绝，防远程抢占 admin），
# 该注册者成为 admin；后续经 sclient trust renew 轮换、/api/credentials 管理。
# 默认 registration.force_totp=false = 简单 AK/SK 模式：register 响应返回
# {ak, sk, skey_id}（SK 只返回一次）；Web UI 注册会自动保存到本浏览器并校验。
# **v2 SproxySig 的 skey-id 必传**（除 trust renew 引导）：手动填写 AK/SK 时必须同时提供
# Key ID（= 注册响应的 skey_id / trust renew 回填的 access_key_id），否则所有请求 401。
# mesh 身份从 AK 派生、隧道密钥由 SK HKDF 派生——mesh/tunnel 密钥均由凭据自动派生，无需手动配置。
registration:
  disable: false        # false=允许注册（默认）；true=禁止注册（仅存量用户）
  force_totp: false     # true=TOTP 注册分支（sclient trust login 登录回填）；默认简单 AK/SK
  session_ttl: 7d       # TOTP 登录（web）session SK 有效期（默认 7 天）
  cli_ttl: 168h         # TOTP 登录（cli 回填）session SK 有效期（默认 7d，D3）
  login_fail_limit: 5   # per-AK 登录失败锁定阈值（U4，默认 5）
  login_fail_window: 15m # per-AK 锁定窗口（U4，默认 15m）
allow_insecure_loopback: false  # 无凭据时回环是否放行读取（默认 false 更严格）
credential_ttl: 720h  # SK 默认有效期（默认 30d）

server_timeouts:
  read_header: "5s"
  read: "30s"
  write: "30s"
  idle: "60s"
  shutdown: "30s"

rate_limit:
  enabled: true
  requests: 100
  window: "1s"
```

### 客户端

```yaml
# ~/.config/sproxy/config.yaml（context 模型单一事实源）
apiVersion: sclient/v1
kind: Config
current-context: default
environments:
  - name: default
    server_url: "https://proxy.example.com"
users:
  - name: default
    access_key: "ak-meshA-3f8a..."
    access_key_secret: "0123...（64 hex，与服务端该 AK 对应的 SK 一致，见首启日志 / `sclient trust` 输出的 SK）"
contexts:
  - name: default
    environment: default
    user: default
```

## 百度网盘后端（BaiduPCS plugin）

`sproxy baidupcs --bduss <BDUSS> [--binary /path/to/BaiduPCS-Go] [--root /baidu]`
百度网盘存储后端自检。独立 module（pkg/volume/ext/baidupcs）引用外部 fork，二进制优先+库兜底。

### 存量 blob md5 不可靠的自动收敛（`extra.reconcile_scan_prefix`）

百度 PCS 对**分片上传**的对象会在 `ls -l` 里标 `(可能不正确)`——这是**后端固有行为**，
不是 sproxy 缺陷。sproxy 会把这类存量对象自动登记为事项（`blob_md5_unconverged`），
由 issues-retry 每 5 分钟调 `RepairOne`（读回密文 → 同名覆盖 → 复验）逐个收敛。
延迟批量校验（secretdata 大对象 `VerifyMany`）同样适用：`block_list` 逐块一致但远端 md5 未权威时，
校验仍判内容一致（不阻断上传），同时登记 `blob_md5_unconverged`（无本地副本，后台走 `RepairOne` 读回同名重传收敛）。

**配置**（不配置 ⇒ 该卷不扫描；sproxy 不猜卷根）：

```yaml
volumes:
  - name: mydisk
    type: baidupcs
    extra:
      baidu_root: "/path/to/baidu-root"
      # 卷内相对 key；填要扫的子树（如卷根容器名），不要填本机绝对路径
      reconcile_scan_prefix: "s/ctr0EXAMPLE0001"
```

**能力作用域（重要）**：`(可能不正确)` 是百度 PCS 特有标记，修复动作作用于**物理 blob**，
所以该能力**只存在于实现 `ReconcileCapable` 的底层存储卷**（目前仅 `baidupcs`）。
local / s3 / webdav / ftp 无此概念，配了会得到明确的配置问题告警（**不再静默跳过**）。

**配在包装卷上也支持**（如 `secretdata`）：sproxy 会把逻辑前缀翻译到基础存储卷，
事项归属与执行都落在基础卷（物理 blob 属于它）：

```yaml
volumes:
  - name: mydisk
    type: baidupcs
    extra:
      baidu_root: "/path/to/baidu-root"
  - name: baidu                      # secretdata 包装卷
    type: secretdata
    extra:
      target: "mydisk/s"             # 基础卷/子路径（必须有子路径）
      reconcile_scan_prefix: "ctr0EXAMPLE0001"   # 实际扫 mydisk 的 "s/ctr0EXAMPLE0001"
```

执行计划与配置问题都会在启动日志中可见：

```
INFO  存量 md5 扫描：由包装卷配置驱动 volume=mydisk via=baidu prefix=s/ctr0EXAMPLE0001
WARN  存量 md5 扫描配置无效（该卷不会扫描） error="卷 \"main\"（type=local）不支持 reconcile_scan_prefix：…"
INFO  存量 blob md5 不可靠：已登记为待复查事项（后台自动修复） count=263
```

## 外部卷容量纳管（C2-C4）

外部卷（baidupcs/webdav/s3/sftp 系统盘 + 用户卷）的容量是**本系统可用限额**（UserVolume.Capacity
或 volumes[].vol_capacity；0 = 不限）——与本地卷（owner_quotas 物理资源）不同，外部卷不占
本机磁盘，限额是「本系统授权占用外部卷的额度」。

- **卷级计数记账（FS 层强制，2026-10-10）**：外部卷（配置卷 + 用户卷）在 **backend FS 层**统一包
  `capacity.CapacityFS`——写入累计（超限 fail-closed 拒绝）、删除/覆盖/改名/服务端 Copy 释放。
  因此**凡经 `be.FS()` 的写路径**（HTTP 上传、云转存、同步 push、备份、服务端 Copy·Move）
  都被同一卷级计数器拦截，保证「**所有用户在该卷的占用之和 ≤ 卷限额**」（跨 owner 共享）。
  - 配置卷：用 `PoolCounter` 复用该卷 `vol_capacity` 池（与路由排序/指标/对账同源）；
  - 用户卷：用持久化 `VolumeCapacityCounter`（`<root>/<owner>/meta/volume/<name>.capacity`，
    **非 .json**——避开 UserVolumeStore 的 `*.json` 扫描；重启 Load 续用）；
  - 用户卷限额**从创建期即生效**（不再等重启 restore）。
- **用量查询**：`GET /api/volumes/user`（用户卷）与 `GET /api/volumes`（系统盘）返回每卷
  `usage`（本系统已用）；backend 支持时另有卷总量（baidupcs 配额 / S3 bucket 用量，
  WebDAV 无标准 API 仅限额维度）。
- **Web/CLI**：卷面板 + `sclient volume list` 显示容量/已用。

### SFTP 后端配置（volumes[] type=sftp）

SFTP 外部后端（pkg/volume/sftp，V3 plugin）：任意 SFTP 服务（OpenSSH 等）作为 sproxy 卷。

```yaml
volumes:
  - name: remote-sftp
    type: sftp
    vol_capacity: 10737418240   # 本系统可用限额（可选）
    extra:
      url: sftp://backup@nas.example.com:22/backup
      password: "..."          # 或 private_key 二选一
      # private_key: |          # 私钥内容（与 password 二选一；fail-closed 至少一个）
      #   -----BEGIN OPENSSH PRIVATE KEY-----
      #   ...
      root: ""                  # 远端根（可选；默认用户主目录）
```

- 认证：`private_key` 或 `password` 至少一个（fail-closed：SFTP 无匿名目标）
- 健康探针：后端实现 `registry.HealthProbe`，`GET /api/volumes` 的 `state` 字段可观测
  （healthy/degraded/unknown，30s 缓存）
- 依赖：`github.com/pkg/sftp`（评估通过：纯 Go + 社区活跃，Go 1.25+）

### FTP 后端配置（volumes[] type=ftp）

FTP 外部后端（pkg/volume/ftp，V3 plugin）：任意 FTP 服务（NAS、企业遗留 FTP 服务器等）作为 sproxy 卷。
sproxy 只做**客户端适配**（不提供 FTP 服务端），恒用**被动模式（PASV）**。

```yaml
volumes:
  - name: remote-ftp
    type: ftp
    vol_capacity: 10737418240   # 本系统可用限额（可选）
    extra:
      url: ftp://user@host:21/path   # 非空、scheme 必须为 ftp、含用户名与主机
      password: "..."               # 必填（FTP 无匿名目标）
      root: ""                      # 远端根（可选；默认服务器登录目录）
```

- **配置键（fail-closed）**：`url`（必填，scheme 必须 `ftp`）、`password`（必填）为必填；
  `ftps://` / `sftp://` scheme 直接构造失败（不静默明文降级）；`root` 可选。
- 健康探针：后端实现 `registry.HealthProbe`（NOOP），`GET /api/volumes` 的 `state` 可观测。
- 能力边界（已知限制，不承诺）：**无 FTPS**（仅明文 FTP）、无 EPSV/IPv6、**无自动重连**
  （断连后依赖上层同步任务重试）、控制连接命令响应无超时、`mtime` 不可设置（FTP 协议无标准机制）。
- 依赖：纯标准库（`net`/`net/textproto`），无新增第三方依赖。
