<!--
Copyright 2026 The Cocomhub Authors. All rights reserved.
SPDX-License-Identifier: Apache-2.0
-->

# sproxy 文档索引

> sproxy：轻量文件上传/下载/删除服务 + 加密隧道 + mesh 内网穿透，附带 `sclient` 客户端二进制。

本目录是**现行事实源**（功能文档）。历史设计/计划文档已归档至 [docs/archive/](./archive/README.md)。

## 功能文档

| 文档 | 内容 |
|------|------|
| [api.md](./api.md) | HTTP API 参考：文件/目录/分块上传下载/批量/搜索/分享/版本/云端下载/存档/隧道/hub/凭据/mesh 端点与错误码 |
| [ai-integration.md](./ai-integration.md) | **面向 AI 客户端接入**：MCP server（标准工具协议）、S3/WebDAV 协议直连、事件流 SSE（文件变更感知） |
| [auditing-playbook.md](./auditing-playbook.md) | **代码审计手册**：九类高发模式 + 判据 + 本仓真实反例（含 6 个被证伪的「假缺陷」），审计按「信号→判据→反例」三步走 |
| [webui-capabilities.md](./webui-capabilities.md) | **v2 前端能力矩阵与收敛纪律**：能力表（最新请求胜出/防重复提交/数量三态/空态门控/错误文案/i18n/焦点陷阱…）、门禁清单、历史教训 |
| [error-semantics.md](./error-semantics.md) | **错误语义与状态码权威对照**：三条硬规则（判定不绑文案 / 用户文案必须中文 / 4xx vs 5xx）、状态码矩阵（400/401/403/404/409/501/502/503/507）、前端 kind→可重试、同步失败分类（network/fatal）、集合契约、四道门禁（R72/R73/error-impl-single/error-status）与「新增错误 checklist」 |
| [read-contracts.md](./read-contracts.md) | **读操作的「结果不完整」契约**：`partial`（读不到）/ `truncated`（没读完）/ `partial_reasons`（统计偏小）三者分开命名；含全部读端点契约表、「已核实无需改」清单与新增读接口检查清单 |
| [success-contracts.md](./success-contracts.md) | **写操作的「成功契约」**：成功语义必须机器可判定（`outcome` 枚举 / `removed` 数量）、不得提供未被区分出的值、数量口径与列表接口一致；含全部写端点的契约表、三个陷阱与新增端点检查清单 |
| [concurrency-invariants.md](./concurrency-invariants.md) | **清理动作与并发写者的不变量**：`Remove`/`RemoveAll` 只保证「那一刻」；四个实例（缓存空目录回收 / secretdata 空容器回收 / 清空回收站 / 孤儿临时目录清理）的解法、已确认安全清单、新增清理动作的 5 条检查清单 |
| [architecture.md](./architecture.md) | 分层传输架构（xfer / mux / tunnel / hub）、正向 HTTP 代理数据流与多租户存储布局 |
| [decorator-capability-forwarding.md](./decorator-capability-forwarding.md) | **装饰器可选能力转发权威记录**：漏转发 ⇒ 类型断言恒 false ⇒ 静默降级；含能力枚举单一事实源与装饰链下探约定 |
| [gates.md](./gates.md) | **门禁索引**：R 编号 → 断言所在测试位置（结构门禁 > 运行时用例），新增门禁必须登记 |
| [cli.md](./cli.md) | sclient 全部子命令参考（upload/download/list/stat/mv/cd/tunnel/relay/sync/socks/udp/mesh/http-proxy/cloud-download/context/identity 等） |
| [config.md](./config.md) | 服务端配置字段（含 cloud_downloader 配置族 / hub 传输）、优先级、SIGHUP 热重载、备份/恢复、WebDAV 网关、客户端 context 模型 |
| [deploy.md](./deploy.md) | 部署指南：Docker Compose、Helm chart、镜像、生产建议 |
| [tunnel.md](./tunnel.md) | 加密隧道协议规范（帧协议、加密参数、路由模式、安全性） |
| [mesh-testing.md](./mesh-testing.md) | Mesh 内网穿透实测指南（云服务器 + 两台 NAT 电脑） |
| [federation.md](./federation.md) | **联邦卷设计规格**：把远端 hub 的卷以只读挂载暴露到本地卷视图（复用 hub 联邦节点表 + mesh 数据面） |
| [cdn.md](./cdn.md) | **CDN WebSocket 前置指南**：强管制网络下让 `hub.transports.ws` 稳定穿越 CDN（TLS 指纹归 CDN 终结） |
| [stealth.md](./stealth.md) | **被动伪装层**：JA3 指纹差异清单与 DPI 检测方法（不引入新混淆算法，只做形态对齐） |
| [glossary.md](./glossary.md) | Mesh 场景术语表（角色 / 网络关系 / 术语映射） |
| [meta-storage-consistency.md](./meta-storage-consistency.md) | 文件 Meta 在各卷类型（local/external/secretdata/enclosure）的一致语义与已知边界 |
| [derived-data.md](./derived-data.md) | **衍生数据生命周期权威清单**：`pkg/files` 内不在 `user/` 桶、按 rel 派生存储位置的条目（R65 门禁强制本表与代码一致） |
| [repair.md](./repair.md) | **缺失分块修复链路权威说明**：何时需要修 / 能不能修（先判再读）/ 取源优先级（直链→转存→尾部探测）/ v1 vs v2 重算与 meta 改写 / 失败四分（失效·被打断·不适用·真失败）/ 运维命令与参数默认 |
| [secret-volume.md](./secret-volume.md) | **加密卷使用文档**：`type=secrets` + `type=secretdata` 的配置/寻址/API/CLI、安全模型与配额 |
| [roadmap.md](./roadmap.md) | **设计发展规划**：文件服务 / 多卷 / 云同步 / 跨墙可识别性 / 性能五方向的现状盘点、差距分析与 P0/P1/P2 演进路线图 |
| [testing/virtual-time-conversions.md](./testing/virtual-time-conversions.md) | 测试固定等待清理台账（R14 门禁引用） |
| [testing/ci-critical-path.md](./testing/ci-critical-path.md) | CI 关键路径测量方法、耗时基线、重包拆分与排队治理（含取证命令） |
| [testing/ci-optimization-summary.md](./testing/ci-optimization-summary.md) | CI 耗时治理**收口总结**：整体效果（wall 830s→494s）、逐轮数据、当前瓶颈、被数据否决的候选 |
| [testing/ci-hotspot-analysis.md](./testing/ci-hotspot-analysis.md) | CI 高耗时**深度剖析**：CPU profile 归因（3.9× 核满）、4429 次 scrypt 派生、55 处可用 mock 的用例、10 处必须真实 KDF |
| [dev-tools.md](./dev-tools.md) | 已入库开发工具（运行中实例全能力冒烟 `tools/e2echeck` / 上传吞吐 `tools/uploadperf` / 变异验证 `make mutcheck` / 回归审计 `make regression-audit`）与「临时程序何时该整合入库」的判据 |
| [external-dependencies.md](./external-dependencies.md) | **外部依赖行为清单（测试锁定）**：第三方 CLI/REST/直链/CDN 等外部契约逐项登记 + 对应测试；外部行为变化先对照此表判定 |
| [grafana/README.md](./grafana/README.md) | Grafana dashboard 导入说明（`sproxy-dashboard.json`，Prometheus 数据源） |

## 进行中的设计（docs/designs/）

`docs/designs/` 放**尚未落地**的设计/规划；某项落地后把正文收敛进对应的根级权威文档并从该目录删除。

| 设计 | 状态 | 内容 |
|------|------|------|
| [2026-12-02-infrastructure-hardening](./designs/2026-12-02-infrastructure-hardening.md) | 规划（未实施） | 基础设施加固：部署面正确性（环境变量/Helm 渲染/探针）、崩溃与请求可观测性、死配置收敛、工程化治理（容器加固/覆盖率/fuzz/超长函数）；含 B1–B8 批次拆分 |
| [design-http-orchestration.md](./design-http-orchestration.md) | 待评审 | 通用 HTTP 编排基座（`pkg/pipe` + `pkg/httpc`）：超时/重试策略外置，消除第三方库内隐藏策略 |
| [design-http-client-policy.md](./design-http-client-policy.md) | 实施中 | HTTP 客户端策略化与收敛：场景盘点、可替换退避策略、行为收敛管理 |
| [design-avoid-boot-full-scan.md](./design-avoid-boot-full-scan.md) | 设计稿 | 外部卷（secretdata over 网盘）避免首次启动全量扫描 |

## 归档

- [docs/archive/](./archive/README.md) — 已实现功能的历史经验沉淀（代码审查方法论 / mesh 演进 / 架构决策 / benchmark CI 稳定性 / 协作规则 / CI 合并流程）
- `docs/archive/` 另含 2026-09-20 自 `docs/superpowers/learnings/` 移入的 4 份活跃规则文档
  （agent-operating-rules、ci-merge-process、benchmark-ci-timeout-disk-io、gofix-before-pr）

## 文档维护约定

- 改动 API/配置/CLI 行为时同步更新对应根级文档（门禁 R9/R15 防漂移）
- 新增功能设计不必留在 docs/ 顶层；实现落地后把**经验教训**沉淀到 `docs/archive/` 对应主题
- 纯文档改动走 CI docs-only 占位通道（见 `ci-docs-only.yml`），可快速合并
