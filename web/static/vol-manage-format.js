// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// vol-manage-format.js WebUI「卷管理」面板渲染纯函数（stats-modal「卷管理」tab）。
// 服务端数据源：
//   GET   /api/backends      → {backends:[{type, category, label?, fields:[FieldSchema]}]}
//         FieldSchema{key,label,type,required,options?,allow_wrapper?}（type: text|volume-select|enum|bool|number）
//   GET   /api/volumes/user  → {volumes:[{name,type,capacity,usage?,extra?}]}（owner 过滤）
//   POST  /api/volumes/user  {name,type,capacity,extra}（schema 校验 + 防环；400 错误文案由后端给）
//   DELETE /api/volumes/user?name=<n>（运行中引用 → 409）
// 纯函数可 node --test，不依赖 DOM。卷类型/字段全部由 /api/backends 驱动，前端不硬编码类型。
// 样式统一 var(--…) 禁内联亮色 hex；HTML 转义复用 appRender.escHtml（禁自建 escHtml）。
// global: appRender（app-render.js，转义）
//
// 安全边界：建卷涉及底层卷选择与防环，全部由服务端校验负责（前端仅透传 400/409 错误文案），
// 不在本客户端重复实现校验。

'use strict';

// volManageFormHtml(opts) → schema 驱动建卷表单 HTML 字符串。
// opts: {type, category, label, fields, volumes}。
//   - type/category/label：当前选中后端类型（渲染为 hidden name="type" data-type + 标题）；
//   - fields：该类型的创建表单字段（FieldSchema[]），逐字段渲染控件：
//       volume-select → 底层卷下拉（候选来自 volumes，每项 {name, category}；
//                        field.allow_wrapper=true 才包含 category==='wrapper' 的封装卷）；
//       enum          → <select> 选项来自 field.options；
//       text/number   → 对应 <input type=text|number>；
//       bool          → <input type=checkbox>；
//       required      → 控件带 required 属性（必填由后端校验兜底，前端仅作提示）。
//   - volumes：可选底层卷候选（对象数组；缺省空）。
// 控件 name=field.key；创建时按 name 读表单值组装 extra[key]（见 app.js onSubmitVolManage）。
function volManageFormHtml(opts) {
  const o = opts || {};
  const fields = Array.isArray(o.fields) ? o.fields : [];
  const vols = Array.isArray(o.volumes) ? o.volumes : [];
  const type = o.type || '';
  let m = '<div style="margin-top:12px;padding:12px;border:1px solid var(--border-color);border-radius:6px;">';
  m += '<div style="font-weight:600;margin-bottom:8px;">创建卷' +
    (o.label || type ? '（' + appRender.escHtml(o.label || type) + '）' : '') + '</div>';
  m += '<input type="hidden" name="type" data-type="' + appRender.escHtml(type) + '" value="' + appRender.escHtml(type) + '">';
  m += '<div style="display:flex;flex-direction:column;gap:9px;">';
  m += fieldWrapHtml('卷名（唯一）', false,
    '<input type="text" name="name" placeholder="卷名" style="margin-top:4px;padding:6px 8px;border:1px solid var(--border-input);border-radius:4px;background:var(--bg-input,var(--bg-container));color:var(--text-primary);font-size:13px;">');
  fields.forEach(function (f) {
    m += formFieldHtml(f, vols);
  });
  m += fieldWrapHtml('容量（留空不限，如 100GiB）', false,
    capacityInputHtml());
  // M2（2026-10-06）：非封装（linked/mt-local 等）类型的容量字段被存储展示但**不强制**
  // （无委托层）。显式提示「仅封装卷生效」，避免「配额可设且生效」的误导暗示。
  if (o.category && o.category !== 'wrapper') {
    m += '<div style="font-size:12px;color:var(--text-muted);margin-top:-4px;">注：容量仅对封装卷生效（内置/直连后端不强制配额）</div>';
  }
  m += '<div style="display:flex;gap:8px;align-items:center;margin-top:4px;">' +
    '<button type="button" id="vm-create-btn" class="btn btn-sm btn-primary">创建卷</button>' +
    '<span id="vm-msg" style="font-size:12px;color:var(--text-muted);"></span></div>';
  m += '</div></div>';
  return m;
}

// capacityInputHtml → 容量输入 + 单位下拉（MB/GB/TB/MiB/GiB/TiB，与 parseSizeText 支持的单位
// 一致）。用户填数字 + 选单位 → 提交时拼成 `100GiB`（app.js onSubmitVolManage composeCapacityText）；
// 数字留空/直接填带单位文本也可（parseSizeText 解析既有形态）。
function capacityInputHtml() {
  const box = 'margin-top:4px;padding:6px 8px;border:1px solid var(--border-input);border-radius:4px;background:var(--bg-input,var(--bg-container));color:var(--text-primary);font-size:13px;';
  const units = ['MB', 'GB', 'TB', 'MiB', 'GiB', 'TiB'];
  let sel = '<select name="capacity_unit" style="margin-top:4px;' + box + '">';
  sel += '<option value="">（单位）</option>';
  for (let i = 0; i < units.length; i++) {
    sel += '<option value="' + units[i] + '">' + units[i] + '</option>';
  }
  sel += '</select>';
  return '<input type="text" name="capacity" placeholder="可选" style="margin-top:4px;' + box + '">' +
    '<div style="display:flex;align-items:center;gap:6px;margin-top:4px;">' +
    '<span style="font-size:12px;color:var(--text-muted);">容量+单位：</span>' + sel + '</div>';
}

// formFieldHtml(f, vols) → 单个 schema 字段的控件 HTML（label + input/select）。
function formFieldHtml(f, vols) {
  const key = appRender.escHtml(f.key);
  // 英文界面优先 schema 的 label_en（服务端字段标签是数据，不进词条翻译）。
  const uiLang = (typeof I18N !== 'undefined' && I18N.lang) ? I18N.lang() : 'zh';
  const label = (uiLang === 'en' && f.label_en) ? f.label_en : (f.label || f.key);
  const star = f.required ? ' *' : '';
  const reqAttr = f.required ? ' required' : '';
  const inputStyle = 'margin-top:4px;padding:6px 8px;border:1px solid var(--border-input);border-radius:4px;background:var(--bg-input,var(--bg-container));color:var(--text-primary);font-size:13px;';
  let ctrl;
  if (f.type === 'volume-select') {
    // 底层卷下拉：候选来自 vols，过滤掉封装卷（除非 allow_wrapper）。
    const base = vols.filter(function (v) {
      return f.allow_wrapper || !v || (v.category || '') !== 'wrapper';
    });
    ctrl = '<select name="' + key + '"' + reqAttr + ' style="' + inputStyle + '">';
    ctrl += '<option value="">（选择底层卷）</option>';
    base.forEach(function (v) {
      if (!v || v.name == null) return;
      const nm = appRender.escHtml(String(v.name));
      ctrl += '<option value="' + nm + '">' + nm + '</option>';
    });
    ctrl += '</select>';
    // 嵌套封装：底层卷 + 「新空子目录」→ 提交时拼成 `<卷>/<子目录>`（互斥占用/须不存在由
    // 服务端校验，前端仅回显 409 错误文案）。子目录留空 = 传统整卷语义（仅 local+root 装配）。
    ctrl += '<input type="text" name="' + key + '_subdir" placeholder="嵌套子目录（可选：底层卷新空子目录）"' +
      ' style="margin-top:4px;' + inputStyle + '">';
  } else if (f.type === 'enum') {
    ctrl = '<select name="' + key + '"' + reqAttr + ' style="' + inputStyle + '">';
    (f.options || []).forEach(function (opt) {
      const ov = appRender.escHtml(String(opt == null ? '' : opt));
      ctrl += '<option value="' + ov + '">' + ov + '</option>';
    });
    ctrl += '</select>';
  } else if (f.type === 'bool') {
    ctrl = '<input type="checkbox" name="' + key + '" value="true" style="margin-top:4px;">';
  } else {
    const it = f.type === 'number' ? 'number' : 'text';
    ctrl = '<input type="' + it + '" name="' + key + '"' + reqAttr + ' style="' + inputStyle + '">';
  }
  return fieldWrapHtml(label, star, ctrl);
}

// fieldWrapHtml(labelTxt, star, control) → 单个字段的外层（label + 控件）。
function fieldWrapHtml(labelTxt, star, control) {
  return '<div style="display:flex;flex-direction:column;">' +
    '<label style="font-size:13px;color:var(--text-secondary);">' + appRender.escHtml(labelTxt) +
    (star ? appRender.escHtml(star) : '') + '</label>' + control + '</div>';
}

// volManageListHtml(opts) → 「我的卷」列表表格（名称 / 类型 / category / 占用 / 容量 / 缓存 / 操作-删除）。
// opts.volumes: [{name, type, category, capacity, usage, extra}]。category 缺失时回落 type。
// 「占用」列显示嵌套封装 target（如 `main/videos` = 底层卷 main + 子目录 videos，占用只读）；
// 无 target 显示 `-`。删除按钮 data-delete-volume=<name>（app.js 事件委托；409 → toast「有任务引用」）。
// 「缓存」列显示 extra.cache 的开关/池摘要（格式化唯一实现在 cache-pools.js 的 cacheExtraText）。
function volManageListHtml(opts) {
  const o = opts || {};
  const vols = o.volumes || [];
  if (!Array.isArray(vols) || vols.length === 0) {
    return '<div class="empty-msg">暂无用户卷，选择类型并提交上方表单创建。</div>';
  }
  let h = '<table style="width:100%;border-collapse:collapse;font-size:13px;">';
  h += '<thead><tr style="background:var(--bg-hover);">';
  h += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">卷名</th>';
  h += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">类型</th>';
  h += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">category</th>';
  h += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">占用</th>';
  h += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">容量</th>';
  h += '<th style="padding:6px 8px;text-align:left;border-bottom:1px solid var(--border-color);">缓存</th>';
  h += '<th style="padding:6px 8px;text-align:center;border-bottom:1px solid var(--border-color);">操作</th>';
  h += '</tr></thead><tbody>';
  vols.forEach(function (v) {
    const cat = (v && (v.category || v.type)) || '-';
    const capTxt = v && v.capacity > 0 ? appRender.formatSize(v.capacity) : '不限';
    // 占用：嵌套封装 target（`<底层卷>/<子目录>`）→ 显示占用关系；无 target → '-'
    const occTxt = volOccupiedText(v);
    h += '<tr>';
    h += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-weight:600;">' + appRender.escHtml(v.name) + '</td>';
    h += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-size:12px;color:var(--text-secondary);">' + appRender.escHtml(v.type || '-') + '</td>';
    h += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-size:12px;">' + appRender.escHtml(cat) + '</td>';
    h += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-size:12px;color:var(--text-muted);">' + appRender.escHtml(occTxt) + '</td>';
    h += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);">' + capTxt + '</td>';
    h += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);font-size:12px;color:var(--text-muted);">' +
      appRender.escHtml(cacheSummaryText(v)) + '</td>';
    h += '<td style="padding:6px 8px;border-bottom:1px solid var(--border-color);text-align:center;">' +
      '<button type="button" class="btn btn-sm btn-danger" data-delete-volume="' + appRender.escHtml(v.name) + '" style="padding:2px 8px;font-size:12px;">删除</button></td>';
    h += '</tr>';
  });
  h += '</tbody></table>';
  return h;
}

// cacheSummaryText(v) → 「缓存」列文案：extra.cache 的开关/池摘要（无声明 → '-'）。
// 格式化**唯一实现**在 cache-pools.js（cacheExtraText）；解析只认全局 `cachePools`
// （本文件末尾同样在 CJS 下 require 一次发布它）——不重复实现同一语义。
function cacheSummaryText(v) {
  var fn = typeof cachePools !== 'undefined' && cachePools ? cachePools.cacheExtraText : null;
  if (!fn) return '-';
  return fn(v && v.extra);
}

// volOccupiedText(v) → 卷的占用显示文案：extra.target 为嵌套封装形态（`<卷>/<子目录>`，含
// `/`）→ 返回 `底层 <卷>/<子目录>`（该底层卷子目录被本卷封装占用、只读）；非嵌套/无 target
// → 空串（显示 '-'）。纯函数可 node --test。
function volOccupiedText(v) {
  if (!v || !v.extra || typeof v.extra.target !== 'string') return '';
  const t = String(v.extra.target).trim();
  if (!t) return '';
  if (t.indexOf('/') >= 0) return '底层 ' + t;
  return t;
}

if (typeof module !== 'undefined' && module.exports) {
  // CJS/Node：先发布 cache-pools.js 的全局 cachePools（唯一发布点），cacheSummaryText 只读它。
  require('./cache-pools.js');
  module.exports = {
    volManageFormHtml: volManageFormHtml,
    volManageListHtml: volManageListHtml,
    volOccupiedText: volOccupiedText,
    cacheSummaryText: cacheSummaryText,
    composeNestedTarget: composeNestedTarget,
    composeCapacityText: composeCapacityText,
    capacityInputHtml: capacityInputHtml,
    formFieldHtml: formFieldHtml,
  };
}

// composeNestedTarget(vol, subdir) → 嵌套封装 target 拼装：`<卷>/<子目录>`。
// 子目录为空 → 返回卷名（传统整卷语义）；卷名为空 → 空串（先选底层卷）。
// 前端纯函数（node --test 覆盖；提交时把 volume-select 值与其子目录输入合并）。
function composeNestedTarget(vol, subdir) {
  const v = String(vol == null ? '' : vol).trim();
  const s = String(subdir == null ? '' : subdir).trim();
  if (!s) return v;
  if (!v) return '';
  return v + '/' + s;
}

// composeCapacityText(numText, unit) → 容量文本拼装：数字 + 单位 → `100GiB`（提交给
// parseSizeText 解析；纯数字 + 空单位 → 原数字 = 字节）。数字为空 → 空串（容量留空不限）。
// 输入已带单位/非纯数字（如 `100GiB`/`10_000`）→ 忽略下拉原样透传（parseSizeText 支持既有
// 形态，且不得覆盖用户手写的单位）。纯函数，node --test 覆盖。
const _CAP_NUM_RE = /^\d+(\.\d+)?$/;
function composeCapacityText(numText, unit) {
  const t = String(numText == null ? '' : numText).trim();
  const u = String(unit == null ? '' : unit).trim();
  if (!t) return '';
  if (!u) return t;
  if (!_CAP_NUM_RE.test(t)) return t;
  return t + u;
}