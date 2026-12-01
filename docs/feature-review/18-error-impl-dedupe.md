# 18 · 错误映射 16 份重复实现 → 收敛为单一实现 + 门禁

日期：2026-11-30 · 结论：自己上一片埋的债，本片还清。

## 债是怎么来的

`#1399` 把映射接入 15 个视图时，为了「改动面最小、不改脚本加载顺序」，我在**每个文件里**
注入了同名的 4 行局部 helper：

```js
function errText(e, op) { ... }
function errTech(e) { ... }
```

| 指标 | 数量 |
|---|---|
| 重复实现文件 | **16** |
| `function errText(` 定义 | 16 |
| `function errTech(` 定义 | 15 |

### 代价（都已实际付出）

1. **改判据要改 16 处** —— `#1402` 的「已中文化的消息直接展示」就是这样加的，
   任何漏改的视图会静默不一致；
2. **与 IIFE 形参作用域耦合** —— 直接导致 `docs/feature-review/15` 的 ReferenceError
   （`catch(err)` 里调 `errText(e)`）；
3. **node 单测无法加载视图** —— 局部 helper 让各视图只能整体 require。

## 修法：单一实现 + 别名

`error-text.js` 尾部导出全局便捷函数：

```js
root.v2err = {
  text: (e, op) => core.describe(e, op).text,   // 用户语言
  tech: (e) => core.describe(e).tech,           // 技术原文（title）
  info: (e, op) => core.describe(e, op)         // {text, tech, retryable, kind}
};
```

各视图只做**别名**（4 行 → 3 行，且**无实现**）：

```js
var errText = (typeof window !== 'undefined' && window.v2err) ? window.v2err.text : function (e, op) {
  return (op ? op + '失败：' : '操作失败：') + ((e && e.message) || e || '');
};
```

`typeof window` 守卫是必须的：node 侧 `require('./audit-console.js')` 时没有 `window`，
否则 ReferenceError（第一版就是这样炸的 — 已被 `make web-test` 抓到）。

加载顺序：`error-text.js` 提到**最早**（`../sclient/crypto.js` 之前）—— 别名在模块求值期
就取，必须保证那时 `window.v2err` 已存在。

## 门禁：`error-impl-single.test.js`（4 条）

| 用例 | 判据 |
|---|---|
| 能扫到 ≥20 个源文件 | 防目录搬走/改名后「0 问题 = 通过」 |
| **实现只能出现在 `error-text.js`** | 其它文件出现 `function errText(` 即红 |
| **别名必须带 `typeof window` 守卫** | 否则 node 侧 require 炸 |
| **`index.html` 里 error-text.js 必须先于首个 v2 视图脚本** | 防加载顺序回退 |

## 变异（3/3 命中）

| 变异 | 断言红 |
|---|---|
| 恢复一份局部实现 | 「错误映射实现只能出现在 error-text.js」✅ |
| 别名去掉 `typeof window` 守卫 | 「别名必须写成 `(typeof window !== 'undefined' …)`」✅ |
| 把 `error-text.js` 挪到最后 | 「error-text.js 必须先于首个 v2 视图脚本」✅ |

## 验证

| 项 | 结果 |
|---|---|
| `node --test error-text.test.js` | 10 pass |
| `node --test error-impl-single.test.js` | 4 pass |
| `make web-test` | 0 fail |
| `go test ./web/e2e -run "TestV2\|TestCache\|TestVolume\|TestConsole"` | 全绿（85.2 s） |

## 复用要点

> **「为了少改加载顺序 / 少动文件结构」而复制实现，是最贵的省事方式。**
> 本仓已有明确的单一实现纪律（`error-text.js` 就是这个纪律的产物），
> 但接入时仍然按「逐文件注入」走了捷径 —— 结果两片之内就付出代价（16 处判据漂移风险 +
> 一次真实 ReferenceError）。
>
> 判断标准：**同一个语义的实现出现第二份，就该停下来问「能不能提取成全局/共享」**，
> 而不是问「这样改文件最少」。
