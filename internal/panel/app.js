'use strict';
/* ── 状态 ─────────────────────────────────────────────────────────── */
const LS_KEY = 'wb2api.key', LS_THEME = 'wb2api.theme';
let theme = localStorage.getItem(LS_THEME) || 'auto';   // auto | light | dark
let view = 'accounts';
let overviewData = null, cfgLoaded = null;
let logPin = true, loginState = null, loginTimer = null;
let refTimer = null;
let proxyData = null, proxyLoading = false, proxyEditor = null, proxyBatch = null;
let proxyBindingRevision = null;
const proxyBindingDirty = new Set();
/* 代理池质量（T04）独立状态：与旧 proxyData 分离；轮询重绘只碰只读区。 */
let qualityData = null, qualityLoading = false, qualityError = '';
let qualityTab = 'list';
let qualityLayout = localStorage.getItem('pqLayout') === 'card' ? 'card' : localStorage.getItem('pqLayout') === 'table' ? 'table' : 'auto';
let qualityFilter = { q: '', status: '', grade: '', group: '', sort: 'default', dir: 1 };
let qualitySelected = new Set();
let qualityPage = 1, qualityPageSize = 25, qualityWholePool = false;
let qualitySubmitting = false, qualityPendingIntent = null;
let qualityJob = null, qualityJobTimer = null, qualityJobEpoch = 0, qualityJobBackoff = 0;
let qualitySettings = null, qualitySettingsDirty = false;
let qualitySettingsTargets = [];
let qualityDrawer = null, qualityDrawerReturnFocus = null;
let qualityMetaPreview = null, qualityImportPreview = null, qualityBulkPreview = null;
let loginPolling = false, loginEpoch = 0, loginRebind = false;
/* 视图级筛选状态（模块级声明放在文件顶部，避免顶层 go() 早于声明执行时踩 TDZ）。 */
let mdFilter = { q: '', realm: '', cap: '', effort: '', promo: '', sort: 'default' };
let mdAll = [], mdProbes = {}, mdProbeOf = () => undefined;
let reqFilter = { q: '', outcome: '' };
let reqEntries = [];
let usDim = 'account', usCreditDim = 'account', usSort = 'total';
let usageData = null;
let reqRangeState = null; // 请求记录的时间范围（用量页的见 trangeState）

const $ = id => document.getElementById(id);

/* ── 主题 ─────────────────────────────────────────────────────────── */
/* 两态翻转（浅/深），首次访问跟随系统偏好；点击总是切换可见外观，符合直觉。 */
function effTheme() {
  return theme === 'auto' ? (matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark') : theme;
}
function applyTheme() {
  const eff = effTheme();
  document.documentElement.dataset.theme = eff;
  $('icoTheme').innerHTML = eff === 'light'
    ? '<circle cx="8" cy="8" r="3"/><path d="M8 1v2M8 13v2M1 8h2M13 8h2M3.2 3.2l1.4 1.4M11.4 11.4l1.4 1.4M12.8 3.2l-1.4 1.4M4.6 11.4l-1.4 1.4"/>'
    : '<path d="M13.2 9.6A5.6 5.6 0 0 1 6.4 2.8a5.6 5.6 0 1 0 6.8 6.8z"/>';
  $('btnTheme').title = eff === 'light' ? '切换到深色' : '切换到浅色';
}
addEventListener('change', applyTheme);
$('btnTheme').onclick = () => {
  theme = effTheme() === 'light' ? 'dark' : 'light';
  localStorage.setItem(LS_THEME, theme);
  applyTheme();
};
applyTheme();

/* ── 请求 ─────────────────────────────────────────────────────────── */
async function api(path, opts = {}) {
  const h = Object.assign({}, opts.headers || {});
  const k = localStorage.getItem(LS_KEY);
  if (k) h['Authorization'] = 'Bearer ' + k;
  if (opts.body) h['Content-Type'] = 'application/json';
  const r = await fetch('/panel/api/' + path, Object.assign({}, opts, { headers: h }));
  if (r.status === 401) { openKey(); throw Object.assign(new Error('密钥无效或未填写'), {status:401}); }
  const d = await r.json().catch(() => ({}));
  if (!r.ok) {
    const e = new Error(d.error || ('HTTP ' + r.status));
    e.status = r.status; e.code = d.code || d.error; e.detail = d;
    throw e;
  }
  return d;
}
function toast(msg, cls) {
  const el = document.createElement('div');
  el.className = 'tst ' + (cls || '');
  el.textContent = msg;
  $('toasts').appendChild(el);
  setTimeout(() => el.remove(), 3600);
}
// esc 文本/属性双安全转义。不能只用 div.innerHTML（它转义 <>& 但不转义引号），
// 否则字符串拼进 HTML 属性（如 title="uid: ..."）时引号可闭合属性并注入事件处理器。
// 显式替换 5 个字符：& < > " '（& 必须最先，避免二次转义）。
function esc(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}
function ago(iso) {
  if (!iso || iso.startsWith('0001-')) return '—';
  const s = (Date.now() - new Date(iso)) / 1000;
  if (s < 0) return '刚刚';
  if (s < 60) return Math.floor(s) + ' 秒前';
  if (s < 3600) return Math.floor(s / 60) + ' 分钟前';
  if (s < 86400) return Math.floor(s / 3600) + ' 小时前';
  return Math.floor(s / 86400) + ' 天前';
}
function dur(sec) {
  sec = Math.max(0, Math.round(sec));
  const h = Math.floor(sec / 3600), m = Math.floor(sec % 3600 / 60), s = sec % 60;
  return h ? h + '时' + String(m).padStart(2, '0') + '分' : m ? m + '分' + String(s).padStart(2, '0') + '秒' : s + '秒';
}
function parseAPITime(value) {
  const text = String(value || '');
  if (!text || text.startsWith('0001-')) return 0;
  const ms = Date.parse(text);
  return Number.isFinite(ms) ? ms : 0;
}
function fmtLocalDateTime(ms) {
  const d = new Date(ms);
  const p = n => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' +
    p(d.getHours()) + ':' + p(d.getMinutes());
}

/* ── 时间范围控件（用量 / 请求记录共用）────────────────────────────────
   预设项：今天 / 近 24 小时 / 近 3 天 / 近 7 天 / 近 30 天 / 全部历史 / 自定义。

   为什么区间一律由前端算好再发：
     - 「今天」必须是**浏览器本地时区**的 00:00 起。服务端时区未必与浏览器一致
       （容器常挂 TZ=Asia/Shanghai，而浏览器可能在任何时区），让服务端算"今天"
       会在跨时区时切错日子。
     - 「自定义」本来就是用户挑的具体时刻，没有任何服务端推导空间。

   滚动预设（近 N 小时/天）则保留 hours 参数：服务端按整点对齐的滚动窗口与旧
   行为逐位一致，前端自己减 N 小时会多算/少算一个边界桶。 */
const TRANGE_PRESETS = [
  ['today', '今天'],
  ['24', '近 24 小时'],
  ['72', '近 3 天'],
  ['168', '近 7 天'],
  ['720', '近 30 天'],
  ['0', '全部历史'],
  ['custom', '自定义…'],
];
const TRANGE_DEFAULT = '72';
const trangeStates = new Map(); // hostId → { preset, from: Date|null, to: Date|null }

// dtLocalValue / dtLocalParse 与 <input type=datetime-local> 的取值格式互转
// （YYYY-MM-DDTHH:mm，本地时区；ES 里"带时间的日期串"按本地解析，正是我们要的）。
function dtLocalValue(d) {
  const p = n => String(n).padStart(2, '0');
  return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + 'T' +
    p(d.getHours()) + ':' + p(d.getMinutes());
}
function dtLocalParse(s) {
  if (!s) return null;
  const d = new Date(s);
  return isNaN(d.getTime()) ? null : d;
}

// trangeMidnight 今天 00:00（本地时区）。
function trangeMidnight() {
  const d = new Date();
  d.setHours(0, 0, 0, 0);
  return d;
}

function trangeState(id) {
  if (!trangeStates.has(id)) {
    // 「自定义」的初始值给一段有意义的默认：今天 00:00 → 现在。
    trangeStates.set(id, { preset: TRANGE_DEFAULT, from: trangeMidnight(), to: new Date() });
  }
  return trangeStates.get(id);
}

// trangeRender 画出控件骨架（幂等：重复调用会保留当前状态）。
function trangeRender(id) {
  const host = $(id);
  if (!host) return;
  const st = trangeState(id);
  const custom = st.preset === 'custom';
  host.innerHTML =
    '<select class="tr-preset" aria-label="时间范围">' +
    TRANGE_PRESETS.map(([v, label]) =>
      '<option value="' + v + '"' + (v === st.preset ? ' selected' : '') + '>' + esc(label) + '</option>').join('') +
    '</select>' +
    '<span class="tr-custom"' + (custom ? '' : ' hidden') + '>' +
    '<input type="datetime-local" class="tr-from" value="' + esc(st.from ? dtLocalValue(st.from) : '') + '" aria-label="起始时间">' +
    '<span class="tr-sep">→</span>' +
    '<input type="datetime-local" class="tr-to" value="' + esc(st.to ? dtLocalValue(st.to) : '') + '" aria-label="结束时间">' +
    '</span>';
  const preset = host.querySelector('.tr-preset');
  if (preset) preset.onchange = () => {
    st.preset = preset.value;
    // 从别的预设切到自定义时，把区间重置为"今天 00:00 → 现在"，
    // 免得用户上次留下的半年区间被无声沿用。
    if (st.preset === 'custom' && (!st.from || !st.to)) { st.from = trangeMidnight(); st.to = new Date(); }
    trangeRender(id);
    trangeEmit(id);
  };
  const fromEl = host.querySelector('.tr-from');
  const toEl = host.querySelector('.tr-to');
  const readCustom = () => {
    st.from = dtLocalParse(fromEl.value);
    st.to = dtLocalParse(toEl.value);
    // 起止颠倒就地标红（不静默纠正：用户可能正输到一半）。
    const bad = st.from && st.to && st.from > st.to;
    fromEl.classList.toggle('tr-bad', !!bad);
    toEl.classList.toggle('tr-bad', !!bad);
    if (bad) return;
    trangeEmit(id);
  };
  if (fromEl) fromEl.onchange = readCustom;
  if (toEl) toEl.onchange = readCustom;
}

const trangeHandlers = new Map();
// trangeBind 渲染控件并登记变化回调。**不**在绑定时触发回调：各视图的首次加载
// 由 go() 统一驱动，这里再触发一次会让打开页面时打两遍接口。
function trangeBind(id, onChange, preset) {
  trangeHandlers.set(id, onChange);
  if (preset) trangeState(id).preset = preset;
  trangeRender(id);
}
function trangeEmit(id) {
  const fn = trangeHandlers.get(id);
  if (fn) fn();
}

// trangeQuery 把当前选择翻译成查询参数。
//   rolling=true  → 滚动预设发 hours（服务端整点对齐），今天/自定义发 from/to
//   rolling=false → 一律发 from/to（归档是线性日志，前端算区间更直观）
// 「全部历史」两者都不发。
function trangeQuery(id, rolling) {
  const st = trangeState(id);
  const q = new URLSearchParams();
  const sec = d => Math.floor(d.getTime() / 1000);
  if (st.preset === 'custom') {
    if (st.from) q.set('from', sec(st.from));
    if (st.to) q.set('to', sec(st.to));
    return q;
  }
  if (st.preset === 'today') {
    q.set('from', sec(trangeMidnight()));
    return q;
  }
  // 全部历史：滚动端点（用量）必须**显式**传 hours=0。
  //
  // 后端对「什么都不给」的缺省是 72 小时（见 panel.go 的说明：
  // 「都不给：等同于 hours=72（保持旧调用方行为）」），所以这里返回空 query 会被
  // 当成「近 3 天」—— 正是 issue #121 报的现象：选了「全部历史」，数字却和
  // 「近 3 天」一模一样。
  //
  // 非滚动端点（请求记录）没有缺省窗口：不传 from/to 即"不限起点"，保持空 query。
  if (st.preset === '0') {
    if (rolling) q.set('hours', '0');
    return q;
  }
  if (rolling) { q.set('hours', st.preset); return q; }
  q.set('from', sec(new Date(Date.now() - Number(st.preset) * 3600 * 1000)));
  return q;
}

// trangeLabel 人读口径，用于「用量总览」右上角这类需要回显区间的位置。
function trangeLabel(id) {
  const st = trangeState(id);
  const found = TRANGE_PRESETS.find(p => p[0] === st.preset);
  if (st.preset !== 'custom') return found ? found[1] : '';
  if (!st.from && !st.to) return '自定义';
  const f = d => d ? (d.getMonth() + 1) + '-' + String(d.getDate()).padStart(2, '0') + ' ' +
    String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0') : '…';
  return f(st.from) + ' → ' + f(st.to);
}
function rateLimitMeta(row, now) {
  const model = String(row && row.model || '未知模型');
  const kind = String(row && row.kind || 'rate_limit');
  const resetAt = parseAPITime(row && row.reset_at);
  const until = parseAPITime(row && row.until);
  const deadline = resetAt || until;
  const remaining = deadline > now ? Math.round((deadline - now) / 1000) : 0;
  if (kind === 'model_unavailable') {
    return {
      model,
      kind,
      detail: remaining ? '预计 ' + dur(remaining) + ' 后重试' : '等待重新探测',
      title: model + '\n模型当前不可用' + (deadline ? '\n最早重试：' + fmtLocalDateTime(deadline) : ''),
    };
  }
  let detail = resetAt
    ? '预计 ' + fmtLocalDateTime(resetAt) + ' 解封' + (remaining ? '（剩余 ' + dur(remaining) + '）' : '')
    : (until ? '预计 ' + fmtLocalDateTime(until) + ' 恢复（剩余 ' + dur(remaining) + '）' : '预计解封时间未知');
  const title = [model, resetAt ? '上游重置：' + fmtLocalDateTime(resetAt) : '上游重置：时间未知'];
  if (until && resetAt && until < resetAt) {
    detail += ' · 网关最快 ' + dur(Math.max(0, Math.round((until - now) / 1000))) + ' 后重试';
    title.push('网关最早重试：' + fmtLocalDateTime(until));
  }
  return { model, kind, detail, title: title.join('\n') };
}
function rateLimitRowsHtml(rows, now) {
  const list = Array.isArray(rows) ? rows.filter(row => row && row.model) : [];
  if (!list.length) return '';
  return '<div class="rate-limits">' + list.map(row => {
    const m = rateLimitMeta(row, now);
    return '<div class="rate-limit ' + (m.kind === 'model_unavailable' ? 'model-unavailable' : '') +
      '" title="' + esc(m.title) + '"><b>' + esc(m.model) + '</b><span>' + esc(m.detail) + '</span></div>';
  }).join('') + '</div>';
}

function formatTokenCount(tokens) {
  if (tokens == null || tokens === '') return '—';
  const n = Number(tokens);
  if (!Number.isFinite(n) || n < 0) return '—';
  if (n < 1000) return String(Math.round(n));
  const units = [['k', 1e3], ['m', 1e6], ['b', 1e9]];
  let unit = units[0];
  for (const candidate of units) {
    if (n >= candidate[1]) unit = candidate;
  }
  let value = n / unit[1];
  let rounded = Number(value.toFixed(1));
  // 999999 → 1m，而不是 1000k；四舍五入后自动升级单位。
  const next = units[units.indexOf(unit) + 1];
  if (next && rounded >= 1000) {
    unit = next;
    value = n / unit[1];
    rounded = Number(value.toFixed(1));
  }
  return rounded + unit[0];
}

function formatLatency(ms) {
  if (ms == null || ms === '') return '—';
  const n = Number(ms);
  if (!Number.isFinite(n) || n <= 0) return '—';
  return n < 1000 ? Math.round(n) + 'ms' : (n / 1000).toFixed(1).replace(/\.0$/, '') + 's';
}
function formatRate(rate) {
  if (rate == null || rate === '') return '—';
  const n = Number(rate);
  if (!Number.isFinite(n) || n < 0) return '—';
  return n.toFixed(1) + 'tok/s';
}

/* ── 密钥门 ───────────────────────────────────────────────────────── */
function openKey() { $('keyVeil').classList.add('on'); setTimeout(() => $('keyInput').focus(), 60); }
$('btnKey').onclick = async () => {
  const v = $('keyInput').value.trim();
  if (!v) return;
  localStorage.setItem(LS_KEY, v);
  try {
    await api('overview');
    $('keyErr').hidden = true;
    $('keyVeil').classList.remove('on');
    start();
  } catch (e) { $('keyErr').hidden = false; }
};
$('keyInput').addEventListener('keydown', e => { if (e.key === 'Enter') $('btnKey').click(); });

/* ── 路由 ─────────────────────────────────────────────────────────── */
/* 积分包明细共享缓存：「积分构成」视图与首页「积分到期提醒」卡片共用同一份
   /panel/api/packages 数据（逐账号实时查上游，能省一次是一次）。声明在路由区
   是因为 go() 的初始调用就会触发首页卡片的渲染，必须先于它就位。 */
let lastPackages = null;
let lastPackagesAt = 0;
let expFetching = false;                       // 到期卡片在途标记（防重复打上游）
const EXP_FRESH_MS = 2 * 60 * 1000;            // 缓存新鲜窗口：2 分钟内复用

const TITLES = { accounts: '账号池', usage: '用量', packages: '积分构成', taskscenter: '任务中心', models: '模型与档位', config: '配置', proxies: '代理池', logs: '运行日志' };
function go(v) {
  view = v;
  document.querySelectorAll('.view').forEach(s => s.hidden = s.id !== 'view-' + v);
  document.querySelectorAll('.nav a').forEach(a => a.classList.toggle('on', a.dataset.view === v));
  $('ttl').textContent = TITLES[v];
  if (v === 'models' && !$('mdBody').children.length) loadModels();
  if (v === 'config') loadConfig();
  if (v === 'proxies') { loadOverview(true); loadProxies(); loadQuality(true); }
  if (v === 'logs') loadLogs();
  if (v === 'usage') loadUsage();
  if (v === 'packages') loadPackages();
  if (v === 'accounts') loadExpiry();
  if (v === 'taskscenter') reattachQueueView();
}
document.querySelectorAll('.nav a').forEach(a => a.onclick = e => { e.preventDefault(); go(a.dataset.view); history.replaceState(null, '', '#' + a.dataset.view); });
/* 首次进入延到本轮脚本求值之后再 go()。
   原因：go() 会同步触发视图的数据加载（loadUsage/loadLogs/loadPackages…），而这些
   函数读到的模块级 let/const（usageRateWarmAt、PK_* 等）在文件后半段才初始化——
   直接深链 #usage / #packages 打开页面时会踩 TDZ（"Cannot access 'x' before
   initialization"），表现为该页永远显示"读取失败"，而点导航进去一切正常。
   延迟 0ms 让整份脚本先求值完，是修这一类问题最省事也最不容易再犯的办法。 */
setTimeout(() => {
  const hash = (location.hash || '#accounts').slice(1);
  go(hash in TITLES ? hash : 'accounts');
}, 0);

/* ── 账号列表：最早到期批次 + 排序模式 ─────────────────────────────── */
/* credits_earliest_expiry / credits_earliest_remaining 是后端按批次聚合出的
   「最早到期的那批还剩多少」。已过期或剩余为空的批次不算有效信息（选号时它已经
   没得烧），展示与「预计顺序」排序共用本判定——否则会出现"显示了却没参与排序"
   或反之的错位。 */
function accEarliestExpiry(acc, now) {
  if (!acc) return null;
  const remaining = Number(acc.credits_earliest_remaining);
  if (!Number.isFinite(remaining) || remaining <= 0) return null;
  const ms = parseAPITime(acc.credits_earliest_expiry);
  if (!ms || ms <= Number(now == null ? Date.now() : now)) return null;
  return { ms, remaining };
}

function accEarliestText(exp) {
  // 单元格里只放「月-日 时:分 + 剩余」，完整时间在 title 里，避免把积分列撑爆。
  return '最早到期 ' + fmtLocalDateTime(exp.ms).slice(5) + ' · 剩 ' + exp.remaining;
}

/* 预计顺序 = 调度实际会先选谁：人工优先级降序，同优先级按最早到期升序（快过期先
   烧）；没有有效最早到期的账号没有到期紧迫感，排在同优先级末尾；最后用 uid 兜底，
   保证同一份数据多次渲染的顺序稳定可复现。不改动入参。 */
function accSortList(list, mode) {
  const out = [...(list || [])];
  if (mode !== 'eta') return out;
  const now = Date.now();
  const expOf = a => accEarliestExpiry(a, now);
  out.sort((a, b) => {
    const pa = Number((a && a.priority) || 0), pb = Number((b && b.priority) || 0);
    if (pa !== pb) return pb - pa;
    const ea = expOf(a), eb = expOf(b);
    if (ea && eb) { if (ea.ms !== eb.ms) return ea.ms - eb.ms; }
    else if (ea) return -1;
    else if (eb) return 1;
    return String((a && a.uid) || '').localeCompare(String((b && b.uid) || ''));
  });
  return out;
}

/* 账号列表排序规则（选择持久化在 localStorage，跨会话记住；默认保持后端顺序）。 */
const LS_ACC_SORT = 'accSortMode';
let accSortMode = localStorage.getItem(LS_ACC_SORT) || 'default';
if ($('accSort')) {
  $('accSort').value = accSortMode;
  if ($('accSort').value !== accSortMode) {          // localStorage 里存了废弃值：回落默认
    accSortMode = 'default';
    localStorage.setItem(LS_ACC_SORT, accSortMode);   // 不用 removeItem：harness 桩无此方法
  }
  $('accSort').onchange = () => {
    accSortMode = $('accSort').value;
    localStorage.setItem(LS_ACC_SORT, accSortMode);
    if (overviewData) renderAccounts(overviewData.accounts || []);
  };
}

/* ── 账号池 ───────────────────────────────────────────────────────── */
function renderAccounts(list) {
  const tb = $('accBody');
  list = accSortList(list, accSortMode);   // 顺序只由视图决定；后端返回顺序仍可回溯
  if (!list.length) {
    tb.innerHTML = '<tr><td colspan="9"><div class="empty"><div class="big">账号池是空的</div>点击右上角「添加账号」，用浏览器登录一个 WorkBuddy 账号</div></td></tr>';
    return;
  }
  // 有总额度（credits_total）→ 进度条按自身 剩余/总额 百分比；旧数据无总额 → 退回池内最高=100%
  const maxCred = Math.max(1, ...list.map(s => s.credits || 0));
  tb.innerHTML = list.map(s => {
    const bl = (new Date(s.breaker_until || 0) - Date.now()) / 1000;
    const dg = (new Date(s.degrade_until || 0) - Date.now()) / 1000;
    const cool = Math.max(s.cool_remaining_sec || 0, bl > 0 ? bl : 0, dg > 0 ? dg : 0);
    let cls = '', tag;
    if (s.disabled) { cls = 'off'; tag = '<span class="tag bad">已禁用</span>'; }
    else if (s.paused) { cls = 'off'; tag = '<span class="tag warn">已暂停选号</span>'; }
    else if (cool > 0) {
      cls = 'cool';
      const kind = bl > Math.max(s.cool_remaining_sec || 0, dg > 0 ? dg : 0) ? '熔断'
        : (dg > (s.cool_remaining_sec || 0) ? '连败降权' : (s.cool_kind === 'hard_credit' ? '积分冷却' : '限流冷却'));
      tag = '<span class="tag warn">' + kind + ' · ' + dur(cool) + '</span>';
    } else if (['network','upstream','expired','low_balance','full','reauth'].includes(s.health)) tag = '<span class="tag warn">' + esc(s.health_label) + '</span>';
    else tag = '<span class="tag ok">可用</span>';
    const health = s.health_label ? '<div class="hint">' + (s.health === 'model_limited' || s.health === 'reauth' ? esc(s.health_label) + ' · ' : '') + '并发 ' + Number(s.in_flight || 0) + '/' + (s.in_flight_limit || '∞') + '</div>' : '';
    const note = s.reason ? '<div class="hint" style="font-size:11.5px;color:var(--ink-3);margin-top:3px">' + esc(s.reason) + '</div>' : '';
    const rateLimits = rateLimitRowsHtml(s.rate_limited_models, Date.now());
    const short = s.uid.length > 16 ? s.uid.slice(0, 16) + '…' : s.uid;
    // 企业版不限量：上游 limitNum == -1，网关以 credits_total=-1 透出（见 upstream
    // enterpriseUnlimitedTotal）。此时剩余额度不参与展示，直接标「不限」。
    const unlimited = s.credits_total === -1;
    const cred = unlimited ? '不限'
      : (s.credits == null ? '—' : (s.credits_total > 0 ? s.credits + '<span class="of">/' + s.credits_total + '</span>' : String(s.credits)));
    const pct = unlimited ? 100
      : (s.credits_total > 0
        ? Math.min(100, Math.round((s.credits || 0) / s.credits_total * 100))
        : Math.round((s.credits || 0) / maxCred * 100));
    // 成本台账 tooltip（model_costs）：每模型实测单价（≤0 = 实测免费），运维据此
    // 看「为什么总选它」——免费号垄断 / 单价排序一眼可见。
    let credTip;
    if (unlimited) credTip = '企业版不限量（上游 limitNum=-1）';
    else if (s.credits_total > 0) {
      credTip = (s.enterprise ? '企业版剩余额度 ' : '剩余 ')
        + s.credits + ' / ' + (s.enterprise ? '分配 ' : '总额 ') + s.credits_total + '（' + pct + '%）';
    } else credTip = '积分（相对池内最高）';
    const costs = (s.model_costs || []).filter(c => c.model);
    if (costs.length) {
      credTip += '\n实测单价（credits/1K）：\n' + costs.map(c =>
        '  ' + c.model + '：' + (c.cost_per_1k <= 0 ? '免费' : c.cost_per_1k)).join('\n');
    }
    const frozen = s.disabled || cool > 0;
    const tu = s.token_usage || {};
    const req = tu.request_count || 0;
    const totalTok = formatTokenCount(tu.total_tokens);
    const totalTokUnit = totalTok === '—' ? '' : '<em>tok</em>';
    const latency = formatLatency(tu.last_latency_ms);
    const rate = formatRate(tu.last_tokens_per_second);
    const usageTitle = '最近一次：' + req + ' 次 / ' + totalTok + ' / 延迟 ' + latency + ' / ' + rate;
    const exp = accEarliestExpiry(s, Date.now());
    return '<tr class="' + cls + '" title="uid: ' + esc(s.uid) + '">' +
      '<td class="mark" aria-hidden="true"><i></i></td>' +
      '<td class="who"><div class="nm">' + (s.nickname ? esc(s.nickname) : '<span style="color:var(--ink-3)">未命名</span>') + (s.realm === 'global' ? ' <span class="realm-tag">国际版</span>' : '') + (s.enterprise ? ' <span class="realm-tag">企业版</span>' : '') + '</div><div class="id">' + esc(short) + '</div>' + accountRouteHTML(s.uid) + '</td>' +
      '<td>' + tag + health + note + rateLimits + '</td>' +
      '<td class="cred" title="' + esc(credTip) + '"><div class="n">' + cred + '</div><div class="bar"><i style="width:' + pct + '%"></i></div>' +
        (exp ? '<div class="exp" title="' + esc('最早到期批次 ' + fmtLocalDateTime(exp.ms) + '，该批剩余 ' + exp.remaining + ' 积分；已过期或剩余为空的批次不显示') + '">' + esc(accEarliestText(exp)) + '</div>' : '') +
      '</td>' +
      '<td class="num">' + (s.success_count || 0) + ' <span style="color:var(--ink-3)">/</span> <span style="color:var(--bad)">' + (s.err_total || 0) + '</span></td>' +
      '<td class="num">' + (s.in_flight || 0) + '</td>' +
      '<td class="num usage-cell" title="' + esc(usageTitle) + '"><span class="usage-line" aria-label="' + esc(usageTitle) + '">' +
        '<span class="usage-item usage-count"><b>' + req + '</b><em>次</em></span>' +
        '<span class="usage-item usage-total"><b>' + totalTok + '</b>' + totalTokUnit + '</span>' +
        '<span class="usage-item usage-latency"><b>' + latency + '</b></span>' +
        '<span class="usage-item usage-rate"><b>' + rate + '</b></span>' +
      '</span></td>' +
      '<td class="num" style="color:var(--ink-3)">' + ago(s.last_success) + '</td>' +
      '<td class="acts">' +
        '<button class="xs ghost" data-a="history" data-u="' + esc(s.uid) + '">历史</button>' +
        '<button class="xs ghost" data-a="priority" data-u="' + esc(s.uid) + '" data-priority="' + (s.priority || 0) + '" title="数值越大越优先；已有会话保持绑定">优先级 ' + (s.priority || 0) + '</button>' +
        // 企业版无个人成长体系（签到 400「企业账号不支持该操作」/ 成长任务 403）：
        // 不渲染「签到」「任务」按钮，只留「额度」——点它走 /balance，企业额度由
        // upstream 的 get-enterprise-user-usage 口径填充。
        (s.enterprise ? '' :
          '<button class="xs ghost" data-a="checkin" data-u="' + esc(s.uid) + '"' + (s.checkin_done ? ' title="今日已签到，点击只刷新余额"' : '') + '>' + (s.checkin_done ? '已签' : dailyPending(s.daily) ? '待确认' : '签到') + '</button>') +
        '<button class="xs ghost" data-a="balance" data-u="' + esc(s.uid) + '"' + (s.enterprise ? ' title="刷新企业版已分配额度（上游 get-enterprise-user-usage）"' : '') + '>' + (s.enterprise ? '额度' : '余额') + '</button>' +
        (s.enterprise ? '' :
          '<button class="xs ghost" data-a="tasks" data-u="' + esc(s.uid) + '">任务</button>') +
        (frozen ? '<button class="xs primary" data-a="revive" data-u="' + esc(s.uid) + '">解冻</button>'
                : (s.paused ? '<button class="xs primary" data-a="resume" data-u="' + esc(s.uid) + '">恢复选号</button>'
                            : '<button class="xs ghost" data-a="pause" data-u="' + esc(s.uid) + '" title="' + (s.enterprise ? '退出选号，但照常保活 / 刷新额度' : '退出选号，但照常签到 / 活跃上报 / 保活 / 刷新余额') + '">暂停选号</button>')) +
        (s.disabled ? '' : '<button class="xs ghost" data-a="disable" data-u="' + esc(s.uid) + '">禁用</button>') +
        '<button class="xs ghost danger" data-a="remove" data-u="' + esc(s.uid) + '">移除</button>' +
      '</td></tr>';
  }).join('');
}

// renderModelLocks 模型锁池：哪些模型不能用、锁了几个号、还要锁多久。
// 后端 model_locks 已按「整池不可用 → 没号可用 → 部分限流」排好序，这里只做展示。
function renderModelLocks(rows) {
  const tb = $('mlBody');
  if (!tb) return;
  const note = $('mlNote');
  if (!rows || !rows.length) {
    tb.innerHTML = '<tr><td colspan="8"><div class="empty">当前没有模型级限流 —— 所有模型均可选</div></td></tr>';
    if (note) note.textContent = '';
    return;
  }
  const STATE = { locked: ['bad', '整池不可用'], starved: ['warn', '没号可用'], partial: ['warn', '部分限流'] };
  const left = iso => {
    const ms = parseAPITime(iso);
    return ms ? dur(Math.max(0, Math.round((ms - Date.now()) / 1000))) : '—';
  };
  tb.innerHTML = rows.map(r => {
    const st = STATE[r.state] || ['mute', r.state || '—'];
    const realm = r.realm === 'global' ? '国际版' : '国内版';
    return '<tr>' +
      '<td>' + esc(r.model) + '</td>' +
      '<td><span class="realm-tag">' + realm + '</span></td>' +
      '<td><span class="tag ' + st[0] + '">' + st[1] + '</span></td>' +
      '<td class="num">' + (r.servable || 0) + ' / ' + (r.total || 0) + '</td>' +
      '<td class="num">' + (r.locked || 0) + '</td>' +
      '<td class="num">' + left(r.unlock_at || r.fully_unlock_at) + '</td>' +
      '<td class="num">' + left(r.fully_unlock_at) + '</td>' +
      '<td>' + (r.reason ? '<div class="note">' + esc(r.reason) + '</div>' : '—') + '</td>' +
      '</tr>';
  }).join('');
  if (note) {
    const bad = rows.filter(r => r.state === 'locked' || r.state === 'starved').length;
    note.textContent = bad ? bad + ' 个模型整池不可用' : rows.length + ' 个模型部分限流';
  }
}

function dailyPending(d) { return !!d && ['pending','retryable','sending'].includes(d.state); }
function operationText(ev) {
  const kinds = {checkin:'签到',login:'登录',import:'导入',refresh:'续期',balance:'余额',account:'账号',network:'网络',upstream:'上游',chat:'对话'};
  const states = {sending:'已发起',checked:'成功',already:'今日已签',pending:'待确认',retryable:'回执未确认',unsupported:'暂不支持',ended:'活动未开放或已结束',failed:'失败',success:'成功',recovered:'已恢复'};
  const award = ev.state === 'checked' ? (ev.credit == null ? ' · 收益未知' : ' · +' + ev.credit + ' 积分') : '';
  return (kinds[ev.kind] || '操作') + ' ' + (states[ev.state] || '未知') + award;
}
function dailySummary(rows) {
  let done=0, pending=0, credit=0, unknown=0;
  const counts = new Map();
  for (const s of rows) {
    const d = s.daily || {};
    if (d.probes || d.writes || d.checks) {
      const region = d.realm === 'global' ? '国际' : '国内';
      const c = counts.get(region) || [0,0,0];
      c[0] += (d.probes || 0); c[1] += (d.writes || 0); c[2] += (d.checks || 0);
      counts.set(region, c);
    }
    if (s.checkin_done) done++;
    if (dailyPending(d)) pending++;
    if (d.state === 'checked') {
      if (d.credit == null) unknown++; else credit += d.credit;
    }
  }
  if (!done && !pending && !counts.size) return '';
  const detail = Array.from(counts, ([k,c]) => ' · ' + k + '探查/提交/复查 ' + c.join('/')).join('');
  return '今日已签 ' + done + ' · 已确认新增 ' + credit + ' 积分' + (unknown ? ' · 收益未知 ' + unknown : '') + (pending ? ' · 待确认 ' + pending : '') + detail;
}
async function showAccountHistory(uid) {
  const {events} = await api('accounts/' + encodeURIComponent(uid) + '/history');
  $('accountEvents').textContent = (events || []).map(ev => (ev.at ? new Date(ev.at).toLocaleString() : '时间未知') + '  ' + operationText(ev)).join('\n') || '暂无记录';
  $('accountHistory').showModal();
}

async function loadOverview(quiet) {
  try {
    const d = await api('overview');
    overviewData = d;
    $('sTotal').textContent = d.total;
    $('sHealthy').textContent = d.healthy;
    $('sCooling').textContent = d.cooling;
    $('sDisabled').textContent = d.disabled;
    // 暂停选号单列（issue #125）：它只关选号、照常签到保活，与禁用是两种状态。
    if ($('sPaused')) $('sPaused').textContent = d.paused == null ? '-' : d.paused;
    const remSum = (d.accounts || []).reduce((a, s) => a + (s.credits || 0), 0);
  const totSum = (d.accounts || []).reduce((a, s) => a + (s.credits_total || 0), 0);
  $('sCredits').textContent = totSum > 0 ? remSum + ' / ' + totSum : remSum;
    $('sSticky').textContent = d.sticky_sessions;
    $('navSub').textContent = 'v' + d.version;
    $('navVer').textContent = 'v' + d.version;
    $('navRedis').textContent = d.redis_mode === 'upstash' ? 'Redis 镜像' : '本地内存';
    $('navState').textContent = d.healthy > 0 ? '服务正常' : (d.total ? '无可用账号' : '待添加账号');
    const p = $('navPulse');
    p.className = 'pulse' + (d.healthy > 0 ? '' : (d.total ? ' warn' : ' bad'));
    $('accNote').textContent = [d.in_flight_full ? d.in_flight_full + ' 个账号在途占满' : '', dailySummary(d.accounts || [])].filter(Boolean).join(' · ');
    const up = Math.floor(d.uptime_sec);
    $('subMeta').textContent = '运行 ' + (up >= 86400 ? Math.floor(up / 86400) + ' 天 ' : '') + Math.floor(up % 86400 / 3600) + ' 时 ' + Math.floor(up % 3600 / 60) + ' 分';
    renderAccounts(d.accounts || []);
    renderModelLocks(d.model_locks);
  } catch (e) { if (!quiet) toast(e.message, 'err'); }
}

$('accBody').addEventListener('click', async ev => {
  const b = ev.target.closest('button[data-a]');
  if (!b) return;
  const u = b.dataset.u, a = b.dataset.a;
  let priority;
  if (a === 'priority') {
    const value = prompt('调度优先级（0–100，数值越大越优先；已有会话保持绑定）', b.dataset.priority || '0');
    if (value === null) return;
    if (!/^\d+$/.test(value.trim()) || Number(value) > 100) {
      toast('优先级必须是 0–100 的整数', 'err');
      return;
    }
    priority = Number(value);
  }
  if (a === 'remove' && !confirm('移除账号将删除池状态与 auths/ 下的凭证文件，且不可恢复。确认移除？')) return;
  if (a === 'disable' && !confirm('禁用后该账号不再参与选号（保号任务默认也跳过），需手动解冻才能恢复。若只是想临时让位、仍要保号，请改用「暂停选号」。确认禁用？')) return;
  b.disabled = true;
  try {
    if (a === 'priority') {
      await api('accounts/' + encodeURIComponent(u) + '/priority', { method: 'POST', body: JSON.stringify({ priority }) });
      toast('优先级已更新为 ' + priority, 'ok');
    } else if (a === 'history') {
      await showAccountHistory(u);
    } else if (a === 'checkin') {
      const r = await api('accounts/' + encodeURIComponent(u) + '/checkin', { method: 'POST' });
      const result = operationText({kind:'checkin',state:r.checkin_state,credit:r.checkin_credit});
      toast(result + (r.balance_error ? '，' + r.balance_error : r.credits != null ? '，余额 ' + r.credits : ''), r.checkin_done && !r.balance_error ? 'ok' : 'err');
    } else if (a === 'balance') {
      const r = await api('accounts/' + encodeURIComponent(u) + '/balance', { method: 'POST' });
      toast('余额已更新：' + r.credits + (r.credits_total > 0 ? ' / ' + r.credits_total : ''), 'ok');
    } else if (a === 'revive') {
      await api('accounts/' + encodeURIComponent(u) + '/revive', { method: 'POST' });
      toast('已解冻', 'ok');
    } else if (a === 'disable') {
      await api('accounts/' + encodeURIComponent(u) + '/disable', { method: 'POST' });
      toast('已禁用', 'ok');
    } else if (a === 'pause') {
      await api('accounts/' + encodeURIComponent(u) + '/pause', { method: 'POST' });
      toast('已暂停选号（签到 / 保活照常）', 'ok');
    } else if (a === 'resume') {
      await api('accounts/' + encodeURIComponent(u) + '/resume', { method: 'POST' });
      toast('已恢复选号', 'ok');
    } else if (a === 'tasks') {
      openTasks(u);
    } else if (a === 'remove') {
      const r = await api('accounts/' + encodeURIComponent(u) + '/remove', { method: 'POST' });
      toast(r.file_error ? '已移除（凭证文件删除失败：' + r.file_error + '）' : '已移除', 'ok');
    }
  } catch (e) { toast(e.message, 'err'); }
  finally { b.disabled = false; loadOverview(true); }
});

$('btnCheckinAll').onclick = async () => {
  try { await api('checkin_all', { method: 'POST' }); toast('全部签到已开始，结果见日志', 'ok'); }
  catch (e) { toast(e.message, 'err'); }
};
$('btnKeepaliveAll').onclick = async () => {
  try { await api('keepalive_all', { method: 'POST' }); toast('全部保活已开始，结果见日志', 'ok'); }
  catch (e) { toast(e.message, 'err'); }
};
$('btnTravelAll').onclick = async () => {
  try { await api('travel_all', { method: 'POST' }); toast('旅行巡检已开始（含领养链路），结果见日志', 'ok'); }
  catch (e) { toast(e.message, 'err'); }
};
$('btnActivityAll').onclick = async () => {
  try { await api('activity_all', { method: 'POST' }); toast('活跃上报已开始，结果见日志', 'ok'); }
  catch (e) { toast(e.message, 'err'); }
};

/* ── 模型 ─────────────────────────────────────────────────────────── */
/* 实测上限标注：scripts/probe_max_tokens.py --panel-out 写入探测结果，
   /panel/api/model_probes 只读透传。探测键带域前缀（cn:glm-5.2），模型表
   显示裸名，按「精确命中或 :后缀」关联。无数据时本列退回上游声称值。 */
function fmtK(n) { n = Number(n || 0); return n >= 1000 ? Math.round(n / 1000) + 'K' : String(n); }
function probeDays(ts) {
  if (!ts) return null;
  const t = new Date(String(ts).replace(' ', 'T'));
  const d = (Date.now() - t.getTime()) / 86400000;
  return isNaN(d) ? null : Math.floor(d);
}
function outCell(m, pr) {
  if (!pr) return '<td class="num">' + (m.max_output_tokens ? fmtK(m.max_output_tokens) : '—') + '</td>';
  const tip = '声称 ' + (pr.claimed ? fmtK(pr.claimed) : '?') + ' · 实测 ' + (pr.measured ? fmtK(pr.measured) : '?') +
    (pr.note ? ' · ' + pr.note : '') + (pr.tested_at ? ' · 探测于 ' + pr.tested_at : '');
  const days = probeDays(pr.tested_at);
  const stale = days !== null && days > 30 ? ' · ' + days + ' 天前' : '';
  if (pr.verdict === 'clamped' && pr.measured) {
    if (pr.claimed && pr.measured < pr.claimed) {
      const x = pr.claimed / pr.measured;
      const xs = (x >= 10 ? Math.round(x) : Math.round(x * 10) / 10) + '×';
      return '<td class="num" title="' + esc(tip) + '"><span style="color:var(--warn);font-weight:600">' +
        fmtK(pr.measured) + ' ⚠</span><div class="note">钳制 ' + xs + stale + '</div></td>';
    }
    return '<td class="num" title="' + esc(tip) + '"><span style="color:var(--ok)">' + fmtK(pr.measured) +
      (pr.claimed && pr.measured > pr.claimed ? ' ↑' : ' ✓') + '</span></td>';
  }
  if (pr.verdict === 'at_least' && pr.measured)
    return '<td class="num" title="' + esc(tip) + '"><span style="color:var(--ink-3)">≥' + fmtK(pr.measured) + '</span></td>';
  return '<td class="num" title="' + esc(tip) + '"><span style="color:var(--ink-3)">?</span><div class="note">未测出' + stale + '</div></td>';
}

/* rateCell 倍率列：牌价 vs 生效价。上游 credits 是牌价（转正后基准倍率），
   modelPromotions 给当前生效折扣（限时免费 factor=0 / 夜间五折 0.5 等）——
   WorkBuddy 客户端显示的正是生效价。有折扣：生效价大字 + 标签 + 划线牌价，
   悬停带时段说明；无 factor 只有标签（错峰类）：牌价 + 标签。 */
function rateCell(m) {
  const tip = m.promo_note ? ' title="' + esc(m.promo_note) + '"' : '';
  if (m.promo_factor != null && m.promo_credits) {
    const base = m.credits ? ' <s style="color:var(--ink-3);font-size:11.5px">' + esc(m.credits) + '</s>' : '';
    const label = m.promo_label ? ' <span class="tag ok">' + esc(m.promo_label) + '</span>' : '';
    return '<span' + tip + ' style="cursor:help"><b>' + esc(m.promo_credits) + '</b>' + label + base + '</span>';
  }
  if (m.promo_label) {
    return '<span' + tip + ' style="cursor:help">' + (m.credits ? esc(m.credits) : '—') +
      ' <span class="tag warn">' + esc(m.promo_label) + '</span></span>';
  }
  return m.credits ? esc(m.credits) : '—';
}

async function loadModels() {
  const tb = $('mdBody');
  tb.innerHTML = '<tr><td colspan="7"><div class="empty">正在向上游查询…</div></td></tr>';
  try {
    // 探测数据是可选增强：拉取失败不影响模型列表本身
    const [d, pr] = await Promise.all([api('models'), api('model_probes').catch(() => ({}))]);
    mdAll = d.models || [];
    mdProbes = pr.probes || {};
    if (!mdAll.length) {
      tb.innerHTML = '<tr><td colspan="7"><div class="empty">上游未返回模型</div></td></tr>';
      $('mdCount').textContent = '';
      $('mdNote').textContent = '上游未返回模型';
      return;
    }
    // 探测键带域前缀（cn:glm-5.2），模型表显示裸名，按「精确命中或 :后缀」关联。
    const probeKeys = Object.keys(mdProbes);
    mdProbeOf = id => mdProbes[id] || mdProbes[probeKeys.find(k => k.endsWith(':' + id))];
    const hit = mdAll.filter(m => mdProbeOf(m.id)).length;
    $('mdNote').textContent = mdAll.length + ' 个模型 · 已刷新降级缓存' + (hit ? ' · ' + hit + ' 个有实测上限' : '');
    renderModels();
  } catch (e) {
    mdAll = [];
    tb.innerHTML = '<tr><td colspan="7"><div class="empty">' + esc(e.message) + '</div></td></tr>';
    $('mdCount').textContent = '';
  }
}

/* ── 模型筛选（按条件查询）───────────────────────────────────────────
   模型目录一次拉全（几十条），筛选与排序全部在前端完成：改条件零延迟，且不会
   因为调一次筛选就打一次上游——/panel/api/models 是直连上游的实时查询，很贵。
   条件之间是 AND；每个条件为空即不参与判定。 */
// mdRateValue 当前生效的积分倍率数值：优先促销价（限时免费 = 0），无倍率记为
// Infinity 排到最后（排序时"没有价格"不该冒充最便宜）。
function mdRateValue(m) {
  const raw = (m.promo_credits != null && m.promo_credits !== '') ? m.promo_credits : m.credits;
  const n = parseFloat(String(raw == null ? '' : raw).replace(/[^\d.]/g, ''));
  return Number.isFinite(n) ? n : Infinity;
}

// mdSearchText 参与关键字搜索的字段（ID / 展示名 / 厂商 / 描述 / 标签）。
function mdSearchText(m) {
  return [m.id, m.name, m.vendor, m.description, (m.tags || []).join(' ')]
    .filter(Boolean).join(' ').toLowerCase();
}

// mdMatch 单个模型是否满足全部筛选条件。
function mdMatch(m, f) {
  f = f || mdFilter;
  if (f.q) {
    const text = mdSearchText(m);
    // 空格分词后逐个匹配：多关键词是 AND，便于"cn 视觉"这类组合查询。
    for (const kw of f.q.toLowerCase().split(/\s+/).filter(Boolean)) {
      if (!text.includes(kw)) return false;
    }
  }
  if (f.realm && !String(m.id || '').startsWith(f.realm + ':')) return false;
  if (f.cap === 'tool' && !m.supports_tool_call) return false;
  if (f.cap === 'vision' && !m.supports_images) return false;
  if (f.cap === 'reasoning' && !m.supports_reasoning) return false;
  if (f.cap === 'default' && !m.is_default) return false;
  if (f.effort === 'off') {
    if (!m.can_disable_thinking) return false;
  } else if (f.effort && !(m.supported_efforts || []).includes(f.effort)) {
    return false;
  }
  const factor = m.promo_factor == null ? null : Number(m.promo_factor);
  if (f.promo === 'promo' && factor == null && !m.promo_label) return false;
  if (f.promo === 'free' && !(factor === 0)) return false;
  if (f.promo === 'discount' && !(factor != null && factor > 0)) return false;
  return true;
}

// mdSortList 按当前排序条件返回新数组（不改动入参，保持上游原始顺序可回溯）。
function mdSortList(list, f) {
  f = f || mdFilter;
  const out = list.slice();
  const num = v => { const n = Number(v || 0); return Number.isFinite(n) ? n : 0; };
  if (f.sort === 'rate') out.sort((a, b) => mdRateValue(a) - mdRateValue(b));
  else if (f.sort === 'context') out.sort((a, b) => num(b.context_length) - num(a.context_length));
  else if (f.sort === 'output') out.sort((a, b) => num(b.max_output_tokens) - num(a.max_output_tokens));
  else if (f.sort === 'name') out.sort((a, b) => String(a.id || '').localeCompare(String(b.id || '')));
  return out;
}

// mdRowHtml 单个模型行（纯渲染，便于独立测试）。
function mdRowHtml(m, pr) {
  const eff = (m.supported_efforts || []).slice();
  if (m.can_disable_thinking && eff.length && !eff.includes('off')) eff.push('off（可关）');
  const effs = eff.length ? eff.map(e => '<span class="tag warn">' + esc(e) + '</span>').join(' ')
    : '<span style="color:var(--ink-3);font-size:12.5px">' + (m.supports_reasoning ? '固定档 · 默认 ' + esc(m.default_effort || '?') : '不支持思考') + '</span>';
  // 能力徽标：默认模型 / 工具调用 / 视觉 / 纯推理（上游目录全字段透出，缺失不显示）
  const caps = [];
  if (m.is_default) caps.push('<span class="tag ok">默认</span>');
  if (m.supports_tool_call) caps.push('<span class="tag warn">工具</span>');
  if (m.supports_images) caps.push('<span class="tag warn">视觉</span>');
  if (m.supports_reasoning && !m.can_disable_thinking) caps.push('<span class="tag warn">思考常开</span>');
  const capHtml = caps.length ? '<div class="id" style="margin-top:2px">' + caps.join(' ') + '</div>' : '';
  const tip = m.description ? ' title="' + esc(m.description) + '"' : '';
  return '<tr><td class="mark" aria-hidden="true"><i></i></td><td class="who"' + tip + '><div class="nm">' + esc(m.id) + '</div><div class="id">' + esc(m.name || '') + '</div>' + capHtml + '</td>' +
    '<td class="num">' + rateCell(m) + '</td>' +
    '<td>' + (m.default_effort ? '<span class="tag ok">' + esc(m.default_effort) + '</span>' : '<span style="color:var(--ink-3)">—</span>') + '</td>' +
    '<td class="efs" style="white-space:normal">' + effs + '</td>' +
    '<td class="num">' + (m.context_length ? Math.round(m.context_length / 1000) + 'K' : '—') + '</td>' +
    outCell(m, pr) + '</tr>';
}

function renderModels() {
  const tb = $('mdBody');
  const list = mdSortList(mdAll.filter(m => mdMatch(m)));
  if (!list.length) {
    tb.innerHTML = '<tr><td colspan="7"><div class="empty">没有符合当前筛选条件的模型</div></td></tr>';
  } else {
    tb.innerHTML = list.map(m => mdRowHtml(m, mdProbeOf(m.id))).join('');
  }
  const filtered = list.length !== mdAll.length;
  $('mdCount').textContent = !mdAll.length ? ''
    : filtered ? '命中 ' + list.length + ' / ' + mdAll.length + ' 个模型'
    : mdAll.length + ' 个模型';
  $('mdCount').className = filtered ? 'note src-off' : 'note';
}

function resetModelFilter() {
  mdFilter = { q: '', realm: '', cap: '', effort: '', promo: '', sort: 'default' };
  $('mdQ').value = ''; $('mdRealm').value = ''; $('mdCap').value = '';
  $('mdEffort').value = ''; $('mdPromo').value = ''; $('mdSort').value = 'default';
  renderModels();
}

// 筛选控件：输入框防抖 120ms（长列表逐字符重排不必每键一次），下拉即时。
let mdQTimer = null;
$('mdQ').oninput = () => {
  clearTimeout(mdQTimer);
  mdQTimer = setTimeout(() => { mdFilter.q = $('mdQ').value.trim(); renderModels(); }, 120);
};
for (const [id, key] of [['mdRealm', 'realm'], ['mdCap', 'cap'], ['mdEffort', 'effort'], ['mdPromo', 'promo'], ['mdSort', 'sort']]) {
  const el = $(id);
  if (!el) continue;
  el.onchange = () => { mdFilter[key] = el.value; renderModels(); };
}
$('mdReset').onclick = resetModelFilter;
$('btnModels').onclick = loadModels;

/* ── 日志（频道：全部/任务/对话/系统） ─────────────────────────────── */
let logCh = 'all';
$('logChips').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-ch]');
  if (!b) return;
  logCh = b.dataset.ch;
  document.querySelectorAll('#logChips .chip').forEach(c => c.classList.toggle('on', c === b));
  loadLogs();
});
async function loadLogs() {
  const box = $('logBox');
  const atEnd = box.scrollTop + box.clientHeight >= box.scrollHeight - 24;
  const limit = ($('reqLimit') && $('reqLimit').value) || 100;
  // 时间范围由归档侧过滤（不是前端筛已拉取的条目）：区间落在更早的时间段时，
  // 「最近 N 条」里根本不会有那些记录，必须让服务端按时间取。
  const rq = trangeQuery('reqRange', false);
  rq.set('limit', limit);
  try {
    const [d, metrics, requestRows] = await Promise.all([
      api('logs'),
      api('request_metrics').catch(() => ({})),
      api('request_logs?' + rq.toString()).catch(() => ({ entries: [] })),
    ]);
    // 归档开启时以归档为准——「区间内没有记录」是一个真实结果，不能回落成内存里
    // 的最近 100 条（那会把筛选条件之外、时间范围之外的请求显示出来）。
    // 只有归档关闭时才回落到内存指标，保证没有归档的部署仍能看到最近请求。
    const archiveOn = !!(metrics && metrics.archive && metrics.archive.enabled);
    const recent = archiveOn ? (requestRows.entries || []) : (metrics.recent || []);
    renderRequestMetrics(metrics, recent);
    const entries = (d.entries || []).filter(e => logCh === 'all' || e.ch === logCh);
    box.innerHTML = entries.length
      ? entries.map(e => {
        const lvl = /error|失败|错误/.test(e.text) ? ' e' : /warn|冷却|熔断/.test(e.text) ? ' w' : '';
        const t = e.ts ? new Date(e.ts).toLocaleTimeString('zh-CN', { hour12: false }) : '';
        const ch = logCh === 'all' ? '<i class="lch c-' + esc(e.ch) + '">' + ({ task: '任务', chat: '对话', sys: '系统' }[e.ch] || e.ch) + '</i>' : '';
        return '<span class="ln' + lvl + '">' + ch + esc(t + ' ' + e.text) + '</span>';
      }).join('')
      : '<span style="color:var(--ink-3)">暂无日志</span>';
    if (logPin && atEnd) box.scrollTop = box.scrollHeight;
    const counts = {};
    for (const e of (d.entries || [])) counts[e.ch] = (counts[e.ch] || 0) + 1;
    $('logNote').textContent = logCh === 'all'
      ? '任务 ' + (counts.task || 0) + ' · 对话 ' + (counts.chat || 0) + ' · 系统 ' + (counts.sys || 0)
      : (logCh === 'task' ? '任务' : logCh === 'chat' ? '对话' : '系统') + ' ' + entries.length + ' 行';
  } catch (e) { /* 概览已提示 */ }
}

function renderRequestMetrics(m, entries) {
  m = m || {};
  const a = m.archive || {};
  $('reqSummary').textContent =
    '已完成 ' + fmtTok(m.completed) +
    ' · 成功 ' + (m.success_rate == null ? '—' : Number(m.success_rate).toFixed(1) + '%') +
    ' · HTTP ' + (m.http_success_rate == null ? '—' : Number(m.http_success_rate).toFixed(1) + '%') +
    ' · 平均 ' + fmtMs(m.avg_duration_ms) +
    ' · 进行中 ' + String(m.in_flight || 0);
  $('reqNote').textContent = a.enabled
    ? 'JSONL 归档 ' + fmtBytes(a.bytes) + (a.dropped_writes ? ' · 丢弃 ' + a.dropped_writes + ' 条' : '') +
      (a.last_error ? ' · 错误：' + a.last_error : '')
    : '仅内存指标，JSONL 归档已关闭';

  reqEntries = entries || [];
  renderRequestTable();
}

/* reqMatch 请求记录筛选：q 对 IP/UA/模型/账号/请求 ID 做空格分词的 AND 包含匹配，
   outcome 精确匹配。两者都在已拉取的条目上做（最多 1000 条），不发新请求。 */
function reqMatch(e, f) {
  f = f || reqFilter;
  if (f.outcome && String(e && e.outcome || '') !== f.outcome) return false;
  if (f.q) {
    const text = [e && e.client_ip, e && e.user_agent, e && e.model, e && e.account, e && e.request_id]
      .filter(Boolean).join(' ').toLowerCase();
    for (const kw of f.q.toLowerCase().split(/\s+/).filter(Boolean)) {
      if (!text.includes(kw)) return false;
    }
  }
  return true;
}

function reqOutcomeTag(e) {
  const outcome = String(e && e.outcome || '');
  const label = { success: '成功', http_error: 'HTTP 错误', stream_error: '流错误', interrupted: '中断' }[outcome] || outcome || '—';
  const cls = outcome === 'success' ? 'ok'
    : outcome === 'interrupted' ? 'warn'
    : outcome ? 'bad' : 'mute';
  return '<span class="tag ' + cls + '">' + esc(String(e && e.status || '—') + ' ' + label) + '</span>';
}

function reqTokenCell(e) {
  const total = Number(e && e.total_tokens || 0) ||
    (Number(e && e.prompt_tokens || 0) + Number(e && e.completion_tokens || 0));
  return total ? fmtTok(total) : '—';
}

function reqCreditCell(e) {
  if (!e || !e.credit_known) return '<span class="muted">—</span>';
  const v = Number(e.credit);
  return Number.isFinite(v) ? trimFixed(v.toFixed(2)) : '<span class="muted">—</span>';
}

/* renderRequestTable 渲染请求记录表。来源列是这一版的重点：IP 用等宽字体方便扫，
   UA 单行截断（完整值在 title 里，行本身用 requestLogText 作 tooltip）。 */
function renderRequestTable() {
  const list = reqEntries.filter(e => reqMatch(e));
  const tb = $('reqBody');
  if (!tb) return;
  tb.innerHTML = list.map(e => {
    const when = e && e.time ? new Date(e.time).toLocaleTimeString('zh-CN', { hour12: false }) : '—';
    const ip = e && e.client_ip ? e.client_ip : '';
    const ua = e && e.user_agent ? e.user_agent : '';
    const rid = e && e.request_id ? e.request_id : '';
    return '<tr title="' + esc(requestLogText(e)) + '">' +
      '<td class="num">' + esc(when) + '</td>' +
      '<td>' + reqOutcomeTag(e) + '</td>' +
      '<td>' + esc(e && e.model || '—') + '</td>' +
      '<td>' + esc(e && e.account || '—') + '</td>' +
      '<td>' + (ip ? '<span class="clip ip" title="' + esc(ip) + '">' + esc(ip) + '</span>' : '<span class="muted">—</span>') + '</td>' +
      '<td>' + (ua ? '<span class="clip" title="' + esc(ua) + '">' + esc(ua) + '</span>' : '<span class="muted">—</span>') + '</td>' +
      '<td class="num">' + fmtMs(e && e.duration_ms) + (e && e.transfers && e.transfers.length ? '<details><summary>传输明细</summary><div style="white-space:normal;min-width:12em;max-width:22em;text-align:left">' + esc(transferText(e)) + '</div></details>' : '') + '</td>' +
      '<td class="num">' + reqTokenCell(e) + '</td>' +
      '<td class="num">' + reqCreditCell(e) + '</td>' +
      '<td>' + (rid ? '<span class="clip rid" title="' + esc(rid) + '">' + esc(rid) + '</span>' : '<span class="muted">—</span>') + '</td>' +
      '</tr>';
  }).join('') || '<tr><td colspan="10" class="empty">' +
      (reqEntries.length ? '没有符合当前筛选条件的请求记录' : '暂无请求记录') + '</td></tr>';

  const filtered = list.length !== reqEntries.length;
  // 归档里的旧条目没有来源字段（该功能上线前写入）：这时提示开关/历史原因，
  // 而不是让人以为筛选坏了。
  const hasSource = reqEntries.some(e => e && (e.client_ip || e.user_agent));
  $('reqCount').textContent = !reqEntries.length ? ''
    : (filtered ? '命中 ' + list.length + ' / ' + reqEntries.length + ' 条' : reqEntries.length + ' 条') +
      (hasSource ? '' : ' · 来源未记录');
  $('reqCount').className = (filtered || !hasSource) ? 'note src-off' : 'note';
}

/* 请求记录筛选控件。搜索框防抖 150ms：最多 1000 行重渲染，不必每键一次。
   这段顶层绑定放在 requestLogText 之前，是为了让"纯函数切片"式前端测试
   （slice requestLogText → fmtBytes）只拿到无副作用的格式化函数。 */
let reqQTimer = null;
if ($('reqQ')) $('reqQ').oninput = () => {
  clearTimeout(reqQTimer);
  reqQTimer = setTimeout(() => { reqFilter.q = $('reqQ').value.trim(); renderRequestTable(); }, 150);
};
if ($('reqOutcome')) $('reqOutcome').onchange = () => {
  reqFilter.outcome = $('reqOutcome').value;
  renderRequestTable();
};
if ($('reqLimit')) $('reqLimit').onchange = loadLogs;
if ($('btnReqReload')) $('btnReqReload').onclick = loadLogs;
// 时间范围：默认「全部历史」——请求记录页的历史行为就是"取最近 N 条"，
// 加一个默认收窄的区间会让打开页面时看到的条数凭空变少。
if ($('reqRange')) trangeBind('reqRange', loadLogs, '0');

function requestLogText(e) {
  const when = e && e.time ? new Date(e.time).toLocaleTimeString('zh-CN', { hour12: false }) : '—';
  const outcomeLabel = { success: '成功', http_error: 'HTTP 错误', stream_error: '流错误', interrupted: '中断' };
  const token = Number(e && e.total_tokens || 0) ||
    (Number(e && e.prompt_tokens || 0) + Number(e && e.completion_tokens || 0));
  let credit = 'credit —';
  if (e && e.credit_known) {
    const value = Number(e.credit);
    if (Number.isFinite(value)) credit = String(Number(value.toFixed(2))) + ' credit';
  }
  return [
    when,
    String(e && e.status || '—') + ' ' + (outcomeLabel[e && e.outcome] || (e && e.outcome) || '—'),
    e && e.model || '—',
    e && e.account || '—',
    e && e.client_ip || '—',
    e && e.user_agent || '—',
    fmtMs(e && e.duration_ms),
    transferText(e),
    fmtTok(token) + ' tok',
    credit,
    cacheRateText(e && e.cache_hit_tokens, e && e.cache_miss_tokens) === '—' ? '' : '命中 ' + cacheRateText(e && e.cache_hit_tokens, e && e.cache_miss_tokens),
    e && e.request_id || '—',
  ].filter(Boolean).join(' | ');
}

function transferText(e) {
  if (!e || !Array.isArray(e.transfers) || !e.transfers.length) return '';
  const ms = v => v == null ? '—' : v + ' ms';
  let sent = 0, saved = 0, complete = 0;
  const parts = e.transfers.map((a, i) => {
    const ok = a.write_ok === true && a.wire_bytes != null;
    if (ok) { sent += a.wire_bytes; saved += a.saved_bytes || 0; complete++; }
    const gain = ok && a.raw_bytes > 0 ? ' (节省 ' + (100 * (a.saved_bytes || 0) / a.raw_bytes).toFixed(1) + '%)' : '';
    return '#' + (i+1) + ' 调度 ' + ms(a.schedule_ms) + ' · 连接 ' + (a.reused ? '复用' : ms(a.connect_ms)) +
      ' · 压缩 ' + ms(a.compression_ms) + ' · 上传 ' + ms(a.upload_ms) + ' · 上游等待 ' + ms(a.wait_ms) + ' · 首字节 ' + ms(a.first_byte_ms) +
      ' · 首事件 ' + ms(a.first_event_ms) + ' · 流式传输 ' + ms(a.stream_ms) + ' · 总计 ' + ms(a.elapsed_ms) + ' · 正文 ' + (a.raw_bytes ?? '—') + ' → ' + (ok ? a.wire_bytes : '未知') + ' B' + gain;
  });
  return ['入口 ' + (e.input_bytes ?? '—') + ' B', ...parts, complete ? '完整上传合计 ' + sent + ' B，节省 ' + saved + ' B' : '上传量未知'].join(' | ');
}

/* 缓存命中率纯文本（issue #92）：requestLogText 与积分表/kpi 卡共用。
   自包含（不依赖 trimFixed）：前端纯函数切片测试只截取本段。 */
function cacheRateText(hit, miss) {
  const h = Number(hit || 0), m = Number(miss || 0), total = h + m;
  if (!total) return '—';
  return String(Math.round(h / total * 1000) / 10) + '%';
}

function fmtBytes(bytes) {
  const n = Number(bytes || 0);
  if (n < 1024) return n + ' B';
  if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB';
  return (n / 1024 / 1024).toFixed(1) + ' MB';
}
$('btnLogPin').onclick = () => {
  logPin = !logPin;
  $('btnLogPin').textContent = '自动滚动：' + (logPin ? '开' : '关');
};

/* ── 配置 ─────────────────────────────────────────────────────────── */
const CFG_MAP = {
  listen: ['listen'], api_key: ['api_key'],
  package_detail_limit: ['panel', 'package_detail_limit'],
  checkin_hours: ['schedule', 'checkin_hours'], checkin_enabled: ['schedule', 'checkin_enabled'], growth_hours: ['schedule', 'growth_hours'], growth_enabled: ['schedule', 'growth_enabled'],
  travel_hours: ['schedule', 'travel_hours'], travel_enabled: ['schedule', 'travel_enabled'],
  activity_hours: ['schedule', 'activity_hours'], activity_enabled: ['schedule', 'activity_enabled'],
  maintenance_window: ['schedule','maintenance_window'], refresh_within_hours: ['schedule','refresh_within_hours'], global_checkin: ['schedule','global_checkin'],
  keepalive_hours: ['schedule', 'keepalive_hours'], keepalive_enabled: ['schedule', 'keepalive_enabled'],
  balance_refresh_enabled: ['schedule', 'balance_refresh_enabled'], balance_refresh_minutes: ['schedule', 'balance_refresh_minutes'],
  include_disabled_in_tasks: ['schedule', 'include_disabled_in_tasks'],
  max_in_flight: ['pool', 'max_in_flight'], max_in_flight_global: ['pool', 'max_in_flight_global'],
  strict_cooldown: ['pool', 'strict_cooldown'],
  account_device_token_only: ['upstream', 'account_device_token_only'],
  isolate_account_connections: ['egress', 'isolate_account_connections'],
  breaker_threshold: ['pool', 'breaker_threshold'],
  degrade_threshold: ['pool', 'degrade_threshold'], degrade_cooldown: ['pool', 'degrade_cooldown'],
  degrade_cooldown_max: ['pool', 'degrade_cooldown_max'],
  cost_explore_interval: ['pool', 'cost_explore_interval'],
  credit_floor: ['pool', 'credit_floor'],
  proxy_speed_routing: ['pool', 'proxy_speed_routing'], proxy_large_body_kib: ['pool', 'proxy_large_body_kib'],
  expiry_strategy: ['pool', 'expiry_strategy'], expiring_soon: ['pool', 'expiring_soon'],
  model_busy_max_retries: ['server', 'model_busy_max_retries'],
  soft_rate: ['cooldown', 'soft_rate'], soft_rate_max: ['cooldown', 'soft_rate_max'],
  breaker_cooldown: ['pool', 'breaker_cooldown'], breaker_cooldown_max: ['pool', 'breaker_cooldown_max'],
  idle_weight_per_hour: ['pool', 'idle_weight_per_hour'], idle_weight_max: ['pool', 'idle_weight_max'],
  ttl: ['session_sticky', 'ttl'],
  timeout_seconds: ['upstream', 'timeout_seconds'], header_timeout_seconds: ['upstream', 'header_timeout_seconds'],
  idle_timeout_seconds: ['upstream', 'idle_timeout_seconds'], user_agent: ['upstream', 'user_agent'],
  prompt_mode: ['prompt', 'mode'], prompt_file: ['prompt', 'file'],
  chat_gzip: ['features', 'chat_gzip'], gzip_min_bytes: ['features', 'gzip_min_bytes'], gzip_savings_pct: ['features', 'gzip_savings_pct'],
  sanitize_blacklist_fingerprints: ['features', 'sanitize_blacklist_fingerprints'],
  session_sticky_enabled: ['session_sticky', 'enabled'],
  request_client_info: ['logging', 'request_client_info'],
};
/* 「覆盖型」文本字段：空串本身是有意义的取值（= 回落到内置默认），必须照发。
 *
 * 其余文本字段保持「空 = 不下发」的既有语义——那是防误清空的保护，不是 bug：
 * 表单里某个框没填，通常意味着"没改"，把它当成"请清空"会静默抹掉配置。
 *
 * 但覆盖型字段正好相反：清空 = 明确要求回到默认。漏发它们会让面板显示"已保存"
 * 而值其实没变（issue #102 附带发现 2：user_agent 清空后 config.json 里仍是旧值）。
 *
 * 刻意不含 api_key：清空它 = 关闭整个鉴权，误触代价是网关变成无鉴权公开服务。
 * 该字段（以及提示文案"留空 = 不鉴权"与现状不符的问题）单独处理。
 */
const CLEARABLE_CFG = new Set(['user_agent', 'prompt_file', 'maintenance_window']);

/* 快过期路由策略（v1.15.5）：pool.expiry_strategy = off / weighted / strict。
 *
 * 旧配置只有布尔 pool.prefer_expiring。新键缺省或为空串时按旧布尔映射出下拉应
 * 显示的档位：缺省 true → weighted（窗口内加权 ×3，正是旧开关打开时的行为），
 * false → off。strict 是新增档位（忽略窗口、人工优先级之后按最早到期先消耗），
 * 旧布尔表达不了它，所以回退永远不会落到 strict。
 *
 * 保存时反过来把策略同步回旧布尔（weighted/strict = true、off = false）：后端、
 * 旧版面板与其他读 prefer_expiring 的消费者不会因为多了一个新键就读到互相矛盾
 * 的配置。 */
const EXPIRY_STRATEGIES = ['off', 'weighted', 'strict'];
function expiryStrategyOf(raw) {
  const v = String(raw == null ? '' : raw).trim().toLowerCase();
  return EXPIRY_STRATEGIES.includes(v) ? v : '';
}
function expiryStrategyFromPool(pool) {
  const p = pool || {};
  return expiryStrategyOf(p.expiry_strategy) || (p.prefer_expiring === false ? 'off' : 'weighted');
}
/* 窗口提示随策略改写：strict / off 下 expiring_soon 不生效，就地说明，避免运维以为
   填了窗口就能影响当前策略。 */
function applyExpiryStrategyHint(strategy) {
  const soon = $('expSoonHint');
  if (!soon) return;
  soon.textContent = strategy === 'strict'
    ? '当前策略 strict：本窗口不生效——严格模式忽略窗口，人工优先级之后按最早到期选号'
    : strategy === 'off'
      ? '当前策略 off：本窗口不生效——关闭时不按到期加权；填 0 或留空都可以'
      : '仅 weighted 生效：窗口内有快过期批次的账号选号权重 ×3（不排序、与金额无关）；0 关闭';
}

function dig(obj, path) { return path.reduce((o, k) => (o == null ? undefined : o[k]), obj); }
function put(obj, path, val) {
  let o = obj;
  for (let i = 0; i < path.length - 1; i++) { if (typeof o[path[i]] !== 'object' || o[path[i]] === null) o[path[i]] = {}; o = o[path[i]]; }
  o[path[path.length - 1]] = val;
}

async function showProxyCapacity() {
  const el = $('proxySpeedCapacity');
  if (!el) return;
  el.textContent = '正在核对高速账号…';
  try {
    const { high_speed_ready: counts } = await api('proxies');
    const empty = !counts.cn && !counts.global;
    el.className = empty ? 'tag warn' : 'hint';
    el.textContent = empty ? '暂无就绪高速账号，请检查直连账号或高速代理绑定。' :
      `当前就绪高速账号：CN ${counts.cn} · Global ${counts.global}（含直连，未考虑模型限制）`;
  } catch { el.textContent = '无法核对高速账号，启用前请检查代理绑定。'; }
}
async function loadConfig() {
  showProxyCapacity();
  loadProtocolDiagnostics();
  try {
    const d = await api('config');
    cfgLoaded = d.config;
    $('cfgPath').textContent = d.path || '';
    const f = $('cfgForm');
    for (const [name, path] of Object.entries(CFG_MAP)) {
      const el = f.elements[name];
      if (!el) continue;
      const v = dig(cfgLoaded, path);
      if (el.type === 'checkbox') el.checked = !!v;
      else if (Array.isArray(v)) el.value = v.join(', ');
      else el.value = v == null ? (name === 'model_busy_max_retries' ? 5 : name === 'proxy_large_body_kib' ? 256 : '') : v;
    }
    markDurationFields(); // 回填后重置校验态（清掉残留红框；现值来自后端必然合法）
    // 策略下拉必须回填出「实际生效」的档位：后端可能还没有 pool.expiry_strategy
    // （旧配置/旧版本），此时按旧布尔映射，别让下拉空白看起来像"没配置"。
    const stratEl = f.elements.expiry_strategy;
    if (stratEl) {
      const strategy = expiryStrategyFromPool(cfgLoaded && cfgLoaded.pool);
      stratEl.value = strategy;
      applyExpiryStrategyHint(strategy);
    }
    $('cfgNote').textContent = '';
  } catch (e) { toast('读取配置失败：' + e.message, 'err'); }
}
/* Read-only, on demand; never added to refreshVisible or a polling timer. */
function protocolDiagnosticsText(d) {
  const lines = [
    '严格冷却（当前运行值）：' + (d.strict_cooldown ? '开启' : '关闭'),
    '任务上报及专用指纹：保持原样；本页不发送任何上游请求。',
    'API 聊天仅用账号专属设备 Token：' + (d.api_account_device_token_only ? '开启' : '关闭'),
    '账号级连接池隔离：' + (d.account_connection_isolation ? '开启' : '关闭'),
    '身份矩阵：国际版桌面端 5.8.4 / CLI 2.161.0 / UA 品牌段 workbuddy-ai；CN 桌面端保持 5.5.6 / CLI 2.137.1；小程序端 2.4.0。',
    '设备标识：桌面端逐账号保持原值（升级不改设备 ID，上报 machineId/sessionId 与 X-Machine-ID/X-Session-ID 同源）；小程序端升级后逐账号唯一；本页不显示任何设备 ID。',
  ];
  for (const p of d.profiles || []) {
    lines.push('[' + p.realm + '] UA: ' + p.user_agent,
      '客户端 ' + p.client_version + ' / CLI ' + p.cli_version + ' / 归属 ' + p.client_name + (p.ua_override ? '（自定义 UA）' : ''));
  }
  for (const id of d.identities || []) {
    lines.push('身份 [' + id.realm + '/' + id.identity + '] UA：' + (id.user_agent || '不发送') +
      '；客户端 ' + id.client_version + ' / CLI ' + (id.cli_version || '无') + ' / IDE ' + id.ide_version +
      '；Origin：' + (id.origin || '不发送') + '；语言：' + (id.language || '不发送') + '；产品：' + id.product);
  }
  for (const p of d.purpose_profiles || []) {
    lines.push('用途 [' + p.realm + '/' + p.purpose + '] 身份：' + p.identity +
      '；目标：' + (p.endpoint_origin || '未设置') +
      '；Origin：' + (p.origin || '不发送') + '；Referer：' + (p.referer || '不发送') +
      '；语言：' + p.language + '；IDE ' + p.ide_version +
      '；X-Agent：' + (p.agent_intent || '不发送') + '/' + (p.agent_type || '不发送') + '/' + (p.agent_purpose || '不发送') +
      '；私标：' + (p.private_data ? '发送' : '不发送') +
      '；机器/会话头：' + (p.machine_header ? '有' : '无') + '/' + (p.session_header ? '有' : '无'));
  }
  for (const a of d.accounts || []) {
    const t = a.device_token || {}, r = a.route || {};
    const presence = t.source === 'file' ? '仅配置，未读取文件/未确认存在' : (t.present ? '已配置' : '无');
    lines.push(a.uid + ' [' + a.realm + '] 设备 Token 来源：' + (t.source || 'none') + '（' + presence + '）；路由：' + r.state + '；槽：' + (r.slot_id || '无') + '；代际：' + r.generation);
    if (a.api_device_token) lines.push('  API 聊天 Token 来源：' + a.api_device_token.source);
    if (a.alert) lines.push('  账号提示：' + a.alert + '（保持原状态，需人工复核；不会自动换身份）');
  }
  if ((d.warnings || []).includes('shared_device_token_fallback_configured')) {
    lines.push('注意：全局/文件设备 Token 可能共享；API 聊天受上述专属策略控制，任务及维护请求继续使用原有规则。');
  }
  if ((d.warnings || []).includes('disabled_accounts_require_review')) lines.push('告警：存在已禁用账号，请复核授权状态；不会自动解冻或用新身份重试。');
  return lines.join('\n');
}
async function loadProtocolDiagnostics() {
  const el = $('protocolDiagnostics');
  if (!el) return; // tolerate an already-open page from the previous release
  el.textContent = '正在读取本机生效配置…';
  try {
    const d = await api('protocol_diagnostics');
    el.textContent = protocolDiagnosticsText(d);
  } catch (e) { el.textContent = '诊断暂不可用：' + e.message; }
}
if ($('btnProtocolDiagnostics')) $('btnProtocolDiagnostics').onclick = loadProtocolDiagnostics;
function collectConfig() {
  const f = $('cfgForm'), out = {};
  for (const [name, path] of Object.entries(CFG_MAP)) {
    const el = f.elements[name];
    if (!el) continue;
    let v;
    if (el.type === 'checkbox') v = el.checked;
    else if (el.type === 'number') { v = el.value.trim() === '' ? undefined : Number(el.value); }
    else {
      const raw = el.value.trim();
      // 覆盖型字段空串照发（见 CLEARABLE_CFG）；其余空 = 不下发。
      if (raw === '') v = CLEARABLE_CFG.has(name) ? '' : undefined;
      else if (name.endsWith('_hours')) v = raw.split(/[,，\s]+/).filter(Boolean).map(Number);
      else v = raw;
    }
    if (v !== undefined) put(out, path, v);
  }
  // 策略下拉永远有值：显式下发 pool.expiry_strategy，并把旧布尔同步成「是否按到期
  // 优先」（strict/weighted = true、off = false）。表单没有该控件时（区域切片/旧
  // 页面）一个 pool 键都不发，保持「没改就不动」的既有语义。
  const stratEl = f.elements.expiry_strategy;
  if (stratEl) {
    const strategy = expiryStrategyOf(stratEl.value);
    if (strategy) {
      put(out, ['pool', 'expiry_strategy'], strategy);
      put(out, ['pool', 'prefer_expiring'], strategy !== 'off');
    }
  }
  return out;
}
/* Go 时长字段即时校验：空 = 沿用现值（collectConfig 跳过发送）；非空必须是
   ParseDuration 语法（30m / 2h / 600s / 1h30m，可组合可带小数）。与后端
   config.go normalize() 的 time.ParseDuration 同口径，脏值在前端就地标红，
   不再等到保存被拒。 */
const DURATION_RE = /^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/;
const DURATION_FIELDS = ['soft_rate', 'soft_rate_max', 'breaker_cooldown', 'breaker_cooldown_max',
  'degrade_cooldown', 'degrade_cooldown_max', 'cost_explore_interval', 'expiring_soon', 'ttl'];
const DURATION_TIP = '格式应为 Go 时长：30m / 2h / 600s / 1h30m';
function durationBad(name) {
  const el = $('cfgForm').elements[name];
  if (!el) return false;
  const v = el.value.trim();
  return v !== '' && !DURATION_RE.test(v);
}
function markDurationFields() {
  for (const name of DURATION_FIELDS) {
    const el = $('cfgForm').elements[name];
    if (!el) continue;
    const bad = durationBad(name);
    el.classList.toggle('invalid', bad);
    el.title = bad ? DURATION_TIP : '';
  }
}
$('cfgForm').addEventListener('input', ev => {
  if (DURATION_FIELDS.includes(ev.target.name)) markDurationFields();
});
// 策略一改就改写窗口提示（不必等保存）：strict / off 下窗口不生效，提示必须当场
// 跟上，否则容易被当成"改完策略窗口还在起作用"。
if ($('cfgForm').elements && $('cfgForm').elements.expiry_strategy) {
  $('cfgForm').elements.expiry_strategy.addEventListener('change',
    ev => applyExpiryStrategyHint(expiryStrategyOf(ev.target.value)));
}
$('btnEye').onclick = () => {
  const el = $('cfgKey');
  const show = el.type === 'password';
  el.type = show ? 'text' : 'password';
  $('btnEye').textContent = show ? '隐藏' : '显示';
};
$('btnCfgReload').onclick = loadConfig;
$('cfgForm').onsubmit = async ev => {
  ev.preventDefault();
  // 时长字段脏值拦截：标红 + toast 点名，不发保存请求（后端同样会拒，这里前置）。
  markDurationFields();
  const firstBad = DURATION_FIELDS.find(durationBad);
  if (firstBad) {
    const el = $('cfgForm').elements[firstBad];
    el.focus();
    toast('「' + (el.closest('.fld')?.querySelector('.lb')?.textContent || firstBad) + '」' + DURATION_TIP, 'err');
    return;
  }
  const btn = $('btnCfgSave');
  btn.disabled = true; btn.textContent = '保存中…';
  try {
    const r = await api('config', { method: 'POST', body: JSON.stringify(collectConfig()) });
    const n = (r.restart_required || []).length;
    toast(n ? '配置已保存，其中 ' + n + ' 项需重启进程生效' : '配置已保存并立即生效', 'ok');
    // 密钥可能已改：本次会话沿用新值，避免下一次轮询被 401。
    const k = $('cfgKey').value.trim();
    if (k) localStorage.setItem(LS_KEY, k);
    loadConfig();
    loadOverview(true);
  } catch (e) { toast('保存失败：' + e.message, 'err'); }
  finally { btn.disabled = false; btn.textContent = '保存配置'; }
};

/* ── 账号代理：编辑 revision 与实时状态分离，轮询只更新只读区域 ───── */
function proxyErrorText(e) {
  const messages = {
    revision_conflict: '配置版本已变化；输入仍保留。请重新载入编辑或重新预览，再确认保存',
    assignment_changed: '可分配账号已变化；请重新预览后确认',
    proxy_in_use: '该槽仍有账号绑定或 OAuth 会话占用；请先处理绑定或取消登录',
    proxy_disabled: '代理槽已停用；已绑定账号停止出站，不会改走直连',
    proxy_unavailable: '代理暂时失败或槽不可用；请求已停止，故障冷却后新请求重试原代理，不回退直连',
    proxy_auth_failed: '代理认证失败；请检查槽凭据，账号状态不受惩罚',
    proxy_waf_blocked: '此出口处于 WAF 等待窗口；当前停止发送',
    proxy_store_failed: '配置落盘失败；未提交此次改动，请检查服务端存储',
    proxy_admin_auth_required: '代理管理要求非空 API 密钥与受控管理入口',
    proxy_not_configured: '代理管理尚未启用',
    proxy_origin_denied: '管理写入需要同源受控入口',
    proxy_invalid_config: '代理地址或网络范围不符合配置要求',
    invalid_proxy_config: '请检查协议、主机、端口和凭据格式',
    oauth_proxy_changed: '登录期间代理槽已变化；请重新发起 OAuth',
    oauth_rebind_required: '此账号已有其他出口绑定，需要明确确认改绑',
    oauth_expired: '登录会话已过期，请重新发起',
  };
  return messages[e.code] || e.message || '操作失败';
}
function proxyOperationID() {
  return 'panel-' + (globalThis.crypto?.randomUUID ? globalThis.crypto.randomUUID() : Date.now().toString(36) + '-' + Math.random().toString(36).slice(2));
}
function proxySpeedLabel(slot) {
  return slot.speed_tier === 'high' ? '高速' : slot.speed_tier === 'low' ? '低速' : '未标记（按低速）';
}
function proxySlotLabel(id) {
  if (!id) return '显式直连 · 高速';
  const slot = proxyData?.slots.find(s => s.id === id);
  return slot ? (slot.name || slot.id) + ' · ' + slot.id + ' · ' + proxySpeedLabel(slot) : id + '（槽缺失）';
}
function proxyRouteHTML(binding) {
  if (!binding) return '<span class="note">路由状态待载入</span>';
  const route = binding.route || {};
  const slot = proxyData?.slots.find(s => s.id === binding.slot_id);
  const probeWarning = ['ready', 'proxy'].includes(route.state) && slot?.probe?.status === 'error' &&
    slot.probe.generation === slot.transport_generation;
  const labels = { pending: '凭据提交待完成 · 出站已停止', disabled: '代理停用', missing: '槽缺失', unavailable: '代理故障冷却', waf_blocked: '出口 WAF 等待', direct: '直连', ready: '代理就绪', proxy: '代理就绪', proxy_disabled: '代理停用', proxy_missing: '槽缺失', proxy_unavailable: '代理故障冷却', proxy_waf_blocked: '出口 WAF 等待' };
  const good = !probeWarning && ['direct', 'ready', 'proxy'].includes(route.state);
  return '<span class="tag ' + (good ? 'ok' : 'warn') + '">' + esc(probeWarning ? '代理已绑定 · 检测异常' : labels[route.state] || route.state || '待检查') + '</span>' +
    '<div class="hint">' + esc(binding.assigned ? proxySlotLabel(binding.slot_id) : '未绑定 · 默认直连 · 高速') +
    (route.retry_after ? ' · ' + dur(route.retry_after) + ' 后可重试' : '') + '</div>' +
    (route.state === 'unavailable' && route.retry_after ? '<div class="hint">无需手动检测解锁；冷却后新请求仍尝试原代理，失败不回退直连。</div>' : '') +
    (probeWarning ? '<div class="hint">检测仅供参考；实际请求仍经此代理。</div>' : '');
}
function accountRouteHTML(uid) {
  return '<div class="proxy-account-route">' + proxyRouteHTML(proxyData?.accounts[uid]) + '</div>';
}
function proxyProbeHTML(slot) {
  const p = slot.probe;
  if (!p) return '<span class="note">尚未检测 · 出口 IP 未知</span>';
  const time = parseAPITime(p.probed_at);
  const ipTime = parseAPITime(p.ip_checked_at);
  const savedSuccess = parseAPITime(p.last_success_at);
  const success = savedSuccess > 0 ? savedSuccess : (p.status === 'ok' ? time : null);
  const changed = p.generation != null && p.generation !== slot.transport_generation;
  const expired = success > 0 && Date.now() - success > 15 * 60 * 1000;
  // Legacy records lack stage fields; keep their success readable without
  // inventing a current HTTP observation for a retained historical IP.
  const ipOK = p.ip_status === 'ok' || (!p.ip_status && p.status === 'ok' && !!p.ip);
  const httpsStatus = p.https_status || (p.status === 'ok' ? 'ok' : p.status === 'error' ? 'error' : 'unknown');
  const httpsOK = httpsStatus === 'ok';
  const httpOnly = ipOK && !httpsOK;
  const stages = { connect: '代理连接', proxy_response: '代理响应', proxy_tls: '代理 TLS', upstream_tls: '目标 TLS', upstream: '目标连接', socks_handshake: 'SOCKS 握手', probe_request: '探针请求', probe: '探针请求', probe_status: '目标 HTTP 响应', probe_body: '读取探针响应', probe_size: '探针响应大小', probe_ip: '出口 IP 响应', canceled: '检测已取消' };
  const reasons = { connect_rejected: '代理拒绝隧道', authentication_rejected: '代理认证失败', socks_handshake_failed: 'SOCKS 握手失败', socks_connect_rejected: 'SOCKS 拒绝连接', deadline: '检测超时', target_http_status: '目标 HTTP 状态异常', request_canceled: '请求已取消' };
  const proxyStatus = Number.isInteger(p.proxy_status) && p.proxy_status >= 100 && p.proxy_status <= 599 ? p.proxy_status : null;
  const failure = [
    proxyStatus ? (p.error_stage === 'connect' ? 'CONNECT ' : '代理 HTTP ') + proxyStatus : stages[p.error_stage],
    reasons[p.error_reason],
    p.error_code,
  ].filter(Boolean).map(esc).join(' · ');
  const realmNames = { cn: '国内', global: '国际' };
  const wbLegs = Array.isArray(p.wb_targets) ? p.wb_targets : [];
  const wbOK = wbLegs.length > 0 && wbLegs.every(t => t.status === 'ok');
  const wbRow = wbLegs.length ? '<div class="proxy-probe-row"><span class="note">WorkBuddy 连通</span><span class="tag ' + (wbOK ? 'ok' : 'warn') + '">' +
    (wbOK ? '可达' : '不可达') + '</span>' +
    wbLegs.map(t => '<span class="hint">' + esc(realmNames[t.realm] || t.realm) + ' ' +
      (t.status === 'ok' ? 'HTTP ' + esc(t.http_status || '?') + ' · ' + esc(t.latency_ms || 0) + ' ms'
        : '连接失败' + (t.error_code ? ' · ' + esc(t.error_code) : '')) + '</span>').join('') +
    '</div>' : '';
  const ipTagClass = wbLegs.length ? (ipOK ? 'ok' : 'note') : (ipOK ? 'ok' : 'warn');
  return wbRow +
    '<div class="proxy-probe-row"><span class="note">出口 IP' + (wbLegs.length ? '（信息）' : '') + '</span><span class="tag ' + ipTagClass + '">' + esc(p.ip || (wbLegs.length ? '未知 · 不影响判定' : 'IP 未知')) + '</span>' +
    (httpOnly ? '<span class="hint">HTTP 观测 · 未验证 HTTPS</span>' : (!ipOK && p.ip ? '<span class="hint">历史观测</span>' : '')) + '</div>' +
    (wbLegs.length ? '' :
    '<div class="proxy-probe-row"><span class="note">HTTPS 检测</span><span class="tag ' + (httpsOK ? 'ok' : 'warn') + '">' +
    (httpsOK ? '通过' : httpsStatus === 'error' ? '失败' : '尚未完成') + '</span>' +
    (!httpsOK && failure ? '<span class="hint">' + failure + '</span>' : '') + '</div>') +
    (p.status === 'error' ? '<div class="hint">检测失败不会单独阻止账号请求；实际请求仍经绑定代理，连接失败不回退直连。</div>' : '') +
    (wbLegs.length ? (wbOK ? '<div class="hint">判定只看 WorkBuddy 站点连通（任意 HTTP 状态即可）；出口 IP 仅为信息项。</div>' : '') : (httpsOK ? '<div class="hint">仅固定 HTTPS 探针通过，不代表账号登录或业务验证成功。</div>' : '')) +
    (ipTime > 0 ? '<div class="hint">IP 观测：' + esc(fmtLocalDateTime(ipTime)) + '</div>' : '') +
    '<div class="hint">上次成功（全检测）：' + esc(success ? fmtLocalDateTime(success) : '尚无') +
    ' · 最近尝试：' + esc(time ? fmtLocalDateTime(time) : '时间未知') + ' · ' + esc(p.latency_ms || 0) + ' ms' +
    '</div>' +
    (changed ? '<div class="hint">代际已变：此结果来自旧配置，请重新检测。</div>' : '') +
    (expired ? '<div class="hint">成功结果已过期（超过 15 分钟），请重新检测。</div>' : '');
}
function proxyOptions(selected, includeUnassigned) {
  return (includeUnassigned ? '<option value="__unassigned"' + (selected === '__unassigned' ? ' selected' : '') + '>未绑定 · 默认直连 · 高速（保持）</option>' : '') +
    '<option value=""' + (selected === '' ? ' selected' : '') + '>显式直连 · 高速</option>' +
    (proxyData?.slots || []).map(slot => '<option value="' + esc(slot.id) + '"' + (slot.id === selected ? ' selected' : '') + (!slot.enabled ? ' disabled' : '') + '>' + esc(proxySlotLabel(slot.id)) + (!slot.enabled ? '（停用）' : '') + '</option>').join('') +
    (selected && selected !== '__unassigned' && !(proxyData?.slots || []).some(s => s.id === selected) ? '<option selected disabled value="' + esc(selected) + '">' + esc(selected) + '（槽缺失）</option>' : '');
}
function fillOAuthSlots() {
  const el = $('addProxySlot');
  if (!el || loginState || $('btnStartLogin').disabled) return;
  const value = el.value || '';
  // Never replace an actively selected OAuth route with the default during polling.
  if (document.activeElement === el) return;
  el.innerHTML = proxyOptions(value, false);
}
async function loadProxies(quiet) {
  if (proxyLoading) return;
  proxyLoading = true;
  try {
    const d = await api('proxies');
    if (!Number.isSafeInteger(d.revision) || !Array.isArray(d.slots) || !d.accounts) throw new Error('代理接口响应格式异常');
    proxyData = d;
    $('proxyRevision').textContent = '配置版本 r' + d.revision;
    $('proxyStatus').textContent = '热更新只作用于后续请求；已建立流继续完成。';
    renderProxySlots();
    renderProxyBindings();
    fillOAuthSlots();
    renderQualitySelection();
    renderQualityJob();
    pqFillGroupOptions();
    if (view === 'accounts' && overviewData) renderAccounts(overviewData.accounts || []);
    return true;
  } catch (e) {
    $('proxyStatus').textContent = proxyErrorText(e);
    if (!quiet) toast(proxyErrorText(e), 'err');
    return false;
  } finally { proxyLoading = false; }
}
function renderProxyBindings() {
  if (proxyBindingDirty.size) {
    $('proxyBindingNote').textContent = '有未保存的选择；实时刷新不会覆盖。保存使用开始编辑时的版本 r' + proxyBindingRevision;
    return;
  }
  const names = Object.fromEntries((overviewData?.accounts || []).map(a => [a.uid, a.nickname || a.uid]));
  const accounts = Object.entries(proxyData.accounts);
  $('proxyBindingNote').textContent = '路由状态独立于账号禁用、冷却与模型限流；代理故障不会触发直连回退。';
  $('proxyBindings').innerHTML = accounts.length ? accounts.map(([uid, b]) =>
    '<article class="proxy-binding"><div><strong>' + esc(names[uid] || uid) + '</strong><div class="hint proxy-uid">' + esc(uid) + (b.orphan ? ' · 孤儿绑定（账号已移除）' : '') + '</div></div>' +
    '<div>' + proxyRouteHTML(b) + '</div><div class="proxy-binding-controls">' + (b.orphan ?
      '<button class="xs danger" data-p="orphan" data-uid="' + esc(uid) + '">手动清理绑定</button>' :
      '<select aria-label="' + esc(uid) + ' 的账号出口" data-proxy-uid="' + esc(uid) + '">' + proxyOptions(b.assigned ? b.slot_id : '__unassigned', !b.assigned) + '</select>' +
      '<button class="xs primary" data-p="bind" data-uid="' + esc(uid) + '">保存绑定</button>') + '</div></article>').join('') : '<div class="empty">账号池暂无账号或孤儿绑定。</div>';
}
function openProxyEditor(id) {
  if (!proxyData) { toast('请先载入代理配置', 'err'); return; }
  const slot = proxyData.slots.find(s => s.id === id);
  if (id && !slot) return;
  proxyEditor = { id: id || '', revision: proxyData.revision, operationID: proxyOperationID(), dirty: false };
  const f = $('proxyForm').elements;
  f.name.value = slot?.name || ''; f.scheme.value = slot?.scheme || 'http';
  f.host.value = slot?.host || ''; f.port.value = slot?.port || 8080;
  f.username.value = slot?.username || ''; f.password.value = ''; f.clear_password.checked = false;
  f.enabled.checked = slot ? slot.enabled : true;
  f.speed_tier.value = slot?.speed_tier || 'low';
  $('proxyEditorTitle').textContent = slot ? '编辑代理槽 · ' + slot.id : '添加代理槽';
  $('proxyEditorVersion').textContent = '基于 r' + proxyEditor.revision + ' · 密码留空保持原值；勾选清除才删除密码';
  $('proxyEditorError').textContent = '';
  $('proxyVeil').classList.add('on');
  f.name.focus();
}
function closeProxyEditor(force) {
  if (!force && proxyEditor?.dirty && !confirm('放弃尚未保存的代理槽修改？')) return;
  $('proxyForm').elements.password.value = '';
  proxyEditor = null; $('proxyVeil').classList.remove('on');
}
async function saveProxyEditor(ev) {
  ev.preventDefault();
  if (!proxyEditor || $('btnProxySave').disabled) return;
  const edit = proxyEditor, f = $('proxyForm').elements;
  const body = { revision: edit.revision, name: f.name.value.trim(), scheme: f.scheme.value, host: f.host.value.trim(), port: Number(f.port.value), username: f.username.value, enabled: f.enabled.checked };
  body.speed_tier = f.speed_tier.value;
  if (f.password.value) body.password = f.password.value;
  if (f.clear_password.checked) body.clear_password = true;
  if (!edit.id) body.operation_id = edit.operationID;
  $('btnProxySave').disabled = true;
  try {
    await api('proxies' + (edit.id ? '/' + encodeURIComponent(edit.id) : ''), { method: edit.id ? 'PATCH' : 'POST', body: JSON.stringify(body) });
    if (proxyEditor === edit) closeProxyEditor(true);
    toast('代理槽已保存', 'ok'); await loadProxies(true);
  } catch (e) { if (proxyEditor === edit) $('proxyEditorError').textContent = proxyErrorText(e); }
  finally { $('btnProxySave').disabled = false; }
}
async function proxySlotAction(action, id) {
  const slot = proxyData?.slots.find(s => s.id === id);
  if (!slot) return;
  if (action === 'edit') { openProxyEditor(id); return; }
  if (action === 'detail') { openProxyDrawer(id); return; }
  if (action === 'quality') { await pqStartJobForSlot(id, 'standard'); return; }
  if (action === 'quick') { await pqStartJobForSlot(id, 'quick'); return; }
  const revision = proxyData.revision;
  if (action === 'delete' && !confirm('删除代理槽 ' + proxySlotLabel(id) + '？绑定与 OAuth 占用会阻止删除，ID 永不复用。')) return;
  if (action === 'toggle' && slot.enabled && !confirm('停用后该槽绑定账号的全部服务端请求将停止；不会回退直连。确认停用？')) return;
  try {
    if (action === 'probe') {
      const r = await api('proxies/' + encodeURIComponent(id) + '/test', { method: 'POST', body: JSON.stringify({ generation: slot.transport_generation }) });
      toast(r.ok ? '出口检测完成（不代表账号登录或限制解除）' : proxyErrorText({ code: r.code, message: r.error || '检测失败' }), r.ok ? 'ok' : 'err');
    } else {
      await api('proxies/' + encodeURIComponent(id), { method: action === 'delete' ? 'DELETE' : 'PATCH', body: JSON.stringify(action === 'delete' ? { revision } : { revision, enabled: !slot.enabled }) });
      toast(action === 'delete' ? '代理槽已删除' : '代理槽状态已更新', 'ok');
    }
    await loadProxies(true);
  } catch (e) { toast(proxyErrorText(e), 'err'); await loadProxies(true); }
}
async function saveProxyBinding(uid) {
  const select = [...document.querySelectorAll('[data-proxy-uid]')].find(el => el.dataset.proxyUid === uid);
  if (!select || select.value === '__unassigned') return;
  const slot_id = select.value, revision = proxyBindingRevision ?? proxyData.revision;
  if (!slot_id && !confirm('确认将此账号显式设为直连？后续聊天、维护和刷新均使用服务器直连，不保留原代理保护。')) return;
  if (slot_id && !confirm('确认将此账号固定绑定到 ' + proxySlotLabel(slot_id) + '？仅影响后续请求。')) return;
  try {
    await api('accounts/' + encodeURIComponent(uid) + '/proxy', { method: 'PUT', body: JSON.stringify({ revision, slot_id }) });
    proxyBindingDirty.delete(uid);
    // Other edits retain their old revision, so they must be consciously reloaded after this write.
    if (!proxyBindingDirty.size) proxyBindingRevision = null;
    toast('账号出口已保存', 'ok'); await loadProxies(true);
  } catch (e) { toast(proxyErrorText(e), 'err'); await loadProxies(true); }
}
async function cleanProxyOrphan(uid) {
  const revision = proxyData.revision;
  if (!confirm('确认清理已移除账号 ' + uid + ' 的孤儿绑定？该操作仅清理绑定记录。')) return;
  try {
    await api('accounts/' + encodeURIComponent(uid) + '/proxy', { method: 'DELETE', body: JSON.stringify({ revision, confirm: true }) });
    toast('孤儿绑定已清理', 'ok'); await loadProxies(true);
  } catch (e) { toast(proxyErrorText(e), 'err'); }
}
async function previewProxyBatch() {
  if (!proxyData || $('btnProxyPreview').disabled) return;
  const realm = $('proxyBatchRealm').value;
  const uids = $('proxyBatchUIDs').value.split(/[\s,]+/).filter(Boolean);
  $('btnProxyPreview').disabled = true;
  try {
    const r = await api('proxies/assign', { method: 'POST', body: JSON.stringify({ preview: true, expected_revision: proxyData.revision, realm, uids }) });
    proxyBatch = { revision: r.revision, assignments: r.assignments, realm, uids, operationID: proxyOperationID() };
    $('proxyBatchPreview').innerHTML = '<p>预览版本 r' + r.revision + ' · 待分配 ' + Object.keys(r.assignments).length + ' 个 · 跳过 ' + Object.keys(r.skipped || {}).length + ' 个</p>' +
      Object.entries(r.assignments).map(([uid, id]) => '<div class="proxy-preview-row"><span>' + esc(uid) + '</span><span>→ ' + esc(proxySlotLabel(id)) + '</span></div>').join('') +
      Object.entries(r.skipped || {}).map(([uid, why]) => '<div class="hint">跳过 ' + esc(uid) + ' · ' + esc(why) + '</div>').join('');
    $('btnProxyBatchConfirm').disabled = !Object.keys(r.assignments).length;
  } catch (e) {
    proxyBatch = null; $('btnProxyBatchConfirm').disabled = true;
    $('proxyBatchPreview').textContent = proxyErrorText(e); await loadProxies(true);
  } finally { $('btnProxyPreview').disabled = false; }
}
async function confirmProxyBatch() {
  const batch = proxyBatch;
  if (!batch || $('btnProxyBatchConfirm').disabled) return;
  if (!confirm('确认应用当前预览的 ' + Object.keys(batch.assignments).length + ' 个绑定？已有绑定和显式直连账号保持原样。')) return;
  $('btnProxyBatchConfirm').disabled = true;
  try {
    await api('proxies/assign', { method: 'POST', body: JSON.stringify({ preview: false, expected_revision: batch.revision, assignments: batch.assignments, realm: batch.realm, uids: batch.uids, operation_id: batch.operationID }) });
    proxyBatch = null; $('proxyBatchPreview').textContent = '批量分配已提交。';
    toast('批量分配已完成', 'ok'); await loadProxies(true);
  } catch (e) {
    $('proxyBatchPreview').textContent = proxyErrorText(e);
    // A conflict needs a new preview; ambiguous network failures retain the same operation ID for retry.
    if (e.status === 409) proxyBatch = null;
    else $('btnProxyBatchConfirm').disabled = false;
    await loadProxies(true);
  }
}
$('btnProxyAdd').onclick = () => openProxyEditor('');
$('btnProxyReload').onclick = () => loadProxies();
$('btnProxyClose').onclick = () => closeProxyEditor(false);
$('proxyForm').onsubmit = saveProxyEditor;
$('proxyForm').addEventListener('input', () => { if (proxyEditor) proxyEditor.dirty = true; });
$('btnProxyEditorReload').onclick = async () => {
  const id = proxyEditor?.id || '';
  if (proxyEditor?.dirty && !confirm('放弃当前输入并载入最新版本？')) return;
  if (await loadProxies()) openProxyEditor(id);
};
$('proxySlots').addEventListener('click', async ev => {
  const sortBtn = ev.target.closest('button[data-pqsort]');
  if (sortBtn) { pqSortBy(sortBtn.dataset.pqsort); return; }
  const reset = ev.target.closest('button[data-pqreset]');
  if (reset) {
    qualityFilter = { q: '', status: '', grade: '', group: '', sort: 'default', dir: 1 };
    $('pqSearch').value = ''; $('pqStatusFilter').value = ''; $('pqGradeFilter').value = ''; $('pqGroupFilter').value = ''; $('pqSort').value = 'default';
    renderProxySlots();
    return;
  }
  const b = ev.target.closest('button[data-p]');
  if (!b || b.disabled) return;
  b.disabled = true;
  try { await proxySlotAction(b.dataset.p, b.dataset.id); } finally { b.disabled = false; }
});
$('proxySlots').addEventListener('change', ev => {
  const t = ev.target;
  if (!t || !t.dataset) return;
  if (t.dataset.pqselect) { pqToggleSelect(t.dataset.pqselect, !!t.checked); return; }
  if (t.dataset.pqall) { pqSelectAllVisible(!!t.checked); return; }
});
$('proxyBindings').addEventListener('change', ev => {
  const uid = ev.target.dataset.proxyUid;
  if (!uid) return;
  if (!proxyBindingDirty.size) proxyBindingRevision = proxyData.revision;
  proxyBindingDirty.add(uid);
  $('proxyBindingNote').textContent = '有未保存的选择；轮询保留输入。';
});
$('proxyBindings').addEventListener('click', async ev => {
  const b = ev.target.closest('button[data-p]');
  if (!b || b.disabled) return;
  b.disabled = true;
  try { if (b.dataset.p === 'bind') await saveProxyBinding(b.dataset.uid); else await cleanProxyOrphan(b.dataset.uid); }
  finally { b.disabled = false; }
});
$('btnProxyBindingReset').onclick = () => {
  if (proxyBindingDirty.size && !confirm('放弃未保存的绑定选择并载入最新版本？')) return;
  proxyBindingDirty.clear(); proxyBindingRevision = null;
  if (proxyData) renderProxyBindings();
};
$('btnProxyPreview').onclick = previewProxyBatch;
$('btnProxyBatchConfirm').onclick = confirmProxyBatch;
for (const id of ['proxyBatchRealm', 'proxyBatchUIDs']) $(id).addEventListener('input', () => {
  proxyBatch = null; $('btnProxyBatchConfirm').disabled = true;
  $('proxyBatchPreview').textContent = '筛选已变化，请重新预览。';
});
addEventListener('beforeunload', ev => {
  if (proxyEditor?.dirty || proxyBindingDirty.size) { ev.preventDefault(); ev.returnValue = ''; }
});

/* ── 代理池质量（T04）：概览、选择、批量、抽屉、设置、元数据、CSV ────
   质量概览与旧代理配置（proxyData）分立存放：检测只提供证据，不改账号、
   绑定或路由。轮询只重绘只读区，不碰抽屉、设置表单与正在编辑的输入。 */
const PQ_MODE_LABEL = { quick: '快速', standard: '综合', deep: '深度' };
const PQ_VERDICT_LABEL = { all_passed: '全部通过', partial: '部分成功', none_passed: '全部失败', inconclusive: '暂不评级', source_error: '检测源异常' };
const PQ_STATE_LABEL = { queued: '排队', running: '运行中', canceling: '正在取消', completed: '完成', canceled: '已取消', interrupted: '已中断', failed: '失败', skipped: '已跳过', stale: '已过期', error: '错误' };
const PQ_DL_LABEL = { ok: '成功', timeout: '超时', error: '失败', canceled: '已取消', skipped: '未测', speed_queue_timeout: '等名额超时', queued: '排队',
  disabled: '仅采样', limited: '受限，仅下界', too_fast: '用时过短', length_mismatch: '长度不符', short_body: '提前断流',
  extra_bytes: '超出长度', encoding: '编码不符', read_error: '读取失败', admit_denied: '未获准下载' };
const PQ_STATUS_TEXT = {
  all_passed: ['ok', '全部成功'], partial: ['warn', '部分成功'], none_passed: ['bad', '全部失败'],
  inconclusive: ['warn', '暂不评级'], source_error: ['bad', '检测源异常'], untested: ['mute', '未检测'],
  stale: ['mute', '已过期'], disabled: ['mute', '停用'],
};
const PQ_GRADE_CLASS = { A: 'a', B: 'b', C: 'c', D: 'd', E: 'e', F: 'f' };
const PQ_STALE_MS = 15 * 60 * 1000;
const PQ_PART_MAX = { success: 40, latency: 25, stability: 15, speed: 20 };
const PQ_PART_NAME = { success: '成功率', latency: '延迟', stability: '稳定性', speed: '下载' };

function pqCaps() { return (qualityData && qualityData.capabilities) || {}; }
function pqEnabled() { return !!pqCaps().enabled; }
function pqSummaryOf(id) { return (qualityData && qualityData.slot_summaries && qualityData.slot_summaries[id]) || null; }
function pqIsNum(v) { return v !== null && v !== undefined && v !== '' && Number.isFinite(Number(v)); }
function pqR(v) { return Math.round(Number(v)); }
function pqTimeText(iso) { const ms = parseAPITime(iso); return ms ? fmtLocalDateTime(ms) : '—'; }
function pqErrorText(e) {
  const m = {
    quality_disabled: '质量检测未启用：未配置检测节点',
    domestic_schedule_limit: '国内站只允许每小时或更低频率的快速抽检，下载请手动发起',
    unavailable: '质量检测已暂停，请检查服务和独立存储',
    budget_unavailable: '预算账本异常，已停止准入。请检查独立存储，不要删除账本。',
    budget_insufficient: '今日额度不足，请缩小检测范围或改用快速检测',
    quality_unavailable: '质量检测暂不可用：检测服务未就绪',
    quality_not_configured: '质量检测未配置：请先在服务端登记检测节点',
    quality_conflict: '设置或元数据版本已变化，请重新载入后再试',
    preview_expired: '预览已过期，请重新预览',
    operation_conflict: '同一操作编号被用于不同内容，请重新提交',
  };
  return m[e && e.code] || proxyErrorText(e) || (e && e.message) || '操作失败';
}
function pqDisabledReason() {
  if (qualityData && qualityData.capabilities && qualityData.capabilities.enabled === false) return '质量检测未启用：节点或服务未就绪；代理编辑、绑定与旧连通诊断仍照常可用。';
  if (!qualityData) return qualityError || '质量概览尚未载入（原代理管理与原连通诊断仍可用）。';
  return '';
}

/* —— 报告取值 —— */
function pqLatencyMedian(r) { const l = r && r.latency_ms; return l && pqIsNum(l.median) ? Number(l.median) : null; }
function pqLatencyMAD(r) { const l = r && r.latency_ms; return l && pqIsNum(l.mad) ? Number(l.mad) : null; }
function pqSpeed(r) { const d = r && r.download; return d && d.state === 'ok' && pqIsNum(d.mbps) ? Number(d.mbps) : null; }
function pqScoreOf(r) { const q = r && r.quality; return q && pqIsNum(q.score) ? Number(q.score) : null; }
function pqGradeOf(r) { const q = r && r.quality; return q && q.grade ? String(q.grade) : ''; }
function pqSuccessOf(r) { return r && pqIsNum(r.success) ? Number(r.success) : null; }
function pqAttemptedOf(r) { if (!r) return null; if (pqIsNum(r.attempted)) return Number(r.attempted); if (pqIsNum(r.planned)) return Number(r.planned); return null; }
function pqScoreText(r) { const q = r && r.quality; if (!q || q.score == null) return '未评级'; return String(q.grade || '') + ' ' + q.score; }

function pqLatencyText(r) {
  const med = pqLatencyMedian(r), mad = pqLatencyMAD(r);
  if (med == null) return '—';
  return pqR(med) + (mad != null ? ' · ' + pqR(mad) + ' ms' : ' ms');
}
function pqDownloadText(r) {
  const d = (r && r.download) || {};
  const mbps = pqSpeed(r);
  if (mbps != null) return Number(mbps).toFixed(2) + ' Mbps';
  return PQ_DL_LABEL[d.state] || d.state || '—';
}
function pqSuccessText(r) {
  const s = pqSuccessOf(r), a = pqAttemptedOf(r);
  if (s == null) return '—';
  return s + '/' + (a == null ? '?' : a);
}
function pqSuccessRate(r) {
  const n = pqAttemptedOf(r), ok = pqSuccessOf(r);
  return n > 0 && ok != null ? 100 * ok / n : null;
}
function pqExitSummary(r) {
  const exits = (r && r.exits) || [];
  if (!exits.length) return { main: '—', sub: '' };
  const ips = new Set(exits.map(e => e && e.ip).filter(Boolean));
  const first = exits[0] || {};
  const place = [first.country_code || first.country, first.city].filter(Boolean).join(' · ') || first.location_hint || '';
  return { main: ips.size > 1 ? ips.size + ' 个 IP' : (first.ip || '—'), sub: place };
}
function pqBusinessText(b) {
  if (!b) return '暂无业务样本';
  let s = Number(b.total) > 0 ? (b.success || 0) + '/' + b.total : '暂无业务样本';
  if (b.incomplete) s += ' · 覆盖不全';
  if (b.canceled) s += ' · 取消 ' + b.canceled;
  if (b.unknown) s += ' · 未知 ' + b.unknown;
  return s;
}

/* —— 状态 —— */
function pqSlotStatus(slot, sm, now) {
  if (slot && slot.enabled === false) return 'disabled';
  const r = sm && sm.latest;
  if (!r) return 'untested';
  if (r.generation != null && slot && slot.transport_generation != null && Number(r.generation) !== Number(slot.transport_generation)) return 'stale';
  const at = parseAPITime(r.finished_at || r.started_at);
  if (at && (now == null ? Date.now() : now) - at > PQ_STALE_MS) return 'stale';
  const v = r.verdict || '';
  if (v === 'all_passed' || v === 'partial' || v === 'none_passed' || v === 'inconclusive' || v === 'source_error') return v;
  return 'inconclusive';
}
function pqCurrentSummary(sm, slot) {
  if (!sm) return sm;
  if (sm.generation != null && slot && Number(sm.generation) !== Number(slot.transport_generation)) return {metadata: sm.metadata};
  const a = sm.last_attempt, r = sm.latest;
  if (!a && !r && sm.quick && sm.quick.node_id === 'cn-baidu-v1') return Object.assign({}, sm, {latest:sm.quick});
  if (a && !r) return Object.assign({}, sm, {latest:a});
  return sm;
}
function pqLastAttemptTag(sm) {
  const a = sm.last_attempt, r = sm.latest;
  const q = sm.quick;
  const recent = q && q.node_id === 'cn-baidu-v1' && r && q.run_seq > r.run_seq
    ? '<span class="tag">' + esc(pqQuickText(sm)) + '（主列为完整检测）</span>' : '';
  if (!a || !r || a.run_seq <= r.run_seq) return recent;
  const state = a.verdict === 'source_error' ? PQ_VERDICT_LABEL.source_error :
    (a.state === 'completed' ? '样本不足' : PQ_STATE_LABEL[a.state] || '未完成');
  return recent + '<span class="tag warn">最近尝试：' + esc(state) + '，下列为上次完整结果</span>';
}
function pqRows() {
  const list = (proxyData && proxyData.slots) || [];
  const now = Date.now();
  return list.map(slot => {
    const sm = pqCurrentSummary(pqSummaryOf(slot.id),slot);
    return { slot, sm, status: pqSlotStatus(slot, sm, now) };
  });
}
function pqRowMatch(row, f) {
  const sm = row.sm || {}, meta = sm.metadata || {}, latest = sm.latest || {};
  const q = String(f.q || '').trim().toLowerCase();
  if (q) {
    const hay = [row.slot.id, row.slot.name, row.slot.host, row.slot.scheme, meta.group,
      (meta.tags || []).join(' '), (latest.exits || []).map(e => e && e.ip).join(' ')].join(' ').toLowerCase();
    if (!hay.includes(q)) return false;
  }
  if (f.status && row.status !== f.status) return false;
  if (f.grade) {
    const g = pqGradeOf(latest) || 'none';
    if (g !== f.grade) return false;
  }
  if (f.group && String(meta.group || '') !== f.group) return false;
  return true;
}
function pqSortValue(row, key) {
  const r = row.sm && row.sm.latest;
  if (key === 'latency') return pqLatencyMedian(r);
  if (key === 'speed') return pqSpeed(r);
  if (key === 'success') return pqSuccessRate(r);
  if (key === 'score') return pqScoreOf(r);
  if (key === 'name') return String(row.slot.name || row.slot.id || '').toLowerCase();
  return null;
}
function pqSortRows(rows, key, dir) {
  if (!key || key === 'default') return rows.slice();
  const d = dir === -1 ? -1 : 1;
  return rows.slice().sort((a, b) => {
    const va = pqSortValue(a, key), vb = pqSortValue(b, key);
    const ma = va == null || Number.isNaN(va), mb = vb == null || Number.isNaN(vb);
    if (ma && mb) return String(a.slot.id).localeCompare(String(b.slot.id));
    if (ma) return 1;
    if (mb) return -1;
    if (va < vb) return -d;
    if (va > vb) return d;
    return String(a.slot.id).localeCompare(String(b.slot.id));
  });
}
function pqVisibleRows() {
  return pqSortRows(pqRows().filter(row => pqRowMatch(row, qualityFilter)), qualityFilter.sort, qualityFilter.dir || 1);
}

/* —— 概览摘要 —— */
function pqCounts(rows) {
  const c = { total: rows.length, enabled: 0, all_passed: 0, partial: 0, none_passed: 0, inconclusive: 0, source_error: 0, untested: 0, stale: 0, disabled: 0 };
  for (const row of rows) {
    if (row.slot.enabled !== false) c.enabled++;
    if (c[row.status] !== undefined) c[row.status]++;
  }
  return c;
}
function pqSummaryHTML() {
  const all = pqRows(), rows = pqVisibleRows(), c = pqCounts(rows);
  const enabledAll = all.filter(r => r.slot.enabled !== false).length;
  const other = c.inconclusive + c.source_error + c.untested + c.stale;
  const observed = new Set(), ips = new Set();
  for (const row of rows) {
    if (!['all_passed','partial','none_passed'].includes(row.status)) continue;
    for (const ex of (row.sm && row.sm.latest && row.sm.latest.exits || [])) {
      if (ex.ip) { ips.add(ex.ip); observed.add(row.slot.id); }
    }
  }
  const filtered = !!(String(qualityFilter.q || '').trim() || qualityFilter.status || qualityFilter.grade || qualityFilter.group);
  let h = '<span class="pq-s"><i>已启用</i> <b>' + enabledAll + '/' + all.length + '</b></span>' +
    '<span class="pq-s"><i>全部成功</i> <b class="ok">' + c.all_passed + '</b></span>' +
    '<span class="pq-s"><i>部分成功</i> <b class="warn">' + c.partial + '</b></span>' +
    '<span class="pq-s"><i>全部失败</i> <b class="bad">' + c.none_passed + '</b></span>' +
    '<span class="pq-s"><i>其余</i> <b>' + other + '</b></span>' +
    '<span class="pq-s"><i>独立出口</i> <b>' + ips.size + '</b> / 已观测 <b>' + observed.size + '</b> 槽</span>';
  if (filtered) h += '<span class="pq-s pq-sf">筛选 <b>' + rows.length + '</b> / 全部 <b>' + all.length + '</b></span>';
  return h;
}
function renderQualitySummary() {
  const el = $('pqSummary');
  if (!el) return;
  if (!qualityData) {
    el.innerHTML = '<span class="hint">' + esc(pqDisabledReason()) + '</span>';
    return;
  }
  el.innerHTML = pqSummaryHTML();
}
function pqFillGroupOptions() {
  const sel = $('pqGroupFilter');
  if (!sel) return;
  const groups = new Set();
  const sums = (qualityData && qualityData.slot_summaries) || {};
  for (const id of Object.keys(sums)) {
    const g = sums[id] && sums[id].metadata && sums[id].metadata.group;
    if (g) groups.add(g);
  }
  const cur = qualityFilter.group || '';
  sel.innerHTML = '<option value="">全部分组</option>' + [...groups].sort().map(g =>
    '<option value="' + esc(g) + '"' + (g === cur ? ' selected' : '') + '>' + esc(g) + '</option>').join('');
}
function renderQualityMonitorInfo() {
  const nodes = (qualityData && qualityData.nodes) || [];
  const nEl = $('pqNodes'), bEl = $('pqBudget');
  if (nEl) nEl.innerHTML = nodes.length ? nodes.map(n => '<span class="tag mute">' + esc(n.id) + (n.region ? ' · ' + esc(n.region) : '') + '</span>').join(' ') : '<span class="hint">未登记检测节点</span>';
  if (bEl) {
    const b = (qualityData && qualityData.budget) || {};
    bEl.textContent = '今日剩余：' + (pqIsNum(b.remaining_bytes) ? (Number(b.remaining_bytes) / 1048576).toFixed(1) + ' MiB' : '—') + ' 下载 · ' + (pqIsNum(b.remaining_echoes) ? b.remaining_echoes : '—') + (pqCaps().domestic ? ' 次轻量请求' : ' 次回显') +
      (pqEnabled() ? ' · 已占用 ' + ((b.used_bytes || 0) / 1048576).toFixed(1) + ' MiB · 预留 ' + ((b.reserved_bytes || 0) / 1048576).toFixed(1) +
        ' MiB · 实收 ' + (b.actual_bytes || 0) + ' 字节' + (b.reset_at ? ' · 本地 ' + pqTimeText(b.reset_at) + ' 重置' : '') : '');
  }
}
function renderQualityAll() {
  renderProxySlots();
  renderQualityAlerts();
  renderQualityJob();
  renderQualityMonitorInfo();
  pqFillGroupOptions();
  const dis = $('pqDisabled');
  if (dis) {
    const reason = qualityData ? pqDisabledReason() : (qualityError || '');
    dis.hidden = !reason;
    dis.textContent = reason;
  }
  const asof = $('pqAsOf');
  if (asof) asof.textContent = qualityData && qualityData.as_of ? '数据截至 ' + pqTimeText(qualityData.as_of) : '';
  renderQualitySelection();
}

/* —— 列表：表格 + 卡片（同一数据，两套 DOM，CSS 按屏宽切换）—— */
function pqGradeHTML(r) {
  const q = r && r.quality;
  const verdict = r ? (PQ_VERDICT_LABEL[r.verdict] || r.verdict || '') : '';
  if (!q || !q.grade) return '<span class="pq-mute">未评级</span>' + (verdict ? '<div class="hint">' + esc(verdict) + '</div>' : '');
  return '<span class="pq-grade pq-g-' + (PQ_GRADE_CLASS[q.grade] || '') + '">' + esc(q.grade) + '</span> <b class="pq-score">' + (q.score != null ? esc(q.score) : '—') + '</b>' +
    (verdict ? '<div class="hint">' + esc(verdict) + '</div>' : '');
}
function pqMetricLatencyHTML(r) {
  const med = pqLatencyMedian(r), mad = pqLatencyMAD(r);
  if (med == null) return '<span class="pq-mute">—</span>';
  return '<span class="pq-big">' + pqR(med) + '<i> ms</i></span>' + (mad != null ? '<span class="pq-sub">± ' + pqR(mad) + ' ms</span>' : '');
}
function pqMetricDownloadHTML(r) {
  const d = (r && r.download) || {}, mbps = pqSpeed(r);
  if (mbps != null) return '<span class="pq-big">' + Number(mbps).toFixed(2) + '<i> Mbps</i></span>' + (pqIsNum(d.elapsed_ms) ? '<span class="pq-sub">' + pqR(d.elapsed_ms) + ' ms</span>' : '');
  return '<span class="pq-mute">' + esc(PQ_DL_LABEL[d.state] || d.state || '—') + '</span>';
}
function pqMetricSuccessHTML(r) {
  const s = pqSuccessOf(r), a = pqAttemptedOf(r);
  if (s == null) return '<span class="pq-mute">—</span>';
  return '<span class="pq-big">' + s + '/' + (a == null ? '?' : a) + '</span>';
}
function pqSlotActionsHTML(slot) {
  const id = esc(slot.id);
  const enabled = slot.enabled !== false;
  const qbtn = '<button class="xs" type="button" data-p="quality" data-id="' + id + '"' + (pqEnabled() && enabled ? '' : ' disabled') + '>' + (pqCaps().domestic ? '完整检测' : '检测') + '</button>';
  return '<div class="pq-acts">' + qbtn +
    '<button class="xs" type="button" data-p="detail" data-id="' + id + '">详情</button>' +
    '<details class="pq-more"><summary aria-label="更多操作" title="更多操作">⋯</summary><div class="pq-menu">' +
    '<button class="xs" type="button" data-p="edit" data-id="' + id + '">编辑</button>' +
    '<button class="xs" type="button" data-p="quick" data-id="' + id + '"' + (pqEnabled() && enabled ? '' : ' disabled') + '>快速检测</button>' +
    '<button class="xs" type="button" data-p="probe" data-id="' + id + '"' + (!enabled ? ' disabled' : '') + '>原连通诊断</button>' +
    '<button class="xs" type="button" data-p="toggle" data-id="' + id + '">' + (enabled ? '停用' : '启用') + '</button>' +
    '<button class="xs danger" type="button" data-p="delete" data-id="' + id + '">删除</button>' +
    '</div></details></div>';
}
function pqSlotRowHTML(row) {
  const slot = row.slot, sm = row.sm || {}, meta = sm.metadata || {}, r = sm.latest || null;
  const st = PQ_STATUS_TEXT[row.status] || PQ_STATUS_TEXT.untested;
  const exit = pqExitSummary(r);
  const checked = qualitySelected.has(slot.id) ? ' checked' : '';
  const tags = (meta.tags || []).map(t => '<span class="tag mute">' + esc(t) + '</span>').join(' ');
  const group = meta.group ? '<span class="tag">' + esc(meta.group) + '</span>' : '';
  const speed = slot.speed_tier === 'high' ? '<span class="tag ok">高速</span>' : slot.speed_tier === 'low' ? '<span class="tag mute">低速</span>' : '';
  return '<tr class="pq-row' + (slot.enabled === false ? ' off' : '') + '" data-pqid="' + esc(slot.id) + '">' +
    '<td class="pq-ck"><input type="checkbox" data-pqselect="' + esc(slot.id) + '" aria-label="选择 ' + esc(slot.name || slot.id) + '"' + checked + '></td>' +
    '<td class="pq-line"><div class="pq-name"><button type="button" class="pq-link" data-p="detail" data-id="' + esc(slot.id) + '">' + esc(slot.name || slot.id) + '</button>' +
    '<span class="tag ' + (slot.enabled === false ? 'mute' : 'ok') + '">' + (slot.enabled === false ? '停用' : '启用') + '</span>' + speed +
    '<span class="tag ' + st[0] + '">' + st[1] + '</span>' + pqLastAttemptTag(sm) + '</div>' +
    '<div class="hint">' + esc(slot.scheme || 'http') + '://' + esc(slot.host || '') + ':' + esc(slot.port || '') + ' · 代际 ' + esc(slot.transport_generation) +
    ' · ' + esc(slot.binding_count == null ? 0 : slot.binding_count) + ' 个绑定' + (group ? ' · ' + group : '') + (tags ? ' ' + tags : '') + '</div></td>' +
    '<td class="pq-exit"><div class="pq-exit-main">' + esc(exit.main) + '</div><div class="hint">' + esc(exit.sub) + '</div></td>' +
    '<td class="pq-mcell">' + pqMetricLatencyHTML(r) + '</td>' +
    '<td class="pq-mcell">' + pqMetricDownloadHTML(r) + '</td>' +
    '<td class="pq-mcell">' + pqMetricSuccessHTML(r) + '<div class="hint">业务 ' + esc(pqBusinessText(sm.business)) + '</div></td>' +
    '<td class="pq-qcell">' + pqGradeHTML(r) + '</td>' +
    '<td class="c-acts">' + pqSlotActionsHTML(slot) + '</td></tr>';
}
function pqTableHTML(rows) {
  return '<div class="pq-table-wrap"><table class="acc pq-table"><thead><tr>' +
    '<th class="pq-ck"><input type="checkbox" data-pqall="1" aria-label="选择当前筛选全部可测槽"></th>' +
    '<th><button type="button" class="pq-sortbtn" data-pqsort="name">线路 / 绑定</button></th>' +
    '<th>出口 / 地区</th>' +
    '<th><button type="button" class="pq-sortbtn" data-pqsort="latency">延迟 · 波动</button></th>' +
    '<th><button type="button" class="pq-sortbtn" data-pqsort="speed">下载</button></th>' +
    '<th><button type="button" class="pq-sortbtn" data-pqsort="success">成功率</button></th>' +
    '<th><button type="button" class="pq-sortbtn" data-pqsort="score">质量</button></th>' +
    '<th class="c-acts">操作</th></tr></thead><tbody>' + rows.map(pqSlotRowHTML).join('') + '</tbody></table></div>';
}
function pqCardHTML(row) {
  const slot = row.slot, sm = row.sm || {}, meta = sm.metadata || {}, r = sm.latest || null;
  const st = PQ_STATUS_TEXT[row.status] || PQ_STATUS_TEXT.untested;
  const exit = pqExitSummary(r);
  const checked = qualitySelected.has(slot.id) ? ' checked' : '';
  const med = pqLatencyMedian(r), mad = pqLatencyMAD(r), mbps = pqSpeed(r);
  return '<article class="pq-card' + (slot.enabled === false ? ' off' : '') + '" data-pqid="' + esc(slot.id) + '">' +
    '<header><input type="checkbox" data-pqselect="' + esc(slot.id) + '" aria-label="选择 ' + esc(slot.name || slot.id) + '"' + checked + '>' +
    '<button type="button" class="pq-link" data-p="detail" data-id="' + esc(slot.id) + '">' + esc(slot.name || slot.id) + '</button>' +
    '<span class="tag ' + st[0] + '">' + st[1] + '</span><span class="grow"></span>' + pqGradeHTML(r) + '</header>' + pqLastAttemptTag(sm) +
    '<div class="pq-card-m4">' +
    '<div><span class="k">延迟</span><b>' + (med == null ? '—' : pqR(med) + ' ms') + '</b><span class="s">' + (mad != null ? '± ' + pqR(mad) : '') + '</span></div>' +
    '<div><span class="k">下载</span><b>' + (mbps == null ? '—' : Number(mbps).toFixed(2)) + '</b><span class="s">' + (mbps == null ? esc(PQ_DL_LABEL[(r && r.download && r.download.state) || ''] || '—') : 'Mbps') + '</span></div>' +
    '<div><span class="k">成功率</span><b>' + esc(pqSuccessText(r)) + '</b><span class="s">' + esc('业务 ' + pqBusinessText(sm.business)) + '</span></div>' +
    '<div><span class="k">出口</span><b>' + esc(exit.main) + '</b><span class="s">' + esc(exit.sub) + '</span></div>' +
    '</div>' +
    '<div class="hint pq-card-exit">' + esc(slot.scheme || 'http') + '://' + esc(slot.host || '') + ':' + esc(slot.port || '') + ' · 代际 ' + esc(slot.transport_generation) + ' · ' + esc(slot.binding_count == null ? 0 : slot.binding_count) + ' 个绑定' +
    (meta.group ? ' · ' + esc(meta.group) : '') + ((meta.tags || []).length ? ' · ' + esc((meta.tags || []).join(' ')) : '') + '</div>' +
    '<footer>' + pqSlotActionsHTML(slot) + '</footer></article>';
}
function pqCardsHTML(rows) { return '<div class="pq-cards">' + rows.map(pqCardHTML).join('') + '</div>'; }
function pqFocusSnapshot() {
  const a = document.activeElement;
  if (!a || !a.dataset) return null;
  if (a.dataset.pqselect) return { kind: 'select', id: a.dataset.pqselect };
  if (a.dataset.p) return { kind: 'p', p: a.dataset.p, id: a.dataset.id };
  if (a.id) return { kind: 'id', id: a.id };
  return null;
}
function pqFocusRestore(snap) {
  if (!snap || typeof document.querySelector !== 'function') return;
  let el = null;
  try {
    if (snap.kind === 'select') el = document.querySelector('[data-pqselect="' + snap.id + '"]');
    else if (snap.kind === 'p') el = document.querySelector('button[data-p="' + snap.p + '"][data-id="' + snap.id + '"]');
    else el = document.getElementById(snap.id);
  } catch (e) { el = null; }
  if (el && typeof el.focus === 'function') el.focus();
}
function pqPageRows(rows) {
  const pages = Math.max(1, Math.ceil(rows.length / qualityPageSize));
  qualityPage = Math.max(1, Math.min(pages, qualityPage));
  return rows.slice((qualityPage-1)*qualityPageSize, qualityPage*qualityPageSize);
}
function renderProxySlots() {
  renderQualitySummary();
  const focusSnap = pqFocusSnapshot();
  const host = $('proxySlots');
  if (!host) return;
  if (!proxyData) { host.innerHTML = '<div class="empty">正在载入代理配置…</div>'; return; }
  const slots = proxyData.slots || [];
  $('pqPager').hidden = true;
  if (!slots.length) {
    host.className = 'pq-hosts';
    host.innerHTML = '<div class="empty"><div class="big">暂无代理槽</div>添加 HTTP / HTTPS / SOCKS5 代理后，再为账号固定绑定。</div>';
    renderQualitySelection();
    return;
  }
  const rows = pqVisibleRows();
  if (!rows.length) {
    host.className = 'pq-hosts';
    host.innerHTML = '<div class="empty">当前筛选没有匹配的代理槽。 <button class="xs" type="button" data-pqreset="1">清除筛选</button></div>';
    renderQualitySelection();
    return;
  }
  host.className = 'pq-hosts' + (qualityLayout === 'card' ? ' pq-layout-card' : qualityLayout === 'table' ? ' pq-layout-table' : '');
  const pageRows = pqPageRows(rows);
  const pages = Math.ceil(rows.length / qualityPageSize);
  $('pqPager').hidden = rows.length <= 25;
  $('pqPageLabel').textContent = qualityPage + ' / ' + pages + ' · 共 ' + rows.length + ' 条';
  $('pqPrev').disabled = qualityPage === 1;
  $('pqNext').disabled = qualityPage === pages;
  host.innerHTML = pqTableHTML(pageRows) + pqCardsHTML(pageRows);
  renderQualitySelection();
  pqFocusRestore(focusSnap);
}

/* —— 选择与预算 —— */
function pqGenerationOf(slot, sm) {
  const g = slot && slot.transport_generation != null ? slot.transport_generation : (sm && sm.generation);
  return g == null ? NaN : Number(g);
}
function pqSelectionIds() {
  const rows = pqRows();
  if (qualitySelected.size) return rows.filter(row => qualitySelected.has(row.slot.id) && row.slot.enabled !== false);
  return pqVisibleRows().filter(row => row.slot.enabled !== false);
}
function pqClearBulkPreview() { qualityBulkPreview = null; renderQualityBulkPreview(); }
function pqToggleSelect(id, on) {
  qualityWholePool = false;
  pqClearBulkPreview();
  if (on === undefined) on = !qualitySelected.has(id);
  if (on) qualitySelected.add(id); else qualitySelected.delete(id);
  renderQualitySelection();
}
function pqClearSelection() {
  qualityWholePool = false;
  pqClearBulkPreview();
  qualitySelected.clear();
  renderProxySlots();
}
function pqSelectAllVisible(on) {
  pqClearBulkPreview();
  qualityWholePool = false;
  const rows = pqPageRows(pqVisibleRows());
  for (const row of rows) {
    if (on) qualitySelected.add(row.slot.id); else qualitySelected.delete(row.slot.id);
  }
  renderProxySlots();
}
function pqPlanDownloadMiB(mode, count) {
  if (pqCaps().download === false) return 0;
  const per = mode === 'quick' ? 0 : mode === 'deep' ? 8 : 2;
  return per * count;
}
function renderQualitySelection() {
  const note = $('pqSelNote');
  const budget = $('pqBudgetNote');
  const btn = $('pqRunBtn');
  if (!note || !budget || !btn) return;
  const all = pqRows();
  const picked = pqSelectionIds();
  const selSize = qualitySelected.size;
  $('pqCompareSlots').hidden = !pqEnabled() || selSize < 2 || selSize > 4;
  const visible = pqVisibleRows();
  const page = pqPageRows(visible);
  const selectedHere = page.filter(r => qualitySelected.has(r.slot.id)).length;
  $('pqSelectAll').checked = !!page.length && selectedHere === page.length;
  $('pqSelectAll').indeterminate = !!selectedHere && selectedHere < page.length;
  const hidden = selSize - selectedHere;
  const domestic = pqCaps().domestic === true;
  const picker = $('pqMode');
  if (picker && picker.options) {
    for (const opt of picker.options) {
      if (opt.value === 'deep') opt.hidden = opt.disabled = domestic;
      if (opt.value === 'standard') opt.textContent = domestic ? '完整' : '综合';
    }
    if (domestic && (!picker.dataset.cnReady || picker.value === 'deep')) picker.value = 'quick';
    picker.dataset.cnReady = domestic ? '1' : '';
  }
  const mode = (picker && picker.value) || 'standard';
  const label = domestic && mode === 'standard' ? '完整' : PQ_MODE_LABEL[mode] || mode;
  const n = picked.length;
  note.textContent = selSize
    ? '已选 ' + selSize + ' 条' + (hidden ? ' · 含隐藏 ' + hidden + ' 条' : '') + (n === 0 ? ' · 均不可测' : '')
    : '未选择 · 将提交当前筛选 ' + n + ' 条可测槽';
  budget.textContent = n ? '预算 ' + label + ' ' + n + ' 条 · 测速正文 ≤ ' + pqPlanDownloadMiB(mode, n) + ' MiB' : '';
  if (domestic && n) budget.textContent += ' · 每条百度 5 次，IPIP 查出口 1 次' + (pqPlanDownloadMiB(mode,n) ? '，腾讯云下载 2 MiB' : '');
  const deepMissing = mode === 'deep' && !pqCaps().deep;
  if (deepMissing) budget.textContent = '深度检测需要三个地区的节点';
  else if (mode !== 'quick' && pqCaps().download === false) budget.textContent += ' · 仅采样，不评级';
  btn.disabled = qualitySubmitting || pqJobActive(qualityJob) || !pqEnabled() || n === 0 || deepMissing || n > 500;
  btn.textContent = '一键' + label + '检测';
  $('pqMobileText').textContent = (selSize ? '已选 ' + selSize + (hidden ? '（隐藏 ' + hidden + '）' : '') : '筛选范围') + ' · ' + (budget.textContent || '无可测槽');
  $('pqMobileBtn').textContent = btn.textContent;
  $('pqMobileBtn').disabled = btn.disabled;
}
function pqSortBy(key) {
  if (qualityFilter.sort === key) qualityFilter.dir = (qualityFilter.dir || 1) === 1 ? -1 : 1;
  else { qualityFilter.sort = key; qualityFilter.dir = 1; }
  renderProxySlots();
}

/* —— 任务：创建、轮询、取消、恢复 —— */
function pqJobActive(j) { const s = typeof j === 'string' ? j : (j && j.state); return s === 'queued' || s === 'running' || s === 'canceling'; }
function pqJobNormalize(j) {
  return {
    job_id: String(j.job_id || ''), state: j.state || 'queued', mode: j.mode || '',
    total: Number(j.total || 0), completed: Number(j.completed || 0), failed: Number(j.failed || 0),
    skipped: Number(j.skipped || 0), canceled: Number(j.canceled || 0), running: Number(j.running || 0),
    queued: Number(j.queued || 0), cursor: j.cursor == null ? null : j.cursor,
    items: Array.isArray(j.items) ? j.items.slice() : [],
  };
}
function pqJobMerge(job, inc) {
  const next = Object.assign({}, job);
  if (inc.reset === true) next.items = [];
  for (const k of ['state', 'mode', 'total', 'completed', 'failed', 'skipped', 'canceled', 'running', 'queued']) {
    if (inc[k] != null) next[k] = typeof next[k] === 'number' ? Number(inc[k]) : inc[k];
  }
  if (inc.cursor != null) next.cursor = inc.cursor;
  if (Array.isArray(inc.items)) {
    const map = new Map((next.items || []).map(it => [it.id, it]));
    for (const it of inc.items) {
      if (!it || !it.id) continue;
      map.set(it.id, Object.assign({}, map.get(it.id) || {}, it));
    }
    next.items = [...map.values()];
  }
  return next;
}
function pqScheduleJobPoll(delay) {
  if (qualityJobTimer) { clearTimeout(qualityJobTimer); qualityJobTimer = null; }
  qualityJobTimer = setTimeout(pqPollJob, delay);
}
function renderQualityJob() {
  const bar = $('pqJobBar'), text = $('pqJobText'), cancel = $('pqJobCancel');
  if (!bar) return;
  renderQualitySelection();
  if (!qualityJob) { bar.hidden = true; return; }
  bar.hidden = false;
  const j = qualityJob;
  if (text) text.innerHTML = '本批 <b>' + (j.completed+j.failed+j.canceled+j.skipped) + '/' + j.total + '</b> 已结束 · 已生成报告 ' + j.completed +
    ' · 失败 ' + j.failed + ' · 跳过 ' + j.skipped + ' · 取消 ' + j.canceled + ' · 运行 ' + j.running + ' · 排队 ' + j.queued +
    ' <span class="hint">' + esc(PQ_MODE_LABEL[j.mode] || j.mode || '') + ' · ' + esc(PQ_STATE_LABEL[j.state] || j.state || '') + '</span>';
  if (cancel) cancel.hidden = !pqJobActive(j.state);
  const retry = $('pqJobRetry');
  if (retry) retry.hidden = pqJobActive(j.state) || !pqFailedTargets(j).length;
}
function pqFailedTargets(job) {
  const rows = new Map(pqRows().map(r => [r.slot.id, r.slot]));
  return (job.items || []).filter(it => {
    const slot = rows.get(it.id), r = it.summary;
    if (!slot || !slot.enabled || slot.transport_generation !== it.generation) return false;
    return ['failed','error'].includes(it.state) || (it.state === 'completed' && r &&
      (r.verdict !== 'all_passed' || (r.download && !['ok','disabled','limited','too_fast'].includes(r.download.state))));
  }).map(it => ({id:it.id, generation:it.generation}));
}
async function pqRetryFailed() {
  if (!qualityJob || pqJobActive(qualityJob.state) || !pqEnabled()) return;
  const targets = pqFailedTargets(qualityJob), mode = qualityJob.mode;
  if (targets.length && confirm('只重测 ' + targets.length + ' 条本批失败且代际未变的线路？下载正文最多 ' + pqPlanDownloadMiB(mode, targets.length) + ' MiB。')) await pqSubmitJob(mode,targets);
}
async function pqPollJob() {
  if (!qualityJob || !qualityJob.job_id || !pqJobActive(qualityJob.state)) return;
  const epoch = qualityJobEpoch;
  let url = 'proxy-quality/jobs/' + encodeURIComponent(qualityJob.job_id);
  if (qualityJob.cursor != null && qualityJob.cursor !== '') url += '?after=' + encodeURIComponent(qualityJob.cursor);
  try {
    const r = await api(url);
    if (epoch !== qualityJobEpoch || !qualityJob) return;
    qualityJobBackoff = 0;
    qualityJob = pqJobMerge(qualityJob, r || {});
    renderQualityJob();
    if (pqJobActive(qualityJob.state)) {
      if ((r.items || []).some(it => it.report_id)) loadQuality(true);
      pqScheduleJobPoll(2000);
    } else {
      const j = qualityJob;
      toast('检测批次' + (PQ_STATE_LABEL[j.state] || j.state) + '：' + j.completed + '/' + j.total + ' 已生成报告', j.state === 'completed' ? 'ok' : 'err');
      loadQuality(true);
    }
  } catch (e) {
    if (epoch !== qualityJobEpoch) return;
    if ([401,403,404].includes(e.status)) {
      qualityJob = null; qualityJobEpoch++; renderQualityJob(); loadQuality(true); return;
    }
    const seq = [4000, 8000, 16000, 30000];
    qualityJobBackoff = Math.min(qualityJobBackoff + 1, seq.length);
    const text = $('pqJobText');
    if (text) text.textContent = '任务查询失败：' + pqErrorText(e) + '（' + Math.round(seq[qualityJobBackoff - 1] / 1000) + ' 秒后重试）';
    pqScheduleJobPoll(seq[qualityJobBackoff - 1]);
  }
}
async function pqCancelJob() {
  if (!qualityJob || !pqJobActive(qualityJob.state)) return;
  try {
    const r = await api('proxy-quality/jobs/' + encodeURIComponent(qualityJob.job_id) + '/cancel', { method: 'POST', body: '{}' });
    if (qualityJob) {
      if (r && r.state) qualityJob = pqJobMerge(qualityJob, r);
      else if (qualityJob.state !== 'canceled') qualityJob.state = 'canceling';
      renderQualityJob();
    }
  } catch (e) { toast('停止失败：' + pqErrorText(e), 'err'); }
}
async function pqSubmitJob(mode, targets) {
  if (!qualityData || qualitySubmitting || pqJobActive(qualityJob)) return;
  const body = {
    mode,
    profile_version: qualityData.profile_version || '',
    targets: targets.slice().sort((a,b) => a.id.localeCompare(b.id)), download: mode !== 'quick' && pqCaps().download !== false,
  };
  const key = JSON.stringify(body);
  if (!qualityPendingIntent || qualityPendingIntent.key !== key || Date.now()-qualityPendingIntent.at >= 86400000)
    qualityPendingIntent = {key, id:proxyOperationID(), at:Date.now()};
  body.operation_id = qualityPendingIntent.id;
  qualitySubmitting = true;
  renderQualitySelection();
  try {
    const r = await api('proxy-quality/jobs', { method: 'POST', body: JSON.stringify(body) });
    if (!r.job_id) throw new Error('未收到任务编号，请按相同范围重试');
    qualityPendingIntent = null;
    qualityJob = pqJobNormalize(Object.assign({ job_id: r.job_id, state: r.state || 'queued', mode, total: r.total != null ? r.total : targets.length, queued: r.queued != null ? r.queued : targets.length }, r));
    qualityJobEpoch++;
    qualityJobBackoff = 0;
    renderQualityJob();
    pqScheduleJobPoll(2000);
    toast(r.reused ? '已复用同批检测任务（取消会影响全批）' : '已创建检测任务', 'ok');
    return qualityJob;
  } catch (e) {
    if (e.status >= 400 && e.status < 500) qualityPendingIntent = null;
    toast('提交检测失败：' + pqErrorText(e), 'err');
    return null;
  } finally {
    qualitySubmitting = false;
    renderQualitySelection();
  }
}
async function pqStartBatch(mode) {
  mode = mode || ($('pqMode') && $('pqMode').value) || 'standard';
  if (!pqEnabled()) { toast(pqDisabledReason() || '质量检测未启用', 'err'); return; }
  if (qualityJob && pqJobActive(qualityJob.state)) { toast('已有检测任务进行中，请等待完成或先停止', 'err'); return; }
  if (mode === 'deep' && !pqCaps().deep) { toast('深度检测需要三个地区的节点', 'err'); return; }
  const picked = pqSelectionIds();
  if (!picked.length) { toast('没有可检测的启用槽', 'err'); return; }
  const targets = [];
  for (const row of picked) {
    const g = pqGenerationOf(row.slot, row.sm);
    if (!Number.isSafeInteger(g)) { toast('槽 ' + row.slot.id + ' 的代际超出安全整数范围，请升级格式后重试', 'err'); return; }
    targets.push({ id: row.slot.id, generation: g });
  }
  const pageIDs = new Set(pqPageRows(pqVisibleRows()).map(r=>r.slot.id));
  const hidden = [...qualitySelected].filter(id => !pageIDs.has(id)).length;
  const totalMiB = pqPlanDownloadMiB(mode, targets.length);
  const reasons = [];
  if (qualityWholePool) reasons.push('全部启用槽');
  if (mode === 'deep') reasons.push('深度检测（三节点）');
  if (hidden > 0) reasons.push('含隐藏选中 ' + hidden + ' 条');
  if (!qualitySelected.size && targets.length > 25) reasons.push('当前筛选全量 ' + targets.length + ' 条');
  if (totalMiB > 100) reasons.push('测速正文预算 ' + totalMiB + ' MiB');
  if (reasons.length && !confirm('确认提交 ' + targets.length + ' 条' + (PQ_MODE_LABEL[mode] || mode) + '检测：' + reasons.join('、') + '？预计下载 ' + totalMiB + ' MiB。')) return;
  await pqSubmitJob(mode, targets);
}
async function pqStartJobForSlot(id, mode) {
  if (!pqEnabled()) { toast(pqDisabledReason() || '质量检测未启用', 'err'); return; }
  if (qualityJob && pqJobActive(qualityJob.state)) { toast('已有检测任务进行中，请等待完成或先停止', 'err'); return; }
  const slot = (proxyData && proxyData.slots || []).find(s => s.id === id);
  if (!slot) return;
  const g = pqGenerationOf(slot, pqSummaryOf(id));
  if (!Number.isSafeInteger(g)) { toast('代际超出安全整数范围，请升级格式后重试', 'err'); return; }
  if (mode === 'deep' && !confirm('确认对 ' + esc(slot.name || slot.id) + ' 提交深度检测（三节点，约 8 MiB）？')) return;
  await pqSubmitJob(mode, [{ id, generation: g }]);
}
function pqAdoptActiveJob() {
  const list = (qualityData && qualityData.active_jobs) || [];
  const act = list.find(j => j && pqJobActive(j.state));
  if (!act) return;
  if (qualityJob && qualityJob.job_id === act.job_id) return;
  qualityJob = pqJobNormalize(act);
  qualityJobEpoch++;
  qualityJobBackoff = 0;
  renderQualityJob();
  pqScheduleJobPoll(2000);
}

/* —— 批量代理管理（预览 → 确认）—— */
function pqCountOf(v) {
  if (Array.isArray(v)) return v.length;
  if (typeof v === 'number') return v;
  if (v && typeof v === 'object') return Object.keys(v).length;
  return 0;
}
function renderQualityBulkPreview() {
  const el = $('pqBulkPreview'), btn = $('pqBulkConfirmBtn');
  if (!el || !btn) return;
  const s = qualityBulkPreview;
  if (!s) { el.textContent = ''; btn.disabled = true; return; }
  const blocked = s.blocked || [];
  el.innerHTML = '批量' + esc(PQ_BULK_LABEL[s.action] || s.action) + '预览：影响 <b>' + pqCountOf(s.affected) + '</b> 个槽 · 涉及 <b>' + pqCountOf(s.bindings) + '</b> 个绑定' +
    (blocked.length ? ' · <span class="pq-blocked">阻塞 ' + blocked.length + ' 条：' + blocked.map(b => esc(b.id) + '（' + esc(pqBulkBlockedText(b.code)) + '）').join('、') + '</span>' : '') +
    (s.action === 'disable' && pqCountOf(s.bindings) ? ' · 这些账号将停止出站。' : '') +
    (blocked.length ? '。请剔除后重新预览。' : '。确认后提交同一版本。');
  btn.disabled = blocked.length > 0;
}
const PQ_BULK_LABEL = { enable: '启用', disable: '停用', high: '设为高速', low: '设为低速', delete: '删除' };
function pqBulkBlockedText(code) {
  const m = { has_bindings: '仍有账号绑定', in_use: '使用中', not_found: '槽不存在', stale: '代际已变', conflict: '版本冲突' };
  return m[code] || code || '不可执行';
}
async function pqBulkPreviewNow() {
  if (!proxyData) return;
  const ids = [...qualitySelected];
  if (!ids.length) { toast('请先勾选要批量操作的代理槽', 'err'); return; }
  const action = ($('pqBulkAction') && $('pqBulkAction').value) || 'enable';
  const body = { preview: true, expected_revision: proxyData.revision, operation_id: proxyOperationID(), action, ids };
  try {
    const r = await api('proxies/bulk', { method: 'POST', body: JSON.stringify(body) });
    qualityBulkPreview = {
      preview_id: r.preview_id, revision: r.revision != null ? r.revision : proxyData.revision,
      action, ids, affected: r.affected, bindings: r.bindings,
      blocked: Array.isArray(r.blocked) ? r.blocked : [], operation_id: body.operation_id,
    };
    renderQualityBulkPreview();
  } catch (e) {
    qualityBulkPreview = null; renderQualityBulkPreview();
    $('pqBulkPreview').textContent = pqErrorText(e);
    toast(pqErrorText(e), 'err');
  }
}
async function pqBulkConfirmNow() {
  const s = qualityBulkPreview;
  if (!s || (s.blocked || []).length) return;
  if (s.revision !== proxyData.revision || s.action !== $('pqBulkAction').value || s.ids.length !== qualitySelected.size || s.ids.some(id => !qualitySelected.has(id))) {
    pqClearBulkPreview(); toast('列表或选择有变化，请重新预览', 'err'); return;
  }
  const body = { preview: false, expected_revision: proxyData.revision, operation_id: s.operation_id, action: s.action, ids: s.ids, preview_id: s.preview_id };
  try {
    await api('proxies/bulk', { method: 'POST', body: JSON.stringify(body) });
    qualityBulkPreview = null; qualitySelected.clear();
    renderQualityBulkPreview();
    toast('批量操作已提交', 'ok');
    await loadProxies(true); loadQuality(true);
  } catch (e) {
    $('pqBulkPreview').textContent = pqErrorText(e);
    if (e.status === 409) { qualityBulkPreview = null; renderQualityBulkPreview(); }
    toast(pqErrorText(e), 'err');
  }
}

/* —— 提醒 —— */
function pqAlertText(code) {
  const m = {
    fault: '连续多轮代理故障', recovered: '代理已恢复', exit_changed: '固定出口发生改变',
    exit_recovered: '固定出口已恢复', expiry_7d: '7 天内到期', expiry_1d: '1 天内到期',
    expired: '已到期', node_anomaly: '检测源异常', node_recovered: '检测源已恢复',
  };
  return m[code] || code || '提醒';
}
function renderQualityAlerts() {
  const box = $('pqAlertsBox'), host = $('pqAlerts');
  if (!box || !host) return;
  const alerts = (qualityData && qualityData.alerts) || [];
  if (!alerts.length) { box.hidden = true; host.innerHTML = ''; return; }
  box.hidden = false;
  host.innerHTML = alerts.map(a => '<div class="pq-alert"><span class="tag warn">' + esc(pqAlertText(a.code)) + '</span> ' +
    '<b>' + esc(a.slot_id ? proxySlotLabel(a.slot_id) : '检测节点') + '</b> <span class="hint">' + esc(pqTimeText(a.at)) + '</span> ' +
    (a.acknowledged ? '<span class="tag mute">已确认</span>' : '<button class="xs" type="button" data-pqack="' + esc(a.id) + '">确认</button>') + '</div>').join('');
}
async function ackQualityAlert(id) {
  try {
    await api('proxy-quality/alerts/' + encodeURIComponent(id) + '/ack', { method: 'POST', body: '{}' });
    toast('提醒已确认', 'ok');
    await loadQuality(true);
  } catch (e) { toast(pqErrorText(e), 'err'); }
}

/* —— 详情抽屉 —— */
function openProxyDrawer(slotId, tab) {
  qualityMetaPreview = null;
  qualityDrawerReturnFocus = document.activeElement || null;
  qualityDrawer = {
    slotId, tab: tab || 'overview', detail: null, peerReports: [], loadingDetail: false,
    history: null, historyWindow: '24h', historyLoading: false, historyError: '', compare: [],
  };
  $('pqDrawerVeil').classList.add('on');
  renderQualityDrawer();
  const close = $('pqDrawerClose');
  if (close && close.focus) close.focus();
  if (pqEnabled()) {
    pqLoadDrawerHistory();
    const sm = pqCurrentSummary(pqSummaryOf(slotId));
    if (sm && sm.latest && sm.latest.report_id) pqLoadReportDetail(sm.latest.report_id);
  }
}
function closeProxyDrawer() {
  qualityMetaPreview = null;
  qualityDrawer = null;
  $('pqDrawerVeil').classList.remove('on');
  if (qualityDrawerReturnFocus && qualityDrawerReturnFocus.focus) qualityDrawerReturnFocus.focus();
  qualityDrawerReturnFocus = null;
}
function setQualityDrawerTab(tab) {
  if (!qualityDrawer) return;
  qualityDrawer.tab = tab;
  if (tab === 'history' && !qualityDrawer.history && !qualityDrawer.historyLoading && qsEnabled()) pqLoadDrawerHistory();
  if (tab === 'samples' && !qualityDrawer.detail) {
    const sm = pqCurrentSummary(pqSummaryOf(qualityDrawer.slotId));
    const rid = sm && sm.latest && sm.latest.report_id;
    if (rid) pqLoadReportDetail(rid);
  }
  renderQualityDrawer();
}
function qsEnabled() { return pqEnabled(); }
async function pqLoadReportDetail(reportId) {
  const d = qualityDrawer;
  if (!d) return;
  d.loadingDetail = true; d.detailID = reportId;
  try {
    const r = await api('proxy-quality/reports/' + encodeURIComponent(reportId));
    if (d !== qualityDrawer || d.detailID !== reportId || (r.slot_id && r.slot_id !== d.slotId)) return;
    d.detail = r;
    d.peerReports = Array.isArray(r.peer_reports) ? r.peer_reports : [];
  } catch (e) {
    d.detailError = pqErrorText(e);
  }
  if (d !== qualityDrawer || d.detailID !== reportId) return;
  d.loadingDetail = false;
  if (d.tab !== 'overview' || !d.metaDirty) renderQualityDrawer();
}
async function pqLoadDrawerHistory(more = false) {
  const d = qualityDrawer;
  if (!d || (more && (!d.nextCursor || d.historyLoading))) return;
  const request = d.historyRequest = (d.historyRequest || 0) + 1;
  if (!more) d.nextCursor = '';
  d.historyLoading = true; d.historyError = '';
  if (d.tab === 'history') renderQualityDrawer();
  try {
    const slot = ((proxyData && proxyData.slots) || []).find(s => s.id === d.slotId);
    let q = '?limit=20&window=' + encodeURIComponent(d.historyWindow);
    if (more) q += '&cursor=' + encodeURIComponent(d.nextCursor);
    if (slot && slot.transport_generation != null) q += '&generation=' + encodeURIComponent(slot.transport_generation);
    const r = await api('proxy-quality/slots/' + encodeURIComponent(d.slotId) + '/reports' + q);
    if (qualityDrawer !== d || d.historyRequest !== request) return;
    const page = Array.isArray(r.reports) ? r.reports : [];
    d.history = more ? d.history.concat(page) : page;
    d.compare = d.compare.filter(id => d.history.some(r => r.report_id === id));
    d.nextCursor = r.next_cursor || '';
  } catch (e) {
    if (qualityDrawer === d && d.historyRequest === request) d.historyError = pqErrorText(e);
  }
  if (qualityDrawer === d && d.historyRequest === request) { d.historyLoading = false; if (d.tab === 'history') renderQualityDrawer(); }
}
function pqDrawerMetricsHTML(r) {
  const l = (r && r.latency_ms) || {}, d = (r && r.download) || {};
  const exit = pqExitSummary(r);
  const med = pqLatencyMedian(r), mad = pqLatencyMAD(r), mbps = pqSpeed(r);
  const ok = pqSuccessOf(r), att = pqAttemptedOf(r);
  return '<div class="pq-dm4">' +
    '<div><span class="k">延迟中位</span><b>' + (med == null ? '—' : pqR(med)) + '</b><span class="u">ms</span><i>' + (mad == null ? '波动 —' : '波动 ' + pqR(mad) + ' ms') + '</i></div>' +
    '<div><span class="k">实测下载</span><b>' + (mbps == null ? '—' : Number(mbps).toFixed(2)) + '</b><span class="u">Mbps</span><i>' + (mbps == null ? esc(PQ_DL_LABEL[d.state] || d.state || '—') : (pqIsNum(d.bytes) ? (Number(d.bytes) / 1048576).toFixed(2) + ' MiB · ' + pqR(d.elapsed_ms || 0) + ' ms' : '')) + '</i></div>' +
    '<div><span class="k">本轮成功率</span><b>' + (ok == null ? '—' : ok + '/' + (att == null ? '?' : att)) + '</b><i>' + esc('计划 ' + (r && r.planned != null ? r.planned : '—') + ' · 已执行 ' + (r && r.attempted != null ? r.attempted : '—')) + '</i></div>' +
    '<div><span class="k">出口</span><b>' + esc(exit.main) + '</b><i>' + esc(exit.sub || '') + '</i></div>' +
    '</div>';
}
function pqQuickText(sm) {
  const q = sm && sm.quick;
  if (!q) return '暂无快速抽检';
  return '快速 ' + pqLatencyText(q) + ' · ' + pqSuccessText(q) + (q.node_id === 'cn-baidu-v1' ? ' · 出口 ' + pqExitSummary(q).main : '') + ' · ' + pqTimeText(q.finished_at || q.started_at);
}
function pqLastAttemptText(sm) {
  const a = sm && sm.last_attempt;
  if (!a) return '—';
  return (a.verdict ? (PQ_VERDICT_LABEL[a.verdict] || a.verdict) + ' · ' : '') + pqTimeText(a.finished_at || a.started_at || '');
}
function pqSharedExitHTML(slotId) {
  const groups = (qualityData && qualityData.groups) || [];
  const hit = groups.filter(g => (g.ids || []).includes(slotId));
  if (!hit.length) return '<div class="hint">未观测到共享出口（仅当前代际、15 分钟内的标准报告参与）。</div>';
  return hit.map(g => '<div class="hint"><span class="num">' + esc(g.ip) + '</span> · ' + g.ids.length + ' 槽：' +
    g.ids.map(id => {
      const sm = pqSummaryOf(id), r = sm && sm.latest;
      const sample = r && (r.exits || []).find(e => e.ip === g.ip);
      return esc(id + (sample ? ' ×' + sample.count + '（' + pqTimeText(r.finished_at) + '）' : ''));
    }).join('、') + '</div>').join('');
}
function pqDrawerOverviewHTML(slot, sm, r) {
  const business = '<div class="pq-dsec"><h4>近 24 小时业务成功率 · ' + esc(pqBusinessText(sm.business)) +
    '</h4><div class="hint">按聊天最终出站槽统计，含上游错误；取消和未知不计入分母，不参与线路评分。</div></div>';
  const meta = sm.metadata || {};
  const q = (r && r.quality) || {};
  const parts = q.parts || {};
  const partHTML = ['success', 'latency', 'stability', 'speed'].map(k =>
    '<li><span>' + PQ_PART_NAME[k] + '</span><b>' + (parts[k] != null ? esc(parts[k]) : '—') + '</b><i>/' + PQ_PART_MAX[k] + '</i></li>').join('');
  const reasons = {quick_not_rated:'快速检测只测延迟和出口',measurement_not_completed:'未完成',attempts_incomplete:'样本不全',source_anomaly:'检测源异常',download_disabled:'未开启下载',download_limited:'下载速度受限',download_too_fast:'用时过短',success_below_3:'成功样本少于 3 次'};
  const missing = (q.missing || []).map(m => reasons[m] || m).join('、');
  const warnings = (r && r.warnings) || [];
  const exitAction = pqCaps().domestic
    ? '<span class="hint">IPIP 每轮只查一次，不能判断固定出口变化。</span>'
    : '<button class="xs" type="button" data-pqact="use-exits">采用 15 分钟内有效综合或深度报告的出口</button>';
  const metaForm = '<div class="pq-dsec"><h4>元数据（分组 / 标签 / 有效期 / 固定出口预期）</h4>' +
    '<div class="grid2"><label class="fld"><span class="lb">分组</span><input id="pqMetaGroup" value="' + esc(meta.group || '') + '" maxlength="64"></label>' +
    '<label class="fld"><span class="lb">标签（| 分隔）</span><input id="pqMetaTags" value="' + esc((meta.tags || []).join('|')) + '"></label>' +
    '<label class="fld"><span class="lb">到期时间 RFC3339 或留空</span><input id="pqMetaExpires" value="' + esc(meta.expires_at || '') + '" placeholder="2027-01-01T00:00:00Z"></label>' +
    '<label class="fld"><span class="lb">固定出口预期 IP</span><input readonly id="pqMetaFixed" value="' + esc((meta.fixed_ips || []).join('|')) + '"></label></div>' +
    '<div class="pq-actions">' + exitAction + '<button class="xs" type="button" data-pqact="clear-exits">清空预期</button></div>' +
    '<div class="pq-actions"><button class="xs" type="button" id="pqMetaPreviewBtn" data-pqact="preview-meta">预览元数据</button><button class="xs primary" type="button" id="pqMetaConfirmBtn" data-pqact="confirm-meta" disabled>确认元数据</button></div>' +
    '<div class="hint" id="pqMetaPreview" role="status"></div></div>';
  if (!r) {
    return '<div class="empty"><div class="big">尚无完整主节点检测报告</div>请先发起一次检测。检测不改账号与路由。</div>' + business + metaForm;
  }
  const domestic = r.node_id === 'cn-baidu-v1';
  const modeName = domestic && r.mode === 'standard' ? '完整' : PQ_MODE_LABEL[r.mode] || r.mode || '';
  return '<div class="pq-dsec"><h4>核心指标 <span class="hint">' + esc(modeName) + ' · ' + esc(r.node_id || '') + '</span></h4>' + pqDrawerMetricsHTML(r) +
    (domestic ? '<div class="hint">延迟和成功率只统计百度响应。IPIP 单独查询一次出口，不能证明百度或腾讯云下载使用同一 IP。结果不代表 WorkBuddy 实际响应时间。</div>' : '') + '</div>' +
    '<div class="pq-dsec"><h4>评分 v1 · ' + esc(pqScoreText(r)) + '</h4>' +
    (q.score != null ? '<ul class="pq-parts">' + partHTML + '</ul>' : '<div class="hint">暂不评级：' + esc(missing || PQ_VERDICT_LABEL[r.verdict] || r.verdict || '') + '</div>') +
    (q.cap != null ? '<div class="hint">封顶：' + esc(q.cap) + '</div>' : '') +
    (q.score != null && missing ? '<div class="hint">缺项：' + esc(missing) + '</div>' : '') +
    (warnings.length ? '<div class="hint">提示：' + warnings.map(w => esc(w === 'exit_unavailable' ? 'IPIP 未返回有效出口，不影响延迟统计' : w)).join('；') + '</div>' : '') +
    '<div class="hint">报告 ' + esc(r.report_id || '—') + ' · ' + esc(pqTimeText(r.finished_at || r.started_at)) + ' · 代际 ' + esc(r.generation != null ? r.generation : '—') + ' · 方法 ' + esc(r.method_version || '—') + '</div>' +
    (!q.score && r.state ? '<div class="hint">状态：' + esc(PQ_STATE_LABEL[r.state] || r.state) + ' · ' + esc(PQ_VERDICT_LABEL[r.verdict] || r.verdict || '') + '</div>' : '') +
    '</div>' +
    business + '<div class="pq-dsec"><h4>出口明细</h4>' + pqExitsHTML(r) + '</div>' +
    '<div class="pq-dsec"><h4>快速抽检与最近尝试</h4><div class="hint">' + esc(pqQuickText(sm)) + ' · 最近尝试：' + esc(pqLastAttemptText(sm)) + '</div></div>' +
    '<div class="pq-dsec"><h4>共用出口</h4>' + pqSharedExitHTML(slot.id) + '</div>' +
    '<div class="pq-dsec"><h4>原连通诊断（旧 /proxies/{id}/test）</h4>' + proxyProbeHTML(slot) +
    '<div class="hint">原诊断使用当前 probe_mode，成功可能提前结束传输故障冷却，与新任务无关。</div></div>' +
    metaForm;
}
function pqExitsHTML(r) {
  const exits = (r && r.exits) || [];
  if (!exits.length) return '<div class="hint">尚未解析到出口信息。</div>';
  return '<table class="pq-exits"><thead><tr><th>IP</th><th>次数</th><th>地区</th><th>ASN / 组织</th><th>数据源</th></tr></thead><tbody>' +
    exits.map(e => '<tr><td class="num">' + esc(e.ip || '—') + '</td><td>' + esc(e.count == null ? '—' : e.count) + '</td><td>' +
      esc([e.country_code || e.country, e.city, e.timezone].filter(Boolean).join(' · ') || e.location_hint || '—') + '</td><td>' +
      esc([e.asn ? 'AS' + e.asn : '', e.organization, e.isp ? 'ISP: ' + e.isp : '', e.network_type].filter(Boolean).join(' ') || '—') + '</td><td>' + esc([e.source, e.database_date].filter(Boolean).join(' · ') || '—') + '</td></tr>').join('') +
    '</tbody></table>';
}
function pqDrawerSamplesHTML(d, r) {
  let h = '';
  if (d.loadingDetail) h += '<p class="hint">正在加载请求明细…</p>';
  if (d.detailError) h += '<p class="proxy-editor-error">' + esc(d.detailError) + '</p>';
  if (!r) return h + '<div class="empty">尚无检测报告。</div>';
  const samples = Array.isArray(r.samples) ? r.samples : [];
  const stages = r.node_id === 'cn-baidu-v1' ? {echo:'百度',exit:'IPIP 出口',download:'腾讯云下载'} : {};
  h += '<div class="pq-dsec"><h4>逐样本明细</h4>';
  if (!samples.length) {
    h += '<div class="hint">' + (d.loadingDetail ? '加载中…' : '该报告未包含逐样本（概览摘要不带 samples）。') +
      (r.report_id ? ' <button class="xs" type="button" data-pqact="reload-detail">加载明细</button>' : '') + '</div>';
  } else {
    h += '<table class="pq-samples"><thead><tr><th>#</th><th>阶段</th><th>耗时</th><th>HTTP</th><th>出口</th><th>结果</th><th>错误码</th></tr></thead><tbody>' +
      samples.map(s => '<tr class="' + (s.ok ? '' : 'bad') + '"><td>' + esc(s.index == null ? '' : s.index) + '</td><td>' + esc(stages[s.stage] || s.stage || '—') + '</td><td class="num">' + esc(s.elapsed_ms == null ? '—' : pqR(s.elapsed_ms) + ' ms') + '</td><td>' + esc(s.http_status || '—') + '</td><td class="num">' + esc(s.ip || '—') + '</td><td>' + (s.ok ? '<span class="tag ok">成功</span>' : '<span class="tag bad">失败</span>') + '</td><td>' + esc(s.code || '') + '</td></tr>').join('') +
      '</tbody></table>';
  }
  h += '</div>';
  h += '<div class="pq-dsec"><h4>下载</h4>' + pqDownloadHTML(r) + '</div>';
  const peers = d.peerReports || [];
  if (peers.length) {
    h += '<div class="pq-dsec"><h4>同轮辅节点（仅供参考，不混入主节点评分）</h4>' + peers.map(p =>
      '<div class="pq-peer"><b>' + esc(p.node_id || '') + '</b> ' + esc(PQ_MODE_LABEL[p.mode] || p.mode || '') + ' · ' + esc(pqSuccessText(p)) + ' · ' + esc(pqLatencyText(p)) + ' · ' + esc(pqDownloadText(p)) + '</div>').join('') + '</div>';
  }
  return h;
}
function pqDownloadHTML(r) {
  const d = (r && r.download) || {};
  const mbps = d.state === 'limited' && pqIsNum(d.mbps) ? Number(d.mbps) : pqSpeed(r);
  return '<div class="hint">状态 ' + esc(PQ_DL_LABEL[d.state] || d.state || '—') + ' · 字节 ' + esc(d.bytes == null ? '—' : d.bytes) + ' · 用时 ' + esc(d.elapsed_ms == null ? '—' : pqR(d.elapsed_ms) + ' ms') +
    ' · 速度 ' + esc(mbps == null ? '—' : Number(mbps).toFixed(2) + ' Mbps') + (d.ip ? ' · 出口 ' + esc(d.ip) : '') + '</div>';
}
function pqComparable(r) {
  return r && r.state === 'completed' && (r.mode === 'standard' || r.mode === 'deep') &&
    r.planned === 5 && r.attempted === r.planned && r.verdict !== 'source_error';
}
function pqSlotComparisonHTML() {
  if (qualitySelected.size < 2 || qualitySelected.size > 4) return '';
  const slots = (proxyData && proxyData.slots || []).filter(s => qualitySelected.has(s.id));
  if (slots.length !== qualitySelected.size) return '<p class="hint">已选线路发生变化，请重新选择。</p>';
  return '<section class="pq-dsec"><h4>已选线路对比 · 近 15 分钟完整主节点结果</h4>' +
    '<table class="pq-cmptable"><thead><tr><th>线路 / 时间</th><th>延迟 · 波动</th><th>下载</th><th>成功</th><th>质量</th><th>出口</th></tr></thead><tbody>' +
    slots.map(slot => {
      const sm = pqSummaryOf(slot.id), r = sm && sm.latest;
      const ok = pqComparable(r) && ['all_passed', 'partial', 'none_passed'].includes(pqSlotStatus(slot, sm)) &&
        r.profile_version === qualityData.profile_version && parseAPITime(r.finished_at);
      return '<tr><td>' + esc(slot.name || slot.id) + (ok ? '<br>' + esc(pqTimeText(r.finished_at)) : '') + '</td>' +
        (ok ? [pqLatencyText(r), pqDownloadText(r), pqSuccessText(r), pqScoreText(r), pqExitSummary(r).main].map(v => '<td>' + esc(v) + '</td>').join('') :
          '<td colspan="5">暂无可比报告</td>') + '</tr>';
    }).join('') + '</tbody></table></section>';
}
function pqTrendHTML(list) {
  const valid = list.filter(r => pqComparable(r) && parseAPITime(r.finished_at));
  const ref = valid[0];
  const series = valid.filter(r => r.node_id === ref.node_id && r.profile_version === ref.profile_version && r.method_version === ref.method_version && r.generation === ref.generation);
  if (series.length < 2) return '';
  const end = parseAPITime(ref.finished_at), start = parseAPITime(series[series.length - 1].finished_at);
  if (end <= start) return '';
  let html = '<section class="pq-dsec"><h4>已加载趋势 · ' + esc(ref.node_id) + ' · ' + series.length + ' 份完整报告</h4>' +
    '<div class="hint">' + esc(pqTimeText(series[series.length - 1].finished_at)) + ' — ' + esc(pqTimeText(ref.finished_at)) + ' · 缺测不补零</div>';
  for (const [label, read, unit] of [['延迟 ms', pqLatencyMedian, 'ms'], ['下载 Mbps', pqSpeed, 'Mbps'], ['成功率 %', pqSuccessRate, '%']]) {
    const points = series.filter(r => read(r) != null);
    if (points.length < 2) continue;
    const values = points.map(read), max = Math.max(...values), min = Math.min(...values);
    const dots = points.map(r => {
      const x = 2 + 96 * (parseAPITime(r.finished_at) - start) / (end - start);
      const y = min === max ? 22 : 39 - 34 * (read(r) - min) / (max - min);
      return '<circle cx="' + x + '%" cy="' + y + '" r="3" fill="currentColor"><title>' +
        esc(pqTimeText(r.finished_at) + ' · ' + read(r).toFixed(2) + ' ' + unit) + '</title></circle>';
    }).join('');
    html += '<div class="pq-trend"><span>' + label + '</span><svg role="img" aria-label="' + label + '，按时间从左到右">' + dots +
      '</svg><span>' + +min.toFixed(1) + '–' + +max.toFixed(1) + '</span></div>';
  }
  return html + '</section>';
}
function pqDrawerHistoryHTML(d) {
  let h = '<div class="pq-dsec"><div class="pq-actions"><span class="hint">时间窗：</span>' +
    ['24h', '7d', '30d'].map(w => '<button class="xs' + (d.historyWindow === w ? ' primary' : '') + '" type="button" data-pqwindow="' + w + '">' + w + '</button>').join('') +
    '<span class="grow"></span><button class="xs" type="button" data-pqact="reload-history">重新载入</button></div></div>';
  h += pqSlotComparisonHTML();
  if (d.historyLoading) h += '<p class="hint">正在读取历史报告…</p>';
  if (d.historyError) h += '<p class="proxy-editor-error">' + esc(d.historyError) + '</p>';
  const list = d.history || [];
  if (!d.historyLoading && d.history && !list.length) h += '<div class="empty">此时间窗暂无历史报告。</div>';
  if (list.length) {
    h += pqTrendHTML(list);
    h += '<div class="pq-histlist">' + list.map(r => '<label class="pq-hist">' +
      '<input type="checkbox" data-pqcmp="' + esc(r.report_id) + '"' + (d.compare.includes(r.report_id) ? ' checked' : '') + '>' +
      '<span class="num">' + esc(pqTimeText(r.finished_at || r.started_at)) + '</span>' +
      '<span class="tag mute">' + esc([PQ_MODE_LABEL[r.mode] || r.mode, r.node_id, r.state === "completed" ? "" : PQ_STATE_LABEL[r.state]].filter(Boolean).join(' · ')) + '</span>' +
      '<span>' + esc(pqLatencyText(r)) + ' · ' + esc(pqDownloadText(r)) + ' · ' + esc(pqSuccessText(r)) + ' · ' + esc(pqScoreText(r)) + '</span>' +
      '<span class="hint">' + esc(PQ_VERDICT_LABEL[r.verdict] || r.verdict || '') + '</span></label>').join('') + '</div>' +
      '<div class="hint">勾选两份报告对比（最多 2 份）。</div>';
  }
  if (d.compare.length === 2) {
    const a = list.find(r => r.report_id === d.compare[0]), b = list.find(r => r.report_id === d.compare[1]);
    if (a && b) h += pqCompareReportsHTML(a, b);
  }
  if (d.compare.length < 2 && list.length > 1) h += '<div class="hint">当前已选 ' + d.compare.length + '/2 份。</div>';
  if (d.nextCursor && !d.historyLoading) h += '<button class="xs" type="button" data-pqact="more-history">加载更多报告</button>';
  return h;
}
function pqExitChangeText(a, b) {
  const parts = [];
  for (const v6 of [false, true]) {
    const rows = [a, b].map(r => ((r && r.exits) || []).filter(e => e && e.ip && e.count > 0 && e.ip.includes(':') === v6));
    if (!rows[0].length && !rows[1].length) continue;
    const label = v6 ? 'IPv6 ' : 'IPv4 ';
    if (rows.some(xs => xs.reduce((n, e) => n + Number(e.count), 0) < 2)) {
      parts.push(label + '同族样本不足');
      continue;
    }
    const [before, after] = rows.map(xs => [...new Set(xs.map(e => e.ip))].sort().join('、'));
    parts.push(label + (before === after ? '出口未变（' + before + '）' : before + ' → ' + after));
  }
  return parts.join('；') || '暂无可比较的出口';
}
function pqCompareReportsHTML(a, b) {
  const la = pqLatencyMedian(a), lb = pqLatencyMedian(b);
  const sa = pqSpeed(a), sb = pqSpeed(b);
  const oa = pqSuccessRate(a), ob = pqSuccessRate(b);
  const qa = pqScoreOf(a), qb = pqScoreOf(b);
  if (a.node_id !== b.node_id || a.profile_version !== b.profile_version || a.method_version !== b.method_version || a.generation !== b.generation || !pqComparable(a) || !pqComparable(b)) {
    return '<div class="hint">请选择同代际、同节点与同方法版本的两份完整综合或深度报告。</div>';
  }
  function dv(x, y, unit) { if (x == null || y == null) return '—'; const n = y - x; return (n > 0 ? '+' : '') + (Math.round(n * 100) / 100) + (unit || ''); }
  return '<div class="pq-cmp"><h4>报告对比</h4><table class="pq-cmptable"><thead><tr><th>指标</th><th>' + esc(pqTimeText(a.finished_at || a.started_at)) + '</th><th>' + esc(pqTimeText(b.finished_at || b.started_at)) + '</th><th>差值</th></tr></thead><tbody>' +
    '<tr><td>延迟中位</td><td>' + esc(la == null ? '—' : pqR(la) + ' ms') + '</td><td>' + esc(lb == null ? '—' : pqR(lb) + ' ms') + '</td><td>' + esc(dv(la, lb, ' ms')) + '</td></tr>' +
    '<tr><td>下载</td><td>' + esc(sa == null ? '—' : Number(sa).toFixed(2) + ' Mbps') + '</td><td>' + esc(sb == null ? '—' : Number(sb).toFixed(2) + ' Mbps') + '</td><td>' + esc(dv(sa, sb, ' Mbps')) + '</td></tr>' +
    '<tr><td>成功率</td><td>' + esc(pqSuccessText(a)) + '</td><td>' + esc(pqSuccessText(b)) + '</td><td>' + esc(dv(oa, ob, ' 个百分点')) + '</td></tr>' +
    '<tr><td>评分</td><td>' + esc(pqScoreText(a)) + '</td><td>' + esc(pqScoreText(b)) + '</td><td>' + esc(dv(qa, qb, '')) + '</td></tr>' +
    '</tbody></table><div class="hint">出口变化：' + esc(pqExitChangeText(a, b)) + '</div></div>';
}
function pqDrawerAccountsHTML(slotId) {
  const accounts = Object.entries((proxyData && proxyData.accounts) || {}).filter(([, b]) => b && b.assigned && b.slot_id === slotId);
  if (!accounts.length) return '<div class="empty">暂无账号固定绑定到此槽。</div>';
  return '<button type="button" class="xs" data-pqact="bindings">前往账号绑定</button>' +
    accounts.map(([uid, b]) => '<div class="pq-acct"><b>' + esc(uid) + '</b><div class="hint">' + proxyRouteHTML(b).replace(/<[^>]+>/g, ' ').replace(/\s+/g, ' ').trim() + '</div></div>').join('');
}
function renderQualityDrawer() {
  const d = qualityDrawer;
  if (!d) return;
  const slot = ((proxyData && proxyData.slots) || []).find(s => s.id === d.slotId) || { id: d.slotId, name: d.slotId, enabled: true, transport_generation: 0 };
  const sm = pqCurrentSummary(pqSummaryOf(d.slotId),slot) || {};
  const r = d.detail || sm.latest || null;
  $('pqDrawerTitle').textContent = (slot.name || slot.id) + ' · 代理详情';
  $('pqDrawerSub').textContent = '代际 ' + (slot.transport_generation != null ? slot.transport_generation : '—') + ' · ' + (slot.enabled === false ? '已停用' : '已启用') +
    ' · ' + String(slot.id || d.slotId) + ' · 元数据版本 ' + (qualityData ? (qualityData.metadata_revision != null ? qualityData.metadata_revision : '—') : '—');
  const body = $('pqDrawerBody');
  for (const btn of $('pqDrawerTabs').querySelectorAll('[data-pqdt]')) {
    btn.classList.toggle('on', btn.dataset.pqdt === d.tab);
    btn.setAttribute('aria-selected', String(btn.dataset.pqdt === d.tab));
  }
  if (d.tab === 'overview') body.innerHTML = pqDrawerOverviewHTML(slot, sm, r);
  else if (d.tab === 'samples') body.innerHTML = pqDrawerSamplesHTML(d, r);
  else if (d.tab === 'history') body.innerHTML = pqDrawerHistoryHTML(d);
  else body.innerHTML = pqDrawerAccountsHTML(d.slotId);
}

/* —— 监控设置 —— */
function pqSetEstimate() {
  const el = $('pqSetEstimate');
  if (!el) return;
  const interval = Math.max(1, Number($('pqSetInterval').value) || 30);
  const n = qualitySettingsTargets.length;
  const quickPerDay = Math.ceil(1440 / interval);
  const dailyStd = $('pqSetDailyStandard').checked;
  const echoes = n * quickPerDay * (pqCaps().domestic ? 6 : 1) + (dailyStd ? 5*n : 0);
  const mib = dailyStd && $('pqSetDownload').checked ? n * 2 : 0;
  el.textContent = '预计每天最多 ' + echoes + (pqCaps().domestic ? ' 次轻量请求、' : ' 次回显、') + mib + ' MiB 下载（快速抽检 ' + quickPerDay + ' 次/槽）';
}
function pqRenderTargets() {
  const host = $('pqSetTargets');
  if (!host) return;
  const slots = (proxyData && proxyData.slots) || [];
  host.innerHTML = slots.length ? slots.map(s => '<label class="pq-target"><input type="checkbox" data-pqtarget="' + esc(s.id) + '"' + (qualitySettingsTargets.includes(s.id) ? ' checked' : '') + '> ' +
    esc(s.name || s.id) + ' <span class="hint">' + esc(s.id) + '</span></label>').join('') : '<span class="hint">暂无代理槽</span>';
}
function pqFillSettings() {
  const s = qualitySettings;
  if (!s) return;
  $('pqSetEnabled').checked = !!s.enabled;
  $('pqSetInterval').value = s.interval_minutes != null ? s.interval_minutes : 30;
  $('pqSetDailyStandard').checked = !!s.daily_standard;
  $('pqSetDailyHour').value = s.daily_hour_utc != null ? s.daily_hour_utc : 0;
  $('pqSetInterval').min = pqCaps().domestic ? 60 : 5;
  $('pqSetDailyStandard').disabled = $('pqSetDailyHour').disabled = !!pqCaps().domestic;
  if (pqCaps().domestic) {
    $('pqSetInterval').value = Math.max(60, Number($('pqSetInterval').value));
    $('pqSetDailyStandard').checked = false;
  }
  $('pqSetDailyMib').value = s.daily_mib != null ? s.daily_mib : 500;
  $('pqSetDownload').checked = s.download !== false;
  qualitySettingsTargets = Array.isArray(s.targets) ? s.targets.slice() : [];
  const nodes = (qualityData && qualityData.nodes) || [];
  const status = qualityData.node_status || {}, db = qualityData.databases || {};
  $('pqNodeStatus').textContent = nodes.map(n => {
    const state = status[n.id] || {};
    return n.region + ' / ' + n.id + '：' + (state.paused ? '暂停' : state.last_success ? '最近成功 ' + pqTimeText(state.last_success) : '已注册，尚未验证');
  }).concat(['city','asn','isp'].map(k => k.toUpperCase() + '：' + (db[k] || '未配置'))).join(' · ');
  const sel = $('pqSetPrimaryNode');
  sel.innerHTML = nodes.length ? nodes.map(n => '<option value="' + esc(n.id) + '">' + esc(n.id) + (n.region ? ' · ' + esc(n.region) : '') + '</option>').join('') : '<option value="">无已注册节点</option>';
  sel.value = s.primary_node || (nodes[0] ? nodes[0].id : '');
  $('pqSetRevision').textContent = '设置版本 r' + (s.revision != null ? s.revision : '?');
  pqRenderTargets();
  pqSetEstimate();
  $('pqSetError').textContent = '';
  qualitySettingsDirty = false;
}
function pqToggleSettingTarget(id, on) {
  const i = qualitySettingsTargets.indexOf(id);
  if (on && i < 0) qualitySettingsTargets.push(id);
  if (!on && i >= 0) qualitySettingsTargets.splice(i, 1);
  qualitySettingsDirty = true;
  pqSetEstimate();
  pqRenderTargets();
}
async function loadQualitySettings() {
  if (!pqEnabled()) { $('pqSetNote').textContent = pqDisabledReason() || '质量检测未启用'; return; }
  try {
    qualitySettings = await api('proxy-quality/settings');
    $('pqSetNote').textContent = pqCaps().domestic ? '国内站监控默认关闭。仅在获准时开启，间隔至少 60 分钟，只做快速检测。下载需手动发起。' : '监控默认关闭。开启必须明确选择槽集合与频率；按 UTC 周期去重，错过不追补。';
    pqFillSettings();
  } catch (e) { $('pqSetNote').textContent = '读取监控设置失败：' + pqErrorText(e); }
}
async function pqSaveSettings() {
  if (!qualitySettings) { toast('请先载入监控设置', 'err'); return; }
  const read = {
    enabled: !!$('pqSetEnabled').checked,
    interval_minutes: Number($('pqSetInterval').value),
    targets: qualitySettingsTargets.slice(),
    daily_standard: !!$('pqSetDailyStandard').checked,
    daily_hour_utc: Number($('pqSetDailyHour').value),
    daily_mib: Number($('pqSetDailyMib').value),
    primary_node: $('pqSetPrimaryNode').value,
    download: !!$('pqSetDownload').checked,
  };
  const err = $('pqSetError');
  if (read.enabled && !read.targets.length) { err.textContent = '开启监控前必须选择至少一个槽'; return; }
  if (pqCaps().domestic && read.enabled && (read.interval_minutes < 60 || read.daily_standard)) { err.textContent = '国内站只支持间隔至少 60 分钟的快速抽检'; return; }
  if (!Number.isFinite(read.interval_minutes) || read.interval_minutes < 5 || read.interval_minutes > 1440) { err.textContent = '抽检间隔需在 5–1440 分钟之间'; return; }
  if (read.daily_hour_utc < 0 || read.daily_hour_utc > 23 || !Number.isInteger(read.daily_hour_utc)) { err.textContent = '每日综合时点需为 0–23 的 UTC 小时'; return; }
  if (!Number.isFinite(read.daily_mib) || read.daily_mib < 0) { err.textContent = '每日下载上限需为非负 MiB'; return; }
  const body = Object.assign({}, read, { expected_revision: qualitySettings.revision, operation_id: proxyOperationID() });
  try {
    const r = await api('proxy-quality/settings', { method: 'PUT', body: JSON.stringify(body) });
    qualitySettings = Object.assign({}, qualitySettings, read, { revision: r && r.revision != null ? r.revision : qualitySettings.revision });
    qualitySettingsDirty = false;
    $('pqSetRevision').textContent = '设置版本 r' + (qualitySettings.revision != null ? qualitySettings.revision : '?');
    err.textContent = '';
    toast('监控设置已保存', 'ok');
    loadQuality(true);
  } catch (e) { err.textContent = pqErrorText(e) + '；输入仍保留，请重新载入后重试'; }
}

/* —— 元数据（单槽预览 → 确认 / CSV 导入）—— */
function pqMetaRowsFromSummary(id) {
  const sm = pqSummaryOf(id) || {};
  const m = sm.metadata || {};
  return { id, group: m.group || '', tags: Array.isArray(m.tags) ? m.tags.slice() : [], expires_at: m.expires_at || '', fixed_ips: Array.isArray(m.fixed_ips) ? m.fixed_ips.slice() : [] };
}
function pqSplitList(text) { return String(text || '').split(/[|;,]+/).map(s => s.trim()).filter(Boolean); }
function pqIsRFC3339(s) {
  if (!s) return true;
  return /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})$/.test(s);
}
function pqMetaPost(preview, rows, previewId) {
  const body = { preview: !!preview, expected_revision: qualityData ? qualityData.metadata_revision : 0, operation_id: proxyOperationID(), rows };
  if (!preview && previewId) {
    body.preview_id = previewId;
    // The preview response includes read-only action/before fields.
    body.rows = rows.map(({id, group, tags, expires_at, fixed_ips}) => ({id, group, tags, expires_at, fixed_ips}));
  }
  return api('proxy-quality/metadata', { method: 'POST', body: JSON.stringify(body) });
}
async function pqPreviewSlotMeta(slotId) {
  const group = $('pqMetaGroup').value.trim();
  const tags = pqSplitList($('pqMetaTags').value);
  const expires = $('pqMetaExpires').value.trim();
  const fixed = pqSplitList($('pqMetaFixed').value);
  if (!pqIsRFC3339(expires)) { $('pqMetaPreview').textContent = 'expires_at 需为 RFC3339（如 2027-01-01T00:00:00Z）或留空'; return; }
  const row = { id: slotId, group, tags, expires_at: expires, fixed_ips: fixed };
  try {
    const r = await pqMetaPost(true, [row]);
    qualityMetaPreview = { preview_id: r.preview_id, revision: r.revision, rows: r.rows || [row], slotId };
    $('pqMetaPreview').textContent = '预览已生成（版本 r' + (r.revision != null ? r.revision : '?') + '）：确认后写入此槽元数据。';
    const btn = $('pqMetaConfirmBtn'); if (btn) btn.disabled = false;
  } catch (e) { $('pqMetaPreview').textContent = pqErrorText(e); }
}
async function pqConfirmSlotMeta() {
  const p = qualityMetaPreview;
  if (!p) return;
  try {
    await pqMetaPost(false, p.rows, p.preview_id);
    qualityMetaPreview = null;
    toast('元数据已保存', 'ok');
    await loadQuality(true);
    if (qualityDrawer) renderQualityDrawer();
  } catch (e) { $('pqMetaPreview').textContent = pqErrorText(e); }
}
function pqParseCSV(text) {
  const s = String(text || '').replace(/\r\n?/g, '\n');
  const rows = [], row = []; let cur = '', q = false;
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (q) {
      if (c === '"') { if (s[i + 1] === '"') { cur += '"'; i++; } else q = false; }
      else cur += c;
    } else if (c === '"') q = true;
    else if (c === ',') { row.push(cur); cur = ''; }
    else if (c === '\n') { row.push(cur); cur = ''; if (row.some(x => String(x).trim() !== '')) rows.push(row.slice()); row.length = 0; }
    else cur += c;
  }
  row.push(cur);
  if (row.some(x => String(x).trim() !== '')) rows.push(row);
  return rows;
}
function pqParseMetaCSV(text) {
  const table = pqParseCSV(text);
  const errors = [], rows = [], seen = new Set();
  let start = 0;
  if (table.length && /^(id|slot_id)$/i.test(String(table[0][0] || '').trim())) {
    if (table[0].slice(1).map(s=>s.trim().toLowerCase()).join(',') !== 'group,tags,expires_at') errors.push('表头仅支持 id,group,tags,expires_at');
    start = 1;
  }
  if (table.length-start > 500) errors.push('一次最多导入 500 行');
  const known = new Set(((proxyData && proxyData.slots) || []).map(s => s.id));
  for (let i = start; i < table.length; i++) {
    const c = table[i];
    const id = String(c[0] || '').trim();
    if (!id) { errors.push('第 ' + (i + 1) + ' 行：缺少 id'); continue; }
    if (seen.has(id)) { errors.push('第 ' + (i + 1) + ' 行：重复 ID ' + id); continue; }
    seen.add(id);
    if (known.size && !known.has(id)) { errors.push('第 ' + (i + 1) + ' 行：未知槽 ID ' + id); continue; }
    if (c.length !== 4) { errors.push('第 ' + (i+1) + ' 行：应为四列，固定出口只能从有效报告确认'); continue; }
    const expires = String(c[3] || '').trim();
    if (!pqIsRFC3339(expires)) { errors.push('第 ' + (i + 1) + ' 行：expires_at 不是 RFC3339'); continue; }
    rows.push({ id, group: String(c[1] || '').trim(), tags: pqSplitList(c[2]), expires_at: expires, fixed_ips: pqMetaRowsFromSummary(id).fixed_ips });
  }
  return { rows, errors };
}
async function pqPreviewMetaImport() {
  const input = $('pqMetaCsv').value;
  const parsed = pqParseMetaCSV(input);
  qualityImportPreview = null;
  $('pqMetaImportConfirm').disabled = true;
  const errEl = $('pqMetaImportError');
  errEl.textContent = parsed.errors.join('；');
  if (parsed.errors.length) { $('pqMetaImportPreview').textContent = ''; return; }
  if (!parsed.rows.length) { errEl.textContent = 'CSV 中没有数据行'; return; }
  try {
    const r = await pqMetaPost(true, parsed.rows);
    if (input !== $('pqMetaCsv').value) return;
    qualityImportPreview = { preview_id: r.preview_id, revision: r.revision, rows: r.rows || parsed.rows };
    const fmt = m => [m.group || '—', (m.tags || []).join('|') || '—', m.expires_at || '—'].join(' / ');
    $('pqMetaImportPreview').textContent = '预览 ' + parsed.rows.length + ' 行（版本 r' + (r.revision != null ? r.revision : '?') + '）；确认后整批写入。\n' +
      qualityImportPreview.rows.map(row=>row.id + '：' + (row.before ? fmt(row.before) + ' → ' : '未变化 ') + fmt(row)).join('\n');
    $('pqMetaImportConfirm').disabled = false;
  } catch (e) { errEl.textContent = pqErrorText(e); }
}
async function pqConfirmMetaImport() {
  const p = qualityImportPreview;
  if (!p) return;
  try {
    await pqMetaPost(false, p.rows, p.preview_id);
    qualityImportPreview = null;
    $('pqMetaImportConfirm').disabled = true;
    $('pqMetaImportPreview').textContent = '已导入。';
    toast('元数据已导入', 'ok');
    $('pqMetaVeil').classList.remove('on');
    await loadQuality(true);
  } catch (e) { $('pqMetaImportError').textContent = pqErrorText(e); }
}

/* —— 报告 CSV 导出：RFC 4180 + 公式注入防护 + 默认遮蔽出口 —— */
function pqCSVField(v) {
  let s = String(v == null ? '' : v);
  if (/^[=+\-@\t\r]/.test(s)) s = "'" + s;
  if (/[",\r\n]/.test(s)) s = '"' + s.replace(/"/g, '""') + '"';
  return s;
}
function pqMaskIP(ip) {
  const s = String(ip || '');
  if (!s) return '';
  if (s.indexOf(':') >= 0) return s.split(':').slice(0, 3).join(':') + ':…';
  const p = s.split('.');
  return p.length === 4 ? p[0] + '.' + p[1] + '.' + p[2] + '.x' : s;
}
function pqExportCSV(fullIp) {
  const rows = qualitySelected.size ? pqRows().filter(r => qualitySelected.has(r.slot.id)) : pqVisibleRows();
  const head = ['slot_id', 'name', 'generation', 'mode', 'verdict', 'success', 'attempted', 'latency_median_ms', 'latency_mad_ms', 'download_mbps', 'download_state', 'score', 'grade', 'exits', 'group', 'tags', 'expires_at', 'finished_at'];
  const out = [head.map(pqCSVField).join(',')];
  for (const row of rows) {
    const r = row.sm && row.sm.latest || null;
    const meta = (row.sm && row.sm.metadata) || {};
    const ips = r ? ((r.exits || []).map(e => e && e.ip).filter(Boolean)) : [];
    out.push([
      row.slot.id, row.slot.name || '', row.slot.transport_generation == null ? '' : row.slot.transport_generation,
      r ? (r.mode || '') : '', r ? (r.verdict || '') : '', r && r.success != null ? r.success : '', r && r.attempted != null ? r.attempted : '',
      r ? (pqLatencyMedian(r) == null ? '' : pqLatencyMedian(r)) : '', r ? (pqLatencyMAD(r) == null ? '' : pqLatencyMAD(r)) : '',
      r ? (pqSpeed(r) == null ? '' : pqSpeed(r)) : '', r && r.download ? (r.download.state || '') : '',
      r && r.quality && r.quality.score != null ? r.quality.score : '', r && r.quality ? (r.quality.grade || '') : '',
      fullIp ? ips.join('|') : ips.map(pqMaskIP).join('|'),
      meta.group || '', (meta.tags || []).join('|'), meta.expires_at || '', r ? (r.finished_at || r.started_at || '') : '',
    ].map(pqCSVField).join(','));
  }
  return out.join('\r\n') + '\r\n';
}
function pqExportNow() {
  try {
    const csv = pqExportCSV(!!($('pqExportFullIp') && $('pqExportFullIp').checked));
    const blob = new Blob(['\ufeff' + csv], { type: 'text/csv;charset=utf-8' });
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = 'proxy-quality-' + new Date().toISOString().slice(0, 10) + '.csv';
    document.body.appendChild(a); a.click(); a.remove();
    setTimeout(() => URL.revokeObjectURL(a.href), 1000);
    toast('已导出 ' + (qualitySelected.size ? qualitySelected.size : pqVisibleRows().length) + ' 条摘要 CSV', 'ok');
  } catch (e) { toast('导出失败：' + e.message, 'err'); }
}

/* —— 加载 —— */
async function loadQuality(quiet) {
  if (qualityLoading) return false;
  qualityLoading = true;
  try {
    const d = await api('proxy-quality/overview');
    if (!d || typeof d !== 'object') throw new Error('质量接口响应格式异常');
    qualityData = d;
    qualityError = '';
    pqAdoptActiveJob();
    renderQualityAll();
    if (qualitySettings && qualitySettings.revision !== d.settings_revision) qualitySettingsDirty = true;
    return true;
  } catch (e) {
    qualityError = e && e.status === 404 ? '质量检测接口尚未启用（quality 模块未部署）；原代理管理与原连通诊断仍可用。' : pqErrorText(e);
    if (e && e.status === 503) qualityData = null;
    if (!qualityData) renderQualityAll();
    if (!quiet) toast(qualityError, 'err');
    return false;
  } finally { qualityLoading = false; }
}

/* —— 事件接线（顶层）—— */
$('pqTabList').onclick = () => pqSetTab('list');
$('pqTabBindings').onclick = () => pqSetTab('bindings');
$('pqTabMonitor').onclick = () => pqSetTab('monitor');
function pqSetTab(tab) {
  qualityTab = tab;
  const panes = { list: 'pqPaneList', bindings: 'pqPaneBindings', monitor: 'pqPaneMonitor' };
  for (const k of Object.keys(panes)) { const el = $(panes[k]); if (el) el.hidden = k !== tab; }
  for (const [name,id] of Object.entries({list:'pqTabList',bindings:'pqTabBindings',monitor:'pqTabMonitor'})) {
    const button = $(id); button.classList.toggle('on', name === tab); button.setAttribute('aria-selected', String(name === tab));
  }
  if (tab === 'monitor') { if (qualitySettings) pqSetEstimate(); else loadQualitySettings(); }
  if (tab === 'bindings' && proxyData) renderProxyBindings();
  if (tab === 'list') renderProxySlots();
}
$('pqSearch').addEventListener('input', () => { qualityPage=1; qualityFilter.q = $('pqSearch').value; renderProxySlots(); });
$('pqPrev').onclick = () => { qualityPage--; renderProxySlots(); };
$('pqNext').onclick = () => { qualityPage++; renderProxySlots(); };
$('pqPageSize').onchange = () => { qualityPage = 1; qualityPageSize = Number($('pqPageSize').value); renderProxySlots(); };
$('pqPick').onchange = () => {
  const scope = $('pqPick').value;
  $('pqPick').value = '';
  if (!scope) return;
  const failed = scope === 'failed' && qualityJob ? pqFailedTargets(qualityJob) : [];
  const ids = scope === 'failed' ? failed.map(t=>t.id) : scope === 'page' ? pqPageRows(pqVisibleRows()).map(r=>r.slot.id)
    : pqRows().filter(r=>r.slot.enabled && (scope === 'all' || !(r.sm && (r.sm.latest || r.sm.quick)))).map(r=>r.slot.id);
  if (!ids.length) { toast('没有符合条件的槽，选择未更改', 'err'); return; }
  qualityWholePool = scope === 'all';
  qualitySelected = new Set(ids);
  pqClearBulkPreview(); renderProxySlots();
};
$('pqMobileBtn').onclick = () => pqStartBatch();
$('pqStatusFilter').addEventListener('change', () => { qualityFilter.status = $('pqStatusFilter').value; renderProxySlots(); });
$('pqGradeFilter').addEventListener('change', () => { qualityFilter.grade = $('pqGradeFilter').value; renderProxySlots(); });
$('pqGroupFilter').addEventListener('change', () => { qualityFilter.group = $('pqGroupFilter').value; renderProxySlots(); });
$('pqSort').addEventListener('change', () => { qualityFilter.sort = $('pqSort').value; qualityFilter.dir = 1; renderProxySlots(); });
$('pqSortDir').onclick = () => { qualityFilter.dir = (qualityFilter.dir || 1) === 1 ? -1 : 1; $('pqSortDir').textContent = qualityFilter.dir === 1 ? '↑' : '↓'; renderProxySlots(); };
$('pqViewTable').onclick = () => { qualityLayout = 'table'; try { localStorage.setItem('pqLayout', 'table'); } catch (e) {} renderProxySlots(); };
$('pqViewCard').onclick = () => { qualityLayout = 'card'; try { localStorage.setItem('pqLayout', 'card'); } catch (e) {} renderProxySlots(); };
$('pqSelectAll').addEventListener('change', () => pqSelectAllVisible(!!$('pqSelectAll').checked));
$('pqSelClear').onclick = () => pqClearSelection();
$('pqCompareSlots').onclick = () => {
  const rows = pqRows().filter(r => qualitySelected.has(r.slot.id));
  if (rows.length >= 2 && rows.length <= 4) openProxyDrawer(rows[0].slot.id, 'history');
};
$('pqMode').addEventListener('change', () => renderQualitySelection());
$('pqRunBtn').onclick = () => pqStartBatch();
$('pqBulkAction').addEventListener('change', pqClearBulkPreview);
$('pqBulkPreviewBtn').onclick = () => pqBulkPreviewNow();
$('pqBulkConfirmBtn').onclick = () => pqBulkConfirmNow();
$('pqExportBtn').onclick = () => pqExportNow();
$('pqImportBtn').onclick = () => { $('pqMetaVeil').classList.add('on'); $('pqMetaImportError').textContent = ''; };
$('pqMetaImportClose').onclick = () => { $('pqMetaVeil').classList.remove('on'); qualityImportPreview = null; $('pqMetaImportConfirm').disabled = true; };
$('pqMetaImportPreviewBtn').onclick = () => pqPreviewMetaImport();
$('pqMetaCsv').oninput = () => { qualityImportPreview=null; $('pqMetaImportConfirm').disabled=true; $('pqMetaImportPreview').textContent=''; };
$('pqMetaImportConfirm').onclick = () => pqConfirmMetaImport();
$('pqMetaFile').addEventListener('change', ev => {
  const f = ev.target.files && ev.target.files[0];
  if (!f) return;
  const reader = new FileReader();
  reader.onload = () => { $('pqMetaCsv').value = String(reader.result || ''); $('pqMetaCsv').oninput(); };
  reader.readAsText(f);
});
$('pqJobCancel').onclick = () => pqCancelJob();
$('pqJobRetry').onclick = pqRetryFailed;
$('pqSetSave').onclick = () => pqSaveSettings();
$('pqSetReload').onclick = () => loadQualitySettings();
$('pqSetTargets').addEventListener('change', ev => {
  const t = ev.target && ev.target.dataset && ev.target.dataset.pqtarget;
  if (t) pqToggleSettingTarget(t, !!ev.target.checked);
});
$('pqSetInterval').addEventListener('input', pqSetEstimate);
$('pqSetDailyStandard').addEventListener('change', pqSetEstimate);
$('pqSetDownload').addEventListener('change', pqSetEstimate);
$('pqSetEnabled').addEventListener('change', () => { qualitySettingsDirty = true; });
$('pqAlerts').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-pqack]');
  if (b) ackQualityAlert(b.dataset.pqack);
});
$('pqDrawerClose').onclick = () => closeProxyDrawer();
$('pqDrawerVeil').addEventListener('click', ev => { if (ev.target === $('pqDrawerVeil')) closeProxyDrawer(); });
$('pqDrawerTabs').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-pqdt]');
  if (b) setQualityDrawerTab(b.dataset.pqdt);
});
function pqMetaEdited() {
  qualityMetaPreview = null;
  if (qualityDrawer) qualityDrawer.metaDirty = true;
  if ($('pqMetaConfirmBtn')) $('pqMetaConfirmBtn').disabled = true;
  if ($('pqMetaPreview')) $('pqMetaPreview').textContent = '';
}
$('pqDrawerBody').addEventListener('input', pqMetaEdited);
$('pqDrawerBody').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-pqact],button[data-pqwindow]');
  if (!b) return;
  if (b.dataset.pqwindow) { if (qualityDrawer) { qualityDrawer.historyWindow = b.dataset.pqwindow; qualityDrawer.history = null; qualityDrawer.compare = []; pqLoadDrawerHistory(); } return; }
  const act = b.dataset.pqact;
  if (act === 'clear-exits') { $('pqMetaFixed').value=''; pqMetaEdited(); }
  if (act === 'use-exits' && qualityDrawer) {
    const sm = pqSummaryOf(qualityDrawer.slotId), report = sm && sm.latest;
    const exits = report && (report.exits || []).filter(x=>x.count>0).map(x=>x.ip);
    if (!report || !exits.length || Date.now()-Date.parse(report.finished_at)>900000) { toast('请先完成一次有效的综合或深度检测', 'err'); return; }
    $('pqMetaFixed').value = exits.join('|'); pqMetaEdited();
  }
  if (act === 'reload-detail' && qualityDrawer) { const sm = pqCurrentSummary(pqSummaryOf(qualityDrawer.slotId)); if (sm && sm.latest) pqLoadReportDetail(sm.latest.report_id); }
  if (act === 'reload-history') pqLoadDrawerHistory();
  if (act === 'more-history') pqLoadDrawerHistory(true);
  if (act === 'bindings') { closeProxyDrawer(); pqSetTab('bindings'); }
  if (act === 'preview-meta' && qualityDrawer) pqPreviewSlotMeta(qualityDrawer.slotId);
  if (act === 'confirm-meta') pqConfirmSlotMeta();
});
$('pqDrawerBody').addEventListener('change', ev => {
  const t = ev.target;
  if (!t || !t.dataset) return;
  if (t.dataset.pqcmp && qualityDrawer) {
    const id = t.dataset.pqcmp;
    let arr = qualityDrawer.compare;
    if (t.checked) { if (!arr.includes(id)) arr.push(id); if (arr.length > 2) arr.shift(); }
    else arr = arr.filter(x => x !== id);
    qualityDrawer.compare = arr;
    renderQualityDrawer();
  }
});
document.addEventListener('keydown', ev => {
  if (ev.key === 'Escape' && qualityDrawer) closeProxyDrawer();
});


/* ── 添加账号 ─────────────────────────────────────────────────────── */
function oauthErrorText(e) {
  if ((e.code || e.message) !== 'oauth_upstream_failed') return proxyErrorText(e);
  const d = e.detail || {}, stages = { state: '申请授权', token: '等待授权', account: '读取账号' };
  const categories = { request: '请求构造失败', network: '网络暂不可用', http: '上游 HTTP 错误', response: '响应格式异常', business: '上游拒绝授权' };
  const parts = [stages[d.stage] || 'OAuth', categories[d.category] || '上游请求失败'];
  if (Number.isInteger(d.upstream_status) && d.upstream_status > 0) parts.push('HTTP ' + d.upstream_status);
  if (Number.isInteger(d.upstream_code) && d.upstream_code !== 0) parts.push('业务码 ' + d.upstream_code);
  return parts.join(' · ');
}
function openAdd() {
  closeAdd();
  fillOAuthSlots();
  loadProxies(true);
  $('addVeil').classList.add('on');
  // 重置到登录标签
  switchAddTab('login');
  $('addPick').hidden = false;
  $('addLoad').hidden = true; $('addReady').hidden = true;
  $('addDone').hidden = true; $('addErr').hidden = true;
  $('importDone').hidden = true; $('importErr').hidden = true;
  $('btnCopyUrl').hidden = true; $('btnOpenUrl').hidden = true;
  $('btnStartLogin').hidden = false; $('btnStartLogin').disabled = false;
  stopPoll();
}
function switchAddTab(tab) {
  if (tab !== 'login') {
    stopPoll(); ++loginEpoch;
    const state = loginState; loginState = null; cancelLoginState(state);
    $('addLoad').hidden = true; $('btnStartLogin').disabled = false;
  }
  document.querySelectorAll('#addTabs .tab').forEach(b => b.classList.toggle('on', b.dataset.tab === tab));
  $('addTabLogin').hidden = tab !== 'login';
  $('addTabImport').hidden = tab !== 'import';
}
document.querySelectorAll('#addTabs .tab').forEach(b => {
  b.onclick = () => switchAddTab(b.dataset.tab);
});
async function startAddLogin() {
  if ($('btnStartLogin').disabled) return;
  const realm = (document.querySelector('input[name="addRealm"]:checked') || {}).value || 'cn';
  const proxy_slot_id = $('addProxySlot').value;
  if (!proxy_slot_id && !confirm('本次 OAuth 服务端请求使用直连出口。确认直连？')) return;
  const epoch = ++loginEpoch;
  $('btnStartLogin').disabled = true;
  $('addLoad').hidden = false; $('addErr').hidden = true;
  try {
    const r = await api('login/start', { method: 'POST', body: JSON.stringify({ realm, proxy_slot_id }) });
    if (epoch !== loginEpoch) { await cancelLoginState(r.state); return; }
    loginState = r.state; loginRebind = false;
    $('addUrl').textContent = r.url;
    $('addPick').hidden = true;
    $('addLoad').hidden = true; $('addReady').hidden = false;
    $('addPoll').textContent = '等待你在官方页面完成授权；当前会话会继续检测。';
    $('btnStartLogin').hidden = true;
    $('btnCopyUrl').hidden = false; $('btnOpenUrl').hidden = false;
    loginTimer = setTimeout(pollLogin, 3000);
  } catch (e) {
    if (epoch !== loginEpoch) return;
    $('addLoad').hidden = true;
    $('btnStartLogin').disabled = false;
    $('addErr').hidden = false;
    $('addErr').textContent = oauthErrorText(e);
  }
}
function stopPoll() { if (loginTimer) { clearTimeout(loginTimer); loginTimer = null; } }
async function cancelLoginState(state) {
  if (!state) return;
  try { await api('login/cancel', { method: 'POST', body: JSON.stringify({ state }) }); }
  catch (e) { toast('登录会话取消未确认：' + proxyErrorText(e), 'err'); }
}
async function pollLogin() {
  if (!loginState) return;
  if (loginPolling) {
    stopPoll(); loginTimer = setTimeout(pollLogin, 3000);
    return;
  }
  stopPoll(); loginPolling = true;
  const state = loginState, epoch = loginEpoch;
  let pending = false, retryMS = 3000;
  try {
    const r = await api('login/poll?state=' + encodeURIComponent(state) + (loginRebind ? '&confirm_rebind=true' : ''));
    if (epoch !== loginEpoch || state !== loginState) return;
    if (r.error || r.code) { const e = new Error(r.error || r.code); e.code = r.code || r.error; e.detail = r; throw e; }
    if (r.done) {
      loginState = null;
      $('addReady').hidden = true;
      $('addDone').hidden = false;
      $('addDone').textContent = '已添加 ' + (r.nickname || r.uid) + (r.realm === 'global' ? '（国际版）' : '') + '，账号与所选出口已载入池中';
      loadOverview(true); loadProxies(true);
      setTimeout(() => { if (epoch === loginEpoch) closeAdd(); }, 1600);
    } else {
      pending = true;
      if (Number.isFinite(r.retry_after)) retryMS = Math.max(3, Math.min(60, r.retry_after)) * 1000;
      $('addPoll').textContent = r.message === 'upstream_retry_wait'
        ? '上游暂时不可用，保留当前授权会话；' + Math.ceil(retryMS / 1000) + ' 秒后重试（无需关闭或重新添加）。'
        : '等待你在官方页面完成授权；当前会话会继续检测。';
    }
  } catch (e) {
    if (epoch !== loginEpoch || state !== loginState) return;
    if (e.code === 'oauth_rebind_required' && !loginRebind &&
      confirm('此账号已有另一出口绑定。确认将账号改绑到本次 OAuth 选择的出口？')) {
      loginRebind = true; pending = true;
    } else {
      loginState = null;
      $('addReady').hidden = true;
      $('addErr').hidden = false;
      $('addErr').textContent = oauthErrorText(e) + '。本次授权已停止，可重新发起；不需要反复关闭弹窗。';
      $('addPick').hidden = false;
      $('btnStartLogin').hidden = false; $('btnStartLogin').disabled = false;
      $('btnCopyUrl').hidden = true; $('btnOpenUrl').hidden = true;
      await cancelLoginState(state);
    }
  } finally {
    loginPolling = false;
    if (epoch === loginEpoch) {
      stopPoll();
      if (pending && state === loginState) loginTimer = setTimeout(pollLogin, retryMS);
    }
  }
}
function closeAdd() {
  stopPoll(); ++loginEpoch;
  const state = loginState; loginState = null;
  $('addVeil').classList.remove('on');
  cancelLoginState(state);
}
$('btnCloseAdd').onclick = closeAdd;
$('btnStartLogin').onclick = startAddLogin;
$('btnOpenUrl').onclick = () => open($('addUrl').textContent, '_blank', 'noopener,noreferrer');
$('btnCopyUrl').onclick = () => navigator.clipboard.writeText($('addUrl').textContent)
  .then(() => toast('链接已复制', 'ok'), () => toast('复制失败，请手动选择复制', 'err'));
$('importFile').onchange = async () => {
  const file = $('importFile').files[0];
  if (!file) return;
  $('importDone').hidden = true; $('importErr').hidden = true;
  const fd = new FormData();
  fd.append('file', file);
  const h = {};
  const k = localStorage.getItem(LS_KEY);
  if (k) h['Authorization'] = 'Bearer ' + k;
  try {
    const r = await fetch('/panel/api/import/cockpit', { method: 'POST', body: fd, headers: h });
    const d = await r.json();
    if (!r.ok) throw new Error(d.error || ('HTTP ' + r.status));
    $('importDone').hidden = false;
    $('importDone').textContent = '导入完成：成功 ' + d.imported + ' 个' + (d.skipped ? '，跳过 ' + d.skipped + ' 个' : '');
    if (d.errors && d.errors.length) {
      console.warn('import errors:', d.errors);
    }
    loadOverview(true);
  } catch (e) {
    $('importErr').hidden = false;
    $('importErr').textContent = '导入失败：' + e.message;
  }
  $('importFile').value = '';
};

/* ── 顶部动作 ─────────────────────────────────────────────────────── */
$('btnAdd').onclick = openAdd;
$('btnRefresh').onclick = async () => {
  const b = $('btnRefresh');
  b.disabled = true; b.textContent = '刷新中…';
  try {
    await api('balance_all', { method: 'POST' });
    await loadOverview(true);
    toast('余额已从上游刷新', 'ok');
  } catch (e) { toast('刷新失败：' + e.message, 'err'); await loadOverview(true); }
  finally { b.disabled = false; b.textContent = '刷新'; }
  if (view === 'logs') loadLogs();
};

/* ── 轮询 ─────────────────────────────────────────────────────────── */
function refreshVisible() {
  if (view === 'accounts') loadOverview(true);
  else if (view === 'proxies') { loadProxies(true); loadQuality(true); }
  else if (view === 'logs') loadLogs();
  else if (view === 'taskscenter') reattachQueueView();
}
function start() {
  loadOverview(true);
  loadProxies(true);
  if (refTimer) clearInterval(refTimer);
  refTimer = setInterval(refreshVisible, 5000);
  checkAuthGate();
}
async function checkAuthGate() {
  try { await api('overview'); }
  catch (e) { if (String(e.message).includes('密钥') || String(e.message).includes('api_key')) return; }
}
start();

/* ── 积分任务 ─────────────────────────────────────────────────────── */
let taskUID = null;

// 可自动完成的任务（与后端 autoActions 表一致）：判据为行为事件、可经网关复现。
// 其余任务需在官方客户端内交互，面板只展示指引（行 title 提示）。
// 注意：键含点号（Model_chat_GLM5.2）必须加引号，否则会被解析成属性访问 + 数字字面量。
const AUTO_TASKS = {
  'chat_5': '上报 5 条对话活跃事件（自动补足差额）',
  'first_buddy': '上报解锁 → 同意协议 → 领取第一只 Buddy',
  'Model_chat_GLM5.2': '接受任务 → glm-5.2 真实对话一次 → 对齐模型上报',
  'RichMeow_Chat': '桌面指纹事件链上报（已验证可点亮）',
  'Buddy_App': '上报「进入 Buddy 应用」事件链（已验证可点亮）',
  'Buddy_App_QQ': '上报「进入企鹅教师助手」事件链（已验证可点亮）',
  'automation_1': '上报「定时任务创建」事件（已验证可点亮）',
  'Library_read': '上报「读资料库介绍」事件（已验证可点亮）',
  'template_5': '上报「使用模板创建任务」事件组 ×5（三账号实测点亮）',
  'playbook_prompt': '上报「灵感案例做同款发送 Prompt」事件组（三账号实测点亮）',
  'create_canvas': '上报「设计创意画布创建」事件组（三账号实测点亮，+300 分）',
  'expert_5': '真实专家召唤+使用链 ×5（专家市场+真实 chat，三账号实测点亮）',
  'Expert_team_use_3': '真实专家团召唤+使用链 ×3（三账号实测点亮）',
  'Hp_Appearance': '设置主题 API + 皮肤生效事件（两账号实测点亮）',
  'black_cat': '夜猫子：23:00–08:00 窗口内 glm-5.2 对话补足（窗口外提示等 23 点排程）',
  'Expert_lighthouse': '真实轻量云专家召唤+使用链（真实对话 requestId，两账号实测点亮）',
  'skill_1': '真实对话 + skill_info 技能加载事件（实测点亮）',
  'school_season': '校园日（小程序口径）：accept → mini 对话+activityId 上报 → 领奖（+100c+5e）',
  'Sequential_Tasks_1': '小程序首对话（小程序口径）：accept → mini 对话上报 → 领奖（+100c+5e）',
  'Sequential_Tasks_2': '小程序选专家对话（小程序口径）：市场专家 id → accept → expert_actual_use 上报 → 领奖（+200c+5e）',
  'Sequential_Tasks_3': '小程序五次对话（小程序口径）：accept → mini 对话上报 ×5（自动补差额）→ 领奖（+300c+5e）',
  'Sequential_Tasks_4': '小程序定时任务（预留，每日零点解锁一环）：accept → 定时任务创建事件 → 领奖（判据待解锁验证）',
  'Sequential_Tasks_5': '小程序使用 GLM5.2（预留）：accept → 带模型字段的 mini 对话上报 → 领奖（判据待解锁验证）',
  'Sequential_Tasks_6': '小程序十次对话（预留）：accept → mini 对话上报 ×target（自动补差额）→ 领奖',
  'Sequential_Tasks_7': '体验灵感功能（预留，疑 PC 口径）：accept → 灵感事件组（PC+mp 双形态）→ 领奖（判据待解锁验证）'
};

function openTasks(uid) {
  taskUID = uid;
  $('taskWho').textContent = uid.slice(0, 16);
  $('taskVeil').classList.add('on');
  $('btnTaskReload').hidden = false;
  loadTasks();
}
function closeTasks() { $('taskVeil').classList.remove('on'); taskUID = null; }
$('btnCloseTask').onclick = closeTasks;
$('btnTaskReload').onclick = loadTasks;

// 全部接受：把该账号未接受的任务一次性报名（幂等，跳过已接受/已领取）。
$('btnTaskAcceptAll').onclick = async () => {
  if (!taskUID) return;
  const btn = $('btnTaskAcceptAll');
  btn.disabled = true; btn.textContent = '接受中…';
  try {
    const r = await api('accounts/' + encodeURIComponent(taskUID) + '/tasks/accept_all', { method: 'POST' });
    const n = r.accepted || 0;
    if (r.failed && r.failed.length) {
      toast(`已接受 ${n} 个，${r.failed.length} 个被上游拒绝（可重试）`, 'err');
    } else {
      toast(n ? `已接受 ${n} 个任务` : (r.message || '所有任务均已接受'), 'ok');
    }
  } catch (e) { toast(e.message, 'err'); }
  finally { btn.disabled = false; btn.textContent = '全部接受'; loadTasks(); }
};

// 一键完成全部可自动任务（耗时较长：含真实对话，逐项回读验证）。
$('btnTaskAutoAll').onclick = async () => {
  if (!taskUID) return;
  const btn = $('btnTaskAutoAll');
  if (!confirm('将依次执行：补报对话事件、领取 Buddy、glm-5.2 对话、尝试上报。\n过程约 1-2 分钟（含真实对话），确认继续？')) return;
  btn.disabled = true; btn.textContent = '执行中…';
  try {
    const r = await api('accounts/' + encodeURIComponent(taskUID) + '/tasks/auto_all', { method: 'POST' });
    const okN = (r.results || []).filter(x => x.status === 'done').length;
    const skipN = (r.results || []).filter(x => x.status === 'skipped').length;
    const errN = (r.results || []).filter(x => x.status === 'error').length;
    toast(`执行完成：成功 ${okN} 项，跳过 ${skipN} 项${errN ? '，失败 ' + errN + ' 项' : ''}`, errN ? 'err' : 'ok');
    console.log('auto_all results:', r.results);
  } catch (e) { toast(e.message, 'err'); }
  finally { btn.disabled = false; btn.textContent = '一键完成可自动任务'; loadTasks(); }
};

async function loadTasks() {
  if (!taskUID) return;
  const st = $('taskState'), tb = $('taskTable');
  st.hidden = false;
  st.className = 'state';
  st.innerHTML = '<span class="dots">查询中</span>';
  tb.hidden = true;
  try {
    const d = await api('accounts/' + encodeURIComponent(taskUID) + '/tasks');
    const list = d.tasks || [];
    if (!list.length) {
      st.className = 'state';
      st.textContent = '该账号暂无任务';
      return;
    }
    // 有进度或可领取的排前面，已领取沉底——一眼看到"现在该做什么"。
    list.sort((a, b) => (a.claimed - b.claimed) || (b.claimable - a.claimable) || String(a.task_code).localeCompare(String(b.task_code)));
    $('taskBody').innerHTML = list.map(t => {
      // 进度：current 可能缺失（0 或被上游省略）——用 ?? 兜底，避免渲染成 "undefined / N"
      const cur = t.current ?? 0, tgt = t.target ?? 0;
      const prog = tgt ? cur + ' / ' + tgt : (tgt === 0 && cur > 0 ? String(cur) : '—');
      const parts = [];
      if (t.credit) parts.push('+' + t.credit + ' 分');
      if (t.energy) parts.push('+' + t.energy + ' 能');
      if (t.reward_buddy) parts.push('Buddy');
      const reward = parts.length ? parts.join(' ') : '—';
      const badge = t.claimed ? '<span class="tag ok">已领取</span>'
        : t.claimable ? '<span class="tag warn">可领取</span>'
        : t.locked ? '<span class="tag mute">未解锁</span>'
        : t.accept_status === 'accepted' ? '<span class="tag mute">进行中</span>'
        : '<span class="tag mute">未接受</span>';
      const acted = t.claimed || t.locked ? ''
        : t.claimable ? '<button class="xs primary" data-t="claim" data-c="' + esc(t.task_code) + '">领取</button>'
        : AUTO_TASKS[t.task_code] ? '<button class="xs primary" data-t="auto" data-c="' + esc(t.task_code) + '" title="' + esc(AUTO_TASKS[t.task_code]) + '">一键完成</button>'
        : t.accept_status === 'accepted' ? ''
        : '<button class="xs" data-t="accept" data-c="' + esc(t.task_code) + '">接受</button>';
      // 操作指引（description/task_desc）挂 title 提示：如何完成交给用户看
      const tip = [t.title, t.task_desc || t.description, t.jump_url ? '跳转：' + t.jump_url : ''].filter(Boolean).join('\n');
      return '<tr title="' + esc(tip) + '"><td class="mark" aria-hidden="true"><i></i></td>' +
        '<td class="who"><div class="nm">' + esc(t.title || t.task_code) + '</div><div class="id">' + esc(t.task_code) + (t.tag ? ' · ' + esc(t.tag) : '') + '</div></td>' +
        '<td class="num">' + esc(prog) + '</td>' +
        '<td class="num">' + esc(reward) + '</td>' +
        '<td>' + badge + '</td>' +
        '<td class="acts">' + acted + '</td></tr>';
    }).join('');
    st.hidden = true;
    tb.hidden = false;
  } catch (e) {
    st.className = 'state err';
    st.textContent = e.message;
  }
}

$('taskBody').addEventListener('click', async ev => {
  const b = ev.target.closest('button[data-t]');
  if (!b || !taskUID) return;
  const kind = b.dataset.t, code = b.dataset.c;
  b.disabled = true;
  try {
    if (kind === 'auto') {
      // 一键完成：后端执行动作 → 回读进度 → 汇报（耗时可到分钟级，含真实对话）
      b.textContent = '执行中…';
      const r = await api('accounts/' + encodeURIComponent(taskUID) + '/tasks/auto', {
        method: 'POST', body: JSON.stringify({ task_code: code })
      });
      if (r.skipped) {
        toast(r.message || '已跳过', 'ok');
      } else {
        const advanced = r.progress_before !== r.progress_after;
        let msg = r.message || '已执行';
        if (r.progress_after) msg += `（进度 ${r.progress_before} → ${r.progress_after}）`;
        if (r.claimed) msg += '，奖励已自动到账';
        else if (r.claimable) msg += r.claim_error ? '，可点「领取」重试' : '';
        else if (r.attempt && !advanced) msg += '；进度未动，该任务可能需要官方客户端';
        toast(msg, (r.claimed || advanced) ? 'ok' : 'err');
      }
      loadOverview(true);
    } else {
      const path = 'accounts/' + encodeURIComponent(taskUID) + '/tasks/' + (kind === 'claim' ? 'claim' : 'accept');
      const body = kind === 'claim' ? { task_code: code } : { task_codes: [code] };
      await api(path, { method: 'POST', body: JSON.stringify(body) });
      toast(kind === 'claim' ? '已领取奖励' : '已接受任务', 'ok');
      if (kind === 'claim') loadOverview(true);
    }
  } catch (e) { toast(e.message, 'err'); }
  finally { loadTasks(); }
});

/* ── 任务中心：开学季 + 全账号扫描/队列 ──────────────────────────── */
// 开学季任务单元：✓ 已领（绿）｜◐ x/y 进行中（琥珀）｜○ 未做（灰）
function staskHTML(t) {
  if (!t) return '<span class="stask todo"><span class="mark">·</span>—</span>';
  if (t.status === 'claimed') return '<span class="stask ok"><span class="mark">✓</span>已领</span>';
  if (t.status === 'completed') return '<span class="stask warn"><span class="mark">◆</span>可领</span>';
  if (t.status === 'in_progress') {
    const fr = t.target_count ? '<span class="fr">' + t.progress + '/' + t.target_count + '</span>' : '';
    return '<span class="stask warn"><span class="mark">◐</span>' + fr + '</span>';
  }
  return '<span class="stask todo"><span class="mark">○</span>未做</span>';
}
const LUCK_SVG = '<svg viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4"><path d="M3.2 5.2 5 1.8l3 2.4 3-2.4 1.8 3.4-1.4 2.6 1.4 2.6-3.4 2.2H6l-3.4-2.2 1.4-2.6z" opacity=".9"/><circle cx="8" cy="9" r="1.1" fill="currentColor" stroke="none"/></svg>';
const SCHOOL_TITLES = {
  share_invite: '分享活动 +100c', desktop_chat_1_time: '桌面端体验 +100c（单次）',
  chat_3_times: '和 AI 对话 3 次 +50c', expert_use: '召唤开学季专家 +50c',
  task_student_verify: '学生认证 +100c（需真实认证，不做）',
};

/* ── 精简 QR 编码器（券码二维码用）────────────────────────────────────
   规格子集：byte 模式、ECC L、版本 1-5（全部单纠错块，免块交织）、固定掩码 0。
   完整性：规范允许任选掩码（解码器按格式信息位自行去掩码），固定掩码不影响
   可扫描性；已用 python qrcode 库对多输入多版本做逐像素交叉验证（强制 byte
   模式 + mask 0，5/5 全部 diff=0）。面板 CSP 只允许 self，外链 QR 服务不可用。 */
// qr_gen.js —— 精简 QR 编码器（浏览器用 + node 可跑交叉验证）
// 规格子集：byte 模式、ECC L、版本 1-5（全部单纠错块，免块交织）、固定掩码 0。
// 完整性说明：规范允许编码器任选掩码（解码器按格式信息位自行去掩码），
// 固定掩码不影响可扫描性；券码为短文本，v1-5（26 字节起）绰绰有余。

// GF(256) 对数/指数表（本原多项式 0x11d）
const QR_EXP = new Array(512), QR_LOG = new Array(256);
(() => {
  let x = 1;
  for (let i = 0; i < 255; i++) { QR_EXP[i] = x; QR_LOG[x] = i; x <<= 1; if (x & 0x100) x ^= 0x11d; }
  for (let i = 255; i < 512; i++) QR_EXP[i] = QR_EXP[i - 255];
})();
const gmul = (a, b) => (a && b) ? QR_EXP[QR_LOG[a] + QR_LOG[b]] : 0;

// 各版本参数（下标 = 版本-1）：[数据码字数, 纠错码字数]，ECC L 单块
const QR_V = [[19, 7], [34, 10], [55, 15], [80, 20], [108, 26]];
// 对齐图案中心坐标（v2+；与定位图案重叠的位置在放置时跳过）
const QR_ALIGN = [[], [6, 18], [6, 22], [6, 26], [6, 30]];
const QR_MASK = (r, c) => (r + c) % 2 === 0; // 掩码模式 0

// 生成多项式（最高次系数在前，g[0] 恒为 1）
function qrGenPoly(deg) {
  let g = [1];
  for (let i = 0; i < deg; i++) {
    const a = QR_EXP[i], ng = new Array(g.length + 1).fill(0);
    ng[0] = g[0];
    for (let j = 1; j < g.length; j++) ng[j] = g[j] ^ gmul(a, g[j - 1]);
    ng[g.length] = gmul(a, g[g.length - 1]);
    g = ng;
  }
  return g;
}

// Reed-Solomon 求余（综合除法），返回 deg 个纠错码字
function rsRem(data, deg) {
  const g = qrGenPoly(deg);
  const res = data.concat(new Array(deg).fill(0));
  for (let i = 0; i < data.length; i++) {
    const f = res[i];
    if (f) for (let j = 0; j < g.length; j++) res[i + j] ^= gmul(g[j], f);
  }
  return res.slice(data.length);
}

// 文本 → 码字流（byte 模式：0100 + 8 位计数 + 数据 + 终止符 + 0xEC/0x11 填充）
function qrDataCodewords(text, dataCap) {
  const bytes = Array.from(new TextEncoder().encode(text));
  const bits = [];
  const push = (val, n) => { for (let i = n - 1; i >= 0; i--) bits.push((val >> i) & 1); };
  push(4, 4);            // byte 模式
  push(bytes.length, 8); // v1-9 计数 8 位
  for (const b of bytes) push(b, 8);
  const cap = dataCap * 8;
  push(0, Math.min(4, cap - bits.length));   // 终止符
  while (bits.length % 8) bits.push(0);
  const out = [];
  for (let i = 0; i < bits.length; i += 8) {
    let v = 0; for (const b of bits.slice(i, i + 8)) v = (v << 1) | b;
    out.push(v);
  }
  for (let p = 0; out.length < dataCap; p ^= 1) out.push(p ? 0x11 : 0xEC);
  return out;
}

// 主入口：text → 布尔矩阵（true=深色模块）
function qrMatrix(text) {
  const bytes = Array.from(new TextEncoder().encode(text));
  // 版本选择：需求 ≈ 2 码字头 + 文本长度，取首个放得下的版本
  let ver = 0;
  for (let v = 0; v < QR_V.length; v++) { if (bytes.length + 2 <= QR_V[v][0]) { ver = v + 1; break; } }
  if (!ver) throw new Error('QR: text too long (>' + QR_V[4][0] + ' bytes)');
  const [dataCap, ecCap] = QR_V[ver - 1];
  const n = 17 + 4 * ver;

  const M = Array.from({ length: n }, () => new Array(n).fill(false));
  const F = Array.from({ length: n }, () => new Array(n).fill(false)); // 功能模块占位

  const setF = (r, c, v) => { M[r][c] = v; F[r][c] = true; };
  // 定位图案 + 分隔带
  const finder = (r0, c0) => {
    for (let r = -1; r <= 7; r++) for (let c = -1; c <= 7; c++) {
      const rr = r0 + r, cc = c0 + c;
      if (rr < 0 || cc < 0 || rr >= n || cc >= n) continue;
      const dark = r >= 0 && r <= 6 && c >= 0 && c <= 6 && (r === 0 || r === 6 || c === 0 || c === 6 || (r >= 2 && r <= 4 && c >= 2 && c <= 4));
      setF(rr, cc, dark);
    }
  };
  finder(0, 0); finder(0, n - 7); finder(n - 7, 0);
  // 校正图形（仅贯穿两定位图案之间：8..n-9，不得覆盖定位图案本体）
  for (let r = 8; r <= n - 9; r++) setF(r, 6, r % 2 === 0);
  for (let c = 8; c <= n - 9; c++) setF(6, c, c % 2 === 0);
  // 对齐图案（v2+，跳过与定位重叠处）
  const align = QR_ALIGN[ver - 1] || [];
  for (const ar of align) for (const ac of align) {
    if (F[ar][ac]) continue;
    for (let r = -2; r <= 2; r++) for (let c = -2; c <= 2; c++)
      setF(ar + r, ac + c, Math.max(Math.abs(r), Math.abs(c)) !== 1);
  }
  // 暗模块 + 格式信息（ECC L=01，掩码 0）——BCH(15,5) + 0x5412 异或。
  // 位序遵循规范（与 python qrcode 逐位对齐验证）：bit i 从 LSB 起数，
  // 副本一走左上角 L 形、副本二走右下 L 形。
  let fmt = (1 << 3) | 0; // L<<3 | mask
  let rem = fmt << 10;
  for (let i = 14; i >= 10; i--) if ((rem >> i) & 1) rem ^= 0x537 << (i - 10);
  fmt = ((fmt << 10) | rem) ^ 0x5412; // 15 位
  const fb = i => (fmt >> i) & 1;
  // 副本一（左上）：位 0..5 → (i,8)；6 → (7,8)；7 → (8,8)
  for (let i = 0; i <= 5; i++) setF(i, 8, !!fb(i));
  setF(7, 8, !!fb(6)); setF(8, 8, !!fb(7));
  // 副本一续 + 副本二（右下）：位 8..14 → (n-15+i, 8)；位 0..7 → (8, n-1-i)；8 → (8,7)；9..14 → (8,14-i)
  for (let i = 8; i <= 14; i++) setF(n - 15 + i, 8, !!fb(i));
  for (let i = 0; i <= 7; i++) setF(8, n - 1 - i, !!fb(i));
  setF(8, 7, !!fb(8));
  for (let i = 9; i <= 14; i++) setF(8, 14 - i, !!fb(i));
  // 暗模块（恒为深色，位于副本一垂直段末端）
  setF(n - 8, 8, true);


  // 数据码字 + 纠错码字 → 位流
  const dcw = qrDataCodewords(text, dataCap);
  const cw = dcw.concat(rsRem(dcw, ecCap));
  const bits = [];
  for (const b of cw) for (let i = 7; i >= 0; i--) bits.push((b >> i) & 1);

  // 蛇形放置（成对列，从右向左，跳过第 6 列），写数据时直接异或掩码
  let bi = 0, up = true;
  for (let x = n - 1; x > 0; x -= 2) {
    if (x === 6) x--;
    for (let i = 0; i < n; i++) {
      const r = up ? n - 1 - i : i;
      for (const c of [x, x - 1]) {
        if (F[r][c]) continue;
        const bit = bi < bits.length ? bits[bi++] : 0;
        M[r][c] = bit ? !QR_MASK(r, c) : QR_MASK(r, c);
      }
    }
    up = !up;
  }
  return M;
}

// 矩阵 → SVG（quiet zone 4 模块）
function qrSVG(M, px) {
  const n = M.length, q = 4, total = n + q * 2;
  let s = '<svg viewBox="0 0 ' + total + ' ' + total + '" width="' + px + '" height="' + px + '" shape-rendering="crispEdges" role="img" style="background:#fff">';
  for (let r = 0; r < n; r++) for (let c = 0; c < n; c++)
    if (M[r][c]) s += '<rect x="' + (c + q) + '" y="' + (r + q) + '" width="1" height="1"/>';
  return s + '</svg>';
}

/* ── 开学季券码查询（弹窗，仿活动页 #/prizes?tab=vouchers）──────────── */
/* copyText：clipboard API 只在 secure context（https/localhost）可用，
   远程 http 面板会拿不到 navigator.clipboard → 降级 execCommand。 */
function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) return navigator.clipboard.writeText(text);
  return new Promise((resolve, reject) => {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.cssText = 'position:fixed;opacity:0';
    document.body.appendChild(ta);
    ta.select();
    try { document.execCommand('copy') ? resolve() : reject(new Error('copy failed')); }
    catch (e) { reject(e); }
    finally { ta.remove(); }
  });
}

function vcCard(v) {
  const expired = v.valid_to && new Date(v.valid_to) < new Date();
  return '<div class="vc' + (expired ? ' expired' : '') + '">' +
    '<div class="hd"><span class="nm">' + esc(v.prize_name || v.sku_code || '券') + '</span>' +
    (expired ? '<span class="tag bad">已过期</span>' : '<span class="tag ok">可使用</span>') + '</div>' +
    '<div class="meta">' +
      (v.valid_to ? '有效期至 ' + esc(v.valid_to) : '长期有效') +
      (v.granted_at ? ' · ' + esc(v.granted_at.slice(0, 10)) + ' 抽中' : '') +
    '</div>' +
    '<div class="sep"></div>' +
    '<div class="ft"><span class="lab">券码</span><code>' + esc(v.code || '-') + '</code>' +
    '<span class="acts">' +
      (v.code ? '<button class="xs ghost" data-qr="' + esc(v.code) + '">二维码</button>' : '') +
      '<button class="xs ghost" data-copy="' + esc(v.code || '') + '">复制</button>' +
    '</span></div>' +
    '</div>';
}

async function loadSchoolVouchers() {
  const body = $('vcBody');
  $('vcVeil').classList.add('on');
  body.innerHTML = '<div class="state"><span class="dots">查询中</span></div>';
  $('vcNote').textContent = '';
  try {
    const d = await api('school/vouchers');
    const arr = d.accounts || [];
    const ok = arr.filter(a => !a.error);
    const total = ok.reduce((n, a) => n + (a.vouchers || []).length, 0);
    body.innerHTML = ok.filter(a => (a.vouchers || []).length).map(a =>
      '<div class="vc-acct"><span class="nm">' + esc(a.nickname || a.uid) + '</span>' +
      '<span>' + a.vouchers.length + ' 张</span></div>' +
      a.vouchers.map(vcCard).join('')
    ).join('') || '<div class="empty"><div class="big">🎟️</div>还没有抽到券</div>';
    $('vcNote').textContent = total ? total + ' 张券 · ' + ok.filter(a => !(a.vouchers || []).length).length + ' 个账号未抽中' : '';
    const errs = arr.filter(a => a.error);
    if (errs.length) {
      body.insertAdjacentHTML('beforeend', '<div class="note" style="color:var(--warn);margin-top:8px">查询失败：' +
        errs.map(a => esc(a.nickname || a.uid.slice(0, 8)) + '（' + esc(a.error) + '）').join('、') + '</div>');
    }
    body.querySelectorAll('button[data-copy]').forEach(b => b.onclick = async () => {
      try { await copyText(b.dataset.copy); toast('券码已复制', 'ok'); }
      catch (e) { toast('复制失败，请手动选择券码', 'err'); }
    });
    // 二维码：券码本体编码为 QR（到店出示扫描），点击切换显示/隐藏
    body.querySelectorAll('button[data-qr]').forEach(b => b.onclick = () => {
      const card = b.closest('.vc');
      const old = card.querySelector('.vc-qr');
      if (old) { old.remove(); return; }
      const box = document.createElement('div');
      box.className = 'vc-qr';
      try { box.innerHTML = qrSVG(qrMatrix(b.dataset.qr), 148); }
      catch (e) { box.innerHTML = '<span class="note">二维码生成失败：' + esc(e.message) + '</span>'; }
      card.appendChild(box);
    });
  } catch (e) {
    body.innerHTML = '<div class="state err">' + esc(e.message) + '</div>';
  }
}
$('btnSchoolVouchers').onclick = loadSchoolVouchers;
$('btnVcClose').onclick = () => $('vcVeil').classList.remove('on');
$('btnVcRefresh').onclick = loadSchoolVouchers;

/* 成长任务队列。lastQueueSeq 记录本页启动过的队列代次：执行结束后的残留 items
   （running=false 但 seq 停在旧值）不再回写视图——否则扫描结果 3 秒后被上一轮
   队列状态覆盖。 */
let queueTimer = null, lastQueueSeq = 0;
const GROWTH_TITLES = {}; // code → 展示名（扫描时从任务列表带出）
$('btnScanAll').onclick = async () => {
  const b = $('btnScanAll');
  // 停掉队列轮询：显式扫描 = 切到待办视图。否则在途队列的下一 tick 会把扫描
  // 结果冲掉重渲染回队列视图（服务端执行不受影响，只是不再实时回写本视图）。
  if (queueTimer) { clearInterval(queueTimer); queueTimer = null; }
  b.disabled = true; b.textContent = '扫描中…';
  try {
    const d = await api('tasks/scan_all', { method: 'POST' });
    renderQueue(groupItems(d), null, '没有待办任务 🎉', '全部账号的成长任务与开学季活动都已完成，明日再来。');
  } catch (e) { toast(e.message, 'err'); }
  finally { b.disabled = false; b.textContent = '扫描待办'; }
};
$('btnRunQueue').onclick = async () => {
  const conc = Number($('qcConc').value) || 1;
  if (!confirm('扫描全部账号待办并排队执行（账号并发 ' + conc + '，账号内串行）。\n含真实对话的任务耗时较长，确认继续？')) return;
  const b = $('btnRunQueue');
  b.disabled = true; b.textContent = '启动中…';
  try {
    const r = await api('tasks/run_queue', { method: 'POST', body: JSON.stringify({ concurrency: conc }) });
    if (!r.started) { toast(r.message || '没有待办任务', 'ok'); return; }
    lastQueueSeq = r.seq || 0;
    toast('队列已启动：' + r.total + ' 项（并发 ' + conc + '）', 'ok');
    startQueuePolling();
  } catch (e) { toast(e.message, 'err'); }
  finally { b.disabled = false; b.textContent = '执行全部待办'; }
};
// 扫描结果 → 分组条目（无执行状态）
function groupItems(d) {
  const groups = [];
  for (const a of (d.accounts || [])) {
    const rows = [];
    for (const t of (a.growth || [])) {
      GROWTH_TITLES[t.task_code] = t.title || t.task_code;
      rows.push({ kind: 'growth', code: t.task_code, prog: t.target ? t.current + '/' + t.target : '—', status: 'scan' });
    }
    if (rows.length) groups.push({ uid: a.uid, nick: a.nickname, rows });
  }
  return groups;
}
const ST_WORDS = { done: '完成', running: '执行中', error: '失败', skipped: '跳过', pending: '排队', scan: '待执行' };
function qrowHTML(it) {
  const isSchool = it.kind === 'school';
  const title = isSchool ? '开学季闭环' : (GROWTH_TITLES[it.code] || it.code);
  const dotCls = it.status === 'scan' ? 'wait' : it.status === 'running' ? 'run' : it.status === 'error' ? 'err' : it.status === 'skipped' ? 'skip' : it.status === 'done' ? 'done' : 'wait';
  const stWord = it.status === 'scan' ? '待执行' : (ST_WORDS[it.status] || it.status);
  return '<div class="qrow" title="' + esc(it.message || '') + '">' +
    '<span class="code">' + esc(it.code) + '</span>' +
    '<span class="name"><span class="t">' + esc(title) + '</span>' + (isSchool ? '<span class="tag mute">开学季</span>' : '') + '</span>' +
    '<span class="prog">' + esc(it.prog || '') + '</span>' +
    '<span class="st"><span class="qdot ' + dotCls + '"></span>' + stWord + '</span>' +
    '<span class="msg">' + esc(it.message || '') + '</span>' +
    '</div>';
}
function renderQueue(groups, progress, emptyTitle, emptyDesc) {
  const empty = $('tcEmpty'), list = $('qcList');
  if (!groups.length) {
    empty.style.display = '';
    if (emptyTitle) empty.querySelector('.t').textContent = emptyTitle;
    if (emptyDesc) empty.querySelector('.d').textContent = emptyDesc;
    list.innerHTML = '';
    $('qProg').hidden = true; $('qcSummary').textContent = '';
    return;
  }
  empty.style.display = 'none';
  empty.style.display = 'none';
  let total = 0;
  list.innerHTML = groups.map(g => {
    total += g.rows.length;
    return '<div class="qgroup"><header><span class="nm">' + esc(g.nick || g.uid.slice(0, 12)) + '</span><span class="cnt">' + g.rows.length + ' 项待办</span></header>' +
      g.rows.map(qrowHTML).join('') + '</div>';
  }).join('');
  $('qcSummary').textContent = total + ' 项';
  updateProgress(progress);
}
function updateProgress(q) {
  if (!q || !q.items) { $('qProg').hidden = true; return; }
  const total = q.items.length;
  const done = q.items.filter(it => it.status === 'done' || it.status === 'error' || it.status === 'skipped').length;
  $('qProg').hidden = false;
  $('qBarFill').style.width = (total ? Math.round(done / total * 100) : 0) + '%';
  $('qProgText').textContent = (q.running ? '执行中 ' : '已结束 ') + done + ' / ' + total;
}
// 队列状态 → 分组（执行时轮询）
function groupsFromQueue(items) {
  const by = new Map();
  for (const it of items) {
    if (!by.has(it.uid)) by.set(it.uid, { uid: it.uid, nick: it.nickname, rows: [] });
    by.get(it.uid).rows.push({
      kind: it.kind, code: it.code,
      prog: it.kind === 'school' ? '—' : '',
      status: it.status, message: it.message,
    });
  }
  return Array.from(by.values());
}
function startQueuePolling() {
  if (queueTimer) clearInterval(queueTimer);
  queueTimer = setInterval(async () => {
    let q;
    try { q = await api('tasks/queue'); } catch (e) { return; }
    if (!q.started) return;
    // 只渲染本页启动过的那轮队列（刷新页面后不再接管旧队列）。
    if (lastQueueSeq && q.seq !== lastQueueSeq) return;
    if (q.running) {
      renderQueue(groupsFromQueue(q.items || []), q);
      return;
    }
    // 结束：终态只渲染这一次，随即停表。此后残留的 items（running=false）不再
    // 回写视图——曾把用户刚点开的「扫描待办」结果在下一个 tick 冲掉。
    renderQueue(groupsFromQueue(q.items || []), q);
    clearInterval(queueTimer); queueTimer = null;
    toast('任务队列执行结束', 'ok');
  }, 3000);
}
// reattachQueueView 切回任务中心视图时恢复队列进度：仅当本页启动的队列仍在
// 执行才重新开轮询（残留态/别页队列不接管——视图不被旧结果冲掉）。
function reattachQueueView() {
  // 全程异步：go() 在顶层（app.js ~143 行）被调用时，本文件下方 let/const
  //（queueTimer/lastQueueSeq 等）尚未初始化——同步读取即 TDZ ReferenceError
  // 使整个脚本中断。await 之后才碰它们（旧 pollQueueOnce 正是靠开头的 await
  // 侥幸安全）。queueTimer 的"已在跑"判定也挪到 await 后，语义不变。
  (async () => {
    try {
      const q = await api('tasks/queue');
      if (queueTimer) return; // 轮询已在跑（跨视图不中断）
      if (q.started && q.running && (!lastQueueSeq || q.seq === lastQueueSeq)) startQueuePolling();
    } catch (e) { /* 静默 */ }
  })();
}

/* ── 用量 ─────────────────────────────────────────────────────────── */
/* 图表用原生 SVG 手绘：面板是 go:embed 单文件、无构建步骤，引入图表库
   就得带上打包器，得不偿失。这里只需要堆叠柱状图，二十行足够。 */

function fmtTok(n) {
  n = Number(n || 0);
  if (n >= 1e9) return (n / 1e9).toFixed(2) + 'B';
  if (n >= 1e6) return (n / 1e6).toFixed(2) + 'M';
  if (n >= 1e3) return (n / 1e3).toFixed(1) + 'k';
  return String(n);
}
function fmtMs(ms) {
  ms = Number(ms || 0);
  if (!ms) return '—';
  if (ms >= 1000) return (ms / 1000).toFixed(2) + 's';
  return Math.round(ms) + 'ms';
}
function fmtRate(r) { return r ? Number(r).toFixed(1) + ' tok/s' : '—'; }
function trimFixed(s) {
  if (!String(s).includes('.')) return String(s);
  return String(s).replace(/0+$/, '').replace(/\.$/, '');
}
function fmtCredit(n) {
  const v = Number(n || 0);
  if (!Number.isFinite(v)) return '—';
  return trimFixed(v.toFixed(2));
}
function fmtCreditRatio(v, samples, tokens) {
  if (!samples || !tokens) return '—';
  const n = Number(v || 0);
  if (!Number.isFinite(n)) return '—';
  return trimFixed(n.toFixed(4)) + ' / 1M';
}
function fmtModelRate(rate) {
  const s = String(rate || '').trim();
  return s ? 'x' + s : '—';
}

function usStat(v, k, cls) {
  return '<div class="stat ' + (cls || '') + '"><div class="v">' + esc(v) +
         '</div><div class="k">' + esc(k) + '</div></div>';
}

/* usKpi 用量页的指标卡。比账号池的 .stat 多两样：语义色轨（cls）与副标题（sub，
   放"占比 / 均速率"这类解释性数字）；bar 是卡片内的构成条 HTML，只有需要时才传。 */
function usKpi(v, k, cls, sub, bar) {
  return '<div class="kpi ' + (cls || '') + '">' +
    '<div class="k">' + esc(k) + '</div>' +
    '<div class="v">' + esc(v) + '</div>' +
    (bar || '') +
    (sub ? '<div class="s">' + esc(sub) + '</div>' : '') +
    '</div>';
}

/* usMixBar prompt/completion 占比条。宽度按百分比而不是固定像素：表列宽随窗口变化，
   像素宽度在窄屏会溢出、宽屏又显得没信息。 */
function usMixBar(prompt, completion, total) {
  const t = Number(total || 0);
  if (!t) return '';
  const pp = Math.max(0, Math.min(100, Number(prompt || 0) / t * 100));
  const pc = Math.max(0, Math.min(100, Number(completion || 0) / t * 100));
  return '<span class="us-mix" title="prompt ' + pp.toFixed(1) + '% · completion ' + pc.toFixed(1) + '%">' +
    '<i class="p" style="width:' + pp.toFixed(2) + '%"></i>' +
    '<i class="c" style="width:' + pc.toFixed(2) + '%"></i>' +
    '</span>';
}

/* usPct 占比文案（0 值不显示 "0.0%"，直接 —，避免一行全是零）。 */
function usPct(part, total) {
  const t = Number(total || 0);
  if (!t) return '—';
  return (Number(part || 0) / t * 100).toFixed(1) + '%';
}

/* usRow 生成一行。mid 是插在「名称」之后、请求数之前的额外单元格（如「域」列）。
   withPerf 控制延迟/速率两列；列开关显式传入，避免调用方改动后与表头错列。 */
function usRow(name, sub, a, mid, withPerf) {
  return '<tr>' +
    '<td class="mark" aria-hidden="true"></td>' +
    '<td>' + esc(name) + (sub ? '<div class="note">' + esc(sub) + '</div>' : '') + '</td>' +
    (mid || '') +
    '<td class="num">' + fmtTok(a.requests) + '</td>' +
    '<td class="num">' + (a.errors ? '<span style="color:var(--warn)">' + fmtTok(a.errors) + '</span>' : '—') + '</td>' +
    '<td class="num">' + fmtTok(a.prompt_tokens) + '</td>' +
    '<td class="num">' + fmtTok(a.completion_tokens) + '</td>' +
    '<td class="num">' + fmtTok(a.total_tokens) +
      usMixBar(a.prompt_tokens, a.completion_tokens, a.total_tokens) + '</td>' +
    (withPerf
      ? '<td class="num">' + fmtMs(a.avg_latency_ms) + '</td>' +
        '<td class="num">' + fmtRate(a.avg_tokens_per_second) + '</td>'
      : '') +
    '</tr>';
}

/* ── 用量明细：三个维度共用一张表 + 页内切换 ──────────────────────────
   账号 / 模型 / 域三张表此前各自占一个 box，页面纵向拉得很长且表头结构几乎一样。
   现在合成一个 box：表头由维度定义生成，行渲染复用 usRow，切换零请求。 */
const US_DIMS = {
  account: { key: 'by_account', title: '账号', withRealm: true, withPerf: true, span: 10 },
  model: { key: 'by_model', title: '模型', withRealm: false, withPerf: false, span: 7 },
  realm: { key: 'by_realm', title: 'realm', withRealm: false, withPerf: false, span: 7 },
};

// usSortRows 按当前排序字段降序（默认合计 Token，最大者最相关）。
function usSortRows(rows, sort) {
  const out = rows.slice();
  const num = v => { const n = Number(v || 0); return Number.isFinite(n) ? n : 0; };
  const val = a => sort === 'requests' ? num(a.requests)
    : sort === 'errors' ? num(a.errors)
    : sort === 'latency' ? num(a.avg_latency_ms)
    : num(a.total_tokens);
  out.sort((a, b) => val(b) - val(a));
  return out;
}

function usDimHead(dim) {
  const m = US_DIMS[dim] || US_DIMS.account;
  return '<tr><th class="mark" aria-hidden="true"></th><th>' + esc(m.title) + '</th>' +
    (m.withRealm ? '<th>域</th>' : '') +
    '<th class="num">请求</th><th class="num">失败</th>' +
    '<th class="num">Prompt</th><th class="num">Completion</th><th class="num">合计</th>' +
    (m.withPerf ? '<th class="num">均延迟</th><th class="num">均速率</th>' : '') +
    '</tr>';
}

/* usTabsHtml 维度切换按钮（带条数徽标）。整段 innerHTML 重写而不是逐个改 class：
   容器的 click 监听是委托式的，换掉子节点不会丢事件，代码也更短。 */
function usTabsHtml(dims, active, counts) {
  return dims.map(([k, label]) => {
    const n = counts ? counts[k] : null;
    return '<button data-dim="' + k + '"' + (k === active ? ' class="on"' : '') + '>' +
      esc(label) + (n == null ? '' : '<span class="cnt">' + n + '</span>') + '</button>';
  }).join('');
}

const US_DIM_TABS = [['account', '按账号'], ['model', '按模型'], ['realm', '按域']];

function renderUsageDim() {
  const d = usageData || {};
  const m = US_DIMS[usDim] || US_DIMS.account;
  const rows = usSortRows(d[m.key] || [], usSort);
  $('usDimTabs').innerHTML = usTabsHtml(US_DIM_TABS, usDim, {
    account: (d.by_account || []).length,
    model: (d.by_model || []).length,
    realm: (d.by_realm || []).length,
  });
  $('usDimHead').innerHTML = usDimHead(usDim);
  $('usDimBody').innerHTML = rows.map(x =>
    usRow(usDim === 'account' ? String(x.key || '').slice(0, 8) : x.key,
      usDim === 'account' ? (x.extra || '') : '',
      x,
      usDim === 'account' ? '<td class="num">' + esc(x.realm || '') + '</td>' : '',
      m.withPerf)
  ).join('') || '<tr><td colspan="' + m.span + '" class="empty">暂无数据</td></tr>';
  $('usDimNote').textContent = rows.length + ' 行 · 请求数含失败尝试';
}

/* 积分扣除：按账号 / 按模型两个维度共用一张表（同上，两个 box 合成一个）。 */
function usCreditHead(dim) {
  return dim === 'model'
    ? '<tr><th class="mark" aria-hidden="true"></th><th>模型</th><th>积分倍率</th>' +
      '<th class="num">请求</th><th class="num">扣除积分</th>' +
      '<th class="num">有效样本 Token</th><th class="num">积分 / 1M Token</th><th class="num">缓存命中率</th></tr>'
    : '<tr><th class="mark" aria-hidden="true"></th><th>账号</th>' +
      '<th class="num">请求</th><th class="num">扣除积分</th>' +
      '<th class="num">有效样本 Token</th><th class="num">积分 / 1M Token</th><th class="num">缓存命中率</th></tr>';
}

/* 缓存命中率（issue #92）：颜色即健康度——≥90% 绿 / 80–90% 黄 / <80% 红，
   样本不足灰。title 带命中/未命中绝对量，供逐项核对。 */
function cacheRateCell(hit, miss) {
  const h = Number(hit || 0), m = Number(miss || 0), total = h + m;
  if (!total) return '<span class="muted">—</span>';
  const pct = h / total * 100;
  const color = pct >= 90 ? 'var(--ok)' : (pct >= 80 ? 'var(--warn)' : 'var(--bad)');
  const txt = trimFixed(pct.toFixed(1)) + '%';
  return '<span style="color:' + color + '" title="命中 ' + fmtTok(h) + ' / 未命中 ' + fmtTok(m) + ' tok">' + txt + '</span>';
}

function renderCreditDim() {
  const d = usageData || {};
  $('usCreditHead').innerHTML = usCreditHead(usCreditDim);
  const empty = '暂无积分扣除记录；升级前仅含 Token 的历史不会伪造积分。';
  if (usCreditDim === 'model') {
    const models = d.credit_by_model || [];
    $('usCreditBody').innerHTML = models.map(row =>
      '<tr>' +
        '<td class="mark" aria-hidden="true"></td>' +
        '<td>' + esc(row.key || '—') + '</td>' +
        '<td>' + esc(fmtModelRate(row.rate)) + '</td>' +
        '<td class="num">' + fmtTok(row.requests) + '</td>' +
        '<td class="num">' + fmtCredit(row.credits) + '</td>' +
        '<td class="num">' + fmtTok(row.credit_tokens) + '</td>' +
        '<td class="num">' + fmtCreditRatio(row.credits_per_1m_tokens, row.credit_samples, row.credit_tokens) + '</td>' +
        '<td class="num">' + cacheRateCell(row.cache_hit_tokens, row.cache_miss_tokens) + '</td>' +
      '</tr>'
    ).join('') || '<tr><td colspan="8" class="empty">' + empty + '</td></tr>';
  } else {
    const accounts = d.credit_by_account || [];
    $('usCreditBody').innerHTML = accounts.map(row => {
      const uid = String(row.key || '');
      const account = row.nickname || uid.slice(0, 8) || '—';
      return '<tr>' +
        '<td class="mark" aria-hidden="true"></td>' +
        '<td>' + esc(account) + '<div class="note">' + esc(row.realm || '') + ' · ' + esc(uid.slice(0, 8)) + '</div></td>' +
        '<td class="num">' + fmtTok(row.requests) + '</td>' +
        '<td class="num">' + fmtCredit(row.credits) + '</td>' +
        '<td class="num">' + fmtTok(row.credit_tokens) + '</td>' +
        '<td class="num">' + fmtCreditRatio(row.credits_per_1m_tokens, row.credit_samples, row.credit_tokens) + '</td>' +
        '<td class="num">' + cacheRateCell(row.cache_hit_tokens, row.cache_miss_tokens) + '</td>' +
        '</tr>';
    }).join('') || '<tr><td colspan="7" class="empty">' + empty + '</td></tr>';
  }
  $('usCreditTabs').innerHTML = usTabsHtml([['account', '按账号'], ['model', '按模型']], usCreditDim, {
    account: (d.credit_by_account || []).length,
    model: (d.credit_by_model || []).length,
  });
}

function renderUsage(d) {
  usageData = d || {};
  const t = usageData.totals || {};
  const total = Number(t.total_tokens || 0);
  const pt = Number(t.prompt_tokens || 0);
  const ct = Number(t.completion_tokens || 0);
  const reqs = Number(t.requests || 0);
  const errs = Number(t.errors || 0);
  const okRate = reqs ? (reqs - errs) / reqs * 100 : null;
  // 构成条要的是合法 CSS 宽度，usPct 在无样本时返回 "—"，不能直接拼进 style。
  const pctW = (part) => total ? Math.max(0, Math.min(100, Number(part || 0) / total * 100)).toFixed(2) + '%' : '0%';
  // 六张卡：主指标用强调色，completion 用成功色（与图表里的绿柱呼应），
  // 失败/延迟只在有值时上语义色——全绿全黄的仪表盘等于没有重点。
  $('usStats').innerHTML =
    usKpi(fmtTok(reqs), '请求数', 'c-accent',
      errs ? '其中失败 ' + errs + ' 次' : '全部成功') +
    usKpi(fmtTok(total), '总 token', 'c-accent',
      'prompt ' + usPct(pt, total) + ' · completion ' + usPct(ct, total),
      '<div class="kbar"><i style="width:' + pctW(pt) + ';background:var(--accent)"></i>' +
      '<i style="width:' + pctW(ct) + ';background:var(--ok)"></i></div>') +
    usKpi(fmtTok(pt), 'prompt', 'c-soft', '占比 ' + usPct(pt, total)) +
    usKpi(fmtTok(ct), 'completion', 'c-ok', '占比 ' + usPct(ct, total)) +
    usKpi(String(errs), '失败尝试', errs ? 'c-warn' : 'c-mute',
      okRate == null ? '—' : (errs ? '成功率 ' + okRate.toFixed(1) + '%' : '成功率 100%')) +
    usKpi(fmtMs(t.avg_latency_ms), '平均延迟', 'c-soft',
      t.avg_tokens_per_second ? '吐字 ' + fmtRate(t.avg_tokens_per_second) : '无速率样本');

  // 卡片、明细表与时序图全部按所选窗口统计（切窗口数字随之变化）；
  // 「全部历史」含 90 天前折叠出的日桶。这里标注当前口径与数据起点。
  const winLabel = trangeLabel('usRange');
  // 服务端回显的实际区间优先（自定义区间下它就是权威口径）；滚动窗口没有回显，
  // 用控件自己的标签。
  const rangeEcho = usageData.window_from
    ? String(usageData.window_from).replace('T', ' ').slice(0, 16) +
      (usageData.window_to ? ' → ' + String(usageData.window_to).replace('T', ' ').slice(0, 16) : ' → 现在')
    : '';
  const note = (rangeEcho || winLabel ? (rangeEcho || winLabel) + ' · ' : '') +
    (usageData.buckets || 0) + ' 个分桶' +
    (usageData.since ? ' · 数据自 ' + usageData.since.replace('T', ' ') : '') +
    (usageData.file_bytes ? ' · 文件 ' + (usageData.file_bytes / 1024).toFixed(1) + ' KB' : '');
  $('usNote').textContent = note;
  $('usNote').title = note; // 窄屏单行截断时靠悬停看全

  // 积分扣除的四张卡片与说明。
  $('usCreditStats').innerHTML =
    usKpi(fmtCredit(t.credits), '扣除积分', 'c-accent', '按上游 usage.credit 累计') +
    usKpi(fmtTok(t.credit_tokens), '匹配 Token', 'c-mute', '与积分同时观测到的 Token') +
    usKpi(fmtCreditRatio(t.credits_per_1m_tokens, t.credit_samples, t.credit_tokens),
      '平均积分 / 1M Token', 'c-ok', '越低越划算') +
    usKpi(String(t.credit_samples || 0), '有效积分样本', 'c-mute', '缺字段的历史不参与折算') +
    usKpi(cacheRateText(t.cache_hit_tokens, t.cache_miss_tokens), '缓存命中率', 'c-mute',
      '上游前缀缓存命中 / (命中+未命中)；低命中意味着费用数倍放大');
  $('usCreditNote').textContent =
    (usageData.credit_by_account || []).length + ' 个账号 · ' +
    (usageData.credit_by_model || []).length + ' 个模型倍率分组 · 仅统计与积分同时观测到的 Token';

  renderUsageDim();
  renderCreditDim();
  renderUsageChart(usageData.series || []);
}

// 维度切换 / 排序控件。
if ($('usDimTabs')) $('usDimTabs').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-dim]');
  if (!b) return;
  usDim = b.dataset.dim;
  renderUsageDim();
});
if ($('usCreditTabs')) $('usCreditTabs').addEventListener('click', ev => {
  const b = ev.target.closest('button[data-dim]');
  if (!b) return;
  usCreditDim = b.dataset.dim;
  renderCreditDim();
});
if ($('usSort')) $('usSort').onchange = () => {
  usSort = $('usSort').value;
  renderUsageDim();
};

/* renderUsageChart 画堆叠柱状图。
 *
 * x 轴是**真实时间轴**，不是按序号等距。这一点很重要：数据里存在 1 小时的
 * 间隔，也存在 6~8 小时的断档（没请求的时段不产生桶），等距排布会把 8 小时
 * 画得和 1 小时一样宽，让「什么时候用的」完全失真。
 *
 * 另外不再用 preserveAspectRatio="none"：那会把 viewBox 横向拉伸到容器宽度，
 * 柱子和文字都变形。改为固定比例、按容器宽度自适应高度。
 *
 * viewBox 取 1200×200（原 760×180）：SVG 以 width:100% 渲染，高宽比决定实际
 * 高度——旧比例在 1500px 宽的主区里会撑到 ~355px，只有一两根柱子时整块几乎是
 * 空白。宽 viewBox 把同宽度下的高度压到 ~250px，与下方表格的视觉重量相当。
 *
 * 时间轴用本地时间解析（后端返回的就是本地时区），day 点按当天 00:00 参与定位，
 * 与 hour 点在同一个连续轴上——日桶本来就是他那天所有小时的聚合。
 */

/* parsePointTime 把后端的 t 解析成毫秒时间戳。 */
function parsePointTime(p) {
  // hour: "2026-09-16T13"  day: "2026-09-16"
  const s = p.t.length === 13 ? p.t + ':00:00' : p.t + 'T00:00:00';
  const d = new Date(s);
  return isNaN(d.getTime()) ? null : d.getTime();
}

/* fmtTokTimeLabel 时间桶的短标签，与 x 轴刻度同一口径（日桶 MM-DD，小时桶 HH:00）。 */
function fmtTokTimeLabel(p) {
  const d = new Date(p.t);
  return p.scope === 'day'
    ? (d.getMonth() + 1) + '-' + String(d.getDate()).padStart(2, '0')
    : String(d.getHours()).padStart(2, '0') + ':00';
}

function renderUsageChart(series) {
  const host = $('usChart');

  // 丢掉时间解析不出来的点，而不是让 NaN 传染整张图。
  const pts = [];
  for (const p of series) {
    const t = parsePointTime(p);
    if (t === null) continue;
    const pt = Number(p.prompt_tokens || 0);
    const ct = Number(p.completion_tokens || 0);
    pts.push({ t, scope: p.scope, raw: p.t, pt, ct, tt: Number(p.total_tokens || 0) || (pt + ct),
               req: p.requests || 0 });
  }
  if (!pts.length) {
    host.innerHTML = '<div class="us-empty">暂无用量数据。发起一次对话后再刷新。</div>';
    $('usChartNote').textContent = '—';
    return;
  }

  const W = 1200, H = 200, PL = 58, PR = 14, PT = 18, PB = 30;
  const iw = W - PL - PR, ih = H - PT - PB;

  const t0 = pts[0].t;
  const t1 = pts[pts.length - 1].t;
  const span = Math.max(1, t1 - t0);

  const max = Math.max(1, ...pts.map(p => p.tt));
  const peak = pts.reduce((a, b) => (b.tt > a.tt ? b : a), pts[0]);
  const avg = pts.reduce((s, p) => s + p.tt, 0) / pts.length;
  $('usChartNote').textContent =
    pts.length + ' 个点 · 峰值 ' + fmtTok(peak.tt) + ' @ ' + fmtTokTimeLabel(peak) +
    ' · 均值 ' + fmtTok(avg);

  // 柱宽取「最小真实间隔」的 70%，并夹在合理区间内——窗口拉到 30 天时柱子会
  // 变细，但不会细到看不见。
  let minGap = Infinity;
  for (let i = 1; i < pts.length; i++) minGap = Math.min(minGap, pts[i].t - pts[i - 1].t);
  if (!isFinite(minGap) || minGap <= 0) minGap = span;
  const slot = iw * (minGap / span);
  const bw = Math.max(2, Math.min(30, slot * 0.7));

  // 首尾各让出半个柱宽：否则第一个点和最后一个点的柱子会各有一半跑到绘图区外
  // （末点柱子贴着卡片右边缘被切掉），刻度仍用同一个 xOf，标签与柱子始终对齐。
  const xOf = t => PL + bw / 2 + (t - t0) / span * Math.max(1, iw - bw);
  const yOf = v => PT + ih - ih * (v / max);

  let out = '<svg viewBox="0 0 ' + W + ' ' + H + '" role="img" ' +
            'preserveAspectRatio="xMidYMid meet">';

  // 柱体渐变：顶部实、底部略透，堆叠时两段仍能一眼分清（纯色块并排会糊成一片）。
  // 注意 stop-color 必须走 style 而不是 presentation 属性——Blink/WebKit 不解析
  // 属性里的 var()，写成 stop-color="var(--accent)" 会整条渐变失效（柱子全透明）。
  out += '<defs>' +
    '<linearGradient id="usGradP" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" style="stop-color:var(--accent);stop-opacity:1"/>' +
    '<stop offset="1" style="stop-color:var(--accent);stop-opacity:.6"/></linearGradient>' +
    '<linearGradient id="usGradC" x1="0" y1="0" x2="0" y2="1">' +
    '<stop offset="0" style="stop-color:var(--ok);stop-opacity:1"/>' +
    '<stop offset="1" style="stop-color:var(--ok);stop-opacity:.6"/></linearGradient>' +
    '</defs>';

  // y 轴网格 + 刻度
  for (let i = 0; i <= 4; i++) {
    const y = PT + ih - (ih * i / 4);
    out += '<line class="gl" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) +
           '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="tk" x="' + (PL - 6) + '" y="' + (y + 3.5).toFixed(1) +
           '" text-anchor="end">' + fmtTok(max * i / 4) + '</text>';
  }

  // 均值参考线：一眼看出"这根是不是异常高"，比只给刻度省心。
  // 标签放左侧：右侧常被峰值柱占用（峰值柱往往就是最后一根），贴左不会被压住。
  if (avg > 0 && avg < max) {
    const y = yOf(avg);
    out += '<line class="avg" x1="' + PL + '" y1="' + y.toFixed(1) + '" x2="' + (W - PR) +
           '" y2="' + y.toFixed(1) + '"/>';
    out += '<text class="tk-avg" x="' + (PL + 5) + '" y="' + (y - 4).toFixed(1) +
           '" text-anchor="start">均值 ' + fmtTok(avg) + '</text>';
  }

  // 柱子
  const yBase = PT + ih;
  for (const p of pts) {
    const x = xOf(p.t) - bw / 2;
    const hTot = ih * (p.tt / max);
    const hP = p.tt ? hTot * (p.pt / p.tt) : 0;
    const hC = Math.max(p.tt && p.ct ? 1 : 0, hTot - hP);
    // 每根柱子包一个 <g>，把 <title> 放进去。
    //
    // 为什么必须包裹：SVG 里 <title> 描述的是它的**父元素**。此前 <title> 是
    // <rect> 的兄弟节点（rect 自闭合，无法包含子节点），于是全部平铺在 <svg>
    // 根下 —— 整张图只有一个 tooltip（浏览器取第一个），悬停任何柱子都显示同一
    // 份数据（issue #128）。包进 <g> 后 tooltip 跟随该柱，且堆叠的两段
    //（prompt + completion）共用同一个提示。
    out += '<g><title>' + esc(p.raw) + '  ' + fmtTok(p.pt) + ' prompt / ' +
           fmtTok(p.ct) + ' completion / ' + p.req + ' 次</title>';
    // 圆角只给堆叠顶端（贴轴的底边保持方角，柱子才像"立"在基线上）。
    // 类名用 usbar 而不是 bar：账号池的积分条是 .bar{height:3px}，而 SVG2 里
    // height 是 rect 的 CSS 几何属性，同名类会把每根柱子压成 3px 高（踩过）。
    if (hP > 0) out += '<rect class="usbar" x="' + x.toFixed(2) + '" y="' + (yBase - hP).toFixed(2) +
      '" width="' + bw.toFixed(2) + '" height="' + hP.toFixed(2) +
      '" fill="url(#usGradP)"' + (hC > 0 ? '' : ' rx="1.5"') + '/>';
    if (hC > 0) out += '<rect class="usbar" x="' + x.toFixed(2) + '" y="' + (yBase - hP - hC).toFixed(2) +
      '" width="' + bw.toFixed(2) + '" height="' + hC.toFixed(2) +
      '" fill="url(#usGradC)" rx="1.5"/>';
    out += '</g>';
  }

  // 峰值标注：柱子够窄时文字压在柱顶，够宽时贴右侧避免和柱体重叠。
  {
    const px = xOf(peak.t);
    const py = yOf(peak.tt);
    const anchor = px > W - PR - 90 ? 'end' : 'middle';
    out += '<text class="tk-peak" x="' + Math.max(PL, Math.min(W - PR, px)).toFixed(1) +
           '" y="' + Math.max(10, py - 5).toFixed(1) + '" text-anchor="' + anchor + '">' +
           '峰值 ' + fmtTok(peak.tt) + '</text>';
  }

  // x 轴基线画在柱子之后，避免压在柱底
  out += '<line class="ax" x1="' + PL + '" y1="' + yBase + '" x2="' + (W - PR) +
         '" y2="' + yBase + '"/>';

  // x 轴刻度：按真实时间等距取 6 个位置，取该位置**最近的实际柱子**做标签，
  // 所以标签永远落在有数据的点上，不会指到空档里。
  const TICKS = Math.min(6, pts.length);
  const usedLabel = new Set();
  for (let k = 0; k < TICKS; k++) {
    const target = t0 + span * (TICKS === 1 ? 0.5 : k / (TICKS - 1));
    let bi = 0, best = Infinity;
    for (let i = 0; i < pts.length; i++) {
      const d = Math.abs(pts[i].t - target);
      if (d < best) { best = d; bi = i; }
    }
    if (usedLabel.has(bi)) continue;
    usedLabel.add(bi);
    const p = pts[bi];
    // 首尾标签靠边对齐，避免被裁掉
    const cx = xOf(p.t);
    const anchor = cx < PL + 14 ? 'start' : (cx > W - PR - 14 ? 'end' : 'middle');
    out += '<text class="tk" x="' + Math.max(PL, Math.min(W - PR, cx)).toFixed(1) +
           '" y="' + (PT + ih + 15) + '" text-anchor="' + anchor + '">' + esc(fmtTokTimeLabel(p)) + '</text>';
  }

  // 跨天时补一条日期分隔线，让「日界」在长窗口里可见
  let prevDay = null;
  for (const p of pts) {
    const d = new Date(p.t).getDate();
    if (prevDay !== null && d !== prevDay) {
      const x = xOf(p.t).toFixed(1);
      out += '<line class="gl" x1="' + x + '" y1="' + PT + '" x2="' + x + '" y2="' +
             (PT + ih) + '" style="opacity:.45"/>';
    }
    prevDay = d;
  }

  out += '</svg>';
  host.innerHTML = out;
}

function fmtTokTip(v) { return fmtTok(v); }

let usageRateWarmAt = 0;
async function warmUsageModelRates() {
  if (Date.now() - usageRateWarmAt < 10 * 60 * 1000) return;
  try {
    await api('models');
  } catch (e) {
    // 倍率回填是可选增强；失败不阻塞用量统计，10 分钟后再试。
  }
  usageRateWarmAt = Date.now();
}

async function loadUsage() {
  const q = trangeQuery('usRange', true);
  try {
    await warmUsageModelRates();
    const d = await api('usage?' + q.toString());
    renderUsage(d);
  } catch (e) {
    // 失败时三块都要清干净：只改图表会留下上一次窗口的数字，看起来像"刷新成功"。
    usageData = null;
    $('usChart').innerHTML = '<div class="us-empty">读取用量失败：' + esc(e.message) + '</div>';
    $('usChartNote').textContent = '—';
    $('usStats').innerHTML = '';
    $('usCreditStats').innerHTML = '';
    $('usNote').textContent = '—';
    $('usCreditNote').textContent = '—';
    $('usDimNote').textContent = '—';
    $('usDimHead').innerHTML = '';
    $('usCreditHead').innerHTML = '';
    $('usDimTabs').innerHTML = usTabsHtml(US_DIM_TABS, usDim, null);
    $('usCreditTabs').innerHTML = usTabsHtml([['account', '按账号'], ['model', '按模型']], usCreditDim, null);
    $('usDimBody').innerHTML = '<tr><td colspan="10" class="empty">读取用量失败</td></tr>';
    $('usCreditBody').innerHTML = '<tr><td colspan="7" class="empty">读取用量失败</td></tr>';
  }
}

if ($('btnUsage')) $('btnUsage').onclick = loadUsage;
// 时间范围控件绑定：任何改动（预设切换 / 自定义起止）都重新拉一次用量。
if ($('usRange')) trangeBind('usRange', loadUsage);

/* ── 积分构成 ─────────────────────────────────────────────────────── */
/* 一个账号的余额是若干积分包之和。包按来源命名（「国内运营裂变包」「拉新权益包」
   「个人体验版」…），面额从 6 到 1500 不等，且**按次发放**。所以两个任务完成度
   完全一致的账号，余额可能差上千——差别只在包里。这里把逐包明细摊开，并给每个
   包名一个稳定配色，跨账号对比时同色即同类。 */

const PK_COLORS = ['#4f8cff', '#25b08b', '#e8a33d', '#c96bd6', '#e2607a',
                   '#5aa9e6', '#8fbf3f', '#b58b5a', '#7d8fa8', '#d4785c'];
const PK_ACCOUNT_COLORS = ['#4f8cff', '#25b08b', '#e8a33d', '#c96bd6',
                           '#e2607a', '#20a4a4', '#8fbf3f', '#d4785c',
                           '#7c83db', '#c48a2f', '#b45f8c', '#5aa9e6'];

function pkColor(i) { return PK_COLORS[i % PK_COLORS.length]; }

// pkAccountColorMap 按 UID 稳定分配颜色：排序后分配，账号刷新/重排不会换色。
function pkAccountColorMap(list) {
  const uids = (list || [])
    .filter(a => a && !a.error && a.uid)
    .map(a => String(a.uid))
    .sort();
  const colors = new Map();
  uids.forEach((uid, i) => colors.set(uid, PK_ACCOUNT_COLORS[i % PK_ACCOUNT_COLORS.length]));
  return colors;
}

/* pkBySource 把包按名称归并，得到「来源 → 面额/余额/个数」。这是对比的关键视图：
   两个号的差异一定体现在某几个来源的面额上。 */
function pkBySource(packs) {
  const m = new Map();
  for (const p of packs) {
    // 分组键用 code + name，而不是只 name：上游给「首登赠送」和普通活动包用了
    // **同一个 PackageName 和同一个 PackageCode**，只按 name 会把两类混成一类，
    // 那正是当初「两个号为何差 1500」看不出来的原因。这里至少把 code 带进键里，
    // 并在卡片上显示最早的发放时间。
    const k = (p.package_code || '') + '|' + (p.name || '(未命名)');
    const e = m.get(k) || {
      key: k, name: p.name || '(未命名)', code: p.package_code || '',
      n: 0, remain: 0, size: 0, used: 0, minEnd: '', minCreated: '',
    };
    e.n += 1;
    e.remain += Number(p.remain || 0);
    e.size += Number(p.size || 0);
    e.used += Number(p.used || 0);
    const t = (p.end_time || '').slice(0, 10);
    if (t && (!e.minEnd || t < e.minEnd)) e.minEnd = t;
    const c = (p.created_at || '').slice(0, 10);
    if (c && (!e.minCreated || c < e.minCreated)) e.minCreated = c;
    m.set(k, e);
  }
  return [...m.values()].sort((a, b) => b.size - a.size);
}

const PK_DEFAULT_DETAIL_LIMIT = 5;

function pkDetailLimitValue(raw) {
  const n = Number(raw);
  return Number.isFinite(n) && n > 0 ? Math.floor(n) : PK_DEFAULT_DETAIL_LIMIT;
}

function pkDetailLimit(cfg) {
  return pkDetailLimitValue(cfg && cfg.panel && cfg.panel.package_detail_limit);
}

const PK_DAY_MS = 24 * 3600 * 1000;

function pkExpiryMs(p) {
  const raw = Number(p && p.expires_at);
  if (Number.isFinite(raw) && raw > 0) return raw;
  const text = String((p && p.end_time) || '').trim();
  if (!text) return null;
  let iso = text.includes('T') ? text : text.replace(' ', 'T');
  if (!/(?:Z|[+-]\d\d:\d\d)$/.test(iso)) iso += '+08:00';
  const parsed = Date.parse(iso);
  return Number.isFinite(parsed) ? parsed : null;
}

// pkDetailCompare 只服务单账号逐包明细：正余额包先按到期时间挑选默认展示项，
// 其余正余额包与已用完包分别折叠；同一到期时间按面额降序。主键跟随视图排序
// 模式（pkSortMode，声明在本区块末尾的绑定块）：end_asc 到期升序、size_desc
// 面额降序（同面额按到期升序）。typeof 守卫：前端 harness 的区域切片求值里
// 没有该全局，回落 end_asc（= 上游原有语义，切片测试的期望序不受影响）。
function pkDetailCompare(a, b) {
  const sizeOf = p => {
    const n = Number(p && p.size);
    return Number.isFinite(n) ? n : 0;
  };
  const mode = (typeof pkSortMode === 'string' && pkSortMode) || 'end_asc';
  if (mode === 'size_desc') {
    const d = sizeOf(b) - sizeOf(a);
    if (d !== 0) return d;
  }
  const ea = pkExpiryMs(a), eb = pkExpiryMs(b);
  if (ea == null && eb != null) return 1;
  if (ea != null && eb == null) return -1;
  if (ea != null && eb != null && ea !== eb) return ea - eb;
  return sizeOf(b) - sizeOf(a);
}

function pkDetailGroups(packs, limit) {
  const active = [], used = [];
  let usedSize = 0, restSize = 0, restRemain = 0;
  for (const p of packs || []) {
    const remain = Number(p && p.remain);
    if (remain > 0) {
      active.push(p);
      continue;
    }
    used.push(p);
    const size = Number(p && p.size);
    if (Number.isFinite(size)) usedSize += size;
  }
  active.sort(pkDetailCompare);
  used.sort(pkDetailCompare);
  const visible = active.slice(0, pkDetailLimitValue(limit));
  const rest = active.slice(visible.length);
  for (const p of rest) {
    const size = Number(p && p.size);
    if (Number.isFinite(size)) restSize += size;
    const remain = Number(p && p.remain);
    if (Number.isFinite(remain)) restRemain += remain;
  }
  return { visible, rest, used, restSize, restRemain, usedSize };
}

function pkCreditOpacity(days) {
  if (days == null || !Number.isFinite(Number(days))) return 1;
  return 0.25 + 0.75 * Math.max(0, Math.min(29, Number(days) - 1)) / 29;
}

function pkExpiryText(expiresAt) {
  if (!expiresAt) return '无到期时间';
  const diff = expiresAt - Date.now();
  if (diff <= 0) return '已到期';
  const minutes = Math.max(1, Math.ceil(diff / 60000));
  if (minutes < 60) return '剩余 ' + minutes + ' 分钟';
  const hours = Math.ceil(diff / 3600000);
  if (hours < 24) return '剩余 ' + hours + ' 小时';
  return '剩余 ' + Math.ceil(diff / PK_DAY_MS) + ' 天';
}

function pkExpiryDateTime(expiresAt) {
  if (!expiresAt) return '—';
  return new Date(expiresAt).toLocaleString('zh-CN', {
    timeZone: 'Asia/Shanghai', hour12: false,
    year: 'numeric', month: '2-digit', day: '2-digit',
    hour: '2-digit', minute: '2-digit', second: '2-digit',
  });
}

function pkAccountSegments(a, now) {
  let balance = Math.max(0, Number(a.remain || 0));
  const out = [];
  for (const p of a.packages || []) {
    const remain = Number(p.remain || 0);
    if (!Number.isFinite(remain) || remain <= 0 || balance <= 0) continue;
    const amount = Math.min(balance, remain);
    const expiresAt = pkExpiryMs(p);
    out.push({
      amount,
      expiresAt,
      days: expiresAt == null ? null : Math.max(0, Math.ceil((expiresAt - now) / PK_DAY_MS)),
      source: p.name || '积分',
      uid: String(a.uid || ''),
      accountName: a.nickname || String(a.uid || '').slice(0, 8) || '未命名账号',
    });
    balance -= amount;
  }
  return out.sort((x, y) => {
    if (x.expiresAt == null && y.expiresAt != null) return 1;
    if (x.expiresAt != null && y.expiresAt == null) return -1;
    return (x.expiresAt || 0) - (y.expiresAt || 0);
  });
}

// summarizeCreditDays 对齐 WorkDaddy：按精确剩余天数逐行聚合，无有效到期时间的余额
// 不进入图表，也不猜测到期日。账号内先按总余额约束逐包金额，避免上游重复记录膨胀。
function summarizeCreditDays(list, now) {
  const buckets = new Map();
  let unavailable = 0;
  for (const a of list || []) {
    if (a.error || !Number.isFinite(Number(a.remain))) {
      unavailable++;
      continue;
    }
    for (const segment of pkAccountSegments(a, now)) {
      if (segment.days == null) continue;
      let row = buckets.get(segment.days);
      if (!row) {
        row = { days: segment.days, credits: 0, segments: [] };
        buckets.set(segment.days, row);
      }
      row.credits += segment.amount;
      row.segments.push(segment);
    }
  }
  const rows = [...buckets.values()].sort((a, b) => a.days - b.days);
  for (const row of rows) {
    row.segments.sort((a, b) =>
      (a.expiresAt || Infinity) - (b.expiresAt || Infinity) ||
      a.accountName.localeCompare(b.accountName) ||
      a.source.localeCompare(b.source));
  }
  return { rows, accountCount: (list || []).length, unavailable };
}

function renderExpiryDistribution(list, now) {
  const summary = summarizeCreditDays(list, now);
  const colors = pkAccountColorMap(list);
  const rows = summary.rows.map(row => {
    const total = row.credits || 1;
    const nodes = row.segments.map(segment => {
      const color = colors.get(segment.uid) || 'var(--accent)';
      const title = segment.source + '\n' + fmtTok(segment.amount) + ' 积分\n到期时间 ' +
        pkExpiryDateTime(segment.expiresAt) + '（' + pkExpiryText(segment.expiresAt) + '）\n' +
        segment.accountName;
      return '<span class="pk-expiry-seg" style="--seg-color:' + color +
        ';opacity:' + pkCreditOpacity(segment.days).toFixed(5) +
        ';flex:' + Math.max(0.008, segment.amount / total).toFixed(4) +
        ' 1 0" title="' + esc(title) + '" aria-label="' + esc(title) + '"></span>';
    }).join('');
    return '<div class="pk-expiry-row"><span>' + esc(row.days === 0 ? '已到期' : row.days + ' 天') +
      '</span><div class="pk-expiry-track">' + nodes + '</div><b>' + esc(fmtTok(row.credits)) +
      '</b></div>';
  }).join('');
  const foot = summary.accountCount + ' 个账号' +
    (summary.unavailable ? ' · ' + summary.unavailable + ' 个未获取余额' : '');
  const legend = (list || []).filter(a =>
    a && !a.error && a.uid && pkAccountSegments(a, now).some(s => s.days != null)
  ).map(a => '<span><i style="background:' + (colors.get(String(a.uid)) || 'var(--accent)') +
    '"></i>' + esc(a.nickname || String(a.uid).slice(0, 8)) + '</span>').join('');
  const hdr = '<div class="pk-expiry-hdr"><span>剩余天数</span><span style="text-align:center">各账号该批剩余</span><b>剩余积分</b></div>';
  $('pkExpiry').innerHTML = (rows
    ? hdr + '<div class="pk-expiry-chart">' + rows + '</div>'
    : '<div class="pk-expiry-empty">暂无可汇总积分</div>') +
    (legend ? '<div class="pk-expiry-legend">' + legend + '</div>' : '') +
    '<div class="pk-expiry-foot">' + esc(foot) + '</div>';
}

function renderPackages(d, detailLimit) {
  const list = (d.accounts || []);
  const now = Date.now();
  const expiryColors = pkAccountColorMap(list);
  renderExpiryDistribution(list, now);
  if (!list.length) {
    $('pkSummary').innerHTML = '<div class="empty">没有账号</div>';
    return;
  }

  // 包名 → 稳定色号（跨账号一致，方便肉眼对齐）
  const names = [];
  for (const a of list) for (const s of pkBySource(a.packages || [])) {
    if (!names.includes(s.key)) names.push(s.key);
  }
  names.sort((x, y) => {
    const sz = n => Math.max(...list.map(a => {
      const f = pkBySource(a.packages || []).find(s => s.key === n);
      return f ? f.size : 0;
    }));
    return sz(y) - sz(x);
  });
  const colorOf = n => pkColor(names.indexOf(n));
  // 键 → 展示名，供卡片与明细表共用（同一来源必然同色同名）。
  const labelOf = {};
  for (const a of list) for (const s of pkBySource(a.packages || [])) labelOf[s.key] = s;

  const maxRemain = Math.max(1, ...list.map(a => Number(a.remain || 0)));

  $('pkSummary').innerHTML = list.map(a => {
    if (a.error) {
      return '<div class="pk-card"><div class="who"><span class="nm">' +
        esc((a.nickname || a.uid.slice(0, 8))) + '</span>' +
        '<span class="realm">' + esc(a.realm || '') + '</span></div>' +
        '<div class="err">查询失败：' + esc(a.error) + '</div></div>';
    }
    const srcs = pkBySource(a.packages || []);
    const total = Math.max(1, Number(a.size || 0));
    const bar = srcs.map(s =>
      '<i style="width:' + (s.size / total * 100).toFixed(2) + '%;background:' +
      colorOf(s.key) + '" title="' + esc(s.name) + ' ' + fmtTok(s.size) + '"></i>'
    ).join('');
    const legend = srcs.map(s =>
      '<span><i style="background:' + colorOf(s.key) + '"></i>' +
      esc(s.name.replace(/^CodeBuddy/, '')) + ' x' + s.n + ' · ' + fmtTok(s.size) +
      (s.minCreated ? ' · 首发 ' + esc(s.minCreated.slice(5)) : '') + '</span>'
    ).join('');
    const expiry = pkAccountSegments(a, now);
    const expiryTotal = Math.max(1, expiry.reduce((sum, s) => sum + s.amount, 0));
    const expiryColor = expiryColors.get(String(a.uid)) || 'var(--accent)';
    const expiryBar = expiry.length ? '<div class="expirybar" role="img" aria-label="积分到期分布">' +
      expiry.map(s => {
        const title = s.source + '\n' + fmtTok(s.amount) + ' 积分\n到期时间 ' +
          pkExpiryDateTime(s.expiresAt) + '（' + pkExpiryText(s.expiresAt) + '）';
        return '<i style="background:' + expiryColor +
          ';opacity:' + pkCreditOpacity(s.days).toFixed(5) +
          ';flex:' + Math.max(0.008, s.amount / expiryTotal).toFixed(4) +
          ' 1 0" title="' + esc(title) + '"></i>';
      }).join('') + '</div>' : '';
    return '<div class="pk-card">' +
      '<div class="who"><span class="nm">' + esc(a.nickname || a.uid.slice(0, 8)) + '</span>' +
      '<span class="realm">' + esc(a.realm || '') + '</span></div>' +
      '<div class="big">' + fmtTok(a.remain) + '</div>' +
      '<div class="sub">共 ' + fmtTok(a.size) + ' · ' + (a.packages || []).length +
      ' 个包 · 占最高 ' + (Number(a.remain || 0) / maxRemain * 100).toFixed(0) + '%</div>' +
      '<div class="mixbar">' + bar + '</div>' +
      expiryBar +
      '<div class="pk-legend">' + legend + '</div>' +
      '</div>';
  }).join('');

  $('pkNote').textContent = list.length + ' 个账号 · 实时查询上游';

  // 逐包明细：每个账号一个表，排序规则由视图顶部的选择器决定（默认到期近的在前）
  $('pkDetail').innerHTML = list.map(a => {
    if (a.error) return '';
    const groups = pkDetailGroups(a.packages || [], detailLimit);
    const rowOf = (p, rowGroup) => {
      const k = (p.package_code || '') + '|' + (p.name || '(未命名)');
      const sub = (p.sub_product_code || '').replace(/^sp_tcaca_codebuddyide_?/, '') ||
                  (p.package_code || '').replace(/^TCACA_/, '');
      return '<tr' + (rowGroup ? ' class="pk-hidden-row pk-' + rowGroup +
        '-row" data-pk-row="' + rowGroup + '" hidden' : '') +
        '><td class="mark" aria-hidden="true"><i style="background:' +
        colorOf(k) + '"></i></td>' +
      '<td>' + esc(p.name || '(未命名)') +
        (sub ? '<div class="note">' + esc(sub) + '</div>' : '') + '</td>' +
      '<td class="num">' + fmtTok(p.size) + '</td>' +
      '<td class="num">' + fmtTok(p.remain) + '</td>' +
      '<td class="num">' + fmtTok(p.used) + '</td>' +
      '<td class="num">' + esc((p.created_at || '').slice(0, 16).replace('T', ' ') || '—') + '</td>' +
      '<td class="num">' + esc((p.end_time || '').slice(0, 10) || '—') + '</td>' +
      '</tr>';
    };
    const groupSummary = (group, label, count, size, remain) =>
      '<tr class="pk-group-summary"><td colspan="7"><button type="button" class="pk-group-toggle"' +
      ' data-pk-group="' + group + '" data-count="' + count + '" data-size="' + size +
      '" data-remain="' + remain + '" aria-expanded="false">' + label + '，展开</button></td></tr>';
    const rows = groups.visible.map(p => rowOf(p, '')).join('');
    const restSummary = groups.rest.length
      ? groupSummary('rest', '其余未用完 ' + groups.rest.length + ' 个包（面额合计 ' +
          fmtTok(groups.restSize) + ' · 剩余 ' + fmtTok(groups.restRemain) + '）',
          groups.rest.length, groups.restSize, groups.restRemain) +
        groups.rest.map(p => rowOf(p, 'rest')).join('')
      : '';
    const usedSummary = groups.used.length
      ? groupSummary('used', '已用完 ' + groups.used.length + ' 个包（面额合计 ' +
          fmtTok(groups.usedSize) + '）', groups.used.length, groups.usedSize, 0) +
        groups.used.map(p => rowOf(p, 'used')).join('')
      : '';
    return '<div class="box"><header><h3>' +
      esc(a.nickname || a.uid.slice(0, 8)) + ' · ' + esc(a.realm || '') +
      '</h3><span class="grow"></span><span class="note">余额 ' + fmtTok(a.remain) +
      ' / 总额 ' + fmtTok(a.size) + ' · 可用 ' + (groups.visible.length + groups.rest.length) + ' 个包' +
      (groups.used.length ? ' / 已用完 ' + groups.used.length + ' 个' : '') +
      ' · 默认展示最早到期 ' + pkDetailLimitValue(detailLimit) + ' 条（' +
      esc(PK_SORT_LABELS[pkSortMode] || '') + '）</span>' +
      '</header><div class="tbl-wrap"><table class="acc"><thead><tr>' +
      '<th class="mark" aria-hidden="true"></th><th>包名 / 来源</th>' +
      '<th class="num">面额</th><th class="num">剩余</th><th class="num">已用</th>' +
      '<th class="num">发放</th><th class="num">到期</th>' +
      '</tr></thead><tbody>' + rows + restSummary + usedSummary + '</tbody></table></div></div>';
  }).join('');
}

if ($('pkDetail')) $('pkDetail').addEventListener('click', ev => {
  const btn = ev.target.closest('button[data-pk-group]');
  if (!btn) return;
  const body = btn.closest('tbody');
  if (!body) return;
  const group = btn.dataset.pkGroup;
  const expanded = btn.getAttribute('aria-expanded') === 'true';
  body.querySelectorAll('tr[data-pk-row="' + group + '"]').forEach(row => { row.hidden = expanded; });
  const count = btn.dataset.count || '0';
  const size = btn.dataset.size || '0';
  const remain = btn.dataset.remain || '0';
  btn.setAttribute('aria-expanded', String(!expanded));
  if (group === 'rest') {
    btn.textContent = expanded
      ? '其余未用完 ' + count + ' 个包（面额合计 ' + fmtTok(size) + ' · 剩余 ' +
        fmtTok(remain) + '），展开'
      : '收起其余未用完 ' + count + ' 个包';
  } else {
    btn.textContent = expanded
      ? '已用完 ' + count + ' 个包（面额合计 ' + fmtTok(size) + '），展开'
      : '收起已用完 ' + count + ' 个包';
  }
});

/* ── 逐包明细排序模式 ─────────────────────────────────────────────── */
/* 逐包明细的排序规则（选择持久化在 localStorage，跨会话记住）：
   end_asc   到期升序（默认）——快过期的包排最前，提醒优先消耗；无到期时间的
             包（上游没下发 end_time）没有可比的日期，统一垫底，不掺进日期序里；
   size_desc 面额降序——原来的展示口径，看「钱从哪来」。
   行序统一由 pkDetailCompare 实现（明细折叠分组共用同一比较器，切换模式时
   折叠组内行序同步跟随）。本块整体放在 renderPackages / renderExpiryDistribution
   之后：前端 harness 按区域切片求值（[PK_ACCOUNT_COLORS, renderExpiryDistribution)
   与 [PK_DEFAULT_DETAIL_LIMIT, renderPackages)），顶层 localStorage/$ 语句落进
   切片区会让无 DOM 桩的求值环境 ReferenceError——上游测试的切片边界不动。 */
const LS_PK_SORT = 'pkSortMode';
let pkSortMode = localStorage.getItem(LS_PK_SORT) || 'end_asc';
const PK_SORT_LABELS = { end_asc: '按到期升序 · 近的在前', size_desc: '按面额降序' };
// 排序切换时重排明细需要 detailLimit（上游折叠配置），loadPackages 拉到后缓存。
let lastDetailLimit = PK_DEFAULT_DETAIL_LIMIT;

// 排序规则控件：恢复上次选择并绑定切换。
if ($('pkSort')) {
  $('pkSort').value = pkSortMode;
  if ($('pkSort').value !== pkSortMode) {        // localStorage 里存了废弃值：回落默认
    pkSortMode = 'end_asc';
    localStorage.setItem(LS_PK_SORT, pkSortMode);   // 不用 removeItem：harness 桩无此方法
  }
  $('pkSort').onchange = () => {
    pkSortMode = $('pkSort').value;
    localStorage.setItem(LS_PK_SORT, pkSortMode);
    if (lastPackages) renderPackages(lastPackages, lastDetailLimit);   // 数据在内存，直接重排
  };
}

async function loadPackages() {
  $('pkSummary').innerHTML = '<div class="empty">查询中…（逐账号向上游实时查询）</div>';
  $('pkDetail').innerHTML = '';
  $('pkExpiry').innerHTML = '<div class="pk-expiry-empty">查询中…</div>';
  try {
    const [d, c] = await Promise.all([
      api('packages'),
      api('config').catch(() => null),
    ]);
    lastPackages = d;                            // 缓存供首页到期卡片与排序切换复用
    lastPackagesAt = Date.now();
    lastDetailLimit = pkDetailLimit(c && c.config);
    renderPackages(d, lastDetailLimit);
  } catch (e) {
    $('pkSummary').innerHTML = '<div class="empty">读取失败：' + esc(e.message) + '</div>';
    $('pkExpiry').innerHTML = '<div class="pk-expiry-empty">读取失败：' + esc(e.message) + '</div>';
  }
}

/* ── 积分到期提醒（首页卡片）────────────────────────────────────────── */
/* 积分不是永久的：签到/任务发的裂变包约一个月失效。只看「剩余积分 ÷ 日消耗」
   会系统性偏乐观——用不完的部分到期直接蒸发。这里把「最近要过期的是哪批、
   有多少、到期前每天要至少消耗多少」顶到首页，数据源与「积分构成」共用
   （lastPackages 缓存，EXP_FRESH_MS 内复用，不重复打上游）。 */

// expBatches 把某账号的包聚合成「到期日 → 该日作废积分」升序列表。
// 只统计 remain>0 且有到期时间的包——没余额/长期包到期没有任何影响。
function expBatches(packs) {
  const byDay = new Map();
  for (const p of packs || []) {
    const r = Number(p.remain || 0);
    const t = (p.end_time || '').slice(0, 10);
    if (r <= 0 || !t) continue;
    byDay.set(t, (byDay.get(t) || 0) + r);
  }
  return [...byDay.entries()]
    .map(([date, remain]) => ({ date, remain }))
    .sort((a, b) => (a.date < b.date ? -1 : 1));
}

function expDaysLeft(dateStr, today) {
  return Math.round((new Date(dateStr + 'T00:00:00') - today) / 86400000);
}

function renderExpiry(d) {
  const list = (d.accounts || []);
  const today = new Date(); today.setHours(0, 0, 0, 0);
  // 按「最近到期」升序排（issue #125）。
  //
  // 后端 /panel/api/packages 是按**余额降序**返回的，恰好把 CN 账号都排在前面、
  // global 排在末尾，看起来像"按域分组"，其实只是余额顺序。这里再排一次，让
  // "最快过期的排最前"这个唯一重要的顺序成立，且不分域。
  //
  // 排序键用最早到期批次的日期（expBatches 已按日期升序，故 [0] 即最早）。
  // 查询失败的账号、以及 7 天内无到期的账号没有可比较的到期时间，统一排在最后，
  // 保持它们原本的相对顺序（稳定排序）。
  const keyed = list.map(a => {
    let key = null;
    if (!a.error) {
      const bs = expBatches(a.packages).filter(b => expDaysLeft(b.date, today) >= 0);
      if (bs.length) key = bs[0].date;
    }
    return { a, key };
  });
  keyed.sort((x, y) => {
    if (x.key === y.key) return 0;
    if (x.key === null) return 1;
    if (y.key === null) return -1;
    return x.key < y.key ? -1 : 1;
  });
  const rows = keyed.map(({ a }) => {
    if (a.error) {
      return '<div class="exp-row"><span class="exp-dot" style="background:var(--ink-3)"></span>' +
        '<span class="exp-nm">' + esc(a.nickname || a.uid.slice(0, 8)) + '</span>' +
        '<span class="exp-main err">查询失败：' + esc(a.error) + '</span></div>';
    }
    const bs = expBatches(a.packages).filter(b => expDaysLeft(b.date, today) >= 0);
    if (!bs.length) {
      return '<div class="exp-row"><span class="exp-dot" style="background:var(--ok)"></span>' +
        '<span class="exp-nm">' + esc(a.nickname || a.uid.slice(0, 8)) + '</span>' +
        '<span class="exp-main">7 天内无到期积分</span></div>';
    }
    const first = bs[0];
    const days = expDaysLeft(first.date, today);
    const daily = Math.ceil(first.remain / Math.max(1, days));
    const week = bs.filter(b => expDaysLeft(b.date, today) <= 7)
      .reduce((s, b) => s + b.remain, 0);
    // 危险度：≤3 天红（不抓紧就真没了）、≤7 天琥珀、更远绿。
    // 上游扣包是 FEFO（按失效时刻升序，实测两号口径一致）：这些快过期批次正是
    // 被消耗得最快的，日均需耗给的是「哪怕单靠这个账号的自然流量也能对齐」的参照。
    const cls = days <= 3 ? 'var(--bad)' : days <= 7 ? 'var(--warn)' : 'var(--ok)';
    const dayWord = days === 0 ? '今天到期' : days === 1 ? '明天到期' : days + ' 天后到期';
    const more = bs.length > 4 ? '　等 ' + bs.length + ' 批' : '';
    const rest = bs.slice(1, 4).map(b =>
      '随后 ' + esc(b.date.slice(5)) + ' · ' + fmtTok(b.remain)).join('　') + more;
    return '<div class="exp-row"><span class="exp-dot" style="background:' + cls + '"></span>' +
      '<span class="exp-nm">' + esc(a.nickname || a.uid.slice(0, 8)) + '</span>' +
      '<span class="exp-main">最近到期 <b>' + esc(first.date) + '</b>（' + dayWord +
      '）· 该批 <b>' + fmtTok(first.remain) + '</b> 积分 · 到期前日均需耗 ≥<b>' +
      fmtTok(daily) + '</b>' +
      (week > first.remain ? ' · 7 天内合计 ' + fmtTok(week) : '') +
      (rest ? '<div class="note">' + rest + '</div>' : '') +
      '</span></div>';
  }).join('');
  $('expList').innerHTML = rows || '<div class="empty">没有账号</div>';
  // 数据新鲜度透明化：走缓存时标注年龄，免得把旧数据误当实时。
  const ageMin = lastPackages ? Math.floor((Date.now() - lastPackagesAt) / 60000) : 0;
  $('expNote').textContent = (lastPackagesAt && ageMin > 0)
    ? list.length + ' 个账号 · ' + ageMin + ' 分钟前的数据，可点「检查」刷新'
    : list.length + ' 个账号 · 实时查询上游';
  $('expBox').hidden = false;
}

async function loadExpiry(force) {
  if (!$('expBox')) return;
  if (expFetching) return;
  const fresh = lastPackages && (Date.now() - lastPackagesAt) < EXP_FRESH_MS;
  if (fresh && !force) { renderExpiry(lastPackages); return; }
  expFetching = true;
  $('expBox').hidden = false;
  if (!$('expList').children.length) $('expList').innerHTML = '<div class="empty">查询中…（逐账号向上游实时查询）</div>';
  $('expNote').textContent = '查询中…';
  try {
    const d = await api('packages');
    lastPackages = d;                            // 与「积分构成」视图共用同一份缓存
    lastPackagesAt = Date.now();
    renderExpiry(d);
  } catch (e) {
    $('expNote').textContent = '查询失败：' + esc(e.message);
  }
  expFetching = false;
}

if ($('btnExp')) $('btnExp').onclick = () => loadExpiry(true);

if ($('btnPk')) $('btnPk').onclick = loadPackages;
