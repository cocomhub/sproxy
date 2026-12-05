# 部署指南（IaC 总览）

> 三套部署路径互补：Helm（Kubernetes 应用描述）→ Terraform（基础设施声明式管理）
> → Ansible（裸机/VM）。roadmap 11.10-⑦。
>
- **探针 scheme 与 `tls.enabled` 同源**（2026-12 修复）：chart 的 `tls.enabled`（默认 `false`）同时决定
  ① 容器环境变量 `SPROXY_TLS_ENABLED`、② `livenessProbe`/`readinessProbe` 的 `scheme`。
  两者不同源时的真实后果（实测）：进程听 HTTPS 而探针走 HTTP ⇒ 明文请求打 TLS 口返回 **400**
  ⇒ liveness 恒失败 ⇒ CrashLoopBackOff。置 `tls.enabled=true` 用自签证书监听 HTTPS（kubelet 不校验证书）。
- **`resources` 单一定义**（2026-12 修复）：此前模板里硬编码了一份资源块、又渲染 `.Values.resources`，
  严格 YAML 解析报重复键、`--set resources.*` 语义不明。现在只由 `.Values.resources` 决定。
- **Secret 注入生效需 env 支持**（2026-12 修复）：`SPROXY_API_KEYS` / `SPROXY_METRICS_TOKEN` 现在真的
  会被读取（此前 viper 未注册这些键 ⇒ 静默失效）。`tunnel_key` 已随凭据 store 化废除，不再注入。

## 1. Helm（Kubernetes）

```bash
helm install sproxy ./deploy/sproxy-helm --set image.tag=v0.21.0
```

- **版本号自动 bump（不要手工改）**：`Chart.yaml` 的 `version`/`appVersion` 由 release-please 的
  `extra-files`（`type: generic`）自动更新——两行都带行内注解 `# x-release-please-version`。
  必须用 `generic`（逐行文本替换）：`type: yaml` 会整文件 unmarshal→marshal，**把文件头的 SPDX
  注释抹掉** ⇒ 发布 PR 的 `make check-format`（addlicense 重新补头）必然红。门禁 R65 守住这三点。
- **默认零行为变化**：`ingress.enabled=false` / `secret.create=false` / `hpa.enabled=false`
  （新增资源全部 `if enabled` 包裹，既有部署零 diff）。
- **Ingress**：`--set ingress.enabled=true --set 'ingress.hosts[0].host=files.example.com'`
  （TLS 可选：`ingress.tls.enabled=true` + `secretName` 或 cert-manager）。
- **Secret（敏感配置）**：`--set secret.create=true --set secret.apiKeys=user:key`
  以 `stringData` 注入 `SPROXY_API_KEYS` / `SPROXY_METRICS_TOKEN` / `SPROXY_TUNNEL_KEY`
  环境变量，不落 ConfigMap 明文。
- **HPA**：`--set hpa.enabled=true`（CPU 利用率扩缩容）。
- **PDB**：默认 `enabled=true`（minAvailable=1，多副本排水保护）。
- **滚动更新不中断**：默认 `strategy.type=RollingUpdate` + `rollingUpdate.maxUnavailable=0` /
  `maxSurge=1`（`values.yaml` 可覆盖）——新 Pod Ready 前不删旧 Pod，单副本升级也不出现
  「零就绪副本」窗口（单副本下行为与 Recreate 等价）。
- **探针分工**：`readinessProbe` 走 `/readyz`（依赖就绪才计入 Ready，升级真正等业务就绪）；
  `livenessProbe` 保持 `/healthz`（进程存活）。
- **`replicaCount=0` 与 PDB 冲突**：`pdb.enabled=true` 时模板 `required` 拒绝渲染（fail-closed）。

### 容器加固基线（2026-12）

三套部署路径统一按「默认最严、放宽需显式」的原则配置：

| 项 | Helm（`values.securityContext.container`） | compose | Dockerfile |
| --- | --- | --- | --- |
| 只读根文件系统 | `readOnlyRootFilesystem: true` | `read_only: true` | —（由运行方决定） |
| 禁止提权 | `allowPrivilegeEscalation: false` | `no-new-privileges:true` | — |
| 丢弃 capabilities | `capabilities.drop: [ALL]` | `cap_drop: [ALL]` | — |
| seccomp | `seccompProfile.type: RuntimeDefault` | Docker 默认 | — |
| 可写兜底 | 挂载 `/tmp`（emptyDir）+ `/app/storage` | `tmpfs: /tmp` + 卷 | `VOLUME ["/app/storage", "/tmp"]` |
| 健康检查 | `livenessProbe`/`readinessProbe` | `healthcheck` | `HEALTHCHECK`（裸 `docker run` 也能探活） |

**只读根文件系统的两个必备可写点**（实测踩到，缺任一个容器起不来）：

1. **`/app/storage`**：卷根要写 `LAYOUT_VERSION`，否则
   `打开卷 "default" 根失败（/app/storage）: openat LAYOUT_VERSION: permission denied` ⇒ **启动 panic**；
2. **`/tmp`**：自签证书、上传 staging、临时文件都落这里。

compose 的 `healthcheck` 与 Dockerfile 的 `HEALTHCHECK` 都按「内置 TLS 默认开启」写
`https + --no-check-certificate`；若部署时设 `SPROXY_TLS_ENABLED=false`，**必须同时**改成
`http://`（否则探针 400 ⇒ 容器被判 unhealthy，实测）。

门禁 **R65** 守着这套基线（`internal/archcheck/iac_security_gate_test.go`），
变异验证 5/5 命中；`make iac-lint` 已接入 `check-ci`（此前定义了却无人调用）。

### 多副本写面限制（只读面水平扩展 + 单写主）

> 权威声明：**sproxy 多副本部署仅支持只读面水平扩展；写面只有一个写主（Write Leader）。**

- **只读面可水平扩展**：读请求（GET/list/stat/download 等）经 Service/Ingress 落到任意副本。
- **写面只认一个写主**：建议以 `replicaCount=1` 作为当前默认（唯一副本即写主，行为与单机一致）；
  若必须多副本，则**当前不做运行时强制**——写请求误发到读副本的后果不被保证（取决于本地存储状态），
  需部署方自行保证写请求只落到写主（`Deployment` 序号不稳定，需用 `StatefulSet` 等让「副本 0」
  稳定，再把写流量定向过去）。
- **PVC 限制**：chart 默认 `accessMode: ReadWriteOnce` ⇒ 多副本**不能同时挂同一卷**；多副本的前提是
  外部共享存储（外部卷/远端卷等），共享存储下的写冲突语义不由 helm 承担。
- **可观测**：`GET /api/mesh/status` 可见本节点角色/地址；写面排障以此为入口。
- 与「集群化写面唯一语义」一致：全局只允许一个写面（参见 `cluster.role=replica` 只读副本口径）。

## 2. Terraform（基础设施即代码）

```bash
cd deploy/terraform/examples
terraform init && terraform apply
```

- `modules/sproxy` 包装 `helm_release`：`image_tag` / `replica_count` / `ingress.enabled` /
  `secret.create` / `storage.size` 全部变量化。
- **Secret 值用 `sensitive = true` 标注**（tfstate 不明文展示）；从 TF vars/环境传入。
- 清理：`terraform destroy`（release 命名前缀统一）。

## 3. Ansible（裸机/VM）

```bash
ansible-playbook deploy/ansible/playbook.yml -i inventory
```

- `roles/sproxy`：渲染 config 模板 → systemd 或 docker 运行。
- `defaults/main.yml`：`sproxy_run_mode`（systemd|docker）/ 镜像 tag / 存储根 / 监听地址。
- 配置变更自动触发 `restart sproxy` handler。

## 4. 选择指南

| 场景 | 推荐 |
|------|------|
| Kubernetes 集群 | Helm（+ Terraform 管理 release） |
| 已有云基础设施 | Terraform module |
| 裸机/VM/边缘 | Ansible role |
| 开发/测试 | 直接 `make run` 或 docker run |

## 5. 启动自检：明文暴露告警（默认不阻断）

服务端启动时检查「非回环监听且未启用 TLS」的配置，并以 `WARN` 输出（字段 `detail`）。
覆盖范围（判据实现在 `pkg/server/config.PlaintextExposures`，有单测）：

| 配置 | 告警含义 |
|------|----------|
| `tls.enabled=false` + `addr` 非回环 | 文件 API 与 `POST /tunnel` 外层均为明文 |
| 上述 + `hub.transports.ws.enabled=true` | hub 节点注册/中继控制面也跟着明文 |
| `hub.transports.tcp.enabled=true` + 非回环 `listen` | hub raw TCP 中继无 TLS 变体，数据面明文 |
| `hub.transports.xfer_tcp.enabled=true` + `tls_enabled=false` + 非回环 | 隧道会话明文 |

**只告警不拒绝**：反代/CDN 终止 TLS 是合法部署（源站 loopback 明文）；此时监听应绑
`127.0.0.1` 或让告警可见即可。远程可达且无上游 TLS 时，请启用 `tls.enabled` / `xfer_tls`
或改用 `ws`/`quic`/`gRPC`（自带 TLS）。

## 6. 隧道并发容量口径（运维）

两条隧道面各自有「单连接 / 单节点 mux **同时处理流**」的上限，默认 **256**；语义是
**背压**（达上限暂停 `Accept`，不是直接报错），`mux` 的 `acceptCh`（默认 64）会再缓冲
一批，超出后才拒绝新流：

| 面 | 实现 | 上限 | 可覆写（代码） | 超限表现 |
|----|------|------|----------------|----------|
| 入口 xfer listener | `Tunnel.Serve`（`pkg/tunnel`） | 256 流 / 连接 | `tunnel.WithMaxConcurrentStreams(n)` | 暂停 Accept（客户端排队/变慢）；`acceptCh` 满后客户端收到 stream rejected |
| 中继叶子 | `relay.Serve`（`pkg/tunnel/relay`） | 256 流 / 节点 mux | `relay.ServeOptions.MaxConcurrentStreams` | 同上；hub 侧新开 relay 流可能 502 |

> **可配置**：服务端 xfer 连接用 `hub.max_streams`（默认 256，0/缺省 = 256）；
> 叶子侧 `sclient relay start` / `sclient mesh node` / `sclient p2p listen` 均支持
> `--max-streams`（默认 0 = 256）。传统 `/tunnel` 的 `Handler` 等其它装配仍用默认值
> （需要时传 `relay.ServeOptions.MaxConcurrentStreams` / `tunnel.WithMaxConcurrentStreams`）。

### 6.1 与其他上限的关系

- `hub.max_connections`（默认 256）限**每个监听/实例的连接数**，**不限单连接的流数**；
  两者相乘是单进程理论流并发上界（xfer：256 连接 × 256 流/连接）。
- `mux.acceptCh` 默认 64：背压期间继续缓冲 64 条；再超出由 mux 拒绝
  （日志/客户端表现为 `mux: stream rejected`）。
- 中继面每个叶子节点一条 mux（`relay.Serve`），256 是该节点**同时被中继**的流数上限。

### 6.2 内存口径（估算）

每活跃流 ≈ goroutine 栈（KB 级）+ 至多 ~64 KiB 未消费流控窗口缓冲 + 业务缓冲
（文件块 64 KiB / 中继出口连接与泵送）。按 `上限 × (64 KiB + 业务缓冲)` 估算：
256 流约「十几 MB 量级」。受限主机可下调；出口节点高并发可上调（同时核对
`hub.max_connections` 与出口 FD 上限）。

### 6.3 观测与排障

- hub 中继面：`sproxy_mux_streams_active` / `sproxy_mux_streams_active_max`
  （RouteTable 聚合）、`sproxy_mux_stream_longest_idle_nanos`（疑似滞留流）。
- 拒流计数：`sproxy_mux_streams_rejected_total`（进程级，含 acceptCh 满 / maxStreams /
  对端 reject），并拆分 `sproxy_mux_streams_rejected_accept_ch_total` /
  `sproxy_mux_streams_rejected_max_streams_total`；**xfer listener 的 mux 也计入**
  （不依赖 RouteTable）。
- xfer listener 的 mux 不在 RouteTable，**不参与 per-node 的 active/idle 聚合**
  （那组指标只覆盖 hub 节点 mux）。
- 背压（暂停 Accept）**不是错误**：客户端只是变慢；只有 `acceptCh` 满才出现
  `stream rejected`（或 relay 502）。不要把「并发高时变慢」误判为故障。
