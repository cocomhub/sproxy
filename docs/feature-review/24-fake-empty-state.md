# 24 · 「读取失败」与「暂无数据」并存（假空态）

日期：2026-11-30 · 结论：真实缺陷（5 个视图），已修 + 结构级门禁 + e2e 锁定。

## 缺陷（实测复现）

在通知控制台注入 500：

```json
{"banner":"通知读取失败","emptyVisible":true,
 "emptyText":"暂无通知记录\n 告警规则命中或渠道自检后会在此"}
```

页面同时出现：

```
[!] 通知读取失败
    暂无通知记录          ← 两个互相矛盾的结论
```

**根因**：失败分支统一写 `render([])`，而渲染函数末尾是：

```js
empty.hidden = rows.length > 0;    // 0 行 ⇒ 显示"暂无数据"
```

失败并不等于「没有记录」—— 它是「**不知道有没有**」。用户看到「暂无记录」会以为
已经清理干净（回收站）/ 从没收到过告警（通知），实际只是**没读到**。

## 影响面（5 处）

| 视图 | 失败后同时显示 |
|---|---|
| 通知控制台 | 「通知读取失败」+「暂无通知记录」 |
| 审计控制台 | 「审计读取失败」+「暂无审计记录」 |
| 回收站 | 「回收站读取失败」+「回收站为空」 |
| 卷控制台 | 「卷列表读取失败」+「没有可用卷」 |
| 接入控制台 | 「凭据清单读取失败」+「暂无凭据」 |

> 后三者尤其糟：「回收站为空」会让用户以为垃圾已清、「没有可用卷」会让人以为**卷全丢了**。

## 修法：`v2dom.emptyGate(id)`（唯一实现）

```js
var gate = v2dom.emptyGate('v2-nt-empty');
// 成功装载：
gate.rows(list.length);   // 0 ⇒ 显示空态；>0 ⇒ 隐藏
// 失败/结果被取代：
gate.unknown();           // **隐藏**空态 —— 不假装知道
```

语义收紧为：**只有「成功加载且为 0 条」才显示空态**。

## 门禁：`empty-guard.test.js`

| 用例 | 判据 |
|---|---|
| 扫描面下限 | ≥20 个源文件 |
| **catch 里清空列表的视图必须同时隐藏空态** | `render([])` 出现在 catch 块 ⇒ 该文件必须有 `emptyGate(...).unknown()` 或 `empty.hidden = true` |
| 判据自检 | 夹具（catch + render([]) 无隐藏）必须被判违规 |

按花括号配对切 catch 块（不是固定行窗口 —— 那会把相邻 catch 圈进来，本会话已踩过）。

## e2e：`TestV2Empty_FailureDoesNotClaimNoData`

三个视图（通知 / 审计 / 回收站）注入 500：

| 断言 |
|---|
| 失败横幅**可见** |
| **空态必须隐藏**（`IsVisible() === false`） |

## 变异（1/1 命中）

去掉 notify 的 `unknown()` 调用 ⇒ e2e 红（「失败时不得同时显示空态」）。

## 验证

| 项 | 结果 |
|---|---|
| `node --test empty-guard.test.js` | 3 pass |
| `node --test dom.test.js` | 11 pass（含 emptyGate 三例） |
| `make web-test` | 0 fail |
| `go test ./web/e2e -run "TestV2\|TestAudit\|TestNotify\|TestVolumes\|TestCache\|TestShare\|TestCloudTasks"` | 全绿（129.4 s） |
| `golangci-lint run web/e2e/...` | 0 issues |

## 顺带修：7 个输入框缺可访问名

结构扫描发现 `#v2-vf-volume`、`#v2-cs-tasks-q`、`#v2-cs-issues-q`、`#v2-au-action`、
`#v2-au-actor`、`#v2-au-volume`、`#v2-cmdk-input` 只有 `placeholder`（**输入后消失**，
读屏只读到「编辑框」）⇒ 全部补 `aria-label`；命令面板的输入框同时补 `role=combobox`
+ `aria-expanded`（它有 listbox 联动）。

扫描结果：`{"inputsNoLabel":[], "unnamed":[]}`（可点元素也都有可访问名）。

## 复用要点

> 「失败」与「空」是**两种不同的结论**。任何「用空集合表示失败」的渲染路径，都会
> 把「不知道」显示成「没有」——这类假信息比报错更危险，因为它让用户**停止排查**。
