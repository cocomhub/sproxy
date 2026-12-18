// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// cloud-tasks.js —— 「云端下载任务」浏览器侧装配（DOM/网络）。
//
// 纯函数层（ct* 文本/渲染纯函数与常量）已抽到 `cloud-tasks-format.js`（2026-12-18）：
// 本文件只保留浏览器侧交互（showCloudTasks 及拉取/渲染/事件装配）。
// 纯函数在浏览器侧是全局 window.ctXxx（由 cloud-tasks-format.js 以顶层声明提供）；
// 加载顺序：cloud-tasks-format.js 必须早于本文件（见 v2/index.html）。

'use strict';

// ---- 浏览器侧交互（仅浏览器执行；node --test 下无 document，自动跳过） ----
if (typeof document !== 'undefined' && typeof window !== 'undefined') {
  // ctLoadAudit/ctSaveAudit 从 sessionStorage 读写操作记录（浏览器不可用/存储异常时静默）。
  function ctLoadAudit() {
    try {
      const raw = sessionStorage.getItem(CT_AUDIT_KEY);
      const parsed = raw ? JSON.parse(raw) : [];
      return Array.isArray(parsed) ? parsed : [];
    } catch (e) { return []; }
  }
  function ctSaveAudit(log) {
    try { sessionStorage.setItem(CT_AUDIT_KEY, JSON.stringify(log)); } catch (e) { /* 配额/隐私模式忽略 */ }
  }
  // ctRecord 记录一条操作（供重试/取消/导入/批量共用）。
  function ctRecord(action, target, result, detail) {
    const log = ctAppendAudit(ctLoadAudit(), { action: action, target: target, result: result, detail: detail });
    ctSaveAudit(log);
    return log;
  }
  // setCtMsg 记录操作结果消息（重渲染后仍显示：写入 __ctMsg，渲染时回填）。
  function setCtMsg(text) {
    window.__ctMsg = text || '';
    const el = document.getElementById('ct-msg');
    if (el) el.textContent = window.__ctMsg;
  }
  // ctFetchTasks 拉取任务列表（服务端 GET /api/cloud/tasks）。
  async function ctFetchTasks() {
    const res = await window.sclientTransport.coreRequest('GET', '/api/cloud/tasks', {});
    const data = window.sclientUtil.decodeJSON(res.body);
    return Array.isArray(data) ? data : (data.tasks || []);
  }

  // ctPruneOpenDetails 清掉不在当前列表里的展开状态（任务被过滤/删除后不留幽灵）。
  function ctPruneOpenDetails(tasks) {
    const open = ctOpenDetails();
    const alive = {};
    (Array.isArray(tasks) ? tasks : []).forEach(function (t) { if (t && t.id) alive[t.id] = true; });
    Object.keys(open).forEach(function (id) { if (!alive[id]) delete open[id]; });
  }

  // ctFillDetailSlots 填充**所有已展开**详情行的异步槽（矩阵 + 速率曲线/ETA/时间轴）。
  // 刷新后展开行由状态重建，槽位需要重新填充，否则一直停在「加载中…」。
  function ctFillDetailSlots(panel) {
    // 按钮文案与展开状态保持一致（刷新后行由状态重建，按钮必须同步成「收起」）。
    const open = ctOpenDetails();
    panel.querySelectorAll('.ct-detail-btn').forEach(function (b) {
      const on = !!open[b.getAttribute('data-id')];
      b.textContent = on ? '收起' : '详情';
      b.setAttribute('aria-expanded', on ? 'true' : 'false');
    });
    panel.querySelectorAll('.ct-detail[data-detail-for]').forEach(function (row) {
      const id = row.getAttribute('data-detail-for');
      const t = (window.__ctLastTasks || []).filter(function (x) { return x && x.id === id; })[0];
      const slot = row.querySelector('.ct-matrix-slot[data-id="' + id + '"]');
      if (slot && t) slot.innerHTML = ctBlockMatrixHtml(t.chunks);
      void ctFillSparkline(row, id);
    });
  }

  // ctFillSparkline 异步拉取任务进度采样并填充展开行的速率曲线（用户 2026-11-26）。
  // 失败不打断面板（只在该槽位给出原因），避免"看不到曲线"演变成"整页报错"。
  async function ctFillSparkline(panel, id) {
    const slot = panel.querySelector('.ct-spark-slot[data-id="' + id + '"]');
    if (!slot) return;
    try {
      const res = await window.sclientTransport.coreRequest(
        'GET', '/api/cloud/tasks/' + encodeURIComponent(id) + '/progress', {});
      const data = window.sclientUtil.decodeJSON(res.body);
      const samples = (data && data.samples) || [];
      const svg = ctSparklineSvg(samples, 220, 40);
      slot.innerHTML = svg || '<span style="color:var(--text-muted);">暂无采样（任务尚未产生进度）</span>';
      const eta = panel.querySelector('.ct-eta-slot[data-id="' + id + '"]');
      if (eta) {
        const t = (window.__ctLastTasks || []).filter(function (x) { return x && x.id === id; })[0] || {};
        eta.textContent = ctEtaText(ctEtaSeconds(samples, t.total_size, t.downloaded));
      }
      const tl = panel.querySelector('.ct-timeline-slot[data-id="' + id + '"]');
      if (tl) tl.innerHTML = ctStageTimelineHtml(samples) || '-';
    } catch (e) {
      slot.innerHTML = '<span style="color:#c0392b;">进度加载失败：' + ctEsc(e.message) + '</span>';
    }
  }

  // showCloudTasks 渲染面板并绑定操作（重试/取消/刷新/自动刷新）。
  // 为什么需要（2026-11-21）：失败任务此前只能靠 CLI 排查；面板让"看+操作"在一处完成。
  window.showCloudTasks = async function showCloudTasks() {
    const panel = document.getElementById('cloud-tasks-panel');
    if (!panel) return;
    const failedOnly = document.getElementById('ct-failed-only');
    const autoEl = document.getElementById('ct-auto');
    // 过滤状态以模块状态为**唯一真源**（2026-11-22）：卡片跳转会预置过滤，
    // 若仍从 DOM 读，则首次渲染覆盖预置值（实测 failedOnly 丢失）。
    const st = window.__ctFilterState || (window.__ctFilterState =
      { failedOnly: false, volume: '', query: '', cls: '' });
    const filters = {
      failedOnly: !!st.failedOnly,
      minSizeMB: st.minSizeMB || 0,
      sort: st.sort || 'updated',
      sortDir: st.sortDir || 'desc',
      volume: st.volume || '',
      query: st.query || '',
      cls: st.cls || '',
    };
    let tasks = [];
    try {
      tasks = await ctFetchTasks();
    } catch (e) {
    panel.innerHTML = '<div style="color:#c0392b;font-size:13px;">加载失败：' + ctEsc(e.message) + '</div>';
      return;
    }
    window.__ctLastTasks = tasks; // 详情行展开需要完整任务对象（纯渲染用）
    panel.innerHTML =
      '<div style="display:flex;gap:12px;align-items:center;margin-bottom:8px;font-size:13px;">' +
      '<label><input type="checkbox" id="ct-failed-only"' + (filters.failedOnly ? ' checked' : '') + '> 只看失败/取消</label>' +
      '<label>卷 <select id="ct-volume"><option value="">全部</option>' +
      ctVolumes(tasks).map(function (v) {
        return '<option value="' + ctEsc(v) + '"' + (filters.volume === v ? ' selected' : '') + '>' + ctEsc(v) + '</option>';
      }).join('') + '</select></label>' +
      '<label>失败类别 <select id="ct-class"><option value="">全部</option>' +
      ['source_unreachable', 'throttled', 'content_mismatch', 'target_conflict', 'disk_full', 'auth', 'unknown']
        .map(function (c) {
          return '<option value="' + c + '"' + (filters.cls === c ? ' selected' : '') + '>' + ctClassInfo(c).label + '</option>';
        }).join('') + '</select></label>' +
      '<label>关键字 <input id="ct-query" type="search" placeholder="文件名/转存路径" value="' + ctEsc(filters.query || '') + '" style="width:180px;"></label>' +
      '<label><input type="checkbox" id="ct-auto"> 自动刷新(5s)</label>' +
      '<button id="ct-refresh">刷新</button>' +
      '<label>≥ <input id="ct-minsize" type="number" min="0" step="100" placeholder="MiB" value="' +
      (filters.minSizeMB ? filters.minSizeMB : '') + '" style="width:80px;"> MiB</label>' +
      '<label>排序 <select id="ct-sort">' +
      [['updated', '更新时间'], ['status', '状态'], ['name', '文件名'], ['size', '体积']]
        .map(function (o) {
          return '<option value="' + o[0] + '"' + (filters.sort === o[0] ? ' selected' : '') + '>' + o[1] + '</option>';
        }).join('') + '</select></label>' +
      '<label><select id="ct-sort-dir">' +
      [['desc', '降序'], ['asc', '升序']].map(function (o) {
        return '<option value="' + o[0] + '"' + (filters.sortDir === o[0] ? ' selected' : '') + '>' + o[1] + '</option>';
      }).join('') + '</select></label>' +
      '<button id="ct-export">导出TSV</button>' +
      '<label style="cursor:pointer;">导入TSV重试<input id="ct-import" type="file" accept=".tsv,text/tab-separated-values" style="display:none;"></label>' +
      '</div>' + (function renderPaged() {
        // 分页在**过滤之后**做（过滤是客户端全量语义，服务端未提供卷/类别过滤）。
        const filtered = ctSortTasks(ctFilterTasks(tasks, filters), filters.sort, filters.sortDir);
        const limit = 100;
        const [start, end] = ctPageRange(window.__ctOffset || 0, limit, filtered.length);
        window.__ctOffset = start;
        return ctSummaryHtml(tasks) + ctGroupByVolumeHtml(tasks) + ctTableHtml(filtered.slice(start, end), ctOpenDetails()) +
          ctPagerHtml(filtered.length, start, limit) + ctAuditHtml(ctLoadAudit(), 8);
      })();

    // 事件绑定（每次重渲染后重绑；控件是面板内新建的）。
    const importEl = document.getElementById('ct-import');
    if (importEl) importEl.addEventListener('change', function () {
      const f = importEl.files && importEl.files[0];
      if (!f) return;
      const reader = new FileReader();
      reader.onload = async function () {
        const parsed = ctParseTSV(String(reader.result || ''));
        const payloads = ctImportRetryPayloads(parsed.rows);
        const msg = document.getElementById('ct-msg');
        if (!payloads.length) {
          setCtMsg('导入文件中没有可重试的任务（已跳过 ' + parsed.skipped + ' 行）');
          return;
        }
        let ok = 0, failed = 0;
        for (const pl of payloads) {
          try {
            await window.sclientTransport.coreRequest('POST', '/api/cloud/tasks/retry', {
              bodyBytes: new TextEncoder().encode(JSON.stringify(pl)),
              headers: { 'Content-Type': 'application/json' },
            });
            ok++;
          } catch (e) { failed++; }
        }
        ctRecord('导入重试', ok + ' 个', failed ? 'failed' : 'ok', '跳过 ' + parsed.skipped + ' 行');
        setCtMsg('导入重试：提交 ' + ok + ' 个，失败 ' + failed + ' 个，跳过 ' + parsed.skipped + ' 行');
        await window.showCloudTasks();
      };
      reader.readAsText(f);
    });
    const exportBtn = document.getElementById('ct-export');
    if (exportBtn) exportBtn.addEventListener('click', function () {
      // 导出**当前过滤结果**（与用户所见一致），便于复跑或贴工单。
      const list = ctFilterTasks(tasks, filters);
      const blob = new Blob([ctExportTSV(list)], { type: 'text/tab-separated-values' });
      const a = document.createElement('a');
      a.href = URL.createObjectURL(blob);
      a.download = 'cloud-tasks.tsv';
      a.click();
      setTimeout(function () { URL.revokeObjectURL(a.href); }, 1000);
    });
    const refreshBtn = document.getElementById('ct-refresh');
    if (refreshBtn) refreshBtn.addEventListener('click', function () { void window.showCloudTasks(); });
    // 展开详情：清理幽灵状态并**重新填充**已展开行的异步槽（刷新后行由状态重建）。
    ctPruneOpenDetails(tasks);
    ctFillDetailSlots(panel);
    // 操作结果消息回填（必须在 innerHTML 渲染**之后**，否则 #ct-msg 还不存在）。
    if (window.__ctMsg) setCtMsg(window.__ctMsg);
    const minSizeEl = document.getElementById('ct-minsize');
    if (minSizeEl) minSizeEl.addEventListener('change', function () {
      st.minSizeMB = Number(minSizeEl.value) || 0; window.__ctOffset = 0; void window.showCloudTasks();
    });
    panel.querySelectorAll('.ct-vol-chip').forEach(function (chip) {
      chip.addEventListener('click', function () {
        st.volume = chip.getAttribute('data-volume');
        window.__ctOffset = 0;
        if (typeof window.syncCloudFiltersHash === 'function') window.syncCloudFiltersHash();
        void window.showCloudTasks();
      });
    });

    panel.querySelectorAll('.ct-class-chip').forEach(function (chip) {
      chip.addEventListener('click', async function () {
        const cls = chip.getAttribute('data-class');
        const payloads = ctClassRetryPayloads(tasks, cls);
        if (!payloads.length) { setCtMsg('该类别的任务均不可重试'); return; }
        let ok = 0, failed = 0;
        for (const pl of payloads) {
          try {
            await window.sclientTransport.coreRequest('POST', '/api/cloud/tasks/retry', {
              bodyBytes: new TextEncoder().encode(JSON.stringify(pl)),
              headers: { 'Content-Type': 'application/json' },
            });
            ok++;
          } catch (e) { failed++; }
        }
        ctRecord('按类别重试', ctClassInfo(cls).label, failed ? 'failed' : 'ok', ok + ' 个');
        setCtMsg('按类别重试（' + ctClassInfo(cls).label + '）：提交 ' + ok + ' 个，失败 ' + failed + ' 个');
        await window.showCloudTasks();
      });
    });

    const sortSel = document.getElementById('ct-sort');
    if (sortSel) sortSel.addEventListener('change', function () { st.sort = sortSel.value; void window.showCloudTasks(); });
    const sortDirSel = document.getElementById('ct-sort-dir');
    if (sortDirSel) sortDirSel.addEventListener('change', function () { st.sortDir = sortDirSel.value; void window.showCloudTasks(); });
    const syncHash = function () {
      if (typeof window.syncCloudFiltersHash === 'function') window.syncCloudFiltersHash();
    };
    const offsetReset = function () { window.__ctOffset = 0; syncHash(); };
    const prevBtn = document.getElementById('ct-prev');
    if (prevBtn) prevBtn.addEventListener('click', function () {
      window.__ctOffset = Math.max(0, (window.__ctOffset || 0) - 100);
      void window.showCloudTasks();
    });
    const nextBtn = document.getElementById('ct-next');
    if (nextBtn) nextBtn.addEventListener('click', function () {
      window.__ctOffset = (window.__ctOffset || 0) + 100;
      void window.showCloudTasks();
    });
    const clsSel = document.getElementById('ct-class');
    if (clsSel) clsSel.addEventListener('change', function () { void window.showCloudTasks(); });
    const volSel = document.getElementById('ct-volume');
    if (volSel) volSel.addEventListener('change', function () { void window.showCloudTasks(); });
    const qInput = document.getElementById('ct-query');
    if (qInput) {
      qInput.addEventListener('keydown', function (e) {
        if (e.key === 'Enter') { st.query = qInput.value; offsetReset(); void window.showCloudTasks(); }
      });
      qInput.addEventListener('change', function () { st.query = qInput.value; offsetReset(); void window.showCloudTasks(); });
    }
    panel.querySelectorAll('.ct-copy').forEach(function (btn) {
      btn.addEventListener('click', async function () {
        const id = btn.getAttribute('data-id');
        const t = (window.__ctLastTasks || []).filter(function (x) { return x && x.id === id; })[0];
        try {
          await navigator.clipboard.writeText(ctCopyText(t));
          btn.textContent = '已复制';
          setTimeout(function () { btn.textContent = '复制ID'; }, 1200);
        } catch (e) {
          alert('复制失败：' + e.message);
        }
      });
    });

    const fOnly = document.getElementById('ct-failed-only');
    if (fOnly) fOnly.addEventListener('change', function () {
      st.failedOnly = !!fOnly.checked; window.__ctOffset = 0; syncHash(); void window.showCloudTasks();
    });

    // 失败任务动作：下拉选动作 → 执行 → POST /api/cloud/tasks/{id}/actions → 刷新面板。
    panel.querySelectorAll('.ct-action-apply').forEach(function (btn) {
      btn.addEventListener('click', async function () {
        const id = btn.getAttribute('data-id');
        const sel = panel.querySelector('.ct-action-select[data-id="' + id + '"]');
        const action = sel ? sel.value : '';
        if (!action) { setCtMsg('请选择动作'); return; }
        const t = (window.__ctLastTasks || []).filter(function (x) { return x && x.id === id; })[0];
        if (ctActionDisabled(ctActionsFor(t), action)) {
          setCtMsg('该动作当前不可用（' + (sel && sel.selectedOptions && sel.selectedOptions[0]
            ? sel.selectedOptions[0].textContent : action) + '）');
          return;
        }
        if (CT_DESTRUCTIVE_ACTIONS.indexOf(action) >= 0) {
          const NL = String.fromCharCode(10);
          const msg = '「覆盖转存」会覆盖目标位置已存在的文件（无备份、不可撤销）。' + NL + NL +
            '任务：' + ((t && (t.filename || t.id)) || id) + NL + NL + '确定继续？';
          if (!window.confirm(msg)) { setCtMsg('已取消（覆盖写入需显式确认）'); return; }
        }
        const payload = { action: action };
        if (ctActionNeedsURL(ctActionsFor(t), action)) {
          const input = window.prompt('请输入新的源 URL（retry_from_url）：', '');
          if (!input) { setCtMsg('已取消（未提供 URL）'); return; }
          payload.url = input.trim();
        }
        btn.disabled = true;
        try {
          await window.sclientTransport.coreRequest('POST',
            '/api/cloud/tasks/' + encodeURIComponent(id) + '/actions',
            { bodyBytes: new TextEncoder().encode(JSON.stringify(payload)) });
          ctRecord('动作:' + action, id, 'ok', '');
          setCtMsg('已提交动作：' + action);
          await window.showCloudTasks();
        } catch (e) {
          ctRecord('动作:' + action, id, 'failed', e.message);
          setCtMsg('动作失败：' + e.message);
          btn.disabled = false;
        }
      });
    });

    // 批量动作：对勾选的失败任务串行执行同一动作（服务端逐项结果）。
    const batchActionBtn = document.getElementById('ct-batch-apply');
    if (batchActionBtn) batchActionBtn.addEventListener('click', async function () {
      const ids = Array.prototype.slice.call(panel.querySelectorAll('.ct-pick:checked'))
        .map(function (cb) { return cb.getAttribute('data-id'); });
      if (!ids.length) { setCtMsg('请先勾选失败任务'); return; }
      const sel = document.getElementById('ct-batch-action');
      const action = sel ? sel.value : '';
      if (!action) { setCtMsg('请选择批量动作'); return; }
      batchActionBtn.disabled = true;
      try {
        const res = await window.sclientTransport.coreRequest('POST', '/api/cloud/tasks/actions/batch',
          { bodyBytes: new TextEncoder().encode(JSON.stringify({ action: action, ids: ids })) });
        const data = window.sclientUtil.decodeJSON(res.body) || {};
        ctRecord('批量动作:' + action, ids.join(','), data.failed ? 'partial' : 'ok',
          '成功 ' + (data.succeeded || 0) + '，失败 ' + (data.failed || 0));
        setCtMsg('批量动作 ' + action + '：成功 ' + (data.succeeded || 0) + '，失败 ' + (data.failed || 0));
        await window.showCloudTasks();
      } catch (e) {
        ctRecord('批量动作:' + action, ids.join(','), 'failed', e.message);
        setCtMsg('批量动作失败：' + e.message);
        batchActionBtn.disabled = false;
      }
    });

    // 下拉切换时同步「执行」按钮可用性（禁用动作不得可点）。
    panel.querySelectorAll('.ct-action-select').forEach(function (sel) {
      sel.addEventListener('change', function () {
        const id = sel.getAttribute('data-id');
        const t = (window.__ctLastTasks || []).filter(function (x) { return x && x.id === id; })[0];
        const btn = panel.querySelector('.ct-action-apply[data-id="' + id + '"]');
        if (btn) btn.disabled = ctActionDisabled(ctActionsFor(t), sel.value);
      });
    });

    // 详情展开/收起：**状态驱动**（window.__ctOpenDetails）+ DOM 同步。
    // 旧实现只在点击时插/删 DOM，且按钮文案不变：刷新后（自动刷新 5s）用户看到详情"一直在"、
    // 也分不清是开还是关。现在收起必须同时清状态、删行、把按钮文案改回「详情」。
    panel.querySelectorAll('.ct-detail-btn').forEach(function (btn) {
      btn.addEventListener('click', function () {
        const id = btn.getAttribute('data-id');
        const open = ctOpenDetails();
        const exists = panel.querySelector('.ct-detail[data-detail-for="' + id + '"]');
        if (open[id] || exists) {
          delete open[id];
          if (exists) exists.remove();
        } else {
          const row = btn.closest('tr');
          const t = (window.__ctLastTasks || []).filter(function (x) { return x && x.id === id; })[0];
          if (!row || !t) return;
          open[id] = true;
          row.insertAdjacentHTML('afterend', ctDetailHtml(t));
          const slot = panel.querySelector('.ct-matrix-slot[data-id="' + id + '"]');
          if (slot) slot.innerHTML = ctBlockMatrixHtml(t.chunks);
          void ctFillSparkline(panel, id);
        }
        // 同步**所有**同 id 按钮的文案/可访问性（列表里可能有多处入口）。
        panel.querySelectorAll('.ct-detail-btn[data-id="' + id + '"]').forEach(function (b) {
          const on = !!ctOpenDetails()[id];
          b.textContent = on ? '收起' : '详情';
          b.setAttribute('aria-expanded', on ? 'true' : 'false');
        });
      });
    });

    // 全选失败任务（勾选所有可重试行）。
    const pickAll = document.getElementById('ct-pick-all');
    if (pickAll) {
      pickAll.addEventListener('change', function () {
        panel.querySelectorAll('.ct-pick').forEach(function (cb) { cb.checked = !!pickAll.checked; });
      });
    }

    // 批量重试选中：逐条提交（单条失败不影响其余），完成后刷新并提示。
    const cancelSelBtn = document.getElementById('ct-cancel-selected');
    if (cancelSelBtn) cancelSelBtn.addEventListener('click', async function () {
      const ids = Array.prototype.slice.call(panel.querySelectorAll('.ct-pick:checked'))
        .map(function (cb) { return cb.getAttribute('data-id'); });
      const targets = ctBatchCancelTargets(tasks, ids);
      if (!targets.length) { setCtMsg('选中的任务都不可取消（仅排队中/下载中可取消）'); return; }
      let ok = 0, failed = 0;
      for (const id of targets) {
        try {
          await window.sclientTransport.coreRequest('POST',
            '/api/cloud/tasks/' + encodeURIComponent(id) + '/cancel', {});
          ok++;
        } catch (e) { failed++; }
      }
      ctRecord('批量取消', ok + ' 个', failed ? 'failed' : 'ok', '失败 ' + failed);
      setCtMsg('批量取消：成功 ' + ok + ' 个，失败 ' + failed + ' 个');
      await window.showCloudTasks();
    });

    const batchBtn = document.getElementById('ct-retry-selected');
    if (batchBtn) {
      batchBtn.addEventListener('click', async function () {
        const ids = Array.prototype.slice.call(panel.querySelectorAll('.ct-pick:checked'))
          .map(function (cb) { return cb.getAttribute('data-id'); });
        const msg = document.getElementById('ct-msg');
        if (!ids.length) { if (msg) msg.textContent = '先勾选要重试的任务'; return; }
        setCtMsg('重试中（' + ids.length + '）...');
        let ok = 0, failed = 0;
        for (const payload of ctBatchRetryPayloads(ids)) {
          try {
            await window.sclientTransport.coreRequest('POST', '/api/cloud/tasks/retry', {
              bodyBytes: new TextEncoder().encode(JSON.stringify(payload)),
              headers: { 'Content-Type': 'application/json' },
            });
            ok++;
          } catch (e) { failed++; }
        }
        ctRecord('批量重试', ok + ' 个', failed ? 'failed' : 'ok', '失败 ' + failed);
        setCtMsg('已提交 ' + ok + ' 个，失败 ' + failed + ' 个');
        await window.showCloudTasks();
      });
    }

    panel.querySelectorAll('.ct-retry').forEach(function (btn) {
      btn.addEventListener('click', async function () {
        const id = btn.getAttribute('data-id');
        try {
          await window.sclientTransport.coreRequest('POST', '/api/cloud/tasks/retry', {
            bodyBytes: new TextEncoder().encode(JSON.stringify(ctRetryPayload(id, true))),
            headers: { 'Content-Type': 'application/json' },
          });
          ctRecord('重试', id, 'ok');
          await window.showCloudTasks();
        } catch (e) {
          ctRecord('重试', id, 'failed', e.message);
          alert('重试失败：' + e.message);
        }
      });
    });
    panel.querySelectorAll('.ct-cancel').forEach(function (btn) {
      btn.addEventListener('click', async function () {
        const id = btn.getAttribute('data-id');
        try {
          await window.sclientTransport.coreRequest('POST',
            '/api/cloud/tasks/' + encodeURIComponent(id) + '/cancel', {});
          ctRecord('取消', id, 'ok');
          await window.showCloudTasks();
        } catch (e) {
          ctRecord('取消', id, 'failed', e.message);
          alert('取消失败：' + e.message);
        }
      });
    });

    // 自动刷新：勾选后每 5s 重渲染；离开面板（display:none）自动停，避免后台空转。
    if (autoEl) {
      autoEl.addEventListener('change', function () {
        if (!autoEl.checked) return;
        const timer = setInterval(function () {
          const p = document.getElementById('cloud-tasks-panel');
          if (!p || p.style.display === 'none') { clearInterval(timer); return; }
          void window.showCloudTasks();
        }, 5000);
      });
    }
  };
}
