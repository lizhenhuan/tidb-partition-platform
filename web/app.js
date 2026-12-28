const state = {
  user: null,
  view: 'overview',
  configs: [],
  configTotal: 0,
  configPage: 1,
  configPageSize: 20,
  configSchemas: [],
  configFilter: { schema: '', table: '' },
  plans: [],
  selectedPlanId: null,
  planDetail: null,
  planLogs: [],
  logsTab: 'exec',
  logsType: '',
  precreateSchemas: [],
  precreateSelected: null,
  precreateExpanded: {},
  precreateTables: {},
  precreateTablesLoading: {},
  precreateTablesError: {},
  precreatePlans: [],
  precreateSelectedPlanId: null,
  precreatePlanDetail: null,
  precreatePlanLogs: [],
  precreateTargetDate: '',
};

const STATUS_LABEL = {
  pending_confirm: '待确认',
  dry_run: '试运行',
  executing: '执行中',
  success: '成功',
  partial: '部分成功',
  failed: '失败',
  expired: '已失效',
  cancelled: '已取消',
  canceled: '已取消',
  pending: '待执行',
  noop: '无需处理',
  skipped: '已跳过',
};

const ROLE_LABEL = { admin: '管理员', operator: '运维人员', viewer: '只读用户' };
const TRIGGER_LABEL = { manual: '手动', schedule: '定时' };
const MODE_LABEL = { approve: '人工确认', dry_run: '试运行', auto: '自动执行', manual: '人工' };

function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}
function canOperate() {
  return state.user && ['admin', 'operator'].includes(state.user.role);
}
function badge(status, extra) {
  const cls = status === 'dry_run' && extra === 'log' ? 'dry-run-log' : status;
  return `<span class="badge badge-${esc(cls)}">${esc(STATUS_LABEL[status] || status)}</span>`;
}
function toast(msg, type) {
  const root = document.getElementById('toast-root');
  const el = document.createElement('div');
  el.className = 'toast ' + (type || '');
  el.textContent = msg;
  root.appendChild(el);
  setTimeout(() => { el.style.opacity = '0'; el.style.transition = 'opacity .25s'; setTimeout(() => el.remove(), 300); }, 3200);
}

async function api(path, opts = {}) {
  const res = await fetch(path, {
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json' },
    method: opts.method || 'GET',
    body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
  });
  let data = null;
  try { data = await res.json(); } catch (e) { /* ignore */ }
  if (res.status === 401) {
    if (path !== '/api/login') { state.user = null; showLogin(); }
    throw new Error((data && data.error) || '未登录或登录已过期');
  }
  if (!res.ok) throw new Error((data && data.error) || ('请求失败 ' + res.status));
  return data;
}

/* ---------- modal ---------- */
function showModal(html) {
  const root = document.getElementById('modal-root');
  root.innerHTML = `<div class="modal-overlay" id="modal-overlay">${html}</div>`;
  const overlay = document.getElementById('modal-overlay');
  overlay.addEventListener('mousedown', e => { if (e.target === overlay) closeModal(); });
}
function closeModal() {
  document.getElementById('modal-root').innerHTML = '';
}

/* ---------- auth / shell ---------- */
function showLogin() {
  document.getElementById('app-view').classList.add('hidden');
  document.getElementById('login-view').classList.remove('hidden');
  document.getElementById('login-error').textContent = '';
}
function showApp() {
  document.getElementById('login-view').classList.add('hidden');
  document.getElementById('app-view').classList.remove('hidden');
  document.getElementById('user-info').innerHTML = `<b>${esc(state.user.display_name || state.user.username)}</b>${esc(state.user.username)} · ${esc(ROLE_LABEL[state.user.role] || state.user.role)}`;
  navigate('overview');
}

let navSeq = 0;

function nextPaint() {
  return new Promise(resolve => {
    if (typeof requestAnimationFrame === 'function') {
      requestAnimationFrame(() => requestAnimationFrame(resolve));
    } else {
      setTimeout(resolve, 30);
    }
  });
}

function showPageLoading(label) {
  const el = document.getElementById('page-loading');
  if (!el) return;
  const text = document.getElementById('page-loading-text');
  if (text) text.textContent = label || '加载中…';
  el.classList.remove('hidden');
}

function hidePageLoading(seq) {
  if (seq !== navSeq) return;
  const el = document.getElementById('page-loading');
  if (el) el.classList.add('hidden');
}

async function navigate(view) {
  const prevView = state.view;
  const seq = ++navSeq;
  state.view = view;
  // 从其他页面首次进入配置管理页时，恢复默认的「全部表 + 每页 20 条」；
  // 页内操作（搜索、翻页、保存/启停/删除后的刷新）保持当前筛选与分页条件。
  if (view === 'configs' && prevView !== 'configs') {
    state.configFilter = { schema: '', table: '' };
    state.configPage = 1;
    state.configPageSize = 20;
  }
  document.querySelectorAll('.nav-item').forEach(b => b.classList.toggle('active', b.dataset.view === view));
  const titles = { overview: '总览', configs: '配置管理', plans: '清理计划', precreate: '预创建分区', logs: '执行日志', schedule: '定时任务' };
  const title = titles[view] || view;
  document.getElementById('page-title').textContent = title;
  renderTopActions(view);
  showPageLoading(`正在加载「${title}」…`);
  await nextPaint();
  if (seq !== navSeq) return;
  const fn = { overview: renderOverview, configs: renderConfigs, plans: renderPlans, precreate: renderPrecreate, logs: renderLogs, schedule: renderSchedule }[view];
  try {
    await fn();
  } catch (err) {
    if (seq === navSeq) toast(err.message, 'error');
  } finally {
    hidePageLoading(seq);
  }
}

function renderTopActions(view) {
  const el = document.getElementById('top-actions');
  let html = '<button class="btn" onclick="navigate(state.view)">刷新</button>';
  if (canOperate() && ['overview', 'configs', 'plans'].includes(view)) {
    html += '<button class="btn btn-primary" onclick="generatePlan()">生成清理计划</button>';
  }
  if (canOperate() && view === 'configs') {
    html = '<button class="btn" onclick="navigate(\'configs\')">刷新</button><button class="btn" onclick="openConfigModal()">新增配置</button>' + html;
  }
  el.innerHTML = html;
}

/* ---------- overview ---------- */
async function renderOverview() {
  const o = await api('/api/overview');
  if (state.view !== 'overview') return;
  const box = document.getElementById('content');
  const plansHtml = (o.recent_plans || []).map(p => `
    <tr>
      <td class="mono">${esc(p.plan_no)}</td>
      <td>${badge(p.status)}</td>
      <td>${esc(TRIGGER_LABEL[p.trigger_type] || p.trigger_type)}</td>
      <td>${esc(p.operator || '-')}</td>
      <td class="nowrap">${esc(p.created_at)}</td>
      <td><button class="link-btn" onclick="openPlanById(${p.id})">查看</button></td>
    </tr>`).join('');
  const logsHtml = (o.recent_logs || []).map(l => `
    <tr>
      <td class="nowrap">${esc(l.created_at)}</td>
      <td>${esc(l.table_schema)}.${esc(l.table_name)}</td>
      <td>${badge(l.status, 'log')}</td>
      <td class="mono" style="max-width:420px;word-break:break-all">${esc(l.sql_text)}</td>
      <td class="nowrap">${l.duration_ms} ms</td>
    </tr>`).join('');
  box.innerHTML = `
    <div class="cards">
      <div class="stat-card"><div class="stat-label">保留策略配置</div><div class="stat-value primary">${o.config_count}</div></div>
      <div class="stat-card"><div class="stat-label">已启用配置</div><div class="stat-value success">${o.enabled_count}</div></div>
      <div class="stat-card"><div class="stat-label">待确认计划</div><div class="stat-value warn">${o.pending_plans}</div></div>
      <div class="stat-card"><div class="stat-label">计划总数</div><div class="stat-value">${o.plan_count}</div></div>
    </div>
    <div class="panel">
      <div class="panel-head"><h2>最近清理计划</h2></div>
      <div class="panel-body no-pad table-wrap">
        <table><thead><tr><th>计划编号</th><th>状态</th><th>触发方式</th><th>操作人</th><th>创建时间</th><th>操作</th></tr></thead>
        <tbody>${plansHtml || '<tr><td colspan="6" class="empty">暂无清理计划</td></tr>'}</tbody></table>
      </div>
    </div>
    <div class="panel">
      <div class="panel-head"><h2>最近执行 SQL 日志</h2></div>
      <div class="panel-body no-pad table-wrap">
        <table><thead><tr><th>时间</th><th>目标表</th><th>状态</th><th>SQL</th><th>耗时</th></tr></thead>
        <tbody>${logsHtml || '<tr><td colspan="5" class="empty">暂无执行日志</td></tr>'}</tbody></table>
      </div>
    </div>`;
}

function openPlanById(id) {
  state.selectedPlanId = id;
  navigate('plans');
}

/* ---------- configs ---------- */
async function loadConfigs() {
  const q = new URLSearchParams();
  q.set('page', String(state.configPage));
  q.set('page_size', String(state.configPageSize));
  if (state.configFilter.schema) q.set('schema', state.configFilter.schema);
  if (state.configFilter.table) q.set('table', state.configFilter.table);
  const data = await api('/api/configs?' + q.toString());
  const total = data.total || 0;
  const pages = Math.max(1, Math.ceil(total / state.configPageSize));
  if (state.configPage > pages) {
    // 删除最后一页的最后一条数据后，自动回退到仍有数据的最后一页
    state.configPage = pages;
    return loadConfigs();
  }
  state.configs = data.items || [];
  state.configTotal = total;
  state.configSchemas = data.schemas || [];
}

const CONFIG_PAGE_SIZES = [20, 50, 100, 200];

function configPages(total, pageSize) {
  return Math.max(1, Math.ceil(total / pageSize));
}

function configPageNumbers(page, pages) {
  const nums = [];
  let start = Math.max(1, page - 2);
  let end = Math.min(pages, start + 4);
  start = Math.max(1, end - 4);
  for (let i = start; i <= end; i++) nums.push(i);
  return nums;
}

function applyConfigSearch() {
  const schemaEl = document.getElementById('cfg-schema');
  const tableEl = document.getElementById('cfg-table');
  state.configFilter = {
    schema: schemaEl ? schemaEl.value : '',
    table: tableEl ? tableEl.value.trim() : '',
  };
  state.configPage = 1;
  navigate('configs');
}

function resetConfigSearch() {
  state.configFilter = { schema: '', table: '' };
  state.configPage = 1;
  navigate('configs');
}

function setConfigPageSize(size) {
  const n = parseInt(size, 10);
  state.configPageSize = CONFIG_PAGE_SIZES.includes(n) ? n : 20;
  state.configPage = 1;
  navigate('configs');
}

function goConfigPage(page) {
  const pages = configPages(state.configTotal, state.configPageSize);
  const target = Math.min(Math.max(1, page), pages);
  if (target === state.configPage) return;
  state.configPage = target;
  navigate('configs');
}

function intervalLabel(v) {
  return ({ auto: '自动识别', day: '日', week: '周', month: '月', year: '年' })[v] || v;
}
function planTypeLabel(t) {
  return t === 'precreate' ? '预创建' : '清理';
}

async function renderConfigs() {
  await loadConfigs();
  if (state.view !== 'configs') return;
  const box = document.getElementById('content');
  const op = canOperate();
  const total = state.configTotal;
  const page = state.configPage;
  const pages = configPages(total, state.configPageSize);
  const hasFilter = !!(state.configFilter.schema || state.configFilter.table);
  const schemaOptions = state.configSchemas.slice();
  if (state.configFilter.schema && !schemaOptions.includes(state.configFilter.schema)) {
    schemaOptions.unshift(state.configFilter.schema);
  }
  const rows = state.configs.map(c => `
    <tr>
      <td>${c.id}</td>
      <td class="mono">${esc(c.table_schema)}</td>
      <td class="mono">${esc(c.table_name)}</td>
      <td><b>${c.partition_retention_days}</b> 天</td>
      <td>${esc(c.time_kind)}</td>
      <td>${c.max_drop_per_run}</td>
      <td>
        <label class="switch" title="${c.enabled ? '已启用' : '已停用'}">
          <input type="checkbox" ${c.enabled ? 'checked' : ''} ${op ? '' : 'disabled'} onchange="toggleConfig(${c.id})" />
          <span class="slider"></span>
        </label>
      </td>
      <td>${esc(c.remark || '-')}</td>
      <td class="nowrap muted">${esc(c.updated_by || '-')}<br/>${esc(c.updated_at || '')}</td>
      <td class="nowrap">
        ${op ? `<button class="link-btn" onclick="openConfigModal(${c.id})">编辑</button><button class="link-btn danger" onclick="askDeleteConfig(${c.id})">删除</button>` : '<span class="muted">只读</span>'}
      </td>
    </tr>`).join('');
  const emptyText = hasFilter
    ? '没有符合条件的配置，请调整数据库或表名后重试'
    : '暂无配置，请点击右上角「新增配置」';
  const startNo = total === 0 ? 0 : (page - 1) * state.configPageSize + 1;
  const endNo = Math.min(total, page * state.configPageSize);
  const pageSizeOptions = CONFIG_PAGE_SIZES.map(n =>
    `<option value="${n}" ${state.configPageSize === n ? 'selected' : ''}>${n} 条/页</option>`).join('');
  const pageNums = configPageNumbers(page, pages).map(n =>
    `<button class="btn btn-sm ${n === page ? 'btn-primary' : ''}" onclick="goConfigPage(${n})">${n}</button>`).join('');
  box.innerHTML = `
    <div class="banner banner-info">配置表存储于 <span class="mono">partition_admin.partition_retention_config</span>，仅用于过期分区清理。分区过期判定：分区上界 ≤ 当前时间 − 保留天数（整个分区数据都已过期才删除），MAXVALUE 分区永不删除。分区预创建已拆分至独立「预创建分区」页面，由人工选择数据库和目标日期后生成计划并确认执行。</div>
    <div class="panel">
      <div class="panel-head"><h2>保留策略配置表</h2><span class="muted">共 ${total} 条${hasFilter ? '（已筛选）' : ''}</span></div>
      <div class="filter-bar">
        <label class="filter-item">数据库
          <select id="cfg-schema">
            <option value="">全部数据库</option>
            ${schemaOptions.map(s => `<option value="${esc(s)}" ${state.configFilter.schema === s ? 'selected' : ''}>${esc(s)}</option>`).join('')}
          </select>
        </label>
        <label class="filter-item filter-grow">表名
          <input id="cfg-table" value="${esc(state.configFilter.table)}" placeholder="输入表名搜索（不区分大小写，留空表示全部）" onkeydown="if (event.key === 'Enter') { event.preventDefault(); applyConfigSearch(); }" />
        </label>
        <button class="btn btn-primary" onclick="applyConfigSearch()">搜索</button>
        <button class="btn" onclick="resetConfigSearch()">重置</button>
      </div>
      <div class="panel-body no-pad table-wrap">
        <table>
          <thead><tr><th>ID</th><th>数据库</th><th>表名</th><th>保留天数</th><th>时间类型</th><th>单次上限</th><th>启用</th><th>备注</th><th>更新</th><th>操作</th></tr></thead>
          <tbody>${rows || `<tr><td colspan="10" class="empty">${emptyText}</td></tr>`}</tbody>
        </table>
      </div>
      <div class="pager">
        <div class="pager-info muted">共 <b>${total}</b> 条${total > 0 ? `，当前显示第 ${startNo}~${endNo} 条` : ''}，第 ${page} / ${pages} 页</div>
        <div class="pager-controls">
          <select class="pager-size" onchange="setConfigPageSize(this.value)" title="每页条数">${pageSizeOptions}</select>
          <button class="btn btn-sm" ${page <= 1 ? 'disabled' : ''} onclick="goConfigPage(${page - 1})">上一页</button>
          ${pageNums}
          <button class="btn btn-sm" ${page >= pages ? 'disabled' : ''} onclick="goConfigPage(${page + 1})">下一页</button>
        </div>
      </div>
    </div>`;
}

function openConfigModal(id) {
  const c = id ? state.configs.find(x => x.id === id) : null;
  const kinds = [
    ['auto', 'auto（自动识别）'], ['datetime', 'datetime（日期/时间列）'], ['epoch_seconds', 'epoch_seconds（秒级时间戳）'],
    ['epoch_millis', 'epoch_millis（毫秒时间戳）'], ['yyyymmdd', 'yyyymmdd（YYYYMMDD 整数）'], ['to_days', 'to_days（TO_DAYS 表达式）'],
  ];
  showModal(`
    <div class="modal">
      <div class="modal-head"><h3>${c ? '编辑保留策略' : '新增保留策略'}</h3><button class="modal-close" onclick="closeModal()">&times;</button></div>
      <div class="modal-body">
        <form id="config-form">
          <div class="field-row">
            <label class="field">数据库（schema）<input id="c-schema" value="${c ? esc(c.table_schema) : ''}" placeholder="db1" /></label>
            <label class="field">表名<input id="c-table" value="${c ? esc(c.table_name) : ''}" placeholder="t1" /></label>
          </div>
          <div class="field-row">
            <label class="field">保留天数<input id="c-days" type="number" min="1" value="${c ? c.partition_retention_days : 180}" /></label>
            <label class="field">单次最多删除分区数<input id="c-max" type="number" min="1" value="${c ? c.max_drop_per_run : 100}" /></label>
          </div>
          <label class="field">时间类型（time_kind）
            <select id="c-kind">${kinds.map(([v, l]) => `<option value="${v}" ${c && c.time_kind === v ? 'selected' : ''}>${l}</option>`).join('')}</select>
            <div class="help-text">RANGE COLUMNS 时间列通常为 auto；分区边界为整数时如自动识别失败请指定时间语义。</div>
          </label>
          <div class="help-text">此处仅配置过期分区清理策略。分区预创建请在独立「预创建分区」页面操作，无需逐表配置。</div>
          <label class="field">备注<input id="c-remark" value="${c ? esc(c.remark || '') : ''}" placeholder="可填写业务说明" /></label>
          <label class="checkbox-line"><input id="c-enabled" type="checkbox" ${!c || c.enabled ? 'checked' : ''} /> 启用该清理策略</label>
        </form>
        <div id="config-form-error" class="error-text"></div>
      </div>
      <div class="modal-foot">
        <button class="btn" onclick="closeModal()">取消</button>
        <button class="btn btn-primary" id="config-save-btn" onclick="submitConfig(${id || 0})">保存</button>
      </div>
    </div>`);
}

async function submitConfig(id) {
  const errEl = document.getElementById('config-form-error');
  errEl.textContent = '';
  const body = {
    table_schema: document.getElementById('c-schema').value.trim(),
    table_name: document.getElementById('c-table').value.trim(),
    partition_retention_days: parseInt(document.getElementById('c-days').value, 10),
    time_kind: document.getElementById('c-kind').value,
    max_drop_per_run: parseInt(document.getElementById('c-max').value, 10),
    remark: document.getElementById('c-remark').value.trim(),
    enabled: document.getElementById('c-enabled').checked,
  };
  if (!body.table_schema || !body.table_name) { errEl.textContent = '请填写数据库和表名'; return; }
  if (!body.partition_retention_days || body.partition_retention_days < 1) { errEl.textContent = '保留天数必须大于 0'; return; }
  const btn = document.getElementById('config-save-btn');
  btn.disabled = true; btn.textContent = '保存中...';
  try {
    if (id) await api('/api/configs/' + id, { method: 'PUT', body });
    else await api('/api/configs', { method: 'POST', body });
    closeModal(); toast('配置已保存', 'success'); navigate('configs');
  } catch (e) {
    errEl.textContent = e.message;
    btn.disabled = false; btn.textContent = '保存';
  }
}

async function toggleConfig(id) {
  try {
    const c = await api('/api/configs/' + id + '/toggle', { method: 'POST' });
    toast(`${c.table_schema}.${c.table_name} 已${c.enabled ? '启用' : '停用'}`, 'success');
  } catch (e) { toast(e.message, 'error'); }
  navigate('configs');
}

function askDeleteConfig(id) {
  const c = state.configs.find(x => x.id === id);
  if (!c) return;
  showModal(`
    <div class="modal">
      <div class="modal-head"><h3>删除配置</h3><button class="modal-close" onclick="closeModal()">&times;</button></div>
      <div class="modal-body">确定删除 <b class="mono">${esc(c.table_schema)}.${esc(c.table_name)}</b> 的保留策略配置吗？删除配置不会影响已删除的分区数据，仅停止后续按此策略清理。</div>
      <div class="modal-foot"><button class="btn" onclick="closeModal()">取消</button><button class="btn btn-danger" onclick="doDeleteConfig(${id})">确认删除</button></div>
    </div>`);
}
async function doDeleteConfig(id) {
  try { await api('/api/configs/' + id, { method: 'DELETE' }); closeModal(); toast('配置已删除', 'success'); navigate('configs'); }
  catch (e) { toast(e.message, 'error'); }
}

/* ---------- plans ---------- */
async function generatePlan() {
  try {
    const plan = await api('/api/plans/preview', { method: 'POST', body: {} });
    state.selectedPlanId = plan.id;
    toast('清理计划已生成，请检查 SQL 后确认执行', 'success');
    navigate('plans');
  } catch (e) { toast(e.message, 'error'); }
}

async function renderPlans() {
  const plans = await api('/api/plans?limit=100');
  if (state.view !== 'plans') return;
  state.plans = plans;
  const box = document.getElementById('content');
  box.innerHTML = `
    <div class="plans-layout">
      <div class="panel">
        <div class="panel-head"><h2>清理计划列表</h2><span class="muted">${plans.length} 条</span></div>
        <div class="plan-list" id="plan-list"></div>
      </div>
      <div id="plan-detail"><div class="panel"><div class="empty">请选择左侧清理计划查看详情</div></div></div>
    </div>`;
  if (plans.length === 0) {
    document.getElementById('plan-list').innerHTML = '<div class="empty">暂无计划，点击右上角「生成清理计划」</div>';
    return;
  }
  if (!state.selectedPlanId || !plans.some(p => p.id === state.selectedPlanId)) {
    state.selectedPlanId = plans[0].id;
  }
  renderPlanList();
  await loadPlanDetail(state.selectedPlanId);
}

function renderPlanList() {
  const el = document.getElementById('plan-list');
  if (!el) return;
  el.innerHTML = state.plans.map(p => `
    <div class="plan-row ${p.id === state.selectedPlanId ? 'selected' : ''}" onclick="selectPlan(${p.id})">
      <div class="plan-row-top"><span class="plan-no mono">${esc(p.plan_no)}</span>${badge(p.status)}</div>
      <div class="plan-meta">
        <span>${esc(TRIGGER_LABEL[p.trigger_type] || p.trigger_type)} / ${esc(MODE_LABEL[p.mode] || p.mode)}</span>
        <span>${esc(p.operator || '-')}</span>
        <span>${esc(p.created_at)}</span>
      </div>
    </div>`).join('');
}

function selectPlan(id) {
  state.selectedPlanId = id;
  renderPlanList();
  loadPlanDetail(id).catch(err => toast(err.message, 'error'));
}

async function loadPlanDetail(id) {
  const [plan, logs] = await Promise.all([api('/api/plans/' + id), api('/api/plans/' + id + '/logs')]);
  state.planDetail = plan;
  state.planLogs = logs;
  renderPlanDetail();
}

function renderPlanDetail() {
  const el = document.getElementById('plan-detail');
  const p = state.planDetail;
  if (!el || !p) return;
  const op = canOperate();
  const actionBtns = p.status === 'pending_confirm' && op
    ? `<button class="btn btn-danger" onclick="openConfirmModal(${p.id})">确认执行</button>
       <button class="btn" onclick="askCancelPlan(${p.id})">取消计划</button>` : '';
  const itemsHtml = (p.items || []).map(it => {
    const isAdd = it.action === 'add';
    const partsRows = (it.partitions || []).map(x => `
      <tr>
        <td class="mono">${esc(x.name)}</td>
        <td class="nowrap">${esc(x.lower_bound)}</td>
        <td class="nowrap">${esc(x.upper_bound)}</td>
        ${isAdd ? '' : `<td>${x.est_rows}</td>`}
      </tr>`).join('');
    const partsTable = (it.partitions && it.partitions.length) ? `
      <div class="section-title">${isAdd ? '将预建的分区' : '将删除的分区'}（${it.partition_count} 个）</div>
      <div class="table-wrap" style="border:1px solid var(--border);border-radius:8px;overflow:hidden">
        <table><thead><tr><th>分区名</th><th>数据下界</th><th>数据上界（开区间）</th>${isAdd ? '' : '<th>预估行数</th>'}</tr></thead>
        <tbody>${partsRows}</tbody></table>
      </div>` : '';
    const sqlBox = it.sql_text ? `
      <div class="sql-box"><button class="copy-btn" onclick="copySql(this)">复制</button><code>${esc(it.sql_text)}</code></div>` : '';
    return `
      <div class="item-card">
        <div class="item-head">
          <div>
            <div class="item-title mono">${esc(it.table_schema)}.${esc(it.table_name)} <span class="muted" style="font-family:inherit;font-weight:normal">· ${isAdd ? '预建分区' : '清理过期分区'}</span></div>
            <div class="item-facts">
              ${isAdd ? `<span>预建基准时间 ${esc(it.cutoff_time || '-')}</span><span>新增分区 ${it.partition_count} 个</span>` : `
              <span>保留 ${it.retention_days} 天</span>
              <span>截止时间 ${esc(it.cutoff_time || '-')}</span>
              <span>过期分区 ${it.partition_count} 个</span>`}
              ${it.duration_ms ? `<span>耗时 ${it.duration_ms} ms</span>` : ''}
            </div>
          </div>
          <div style="display:flex;align-items:center;gap:8px;flex-wrap:wrap">
            ${badge(it.status)}
            ${op && p.status === 'pending_confirm' && it.status === 'pending' && !isAdd && it.sql_text
              ? `<button class="btn btn-danger btn-sm" onclick="openItemExecuteModal(${p.id}, ${it.id})">执行此表</button>` : ''}
          </div>
        </div>
        <div class="item-body">
          ${it.note ? `<div class="note-line">${esc(it.note)}</div>` : ''}
          ${it.error ? `<div class="error-line">${esc(it.error)}</div>` : ''}
          ${partsTable}
          ${sqlBox}
        </div>
      </div>`;
  }).join('');
  const logsHtml = (state.planLogs || []).map(l => `
    <tr>
      <td class="nowrap">${esc(l.created_at)}</td>
      <td>${esc(l.table_schema)}.${esc(l.table_name)}</td>
      <td>${badge(l.status, 'log')}</td>
      <td class="mono" style="max-width:360px;word-break:break-all">${esc(l.sql_text)}</td>
      <td class="nowrap">${l.duration_ms} ms</td>
      <td>${esc(l.error || '-')}</td>
    </tr>`).join('');
  let banner = '';
  if (p.status === 'pending_confirm') banner = `<div class="banner banner-warn">计划待人工确认：可逐表点击「执行此表」分时按需删除，减少集中 DROP PARTITION 对 GC 的影响；也可点击「确认执行」一次执行全部剩余表。执行前请核对分区范围与 SQL。</div>`;
  if (p.status === 'dry_run') banner = `<div class="banner banner-info">试运行（dry_run）计划：仅生成 SQL 并记录日志，不会执行 DDL。</div>`;
  if (p.status === 'expired') banner = `<div class="banner banner-danger">计划已失效：${esc(p.error || '预览后分区元数据发生变化，请重新生成计划')}</div>`;
  if (p.status === 'cancelled') banner = `<div class="banner banner-info">计划已取消，未执行任何 DDL。</div>`;
  if (p.status === 'noop') banner = `<div class="banner banner-info">没有需要清理的过期分区，本次计划无需执行任何 DDL。</div>`;
  el.innerHTML = `
    <div class="panel">
      <div class="panel-head">
        <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap"><h2 class="mono">${esc(p.plan_no)}</h2>${badge(p.status)}</div>
        <div style="display:flex;gap:8px">${actionBtns}</div>
      </div>
      <div class="panel-body">
        ${banner}
        ${p.error ? `<div class="error-line">${esc(p.error)}</div>` : ''}
        <div class="detail-meta">
          <div class="meta-item"><div class="k">触发方式</div><div class="v">${esc(TRIGGER_LABEL[p.trigger_type] || p.trigger_type)}</div></div>
          <div class="meta-item"><div class="k">执行模式</div><div class="v">${esc(MODE_LABEL[p.mode] || p.mode)}</div></div>
          <div class="meta-item"><div class="k">操作人</div><div class="v">${esc(p.operator || '-')}</div></div>
          <div class="meta-item"><div class="k">创建时间</div><div class="v">${esc(p.created_at)}</div></div>
          <div class="meta-item"><div class="k">确认时间</div><div class="v">${esc(p.confirmed_at || '-')}</div></div>
          <div class="meta-item"><div class="k">完成时间</div><div class="v">${esc(p.finished_at || '-')}</div></div>
        </div>
        <div class="section-title">表级清理明细</div>
        ${itemsHtml || '<div class="empty">无明细</div>'}
      </div>
    </div>
    <div class="panel">
      <div class="panel-head"><h2>执行 SQL 日志</h2><span class="muted">${(state.planLogs || []).length} 条</span></div>
      <div class="panel-body no-pad table-wrap">
        <table><thead><tr><th>时间</th><th>目标表</th><th>状态</th><th>SQL</th><th>耗时</th><th>错误</th></tr></thead>
        <tbody>${logsHtml || '<tr><td colspan="6" class="empty">暂无执行日志</td></tr>'}</tbody></table>
      </div>
    </div>`;
}

function copySql(btn) {
  const code = btn.parentElement.querySelector('code');
  if (!code) return;
  const text = code.textContent;
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(text).then(() => toast('SQL 已复制', 'success')).catch(() => fallbackCopy(text));
  } else fallbackCopy(text);
}
function fallbackCopy(text) {
  const ta = document.createElement('textarea');
  ta.value = text; document.body.appendChild(ta); ta.select();
  try { document.execCommand('copy'); toast('SQL 已复制', 'success'); } catch (e) { toast('复制失败，请手动选择复制', 'error'); }
  ta.remove();
}

function openItemExecuteModal(planId, itemId) {
  const p = state.planDetail;
  if (!p) return;
  const it = (p.items || []).find(x => x.id === itemId);
  if (!it) return;
  showModal(`
    <div class="modal modal-wide">
      <div class="modal-head"><h3>确认执行单表删除</h3><button class="modal-close" onclick="closeModal()">&times;</button></div>
      <div class="modal-body">
        <div class="banner banner-danger">确认后将仅对表 <b class="mono">${esc(it.table_schema)}.${esc(it.table_name)}</b> 执行以下 DROP PARTITION SQL（删除 ${it.partition_count} 个过期分区），被删除分区的数据<b>不可恢复</b>，请再次确认分区范围与 SQL 无误！</div>
        <div class="sql-list"><div class="sql-box"><code>${esc(it.sql_text)}</code></div></div>
        <div class="help-text">执行后其他表仍保持待执行状态，可稍后按需逐个执行；同一时刻仅允许一个清理任务执行。</div>
      </div>
      <div class="modal-foot">
        <button class="btn" onclick="closeModal()">取消</button>
        <button class="btn btn-danger" id="item-exec-btn" onclick="doExecutePlanItem(${planId}, ${itemId})">确认执行此表</button>
      </div>
    </div>`);
}

async function doExecutePlanItem(planId, itemId) {
  const btn = document.getElementById('item-exec-btn');
  if (btn) { btn.disabled = true; btn.textContent = '执行中...'; }
  try {
    await api(`/api/plans/${planId}/items/${itemId}/execute`, { method: 'POST' });
    closeModal();
    toast('该表清理执行完成', 'success');
    state.selectedPlanId = planId;
    navigate('plans');
  } catch (e) {
    closeModal();
    toast(e.message, 'error');
    state.selectedPlanId = planId;
    loadPlanDetail(planId).catch(() => {});
    loadPlansQuiet();
  }
}

function openConfirmModal(id) {
  const p = state.planDetail;
  if (!p) return;
  const stmts = (p.items || []).filter(it => it.status === 'pending' && it.sql_text && it.action !== 'add').map(it => `
    <div class="sql-box"><code>${esc(it.sql_text)}</code></div>`).join('');
  showModal(`
    <div class="modal modal-wide">
      <div class="modal-head"><h3>确认执行全部剩余表</h3><button class="modal-close" onclick="closeModal()">&times;</button></div>
      <div class="modal-body">
        <div class="banner banner-danger">确认后将一次真实执行以下全部剩余表的 SQL（DROP PARTITION 清理过期分区），集中删除可能对 GC 造成压力，建议优先使用「执行此表」分时执行。被删除分区的数据<b>不可恢复</b>，请再次确认分区范围与保留天数无误！</div>
        <div class="sql-list">${stmts || '<div class="empty">没有可执行 SQL</div>'}</div>
      </div>
      <div class="modal-foot">
        <button class="btn" onclick="closeModal()">取消</button>
        <button class="btn btn-danger" id="confirm-exec-btn" onclick="doConfirmPlan(${id})">确认执行</button>
      </div>
    </div>`);
}

async function doConfirmPlan(id) {
  const btn = document.getElementById('confirm-exec-btn');
  if (btn) { btn.disabled = true; btn.textContent = '执行中...'; }
  try {
    const plan = await api('/api/plans/' + id + '/confirm', { method: 'POST' });
    closeModal();
    const ok = plan.status === 'success';
    toast(ok ? '清理计划执行成功' : `执行完成，状态：${STATUS_LABEL[plan.status] || plan.status}`, ok ? 'success' : 'error');
    state.selectedPlanId = id;
    navigate('plans');
  } catch (e) {
    closeModal();
    toast(e.message, 'error');
    loadPlanDetail(id).catch(() => {});
  }
}

function askCancelPlan(id) {
  showModal(`
    <div class="modal">
      <div class="modal-head"><h3>取消清理计划</h3><button class="modal-close" onclick="closeModal()">&times;</button></div>
      <div class="modal-body">确定取消该清理计划吗？取消后不会执行任何 DDL，可重新生成计划。</div>
      <div class="modal-foot"><button class="btn" onclick="closeModal()">返回</button><button class="btn btn-danger" onclick="doCancelPlan(${id})">确认取消</button></div>
    </div>`);
}
async function doCancelPlan(id) {
  try { await api('/api/plans/' + id + '/cancel', { method: 'POST' }); closeModal(); toast('计划已取消', 'success'); loadPlanDetail(id); loadPlansQuiet(); }
  catch (e) { toast(e.message, 'error'); }
}
async function loadPlansQuiet() {
  try { state.plans = await api('/api/plans?limit=100'); renderPlanList(); } catch (e) { /* ignore */ }
}

/* ---------- precreate ---------- */
async function renderPrecreate() {
  state.precreateTables = {};
  state.precreateTablesError = {};
  const [schemas, plans] = await Promise.all([
    api('/api/precreate/schemas'),
    api('/api/precreate/plans?limit=100'),
  ]);
  if (state.view !== 'precreate') return;
  state.precreateSchemas = schemas || [];
  state.precreatePlans = plans || [];
  if (!state.precreateSelected) state.precreateSelected = {};
  const next = {};
  state.precreateSchemas.forEach(x => { next[x.schema] = state.precreateSelected[x.schema] !== false; });
  state.precreateSelected = next;

  const box = document.getElementById('content');
  const op = canOperate();
  const schemaRows = state.precreateSchemas.map((x, i) => {
    const open = !!state.precreateExpanded[x.schema];
    const tables = open ? precreateTablesHtml(x.schema) : '';
    return `
    <div class="pc-schema-item">
      <div class="pc-schema-row">
        <button type="button" class="pc-expand-btn" id="pc-expand-btn-${i}" aria-expanded="${open}" title="展开/收起表清单" onclick="togglePcSchemaExpand(${i})">${open ? '▾' : '▸'}</button>
        <input type="checkbox" class="pc-schema-check" data-schema="${esc(x.schema)}" aria-label="选择 ${esc(x.schema)}" ${state.precreateSelected[x.schema] ? 'checked' : ''} ${op ? '' : 'disabled'} onchange="togglePcSchema(${i}, this.checked)" />
        <span class="mono pc-schema-name" onclick="togglePcSchemaExpand(${i})">${esc(x.schema)}</span>
        <span class="muted">（${x.table_count} 张 RANGE 分区表）</span>
      </div>
      <div class="pc-schema-tables ${open ? '' : 'pc-hidden'}" id="pc-schema-tables-${i}">${tables}</div>
    </div>`;
  }).join('');
  box.innerHTML = `
    <div class="banner banner-info">分区预创建与分区清理相互独立，仅支持手工触发。自动扫描所选数据库下所有 RANGE / RANGE COLUMNS 时间分区表（忽略 HASH / LIST 分区），自动识别时间语义与日/周/月/年粒度，按目标日期补齐缺失分区；生成计划后需人工审核确认才会执行 DDL。不限制分区数量，由目标日期与表规则决定。</div>
    <div class="panel">
      <div class="panel-head">
        <h2>新建预创建计划</h2>
        <div style="display:flex;gap:8px;flex-wrap:wrap">
          <button class="btn btn-sm" ${op ? '' : 'disabled'} onclick="setAllPcSchemas(true)">全选</button>
          <button class="btn btn-sm" ${op ? '' : 'disabled'} onclick="setAllPcSchemas(false)">全不选</button>
          <button class="btn btn-sm" ${op ? '' : 'disabled'} onclick="invertPcSchemas()">反选</button>
        </div>
      </div>
      <div class="panel-body">
        <div class="section-title" style="margin-top:0">选择数据库 schema（默认全选）</div>
        <div style="max-height:240px;overflow-y:auto;border:1px solid var(--border);border-radius:8px;padding:10px 12px;margin-bottom:14px">
          ${schemaRows || '<div class="muted">暂无可选数据库</div>'}
        </div>
        <div class="field-row" style="align-items:end">
          <label class="field">预创建到哪一天（目标日期）
            <input id="pc-target" type="date" value="${esc(state.precreateTargetDate || '')}" ${op ? '' : 'disabled'} />
            <div class="help-text">分区覆盖将包含目标日期当天，例如输入 2027-06-01，所有选中表补齐到覆盖 2027-06-01。</div>
          </label>
          <div style="margin-bottom:14px">
            ${op ? '<button class="btn btn-primary" id="pc-generate-btn" onclick="generatePrecreatePlan()">生成预创建计划</button>' : '<span class="muted">只读用户不可生成或执行计划</span>'}
          </div>
        </div>
        <div id="pc-error" class="error-text"></div>
      </div>
    </div>
    <div class="panel">
      <div class="panel-head"><h2>预创建计划列表</h2><span class="muted">${state.precreatePlans.length} 条</span></div>
      <div class="panel-body no-pad table-wrap">
        <table>
          <thead><tr><th>计划编号</th><th>状态</th><th>目标日期</th><th>选中库</th><th>生成人</th><th>创建时间</th><th>确认人</th><th>完成时间</th><th>操作</th></tr></thead>
          <tbody id="pc-plan-rows">${precreatePlanRowsHtml()}</tbody>
        </table>
      </div>
    </div>
    <div id="precreate-detail"><div class="panel"><div class="empty">请选择上方预创建计划查看详情，或先生成新的预创建计划</div></div></div>`;

  if (state.precreateSelectedPlanId && state.precreatePlans.some(p => p.id === state.precreateSelectedPlanId)) {
    await loadPrecreateDetail(state.precreateSelectedPlanId);
  } else {
    state.precreateSelectedPlanId = null;
  }
  state.precreateSchemas.forEach(x => {
    if (state.precreateExpanded[x.schema] && !state.precreateTables[x.schema] && !state.precreateTablesLoading[x.schema] && !state.precreateTablesError[x.schema]) {
      loadPrecreateSchemaTables(x.schema);
    }
  });
}

function precreateTablesHtml(schema) {
  if (state.precreateTablesLoading[schema]) {
    return '<div class="pc-schema-table muted">正在加载表信息…</div>';
  }
  if (state.precreateTablesError[schema]) {
    return `<div class="pc-schema-table muted">加载失败：${esc(state.precreateTablesError[schema])} <button type="button" class="link-btn" onclick="retryPcSchemaTables('${esc(schema)}')">重试</button></div>`;
  }
  const list = state.precreateTables[schema];
  if (!list) return '';
  return list.map(t => {
    const expr = (t.partition_expression || '').replace(/`/g, '').trim();
    const label = `${t.rule || '未知'}${expr ? '，分区字段：' + expr : ''}`;
    return `
      <div class="pc-schema-table">
        <span class="mono">${esc(t.table)}</span><span class="pc-rule ${t.is_time ? '' : 'pc-rule-non-time'}">（${esc(label)}）</span>
      </div>`;
  }).join('') || '<div class="pc-schema-table muted">该库下无 RANGE 分区表</div>';
}

function updatePcSchemaTablesEl(schema) {
  const i = state.precreateSchemas.findIndex(x => x.schema === schema);
  if (i < 0) return;
  const el = document.getElementById('pc-schema-tables-' + i);
  if (el) el.innerHTML = precreateTablesHtml(schema);
}

async function loadPrecreateSchemaTables(schema) {
  if (state.precreateTables[schema] || state.precreateTablesLoading[schema]) return;
  state.precreateTablesLoading[schema] = true;
  delete state.precreateTablesError[schema];
  updatePcSchemaTablesEl(schema);
  try {
    const tables = await api('/api/precreate/schemas/' + encodeURIComponent(schema) + '/tables');
    state.precreateTables[schema] = tables || [];
  } catch (e) {
    state.precreateTablesError[schema] = e.message;
  } finally {
    state.precreateTablesLoading[schema] = false;
    updatePcSchemaTablesEl(schema);
  }
}

function retryPcSchemaTables(schema) {
  delete state.precreateTablesError[schema];
  loadPrecreateSchemaTables(schema);
}

function precreatePlanRowsHtml() {
  const rows = state.precreatePlans.map(p => `
    <tr class="${p.id === state.precreateSelectedPlanId ? 'selected' : ''}">
      <td class="mono">${esc(p.plan_no)}</td>
      <td>${badge(p.status)}</td>
      <td class="nowrap">${esc(p.target_date)}</td>
      <td>${esc((p.selected_schemas || []).join(', ') || '-')}</td>
      <td>${esc(p.operator || '-')}</td>
      <td class="nowrap">${esc(p.created_at || '-')}</td>
      <td>${esc(p.confirmed_by || '-')}</td>
      <td class="nowrap">${esc(p.finished_at || '-')}</td>
      <td><button class="link-btn" onclick="selectPrecreatePlan(${p.id})">查看</button></td>
    </tr>`).join('');
  return rows || '<tr><td colspan="9" class="empty">暂无预创建计划</td></tr>';
}

function togglePcSchema(i, checked) {
  const sc = state.precreateSchemas[i];
  if (!sc) return;
  state.precreateSelected[sc.schema] = checked;
}
function togglePcSchemaExpand(i) {
  const sc = state.precreateSchemas[i];
  if (!sc) return;
  const schema = sc.schema;
  const open = !state.precreateExpanded[schema];
  state.precreateExpanded[schema] = open;
  const listEl = document.getElementById('pc-schema-tables-' + i);
  const btn = document.getElementById('pc-expand-btn-' + i);
  if (listEl) listEl.classList.toggle('pc-hidden', !open);
  if (btn) {
    btn.textContent = open ? '▾' : '▸';
    btn.setAttribute('aria-expanded', open ? 'true' : 'false');
  }
  if (open) {
    if (state.precreateTables[schema]) {
      if (listEl) listEl.innerHTML = precreateTablesHtml(schema);
    } else {
      loadPrecreateSchemaTables(schema);
    }
  }
}
function setAllPcSchemas(checked) {
  state.precreateSchemas.forEach(x => { state.precreateSelected[x.schema] = checked; });
  document.querySelectorAll('.pc-schema-check').forEach(el => { el.checked = checked; });
}
function invertPcSchemas() {
  state.precreateSchemas.forEach(x => { state.precreateSelected[x.schema] = !state.precreateSelected[x.schema]; });
  document.querySelectorAll('.pc-schema-check').forEach(el => {
    const schema = el.getAttribute('data-schema') || '';
    if (schema in state.precreateSelected) el.checked = !!state.precreateSelected[schema];
  });
}

async function generatePrecreatePlan() {
  const errEl = document.getElementById('pc-error');
  if (errEl) errEl.textContent = '';
  const selected = state.precreateSchemas.map(x => x.schema).filter(sc => state.precreateSelected[sc]);
  const target = (document.getElementById('pc-target') || {}).value || '';
  if (!selected.length) { if (errEl) errEl.textContent = '请至少选择一个数据库 schema'; return; }
  if (!target) { if (errEl) errEl.textContent = '请输入目标日期'; return; }
  const btn = document.getElementById('pc-generate-btn');
  if (btn) { btn.disabled = true; btn.textContent = '生成中...'; }
  try {
    const plan = await api('/api/precreate/plans/preview', { method: 'POST', body: { schemas: selected, target_date: target } });
    state.precreateSelectedPlanId = plan.id;
    state.precreateTargetDate = target;
    toast(`预创建计划已生成：${plan.plan_no}`, 'success');
    navigate('precreate');
  } catch (e) {
    if (errEl) errEl.textContent = e.message;
    if (btn) { btn.disabled = false; btn.textContent = '生成预创建计划'; }
  }
}

function selectPrecreatePlan(id) {
  state.precreateSelectedPlanId = id;
  const tbody = document.getElementById('pc-plan-rows');
  if (tbody) tbody.innerHTML = precreatePlanRowsHtml();
  loadPrecreateDetail(id).catch(err => toast(err.message, 'error'));
}

async function loadPrecreateDetail(id) {
  const [plan, logs] = await Promise.all([
    api('/api/precreate/plans/' + id),
    api('/api/precreate/plans/' + id + '/logs'),
  ]);
  state.precreatePlanDetail = plan;
  state.precreatePlanLogs = logs || [];
  renderPrecreateDetail();
}

function renderPrecreateDetail() {
  const el = document.getElementById('precreate-detail');
  const p = state.precreatePlanDetail;
  if (!el || !p) return;
  const op = canOperate();
  const actionBtns = p.status === 'pending_confirm' && op
    ? `<button class="btn btn-primary" onclick="openPrecreateConfirmModal(${p.id})">确认执行</button>
       <button class="btn" onclick="askCancelPrecreate(${p.id})">取消计划</button>` : '';
  const itemsHtml = (p.items || []).map(it => {
    const partsRows = (it.partitions || []).map(x => `
      <tr>
        <td class="mono">${esc(x.name)}</td>
        <td class="nowrap">${esc(x.lower_bound)}</td>
        <td class="nowrap">${esc(x.upper_bound)}</td>
      </tr>`).join('');
    const partsTable = (it.partitions && it.partitions.length) ? `
      <div class="section-title">将新增的分区（${it.partition_count} 个）</div>
      <div class="table-wrap" style="border:1px solid var(--border);border-radius:8px;overflow:hidden">
        <table><thead><tr><th>分区名</th><th>数据下界</th><th>数据上界（开区间）</th></tr></thead>
        <tbody>${partsRows}</tbody></table>
      </div>` : '';
    const sqlBox = it.sql_text ? `
      <div class="sql-box"><button class="copy-btn" onclick="copySql(this)">复制</button><code>${esc(it.sql_text)}</code></div>` : '';
    return `
      <div class="item-card">
        <div class="item-head">
          <div>
            <div class="item-title mono">${esc(it.table_schema)}.${esc(it.table_name)} <span class="muted" style="font-family:inherit;font-weight:normal">· 预创建分区</span></div>
            <div class="item-facts">
              <span>分区类型 ${esc(it.partition_method || '-')}</span>
              <span>时间语义 ${esc(it.time_kind || '-')}</span>
              <span>识别粒度 ${esc(intervalLabel(it.partition_interval))}</span>
              <span>目标日期 ${esc(it.target_date || '-')}</span>
              <span>当前最大上界 ${esc(it.base_upper_bound || '-')}</span>
              <span>新增分区 ${it.partition_count} 个</span>
              ${it.duration_ms ? `<span>耗时 ${it.duration_ms} ms</span>` : ''}
            </div>
          </div>
          ${badge(it.status)}
        </div>
        <div class="item-body">
          ${it.note ? `<div class="note-line">${esc(it.note)}</div>` : ''}
          ${it.error ? `<div class="error-line">${esc(it.error)}</div>` : ''}
          ${partsTable}
          ${sqlBox}
        </div>
      </div>`;
  }).join('');
  const logsHtml = (state.precreatePlanLogs || []).map(l => `
    <tr>
      <td class="nowrap">${esc(l.created_at)}</td>
      <td>${esc(l.table_schema)}.${esc(l.table_name)}</td>
      <td>${badge(l.status, 'log')}</td>
      <td class="mono" style="max-width:360px;word-break:break-all">${esc(l.sql_text)}</td>
      <td class="nowrap">${l.duration_ms} ms</td>
      <td>${esc(l.error || '-')}</td>
    </tr>`).join('');
  let banner = '';
  if (p.status === 'pending_confirm') banner = `<div class="banner banner-warn">计划待人工确认：请仔细核对各表识别到的粒度、待新增分区范围与 SQL，确认无误后点击「确认执行」。</div>`;
  if (p.status === 'expired') banner = `<div class="banner banner-danger">计划已失效：${esc(p.error || '分区元数据已变化，请重新生成预创建计划')}</div>`;
  if (p.status === 'canceled') banner = `<div class="banner banner-info">计划已取消，未执行任何 DDL。</div>`;
  if (p.status === 'noop') banner = `<div class="banner banner-info">所选数据库中所有时间分区表均已覆盖目标日期或无需处理，本次计划无需执行任何 DDL。</div>`;
  if (p.status === 'executing') banner = `<div class="banner banner-warn">计划正在执行中。</div>`;
  el.innerHTML = `
    <div class="panel">
      <div class="panel-head">
        <div style="display:flex;align-items:center;gap:10px;flex-wrap:wrap"><h2 class="mono">${esc(p.plan_no)}</h2>${badge(p.status)}</div>
        <div style="display:flex;gap:8px">${actionBtns}</div>
      </div>
      <div class="panel-body">
        ${banner}
        ${p.error && p.status !== 'expired' ? `<div class="error-line">${esc(p.error)}</div>` : ''}
        <div class="detail-meta">
          <div class="meta-item"><div class="k">目标日期</div><div class="v">${esc(p.target_date || '-')}</div></div>
          <div class="meta-item"><div class="k">选中数据库</div><div class="v">${esc((p.selected_schemas || []).join(', ') || '-')}</div></div>
          <div class="meta-item"><div class="k">生成人</div><div class="v">${esc(p.operator || '-')}</div></div>
          <div class="meta-item"><div class="k">创建时间</div><div class="v">${esc(p.created_at || '-')}</div></div>
          <div class="meta-item"><div class="k">确认人</div><div class="v">${esc(p.confirmed_by || '-')}</div></div>
          <div class="meta-item"><div class="k">确认时间</div><div class="v">${esc(p.confirmed_at || '-')}</div></div>
          <div class="meta-item"><div class="k">完成时间</div><div class="v">${esc(p.finished_at || '-')}</div></div>
        </div>
        <div class="section-title">表级预创建明细</div>
        ${itemsHtml || '<div class="empty">所选数据库下没有 RANGE / RANGE COLUMNS 时间分区表</div>'}
      </div>
    </div>
    <div class="panel">
      <div class="panel-head"><h2>执行 SQL 日志</h2><span class="muted">${(state.precreatePlanLogs || []).length} 条</span></div>
      <div class="panel-body no-pad table-wrap">
        <table><thead><tr><th>时间</th><th>目标表</th><th>状态</th><th>SQL</th><th>耗时</th><th>错误</th></tr></thead>
        <tbody>${logsHtml || '<tr><td colspan="6" class="empty">暂无执行日志</td></tr>'}</tbody></table>
      </div>
    </div>`;
}

function openPrecreateConfirmModal(id) {
  const p = state.precreatePlanDetail;
  if (!p) return;
  const pending = (p.items || []).filter(it => it.status === 'pending' && it.sql_text);
  const stmts = pending.map(it => `<div class="sql-box"><code>${esc(it.sql_text)}</code></div>`).join('');
  showModal(`
    <div class="modal modal-wide">
      <div class="modal-head"><h3>确认执行预创建计划</h3><button class="modal-close" onclick="closeModal()">&times;</button></div>
      <div class="modal-body">
        <div class="banner banner-danger">确认后将真实执行以下 SQL：对 <b>${pending.length}</b> 张表执行 ADD PARTITION / REORGANIZE PARTITION 预创建分区，请再次确认目标日期、分区范围与 SQL 无误。</div>
        <div class="sql-list">${stmts || '<div class="empty">没有可执行 SQL</div>'}</div>
      </div>
      <div class="modal-foot">
        <button class="btn" onclick="closeModal()">取消</button>
        <button class="btn btn-primary" id="pc-confirm-exec-btn" onclick="doConfirmPrecreate(${id})">确认执行</button>
      </div>
    </div>`);
}

async function doConfirmPrecreate(id) {
  const btn = document.getElementById('pc-confirm-exec-btn');
  if (btn) { btn.disabled = true; btn.textContent = '执行中...'; }
  try {
    const plan = await api('/api/precreate/plans/' + id + '/confirm', { method: 'POST' });
    closeModal();
    const ok = plan.status === 'success';
    toast(ok ? '预创建计划执行成功' : `执行完成，状态：${STATUS_LABEL[plan.status] || plan.status}`, ok ? 'success' : 'error');
    state.precreateSelectedPlanId = id;
    navigate('precreate');
  } catch (e) {
    closeModal();
    toast(e.message, 'error');
    loadPrecreateDetail(id).catch(() => {});
  }
}

function askCancelPrecreate(id) {
  showModal(`
    <div class="modal">
      <div class="modal-head"><h3>取消预创建计划</h3><button class="modal-close" onclick="closeModal()">&times;</button></div>
      <div class="modal-body">确定取消该预创建计划吗？取消后不会执行任何 DDL，可重新生成计划。</div>
      <div class="modal-foot"><button class="btn" onclick="closeModal()">返回</button><button class="btn btn-danger" onclick="doCancelPrecreate(${id})">确认取消</button></div>
    </div>`);
}
async function doCancelPrecreate(id) {
  try {
    await api('/api/precreate/plans/' + id + '/cancel', { method: 'POST' });
    closeModal(); toast('预创建计划已取消', 'success');
    state.precreateSelectedPlanId = id;
    await renderPrecreate();
  } catch (e) { toast(e.message, 'error'); }
}

/* ---------- logs ---------- */
async function renderLogs() {
  const q = state.logsType ? '&plan_type=' + encodeURIComponent(state.logsType) : '';
  const [logs, audits] = await Promise.all([api('/api/logs?limit=200' + q), api('/api/audits?limit=200')]);
  if (state.view !== 'logs') return;
  state.logsData = logs;
  state.auditsData = audits;
  const box = document.getElementById('content');
  box.innerHTML = `
    <div class="panel">
      <div class="panel-head">
        <h2>执行与审计日志</h2>
        <div style="display:flex;gap:10px;align-items:center;flex-wrap:wrap">
          <select onchange="setLogsType(this.value)" style="padding:5px 8px;border:1px solid #cbd5e1;border-radius:7px;font-size:12px">
            <option value="" ${state.logsType === '' ? 'selected' : ''}>全部类型</option>
            <option value="drop" ${state.logsType === 'drop' ? 'selected' : ''}>清理</option>
            <option value="precreate" ${state.logsType === 'precreate' ? 'selected' : ''}>预创建</option>
          </select>
          <div class="seg">
            <button id="seg-exec" class="${state.logsTab === 'exec' ? 'active' : ''}" onclick="switchLogsTab('exec')">执行 SQL 日志</button>
            <button id="seg-audit" class="${state.logsTab === 'audit' ? 'active' : ''}" onclick="switchLogsTab('audit')">审计日志</button>
          </div>
        </div>
      </div>
      <div class="panel-body no-pad table-wrap" id="logs-body"></div>
    </div>`;
  renderLogsBody();
}
function setLogsType(v) {
  state.logsType = v;
  renderLogs().catch(err => toast(err.message, 'error'));
}
function switchLogsTab(tab) {
  state.logsTab = tab;
  document.getElementById('seg-exec').classList.toggle('active', tab === 'exec');
  document.getElementById('seg-audit').classList.toggle('active', tab === 'audit');
  renderLogsBody();
}
function renderLogsBody() {
  const el = document.getElementById('logs-body');
  if (!el) return;
  if (state.logsTab === 'exec') {
    const rows = (state.logsData || []).map(l => `
      <tr>
        <td class="nowrap">${esc(l.created_at)}</td>
        <td>${esc(planTypeLabel(l.plan_type))}</td>
        <td class="nowrap">#${l.plan_id}</td>
        <td>${esc(TRIGGER_LABEL[l.trigger_type] || l.trigger_type)}</td>
        <td>${esc(l.table_schema)}.${esc(l.table_name)}</td>
        <td>${badge(l.status, 'log')}</td>
        <td class="mono" style="max-width:420px;word-break:break-all">${esc(l.sql_text)}</td>
        <td class="nowrap">${l.duration_ms} ms</td>
        <td>${esc(l.error || '-')}</td>
      </tr>`).join('');
    el.innerHTML = `<table><thead><tr><th>时间</th><th>类型</th><th>计划</th><th>触发</th><th>目标表</th><th>状态</th><th>SQL</th><th>耗时</th><th>错误</th></tr></thead>
      <tbody>${rows || '<tr><td colspan="9" class="empty">暂无执行日志</td></tr>'}</tbody></table>`;
  } else {
    const rows = (state.auditsData || []).map(a => `
      <tr>
        <td class="nowrap">${esc(a.created_at)}</td>
        <td>${esc(a.actor)}</td>
        <td class="mono">${esc(a.action)}</td>
        <td>${esc(a.target)}</td>
        <td>${esc(a.detail || '-')}</td>
      </tr>`).join('');
    el.innerHTML = `<table><thead><tr><th>时间</th><th>操作人</th><th>动作</th><th>对象</th><th>详情</th></tr></thead>
      <tbody>${rows || '<tr><td colspan="5" class="empty">暂无审计日志</td></tr>'}</tbody></table>`;
  }
}

/* ---------- schedule ---------- */
async function renderSchedule() {
  const sc = await api('/api/schedule');
  if (state.view !== 'schedule') return;
  state.schedule = sc;
  const op = canOperate();
  const box = document.getElementById('content');
  box.innerHTML = `
    <div class="cards">
      <div class="stat-card"><div class="stat-label">定时任务状态</div><div class="stat-value ${sc.enabled ? 'success' : ''}">${sc.enabled ? '已启用' : '已停用'}</div></div>
      <div class="stat-card"><div class="stat-label">下次执行时间</div><div class="stat-value" style="font-size:19px;padding-top:5px">${esc(sc.next_run || '-')}</div></div>
      <div class="stat-card"><div class="stat-label">调度时区</div><div class="stat-value" style="font-size:19px;padding-top:5px">${esc(sc.timezone || 'Asia/Shanghai')}</div></div>
      <div class="stat-card"><div class="stat-label">当前模式</div><div class="stat-value" style="font-size:19px;padding-top:5px">${esc(MODE_LABEL[sc.mode] || sc.mode)}</div></div>
    </div>
    <div class="panel">
      <div class="panel-head"><h2>定时任务配置</h2><span class="muted">最近更新：${esc(sc.updated_by || '-')} ${esc(sc.updated_at || '')}</span></div>
      <div class="panel-body">
        <div class="field-row">
          <label class="field">Cron 表达式（分 时 日 月 周）
            <input id="s-cron" value="${esc(sc.cron_expr)}" ${op ? '' : 'disabled'} placeholder="0 2 * * *" />
            <div class="help-text">默认每天 02:00 执行（${esc(sc.timezone)}），例如 <span class="mono">0 2 * * *</span></div>
          </label>
          <label class="field">时区
            <input value="${esc(sc.timezone)}" disabled />
            <div class="help-text">由部署环境变量 APP_TIMEZONE 配置（默认 Asia/Shanghai）</div>
          </label>
        </div>
        <label class="field">执行模式
          <select id="s-mode" ${op ? '' : 'disabled'}>
            <option value="dry_run" ${sc.mode === 'dry_run' ? 'selected' : ''}>dry_run — 仅生成计划与 SQL 日志，不执行 DDL</option>
            <option value="approve" ${sc.mode === 'approve' ? 'selected' : ''}>approve — 生成待确认计划，人工确认后执行</option>
            <option value="auto" ${sc.mode === 'auto' ? 'selected' : ''}>auto — 生成计划后自动执行 DDL</option>
          </select>
          <div class="help-text">当前阶段建议使用 approve 或 dry_run，稳定验证后再评估切换 auto。</div>
        </label>
        <label class="checkbox-line"><input id="s-enabled" type="checkbox" ${sc.enabled ? 'checked' : ''} ${op ? '' : 'disabled'} /> 启用每日定时任务</label>
        <div id="schedule-error" class="error-text"></div>
        <div style="display:flex;gap:10px;flex-wrap:wrap">
          ${op ? '<button class="btn btn-primary" id="s-save-btn" onclick="saveSchedule()">保存设置</button>' : ''}
          ${op ? '<button class="btn" id="s-trigger-btn" onclick="triggerSchedule()">立即触发一次</button>' : ''}
        </div>
      </div>
    </div>
    <div class="banner banner-info">定时任务仅用于过期分区清理，触发后会在「清理计划」中生成计划记录：dry_run 记录 SQL 日志但不执行；approve 等待人工确认；auto 直接执行并记录 SQL 日志。分区预创建不走定时任务，请在「预创建分区」页面手工操作。多副本部署时通过 TiDB 集群锁保证同一时刻只有一个执行者。</div>`;
}

async function saveSchedule() {
  const errEl = document.getElementById('schedule-error');
  errEl.textContent = '';
  const body = {
    cron_expr: document.getElementById('s-cron').value.trim(),
    mode: document.getElementById('s-mode').value,
    enabled: document.getElementById('s-enabled').checked,
  };
  const btn = document.getElementById('s-save-btn');
  btn.disabled = true; btn.textContent = '保存中...';
  try {
    await api('/api/schedule', { method: 'PUT', body });
    toast('定时任务设置已保存', 'success');
    navigate('schedule');
  } catch (e) {
    errEl.textContent = e.message;
    btn.disabled = false; btn.textContent = '保存设置';
  }
}

async function triggerSchedule() {
  const btn = document.getElementById('s-trigger-btn');
  if (btn) { btn.disabled = true; btn.textContent = '触发中...'; }
  try {
    const plan = await api('/api/schedule/trigger', { method: 'POST' });
    toast(`已触发，生成计划 ${plan.plan_no}`, 'success');
    state.selectedPlanId = plan.id;
    navigate('plans');
  } catch (e) {
    toast(e.message, 'error');
    if (btn) { btn.disabled = false; btn.textContent = '立即触发一次'; }
  }
}

/* ---------- init ---------- */
document.addEventListener('DOMContentLoaded', () => {
  document.getElementById('nav').addEventListener('click', e => {
    const btn = e.target.closest('.nav-item');
    if (btn) navigate(btn.dataset.view);
  });
  document.getElementById('logout-btn').addEventListener('click', async () => {
    try { await api('/api/logout', { method: 'POST' }); } catch (e) { /* ignore */ }
    state.user = null;
    showLogin();
  });
  const pwInput = document.getElementById('login-password');
  const capsEl = document.getElementById('caps-warning');
  const updateCaps = e => {
    const on = typeof e.getModifierState === 'function' && e.getModifierState('CapsLock');
    capsEl.classList.toggle('hidden', !on);
  };
  pwInput.addEventListener('keyup', updateCaps);
  pwInput.addEventListener('keydown', updateCaps);
  document.getElementById('show-password').addEventListener('change', e => {
    pwInput.type = e.target.checked ? 'text' : 'password';
  });
  document.getElementById('login-form').addEventListener('submit', async e => {
    e.preventDefault();
    const errEl = document.getElementById('login-error');
    errEl.textContent = '';
    const btn = document.getElementById('login-btn');
    btn.disabled = true; btn.textContent = '登录中...';
    try {
      const user = await api('/api/login', {
        method: 'POST',
        body: {
          username: document.getElementById('login-username').value.trim(),
          password: pwInput.value,
        },
      });
      state.user = user;
      showApp();
    } catch (err) {
      errEl.textContent = err.message;
      btn.disabled = false; btn.textContent = '登录';
    }
  });
  api('/api/me').then(me => { state.user = me; showApp(); }).catch(() => showLogin());
});
