# 25 · 「未知」被显示成「0」（数量三态语义）

日期：2026-11-30 · 结论：真实缺陷，已修 + 纯函数收敛 + e2e 锁定。

## 缺陷（与「假空态」同族）

本仓 UI 用「徽标数字」「已加载 N / 共 M」表达数量，但只有**两态**（有值 / 无值），于是
**「未知」被显示成「0」**：

| 位置 | 旧行为 | 用户读成 |
|---|---|---|
| 侧栏徽标（初始 / 加载失败） | `setBadge(route, null)` ⇒ 徽标**消失** | 「0 个文件」 |
| 分页文案（无 `total`） | `loaded + ' 条'` | 「总共 N 条」（实际只是**已加载**的） |
| 筛选计数（部分加载） | 直接给数字 | 「匹配 N 条」（实际漏算未加载的） |

而实际是「还没加载」或「加载失败」—— 与 `#1420` 的假空态是同一个病：**UI 在信息不足时编造了结论**。

## 修法：`v2/count.js`（三态，唯一实现）

```js
v2count.badge(n, {kind})      // → {kind:'unknown'|'known', text, title, show}
v2count.loaded(meta)          // → {text:'已加载 50 / 共 210 条', title}
v2count.filtered({count,meta}) // → {text:'3+', title:'仅统计已加载的 50 条…'}
```

| 输入 | 语义 | 展示 |
|---|---|---|
| `null` / `undefined` / `NaN` / `-1` | **未知** | 徽标隐藏 + `title` 说明「文件数尚未加载」 |
| `0` | 已知且为空 | 显示 **0** |
| `1234` | 已知大数 | `99+` + `title` 给精确值 |

分页：`hasTotal=false` ⇒ 必须写「**已加载** N 条」；`total < loaded` 视为**不可信**数据，按未知处理。

## 收敛

| 位置 | 改动 |
|---|---|
| `nav-badges.badgeText/setBadge` | 委托 `v2count.badge`，未知时带 title |
| `paging.loadedText` | 委托 `v2count.loaded` |
| `paging.test.js` | 断言更新为「已加载 N」口径（旧断言锁的是假语义） |

## e2e（2 条）

| 用例 | 断言 |
|---|---|
| `TestV2Count_UnknownIsNotZero` | 列表失败 ⇒ 徽标**无数字** + `title` 含「尚未加载」；成功后空目录 ⇒ **显示 0** |
| `TestV2Paging_NoTotalSaysLoaded` | 无 `total` 的响应 ⇒ 文案含「已加载」且**不含**「/ 共」 |

## 变异（2/2 命中）

| 变异 | 断言红 |
|---|---|
| `badge` 把 `null` 当 0 | 「加载失败时徽标不应显示数字（未知 ≠ 0），got "0"」✅ |
| `loadedText` 回退到 `N 条` | 「必须写「已加载」… got "1 条"」✅ |

## 验证

| 项 | 结果 |
|---|---|
| `node --test count.test.js` | 9 pass（未知/0/大数折叠/title 原因/分页/矛盾数据/筛选 `+`） |
| `make web-test` | 0 fail |
| `go test ./web/e2e -run "TestV2\|TestCloudTasks\|TestVolumes\|TestCache"` | 全绿（115.3 s） |
| `golangci-lint run web/e2e/...` | 0 issues |

## 复用要点

> 「0」与「未知」是**两种不同的结论**，但数组 `length`、计数变量、`Number(null)===0`
> 天然把两者混在一起。任何展示数量的地方都要显式回答：**这个 0 是量出来的，还是猜的？**
>
> 与本会话的假空态（#1420）、假成功（#1344）、假失败（#1396）、假反馈（#1405）同一族：
> **UI 在信息不足时编造结论**。
