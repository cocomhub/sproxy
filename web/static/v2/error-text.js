// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// v2 服务端错误 → 用户语言（单一实现）。
//
// 背景（2026-11-30 体验审计实测）：服务端大量错误是**面向开发者的英文短语**，
// 前端直接拼进横幅 ⇒ 用户看到「同步任务加载失败：sync not configured」这种中英混杂、
// 且语义错误（"未配置"被当成"失败"）的提示。实测过的原文：
//
//	sync not configured / sync conflicts not configured / task not found /
//	urls is required / conflict not found / rate limit exceeded / filename 不能为空
//
// 两个问题：
//  1. **语义错**：`not configured` 是「能力未启用」，不是错误 —— 应显示为中性说明
//     （并能告诉用户怎么启用），而不是红色失败横幅；
//  2. **不可读**：英文短语与中文界面混排，且不告诉用户**下一步做什么**。
//
// 设计：按**已知原文前缀**映射到「用户语言 + 技术口径」两段（技术口径放 title，
// 与概览 KPI 同一纪律）；未知错误保留原文（不编造），但统一加「操作失败」前缀。
'use strict';

(function (root, factory) {
  if (typeof module === 'object' && module.exports) {
    module.exports = factory();
  } else {
    root.v2errorText = factory();
  }
})(typeof self !== 'undefined' ? self : this, function () {
  /**
   * 已知错误映射表。
   *
   * key 是服务端错误文本的**前缀**（小写比较）；value：
   *   - kind：disabled（能力未启用）/ auth（凭据）/ notfound / invalid（入参）/ ratelimit / error
   *   - text：用户语言（不含技术词汇）
   *   - hint：可选的下一步指引
   */
  var TABLE = [
    {
      prefix: 'sync not configured',
      kind: 'disabled',
      text: '未启用同步任务',
      hint: '如需使用，请在服务端配置 sync（同步并发与远端）后重启。'
    },
    {
      prefix: 'sync conflicts not configured',
      kind: 'disabled',
      text: '未启用同步冲突处理',
      hint: '与同步任务同一开关，配置 sync 后可用。'
    },
    {
      prefix: 'semantic search not configured',
      kind: 'disabled',
      text: '未启用语义检索',
      hint: '需要先配置向量检索后端。'
    },
    {
      prefix: 'url 解析接口未装配',
      kind: 'disabled',
      text: '当前没有可用的链接解析能力',
      hint: '该能力由 pikpak 扩展提供，需在服务端注册后才能解析链接。'
    },
    {
      prefix: '用户卷功能未装配',
      kind: 'disabled',
      text: '未启用用户卷功能',
      hint: '需要在服务端配置用户卷存储后端。'
    },
    {
      prefix: 'task not found',
      kind: 'notfound',
      text: '任务不存在（可能已被删除）',
      hint: '刷新后重试；若刚删除可忽略。'
    },
    { prefix: 'group created but not found', kind: 'notfound', text: '任务组已创建但未能读回', hint: '刷新后应可见。' },
    { prefix: 'task created but not found', kind: 'notfound', text: '任务已提交但未能读回', hint: '刷新后应可见。' },
    { prefix: 'conflict not found', kind: 'notfound', text: '冲突记录不存在（可能已解决）', hint: '刷新后重试。' },
    { prefix: 'urls is required', kind: 'invalid', text: '请至少填写一个下载链接' },
    { prefix: 'filename 不能为空', kind: 'invalid', text: '文件名不能为空' },
    { prefix: 'url 不能为空', kind: 'invalid', text: '链接不能为空' },
    { prefix: 'name/type 必填', kind: 'invalid', text: '名称与类型都必须填写' },
    { prefix: 'name 必填', kind: 'invalid', text: '名称必须填写' },
    { prefix: 'extra 不能为空', kind: 'invalid', text: '高级配置不能为空' },
    { prefix: '无效请求体', kind: 'invalid', text: '请求内容不合法' },
    { prefix: '空请求体', kind: 'invalid', text: '没有需要更新的内容' },
    { prefix: 'mode 非法', kind: 'invalid', text: '冲突处理方式不合法' },
    { prefix: 'choice 仅支持', kind: 'invalid', text: '冲突处理选项不合法' },
    { prefix: 'manual 解决需显式 content', kind: 'invalid', text: '手动解决冲突时必须填写内容' },
    { prefix: '--delete 至少指定一个键', kind: 'invalid', text: '请至少选择一个要删除的键' },
    { prefix: 'rate limit exceeded', kind: 'ratelimit', text: '操作太频繁，请稍后再试' },
    // ---- 存储配额（507）----
    // 为什么单独一类：**重试没有任何用**（配额没变），必须明确告诉用户「该去清理/扩容」，
    // 而不是给一个「重试」按钮让他反复点（部署实测：8KiB 配额实例上传 20KiB 时报 507，
    // 行里只写「上传失败：存储配额不足」、且给了「重试」按钮）。
    {
      prefix: '存储配额不足',
      kind: 'quota',
      text: '存储配额不足',
      hint: '清理回收站/历史版本，或联系管理员扩容后重试。'
    },
    {
      prefix: '目标目录配额不足',
      kind: 'quota',
      text: '目标目录配额不足',
      hint: '清理该目录下的文件或提高配额后重试。'
    },
    { prefix: 'insufficient storage', kind: 'quota', text: '存储配额不足', hint: '清理回收站/历史版本，或联系管理员扩容后重试。' },
    // ---- 写路径的状态冲突（409）----
    // 这些都是「参数合法，但与现状冲突」：文案要说清**下一步该做什么**，
    // 否则用户只会反复点同一个按钮。
    {
      prefix: '目标路径已存在',
      kind: 'invalid',
      text: '目标已存在',
      hint: '换一个名称，或先删除/重命名目标。'
    },
    {
      prefix: '目标路径已被同名文件占用',
      kind: 'invalid',
      text: '该名称已被文件占用',
      hint: '换一个目录名，或先删除同名文件。'
    },
    {
      prefix: '源文件不存在',
      kind: 'notfound',
      text: '源文件不存在',
      hint: '刷新列表后重试（可能已被移动或删除）。'
    },
    // AD-4：多卷部署下**文件名全局唯一**（同 rel 至多命中一个卷）。用户在本卷看不到同名文件时
    // 这个 409 很难理解，必须指出它是另一卷里的同名项，并给下一步动作。
    {
      prefix: '同名文件已存在于卷',
      kind: 'invalid',
      text: '这个文件名已在另一个卷里使用',
      hint: '多卷部署下文件名全局唯一：改名后重试，或先删除/移走原卷里的同名文件。'
    },
    {
      prefix: '已存在同名文件',
      kind: 'invalid',
      text: '目标卷已有同名文件',
      hint: '换一个文件名，或先删除/重命名目标卷里的同名文件。'
    },
    // ---- HTTP 状态样板（`api.js` 把 `404 page not found` 这类框架原文归一成 `HTTP <status>`）----
    // 目的：让「地址/版本不对」与「功能未启用」有**可读**结论，而不是把英文样板丢给用户。
    {
      prefix: 'http 404',
      // **`unsupported` 而不是 `notfound`**：数据层面的「找不到」（文件/任务）刷新后可能就有了，
      // 而「接口不存在」是**服务端版本/能力问题**，刷新一万次也一样 ⇒ 不能给「重试」。
      kind: 'unsupported',
      text: '该接口不存在',
      hint: '可能是服务端版本较旧、或该功能未启用；升级服务端或检查对应配置后重试。'
    },
    {
      prefix: 'http 405',
      kind: 'invalid',
      text: '该接口不接受此操作',
      hint: '服务端版本可能较旧（方法/路径已变更）；升级服务端后重试。'
    },
    {
      prefix: 'http 501',
      kind: 'disabled',
      text: '该功能未启用',
      hint: '需要在服务端开启对应能力（配置项见 docs/config.md）后重启。'
    },
    {
      prefix: 'http 503',
      kind: 'disabled',
      text: '该功能当前不可用',
      hint: '服务端该能力未装配或正在重启，稍后重试。'
    },
    { prefix: 'http 500', kind: 'error', text: '服务端内部错误', hint: '若持续出现请查看服务端日志。' },
    {
      prefix: 'http 502',
      kind: 'error',
      text: '外部存储不可达',
      hint: '检查该卷的后端地址/凭据与网络连通性，恢复后重试。'
    },
    { prefix: '卷不存在', kind: 'notfound', text: '卷不存在', hint: '刷新卷列表后重试。' },
    { prefix: '卷名已被占用', kind: 'invalid', text: '卷名已被占用' },
    { prefix: '卷名非法', kind: 'invalid', text: '卷名不合法' },
    { prefix: '卷是封装卷的底层卷', kind: 'invalid', text: '该卷是封装卷的底层卷，不能直接操作' },
    { prefix: '卷被活跃同步任务引用', kind: 'invalid', text: '该卷正被同步任务使用，请先取消任务' },
    { prefix: '审计读面仅限管理员', kind: 'auth', text: '当前凭据无权限查看审计', hint: '请用管理员凭据登录。' },
    { prefix: '审计归档未启用', kind: 'disabled', text: '未启用审计归档', hint: '需要在服务端开启审计归档。' },
    { prefix: '用户卷已存在', kind: 'invalid', text: '同名用户卷已存在' }
  ];

  /** 是否已经含中日韩字符（服务端很多错误本身就是中文，直接展示更友好）。 */
  var CJK_RE = /[一-鿿]/;

  var AUTH_RE = /401|403|unauthori[sz]ed|forbidden|凭据|签名|certificate|credential/i;
  var DISABLED_RE = /not configured|未装配|not enabled|not available/i;
  var NOTFOUND_RE = /not found|不存在|404/i;
  var RATELIMIT_RE = /rate limit|too many|429|频繁/i;

  /** 去掉值里的引号/换行，便于稳定匹配。 */
  function norm(raw) {
    return String(raw == null ? '' : raw).replace(/"/g, '').replace(/\s+/g, ' ').trim();
  }

  /**
   * 分类一条错误文本。
   *
   * @param {string} raw 服务端/网络错误消息（`err.message`）
   * @param {string} [op] 操作名（如「删除」），用于未知错误的兜底文案
   * @returns {{kind:string, text:string, hint:string, tech:string}}
   *   kind ∈ disabled|auth|notfound|invalid|ratelimit|error
   */
  function classify(raw, op) {
    var msg = norm(raw);
    var lower = msg.toLowerCase();
    var action = String(op || '').trim();

    for (var i = 0; i < TABLE.length; i++) {
      var row = TABLE[i];
      if (lower.indexOf(row.prefix.toLowerCase()) !== -1) {
        return {
          kind: row.kind,
          text: row.text,
          hint: row.hint || '',
          tech: msg
        };
      }
    }

    // 未知但可按形态归类（不编造具体文案，只归类以便决定 UI 处置）。
    // 形态分类时**保留操作名**（否则用户点了「立即扫描」只看到「该功能未启用」，
    // 不知道是哪次操作没成）。
    var lead = action ? action + '：' : '';
    if (AUTH_RE.test(msg)) {
      return { kind: 'auth', text: lead + '当前凭据不足或已失效', hint: '请重新登录或检查凭据。', tech: msg };
    }
    if (DISABLED_RE.test(msg)) {
      return { kind: 'disabled', text: lead + '该功能在当前服务端未启用', hint: '', tech: msg };
    }
    if (NOTFOUND_RE.test(msg)) {
      return { kind: 'notfound', text: lead + '内容不存在（可能已被删除）', hint: '刷新后重试。', tech: msg };
    }
    if (RATELIMIT_RE.test(msg)) {
      return { kind: 'ratelimit', text: lead + '操作太频繁，请稍后再试', hint: '', tech: msg };
    }
    // 未知错误：**已经中文化**的消息直接展示（如「清空缓存失败（池正在重建）」），
    // 那是服务端写给人看的；英文开发者短语才挪到 tech（title），避免中英混排不可读。
    var lead = action ? action + '失败' : '操作失败';
    if (msg && CJK_RE.test(msg)) {
      // 已是中文：直接展示。若服务端消息**已包含操作名**（如「清空缓存失败（池正在重建）」
      // 而 action 是「清空缓存」），不再重复加前缀，避免「清空缓存失败：清空缓存失败…」。
      var text = (action && msg.indexOf(action) !== -1) ? msg : (lead + '：' + msg);
      return { kind: 'error', text: text, hint: '', tech: msg };
    }
    return { kind: 'error', text: lead, hint: '', tech: msg };
  }

  /** 是否属于「重试有意义」的失败（disabled/auth 重试无意义）。 */
  function retryable(kind) {
    // 四类**重试必然同样失败**：
    //   disabled    能力未启用（要改配置+重启）
    //   auth        凭据不足（要重新登录/换凭据）
    //   invalid     入参/状态冲突（要改输入或先清理目标）
    //   quota       配额不足（要清理或扩容）
    //   unsupported 接口不存在（服务端版本/能力问题，刷新无济于事）
    return kind !== 'disabled' && kind !== 'auth' && kind !== 'invalid' &&
      kind !== 'quota' && kind !== 'unsupported';
  }

  /** 拼一条展示文案：text + hint（hint 放后面，简短）。 */
  function format(info) {
    if (!info) { return ''; }
    // 运行时拼接的文案（`text + ' —— ' + hint`）**整串查不到词条** ⇒ 必须分段翻译再拼，
    // 否则英文模式下这句话永远是中文（e2e `TestV2I18n_NoChineseAnywhereInEnglish` 实测抓到）。
    var tr = function (s) {
      if (!s) { return s; }
      var i18n = (typeof window !== 'undefined') ? window.v2i18n : null;
      if (!i18n || i18n.lang() !== 'en' || typeof i18n.text !== 'function') { return s; }
      return i18n.text(s) || s;
    };
    // **整句优先**：词典里有 `text —— hint` 的完整词条时用它（分段翻译会让「标签：原因」
    // 那半截留在中文里 —— 实测：`凭据清单读取：当前凭据不足或已失效 —— Sign in again …`
    // 一条横幅中英混排）。命中不到整句才退回分段翻译。
    if (info.hint) {
      var whole = tr(info.text + ' —— ' + info.hint);
      if (whole && whole !== info.text + ' —— ' + info.hint) { return whole; }
      return tr(info.text) + ' —— ' + tr(info.hint);
    }
    return tr(info.text);
  }

  /**
   * messageFrom 把「HTTP 状态 + 响应体」归一成**可读的错误文案**（纯函数）。
   *
   * 背景（2026-12-03 部署实测）：遇到底层多路复用器/框架的固定样板体
   * （`404 page not found`、`405 method not allowed`）时，界面把它原样当作用户文案显示
   * —— 既不是中文也不含任何原因，用户无法判断「地址错了 / 版本太旧 / 功能未启用」。
   * 归一成 `HTTP <status>` 后，`classify()` 才能按状态码给出可读结论。
   *
   * @param {number} status HTTP 状态码
   * @param {string} txt 响应体原文
   * @returns {string} 用户可见文案（JSON 体的 message/error 优先；样板体降级为 HTTP <status>）
   */
  // HTTP **状态行**（`404 page not found` / `405 Method Not Allowed` / `502 Bad Gateway` …）：
  // 纯 ASCII 的「三位状态码 + 原因短语」不是用户文案 ⇒ 统一降级为 `HTTP <status>`。
  // 注意不要匹配服务端手写的中文提示（含中文即不匹配）。
  var BOILERPLATE = /^(?:\d{3}\s+[A-Za-z][A-Za-z ./'()-]*|page not found|method not allowed)$/i;
  function messageFrom(status, txt) {
    var raw = String(txt == null ? '' : txt).trim();
    var msg = '';
    try {
      var j = JSON.parse(raw);
      if (j && typeof j === 'object') { msg = String(j.message || j.error || ''); }
    } catch (e) { msg = raw; }
    if (!msg) { return 'HTTP ' + status; }
    if (BOILERPLATE.test(msg)) { return 'HTTP ' + status; }
    return msg;
  }

  /**
   * 一行式便捷入口：`describe(err, op)` → {text, tech, retryable}。
   *
   * 供各视图的 catch 直接使用（避免每个文件重复写 `classify` + `format` + `retryable`
   * 三行，也避免各处自行拼翻译字符串）。`err` 可以是 Error、字符串或 null。
   */
  function describe(err, op) {
    var raw = (err && err.message) || (typeof err === 'string' ? err : '');
    var info = classify(raw, op);
    return { text: format(info), tech: info.tech, retryable: retryable(info.kind), kind: info.kind };
  }

  return { classify: classify, retryable: retryable, format: format, describe: describe,
    messageFrom: messageFrom };
});

// ---------- 全局便捷函数（**唯一实现**，各视图直接调用，禁止再各自复制一份） ----------
//
// 2026-11-30 教训：把映射接入 15 个视图时，我在每个文件里注入了同名的 4 行
// `errText` / `errTech` 局部 helper（16 份重复实现）。后果：
//   - 改判据（如 #1402 的「中文消息直接展示」）要改 16 处，漏一处就是不一致；
//   - 局部 helper 与 IIFE 形参作用域耦合（见 docs/feature-review/15 的 ReferenceError）。
// 现改为挂在 `window.v2err` 上，各视图只做**别名**（`var errText = window.v2err.text;`）。
(function (root) {
  if (typeof root === 'undefined') { return; }
  var core = root.v2errorText;
  if (!core) { return; }
  root.v2err = {
    /** 用户语言文案（失败正文）。 */
    text: function (e, op) { return core.describe(e, op).text; },
    /** 技术原文（放 title，排障用）。 */
    tech: function (e) { return core.describe(e).tech; },
    /** 完整结果 {text, tech, retryable, kind}。 */
    info: function (e, op) { return core.describe(e, op); },
    /** HTTP 状态 + 响应体 → 可读文案（`api.js` 用它归一错误体；唯一实现在 core）。 */
    message: function (status, body) { return core.messageFrom(status, body); }
  };
})(typeof self !== 'undefined' ? self : this);
