# Web UI（v2）Lighthouse 基线（性能 / 无障碍 / 最佳实践）

> 目的：把「体验变好了」的**可对比数字**钉下来——`docs/designs/2026-11-28-webui-ux-product-plan.md`
> §6 的四个指标（首屏入口数 / 内部术语 / 横向溢出 / 点击目标）覆盖的是**产品语义**；
> 本文件补上**运行时可度量**的 Lighthouse 基线（性能 + a11y），供后续 PR 前后对比。

## 度量环境（可复现）

| 项 | 值 |
|---|---|
| 页面 | `/ui/v2/` 的 `index.html`（`#/files` 首屏，无后端） |
| 工具 | chrome-devtools MCP `lighthouse_audit`（navigation）+ `performance_start_trace` |
| 设备 | **desktop**，CPU/网络**不节流**（1x / no throttling），冷缓存 |
| 静态服务 | `python -m http.server`（`--directory web/static`），**无缓存头 / 无压缩** |
| 日期 | 2026-12-18 |

> **为什么用静态服务器就要标注**：它**不设 `Cache-Control`**，Lighthouse 的 `Cache` insight
> 因此会给出「可省 ~1.3 MB / LCP −100 ms」的**环境伪影**——在真实 sproxy 服务端（自带缓存头）
> 上这部分收益不存在。所以本基线里 **性能项只作「同一环境的相对对比」**，不当作生产绝对值。

## 基线结果

### 分类得分

| 分类 | 修前 | 修后 |
|---|---|---|
| Accessibility | 99 | **100** |
| Best Practices | 96 | 96 |
| SEO | 90 | 90 |
| Agentic Browsing | 100 | 100 |

### 性能（lab / 无节流）

| 指标 | 值 |
|---|---|
| LCP | **418 ms**（TTFB 6 ms + Render delay 411 ms） |
| CLS | **0.00** |
| 通过审计 | 55 / 56（`Passed`） |

### 未通过的审计（修后）

| 审计 | 分类 | 结论 |
|---|---|---|
| `errors-in-console` | Best Practices | **非缺陷**：`/api/*` 等接口在静态服务器下 404（无后端）。真实服务端不复现。 |
| `meta-description` | SEO | **不适用**：本页是**需认证的管理控制台**，不进搜索引擎索引 ⇒ 不加 meta description。 |

## 本轮据此修的真实问题

- **`landmark-one-main`（Accessibility 99 → 100）**：`#v2-main-content` 此前是 `<div>`，
  文档缺少 **main 地标**，读屏用户无法用「跳到主内容」的语义地标定位。
  修法：`web/static/v2/index.html` 把它改为 `<main class="content" id="v2-main-content" tabindex="-1">`
  （CSS/e2e 全部用 `.content` **类**选择器，`<main>` 与 `<div>` 的 flex 行为一致 ⇒ 零回归；
  `web/static/v2/` 的 683 个 node 测试 + 既有 e2e 用到的 `.content`/`#v2-main-content` 断言均不受影响）。

## 如何复跑 / 再基线

```bash
# 1. 起静态服务（无后端，仅用于首屏渲染与 a11y/性能基线）
python -m http.server 8899 --directory web/static
# 2. 用 chrome-devtools MCP 打开 http://localhost:8899/v2/ 后：
#    - lighthouse_audit(mode=navigation, device=desktop)   → a11y / best-practices / SEO
#    - performance_start_trace(reload=true, ignoreCache=true) → LCP / CLS
```

**棘轮纪律**：本基线是「不许变差」的参照点——后续前端改动若让 **Accessibility 掉出 100** 或
**LCP 显著上升**，应在 PR 说明里给出原因与对策；不得靠换设备/开节流等方式「调参达标」。
