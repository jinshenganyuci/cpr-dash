// Run only on a disposable Dash instance connected to tests/fake_cpr.py.
// DASH_URL, DASH_PASSWORD, ARTIFACT_DIR are required. DASH_EMPTY_URL is optional.
'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs/promises');
const path = require('node:path');
const { chromium } = require('playwright-core');

const { DASH_URL, DASH_PASSWORD, DASH_EMPTY_URL, ARTIFACT_DIR, CHROMIUM_PATH } = process.env;
const errors = [];
const sizes = [320, 375, 390, 430, 768, 1024, 1280, 1440];
const desktop = '#accounts-tbody [data-account]';
const mobile = '#accounts-mobile [data-account]';
const longEmail = 'operations+' + 'a'.repeat(48) + '@' + 'b'.repeat(43) + '.example';
const view = width => ({ width, height: width < 768 ? 844 : 960 });

async function newPage(browser, url, width, touch = false) {
  const origin = new URL(url).origin;
  const context = await browser.newContext({
    baseURL: origin, viewport: view(width), isMobile: touch, hasTouch: touch,
    locale: 'zh-CN', timezoneId: 'Asia/Shanghai', colorScheme: 'light',
    serviceWorkers: 'block',
  });
  context.setDefaultTimeout(10000);
  await context.route('**/*', route => {
    const target = new URL(route.request().url());
    if (target.origin === origin || ['blob:', 'data:'].includes(target.protocol)) return route.continue();
    // Do not send requests off-site, even when checking for third-party assets.
    errors.push('Unexpected external request: ' + target.protocol);
    return route.abort();
  });
  const page = await context.newPage();
  page.on('pageerror', err => errors.push('Page exception: ' + err.name));
  page.on('console', msg => {
    if (msg.type() === 'error') errors.push('Console error: ' + msg.text().slice(0, 150));
  });
  return page;
}

async function settle(page) {
  await page.evaluate(async () => {
    await document.fonts.ready;
    await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
    const transitions = document.getAnimations().filter(a =>
      a.playState === 'running' && a.effect.getComputedTiming().endTime < 2000);
    await Promise.allSettled(transitions.map(a => a.finished));
  });
}

async function capture(page, file, options = {}) {
  await settle(page);
  await page.screenshot({
    path: path.join(ARTIFACT_DIR, file), fullPage: true, animations: 'disabled',
    caret: 'hide', ...options,
  });
}

async function data(page, route = '/api/dashboard') {
  const r = await page.request.get(route);
  assert.equal(r.status(), 200, route);
  return r.json();
}

async function openPublic(page, selector, count) {
  await page.goto('/');
  await page.locator(selector).nth(count - 1).waitFor();
  await page.locator('#kpi-grid > *').nth(4).waitFor();
  await settle(page);
}

async function checkLayout(page, width) {
  const small = width < 768;
  await page.setViewportSize(view(width));
  await page.waitForFunction(n => document.querySelectorAll('#timeline-bars .tl-bar').length === n,
    small ? 24 : 96);
  await settle(page);
  const report = await page.evaluate(({ small, desktop, mobile }) => {
    const list = sel => [...document.querySelectorAll(sel)];
    const box = el => el.getBoundingClientRect();
    const frame = document.documentElement.clientWidth;
    const cards = list(small ? mobile : desktop);
    const bars = list('#timeline-bars .tl-bar');
    const sections = list('header, #view-public > section, #kpi-grid > *, #timeline-bars, #search-input, #sort-select, #theme-toggle-btn, #chart-seg');
    // Desktop has a deliberately scrollable inner table at tablet widths.
    if (small || frame >= 1280) sections.push(...cards);
    return {
      frame, scroll: Math.max(document.documentElement.scrollWidth, document.body.scrollWidth),
      outside: sections.filter(n => box(n).right > frame + 1 || box(n).left < -1)
        .map(n => n.id || n.tagName),
      kpis: list('#kpi-grid > *').length,
      columns: getComputedStyle(document.querySelector('#kpi-grid')).gridTemplateColumns.split(' ').length,
      bars: bars.length,
      minBar: Math.min(...bars.map(b => box(b).width)),
      radii: bars.every(b => parseFloat(getComputedStyle(b).borderTopLeftRadius) > 0),
      cards: cards.length,
      separated: cards.every((card, i) => parseFloat(getComputedStyle(card).borderTopLeftRadius) >= 10 &&
        box(card).height > 0 && (!i || box(card).top - box(cards[i-1]).bottom >= 4)),
      hiddenAlternate: !list(small ? desktop : mobile).some(el => box(el).height > 0),
    };
  }, { small, desktop, mobile });
  console.log('Layout', width, JSON.stringify(report));
  assert.equal(report.frame, width);
  assert.ok(report.scroll <= width + 1, 'Horizontal page overflow ' + width);
  assert.deepEqual(report.outside, [], 'Cards or controls outside viewport at ' + width);
  assert.equal(report.kpis, 5);
  assert.equal(report.columns, width < 1024 ? 2 : width < 1280 ? 3 : 5);
  assert.ok(report.radii && report.minBar >= (small ? 6 : 2), 'Timeline geometry ' + width);
  assert.ok(report.cards >= 2 && report.separated && report.hiddenAlternate, 'Card layout ' + width);
}

async function charts(page) {
  const bar = page.locator('#timeline-bars .tl-bar').nth(2);
  await bar.hover();
  await page.locator('#tl-tooltip[data-open="true"]').waitFor();
  await page.locator('#chart-traffic').click();
  await page.locator('#chart-panel-traffic').waitFor();
  await page.locator('#traffic-svg path').first().waitFor({ state: 'attached' });
  assert.match(await page.locator('#chart-card-title').innerText(), /流量/);
  await capture(page, 'traffic.png');
  await page.locator('#chart-health').click();
  await page.locator('#chart-panel-health').waitFor();
}

async function filters(page, snapshot) {
  const rows = page.locator(desktop);
  const group = snapshot.groups.find(g => g.name === 'Pro20x');
  assert.ok(group, 'Require the Pro20x test fixture');
  const subset = snapshot.accounts.filter(a => a.groupIds.includes(group.id));
  await page.locator('#group-tabs [data-group]').filter({ hasText: group.name }).first().click();
  assert.equal(await rows.count(), subset.length);
  await page.locator('#group-tabs [data-group="all"]').click();
  const input = page.locator('#search-input');
  await input.fill(subset[0].name);
  assert.equal(await rows.count(), 1);
  await input.fill('__no_such_account__');
  assert.equal(await rows.count(), 0);
  await input.fill('');
  assert.equal(await rows.count(), snapshot.accounts.length);

  const select = page.locator('#sort-select');
  const rules = {
    cost_desc: a => a.costUsd, slots_desc: a => a.usedSlots,
    usage_desc: a => a.windows.at(-1)?.usedPercent, usage_asc: a => a.windows.at(-1)?.usedPercent,
    forecast_desc: a => a.forecast.weekly.usdNum, credits_desc: a => a.resetCredits.availableCount,
  };
  const byID = new Map(snapshot.accounts.map(a => [a.id, a]));
  for (const [key, value] of Object.entries(rules)) {
    await select.selectOption(key);
    const ids = await rows.evaluateAll(rs => rs.map(r => r.dataset.account));
    assert.equal(new Set(ids).size, snapshot.accounts.length);
    const values = ids.map(id => value(byID.get(id))).filter(Number.isFinite);
    assert.deepEqual(values, [...values].sort((a,b) => key.endsWith('_asc') ? a - b : b - a), key);
  }
  await select.selectOption('default');
  const defaultIds = await rows.evaluateAll(rs => rs.map(r => r.dataset.account));
  const tier = plan => {
    const p = String(plan || '').trim().toLowerCase().replace(/[\s_-]+/g, '');
    if (p === 'promax' || p === 'pro500') return -1;
    if (p === 'prolite' || p === 'pro100' || (p.includes('pro') && p.includes('lite'))) return 1;
    if (p === 'pro' || p === 'pro200' || p.startsWith('pro')) return 0;
    if (p.includes('business') && p.includes('premium')) return 2;
    if (p.includes('business') || p === 'team') return 3;
    if (p.includes('plus')) return 4;
    return 5;
  };
  const defaultRanks = defaultIds.map(id => {
    const a = byID.get(id);
    return [tier(a.plan), a.windows.at(-1)?.usedPercent ?? Infinity];
  });
  for (let i = 1; i < defaultRanks.length; i++) {
    const [pt, pu] = defaultRanks[i - 1], [ct, cu] = defaultRanks[i];
    assert.ok(pt < ct || (pt === ct && pu <= cu), 'Default order must sort Pro -> ProLite -> Business -> Plus, then usage ascending');
  }
  const amount = page.locator('#kpi-grid > *').last();
  const weekly = await amount.textContent();
  await page.locator('#fc-monthly').click();
  await settle(page);
  assert.match(await page.locator('#th-forecast').textContent(), /月/);
  assert.notEqual(await amount.textContent(), weekly);
  await page.locator('#fc-weekly').click();
  await settle(page);
  assert.match(await page.locator('#th-forecast').textContent(), /周/);
}

async function drawer(page, account, touch) {
  const cards = page.locator(touch ? mobile : desktop);
  const index = await cards.evaluateAll((els, id) => els.findIndex(el => el.dataset.account === id), account.id);
  assert.ok(index >= 0);
  const card = cards.nth(index);
  if (touch) await card.tap();
  else await card.click();
  const panel = page.locator('#detail-drawer[data-open="true"]');
  await panel.waitFor();
  await settle(page);
  assert.equal(await page.locator('#drawer-title').innerText(), account.name);
  const bars = page.locator('#drawer-hr-bars .hr-bar');
  assert.equal(await bars.count(), 24);
  const content = await panel.innerText();
  assert.match(content, /重置卡/);
  assert.match(content, /预测/);
  for (const limit of account.recovery?.modelLimits || []) assert.ok(content.includes(limit.model));
  const r = await panel.boundingBox();
  const { width, height } = page.viewportSize();
  if (touch) {
    assert.ok(Math.abs(r.width - width) < 2 && Math.abs(r.y + r.height - height) < 2);
    assert.ok(r.height <= height * 0.81);
  } else {
    assert.ok(r.width < width * 0.5 && width - r.x - r.width <= 18 && r.y < 18);
  }
  assert.ok(await page.locator('#drawer-body').evaluate(el => el.scrollWidth <= el.clientWidth + 1));
  const emailDetail = account.name === longEmail;
  if (emailDetail) {
    const titleFits = await page.locator('#drawer-title').evaluate(title => {
      const bounds = title.getBoundingClientRect();
      const panel = title.closest('[role=dialog]');
      return title.scrollWidth <= title.clientWidth + 1 && title.scrollHeight <= title.clientHeight + 1 &&
        panel.scrollWidth <= panel.clientWidth + 1 && bounds.height > parseFloat(getComputedStyle(title).lineHeight) &&
        bounds.left >= 0 && bounds.right <= document.querySelector('#close-drawer').getBoundingClientRect().left + 1;
    });
    assert.ok(titleFits, 'Long email should wrap in the drawer without clipping or overlapping the close button');
  }
  const prefix = touch ? 'mobile' : 'desktop';
  await capture(page, prefix + (emailDetail ? '-email-detail.png' : '-detail.png'), { fullPage: false });
  if (touch) await page.locator('#close-drawer').tap();
  else await page.keyboard.press('Escape');
  await page.locator('#detail-drawer').waitFor({ state: 'hidden' });
}

async function publicTests(browser, snapshot) {
  const count = snapshot.accounts.length;
  const detail = snapshot.accounts.find(a => a.recovery?.modelLimits?.length && a.hourlyBuckets?.length === 24);
  assert.ok(detail, 'Fixture must contain an account with a model limit and 24 hourly buckets');
  const page = await newPage(browser, DASH_URL, 1440);
  await openPublic(page, desktop, count);
  assert.match(await page.locator('#kpi-grid').innerText(), /1,478\.42/);
  assert.ok(await page.locator('#kpi-grid').getByText(/重置卡/).count() > 0);
  await capture(page, 'desktop.png');
  await page.locator('#theme-toggle-btn').click();
  await page.locator('#app.theme-dark').waitFor();
  await page.reload();
  await page.locator('#app.theme-dark').waitFor();
  await page.locator(desktop).first().waitFor();
  await capture(page, 'dark.png');
  await page.locator('#theme-toggle-btn').click();
  await page.locator('#app.theme-light').waitFor();
  await charts(page);
  await filters(page, snapshot);
  await drawer(page, detail, false);
  await page.evaluate(() => window.scrollTo(0, 0));
  for (const width of sizes.filter(w => w >= 768)) await checkLayout(page, width);
  await page.context().close();

  const phone = await newPage(browser, DASH_URL, 390, true);
  await openPublic(phone, mobile, count);
  for (const width of sizes.filter(w => w < 768)) await checkLayout(phone, width);
  await phone.setViewportSize(view(390));
  await capture(phone, 'mobile.png');
  await phone.locator('#timeline-bars .tl-bar').first().tap();
  await phone.locator('#tl-tooltip[data-open="true"]').waitFor();
  assert.match(await phone.locator('#tl-tooltip').innerText(), /00:00.*01:00/);
  await drawer(phone, detail, true);
  await phone.context().close();
}

async function adminPost(page, button, endpoint) {
  const [response] = await Promise.all([
    page.waitForResponse(r => new URL(r.url()).pathname === '/api/admin/' + endpoint &&
      r.request().method() === 'POST'),
    page.locator(button).click(),
  ]);
  assert.ok(response.ok(), endpoint + ' HTTP ' + response.status());
}

async function settings(page, mode, hidden) {
  await page.locator('#cfg-name-mode').selectOption(mode);
  const checkboxes = page.locator('#admin-hidden-groups input[type=checkbox]');
  assert.equal(await checkboxes.count(), hidden.length);
  for (let i = 0; i < hidden.length; i++) await checkboxes.nth(i).setChecked(hidden[i]);
  await adminPost(page, '#btn-save', 'settings');
  await page.locator('#admin-save-message').filter({ hasText: '设置已保存' }).waitFor();
  assert.equal(await page.locator('#cfg-key').inputValue(), '', 'Never return stored credentials to the form');
}

async function fullEmailTests(browser, admin, page, restricted) {
  const mode = admin.locator('#cfg-name-mode');
  const option = mode.locator('option[value="full_email"]');
  assert.equal((await option.textContent()).trim(), '完整邮箱');
  const warning = admin.locator('#admin-name-warning');
  assert.equal(await warning.isVisible(), false);
  await mode.selectOption('full_email');
  await warning.waitFor();
  const notice = await warning.innerText();
  for (const word of ['公开', '邮箱', '隐私']) assert.ok(notice.includes(word), 'Missing full email privacy notice');
  await settings(admin, 'full_email', restricted);
  assert.equal((await data(admin, '/api/admin/settings')).nameMode, 'full_email');
  const full = await data(page);
  assert.equal(full.nameMode, 'full_email');
  assert.equal(full.accounts.length, 6);
  assert.ok(full.accounts.some(a => a.name === 'alice@pro.demo'));
  assert.ok(full.accounts.some(a => a.name === 'Pro20x #3'), 'Account without an email must keep its code');
  assert.doesNotMatch(JSON.stringify(full), /test@lab\.demo|PRIVATE-|主力 Pro-C/);
  const account = full.accounts.find(a => a.name === longEmail);
  assert.ok(account, 'Expected the complete long email from the synthetic upstream');
  const phone = await newPage(browser, DASH_URL, 390, true);
  for (const [visitor, touch] of [[page, false], [phone, true]]) {
    const selector = touch ? mobile : desktop;
    await openPublic(visitor, selector, full.accounts.length);
    const card = visitor.locator(selector).filter({ hasText: longEmail });
    const name = card.locator('.account-name');
    assert.equal(await name.innerText(), longEmail);
    if (!touch) await name.hover();
    assert.equal(await name.getAttribute('title'), longEmail);
    for (const width of touch ? [320, 390] : [1280, 1440]) {
      await checkLayout(visitor, width);
      assert.ok(await name.evaluate(el => {
        const row = el.closest('[data-account]');
        return el.clientWidth > 0 && el.scrollWidth > el.clientWidth &&
          getComputedStyle(el).textOverflow === 'ellipsis' && row.scrollWidth <= row.clientWidth + 1;
      }), 'Expected a bounded, ellipsized account name at ' + width);
    }
    const plan = card.locator('.plan-badge > span');
    assert.equal(await plan.innerText(), 'Business Premium');
    assert.ok(await plan.evaluate(el => el.scrollWidth <= el.clientWidth + 1), 'Long plan clipped');
    await capture(visitor, touch ? 'mobile-email.png' : 'desktop-email.png');
    await drawer(visitor, account, touch);
  }

  // Refresh the existing clients, including their previously opened detail drawers.
  await settings(admin, 'code', restricted);
  assert.equal(await warning.isVisible(), false);
  for (const visitor of [page, phone]) {
    await visitor.locator('#refresh-button').click();
    await visitor.waitForFunction(() => document.querySelector('#active-rule-badge').textContent === '脱敏代号');
    assert.ok(!(await visitor.content()).includes(longEmail), 'Plain email remained in page markup after redaction');
    assert.ok(!JSON.stringify(await data(visitor)).includes(longEmail));
  }
  await phone.context().close();
  console.log('PASS: full email consent, fallback, hidden accounts, desktop and mobile cards, wrapping, redaction');
}

async function runFixture(browser) {
  const admin = await newPage(browser, DASH_URL, 1280);
  await admin.goto('/admin');
  await admin.locator('#admin-pwd-input').waitFor();
  assert.equal(await admin.locator('#admin-panel').isVisible(), false);
  await admin.locator('#admin-pwd-input').fill(DASH_PASSWORD);
  await adminPost(admin, '#admin-login', 'login');
  await admin.locator('#admin-panel').waitFor();
  const checkboxes = admin.locator('#admin-hidden-groups input[type=checkbox]');
  await checkboxes.first().waitFor({ timeout: 45000 });
  const original = await data(admin, '/api/admin/settings');
  assert.ok(original.keySet && !original.key && !original.password, 'Unexpected settings projection');
  assert.equal(await admin.locator('#cfg-key').inputValue(), '');
  assert.ok(['Pro20x', 'Plus', '群友', '测试'].every(name => original.groups.some(g => g.name === name)),
    'Refusing to alter display settings without the mock groups');
  const initial = await checkboxes.evaluateAll(nodes => nodes.map(n => n.checked));
  const testIndex = await checkboxes.evaluateAll(nodes =>
    nodes.findIndex(n => n.closest('label')?.innerText.includes('测试')));
  assert.ok(testIndex >= 0);
  await capture(admin, 'admin.png', {
    mask: [admin.locator('#cfg-url'), admin.locator('#cfg-key')], maskColor: '#94a3b8',
  });
  await adminPost(admin, '#btn-test', 'test');
  const enabled = initial.map(() => false);
  try {
    if (initial.some(Boolean) || original.nameMode !== 'code') await settings(admin, 'code', enabled);
    const publicPage = await newPage(browser, DASH_URL, 1440);
    await publicPage.goto('/');
    await publicPage.waitForFunction(async () => {
      const response = await fetch('/api/dashboard');
      const d = await response.json();
      return d.configured && d.nameMode === 'code' && d.accounts?.length === 7 && d.metrics?.timeline?.length === 96;
    }, null, { polling: 1000, timeout: 90000 });
    const snapshot = await data(publicPage);
    const serialized = JSON.stringify(snapshot);
    const hiddenValues = [original.url, DASH_PASSWORD, 'alice@pro.demo', longEmail, 'PRIVATE-NOTE-FIXTURE',
      'PRIVATE-PROVIDER-', 'PRIVATE-CREDIT-', '主力 Pro-A'];
    assert.ok(hiddenValues.every(value => !serialized.includes(value)), 'Private data in public snapshot');
    await publicTests(browser, snapshot);

    const restricted = enabled.slice();
    restricted[testIndex] = true;
    await settings(admin, 'email', restricted);
    await publicPage.reload();
    await publicPage.locator(desktop).first().waitFor();
    const filtered = await data(publicPage);
    assert.equal(filtered.nameMode, 'email');
    assert.equal(filtered.groups.some(g => g.name === '测试'), false);
    assert.equal(filtered.accounts.length, 6);
    assert.ok(filtered.accounts.some(a => /\*+@/.test(a.name)), 'Masked email missing');
    assert.ok(!JSON.stringify(filtered).includes('alice@pro.demo'));
    assert.ok(!JSON.stringify(filtered).includes(longEmail));
    assert.doesNotMatch(await publicPage.locator('#group-tabs').innerText(), /测试/);
    await fullEmailTests(browser, admin, publicPage, restricted);
    await publicPage.context().close();
    await settings(admin, 'remark', enabled);
    const remarks = await data(admin);
    assert.ok(remarks.accounts.some(row => row.name === '主力 Pro-A'));
    assert.ok(!JSON.stringify(remarks).includes('PRIVATE-NOTE'));
    assert.ok(!JSON.stringify(remarks).includes(longEmail));
    // Explicit opt-in on the isolated fixture only. Never invoke real upstream credits.
    if (process.env.DASH_CHECK_CREDITS === '1') {
      assert.equal(original.url, 'http://fake:8099', 'Expected the isolated fixture');
      const previous = await data(admin, '/api/admin/credits');
      assert.equal(previous.running, false);
      await adminPost(admin, '#btn-sync-credits', 'credits');
      await admin.locator('#sync-state').filter({ hasText: '同步中' }).waitFor();
      assert.ok(await admin.locator('#btn-sync-credits').isDisabled());
      // Send the intentionally rejected duplicate via the same session's HTTP client.
      // This keeps the browser console assertion strict for all actual page actions.
      const repeated = await admin.request.post('/api/admin/credits', {
        headers: { 'Content-Type': 'application/json', 'X-Dash': '1' }, data: {}
      });
      assert.equal(repeated.status(), 409);
      await admin.locator('#sync-state').filter({ hasText: '已结束' }).waitFor({ timeout: 120000 });
      const finished = await data(admin, '/api/admin/credits');
      assert.ok(!finished.running && finished.total === 7 && finished.done === 7);
      assert.notEqual(finished.lastAt, previous.lastAt);
      assert.match(finished.logs[0], /成功 7\/7/);
      console.log('PASS: manual sync 7/7, in-flight duplicate HTTP 409, progress and log');
    }
  } finally {
    await settings(admin, original.nameMode, initial);
    const restored = await data(admin, '/api/admin/settings');
    assert.equal(restored.nameMode, original.nameMode);
    assert.deepEqual((restored.hiddenGroups || []).sort(), (original.hiddenGroups || []).sort());
    await adminPost(admin, '#admin-logout', 'logout');
    await admin.locator('#admin-pwd-input').waitFor();
    assert.equal((await data(admin, '/api/admin/session')).authenticated, false);
    await admin.context().close();
  }
}

async function emptyState(browser) {
  const page = await newPage(browser, DASH_EMPTY_URL, 375, true);
  await page.goto('/');
  await page.locator('#public-status').waitFor();
  assert.equal((await data(page)).configured, false);
  assert.equal(await page.locator(mobile).count(), 0);
  await capture(page, 'empty.png');
  await page.goto('/admin');
  await page.locator('#admin-login-box').waitFor();
  const session = await data(page, '/api/admin/session');
  await page.locator(session.setupRequired ? '#admin-setup' : '#admin-pwd-input').waitFor();
  await page.context().close();
}

async function run() {
  assert.ok(DASH_URL && DASH_PASSWORD && ARTIFACT_DIR, 'Set DASH_URL, DASH_PASSWORD and ARTIFACT_DIR');
  await fs.mkdir(ARTIFACT_DIR, { recursive: true });
  const browser = await chromium.launch({
    executablePath: CHROMIUM_PATH || '/usr/bin/chromium',
    env: { PATH: process.env.PATH, HOME: process.env.HOME, LANG: 'C.UTF-8' },
    args: ['--no-sandbox', '--disable-dev-shm-usage'], headless: true,
  });
  try {
    if (DASH_EMPTY_URL) await emptyState(browser);
    await runFixture(browser);
    assert.deepEqual(errors, [], 'Unexpected external requests, console errors or page exceptions');
    console.log('PASS: responsive public view, themes, charts, filtering, sorting, drawer and admin settings');
  } finally {
    await browser.close();
  }
}

run().catch(err => {
  const message = [err.stack, ...errors].join('\n');
  console.error(DASH_PASSWORD ? message.replaceAll(DASH_PASSWORD, '[redacted]') : message);
  process.exitCode = 1;
});
