# Copyright 2026 The Cocomhub Authors. All rights reserved.
# SPDX-License-Identifier: Apache-2.0
#
# shellcheck disable=SC1073,SC1064,SC1065,SC1072
#   本文件是 Makefile，不是 shell 脚本：`ifeq (...)` 等 make 语法让 shellcheck 无法解析
#   （实测 7 个解析类错误，全部落在 `ifeq ($(OS),Windows_NT)` 一行）。此处按文件豁免这几个
#   解析类码，不影响 scripts/*.sh 的检查。

PROJECT_NAME := sproxy

# ═══════════════════════════════════════════════════════════════════════════════
# STANDARD VARIABLES — 所有项目一致
# ═══════════════════════════════════════════════════════════════════════════════
BUILD_DIR       ?= build
BIN_DIR         ?= $(BUILD_DIR)/bin
RAW_GO          ?= go
DEADCODE_TOOL   ?= golang.org/x/tools/cmd/deadcode@v0.50.0
GOOS            ?= $(shell $(RAW_GO) env GOOS)
GOARCH          ?= $(shell $(RAW_GO) env GOARCH)
HOST_GOARCH     ?= $(shell $(RAW_GO) env GOHOSTARCH)
ifeq ($(OS),Windows_NT)
EXE := .exe
else
EXE :=
endif
GO                 := GOOS=$(GOOS) GOARCH=$(GOARCH) $(RAW_GO)
GORACE             := -race
# space 是一个空格（清单类变量 → 正则/列表转换用；注意行尾别带多余空白）。
empty :=
space := $(empty) $(empty)
# TEST_RACE 解析「本次是否带 -race」：TEST_GORACE 未定义（本地默认）= $(GORACE)；显式传入
# （`make test TEST_GORACE=` 关掉 / `TEST_GORACE=-race` 打开）= 按传入值。**不用 `?=`**——
# 一旦在文件里赋默认值，$(origin) 就变成 file，无法与「命令行显式传空」区分。
TEST_RACE = $(if $(filter undefined,$(origin TEST_GORACE)),$(GORACE),$(TEST_GORACE))
GOTEST_COUNT       ?= -count=1
GOTEST_TIMEOUT     ?= -timeout=5m
GOTEST_TIMEOUT_E2E ?= -timeout=30m
NOTEST_IGNORE      := .notestignore
SUB_MODULE_DIRS := $(shell find . -name 'go.mod' \
  -not -path './$(BUILD_DIR)/*' \
  -not -path './.claude/*' \
  -not -path './.worktrees/*' \
  -not -path './vendor/*' \
  -not -path './web/e2e/*' \
  -exec dirname {} \; | sort -u | grep -v '^\.$$')

# ═══════════════════════════════════════════════════════════════════════════════
# CUSTOM VARIABLES — 本项目按需配置
# ═══════════════════════════════════════════════════════════════════════════════
VERSION         ?= $(shell git describe --tags --always --dirty --match 'v[0-9]*' 2>/dev/null || echo dev)
BUILD_AT        ?= $(shell date +"%Y-%m-%dT%H:%M:%SZ")
COVER_THRESHOLD ?= 70
SONAR_PROJECT_KEY ?= cocomhub_sproxy
SKIP_VERSION    ?= false
VERSION_DIR     ?= internal/build
# buildmeta 包编译时 embed 其包内 build/dirty_info.txt，路径为
# internal/buildmeta/build/。prepare 在 $(VERSION_DIR) 生成后拷到 $(EMBED_BASE)/build/。
EMBED_BASE     ?= internal/buildmeta
GOTAGS          ?=
GOBUILD_EXTRA   ?= -v
# 构建信息 -X 注入。注意：VERSION/BUILD_AT 须在 GO_LDFLAGS 之前定义（:= 立即求值）。
# 符号路径使用相对导入路径（link 的 -X 接受 main.V / 包内局部导入别名）：
#   main.Version/main.BuildAt       → cmd/sproxy、cmd/sclient 的包级变量（version 子命令 + --version 共用）
#   github.com/cocomhub/buildinfo.* → buildinfo 包级变量（Branch/CommitID/ReleaseURL）
COMMIT_ID      ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BRANCH         ?= $(shell git rev-parse --abbrev-ref HEAD 2>/dev/null || echo unknown)
RELEASE_URL    ?= https://github.com/cocomhub/sproxy/releases
# 构建元信息注入（-X）的**单一事实源**：.goreleaser.yaml 的 builds[].ldflags 必须与本组
# 键值语义一致——发布产物与 `make build` 产物必须可对齐（同键集、同 v 前缀版本形式、
# 同 ReleaseURL、同 -trimpath）。注意 `-trimpath` 是 go build 开关（在 -ldflags 之外），
# 在 .goreleaser.yaml 里对应 `flags:` 而非 `ldflags:`。
# 门禁：internal/archcheck/build_flags_alignment_test.go。
GO_LD_FLAGS_X  := \
  -X main.Version=$(VERSION) \
  -X main.BuildAt=$(BUILD_AT) \
  -X github.com/cocomhub/buildinfo.CommitID=$(COMMIT_ID) \
  -X github.com/cocomhub/buildinfo.Branch=$(BRANCH) \
  -X github.com/cocomhub/buildinfo.ReleaseURL=$(RELEASE_URL)
GO_LDFLAGS     := -ldflags "$(GO_LD_FLAGS_X)" -trimpath
CONFIG_FILE     ?= $(BUILD_DIR)/config.yaml
STORAGE_ROOT    ?= ./storage
CMD_NAMES       := sproxy sclient sproxy-mcp
BIN_NAME        := $(BIN_DIR)/$(PROJECT_NAME)-$(GOOS)-$(GOARCH)$(EXE)

# ═══════════════════════════════════════════════════════════════════════════════
# OTHER VARIABLES — 原有变量，保留不动
# ═══════════════════════════════════════════════════════════════════════════════
# GOFMT 必须与 `go` **同一工具链**：PATH 里可能先命中旧版（WSL 实测 /usr/bin/gofmt 是 Go 1.22，
# 会把 Go 1.27 才支持的泛型方法判为 "method must have no type parameters" 并使 make build 失败；
# 而 `go` 因 go.mod 的 toolchain 声明自动切换到了 1.27，gofmt 不会自动切换）。
# 取 GOROOT（已按 GOTOOLCHAIN 解析）下的 gofmt；解析失败再回退 PATH。
GOFMT := $(shell go env GOROOT 2>/dev/null)/bin/gofmt
ifeq ($(wildcard $(GOFMT)),)
GOFMT := gofmt
endif
ALL_SRC := $(shell go list -f '{{range .GoFiles}}{{$$.Dir}}/{{.}} {{end}}' ./... 2>/dev/null)
BENCH_DATA_DIR := $(BUILD_DIR)/benchmark/data
BENCH_WEB_DIR := $(BUILD_DIR)/benchmark/web
# 基准基线目录：git 跟踪的权威基线（bench-gate 门禁对比用）。与 BENCH_DATA_DIR（build/，
# 本地历史记录）不同，本目录入库保证 CI 可拉取到稳定对比基准。
BENCH_BASELINE_DIR := benchmarks/baseline
# bench-gate 回归门禁阈值：退化超过该比例（默认 15%）即失败。本地临时放宽：
# `make bench-gate BENCH_GATE_THRESHOLD=0.3`（命令行变量覆盖）。
BENCH_GATE_THRESHOLD ?= 0.15
# BENCH_TIMEOUT 是**每个包** benchmark 二进制的总时长上限（`go test -timeout` 的语义是「每包」）。
#
# **重要更正（2026-09-16 实验）**：`-timeout` 对 **benchmark 不生效**——把 60s 睡眠放进 benchmark
# 并加 `-timeout 5s`，用例仍会 PASS；同一睡眠放进 Test 才会 `panic: test timed out`（A/B/C 实验
# 见 docs/archive/benchmark-ci-timeout-disk-io.md §3.2 的更正小节）。
# 因此它**不能**把「单个 op 卡死不再返回」变成带栈的 panic——那正是 CI 上只剩
# `Terminate orphan process`、没有栈的原因；真正的机制是**进程外看门狗** tools/benchwatch
# （见 BENCH_STALL_LIMIT / BENCH_STARTUP_GRACE）。
# 保留本 flag 的理由：对**非 benchmark** 的测试仍是有效兜底（`-run=^$` 下目前无测试，属预防性）。
# 取 240s：正常最慢包（pkg/server）约 90–100s，留 2x+ 余量；且 < 6m 预算 ⇒ 失败仍拿得到完整日志。
# 本地临时放宽：`make bench BENCH_TIMEOUT=600s`（命令行变量覆盖）。
BENCH_TIMEOUT := 240s

# BENCH_STALL_LIMIT / BENCH_STARTUP_GRACE 是**进程外**停滞看门狗（tools/benchwatch）的两个静默窗口：
#   - BENCH_STARTUP_GRACE：**首个字节之前**的静默上限。`go test ./...` 建包/冷缓存期间本来就无输出，
#     用短窗口会误杀健康运行 ⇒ 取 180s（< BENCH_TIMEOUT，仍能在 job 预算内失败）。
#   - BENCH_STALL_LIMIT：**已开始输出之后**的停滞窗口。benchmark 结果行每隔几秒就会刷出，
#     零增长 120s 只能是卡死（实测形态③是「静默 5 分钟」）⇒ 取 120s。
# 触发时 benchwatch 打印诊断（含日志尾部）并终止 go test **及其后代**，以退出码 66 结束 ⇒
# CI 在 2 分钟内**响亮失败**（而不是被 job 级 timeout-minutes 静默取消、丢掉全部证据）。
BENCH_STALL_LIMIT := 120s
BENCH_STARTUP_GRACE := 180s
COVER_DATA_DIR := $(BUILD_DIR)/coverage/data
COVER_WEB_DIR := $(BUILD_DIR)/coverage/web
TIMING_DATA_DIR := $(BUILD_DIR)/timing/data
TIMING_WEB_DIR := $(BUILD_DIR)/timing/web
REPORT_DIR := $(BUILD_DIR)/report
TOOLS := \
    github.com/google/addlicense \
    golang.org/x/perf/cmd/benchstat@latest

.DEFAULT_GOAL := help

# ═══════════════════════════════════════════════════════════════════════════════
# STANDARD TARGETS — 所有项目一致
# ═══════════════════════════════════════════════════════════════════════════════

.PHONY: prepare
prepare:
	@mkdir -p $(BUILD_DIR) $(BIN_DIR) $(VERSION_DIR) $(EMBED_BASE)/build
ifneq ($(SKIP_VERSION), true)
	@if ! git diff --quiet HEAD 2>/dev/null; then \
		git diff HEAD > $(VERSION_DIR)/dirty_info.txt 2>/dev/null; \
		echo "[prepare] dirty_info.txt updated ($(VERSION_DIR)/dirty_info.txt)"; \
	else \
		rm -f $(VERSION_DIR)/dirty_info.txt; \
	fi
endif
	@# embed 副本**无条件**生成（SKIP_VERSION=true 与非 make 编译路径的兜底）：无 diff 时置空
	@# 文件（等同 clean），保证 internal/buildmeta 始终可编译。该文件被 .gitignore 忽略，
	@# 故干净 checkout 下任何编译入口都必须先跑本目标（GoReleaser 走 .goreleaser.yaml 的
	@# before.hooks；门禁：internal/archcheck/makefile_bench_deps_test.go）。
	@cp -f $(VERSION_DIR)/dirty_info.txt $(EMBED_BASE)/build/dirty_info.txt 2>/dev/null || : > $(EMBED_BASE)/build/dirty_info.txt

.PHONY: build
build: fmt prepare
	@mkdir -p $(BIN_DIR)
	@$(foreach name,$(CMD_NAMES),echo "Building $(name)"; cd ./cmd/$(name) && GOWORK=off $(GO) build $(GOBUILD_EXTRA) $(GO_LDFLAGS) -o ../../$(BIN_DIR)/$(name)$(EXE) . && cd $(CURDIR);)

.PHONY: build-ci
build-ci: prepare
	@mkdir -p $(BIN_DIR)
	@$(foreach name,$(CMD_NAMES),echo "Building $(name)"; cd ./cmd/$(name) && GOWORK=off $(GO) build $(GOBUILD_EXTRA) $(GO_LDFLAGS) -o ../../$(BIN_DIR)/$(name)$(EXE) . && cd $(CURDIR);)

.PHONY: test
# NOTE：不加 -parallel 上限（与 test-cover 对齐）——CI runner 2 核下 -parallel 8 只多付
# 调度开销，且与 test-cover 的 -parallel 默认值不同会**破坏覆盖与测试的编译缓存复用**。
# TEST_COVER_PROFILE=<path>（CI 用）：把覆盖并入**这一遍**测试（-race 与 -cover 同进程），
# 免去第二遍全量；本地不设 ⇒ 行为不变（不带 -coverprofile）。
# TEST_GORACE=<flags>（CI 用）：替换默认的 `-race`（如 `TEST_GORACE=` = 关闭竞态检测）。
# 用于**竞态无关的排除包**（如 `pkg/volume/secretdata` 这类 -race 下纯耗时 +4× 的重包）：
# 竞态检出由另一个带 -race 的 job 保留，不劳全仓都付 race 编译/运行开销。本地不设 ⇒ 行为不变。
#
# CI 的**分包**（2026-12-01）：
#   - `TEST_INCLUDE=<空格分隔正则片段>` ⇒ 只跑匹配的包（片段拼在 `github.com/cocomhub/sproxy/`
#     之后，锚定行尾；子包用 `.*`，如 `pkg/server/.*`）；
#   - `TEST_EXCLUDE=<空格分隔正则片段>` ⇒ 从 ./... 剔除匹配的包（同上，锚定）。
#   两者互斥使用（都空 = 跑全量，本地默认）。实现上**不做** `./pkg/a/... ./pkg/b/...` 直接
#   传参（go test 的 `-coverprofile` 必须单包，通配会报错），而是先 `go list` 展开成扁平包列表
#   ⇒ 覆盖率仍可单文件产出（Sonar 聚合同一份）。
# TEST_GORACE=<flags>（CI 用）：替换默认的 `-race`（`TEST_GORACE=` = 关闭竞态检测）。
#   用于「无需竞态的排除包」：竞态检出由留 -race 的那个 job 承担，避免全仓都付 race 开销。
TEST_FILTER =
ifneq ($(strip $(TEST_INCLUDE)),)
TEST_FILTER = | grep -E '^github[.]com/cocomhub/sproxy/($(subst $(space),|,$(strip $(TEST_INCLUDE)))$$)'
endif
ifneq ($(strip $(TEST_EXCLUDE)),)
TEST_FILTER = | grep -vE '^github[.]com/cocomhub/sproxy/($(subst $(space),|,$(strip $(TEST_EXCLUDE)))$$)'
endif
test: prepare
	@g='$(TEST_RACE)'; \
	pkgs=$$($(RAW_GO) list ./... $(TEST_FILTER) | tr '\n' ' '); \
	echo "=== make test (gorace=$$g, pkgs=$$(echo $$pkgs | wc -w)) ==="; \
	$(GO) test $$g $(GOTEST_COUNT) $(GOTEST_TIMEOUT) $(if $(TEST_COVER_PROFILE),-coverprofile=$(TEST_COVER_PROFILE)) $(GOTAGS) $$pkgs

.PHONY: test-ci test-cover
test-ci test-cover: prepare
	$(GO) test $(GORACE) $(GOTEST_COUNT) $(GOTEST_TIMEOUT) $(GOTAGS) -coverprofile=$(BUILD_DIR)/cover.out ./...

# cover-test：落入与 test-cover 相同的覆盖文件（build/cover.out），但**可复用 make test
# 的 -count=1 编译/测试缓存**——CI 的 Test (ubuntu) job 用它在跑完 make test 后不再重跑
# 全量测试即得到覆盖率（旧流程 cover-check → test-cover 是第二遍全量 ≈ +7min/run）。
# 阈值校验仍由 cover-check 做（此处只产出覆盖文件）。
# 注：-parallel 与 make test 保持默认（不显式指定）⇒ 两者命令行一致，缓存可交叉复用。
.PHONY: cover-test
cover-test: prepare
	$(GO) test $(GORACE) $(GOTEST_COUNT) $(GOTEST_TIMEOUT) -coverprofile=$(BUILD_DIR)/cover.out ./...

.PHONY: notest
notest:
	@bash scripts/check-test-files.sh $$($(RAW_GO) list ./... | sed 's|^github.com/cocomhub/sproxy|.|')

# L2/L3 真实 Vault 集成测试：docker 可用时起 hashicorp/vault dev 容器自动跑；
# 无 docker 时测试自动 t.Skip（不失败）。
.PHONY: test-vault
test-vault:
	bash scripts/test-vault.sh

# 发布脚本门禁：scripts/tag-release.sh 的计划生成/跳过/同源规则（纯 bash 夹具测试）。
.PHONY: test-tag-release
test-tag-release:
	@bash scripts/tag-release_test.sh

# 备份/恢复脚本门禁：storage_root 多租户布局的打包/恢复/版本校验（纯 bash 夹具测试）。
.PHONY: test-backup-restore
test-backup-restore:
	@bash scripts/sproxy-backup_test.sh
	@bash scripts/sproxy-restore_test.sh

# 开发工具：对**运行中**实例做全能力面冒烟（e2echeck）/ 上传吞吐压测（uploadperf）。
# 与 `make test-e2e` 互补：后者自建进程与临时存储，这两个工具面向你手动起好的真实实例。
.PHONY: build-dev-tools
build-dev-tools: prepare
	@mkdir -p $(BUILD_DIR)/bin
	@$(GO) build -o $(BUILD_DIR)/bin/e2echeck ./tools/e2echeck
	@$(GO) build -o $(BUILD_DIR)/bin/uploadperf ./tools/uploadperf

# 变异验证（硬规则 5）：施加一处真实变异 ⇒ 断言测试变红 ⇒ 无论成败自动复原源文件。
# 用法：make mutcheck ARGS="-file <file> -old '<a>' -new '<b>' -pkg <pkg> -run <regex>"
.PHONY: mutcheck
mutcheck:
	@bash scripts/mutcheck.sh $(ARGS)

# 回归审计（硬规则 1.17）：收敛/改公共默认值后，扫描「被删除的导出符号与能力字段/档位」，
# 要求逐条给出行级判定（能力遗失 vs 测试重命名/薄封装/等价替换）。
# 用法：make regression-audit            # origin/master 最近 12 个提交
#       make regression-audit ARGS="--current"
.PHONY: regression-audit
regression-audit:
	@bash scripts/regression-audit.sh $(ARGS)

.PHONY: web-test
web-test:
	@node --check web/static/app.js
	@node --check web/static/upload.js
	@node --check web/static/cloudfilename.js
	@node --check web/static/sclient/crypto.js
	@node --check web/static/sclient/sha256.js
	@node --check web/static/sclient/sig.js
	@node --check web/static/sclient/config.js
	@node --check web/static/sclient/log.js
	@node --check web/static/sclient/transport.js
	@node --check web/static/sclient/util.js
	@node --check web/static/sclient/api/files.js
	@node --check web/static/sclient/api/cloud.js
	@node --check web/static/sclient/api/share.js
	@node --check web/static/sclient/api/config.js
	@node --check web/static/sclient/api/hub.js
	@node --check web/static/sclient/api/sync.js
	@node --check web/static/sclient/api/audit.js
	@node --check web/static/sclient/api/mesh.js
	@node --check web/static/sclient/api/index.js
	@node --check web/static/app-render.js
	@node --check web/static/events.js
	@node --check web/static/notify-format.js
	@node --check web/static/audit-export.js
	@node --check web/static/audit-rows-format.js
	@node --check web/static/image-preview.js
	@node --check web/static/video-player.js
	@node --check web/static/volume-ops.js
	@node --check web/static/credentials-format.js
	@node --check web/static/issues.js
	@node --check web/static/cloud-tasks.js
	@node --check web/static/console-nav.js
	@node --check web/static/v2/shell.js
	@node --check web/static/v2/shell.test.js
	@node --check web/static/v2/volume-settings.js
	@node --check web/static/v2/volume-drawer.js
	@node --check web/static/v2/volume-settings.test.js
	@node --check web/static/shared/format.js
	@node --check web/static/shared/format.test.js
	@node --check web/static/shared/creds.js
	@node --check web/static/shared/creds.test.js
	@node --check web/static/v2/auth.js
	@node --check web/static/v2/auth.test.js
	@node --check web/static/v2/files.js
	@node --check web/static/v2/files.test.js
	@node --check web/static/v2/files-view.js
	@node --check web/static/v2/files-ops.js
	@node --check web/static/v2/files-ops.test.js
	@node --check web/static/v2/focus-trap.js
	@node --check web/static/v2/focus-trap.test.js
	@node --check web/static/v2/confirm.js
	@node --check web/static/v2/upload-pool.js
	@node --check web/static/v2/upload-pool.test.js
	@node --check web/static/v2/files-actions.js
	@node --check web/static/v2/preview.js
	@node --check web/static/v2/transfer.js
	@node --check web/static/v2/cloud-table.js
	@node --check web/static/v2-entry-hint.js
	@node --check web/static/v2/confirm-async.test.js
	@node --check web/static/v2/empty-guard.test.js
	@node --check web/static/v2/dom.js
	@node --check web/static/v2/dom.test.js
	@node --check web/static/v2/util-layer.test.js
	@node --check web/static/v2/util.js
	@node --check web/static/v2/util.test.js
	@node --check web/static/v2/copy.js
	@node --check web/static/v2/copy.test.js
	@node --check web/static/v2/latest.js
	@node --check web/static/v2/latest.test.js
	@node --check web/static/v2/inflight.js
	@node --check web/static/v2/inflight.test.js
	@node --check web/static/v2/banner.js
	@node --check web/static/v2/banner.test.js
	@node --check web/static/v2/error-impl-single.test.js
	@node --check web/static/v2/error-scope.test.js
	@node --check web/static/v2/error-text.js
	@node --check web/static/v2/error-text.test.js
	@node --check web/static/v2/toast.js
	@node --check web/static/v2/toast.test.js
	@node --check web/static/v2/poll-gate.js
	@node --check web/static/v2/poll-gate.test.js
	@node --check web/static/v2/issue-actions.js
	@node --check web/static/v2/issue-actions.test.js
	@node --check web/static/v2/overview-next.js
	@node --check web/static/v2/overview-next.test.js
	@node --check web/static/v2/console.js
	@node --check web/static/v2/cloud-detail.test.js
	@node --check web/static/v2/audit-console.js
	@node --check web/static/v2/audit-console.test.js
	@node --check web/static/v2/config-console.js
	@node --check web/static/v2/config-console.test.js
	@node --check web/static/v2/notify-console.js
	@node --check web/static/v2/notify-console.test.js
	@node --check web/static/v2/verify-console.js
	@node --check web/static/v2/verify-console.test.js
	@node --check web/static/v2/access-console.js
	@node --check web/static/v2/access-console.test.js
	@node --check web/static/v2/keyboard.js
	@node --check web/static/v2/keyboard.test.js
	@node --check web/static/v2/trash.js
	@node --check web/static/v2/trash.test.js
	@node --check web/static/v2/volumes-console.js
	@node --check web/static/v2/volumes-console.test.js
	@node --check web/static/v2/cloud-ops.js
	@node --check web/static/v2/cloud-ops.test.js
	@node --check web/static/v2/settings.js
	@node --check web/static/v2/paging.js
	@node --check web/static/v2/paging.test.js
	@node --check web/static/v2/drop-upload.js
	@node --check web/static/v2/drop-upload.test.js
	@node --check web/static/v2/nav-badges.js
	@node --check web/static/v2/nav-badges.test.js
	@node --check web/static/v2/mesh-console.js
	@node --check web/static/v2/shares-console.js
	@node --check web/static/v2/shares-console.test.js
	@node --check web/static/v2/i18n.js
	@node --check web/static/v2/i18n.test.js
	@node --check web/static/v2/pending-upload.js
	@node --check web/static/v2/pending-upload.test.js
	@node --check web/static/v2/chain-download.js
	@node --check web/static/v2/chain-download.test.js
	@node --check web/static/v2/upload-chunked.js
	@node --check web/static/v2/upload-chunked.test.js
	@node --check web/static/v2/api.js
	@node --check web/static/v2/files-inspector.js
	@node --check web/static/overview-cards.js
	@node --check web/static/overview-cards.test.js
	@node --check web/static/console-nav.test.js
	@node --check web/static/cloud-tasks.test.js
	@node --check web/static/secrets-format.js
	@node --check web/static/vol-manage-format.js
	@node --check web/static/cache-pools.js
	@node --check web/static/cache-pools.test.js
	@node --check web/static/progress-grid.js
	@node --check web/static/progress-grid.test.js
	@node --check web/static/quota-format.js
	@node --check web/static/sync-conflicts-format.js
	@node --check web/static/mesh-status-format.js
	@node --check web/static/trash-format.js
	@node --check web/static/user-volumes.js
	@node --check web/static/volume-health.js
	@node --check web/static/transfer-store.js
	@node --check web/static/download.js
	@node --check web/static/i18n.js
	@node --check web/static/login.js
	@node --check web/static/qrcode.js
	@node --check web/static/download.test.js
	@node --check web/static/transfer-render.test.js
	@node --check web/static/sync.test.js
	node --test web/static/cloudfilename.test.js
	node --test web/static/transfer-store.test.js
	node --test web/static/transfer-render.test.js
	node --test web/static/sync.test.js
	node --test web/static/v2/confirm-async.test.js
	node --test web/static/v2/empty-guard.test.js
	node --test web/static/v2/dom.test.js
	node --test web/static/v2/cloud-detail.test.js
	node --test web/static/v2/util-layer.test.js
	node --test web/static/v2/util.test.js
	node --test web/static/v2/copy.test.js
	node --test web/static/v2/latest.test.js
	node --test web/static/v2/inflight.test.js
	node --test web/static/v2/banner.test.js
	node --test web/static/v2/error-impl-single.test.js
	node --test web/static/v2/error-scope.test.js
	node --test web/static/v2/error-text.test.js
	node --test web/static/v2/toast.test.js
	node --test web/static/v2/audit-console.test.js
	node --test web/static/v2/config-console.test.js
	node --test web/static/v2/notify-console.test.js
	node --test web/static/v2/verify-console.test.js
	node --test web/static/v2/access-console.test.js
	node --test web/static/v2/keyboard.test.js
	node --test web/static/v2/trash.test.js
	node --test web/static/v2/volumes-console.test.js
	node --test web/static/v2/volume-settings.test.js
	node --test web/static/v2/cloud-ops.test.js
	node --test web/static/v2/i18n.test.js
	node --test web/static/v2/pending-upload.test.js
	node --test web/static/v2/chain-download.test.js
	node --test web/static/v2/shares-console.test.js
	node --test web/static/v2/shell.test.js
	node --test web/static/v2/nav-badges.test.js
	node --test web/static/v2/drop-upload.test.js
	node --test web/static/v2/paging.test.js
	node --test web/static/shared/format.test.js
	node --test web/static/shared/creds.test.js
	node --test web/static/v2/auth.test.js
	node --test web/static/v2/files.test.js
	node --test web/static/v2/files-ops.test.js
	node --test web/static/v2/upload-chunked.test.js
	node --test web/static/v2/poll-gate.test.js
	node --test web/static/v2/issue-actions.test.js
	node --test web/static/v2/overview-next.test.js
	node --test web/static/v2/focus-trap.test.js
	node --test web/static/v2/upload-pool.test.js
	node --test web/static/app-render.test.js
	node --test web/static/events.test.js
	node --test web/static/notify-format.test.js
	node --test web/static/audit-export.test.js
	node --test web/static/quota-format.test.js
	node --test web/static/audit-rows-format.test.js
	node --test web/static/audit-filter.test.js
	node --check web/static/audit-filter.js
	node --test web/static/image-preview.test.js
	node --test web/static/app-preview-wiring.test.js
	node --test web/static/video-player.test.js
	node --test web/static/volume-ops.test.js
	node --test web/static/credentials-format.test.js
	node --test web/static/issues.test.js
	node --test web/static/cloud-tasks.test.js
	node --test web/static/console-nav.test.js
	node --test web/static/overview-cards.test.js
	node --test web/static/secrets-format.test.js
	node --test web/static/vol-manage-format.test.js
	node --test web/static/cache-pools.test.js
	node --test web/static/progress-grid.test.js
	node --test web/static/sync-conflicts-format.test.js
	node --test web/static/mesh-status-format.test.js
	node --test web/static/trash-format.test.js
	node --test web/static/user-volumes.test.js
	node --test web/static/volume-health.test.js
	node --test web/static/app-transfer-actions.test.js
	node --test web/static/upload.test.js
	node --test web/static/i18n.test.js
	node --test web/static/download.test.js
	node --test web/static/login.test.js
	node --test web/static/qrcode.test.js
	node --test web/static/sclient/sclient.test.js

.PHONY: cover-check
# COVER_REUSE=1 ⇒ 跳过 test-cover 提交步骤（不重跑测试），只对**已有**的 build/cover.out
# 做阀值校验。CI 的 Test (ubuntu) job 用 `make cover-test` 做唯一一次 -race 全覆盖测试
# （既出建/断言信号又出 build/cover.out），随后 `make cover-check COVER_REUSE=1` 只算阀值
# → 省掉旧流程的**第二遍全量测试**（每一遍 ≈ 7min）。本地 `make cover-check`（无变量）
# 行为不变（依赖 test-cover 先跑）。cover.out 缺失时 go tool cover 报错→ total 空 → 下方
# 空值守卫 fail-closed 退出 1（不会静默 PASS）。
cover-check: $(if $(filter 1,$(COVER_REUSE)),,test-cover)
	@total=$$(go tool cover -func=$(BUILD_DIR)/cover.out | tail -1 | awk '{print $$NF}' | sed 's/%//'); \
	if [ -z "$$total" ]; then \
		echo "FAIL: could not compute coverage"; \
		exit 1; \
	fi; \
	below=$$(awk -v t="$$total" -v th="$(COVER_THRESHOLD)" 'BEGIN { print (t+0 < th+0) ? 1 : 0 }'); \
	if [ "$$below" = "1" ]; then \
		echo "FAIL: coverage $$total% < threshold $(COVER_THRESHOLD)%"; \
		exit 1; \
	fi; \
	echo "PASS: coverage $$total% >= threshold $(COVER_THRESHOLD)%"

# deadcode-check：把「不可达符号」从信息输出（make deadcode）升级为**失败门禁**。
#
# 口径与范围（**实测确认，勿想当然**）：
#   * 只覆盖 `./cmd/sproxy ./cmd/sclient` 两个 main 的**可达图**——deadcode 要求 main 包作入口，
#     且只报该图内不可达的函数。实测：cmd 侧未使用的函数会被报出；改用 `./...` 会把库包导出面
#     当根，输出 2000+ 行噪声（无可用信号）；把库包单列作入口则直接 `deadcode: no main packages`。
#     故库包内部的死代码不靠本门禁，而由 R11 墓碑清单
#     （internal/archcheck/dead_symbols_test.go）按已确认案例守。
#   * 不带 `-test`：会把「仅被测试引用」的 helper 一并报出——这正是期望口径（生产不可达即
#     死代码）；确需保留的逐条登记在 .deadcodeignore（ERE；路径分隔符写 `[/\\]` 以兼容 Windows
#     反斜杠），使豁免可审计而非静默。
#   * 消息一律 **ASCII**：Windows 控制台（CP936）下中文会乱码成“鍙戠幇...”（既有 echo 全为
#     ASCII 即此因），故不做中文化；由 gate_wiring_test.go 断言不得出现非 ASCII。
#   * `go run` 的下载/编译日志走 stderr（**不捕获**），只把 stdout 的发现当判定。
.PHONY: deadcode-check
# 注意：.deadcodeignore 是 grep -f 的模式清单，不支持注释行（理由写在本注释）；
# clientfactory.Factory.New 是公开构造器（测试/外部嵌入用，产线走 NewWithContext），
# 行号用 [0-9]+ 通配，避免源码注释增减导致行号移位后门禁误红。
deadcode-check: prepare
	@out=$$(go run golang.org/x/tools/cmd/deadcode@v0.50.0 ./cmd/sproxy ./cmd/sclient); \
	if [ -n "$$out" ]; then out=$$(printf '%s\n' "$$out" | grep -v -E -f .deadcodeignore || true); fi; \
	if [ -n "$$out" ]; then \
		echo "FAIL: unreachable symbols found (register intentional ones in .deadcodeignore):"; \
		printf '%s\n' "$$out"; \
		exit 1; \
	fi; \
	echo "PASS: deadcode has no unregistered symbols"

.PHONY: vet
vet: prepare
	$(RAW_GO) vet ./...

.PHONY: lint
lint: prepare
	golangci-lint run

# 各 sub-module 都是**独立 module**，`golangci-lint run ./...`（make lint）不跨 module——
# 这些 module 的 lint 问题会静默游离在门禁之外（曾发生：cmd/sclient 的 2 处恒真守卫
# 带 3 条 staticcheck SA4023 issue，而根 `./...` 全绿）。此处逐个 module 各跑一次，
# 覆盖的模块共 10 个，清单见 SUB_MODULE_DIRS（与 test-all / build-all 同一份，不另立
# 清单），即 cmd/sproxy、cmd/sclient、pkg/tunnel/mesh、pkg/tunnel/hub/ext/kad、
# pkg/tunnel/xfer/ext/{grpc,quic,webrtc,ws}、pkg/certmgr/ext/dnspod、
# pkg/telemetry/ext/otel。
# web/e2e 已被 SUB_MODULE_DIRS 的 -not -path './web/e2e/*' 排除，其专属门禁为
# lint-web-e2e。CI 侧由 Lint job 的 golangci-lint-action（无条件 addPath 导出二进制）
# 之后追加 `make lint-all` 步骤执行，PR 必经。
.PHONY: lint-all
# Parallel (2026-12-01 round 2): every module is independent; cold-cache measurement was
# 46s serial -> 27s with 3-way parallelism. `--allow-parallel-runners` is REQUIRED:
# golangci-lint takes an exclusive lock by default and otherwise fails with
# `Error: parallel golangci-lint is running`. Concurrency defaults to 3 (~= runner cores)
# so the analysis/build caches do not thrash.
lint-all: prepare
	@printf '%s\n' $(SUB_MODULE_DIRS) | xargs -P"$${LINT_JOBS:-3}" -I{} sh -c '\
	  echo "=== Linting {} ==="; \
	  cd {} && golangci-lint run --allow-parallel-runners --timeout=5m ./... || exit 1'

# web/e2e 是嵌套 module（被 SUB_MODULE_DIRS 的 -not -path './web/e2e/*' 排除），
# 根 `golangci-lint run ./...` 扫不到它——CI 的 ui-e2e job 单独 lint 该 module，
# 本地用本 target 对齐同一门禁（GOWORK=off 避免 go.work 全 module 加载）。
.PHONY: lint-web-e2e
lint-web-e2e: prepare
	cd web/e2e && GOWORK=off golangci-lint run -c ../../.golangci.yml ./...

# e2e 测试文件（test/、test/e2e/ 下带 //go:build e2e 的套件）的 lint：
# 裸 `golangci-lint run`（make lint）在默认 build tags 下**不扫**这些文件，
# 故单列本 target 对齐同一门禁，避免 e2e 代码游离在 lint 之外。
.PHONY: lint-e2e
lint-e2e: prepare
	golangci-lint run --build-tags=e2e ./test/...

# 子 module 的 e2e-tagged 测试文件编译门禁（CI 的 e2e lint/test 只覆盖 ./test/...，
# 子 module 里带 //go:build e2e 的文件在默认 build tags 下既不编译也不 lint——外部依赖/
# 接口变更后可能静默腐化）。当前唯一此类文件：pkg/volume/ext/baidupcs 的真实网盘对比 e2e。
.PHONY: vet-e2e-submodules
vet-e2e-submodules: prepare
	cd pkg/volume/ext/baidupcs && GOWORK=off $(GO) vet -tags=e2e ./...

.PHONY: bench
bench: prepare
	@mkdir -p $(BUILD_DIR)/bench
	@# 退出码传播：POSIX sh 里管道的 `$?` 取自最后一个命令（tee）⇒ 失败会被吞成绿（2026-09-15 实证：
	@# pkg/server 的 `FAIL … exit status 1` 就发生在**成功**的 run 里）。因此把 go test 的退出码写进文件、
	@# 读完再 exit——纯 POSIX（dash 没有 pipefail），无需改 SHELL。
	@# 「边写日志边转发」现在由 tools/benchwatch 承担，它同时是**进程外**停滞看门狗（形态③：
	@# 单个 op 卡死不再返回）：零输出超过 -startup/-limit 即打印诊断（含日志尾部）、终止 go test
	@# **及其后代**、退出码 66 ⇒ CI 快速响亮失败并保留证据，而不是被 job 级取消静默掐断。
	@# 注：`-timeout $(BENCH_TIMEOUT)` 对 benchmark 不生效（见变量定义处更正），保留作预防性兜底。
	@# 先构建看门狗再运行（不用 `$(GO) run`：go run 会把子进程的非零退出码吞成 1，
	@# 丢失 66 这个「停滞」信号）。
	@$(GO) build -o $(BUILD_DIR)/bench/benchwatch ./tools/benchwatch
	@{ $(BUILD_DIR)/bench/benchwatch -startup $(BENCH_STARTUP_GRACE) -limit $(BENCH_STALL_LIMIT) -log $(BUILD_DIR)/bench/output.txt -- \
	     $(GO) test -bench=. -benchmem -count=5 -run=^$$ -timeout $(BENCH_TIMEOUT) ./... ; echo $$? > $(BUILD_DIR)/bench/.go_test_rc; } ; \
	  rc=$$(cat $(BUILD_DIR)/bench/.go_test_rc); rm -f $(BUILD_DIR)/bench/.go_test_rc; exit $$rc

# 本地基准测试（保留 metadata 头，供 benchstat 本地对比用）
.PHONY: bench-local
bench-local: prepare
	@mkdir -p $(BENCH_DATA_DIR)
	@echo "=== Running benchmarks ==="
	@outfile="$(BENCH_DATA_DIR)/$(shell git rev-parse --abbrev-ref HEAD)-$(shell git rev-parse --short HEAD)-$(shell date +%Y%m%dT%H%M%S).txt"; \
	  echo "Benchmark results will be saved to: $$outfile"; \
	  echo "branch: $(shell git rev-parse --abbrev-ref HEAD)" > "$$outfile"; \
	  echo "commit: $(shell git rev-parse --short HEAD)" >> "$$outfile"; \
	  echo "date: $(shell date -u +%Y%m%dT%H%M%SZ)" >> "$$outfile"; \
	  echo "" >> "$$outfile"; \
	  rc=0; \
	  $(GO) test -bench=. -benchmem -count=3 -benchtime=500ms -run=^$$ -timeout $(BENCH_TIMEOUT) ./internal/... ./pkg/... ./cmd/sproxy/... > "$$outfile.tmp" 2>&1 || rc=$$?; \
	  cat "$$outfile.tmp" >> "$$outfile"; \
	  cat "$$outfile.tmp"; \
	  rm -f "$$outfile.tmp"; \
	  echo ""; \
	  echo "=== 清理旧记录（保留最近 10 条）==="; \
	  cd $(BENCH_DATA_DIR) && ls -t *.txt 2>/dev/null | tail -n +11 | xargs -r rm -f; \
	  echo "Done. Records in $(BENCH_DATA_DIR): $$(ls $(BENCH_DATA_DIR)/*.txt 2>/dev/null | wc -l)"; \
	  exit $$rc

# 基准基线生成：跑一次完整基准并落盘到 git 跟踪的 $(BENCH_BASELINE_DIR)。
# 与 bench-local（build/ 历史记录）的区别：本目标产出的是**回归门禁对比基准**，
# 入库（提交）后 CI / 本地 bench-gate 都以此为准。文件按 $(GOOS) 命名，避免跨平台
# 数值不可比（benchmark 数值依赖 CPU/OS，跨机对比无意义）。
# 注意：基准数值随 runner/CPU 波动，基线仅当**代表性环境**变化（如 CI 升级 runner）
# 时才需要重新生成；普通代码变更不应顺手更新基线（否则门禁失去意义）。
.PHONY: bench-baseline
bench-baseline: prepare
	@mkdir -p $(BENCH_BASELINE_DIR)
	@out="$(BENCH_BASELINE_DIR)/$(shell $(RAW_GO) env GOOS).txt"; \
	  echo "Generating benchmark baseline -> $$out"; \
	  $(GO) test -bench=. -benchmem -count=5 -run=^$$ -timeout $(BENCH_TIMEOUT) ./internal/... ./pkg/... ./cmd/sproxy/... > "$$out.tmp" 2>&1; rc=$$?; \
	  cat "$$out.tmp" > "$$out"; rm -f "$$out.tmp"; \
	  if [ $$rc -ne 0 ]; then echo "benchmark run failed (rc=$$rc), baseline not updated"; exit $$rc; fi; \
	  echo "Baseline updated: $$out ($$(grep -c '^Benchmark' "$$out") benchmarks)"

# 基准回归门禁：跑基准并与基线对比，退化超过阈值即失败（exit 1）。
# CI Benchmark job 在跑完基准后调用本目标；本地也可用（先 bench-baseline 生成基线）。
# 注意：本目标读的当前基准文件是 build/bench/output.txt（与 make bench 的产物一致）。
.PHONY: bench-gate
bench-gate: prepare
	@mkdir -p $(BUILD_DIR)/bench
	@$(GO) build -o $(BUILD_DIR)/bench/benchgate ./tools/benchgate
	@if [ ! -f "$(BENCH_BASELINE_DIR)/$(shell $(RAW_GO) env GOOS).txt" ]; then \
	  echo "missing baseline $(BENCH_BASELINE_DIR)/$(shell $(RAW_GO) env GOOS).txt - run 'make bench-baseline' first"; exit 1; \
	fi
	@$(BUILD_DIR)/bench/benchgate -threshold $(BENCH_GATE_THRESHOLD) \
	  "$(BENCH_BASELINE_DIR)/$(shell $(RAW_GO) env GOOS).txt" "$(BUILD_DIR)/bench/output.txt"

.PHONY: check-loopback
check-loopback:
	@echo "=== Checking for unsafe listen addresses ==="; \
	issues=0; \
	# Check non-test source files for 0.0.0.0 (excluding pkg/server/config.go which has intentional defaults); \
	# 注释行（`:行号: //`）一律跳过：注释绑不了端口，命中它们纯属误报（例：pkg/tunnel/mesh/mdns.go 的说明文字）； \
	if grep -rnE '\b0\.0\.0\.0\b' --include='*.go' . \
		| grep -vE ':[0-9]+:[[:space:]]*//' \
		| grep -v 'pkg/server/downloader/ssrf.go' \
		| grep -v '_test.go' \
		| grep -v 'vendor/' \
		| grep -v 'testdata/' \
		| grep -v 'fixtures/' \
		| grep -v '\.pb\.go' \
		| grep -v 'docs/' \
		| grep -v '\.claude/' \
		| grep -v 'pkg/server/config.go' \
		| grep '.' > /dev/null 2>&1; then \
		echo "FAIL: found potential unsafe listen addresses (0.0.0.0) in source:"; \
		grep -rnE '\b0\.0\.0\.0\b' --include='*.go' . \
			| grep -vE ':[0-9]+:[[:space:]]*//' \
			| grep -v '_test.go' \
			| grep -v 'vendor/' \
			| grep -v 'testdata/' \
			| grep -v 'fixtures/' \
			| grep -v '\.pb\.go' \
			| grep -v 'docs/' \
			| grep -v '\.claude/' \
			| grep -v 'pkg/server/config.go'; \
		issues=$$((issues + 1)); \
	fi; \
	# Check test files for unsafe listen addresses; \
	if grep -rn --include='*_test.go' 'Listen.*0\.0\.0\.0\|\.Addr\s*=\s*"localhost' . 2>/dev/null \
		| grep -v './.claude/' \
		| grep '.' > /dev/null 2>&1; then \
		echo "FAIL: test files contain unsafe listen addresses:"; \
		grep -rn --include='*_test.go' 'Listen.*0\.0\.0\.0\|\.Addr\s*=\s*"localhost' . 2>/dev/null \
			| grep -v './.claude/' \
			| grep -v 'xfer/grpc'; \
		issues=$$((issues + 1)); \
	fi; \
	if [ "$$issues" -gt 0 ]; then exit 1; fi; \
	echo "OK: all loopback checks passed"

.PHONY: gofix
gofix:
	$(RAW_GO) fix ./...

# go fix + gofmt + addlicense 遍历所有子 module（SUB_MODULE_DIRS 同 lint-all/test-all，web/e2e 除外）
# 并行化（2026-10-27）：各 module 的 go fix 互相独立，串行在 CI 冷缓存下 ≈120s（Lint job 的
# check-format 大头）；xargs -P2 并行实测 -25%。保留**全量**语义（CI 兜底未登记新文件），仅执行并行。
.PHONY: gofix-all
gofix-all: prepare
	@$(MAKE) gofix
	@echo $(SUB_MODULE_DIRS) | tr ' ' '\n' | xargs -P2 -I{} sh -c 'cd {} && GOWORK=off $(RAW_GO) fix ./... || exit 1'

.PHONY: addlicense
# 默认（无参数）：全量扫描（CI make check-format / fmt-all 用）。
addlicense:
	addlicense -c "The Cocomhub Authors. All rights reserved." -s=only -ignore ".claude/**" -ignore ".trae/**" -ignore ".cursor/**" -ignore "web/static/vendor/**" .

# addlicense FILES=<file...>（空格分隔）：**只对指定文件**做 SPDX 头注入（本地增量用）。
# 本地 pre-commit 只检查本次 commit 涉及文件，因此无需全量扫描仓库（Windows 上全量
# addlicense 约 4-8s、make check-format 约 1min，多 agent worktree 并行时每次全量纯属浪费）；
# CI 的 check-format / fmt-all 保留全量以兜底未登记的新文件。
.PHONY: addlicense-files
addlicense-files:
	addlicense -c "The Cocomhub Authors. All rights reserved." -s=only $(FILES)

.PHONY: fmt
fmt: gofix addlicense
	@echo "Running gofmt on ALL_SRC ..."
	@go list -f '{{range .GoFiles}}{{$$.Dir}}/{{.}}{{println}}{{end}}' ./... | tr '\\' '/' | xargs -r -n 100 $(GOFMT) -e -s -l -w

# 全部子 module 的 go fix + addlicense + gofmt（web/e2e 由 CI 的 web-test 管）
# 分块 + 正斜杠：Windows CreateProcess 32K 命令行上限 + MSYS xargs 会吞反斜杠，
# 深路径 worktree 下单条 gofmt 全量路径必挂（2026-09-28 基础设施修复）。
.PHONY: fmt-all
fmt-all: gofix-all addlicense
	@echo "Running gofmt on ALL_SRC (root)..."
	@go list -f '{{range .GoFiles}}{{$$.Dir}}/{{.}}{{println}}{{end}}' ./... | tr '\\' '/' | xargs -r -n 100 $(GOFMT) -e -s -l -w
	@for dir in $(SUB_MODULE_DIRS); do \
		echo "=== gofmt $$dir =="; \
		cd $$dir && $(GOFMT) -e -s -l -w . && cd $(CURDIR); \
	done

# 硬门禁：go fix / addlicense / gofmt 后工作区不得有未提交改动（dirty → 失败）
# 用 `git diff --exit-code` + 未跟踪文件（ls-files --others）双重检查，覆盖新文件被 go fix 改动的场景
.PHONY: check-format
check-format: prepare
	@echo "=== check-format: go fix + addlicense + gofmt 后工作区必须干净 ==="
	@$(MAKE) fmt-all
	@dirty=$$(git diff --exit-code --name-only 2>/dev/null | head -50); \
	if [ -n "$$dirty" ]; then \
		echo "✗ go fix/addlicense/gofmt 后有未提交改动:"; echo "$$dirty"; exit 1; \
	fi; \
	others=$$(git ls-files --others --exclude-standard 2>/dev/null | head -50); \
	if [ -n "$$others" ]; then \
		echo "✗ go fix/addlicense/gofmt 后产生未跟踪文件:"; echo "$$others"; exit 1; \
	fi; \
	echo "OK: 格式检查通过（gofix/gofmt/addlicense 均无残留）"

.PHONY: clean
clean:
	rm -rf $(BUILD_DIR) $(VERSION_DIR)
	rm -f cover*.out coverage.tmp *.cover coverage.out

.PHONY: test-all
test-all: prepare
	@for dir in $(SUB_MODULE_DIRS); do \
		echo "=== Testing $$dir ==="; \
		cd $$dir && GOWORK=off $(RAW_GO) test $(GORACE) $(GOTEST_COUNT) $(GOTEST_TIMEOUT) ./... || exit 1; \
		cd $(CURDIR); \
	done

# 全量覆盖率收集：根 module + 全部子 module 各自产出独立 cover.out，供 Sonar 聚合读取。
# - 从子 module 目录内执行（GOWORK=off 下 `./...` 只认当前 module；coverprofile 写绝对路径
#   → 覆盖记录为完整 import path `github.com/cocomhub/sproxy/<module>/...`，与根覆盖同构，
#   Sonar 剥离模块前缀后匹配 `sonar.sources=.` 的仓库根相对路径）。
# - 文件名 slug：`./pkg/tunnel/mesh` → `pkg_tunnel_mesh.out`。
# - SKIP_ROOT_COVER=true 跳过根（CI 的 test job 以 vault service 版产出 root.out，避免重复）。
COVER_OUT_DIR ?= $(BUILD_DIR)/coverage
SKIP_ROOT_COVER ?= false

.PHONY: test-cover-all
test-cover-all: prepare
	@mkdir -p $(COVER_OUT_DIR)
ifeq ($(SKIP_ROOT_COVER),true)
	@echo "=== SKIP_ROOT_COVER=true: skip root cover (test job produces root.out) ==="
else
	$(GO) test $(GORACE) $(GOTEST_COUNT) $(GOTEST_TIMEOUT) -coverprofile=$(COVER_OUT_DIR)/root.out ./...
endif
	@# Parallel (2026-12-01 round 2): each sub-module runs with GOWORK=off and writes its own
	@# coverprofile, so there is no shared state (serial loop used to cost 262s = the whole
	@# Test Sub-Modules wall time). Default concurrency 3 ~= runner cores; higher only
	@# contends for CPU/IO. Each xargs subshell cds itself, the parent shell is untouched.
	@printf '%s\n' $(SUB_MODULE_DIRS) | xargs -P"$${SUBMODULE_JOBS:-3}" -I{} sh -c '\
	  name=$$(echo "{}" | sed "s|^\./||; s|/|_|g"); \
	  echo "=== cover {} -> $(COVER_OUT_DIR)/$$name.out ==="; \
	  cd {} && GOWORK=off $(RAW_GO) test $(GORACE) $(GOTEST_COUNT) $(GOTEST_TIMEOUT) \
	    -coverprofile="$(CURDIR)/$(COVER_OUT_DIR)/$$name.out" ./...'

# 真二进制端到端测试：构建 sproxy/sclient 真实二进制 + 子进程启动，覆盖文件面/隧道/
# mesh/relay/quota/CLI 命令族等完整链路。默认 make test 不含（build-tag e2e 门控），
# CI e2e job 调用。递归 ./test/...，含 test/e2e/ 子包（CLI 真服务二进制 e2e；
# 该子包的孤儿用例已修复并纳入门禁）。
.PHONY: test-e2e
test-e2e: prepare
	$(GO) test $(GORACE) $(GOTEST_COUNT) $(GOTEST_TIMEOUT_E2E) -tags=e2e ./test/...

# 混沌测试（roadmap 11.10-⑧）：独立 target 不并入 make test（时长可控）。
test-chaos: prepare
	$(GO) test $(GORACE) $(GOTEST_COUNT) $(GOTEST_TIMEOUT_E2E) -tags=e2e -run 'TestChaos_' ./test/chaos/...

.PHONY: build-all
build-all: prepare
	@for dir in $(SUB_MODULE_DIRS); do \
		echo "=== Building $$dir ==="; \
		cd $$dir && $(RAW_GO) build ./... || exit 1; \
		cd $(CURDIR); \
	done

# 分层与包可见性门禁：断言 L(n) 不导入 L(>n)、子包只被父域/装配层导入、
# 新增（Managed）包的 pkg/ 依赖必须登记。登记表在 internal/archcheck/layers.go。
# 新增包若未登记层级，此目标即红。
.PHONY: archcheck
archcheck: prepare
	$(RAW_GO) test -count=1 ./internal/archcheck/

# 死代码检测（信息性，DEADCODE_TOOL 版本固定以保证可复现）：
# 不带 -test 会把「仅被测试引用」的 helper（NewMock/DiscardLogger/SetHostOnly/…）
# 一并报为不可达 ⇒ 输出永不为空，**不能**做失败条件。真正的防复活门禁是
# internal/archcheck 的墓碑用例（R11，TestNoResurrectedDeadSymbols）。
# 用 `go run pkg@version` 而非 `go get -tool`：避免为开发工具连带升级生产依赖。
.PHONY: deadcode
deadcode: prepare ## 列出从 main 不可达的函数（信息性输出，不作为失败条件）
	@echo "==> deadcode (cmd/sproxy cmd/sclient)"
	$(RAW_GO) run $(DEADCODE_TOOL) ./cmd/sproxy ./cmd/sclient

.PHONY: check-ci
# 注意：此处用 deadcode-check（失败门禁，带 .deadcodeignore 豁免）而非信息性 deadcode——
# 两者行为不同（2026-10-02 核查：此前用 deadcode 导致本地/ pre-push 的 check-ci 对死代码
# 静默放行，CI Lint job 的 deadcode-check 才能拦；保持一致见 .golangci.yml / ci.yml）。
check-ci: vet lint lint-all lint-web-e2e lint-e2e vet-e2e-submodules check-loopback notest archcheck deadcode-check build-ci test-cover cover-check test-all build-all

.PHONY: sonar-analyze
sonar-analyze:
	@if [ ! -f sonar-project.properties ]; then \
		echo "missing sonar-project.properties"; exit 1; \
	fi
	sonar-scanner

.PHONY: sonar-remediate
sonar-remediate:
	@if [ ! -f sonar-project.properties ]; then \
		echo "missing sonar-project.properties"; exit 1; \
	fi
	sonar-scanner -Dsonar.remediation.projectKey=$(SONAR_PROJECT_KEY)

.PHONY: help
help:
	@echo "Usage: make <target>"
	@echo ""
	@echo "Standard targets:"
	@echo "  build           Build all command binaries (depends on fmt)"
	@echo "  build-ci        Build without fmt, for CI"
	@echo "  test            Run tests (no coverage)"
	@echo "  test-ci         Run tests with coverage (alias: test-cover)"
	@echo "  test-cover      Run tests with coverage"
	@echo "  cover-check     Check coverage meets threshold"
	@echo "  web-test        Run Web UI JS unit tests (node --test)"
	@echo "  test-tag-release Run scripts/tag-release.sh fixture tests"
	@echo "  test-backup-restore Run backup/restore scripts fixture tests"
	@echo "  build-dev-tools Build dev tools (e2echeck/uploadperf) into build/bin"
	@echo "  mutcheck        Verify a mutation is caught by tests (ARGS=-file/-old/-new/-pkg/-run)"
	@echo "  regression-audit Scan deleted exports/capability fields after a convergence PR"
	@echo "  backup           Backup storage_root to build/backups/"
	@echo "  restore          Restore storage_root from BACKUP=<tar.gz>"
	@echo "  notest          Verify all packages have test files"
	@echo "  vet             Run go vet"
	@echo "  lint            Run golangci-lint"
	@echo "  lint-all        Run golangci-lint for every sub-module (cmd + ext + hub + mesh)"
	@echo "  lint-e2e        Run golangci-lint for e2e-tagged test suites"
	@echo "  vet-e2e-submodules  Compile-check sub-module e2e-tagged tests (go vet -tags=e2e)"
	@echo "  lint-web-e2e    Run golangci-lint for the nested web/e2e module"
	@echo "  bench-local     Run benchmarks with metadata (local use)"
	@echo "  bench           Run benchmarks (CI, output to build/bench/output.txt)"
	@echo "  bench-baseline  Generate benchmark regression baseline (benchmarks/baseline/<GOOS>.txt)"
	@echo "  bench-gate      Compare current benchmark vs baseline, fail if regressed > BENCH_GATE_THRESHOLD"
	@echo "  check-loopback  Check for unsafe listen addresses"
	@echo "  gofix           Run go fix"
	@echo "  addlicense      Add license headers"
	@echo "  fmt             Format code (gofix + addlicense + gofmt)"
	@echo "  clean           Clean build artifacts"
	@echo "  test-all        Test all sub-modules"
	@echo "  test-cover-all  Test all sub-modules with coverage (build/coverage/*.out)"
	@echo "  test-e2e        Run real-binary e2e tests (build-tag e2e)"
	@echo "  build-all       Build all sub-modules"
	@echo "  check-ci        Full CI pipeline"
	@echo "  sonar-analyze    Run SonarQube Cloud analysis"
	@echo "  sonar-remediate  Run SonarQube Cloud remediation"
	@echo ""
	@echo "Custom targets:"
	@echo "  build-<name>    Build a specific command (e.g., build-sproxy, build-sclient)"
	@echo "  test-packages   Run tests grouped by package (with vet + check-loopback)"
	@echo "  cover-html      Generate coverage HTML report"
	@echo "  cover-trend     Coverage trend visualization"
	@echo "  bench-compare   Compare two benchmark runs"
	@echo "  bench-web       Benchmark web report"
	@echo "  timing-trend    Timing trend visualization"
	@echo "  report          Generate unified report"
	@echo "  run             Build and run sproxy"
	@echo "  show-version    Show sproxy version"
	@echo "  tools           Install build tools"
	@echo "  githooks        Install git hooks"

# ═══════════════════════════════════════════════════════════════════════════════
# CUSTOM TARGETS — 本项目特有
# ═══════════════════════════════════════════════════════════════════════════════

# 构建单个命令
.PHONY: build-%
build-%: fmt prepare
	@mkdir -p $(BIN_DIR)
	@echo "Building $*"
	@$(GO) build $(GOBUILD_EXTRA) $(GO_LDFLAGS) -o $(BIN_DIR)/$*$(EXE) ./cmd/$*

# 分组运行测试（简化调试时定位失败的包）
.PHONY: test-packages
test-packages: prepare vet check-loopback
	@echo "=== cmd/sproxy/... ===" && $(GO) test -race -count=1 -timeout=60s ./cmd/sproxy/... 2>&1
	@echo "=== cmd/sclient/... ===" && $(GO) test -race -count=1 -timeout=60s ./cmd/sclient/... 2>&1
	@echo "=== internal/... ===" && $(GO) test -race -count=1 -timeout=60s ./internal/... 2>&1
	@echo "=== pkg/tunnel/... ===" && $(GO) test -race -count=1 -timeout=60s ./pkg/tunnel/... 2>&1
	@echo "=== pkg/client/... ===" && $(GO) test -race -count=1 -timeout=60s ./pkg/client/... 2>&1
	@echo "=== pkg/server/... ===" && $(GO) test -race -count=1 -timeout=60s ./pkg/server/... 2>&1
	@echo "=== test/... (e2e tag) ===" && $(GO) test -race -count=1 -timeout=30m -tags=e2e ./test/... 2>&1

# 覆盖率 HTML 报告
.PHONY: cover-html
cover-html: test-cover
	@go tool cover -html=$(BUILD_DIR)/cover.out -o $(BUILD_DIR)/cover.html
	@echo "Coverage report: file://$(abspath $(BUILD_DIR)/cover.html)"

# 覆盖率趋势
.PHONY: cover-trend
cover-trend:
	@mkdir -p $(COVER_WEB_DIR)
	@go run tools/gencoverview/main.go -data=$(COVER_DATA_DIR) -out=$(COVER_WEB_DIR)
	@echo "Coverage trend: file://$(abspath $(COVER_WEB_DIR)/index.html)"

# 基准比较
.PHONY: bench-compare
bench-compare:
	@files=$$(ls -t $(BENCH_DATA_DIR)/*.txt 2>/dev/null | head -2); \
	  count=$$(echo "$$files" | wc -l); \
	  if [ "$$count" -lt 2 ]; then \
	    echo "需要至少 2 条 benchmark 记录才能比较"; exit 1; \
	  fi; \
	  echo "=== 比较最近两次 benchmark 结果 ==="; \
	  echo "新: $$(echo "$$files" | head -1)"; \
	  echo "旧: $$(echo "$$files" | tail -1)"; \
	  echo ""; \
	  benchstat "$$(echo "$$files" | tail -1)" "$$(echo "$$files" | head -1)"

# 基准 web 报告
.PHONY: bench-web
bench-web:
	@mkdir -p $(BENCH_WEB_DIR)
	@go run tools/genbenchview/main.go -data=$(BENCH_DATA_DIR) -out=$(BENCH_WEB_DIR)
	@echo "Benchmark web report: file://$(abspath $(BENCH_WEB_DIR)/index.html)"

# 测试耗时趋势
.PHONY: timing-trend
timing-trend:
	@mkdir -p $(TIMING_WEB_DIR)
	@go run tools/gentimingview/main.go -data=$(TIMING_DATA_DIR) -out=$(TIMING_WEB_DIR)
	@echo "Timing trend: file://$(abspath $(TIMING_WEB_DIR)/index.html)"

# 统一报告
.PHONY: report
report: cover-html cover-trend bench bench-web timing-trend
	@mkdir -p $(REPORT_DIR)
	@go run tools/genreport/main.go -out=$(REPORT_DIR)
	@echo "=== 报告生成完成 ==="
	@echo "Dashboard: file://$(abspath $(REPORT_DIR)/index.html)"
	@echo "Benchmark: file://$(abspath $(BENCH_WEB_DIR)/index.html)"
	@echo "Coverage:  file://$(abspath $(COVER_WEB_DIR)/index.html)"
	@echo "Timing:    file://$(abspath $(TIMING_WEB_DIR)/index.html)"

.PHONY: run
run: build
	$(BIN_NAME) --config $(CONFIG_FILE)

# 备份/恢复：storage_root 多租户布局的打包与恢复（脚本用法见 scripts/sproxy-backup.sh）。
# backup 默认把备份产出到 build/backups/；restore 需要 BACKUP=<tar.gz> 指定备份文件。
.PHONY: backup restore
backup:
	@bash scripts/sproxy-backup.sh --storage-root "$(STORAGE_ROOT)" --output $(BUILD_DIR)/backups
restore:
	@bash scripts/sproxy-restore.sh --backup "$(BACKUP)" --target "$(STORAGE_ROOT)"

.PHONY: show-version
show-version:
	$(BIN_NAME) --version

.PHONY: tools
tools:
	@for tool in $(TOOLS); do \
		echo "Installing $$tool..."; \
		go install $$tool; \
	done

.PHONY: githooks
githooks:
	@git config core.hooksPath .githooks
	@echo "Git hooks configured: .githooks/"

# IaC 静态校验（roadmap 11.10-07）：无 helm/terraform/ansible 依赖的纯 grep 断言。
.PHONY: iac-lint
iac-lint:
	@echo "==> IaC 静态校验"
	@grep -q "secret.create" deploy/sproxy-helm/templates/secret.yaml
	@grep -q "hpa.enabled" deploy/sproxy-helm/templates/hpa.yaml
	@grep -q "sensitive" deploy/terraform/modules/sproxy/variables.tf
	@grep -q "sproxy_run_mode" deploy/ansible/roles/sproxy/defaults/main.yml
	@echo "OK"
