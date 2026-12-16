---
name: sproxy-fresh-deploy-verification
description: >
  Use when 需要对 sproxy 执行「删除 19000 相关内容 / 全新部署或重部署」、从零凭据真机验收 Web UI
  首次使用引导（欢迎卡+向导弹层），或回归空配置自举/回环注册/Secret-mykeys/百度多缓存/多用户同名卷/
  引导完成假绿。覆盖可复现命令、硬规则与已知踩坑。
---

# sproxy 全新部署与首次引导验收

> 设计/实现背景：`docs/designs/2026-12-16-first-run-onboarding-webui.md`。
> 操作目标：删除旧 19000 环境后，从最新 `origin/master` 干净构建、零凭据启动、真浏览器走通首次引导并完成完整功能回归。

## 什么时候用

- 用户要求「删除 19000 相关内容，重新完整部署一轮测试效果」；
- 验收首次使用引导（欢迎卡、向导、准备存储、首文件上传完成）；
- 空配置/回环注册/首次管理员、缓存池 UI 自举、`mykeys/datakey`、百度多池、同 owner 隔离回归。

## 红线（违反即返工）

1. **不能只在 E2E testServer 上验收首次引导**：测试服务端未注册外部后端（`/api/backends` 常无 `secretdata` schema），必须在真实 19000 实例上验证创建 Secret、预设加密卷 `target` 自动补全 `default/<卷名>`、真实创建成功与首文件上传完成。
2. **不能把 `target=default/` 当最终目标提交**：后端语义只接受 `<卷名>` 或 `<卷名>/<子目录>`；`default/` 会 400 `底层卷 "default/" 不存在或无权访问`。预设前缀须随卷名自动补全为 `default/enc1`，用户手工改目标后不得覆盖。
3. **匿名 loopback 不能触发首次引导自动弹层/完成 toast**：E2E 的 `allow_insecure_loopback=true` 匿名会话没有真实凭据（`identityKey` 为空），若参与 `isFreshWorkspace` 自动弹或上传完成逻辑会遮挡既有用例并污染英文上传 toast。仅真实凭据会话参与。
4. **设置面板可见时不得自动弹向导**：会盖住设置里简单模式注册的**一次性 Secret**。关闭设置后可通过文件页「首次引导」/设置「打开首次使用引导」重开。
5. **一次性 Secret 展示不能被重渲染清空**：注册结果出现后，切语言、`v2:identity`、`v2:volumes`、`v2:files-loaded`、点击步骤条/打开重开都不得把 `#v2-onb-reg-result` 覆盖掉（验收时真实操作这些事件）。
6. **凭据绝不进仓库/日志/PR/终端回显**：`bduss`、管理员 SK、一次性 Secret、`datakey` 只在运行期使用；不要 `cat` 含密配置或直接打印 sclient 输出，用文件重定向 + 脱敏脚本。旧远程目录无用户确认不得删除。
7. **不得绕过门禁**：worktree 独立分支；本地 `make web-test`/`go test ./internal/archcheck/`/相关 `web/e2e`、`make lint-web-e2e` 全绿再 push；禁 `--no-verify`；CI 20/20 后 squash 合并（标题含 `(#PR)`）并删远端分支。
8. **新密钥不复用旧远端目录**：`datakey` 每次全新随机；旧百度目录存旧密钥密文，复用会出现 `secretdata: 卷非空但无任何容器目录 meta 可解密` 或读取失败。创建新目录（含 `/s` 子目录），旧目录保留不动。

| 借口 | 现实 |
|---|---|
| "旧百度目录 sp19000A/B 还能用，省得建" | 新 key 解不开旧密文；必须新目录 |
| "bduss 写进脚本/提交方便复现" | 凭据泄露红线；运行期从本机 18084 配置读取并脱敏 |
| "E2E 弹窗看到 secretdata 类型就够了" | 测试后端无 schema；真实目标/创建/上传必须 19000 真机验 |
| "target 保持 default/" | 必 400；用 `resolvePresetTarget` 自动补全 `default/<卷名>` |
| "匿名 loopback 弹一下/加个 toast 没事" | 现有 E2E 全走匿名；会遮页面/破坏 Upload toast i18n |
| "Settings 里注册完自动弹向导挺好" | 会隐藏一次性 Secret；必须抑制自动弹 |
| "CI rerun 就绿，本地不用跑" | 先本地门禁；CI 挂了定位根因，不能拿 rerun 当兜底 |

## 阶段 1：清理 + 干净构建

只删 19000 相关；**不要动 18084**。停进程必须带 `[s]` 防匹配自身；确认 WSL 环境（本机 19000 在默认 WSL distro / `UbuntuOld`）：

```bash
# 在 worktree 内，确保 origin/master 最新
git fetch origin master
git archive origin/master | wsl.exe -e bash -lc '
  pkill -f "^\./sproxy --config \./sproxy-19000" || true; sleep 1
  rm -rf /home/leonli/sproxy-19000 /home/leonli/sproxy-19000-src
  ls -d /home/leonli/sproxy-19000* 2>/dev/null || echo deleted
  mkdir -p ~/sproxy-19000-src && tar -xf - -C ~/sproxy-19000-src
  cd ~/sproxy-19000-src && export PATH=$PATH:/home/leonli/go/bin GOTOOLCHAIN=go1.27.1 && make build-ci
'
```

新 worktree 先 `make prepare`（生成 `build/dirty_info.txt`，否则 archcheck/go list 失败）。

## 阶段 2：最小空配置 + 零凭据启动

首次验收必须是 fresh workspace（无文件、无用户卷、无 secret、无缓存池、配置卷 ≤2、有 default）；logs 目录需先存在：

```yaml
storage_root: /home/leonli/sproxy-19000/storage
trusted_volume:
  direct_download: 500MB
logging:
  file: /home/leonli/sproxy-19000/logs/sproxy-19000.log
sync:
  max_concurrent: 3
volumes:
- name: default
  type: local
  extra: { root: /home/leonli/sproxy-19000/storage }
```

部署 `sproxy`/`sclient` 到 `/home/leonli/sproxy-19000/`，`start.sh`：`cd /home/leonli/sproxy-19000 && exec ./sproxy --config ./sproxy-19000.yaml --addr 0.0.0.0:19000 >> logs/run.log 2>&1`；启动 `setsid nohup ./start.sh`；验收 `healthz` → `OK`、`/version` → BuildAt、日志有「零凭据启动」。

## 阶段 3：首位管理员（仅本机回环）

- 从 Windows/远程浏览器访问 `/ui/v2/` 注册首个 admin 应返回 403；引导应渲染**回环帮助卡**（含 `127.0.0.1:19000` 与本机 `curl` 命令、复制按钮），不是裸错误。
- 在 WSL 本机注册并把凭据安全写到 `build/ui-probe/admin.json`（gitignored），**不要把 Secret 打印到输出**：

```bash
wsl.exe -e bash -lc '
  ~/sproxy-19000/sclient --config /tmp/sclient-19000-newbie.yaml \
    --server https://127.0.0.1:19000 --insecure --json trust register newbie >/tmp/reg.log 2>&1
  python3 - <<"PY"
import re,json,io
s=io.open("/tmp/sclient-19000-newbie.yaml",encoding="utf-8").read()
c=lambda p:(re.search(p,s,re.M) or [None,""])[1].strip()
cred={"ak":c(r"^\s+access_key:\s*(\S+)\s*$"),
      "sk":c(r"^\s+access_key_secret:\s*(\S+)\s*$"),
      "skey_id":c(r"^\s+access_key_id:\s*(\S+)\s*$"),"owner":"newbie"}
assert all([cred["ak"],cred["sk"],cred["skey_id"]])
io.open("/tmp/admin-newbie.json","w",encoding="utf-8").write(json.dumps(cred))
io.open("/home/leonli/sproxy-19000/admin.json","w",encoding="utf-8").write(json.dumps(cred))
PY
  base64 -w0 /tmp/admin-newbie.json'
# 输出的 base64 在本地解码到 build/ui-probe/admin.json（不要打印明文）
```

## 阶段 4：首次引导真机走查（真实浏览器 Playwright）

操作与必验点：

1. **零凭据首屏**：新 browser context（无 localStorage）打开 `/ui/v2/` → `#v2-onboarding-welcome` 可见、`#v2-files-card` 隐藏；v1 `/ui/` 显示回环指引。
2. **欢迎卡登录**：点击 `#v2-onboarding-welcome-login` → 填 `#v2-onb-login-ak/sk/id` → 登录成功进入准备存储（进度 `必做 2/3`）。
3. **可选 Secret**：`#v2-onb-create-secret` → `#v2-confirm-input` 名称 → 创建后 `#v2-confirm-copy` 可见；关闭后页面刷新计数。
4. **可选加密卷（核心回归）**：
   - `#v2-onb-create-volume` 打开复用建卷弹窗，`#v2-vc-type=secretdata`；
   - 目标初始 `default/`；填写 `#v2-vc-name=enc1` 后 `#v2-vc-f-target` 必须自动变为 **`default/enc1`**；
   - 填 `secret_url=secrets://default-secrets/<secret>` 提交，弹窗关闭、卷出现在列表，无 `底层卷 "default/" 不存在` 错误；真实后端必须建卷成功（不是仅断言弹窗）。
5. **首文件上传完成**：Step 3 选择卷 → `#v2-onb-go-upload` 关闭引导跳文件页、`#v2-onboarding-verify-hint` 可见 → 上传任意文件 → 行出现、提示条消失、`sproxy_v2_onboarding_v1:<ak>` 写入 `completedAt`、toast 一次；刷新后不自动弹。
6. **稍后再说/重开**：关闭写 `seen/dismissedAt`，刷新不自动弹；`#v2-onboarding-open` / 设置 `#v2-onboarding-reopen` 可重开。
7. **一次性结果保护**：简单注册后不要立刻点继续；切 EN、触发卷刷新/步骤点击，确认 `#v2-onb-reg-result` 的 Secret/Key ID 仍存在；结束前用 `#v2-onb-reg-continue`。TOTP 分支同样验证 Base32/二维码后 `下一步：动态码登录`。
8. **英文/可访问性**：EN 模式欢迎卡/弹层/toast/banner/hint 无中文；Esc 内层优先、不一次关两层；200% 缩放不横向溢出。
9. **E2E 限制**：`web/e2e` 的 testServer 常无 `secretdata` schema，仅锁弹窗类型/预设和流程边界；真实 target/建卷/上传由本步骤 19000 真机覆盖。

## 阶段 5：完整配置 + 多缓存 + 百度 + 用户隔离

- UI 创建的 secret 落 `<storage_root>/<owner>/meta/secrets/<name>`（`secrets://default-secrets/<name>`）；**配置卷 `mykeys` 的 `secrets://mykeys/datakey` 需手工落 `<mykeys root>/secrets/datakey`**（`openssl rand -hex 32`，0600）。不要把两者混用。
- 新 key 新远端目录：从 `~/sproxy-local/sproxy-18084.yaml` 运行期提取 `bduss`（脚本内替换为 `[REDACTED]` 输出），用临时 `HOME` 调 `BaiduPCS-Go login` + `mkdir /来自：本地电脑/<新根>` **以及 `<新根>/s`**；禁止在命令/日志打印 bduss。
- 完整配置：`default/mykeys` + `mydisk`(baidu_root 新根 A,`local_root` 新目录,`cache.pool=bd-cache`,`cipher_prefixes: [s]`) + `mydisk2`(新根 B, `bd-cache-2`) + `baidu`(`target: mydisk/s`,`secret_url: secrets://mykeys/datakey`) + `baidu2`(`mydisk2/s`) + `cache_pools: bd-cache/bd-cache-2`；重启保留用户卷与 UI overlay（`fresh-pool`）。
- 真机回归：
  - UI 建 `fresh-pool` → 新建含 `cache.pool=fresh-pool` 的 webdav 卷（**必须填 username/password**，webdav fail-closed）→ 缓存页立即显示「被 1 个卷使用」；
  - 不可达占位 webdav 卷会因显式卷 AD-4 唯一性探测阻塞所有显式上传（500 保存文件失败）→ 验完立即删除占位卷；
  - `baidu` 上传小文件（约 20s）、下载 SHA-256 一致；`bd-cache` entries/hits 增长；`fresh-pool`/用户卷/配置卷重启后恢复；
  - alice 本机注册后看不到 admin 的 `enc1`，可创建同名 `enc1`（不同物理 target）且互不可见；**重启后两卷各自仍可列出/下载（校验 owner 作用域声明隔离）**；
  - v1 登录/列表/回收站、`sclient list` 正常。

## 阶段 6：收尾

```bash
make web-test
go test ./internal/archcheck/ -count=1
make lint-web-e2e
cd web/e2e && go test -run 'TestV2Onboarding_|TestV2I18n_|TestV2Overlays_|TestV2Modal_|TestV2Confirm_|TestV2Inflight_' -count=1
```

- 发现缺陷：新 worktree + TDD（红灯测试先行），PR 全绿后 squash 合并并删远端分支；重新构建最新 master 部署 19000；最终 `/healthz`+`/version` 与 BuildAt 记录。
- 已知 flake：`TestV2_EmptyDirOffersActions`、Windows `TestBandwidthThrottlesDownload`、部分 sub-module 单测；失败先看日志根因，只有确认前次失败再 rerun；不要把真 bug 当 flake。
- 收尾清理：测试产生的占位卷（如 `cachetest`）删掉；probe 脚本/截图落在 `build/ui-probe/`（gitignored）；`git status` 干净，禁止把任何凭据/真实 URL/日文/中文真实文件名带入提交或 PR。
