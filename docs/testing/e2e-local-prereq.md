# 本地跑 UI e2e 的前提（否则会静默跳过）

日期：2026-12-01 · 依据：`web/e2e/ui_e2e_test.go` 的 `pageFixture`

## 硬前提

`web/e2e` 的 UI 测试需要 **Playwright 的 chromium**，且版本必须与 `web/e2e/go.mod` 里
`github.com/mxschmitt/playwright-go` **匹配**（每个 playwright-go 版本绑定一个
chromium build number）。

安装：

```bash
cd web/e2e
GOWORK=off go run github.com/mxschmitt/playwright-go/cmd/playwright install chromium
```

浏览器装到 `%LOCALAPPDATA%\ms-playwright\chromium_headless_shell-<build>`（Windows）
或 `~/.cache/ms-playwright/...`（Linux）。

## 曾经的坑（2026-12-01 实测）

`#1427` 把 `playwright-go` 从 `0.6201.1` 升到 `0.6401.0`，**绑定 headless shell build 1248**；
本机当时只有 1223/1228/1234/1243/1255 ⇒ `pageFixture` 里的
`t.Skipf("browser launch failed")` 让**整套 UI e2e 静默跳过**，而 `go test` 仍输出 `ok`
（实测：28 个 `--- SKIP`，0 个断言执行）。

**这就是「本地全绿」的假象来源** —— 不是用例通过，是一条都没跑。

## 现在（已修）

| 情况 | 行为 |
|---|---|
| 浏览器缺失/启动失败 | **Fatal**（并给出安装命令） |
| 显式 `SPROXY_E2E_ALLOW_SKIP=1` | Skip（仅本地临时用） |

验证方式（不需要真删浏览器）：

```bash
# 应 FAIL
PLAYWRIGHT_BROWSERS_PATH=/nonexistent go test ./web/e2e -run TestV2 -count=1
# 应 SKIP
SPROXY_E2E_ALLOW_SKIP=1 PLAYWRIGHT_BROWSERS_PATH=/nonexistent go test ./web/e2e -run TestV2 -count=1
```

## 自检：这次到底跑了多少

```bash
go test ./web/e2e -run "TestV2|TestConsole|TestVolume|TestShare|TestCloudTasks" -count=1 -v | grep -cE "^--- SKIP"
# 期望 0
```

> **只看 `ok` 不足以证明 e2e 有效**；`-v` + 统计 SKIP 数才是。
