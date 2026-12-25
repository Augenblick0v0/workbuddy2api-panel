'use strict';
const { test } = require('node:test');
const assert = require('node:assert/strict');
const vm = require('node:vm');
const fs = require('node:fs');
const path = require('node:path');
const source = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
const clone = value => JSON.parse(JSON.stringify(value));
const fixture = () => ({ revision: 7, slots: [{ id: 'slot-1', name: 'Exit A', enabled: true, scheme: 'http', host: 'proxy.test', port: 8080, username: 'user', has_password: true, transport_generation: 3, binding_count: 1, probe: { ip: '203.0.113.8', status: 'ok', generation: 3, latency_ms: 12, probed_at: new Date().toISOString() } }], accounts: { alice: { assigned: true, slot_id: 'slot-1', orphan: false, route: { state: 'ready' } }, bob: { assigned: false, slot_id: '', orphan: false, route: { state: 'direct' } }, gone: { assigned: true, slot_id: 'slot-1', orphan: true, route: { state: 'disabled' } } } });
test('current generation HTTP IP success and CONNECT 400 remain partial, not stale or HTTPS success', () => {
  const h = harness(), slot = fixture().slots[0];
  Object.assign(slot.probe, { status: 'error', ip_status: 'ok', ip_checked_at: slot.probe.probed_at, https_status: 'error', error_code: 'proxy_connect_failed', error_stage: 'connect', error_reason: 'connect_rejected', proxy_status: 400 });
  const html = h.ctx.proxyProbeHTML(slot);
  assert.match(html, /203\.0\.113\.8/);
  assert.match(html, /HTTP 观测/);
  assert.match(html, /HTTPS 检测/);
  assert.match(html, /CONNECT 400/);
  assert.match(html, /代理拒绝隧道/);
  assert.match(html, /不会单独阻止账号请求/);
  assert.doesNotMatch(html, /出站仍停止/);
  assert.match(html, /proxy_connect_failed/);
  assert.doesNotMatch(html, /已过期|代际已变/);
});
test('failed probe is a route warning rather than business-unavailable status', async () => {
  const h = harness(), data = fixture();
  Object.assign(data.slots[0].probe, { status: 'error', ip_status: 'ok', https_status: 'error', proxy_status: 400 });
  h.setData(data); await h.ctx.loadProxies();
  let html = h.ctx.accountRouteHTML('alice');
  assert.match(html, /检测异常/);
  assert.doesNotMatch(html, /代理不可用|代理就绪|代理连接失败/);
  data.accounts.alice.route.state = 'unavailable';
  h.setData(data); await h.ctx.loadProxies();
  html = h.ctx.accountRouteHTML('alice');
  assert.match(html, /代理故障冷却/);
  assert.doesNotMatch(html, /检测异常/);
  data.accounts.alice.route.state = 'ready';
  data.slots[0].probe.generation--;
  h.setData(data); await h.ctx.loadProxies();
  assert.doesNotMatch(h.ctx.accountRouteHTML('alice'), /检测异常/);
});
test('temporary proxy fault displays bounded recovery without requiring a manual probe', async () => {
  const h = harness(), data = fixture();
  Object.assign(data.accounts.alice.route, { state: 'unavailable', retry_after: 15 });
  h.setData(data); await h.ctx.loadProxies();
  const html = h.ctx.accountRouteHTML('alice');
  assert.match(html, /代理故障冷却/);
  assert.match(html, /后可重试/);
  assert.match(html, /无需手动检测解锁/);
  assert.match(html, /新请求仍尝试原代理/);
  assert.doesNotMatch(html, /代理就绪/);
});
test('same-generation failed first probe is failure only, not old generation or expired success', () => {
  const h = harness(), slot = fixture().slots[0];
  Object.assign(slot.probe, { status: 'error', ip: '', ip_status: 'error', https_status: 'error', error_code: 'proxy_timeout', error_stage: 'connect' });
  const html = h.ctx.proxyProbeHTML(slot);
  assert.match(html, /失败/);
  assert.match(html, /尚无/);
  assert.doesNotMatch(html, /已过期|代际已变/);
});
test('age and transport-generation messages are independent of latest failure', () => {
  const h = harness(), slot = fixture().slots[0];
  slot.probe.last_success_at = new Date(Date.now() - 16 * 60 * 1000).toISOString();
  let html = h.ctx.proxyProbeHTML(slot);
  assert.match(html, /成功结果已过期/);
  assert.doesNotMatch(html, /代际已变/);
  slot.probe.last_success_at = slot.probe.probed_at;
  slot.probe.generation--;
  html = h.ctx.proxyProbeHTML(slot);
  assert.match(html, /代际已变/);
  assert.doesNotMatch(html, /已过期/);
});
test('HTTPS-only success and legacy success stay readable without claiming HTTP observation', () => {
  const h = harness(), slot = fixture().slots[0];
  Object.assign(slot.probe, { ip_status: 'ok', https_status: 'ok' });
  const html = h.ctx.proxyProbeHTML(slot);
  assert.match(html, /HTTPS 检测/);
  assert.match(html, /通过/);
  assert.doesNotMatch(html, /HTTP 观测|出站仍停止/);
  delete slot.probe.ip_status;
  delete slot.probe.https_status;
  assert.match(h.ctx.proxyProbeHTML(slot), /通过/);
});
test('safe diagnostic reasons distinguish authentication, SOCKS handshake, and response checks', () => {
  const h = harness(), slot = fixture().slots[0];
  Object.assign(slot.probe, { status: 'error', ip: '', https_status: 'error', error_code: 'proxy_auth_failed', error_stage: 'connect', error_reason: 'authentication_rejected', proxy_status: 407 });
  assert.match(h.ctx.proxyProbeHTML(slot), /CONNECT 407.*代理认证失败/);
  Object.assign(slot.probe, { error_stage: 'socks_handshake', error_reason: 'socks_connect_rejected', proxy_status: 0 });
  assert.match(h.ctx.proxyProbeHTML(slot), /SOCKS 握手.*SOCKS 拒绝连接/);
  Object.assign(slot.probe, { error_stage: 'probe_ip', error_reason: '<secret>', proxy_status: '<secret>' });
  const html = h.ctx.proxyProbeHTML(slot);
  assert.match(html, /出口 IP 响应/);
  assert.doesNotMatch(html, /secret/);
});
test('SOCKS options retain selected protocol and password write-only behavior', async () => {
  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.match(html, /value="socks5"/);
  assert.match(html, /value="socks5h"/);
  assert.match(html, /代理端 DNS/);
  assert.match(html, /255 字节/);
  for (const scheme of ['socks5', 'socks5h']) {
    const h = harness(), data = fixture();
    data.slots[0].scheme = scheme;
    h.setData(data); await h.ctx.loadProxies(); h.ctx.openProxyEditor('slot-1');
    assert.equal(h.form.elements.scheme.value, scheme);
    assert.equal(h.form.elements.password.value, '');
    await h.ctx.saveProxyEditor({ preventDefault() {} });
    const patch = h.calls.find(c => c.method === 'PATCH');
    assert.equal(patch.body.scheme, scheme);
    assert.equal('password' in patch.body, false);
    assert.deepEqual(h.storage, []);
  }
});
test('failed probe retains last successful IP and time, marked stale separately from latest attempt', () => {
  const h=harness(),slot=fixture().slots[0];
  slot.probe.status='error';slot.probe.error_code='proxy_connect_failed';
  slot.probe.last_success_at='2026-10-10T08:00:00Z';
  const html=h.ctx.proxyProbeHTML(slot);
  assert.match(html,/203\.0\.113\.8/);assert.match(html,/proxy_connect_failed/);
  assert.match(html,/上次成功/);assert.match(html,/最近尝试/);assert.match(html,/已过期/);
});
function harness() {
  const elements = new Map(), timers = new Map(), calls = [], confirms = [], storage = [];
  let nextTimer = 0;
  function element(id) {
    if (elements.has(id)) return elements.get(id);
    const el = { id, value: '', innerHTML: '', textContent: '', hidden: false, disabled: false, checked: false, dataset: {}, children: [], listeners: {}, style: {},
      classList: { add() {}, remove() {}, toggle() {} }, addEventListener(type, fn) { this.listeners[type] = fn; }, focus() {}, appendChild() {}, remove() {}, querySelector() { return null; }, querySelectorAll() { return []; }, closest() { return null; }, setAttribute() {}, getAttribute() { return null; } };
    elements.set(id, el); return el;
  }
  const form = element('proxyForm');
  form.elements = Object.fromEntries(['name', 'host', 'port', 'scheme', 'username', 'password', 'clear_password', 'enabled', 'speed_tier'].map(k => [k, element('field-' + k)]));
  const selects = [];
  let data = fixture();
  const ctx = {
    console, JSON, Math, Date, Number, String, Boolean, Object, Array, Promise, Map, Set, RegExp, Error, TypeError, isNaN, parseInt, parseFloat, encodeURIComponent, decodeURIComponent, URL, URLSearchParams,
    location: { hash: '#proxies' }, history: { replaceState() {} }, navigator: { clipboard: { writeText: async () => {} } },
    localStorage: { getItem: () => null, setItem: (...args) => storage.push(args) },
    document: { getElementById: element, documentElement: element('document'), activeElement: null, querySelectorAll: selector => selector === '[data-proxy-uid]' ? selects : [], querySelector: () => ({ value: 'global' }), createElement: () => element('toast'), addEventListener() {} },
    addEventListener() {}, removeEventListener() {}, matchMedia: () => ({ matches: false }),
    setTimeout: (fn, delay) => { timers.set(++nextTimer, { fn, delay }); return nextTimer; }, clearTimeout: id => timers.delete(id), setInterval: () => ++nextTimer, clearInterval() {},
    fetch: () => new Promise(() => {}), confirm: message => { confirms.push(message); return true; }, open() {},
    fakeAPI: async (route, opts) => { calls.push({ route, method: opts?.method || 'GET', body: opts?.body ? JSON.parse(opts.body) : null }); if (route === 'proxies') return clone(data); return { ok: true }; },
  };
  ctx.window = ctx; ctx.globalThis = ctx;
  vm.createContext(ctx); vm.runInContext(source, ctx);
  vm.runInContext('api = fakeAPI; proxyLoading = false; loadOverview = async () => {};', ctx);
  return { ctx, el: element, form, calls, confirms, storage, timers, selects, eval: text => vm.runInContext(text, ctx), setData(value) { data = value; }, api(fn) { ctx.fakeAPI = fn; vm.runInContext('api = fakeAPI', ctx); } };
}

test('slot editing survives 5s refresh and password is write-only, including HTML/localStorage', async () => {
  const h = harness(); await h.ctx.loadProxies(); h.ctx.openProxyEditor('slot-1');
  assert.equal(h.form.elements.password.value, '');
  h.form.elements.name.value = 'Unsaved'; h.form.elements.password.value = 'new-secret';
  h.form.listeners.input();
  const newer = fixture(); newer.revision = 8; newer.slots[0].name = 'Remote edit'; h.setData(newer);
  await h.ctx.refreshVisible(); await h.ctx.loadProxies();
  assert.equal(h.form.elements.name.value, 'Unsaved'); assert.equal(h.form.elements.password.value, 'new-secret');
  assert.equal(h.eval('proxyEditor.revision'), 7);
  assert.equal(h.el('proxySlots').innerHTML.includes('new-secret'), false);
  assert.deepEqual(h.storage, []);
  h.ctx.closeProxyEditor(true); assert.equal(h.form.elements.password.value, '');
});

test('create and edit use frozen revision, omit unchanged password, explicitly clear password', async () => {
  const h = harness(); await h.ctx.loadProxies(); h.ctx.openProxyEditor('');
  h.form.elements.name.value = 'New'; h.form.elements.host.value = 'new.test';
  await h.ctx.saveProxyEditor({ preventDefault() {} });
  const created = h.calls.find(c => c.method === 'POST');
  assert.equal(created.route, 'proxies'); assert.equal(created.body.revision, 7); assert.ok(created.body.operation_id); assert.equal('password' in created.body, false);
  h.ctx.openProxyEditor('slot-1'); h.form.elements.clear_password.checked = true;
  await h.ctx.saveProxyEditor({ preventDefault() {} });
  const patch = h.calls.find(c => c.method === 'PATCH'); assert.equal(patch.body.clear_password, true); assert.equal('password' in patch.body, false);
});

test('slot enable/disable/delete/probe use exact management DTOs and confirmations', async () => {
  const h = harness(); await h.ctx.loadProxies();
  await h.ctx.proxySlotAction('toggle', 'slot-1'); await h.ctx.proxySlotAction('probe', 'slot-1'); await h.ctx.proxySlotAction('delete', 'slot-1');
  assert.equal(h.calls.find(c => c.method === 'PATCH').body.enabled, false);
  assert.deepEqual(h.calls.find(c => c.route.endsWith('/test')).body, { generation: 3 });
  assert.deepEqual(h.calls.find(c => c.method === 'DELETE').body, { revision: 7 });
  assert.equal(h.confirms.length, 2);
});

test('dirty binding controls survive refresh; explicit direct requires confirmation and preserves old CAS revision', async () => {
  const h = harness(); await h.ctx.loadProxies();
  const select = h.el('alice-select'); select.dataset.proxyUid = 'alice'; select.value = ''; h.selects.push(select);
  h.el('proxyBindings').listeners.change({ target: select });
  h.el('proxyBindings').innerHTML = 'edited controls';
  const newer = fixture(); newer.revision = 9; h.setData(newer); await h.ctx.loadProxies();
  assert.equal(h.el('proxyBindings').innerHTML, 'edited controls');
  await h.ctx.saveProxyBinding('alice');
  const put = h.calls.find(c => c.method === 'PUT'); assert.deepEqual(put.body, { revision: 7, slot_id: '' }); assert.match(h.confirms[0], /显式设为直连/);
});

test('orphan binding cleanup is explicit and never sent for polling', async () => {
  const h = harness(); await h.ctx.loadProxies(); assert.equal(h.calls.some(c => c.method === 'DELETE'), false);
  await h.ctx.cleanProxyOrphan('gone');
  assert.deepEqual(h.calls.find(c => c.method === 'DELETE').body, { revision: 7, confirm: true });
  assert.match(h.confirms[0], /孤儿绑定/);
});

test('batch preview freezes assignments/revision and confirms exact preview; conflict requires re-preview', async () => {
  const h = harness(); await h.ctx.loadProxies(); h.el('proxyBatchRealm').value = 'global'; h.el('proxyBatchUIDs').value = 'bob';
  h.api(async (route, opts) => {
    const body = opts?.body ? JSON.parse(opts.body) : null; h.calls.push({ route, body });
    if (route === 'proxies') return fixture();
    if (body.preview) return { revision: 7, assignments: { bob: 'slot-1' }, skipped: { alice: 'already_assigned' } };
    const e = new Error('revision_conflict'); e.code = 'revision_conflict'; e.status = 409; throw e;
  });
  await h.ctx.previewProxyBatch(); assert.equal(h.el('btnProxyBatchConfirm').disabled, false);
  await h.ctx.confirmProxyBatch();
  const confirm = h.calls.find(c => c.body && c.body.preview === false);
  assert.deepEqual(confirm.body.assignments, { bob: 'slot-1' }); assert.equal(confirm.body.expected_revision, 7); assert.ok(confirm.body.operation_id);
  assert.equal(h.eval('proxyBatch'), null); assert.equal(h.el('btnProxyBatchConfirm').disabled, true); assert.match(h.el('proxyBatchPreview').textContent, /重新预览/);
});

test('route status is separate from account penalty; probe shows IP/time/stale generation and escaped fields', async () => {
  const h = harness(); await h.ctx.loadProxies();
  assert.match(h.ctx.proxyRouteHTML({ assigned: true, slot_id: 'slot-1', route: { state: 'disabled' } }), /代理停用/);
  assert.doesNotMatch(h.ctx.proxyRouteHTML({ assigned: true, slot_id: 'slot-1', route: { state: 'disabled' } }), /账号禁用|账号失效/);
  const slot = fixture().slots[0]; slot.probe.generation = 2; slot.probe.ip = '<script>';
  assert.match(h.ctx.proxyProbeHTML(slot), /&lt;script&gt;/); assert.match(h.ctx.proxyProbeHTML(slot), /代际已变/); assert.match(h.ctx.proxyProbeHTML(slot), /12 ms/);
});

test('OAuth starts with selected server route, pending polls are single-flight, terminal stops and cancel releases', async () => {
  const h = harness(); h.el('addProxySlot').value = 'slot-1'; h.el('btnStartLogin').disabled = false;
  let resolvePoll; let polls = 0;
  h.api(async (route, opts) => {
    h.calls.push({ route, body: opts?.body ? JSON.parse(opts.body) : null });
    if (route === 'login/start') return { state: 'state-1', url: 'https://official.example/auth' };
    if (route.startsWith('login/poll')) { polls++; return new Promise(resolve => { resolvePoll = resolve; }); }
    return {};
  });
  await h.ctx.startAddLogin(); assert.deepEqual(h.calls[0].body, { realm: 'global', proxy_slot_id: 'slot-1' });
  const first = h.ctx.pollLogin(); await h.ctx.pollLogin(); assert.equal(polls, 1);
  resolvePoll({ done: false }); await first; assert.equal(h.eval('loginState'), 'state-1'); assert.ok(h.eval('loginTimer'));
  const terminal = h.ctx.pollLogin(); resolvePoll({ error: 'oauth_proxy_changed', code: 'oauth_proxy_changed' }); await terminal;
  assert.equal(h.eval('loginState'), null); assert.equal(h.eval('loginTimer'), null); assert.ok(h.calls.some(c => c.route === 'login/cancel'));
  assert.match(h.el('addErr').textContent, /代理槽已变化/);
});

test('OAuth late start after closing is canceled', async () => {
  const h = harness(); h.el('addProxySlot').value = 'slot-1';
  let startResolve; h.api(async (route, opts) => { h.calls.push({ route, body: opts?.body ? JSON.parse(opts.body) : null }); if (route === 'login/start') return new Promise(r => { startResolve = r; }); return {}; });
  const promise = h.ctx.startAddLogin(); h.ctx.closeAdd(); startResolve({ state: 'late-state', url: 'https://official.example/' }); await promise;
  assert.ok(h.calls.some(c => c.route === 'login/cancel' && c.body.state === 'late-state')); assert.equal(h.eval('loginState'), null);
});

test('OAuth pending and temporary wait retain one state, respect safe delay, and can complete', async () => {
  const h = harness(); h.el('addProxySlot').value = 'slot-1';
  let response = { done: false, message: 'waiting_for_login', stage: 'token', upstream_code: 11217, retry_after: 3 };
  h.api(async (route, opts) => {
    h.calls.push({ route, body: opts?.body ? JSON.parse(opts.body) : null });
    if (route === 'login/start') return { state: 'same-state', url: 'https://official.example/' };
    if (route.startsWith('login/poll')) return response;
    if (route === 'proxies') return fixture();
    return {};
  });
  await h.ctx.startAddLogin(); await h.ctx.pollLogin();
  assert.equal(h.eval('loginState'), 'same-state');
  assert.match(h.el('addPoll').textContent, /等待你在官方页面完成授权/);
  assert.equal(h.el('addErr').hidden, true);
  response = { done: false, message: 'upstream_retry_wait', retry_after: 17 };
  await h.ctx.pollLogin();
  assert.equal(h.eval('loginState'), 'same-state');
  assert.equal(h.timers.get(h.eval('loginTimer')).delay, 17000);
  assert.match(h.el('addPoll').textContent, /保留当前授权会话.*17 秒后重试/);
  assert.equal(h.calls.some(c => c.route === 'login/cancel'), false);
  response = { done: true, uid: 'alice' };
  await h.ctx.pollLogin();
  assert.equal(h.eval('loginState'), null);
  assert.equal(h.el('addDone').hidden, false);
  assert.equal(h.eval('loginTimer'), null);
});

test('OAuth terminal diagnostics are allowlisted, stop polling and allow restart without closing', async () => {
  const h = harness(); h.el('addProxySlot').value = 'slot-1';
  h.api(async (route, opts) => {
    h.calls.push({ route, body: opts?.body ? JSON.parse(opts.body) : null });
    if (route === 'login/start') return { state: 'terminal-state', url: 'https://official.example/' };
    if (route.startsWith('login/poll')) {
      const e = new Error('raw upstream message must not appear');
      e.code = 'oauth_upstream_failed';
      e.detail = { stage: 'token', category: 'business', upstream_status: 200, upstream_code: 999, body: 'secret-body', url: 'private-url', state: 'private-state' };
      throw e;
    }
    return {};
  });
  await h.ctx.startAddLogin(); await h.ctx.pollLogin();
  assert.equal(h.eval('loginState'), null);
  assert.equal(h.eval('loginTimer'), null);
  assert.match(h.el('addErr').textContent, /等待授权.*上游拒绝授权.*HTTP 200.*业务码 999/);
  assert.doesNotMatch(h.el('addErr').textContent, /raw upstream|secret-body|private-url|private-state|关闭后重新添加/);
  assert.equal(h.el('btnStartLogin').disabled, false);
  assert.equal(h.el('btnStartLogin').hidden, false);
  assert.equal(h.el('addPick').hidden, false);
  assert.ok(h.calls.some(c => c.route === 'login/cancel' && c.body.state === 'terminal-state'));
  const before = h.calls.length;
  await h.ctx.pollLogin();
  assert.equal(h.calls.length, before);
});

test('OAuth pending retry delay is bounded and closing releases the retained state', async () => {
  const h = harness(); h.el('addProxySlot').value = 'slot-1';
  h.api(async (route, opts) => {
    h.calls.push({ route, body: opts?.body ? JSON.parse(opts.body) : null });
    if (route === 'login/start') return { state: 'retry-state', url: 'https://official.example/' };
    if (route.startsWith('login/poll')) return { done: false, message: 'upstream_retry_wait', retry_after: 999999 };
    return {};
  });
  await h.ctx.startAddLogin(); await h.ctx.pollLogin();
  assert.equal(h.timers.get(h.eval('loginTimer')).delay, 60000);
  h.ctx.closeAdd(); await Promise.resolve();
  assert.equal(h.eval('loginState'), null); assert.equal(h.eval('loginTimer'), null);
  assert.ok(h.calls.some(c => c.route === 'login/cancel' && c.body.state === 'retry-state'));
});

test('OAuth existing binding requires explicit rebind confirmation then poll query, done is applied once', async () => {
  const h = harness(); h.el('addProxySlot').value = 'slot-1'; let count = 0;
  h.api(async (route, opts) => {
    h.calls.push({ route, body: opts?.body ? JSON.parse(opts.body) : null });
    if (route === 'login/start') return { state: 'existing', url: 'https://official.example/' };
    if (route === 'proxies') return fixture();
    if (route.startsWith('login/poll')) { count++; if (count === 1) { const e = new Error('oauth_rebind_required'); e.code = 'oauth_rebind_required'; e.status = 409; throw e; } return { done: true, uid: 'alice' }; }
    return {};
  });
  await h.ctx.startAddLogin(); await h.ctx.pollLogin(); assert.equal(h.eval('loginRebind'), true); assert.match(h.confirms[0], /改绑/);
  await h.ctx.pollLogin(); await h.ctx.pollLogin(); assert.equal(count, 2);
  assert.ok(h.calls.some(c => c.route.includes('confirm_rebind=true'))); assert.equal(h.eval('loginState'), null);
});

test('write errors retain dirty input and frozen revision without retrying or direct fallback', async () => {
  const h = harness(); await h.ctx.loadProxies(); h.ctx.openProxyEditor('slot-1'); h.form.elements.name.value = 'retain'; h.form.listeners.input();
  let requests = 0; h.api(async () => { requests++; const e = new Error('revision_conflict'); e.code = 'revision_conflict'; e.status = 409; throw e; });
  await h.ctx.saveProxyEditor({ preventDefault() {} });
  assert.equal(requests, 1); assert.equal(h.form.elements.name.value, 'retain'); assert.equal(h.eval('proxyEditor.revision'), 7); assert.match(h.el('proxyEditorError').textContent, /输入仍保留/);
});

test('declining direct or existing-account rebind sends no confirming write', async () => {
  const h = harness(); await h.ctx.loadProxies();
  const select = h.el('alice-select'); select.dataset.proxyUid = 'alice'; select.value = ''; h.selects.push(select);
  h.ctx.confirm = () => false;
  await h.ctx.saveProxyBinding('alice');
  assert.equal(h.calls.some(c => c.method === 'PUT'), false);
  h.el('addProxySlot').value = '';
  await h.ctx.startAddLogin();
  assert.equal(h.calls.some(c => c.route === 'login/start'), false);
});

test('successful batch confirms exact preview, preserves explicit direct and existing bindings', async () => {
  const h = harness(); await h.ctx.loadProxies();
  h.api(async (route, opts) => {
    const body = opts?.body ? JSON.parse(opts.body) : null; h.calls.push({ route, body });
    if (route === 'proxies') return fixture();
    return body.preview ? { revision: 7, assignments: { bob: 'slot-1' }, skipped: { alice: 'already_assigned' } } : { ok: true, revision: 8 };
  });
  await h.ctx.previewProxyBatch(); await h.ctx.confirmProxyBatch();
  const request = h.calls.find(c => c.body?.preview === false);
  assert.deepEqual(request.body.assignments, { bob: 'slot-1' });
  assert.equal(h.eval('proxyBatch'), null); assert.match(h.el('proxyBatchPreview').textContent, /已提交/);
});

test('disabled slot can be enabled, and canceled OAuth releases exactly the current state', async () => {
  const h = harness(); const data = fixture(); data.slots[0].enabled = false; h.setData(data); await h.ctx.loadProxies();
  await h.ctx.proxySlotAction('toggle', 'slot-1');
  assert.equal(h.calls.find(c => c.method === 'PATCH').body.enabled, true);
  h.eval("loginState = 'cancel-me'");
  h.ctx.closeAdd(); await Promise.resolve();
  assert.deepEqual(h.calls.find(c => c.route === 'login/cancel').body, { state: 'cancel-me' });
});

test('switching to import cancels a late OAuth start before exposing its link', async () => {
  const h = harness(); h.el('addProxySlot').value = 'slot-1';
  let resolveStart;
  h.api(async (route, opts) => {
    h.calls.push({ route, body: opts?.body ? JSON.parse(opts.body) : null });
    if (route === 'login/start') return new Promise(resolve => { resolveStart = resolve; });
    return {};
  });
  const start = h.ctx.startAddLogin(); h.ctx.switchAddTab('import');
  resolveStart({ state: 'tab-late', url: 'https://official.example/' }); await start;
  assert.equal(h.eval('loginState'), null);
  assert.ok(h.calls.some(c => c.route === 'login/cancel' && c.body.state === 'tab-late'));
});

test('speed tier labels both direct states as high without merging their binding controls', async () => {
  const h = harness(); await h.ctx.loadProxies();
  assert.match(h.ctx.accountRouteHTML('bob'), /未绑定 · 默认直连 · 高速/);
  assert.match(h.el('proxyBindings').innerHTML, /value="__unassigned" selected>未绑定 · 默认直连 · 高速/);
  const d = fixture(); d.accounts.bob.assigned = true; d.revision++; h.setData(d);
  await h.ctx.loadProxies();
  assert.match(h.ctx.accountRouteHTML('bob'), /显式直连 · 高速/);
  assert.match(h.el('proxyBindings').innerHTML, /value="" selected>显式直连 · 高速/);
});

test('speed tier shows legacy, saves high and displays it on bound accounts', async () => {
  const h = harness(); await h.ctx.loadProxies();
  assert.match(h.ctx.accountRouteHTML('alice'), /未标记（按低速）/);
  h.ctx.openProxyEditor('slot-1'); assert.equal(h.form.elements.speed_tier.value, 'low');
  h.form.elements.speed_tier.value = 'high';
  const d = fixture(); d.slots[0].speed_tier = 'high'; h.setData(d);
  await h.ctx.saveProxyEditor({ preventDefault() {} });
  assert.equal(h.calls.find(c => c.method === 'PATCH').body.speed_tier, 'high');
  assert.match(h.ctx.accountRouteHTML('alice'), /高速/);
  h.ctx.openProxyEditor('slot-1'); assert.equal(h.form.elements.speed_tier.value, 'high');
});

// ── T04 代理池质量视图：概览 / 选择 / 批量 / 抽屉 / 设置 / 元数据 / CSV ──
function qReport(over) {
  const now = new Date().toISOString();
  return Object.assign({
    report_id: 'r1', slot_id: 'slot-1', generation: 3, job_id: 'j1', run_seq: 1, mode: 'standard', node_id: 'hk',
    profile_version: 'demo-v1', method_version: 'v1', started_at: now, finished_at: now,
    state: 'completed', verdict: 'all_passed', planned: 5, attempted: 5, success: 5, skipped: 0,
    latency_ms: { median: 86, mad: 6, min: 79, mean: 86.6, max: 94 },
    download: { state: 'ok', bytes: 2097152, elapsed_ms: 500, mbps: 33.55, ip: '203.0.113.11' },
    exits: [{ ip: '203.0.113.11', country_code: 'HK', city: '香港', count: 5, asn: 64496, organization: 'Example' }],
    quality: { score: 96, grade: 'A', parts: { success: 40, latency: 25, stability: 13, speed: 18 }, cap: null, missing: [] },
    warnings: [],
  }, over || {});
}
function qOverview(over) {
  const now = new Date().toISOString();
  return Object.assign({
    capabilities: { enabled: true, deep: true, download: true, geo: true },
    profile_version: 'demo-v1',
    nodes: [{ id: 'hk', region: '香港' }],
    budget: { remaining_bytes: 524288000, remaining_echoes: 5000 },
    settings_revision: 1,
    metadata_revision: 2,
    active_jobs: [], alerts: [], groups: [{ ip: '203.0.113.11', ids: ['slot-1'] }],
    slot_summaries: { 'slot-1': { generation: 3, latest: qReport(), business: { success: 4, total: 5, incomplete: false, canceled: 0, unknown: 0 }, metadata: { group: 'Asia', tags: ['demo'], expires_at: '', fixed_ips: [] } } },
    as_of: now,
  }, over || {});
}

test('quality overview renders four metrics, business rate and metadata from the current report', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  h.ctx.renderQualityAll();
  const sum = h.el('pqSummary').innerHTML;
  assert.match(sum, /已启用/);
  assert.match(sum, /全部成功/);
  assert.match(sum, /独立出口/);
  assert.match(sum, /已观测/);
  const html = h.el('proxySlots').innerHTML;
  assert.match(html, /86/);
  assert.match(html, /33\.55/);
  assert.match(html, /5\/5/);
  assert.match(html, /96/);
  assert.match(html, /业务 4\/5/);
  assert.match(html, /Asia/);
  assert.match(html, /全部成功/);
});

test('slot status separates disabled, untested, stale generation and source errors', () => {
  const h = harness();
  const slot = fixture().slots[0];
  const now = Date.now();
  const fresh = () => new Date(now).toISOString();
  assert.equal(h.ctx.pqSlotStatus(slot, { latest: { generation: 3, verdict: 'all_passed', finished_at: fresh() } }, now), 'all_passed');
  assert.equal(h.ctx.pqSlotStatus(Object.assign({}, slot, { enabled: false }), { latest: { generation: 3, verdict: 'all_passed', finished_at: fresh() } }, now), 'disabled');
  assert.equal(h.ctx.pqSlotStatus(slot, { latest: null }, now), 'untested');
  assert.equal(h.ctx.pqSlotStatus(slot, { latest: { generation: 2, verdict: 'all_passed', finished_at: fresh() } }, now), 'stale');
  assert.equal(h.ctx.pqSlotStatus(slot, { latest: { generation: 3, verdict: 'all_passed', finished_at: new Date(now - 16 * 60 * 1000).toISOString() } }, now), 'stale');
  assert.equal(h.ctx.pqSlotStatus(slot, { latest: { generation: 3, verdict: 'source_error', finished_at: fresh() } }, now), 'source_error');
  assert.equal(h.ctx.pqSlotStatus(slot, { latest: { generation: 3, verdict: 'partial', finished_at: fresh() } }, now), 'partial');
});

test('table and card views render the same four metrics from one summary', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  const html = h.el('proxySlots').innerHTML;
  assert.match(html, /pq-table-wrap/);
  assert.match(html, /pq-cards/);
  const card = html.slice(html.indexOf('pq-cards'));
  for (const v of ['86', '33.55', '5/5', '203.0.113.11', '全部成功']) assert.ok(card.includes(v), v);
  h.eval("qualityLayout = 'card'");
  h.ctx.renderProxySlots();
  assert.ok(h.el('proxySlots').className.includes('pq-layout-card'));
  h.eval("qualityLayout = 'auto'");
});

test('selection summary is a frozen set and submits exact targets with profile version and operation id', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  h.ctx.pqToggleSelect('slot-1', true);
  assert.match(h.el('pqSelNote').textContent, /已选 1 条/);
  assert.match(h.el('pqBudgetNote').textContent, /2 MiB/);
  h.api(async (route, opts) => {
    h.calls.push({ route, method: opts?.method || 'GET', body: opts?.body ? JSON.parse(opts.body) : null });
    if (route === 'proxy-quality/jobs') return { job_id: 'job-1', state: 'queued', total: 1, cursor: 0 };
    if (route === 'proxy-quality/overview') return qOverview();
    if (route === 'proxies') return fixture();
    return {};
  });
  await h.ctx.pqStartBatch('standard');
  const job = h.calls.find(c => c.route === 'proxy-quality/jobs');
  assert.ok(job);
  assert.equal(job.body.mode, 'standard');
  assert.equal(job.body.profile_version, 'demo-v1');
  assert.deepEqual(job.body.targets, [{ id: 'slot-1', generation: 3 }]);
  assert.equal(job.body.download, true);
  assert.match(job.body.operation_id, /^panel-/);
  assert.equal(h.eval('qualityJob.job_id'), 'job-1');
  assert.equal(h.eval('qualityJob.state'), 'queued');
});

test('deep mode and over-100MiB plans ask for one aggregate confirmation and decline sends nothing', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  h.ctx.pqToggleSelect('slot-1', true);
  h.api(async (route, opts) => { h.calls.push({ route, method: opts?.method, body: opts?.body ? JSON.parse(opts.body) : null }); if (route === 'proxy-quality/jobs') return { job_id: 'job-x', state: 'queued', total: 1 }; return {}; });
  h.ctx.confirm = m => { h.confirms.push(m); return false; };
  await h.ctx.pqStartBatch('deep');
  assert.equal(h.calls.some(c => c.route === 'proxy-quality/jobs'), false);
  assert.match(h.confirms[0], /深度检测/);
  h.ctx.confirm = m => { h.confirms.push(m); return true; };
  await h.ctx.pqStartBatch('deep');
  assert.equal(h.calls.some(c => c.route === 'proxy-quality/jobs'), true);
  assert.equal(h.eval('qualityJob.job_id'), 'job-x');
});

test('job polling merges cursor deltas by item id and stops at a terminal state', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  h.eval('qualityJob = ' + JSON.stringify({ job_id: 'j1', state: 'running', mode: 'standard', total: 2, completed: 0, failed: 0, skipped: 0, canceled: 0, running: 1, queued: 1, cursor: 5, items: [] }));
  let step = 0;
  h.api(async (route, opts) => {
    h.calls.push({ route, method: opts?.method || 'GET' });
    if (route.indexOf('proxy-quality/jobs/j1') === 0) {
      step++;
      return step === 1
        ? { state: 'running', completed: 1, cursor: 9, items: [{ id: 'slot-1', generation: 3, state: 'completed', report_id: 'r1' }] }
        : { state: 'completed', completed: 2, failed: 0, cursor: 10, items: [{ id: 'slot-1', generation: 3, state: 'completed' }, { id: 'slot-2', generation: 3, state: 'completed' }] };
    }
    if (route === 'proxy-quality/overview') return qOverview();
    if (route === 'proxies') return fixture();
    return {};
  });
  await h.ctx.pqPollJob();
  assert.equal(h.eval('qualityJob.completed'), 1);
  assert.equal(h.eval('qualityJob.items.length'), 1);
  assert.equal(h.eval('qualityJob.cursor'), 9);
  assert.ok(h.calls.some(c => c.route === 'proxy-quality/jobs/j1?after=5'));
  await h.ctx.pqPollJob();
  assert.equal(h.eval('qualityJob.state'), 'completed');
  assert.equal(h.eval('qualityJob.completed'), 2);
  assert.equal(h.eval('qualityJob.items.length'), 2);
});

test('active job in overview is adopted after reload and cancel posts the job id', async () => {
  const h = harness();
  const q = qOverview({ active_jobs: [{ job_id: 'j9', state: 'running', mode: 'standard', total: 3, completed: 1, running: 1, queued: 1, cursor: 12, items: [] }] });
  h.eval('qualityData = ' + JSON.stringify(q));
  await h.ctx.loadProxies(true);
  h.ctx.pqAdoptActiveJob();
  assert.equal(h.eval('qualityJob.job_id'), 'j9');
  assert.equal(h.eval('qualityJob.cursor'), 12);
  h.api(async (route, opts) => { h.calls.push({ route, method: opts?.method, body: opts?.body }); if (route.indexOf('/cancel') > 0) return { state: 'canceling' }; return {}; });
  await h.ctx.pqCancelJob();
  assert.ok(h.calls.some(c => c.route === 'proxy-quality/jobs/j9/cancel' && c.method === 'POST'));
  assert.equal(h.eval('qualityJob.state'), 'canceling');
});

test('empty slot list and empty filter render dedicated empty states without throwing', async () => {
  const h = harness();
  const d = fixture(); d.slots = []; h.setData(d);
  await h.ctx.loadProxies(true);
  assert.match(h.el('proxySlots').innerHTML, /暂无代理槽/);
  h.setData(fixture());
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  h.eval("qualityFilter.q = 'zzz-no-match'");
  h.ctx.renderProxySlots();
  assert.match(h.el('proxySlots').innerHTML, /当前筛选没有匹配/);
  assert.match(h.el('pqSummary').innerHTML, /筛选 <b>0<\/b>/);
  h.eval("qualityFilter.q = ''");
});

test('drawer opens with overview metrics, switches tabs and loads report detail with peer reports', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  h.api(async (route, opts) => {
    h.calls.push({ route, method: opts?.method || 'GET' });
    if (route.indexOf('proxy-quality/reports/') === 0) return Object.assign(qReport({ samples: [{ index: 0, stage: 'echo', code: '', http_status: 200, elapsed_ms: 42, ip: '203.0.113.11', ok: true }], peer_reports: [qReport({ report_id: 'rp', node_id: 'jp', success: 4 })] }));
    if (route.indexOf('proxy-quality/slots/') === 0) return { reports: [qReport(), qReport({ report_id: 'r2', latency_ms: { median: 426, mad: 93 } })], next_cursor: '' };
    if (route === 'proxies') return fixture();
    return {};
  });
  h.ctx.openProxyDrawer('slot-1');
  assert.match(h.el('pqDrawerBody').innerHTML, /核心指标/);
  assert.match(h.el('pqDrawerBody').innerHTML, /86/);
  await h.ctx.pqLoadReportDetail('r1');
  h.ctx.setQualityDrawerTab('samples');
  assert.match(h.el('pqDrawerBody').innerHTML, /逐样本明细/);
  assert.match(h.el('pqDrawerBody').innerHTML, /同轮辅节点/);
  h.ctx.setQualityDrawerTab('history');
  await h.ctx.pqLoadDrawerHistory();
  assert.match(h.el('pqDrawerBody').innerHTML, /报告对比|历史|24h/);
  h.ctx.setQualityDrawerTab('accounts');
  assert.match(h.el('pqDrawerBody').innerHTML, /alice|暂无账号/);
  h.ctx.closeProxyDrawer();
});

test('drawer Escape path restores focus and close clears drawer state', () => {
  const h = harness();
  let focused = false;
  h.ctx.document.activeElement = { focus() { focused = true; } };
  h.ctx.openProxyDrawer('slot-1');
  assert.ok(h.eval('qualityDrawer'));
  h.ctx.closeProxyDrawer();
  assert.equal(h.eval('qualityDrawer'), null);
  assert.equal(focused, true);
});

test('report compare shows latency, speed, success deltas and exit change', () => {
  const h = harness();
  const a = qReport();
  const b = qReport({ report_id: 'r2', latency_ms: { median: 426, mad: 93 }, download: { state: 'ok', mbps: 6.2, elapsed_ms: 900 }, success: 4, attempted: 5, quality: { score: 63, grade: 'D', parts: {}, missing: [] }, exits: [{ ip: '203.0.113.99', count: 4 }] });
  const html = h.ctx.pqCompareReportsHTML(a, b);
  assert.match(html, /86/);
  assert.match(html, /426/);
  assert.match(html, /340/);
  assert.match(html, /33\.55/);
  assert.match(html, /6\.20/);
  assert.match(html, /出口变化/);
  assert.match(html, /203\.0\.113\.99/);
  assert.match(html, /-20 个百分点/);
  assert.match(h.ctx.pqCompareReportsHTML(a, qReport({node_id:'peer'})), /请选择同代际/);
  const sparse = qReport({exits: [{ip: '203.0.113.99', count: 1}, {ip: '2001:db8::1', count: 4}]});
  assert.doesNotMatch(h.ctx.pqExitChangeText(a, sparse), /出口未变|→/);
  assert.match(h.ctx.pqExitChangeText(a, sparse), /IPv4 同族样本不足.*IPv6 同族样本不足/);
});

test('selected slot comparison uses current complete reports and ignores old generations, without sending jobs', async () => {
  const h = harness(), data = fixture(), q = qOverview();
  data.slots.push({...data.slots[0], id:'slot-2', name:'Exit B', transport_generation:4});
  q.slot_summaries['slot-2'] = {generation:3, latest:qReport({slot_id:'slot-2', latency_ms:{median:777}})};
  q.slot_summaries['slot-1'].last_attempt = qReport({run_seq:2, state:'canceled',verdict:'inconclusive', attempted:1});
  h.setData(data);
  h.eval('qualityData = ' + JSON.stringify(q) + '; qualitySelected = new Set(["slot-1","slot-2"])');
  await h.ctx.loadProxies(true);
  const html = h.ctx.pqSlotComparisonHTML();
  assert.match(html, /Exit A.*33\.55 Mbps.*Exit B.*暂无可比报告/);
  assert.doesNotMatch(html, /777/);
  assert.match(h.el('proxySlots').innerHTML, /最近尝试：已取消/);
  assert.equal(h.calls.filter(c=>c.route==='proxy-quality/jobs').length,0);
});

test('trend points use real times, never substitute zeros or mix quick checks with scored reports', () => {
  const h = harness();
  const older = qReport({finished_at:new Date(Date.now()-60000).toISOString(),download:{state:'timeout'}});
  const html = h.ctx.pqTrendHTML([qReport(), qReport({mode:'quick'}), qReport({node_id:'other'}), older]);
  assert.match(html, /2 份完整报告/);
  assert.equal((html.match(/<circle /g) || []).length, 4);
  assert.doesNotMatch(html, /下载 Mbps|NaN|Infinity/);
});

test('history cursor appends older reports and preserves comparison selection', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  h.eval("qualityDrawer = {slotId:'slot-1',tab:'history',historyWindow:'7d',history:null,compare:[]}");
  h.api(async route => route.includes('cursor=abc%2B1') ?
    {reports: [qReport({report_id:'r2'})], next_cursor:''} : {reports:[qReport()], next_cursor:'abc+1'});
  await h.ctx.pqLoadDrawerHistory();
  assert.match(h.el('pqDrawerBody').innerHTML, /加载更多报告/);
  h.eval("qualityDrawer.compare = ['r1']");
  await h.ctx.pqLoadDrawerHistory(true);
  assert.equal(h.eval("qualityDrawer.history.map(r=>r.report_id).join(',')"), 'r1,r2');
  assert.equal(h.eval('qualityDrawer.compare[0]'), 'r1');
  assert.doesNotMatch(h.el('pqDrawerBody').innerHTML, /加载更多报告/);
});

test('settings load, dirty guard, and PUT omits revision but sends expected_revision and operation_id', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  const settings = { revision: 4, enabled: false, interval_minutes: 30, targets: ['slot-1'], daily_standard: true, daily_hour_utc: 3, daily_mib: 500, primary_node: 'hk', download: true };
  h.api(async (route, opts) => {
    h.calls.push({ route, method: opts?.method || 'GET', body: opts?.body ? JSON.parse(opts.body) : null });
    if (route === 'proxy-quality/settings' && (opts?.method || 'GET') === 'GET') return settings;
    if (route === 'proxy-quality/settings' && opts?.method === 'PUT') return { revision: 5 };
    if (route === 'proxy-quality/overview') return qOverview();
    if (route === 'proxies') return fixture();
    return {};
  });
  await h.ctx.loadQualitySettings();
  assert.equal(h.el('pqSetEnabled').checked, false);
  assert.equal(h.el('pqSetInterval').value, 30);
  assert.equal(h.el('pqSetPrimaryNode').value, 'hk');
  h.el('pqSetEnabled').checked = true;
  h.el('pqSetInterval').value = '15';
  await h.ctx.pqSaveSettings();
  const put = h.calls.find(c => c.method === 'PUT' && c.route === 'proxy-quality/settings');
  assert.ok(put);
  assert.equal('revision' in put.body, false);
  assert.equal(put.body.expected_revision, 4);
  assert.ok(put.body.operation_id);
  assert.equal(put.body.interval_minutes, 15);
  assert.deepEqual(put.body.targets, ['slot-1']);
  assert.equal(put.body.enabled, true);
});

test('settings validation blocks enabled with no targets and keeps inputs after conflict', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  const settings = { revision: 4, enabled: false, interval_minutes: 30, targets: [], daily_standard: false, daily_hour_utc: 0, daily_mib: 500, primary_node: 'hk', download: true };
  h.api(async (route, opts) => {
    h.calls.push({ route, method: opts?.method || 'GET', body: opts?.body ? JSON.parse(opts.body) : null });
    if (route === 'proxy-quality/settings' && (opts?.method || 'GET') === 'GET') return settings;
    if (route === 'proxy-quality/settings' && opts?.method === 'PUT') { const e = new Error('conflict'); e.code = 'quality_conflict'; e.status = 409; throw e; }
    return {};
  });
  await h.ctx.loadQualitySettings();
  h.el('pqSetEnabled').checked = true;
  await h.ctx.pqSaveSettings();
  assert.equal(h.calls.some(c => c.method === 'PUT'), false);
  assert.match(h.el('pqSetError').textContent, /至少一个槽/);
  h.ctx.pqToggleSettingTarget('slot-1', true);
  await h.ctx.pqSaveSettings();
  assert.equal(h.el('pqSetEnabled').checked, true);
  assert.match(h.el('pqSetError').textContent, /输入仍保留|版本|冲突/);
});

test('metadata preview uses overview.metadata_revision and confirm reuses preview_id', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  h.api(async (route, opts) => {
    h.calls.push({ route, method: opts?.method || 'GET', body: opts?.body ? JSON.parse(opts.body) : null });
    if (route === 'proxy-quality/metadata') return { preview_id: 'pv-1', revision: 3, rows: [{ id: 'slot-1' }] };
    if (route === 'proxy-quality/overview') return qOverview();
    return {};
  });
  h.el('pqMetaGroup').value = 'Asia2';
  h.el('pqMetaTags').value = 'a|b';
  h.el('pqMetaExpires').value = '2027-01-01T00:00:00Z';
  h.el('pqMetaFixed').value = '203.0.113.11';
  await h.ctx.pqPreviewSlotMeta('slot-1');
  const pv = h.calls.find(c => c.route === 'proxy-quality/metadata');
  assert.equal(pv.body.preview, true);
  assert.equal(pv.body.expected_revision, 2);
  assert.deepEqual(pv.body.rows[0].tags, ['a', 'b']);
  await h.ctx.pqConfirmSlotMeta();
  const conf = h.calls.filter(c => c.route === 'proxy-quality/metadata')[1];
  assert.equal(conf.body.preview, false);
  assert.equal(conf.body.preview_id, 'pv-1');
  assert.equal(conf.body.expected_revision, 2);
});

test('metadata CSV import rejects duplicate and unknown ids and drives the same preview/confirm flow', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  const bad = h.ctx.pqParseMetaCSV('id,group,tags,expires_at\nslot-1,Asia,a|b,\nslot-1,Asia,a,,1.2.3.4\nghost,Asia,a,,1.2.3.4');
  assert.match(bad.errors.join(' '), /重复/);
  assert.match(bad.errors.join(' '), /未知槽 ID/);
  assert.equal(bad.rows.length, 1);
  const good = h.ctx.pqParseMetaCSV('id,group,tags,expires_at\nslot-1,Asia,a|b,2027-01-01T00:00:00Z');
  assert.equal(good.errors.length, 0);
  assert.deepEqual(JSON.parse(JSON.stringify(good.rows[0])), { id: 'slot-1', group: 'Asia', tags: ['a', 'b'], expires_at: '2027-01-01T00:00:00Z', fixed_ips: [] });
  h.api(async (route, opts) => { h.calls.push({ route, method: opts?.method || 'GET', body: opts?.body ? JSON.parse(opts.body) : null }); if (route === 'proxy-quality/metadata') return { preview_id: 'pv-import', revision: 3, rows: good.rows }; return {}; });
  h.el('pqMetaCsv').value = 'id,group,tags,expires_at\nslot-1,Asia,a|b,2027-01-01T00:00:00Z';
  await h.ctx.pqPreviewMetaImport();
  assert.equal(h.el('pqMetaImportConfirm').disabled, false);
  await h.ctx.pqConfirmMetaImport();
  assert.ok(h.calls.some(c => c.route === 'proxy-quality/metadata' && c.body.preview === false && c.body.preview_id === 'pv-import'));
});

test('bulk proxy management previews then confirms with preview_id and blocks confirm when blocked', async () => {
  const h = harness();
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  h.ctx.pqToggleSelect('slot-1', true);
  h.el('pqBulkAction').value = 'disable';
  let blocked = false;
  h.api(async (route, opts) => {
    h.calls.push({ route, method: opts?.method || 'GET', body: opts?.body ? JSON.parse(opts.body) : null });
    if (route === 'proxies/bulk') return blocked ? { preview_id: 'bp-1', revision: 7, affected: 1, bindings: 2, blocked: [{ id: 'slot-1', code: 'has_bindings' }] } : { preview_id: 'bp-1', revision: 7, affected: 1, bindings: 2, blocked: [] };
    if (route === 'proxy-quality/overview') return qOverview();
    if (route === 'proxies') return fixture();
    return {};
  });
  blocked = true;
  await h.ctx.pqBulkPreviewNow();
  assert.equal(h.el('pqBulkConfirmBtn').disabled, true);
  assert.match(h.el('pqBulkPreview').innerHTML, /阻塞/);
  blocked = false;
  await h.ctx.pqBulkPreviewNow();
  assert.equal(h.el('pqBulkConfirmBtn').disabled, false);
  await h.ctx.pqBulkConfirmNow();
  const confirm = h.calls.filter(c => c.route === 'proxies/bulk').pop();
  assert.equal(confirm.body.preview, false);
  assert.equal(confirm.body.preview_id, 'bp-1');
  assert.equal(confirm.body.action, 'disable');
  assert.deepEqual(confirm.body.ids, ['slot-1']);
  assert.equal(confirm.body.expected_revision, 7);
  assert.ok(confirm.body.operation_id);
});

test('CSV export escapes formulas, masks exit IPs by default and includes full IPs only when asked', async () => {
  const h = harness();
  const q = qOverview();
  q.slot_summaries['slot-1'].metadata.group = '=HYPERLINK("x")';
  h.eval('qualityData = ' + JSON.stringify(q));
  await h.ctx.loadProxies(true);
  const masked = h.ctx.pqExportCSV(false);
  assert.match(masked, /^slot_id,name,generation/);
  assert.match(masked, /203\.0\.113\.x/);
  assert.doesNotMatch(masked, /203\.0\.113\.11/);
  assert.ok(masked.indexOf("'=HYPERLINK") >= 0, 'formula prefixed');
  const full = h.ctx.pqExportCSV(true);
  assert.match(full, /203\.0\.113\.11/);
  assert.equal(h.ctx.pqCSVField('a,b'), '"a,b"');
  assert.equal(h.ctx.pqCSVField('say "hi"'), '"say ""hi"""');
});

test('quality disabled keeps legacy list and CRUD usable and explains missing capability', async () => {
  const h = harness();
  const q = qOverview({ capabilities: { enabled: false, deep: false, download: false, geo: false }, slot_summaries: {}, groups: [], alerts: [] });
  h.eval('qualityData = ' + JSON.stringify(q));
  await h.ctx.loadProxies(true);
  h.ctx.renderQualityAll();
  assert.equal(h.el('pqDisabled').hidden, false);
  assert.match(h.el('pqDisabled').textContent, /质量检测未启用/);
  assert.equal(h.el('pqRunBtn').disabled, true);
  assert.match(h.el('proxySlots').innerHTML, /Exit A/);
  await h.ctx.proxySlotAction('toggle', 'slot-1');
  assert.equal(h.calls.some(c => c.method === 'PATCH'), true);
});

test('quality overview 404 leaves the legacy proxy page working with an explanation', async () => {
  const h = harness();
  h.api(async (route, opts) => {
    h.calls.push({ route, method: opts?.method || 'GET' });
    if (route === 'proxy-quality/overview') { const e = new Error('not found'); e.status = 404; throw e; }
    if (route === 'proxies') return fixture();
    return {};
  });
  await h.ctx.loadProxies(true);
  const ok = await h.ctx.loadQuality(true);
  assert.equal(ok, false);
  assert.match(h.el('pqSummary').innerHTML, /未启用|不可用/);
  assert.match(h.el('proxySlots').innerHTML, /Exit A/);
});

test('alerts render with ack button and ack posts the alert id', async () => {
  const h = harness();
  const q = qOverview({ alerts: [{ id: 'a1', slot_id: 'slot-1', code: 'fault', at: new Date().toISOString(), acknowledged: false },
    { id: 'a2', slot_id: '', code: 'node_anomaly', at: new Date().toISOString(), acknowledged: false }] });
  h.eval('qualityData = ' + JSON.stringify(q));
  await h.ctx.loadProxies(true);
  h.ctx.renderQualityAlerts();
  assert.equal(h.el('pqAlertsBox').hidden, false);
  assert.match(h.el('pqAlerts').innerHTML, /data-pqack="a1"/);
  assert.match(h.el('pqAlerts').innerHTML, /连续多轮代理故障.*检测源异常.*检测节点/);
  assert.doesNotMatch(h.el('pqAlerts').innerHTML, /显式直连/);
  h.api(async (route, opts) => { h.calls.push({ route, method: opts?.method || 'GET' }); if (route.indexOf('alerts/a1/ack') > 0) return {}; if (route === 'proxy-quality/overview') return qOverview(); return {}; });
  await h.ctx.ackQualityAlert('a1');
  assert.ok(h.calls.some(c => c.route === 'proxy-quality/alerts/a1/ack' && c.method === 'POST'));
});

test('sorting keeps missing values last in both directions and ties break by slot id', () => {
  const h = harness();
  const rows = [
    { slot: { id: 'b' }, sm: { latest: { latency_ms: { median: 10 } } } },
    { slot: { id: 'a' }, sm: { latest: { latency_ms: { median: 10 } } } },
    { slot: { id: 'c' }, sm: { latest: null } },
    { slot: { id: 'd' }, sm: { latest: { latency_ms: { median: 2 } } } },
  ];
  const asc = h.ctx.pqSortRows(rows, 'latency', 1).map(r => r.slot.id);
  assert.deepEqual(asc, ['d', 'a', 'b', 'c']);
  const desc = h.ctx.pqSortRows(rows, 'latency', -1).map(r => r.slot.id);
  assert.deepEqual(desc, ['a', 'b', 'd', 'c']);
});

test('quality filter narrows rows without touching the selection set', async () => {
  const h = harness();
  const d = fixture();
  d.slots.push(Object.assign({}, d.slots[0], { id: 'slot-2', name: 'Exit B', transport_generation: 4 }));
  h.setData(d);
  h.eval('qualityData = ' + JSON.stringify(qOverview()));
  await h.ctx.loadProxies(true);
  h.ctx.pqToggleSelect('slot-1', true);
  h.eval("qualityFilter.q = 'Exit B'");
  h.ctx.renderProxySlots();
  assert.match(h.el('proxySlots').innerHTML, /Exit B/);
  assert.doesNotMatch(h.el('proxySlots').innerHTML, /Exit A/);
  assert.match(h.el('pqSelNote').textContent, /已选 1 条 · 含隐藏 1 条/);
  h.eval("qualityFilter.q = ''");
});

test('drawer shows quick sample, last attempt and shared-exit group separately from the scored report', async () => {
  const h = harness();
  const q = qOverview();
  q.slot_summaries['slot-1'].quick = qReport({ report_id: 'rq', mode: 'quick', latency_ms: { median: 55, mad: null } });
  q.slot_summaries['slot-1'].last_attempt = qReport({ report_id: 'ra', verdict: 'inconclusive' });
  q.groups = [{ ip: '203.0.113.11', ids: ['slot-1', 'slot-2'] }];
  h.eval('qualityData = ' + JSON.stringify(q));
  await h.ctx.loadProxies(true);
  h.ctx.openProxyDrawer('slot-1');
  const html = h.el('pqDrawerBody').innerHTML;
  assert.match(html, /快速抽检/);
  assert.match(html, /55/);
  assert.match(html, /共用出口/);
  assert.match(html, /slot-2/);
});
test('quality stable intent after uncertain response and guard against double click', async () => {
  const h=harness(); h.eval('qualityData = '+JSON.stringify(qOverview())); await h.ctx.loadProxies(true);
  const ids=[]; let reject;
  h.api(async(route,opts)=>{ ids.push(JSON.parse(opts.body).operation_id); if (ids.length === 1) return new Promise((_,bad)=>{reject=bad;}); return {job_id:'recovered',state:'queued'}; });
  const one=h.ctx.pqStartBatch('standard'); await h.ctx.pqStartBatch('standard');
  assert.equal(ids.length,1); reject(new Error('offline')); await one;
  await h.ctx.pqStartBatch('standard'); assert.equal(ids.length,2); assert.equal(ids[0],ids[1]);
});
test('quality page bounds preserve selected targets, full filtered budget and CSV scope',async()=>{
  const h=harness(); h.eval('qualityData = '+JSON.stringify(qOverview())); await h.ctx.loadProxies(true);
  h.eval(`proxyData.slots = Array.from({length:52},(_,i)=>({...proxyData.slots[0],id:'slot-'+(i+1),enabled:true}));renderProxySlots()`);
  assert.equal(h.ctx.pqSelectionIds().length,52);h.el('pqNext').onclick();h.ctx.pqSelectAllVisible(true);
  assert.equal(h.ctx.pqSelectionIds().length,25); assert.equal(h.ctx.pqSelectionIds()[0].slot.id,'slot-26');h.el('pqNext').onclick();
  assert.match(h.el('pqSelNote').textContent,/隐藏 25/);assert.equal(h.ctx.pqSelectionIds().length,25);
  assert.ok(h.ctx.pqParseMetaCSV('slot-1,a,b,,1.2.3.4').errors.length);
});

test('domestic measurements separate Baidu, exit lookup and manual Tencent download', async () => {
  const h = harness();
  const node_id = 'cn-baidu-v1';
  const data = qOverview({capabilities:{domestic:true,enabled:true,download:true,deep:false,geo:false},nodes:[{id:node_id,region:'国内 · 百度'}]});
  const sm = data.slot_summaries['slot-1'];
  sm.latest = null;
  sm.quick = qReport({node_id, run_seq:3, mode:'quick', download:{state:'disabled'}, quality:{}, exits:[{ip:'203.0.113.11',location_hint:'中国 浙江',source:'IPIP',count:1}]});
  const picker = h.el('pqMode');
  picker.options = ['quick','standard','deep'].map(value=>({value}));
  h.eval('qualityData = ' + JSON.stringify(data));
  await h.ctx.loadProxies(true);
  assert.equal(picker.value,'quick');
  assert.equal(picker.options[2].disabled,true);
  assert.match(h.el('pqBudgetNote').textContent,/百度 5 次，IPIP 查出口 1 次/);
  assert.doesNotMatch(h.el('pqBudgetNote').textContent,/腾讯云/);
  assert.match(h.el('proxySlots').innerHTML,/中国 浙江/);
  picker.value='standard'; h.ctx.renderQualitySelection();
  assert.match(h.el('pqBudgetNote').textContent,/腾讯云下载 2 MiB/);
  h.ctx.openProxyDrawer('slot-1');
  assert.match(h.el('pqDrawerBody').innerHTML,/不能证明百度或腾讯云/);
  assert.doesNotMatch(h.el('pqDrawerBody').innerHTML,/data-pqact="use-exits"/);
  sm.latest=qReport({node_id,run_seq:1});
  assert.match(h.ctx.pqLastAttemptTag(sm),/快速.*主列为完整检测/);
  h.eval("qualitySettings = {interval_minutes:30,daily_standard:true,targets:['slot-1'],daily_mib:30}; pqFillSettings()");
  assert.equal(h.el('pqSetDailyStandard').disabled,true);
  assert.equal(Number(h.el('pqSetInterval').value),60);
  assert.match(h.el('pqSetEstimate').textContent,/144 次轻量请求、0 MiB/);
});
