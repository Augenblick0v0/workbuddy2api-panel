'use strict';
// v1.15.5 快过期策略前端回归：
//   1) pool.expiry_strategy（off / weighted / strict）回填 + 保存，未设置或为空时
//      按旧布尔 prefer_expiring 映射（默认 true → weighted），保存时同步写回旧布尔；
//   2) 账号列表展示 credits_earliest_expiry / credits_earliest_remaining（已过期
//      或剩余为空的批次不展示），以及「预计顺序」= 优先级降序 + 最早到期升序。
//
// 与 busy_config_ui_test.js 同一套切片法：只求值 app.js 里对应的两段，其余 DOM
// 绑定与轮询不参与，纯逻辑断言不需要整页 DOM。
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');

const source = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');

function cfgRegion() {
  const start = source.indexOf('const CFG_MAP =');
  const end = source.indexOf('/* Read-only, on demand;');
  const collect = source.slice(source.indexOf('function collectConfig()'),
    source.indexOf('/* Go 时长字段即时校验'));
  if (start < 0 || end < 0 || end < start) throw new Error('config region not found');
  return source.slice(start, end) + collect;
}

// selectField 复刻 <select> 的取值语义：只认已知选项，写入未知值回落到空串。
function selectField(initial) {
  const known = ['off', 'weighted', 'strict'];
  return {
    type: 'select-one',
    _value: String(initial == null ? '' : initial),
    get value() { return this._value; },
    set value(v) { this._value = known.includes(String(v)) ? String(v) : ''; },
  };
}

function cfgContext(config, withStrategy) {
  const strategy = selectField('');
  const elements = withStrategy === false ? {} : { expiry_strategy: strategy };
  const nodes = {
    cfgForm: { elements },
    cfgPath: {},
    cfgNote: {},
    expStrategyHint: { textContent: '' },
    expSoonHint: { textContent: '' },
  };
  const ctx = vm.createContext({
    Date, Number, String, Math, Map, Array, Object, Set, isNaN, URLSearchParams,
    $: id => nodes[id],
    api: async () => ({ config }),
    loadProtocolDiagnostics() {},
    markDurationFields() {},
    toast(message) { throw Error(message); },
  });
  vm.runInContext('let cfgLoaded;' + cfgRegion(), ctx);
  return { ctx, strategy, nodes };
}

test('回填：未设置 expiry_strategy 时按旧布尔 prefer_expiring 映射（默认 true → weighted）', async () => {
  for (const [config, want] of [
    [{}, 'weighted'],                                   // 两者都没有 → 默认 true
    [{ pool: {} }, 'weighted'],
    [{ pool: { prefer_expiring: true } }, 'weighted'],
    [{ pool: { prefer_expiring: false } }, 'off'],      // 旧开关关掉 → off
    [{ pool: { expiry_strategy: '' } }, 'weighted'],    // 空串按未设置处理
    [{ pool: { expiry_strategy: '  ' } }, 'weighted'],
    [{ pool: { expiry_strategy: 'weighted' } }, 'weighted'],
    [{ pool: { expiry_strategy: 'strict' } }, 'strict'],
    // 新键优先：显式 off 不能被旧的 true 覆盖
    [{ pool: { expiry_strategy: 'off', prefer_expiring: true } }, 'off'],
    [{ pool: { expiry_strategy: 'bogus', prefer_expiring: false } }, 'off'],
  ]) {
    const { ctx, strategy } = cfgContext(config, true);
    await ctx.loadConfig();
    assert.equal(strategy.value, want, JSON.stringify(config));
  }
});

test('回填：窗口提示随策略改写（strict / off 明确写"本窗口不生效"）', async () => {
  const { ctx, nodes } = cfgContext({ pool: { expiry_strategy: 'strict' } }, true);
  await ctx.loadConfig();
  assert.match(nodes.expSoonHint.textContent, /本窗口不生效/);
  const second = cfgContext({ pool: { expiry_strategy: 'weighted' } }, true);
  await second.ctx.loadConfig();
  assert.match(second.nodes.expSoonHint.textContent, /仅 weighted 生效/);
});

test('保存：下发 pool.expiry_strategy 并同步旧布尔 prefer_expiring', async () => {
  const { ctx, strategy } = cfgContext({ pool: { prefer_expiring: false } }, true);
  await ctx.loadConfig();
  assert.equal(ctx.collectConfig().pool.prefer_expiring, false, '旧配置读进来是 false，未改动时应保持一致');
  for (const [value, wantStrategy, wantLegacy] of [
    ['strict', 'strict', true],
    ['weighted', 'weighted', true],
    ['off', 'off', false],
  ]) {
    strategy.value = value;
    const out = ctx.collectConfig();
    assert.equal(out.pool.expiry_strategy, wantStrategy);
    assert.equal(out.pool.prefer_expiring, wantLegacy, value + ' 需同步旧布尔');
  }
});

test('保存：表单没有该下拉时不发任何 pool 键（区域切片 / 旧页面兼容）', () => {
  const { ctx } = cfgContext({}, false);
  const out = ctx.collectConfig();
  assert.equal(Object.prototype.hasOwnProperty.call(out, 'pool'), false);
});

test('账号列表：展示最早到期批次，跳过已过期或空；预计顺序 = 优先级降序 + 最早到期升序', () => {
  const start = source.indexOf('function accEarliestExpiry(');
  const end = source.indexOf('function renderModelLocks(');
  if (start < 0 || end < 0 || end < start) throw new Error('account list region not found');
  const body = { innerHTML: '' };
  const ctx = vm.createContext({
    Date, Number, String, Math, Array, Object, JSON, Map, Set, isNaN,
    localStorage: { getItem: () => null, setItem() {} },
    $: id => (id === 'accBody' ? body : null),
    esc: s => String(s == null ? '' : s),
    ago: () => '—',
    dur: s => String(s),
    parseAPITime: v => { const ms = Date.parse(String(v || '')); return Number.isFinite(ms) ? ms : 0; },
    // 与 app.js 的 fmtLocalDateTime 同形（YYYY-MM-DD HH:MM），但固定 UTC 以便断言稳定。
    fmtLocalDateTime: ms => new Date(ms).toISOString().slice(0, 16).replace('T', ' '),
    rateLimitRowsHtml: () => '',
    accountRouteHTML: () => '',
    formatLatency: () => '—',
    formatRate: () => '—',
    formatTokenCount: () => '—',
  });
  vm.runInContext(source.slice(start, end) +
    '\nthis.renderAccounts = renderAccounts; this.accSortList = accSortList;' +
    '\nthis.accEarliestExpiry = accEarliestExpiry; this.setMode = m => { accSortMode = m; };', ctx);

  const list = [
    { uid: 'uid-late', nickname: '晚到期', priority: 0, credits: 10, credits_total: 100, credits_earliest_expiry: '2099-02-02T00:00:00Z', credits_earliest_remaining: 50 },
    { uid: 'uid-early', nickname: '早到期', priority: 0, credits: 10, credits_total: 100, credits_earliest_expiry: '2099-01-02T00:00:00Z', credits_earliest_remaining: 20 },
    { uid: 'uid-top', nickname: '高优先', priority: 9, credits: 10, credits_total: 100, credits_earliest_expiry: '2099-03-02T00:00:00Z', credits_earliest_remaining: 90 },
    { uid: 'uid-stale', nickname: '已过期批次', priority: 1, credits: 5, credits_total: 100, credits_earliest_expiry: '2020-01-01T00:00:00Z', credits_earliest_remaining: 30 },
    { uid: 'uid-empty', nickname: '零剩余批次', priority: 1, credits: 5, credits_total: 100, credits_earliest_expiry: '2099-01-05T00:00:00Z', credits_earliest_remaining: 0 },
    { uid: 'uid-none', nickname: '旧数据无字段', priority: 0, credits: 5, credits_total: 100 },
  ];
  const backendOrder = list.map(a => a.uid);

  // 有效最早到期判定：已过期 / 零剩余 / 字段缺失都不算。
  assert.equal(ctx.accEarliestExpiry(list[3]), null, '已过期应跳过');
  assert.equal(ctx.accEarliestExpiry(list[4]), null, '剩余为 0 应跳过');
  assert.equal(ctx.accEarliestExpiry(list[5]), null, '字段缺失应跳过');
  assert.equal(ctx.accEarliestExpiry(list[1]).remaining, 20);

  // 默认模式保持后端顺序；排序不改动入参。（vm 里的数组来自另一个 realm，
  // 用 join 比较，deepEqual 会因原型不同而误报）
  assert.equal(ctx.accSortList(list, 'default').map(a => a.uid).join(','), backendOrder.join(','));
  // 预计顺序：优先级降序；同优先级按最早到期升序，无有效到期的排后，再按 uid 稳定兜底。
  assert.equal(ctx.accSortList(list, 'eta').map(a => a.uid).join(','),
    'uid-top,uid-empty,uid-stale,uid-early,uid-late,uid-none');
  assert.equal(list.map(a => a.uid).join(','), backendOrder.join(','), 'accSortList 不得就地改动入参');

  // 渲染：只有 3 个账号有有效最早到期批次（top / early / late）。
  ctx.setMode('eta');
  ctx.renderAccounts(list);
  const html = body.innerHTML;
  assert.equal((html.match(/class="exp"/g) || []).length, 3, '过期 / 零剩余 / 无数据不该出现到期行');
  assert.ok(html.includes('最早到期 01-02 00:00 · 剩 20'), '应显示到期时间与剩余积分');
  assert.ok(html.includes('最早到期 02-02 00:00 · 剩 50'));
  // 行序 = 预计顺序。
  const pos = uid => html.indexOf('>' + uid);
  assert.ok(pos('uid-top') < pos('uid-empty') && pos('uid-empty') < pos('uid-stale') &&
    pos('uid-stale') < pos('uid-early') && pos('uid-early') < pos('uid-late'),
    '预计顺序渲染行序不符：' + ['uid-top', 'uid-empty', 'uid-stale', 'uid-early', 'uid-late'].map(pos).join(','));

  // 切回默认模式：行序回到后端顺序。
  ctx.setMode('default');
  ctx.renderAccounts(list);
  assert.ok(body.innerHTML.indexOf('>uid-late') < body.innerHTML.indexOf('>uid-top'), '默认模式应保持后端顺序');
});
