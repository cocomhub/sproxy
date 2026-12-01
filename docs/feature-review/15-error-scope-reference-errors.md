# 15 · 批量重构引入的 ReferenceError（错误提示**完全消失**）

日期：2026-11-30 · 结论：真实缺陷，已修 + 上门禁。

## 症状

批量把 `'XX失败：' + e.message` 换成 `errText(e, 'XX')` 时，**有些 `catch` 的形参不是 `e`**：

```js
.catch(function (err) {
  box.textContent = errText(e, '版本加载');   // ← e 未定义
})
```

## 为什么这比普通 bug 更糟

异常发生在 **catch 内部** ⇒ 错误提示**完全消失**：

| 用户看到 | 实际 |
|---|---|
| 面板停在「加载中…」 | 请求失败 + 渲染失败（异常被吞） |
| 测试看到「没反应」 | 同 |

而且：

- **打包/语法检查抓不到**（JS 允许未声明引用，只有运行到该行才炸）；
- **失败的恰恰是最少被跑到的分支**（版本加载失败 / meta 加载失败），日常路径永远绿。

## 修法

3 处 `files-inspector.js` 改回正确形参（`err`）；顺带把该文件里两处遗漏的
`'恢复失败：' + e.message` 也接入映射。

## 门禁：`error-scope.test.js`

```
catch(function (X) { ... errText/errTech/errInfo/describeError/classify/describe(<e|err|error>) ... }
判据：实参必须 === 形参 X
```

自检三条：

| 用例 | 作用 |
|---|---|
| 能扫到 ≥20 个源文件 | 防止目录搬走/后缀改名后「0 问题 = 通过」 |
| 逐 catch 块比对形参 | 真实判据 |
| 夹具错配必须报错 | **判据不是空转** |

### 第一版的两个坑（都已修）

**① 固定行数窗口（12 行）⇒ 误报**

内层 `.catch(function (e)` 的调用被算到外层 `catch(function (err)` 头上：

```
files-inspector.js:178 catch(e) 内调 errText(err)     ← 误报
```

改成**按花括号配对切块**后消失。

**② `join('\n')` 在 Python 写入时被转义成真换行 ⇒ 语法错误**

`out.join('<真实换行>')` 让整个文件 `Invalid or unexpected token`。
用 `String.fromCharCode(10)` 规避（这次是脚本转义事故，不是设计问题）。

## 变异（1/1 命中）

把 `files-inspector.js` 的形参改回错配：

```
files-inspector.js:187 catch(err) 内调 errText(e)
```

## 验证

| 项 | 结果 |
|---|---|
| `node --test error-scope.test.js` | 3 pass |
| `make web-test` | 0 fail |
| `go test ./web/e2e -run "TestV2\|TestConsole\|..."` | 全绿（76.8 s） |

## 边界

- 只查 `catch(function (X))` 形态（v2 全仓无 `catch(e) =>` 箭头形态；若将来引入需扩展）；
- 只查「看起来像错误对象」的实参（`e` / `err` / `error`），不误判 `errText(null, 'x')` 这类；
- 该门禁是 **node --test**，已登记 `make web-test`（R10 覆盖）。
