(() => {
  'use strict';
  if (location.pathname !== '/admin' && location.pathname !== '/admin/') return;

  const el = id => document.getElementById(id);
  const display = (id, visible) => el(id).classList.toggle('hidden', !visible);
  const form = el('admin-settings');
  const apiKey = el('cfg-key');
  const serviceUrl = el('cfg-url');
  const login = el('admin-login-form');
  const password = el('admin-password-form');
  const hiddenGroups = new Set();
  let saved = null, dirty = false, busy = false, running = false, subRunning = false;
  let pollTimer, generation = 0;

  function message(id, text, isError = false) {
    const p = el(id);
    p.textContent = text;
    p.style.color = isError ? '#ef4444' : 'var(--text-muted)';
    display(id, !!text);
  }

  async function api(path, body) {
    const abort = new AbortController();
    const timer = setTimeout(() => abort.abort(), 30000);
    try {
      const response = await fetch('/api/admin/' + path, {
        method: body ? 'POST' : 'GET',
        credentials: 'same-origin',
        cache: 'no-store',
        redirect: 'error',
        headers: body ? { 'Content-Type': 'application/json', 'X-Dash': '1' } : {},
        body: body ? JSON.stringify(body) : undefined,
        signal: abort.signal
      });
      const result = await response.json().catch(() => null);
      if (!response.ok || !result) {
        const error = new Error(result?.error || '管理服务暂时不可用，请稍后重试。');
        error.status = response.status;
        throw error;
      }
      return result;
    } catch (error) {
      if (error.status) throw error;
      throw new Error('无法连接看板，请检查网络后重试。');
    } finally {
      clearTimeout(timer);
    }
  }

  // Never cache administrative values in browser storage. Clear the DOM on logout,
  // expiry and pagehide so that back-forward cache cannot reveal a previous session.
  function lock() {
    generation++;
    clearTimeout(pollTimer);
    if (saved) window.updateSiteTitle(saved.title);
    saved = null;
    running = subRunning = dirty = false;
    hiddenGroups.clear();
    form.reset();
    apiKey.placeholder = '请输入 CPR 管理密钥';
    password.reset();
    login.reset();
    el('admin-hidden-groups').replaceChildren();
    el('sync-lines').replaceChildren();
    el('sync-summary').textContent = el('sync-state').textContent = '';
    display('sync-details', false);
    el('sub-sync-lines').replaceChildren();
    el('sub-sync-summary').textContent = el('sub-sync-state').textContent = '';
    display('sub-sync-details', false);
    el('admin-password-card').open = el('sync-details').open = el('sub-sync-details').open = false;
    ['admin-login-error', 'admin-connection-message', 'admin-save-message'].forEach(id => message(id, ''));
    message('password-message', '至少 12 个字符，修改后需重新登录。');
    display('admin-panel', false);
    display('admin-login-box', false);
    display('admin-opening', true);
    display('admin-retry', false);
    el('admin-opening-message').textContent = '正在检查登录状态…';
  }

  function showLogin(setup = false, reason = '') {
    lock();
    display('admin-opening', false);
    display('admin-login-box', true);
    display('admin-setup', setup);
    display('admin-login-form', !setup);
    el('admin-login-title').textContent = setup ? '首次配置' : '管理员验证';
    el('admin-login-subtitle').textContent = setup ? '管理入口暂未开放' : '进入后台配置 CPR 连接与脱敏显示规则';
    if (reason) message('admin-login-error', reason, true);
  }

  function fail(error, target) {
    if (error.status === 401 && (saved || target !== 'admin-login-error')) {
      showLogin(false, '登录已过期，请重新登录。');
      return;
    }
    if (target) message(target, error.message, true);
    window.showToast(error.message, true);
  }

  function connectionChanged() {
    return serviceUrl.value.trim() !== saved.url || !!apiKey.value;
  }

  function renderConnection() {
    const edited = connectionChanged();
    const ok = saved.configured && !saved.stale && saved.updatedAt && !edited;
    const label = edited ? '尚未保存' : !saved.configured ? '未配置' :
      saved.stale ? '上游暂不可达' : ok ? '已连接' : '等待首次同步';
    el('connection-dot').classList.toggle('live-beacon', !!ok);
    display('connection-dot', !!ok);
    el('connection-text').textContent = label;
    const badge = el('admin-connection');
    badge.style.color = ok ? '#059669' : 'var(--text-muted)';
    badge.style.background = ok ? 'rgba(16,185,129,0.12)' : 'var(--surface-subtle)';
    apiKey.placeholder = saved.keySet && serviceUrl.value.trim() === saved.url
      ? '•••••••• 已配置，留空保留' : '请输入 CPR 管理密钥';
    el('btn-sync-credits').disabled = busy || running || !saved.configured || edited;
    el('btn-sync-subs').disabled = busy || subRunning || !saved.configured || edited;
  }

  function renderGroups(groups) {
    const palette = ['#7c3aed', '#0ea5e9', '#3b82f6', '#ef4444', '#d97706', '#10b981', '#db2777'];
    const controls = el('admin-hidden-groups');
    controls.replaceChildren();
    if (!groups?.length) {
      message('admin-group-message', saved.configured ? '尚未收到分组信息。已保存的隐藏规则会保留。' : '保存 CPR 连接后，可在此选择要隐藏的分组。');
      return;
    }
    message('admin-group-message', saved.stale ? '分组信息来自上次成功同步的缓存。' : '');
    groups.forEach((group, index) => {
      const label = document.createElement('label');
      label.className = 'pressable max-w-full inline-flex items-center gap-2 px-3 py-2 rounded-xl text-xs font-medium cursor-pointer select-none';
      const input = document.createElement('input');
      input.type = 'checkbox';
      input.className = 'accent-red-500 shrink-0';
      input.checked = hiddenGroups.has(group.id);
      const dot = document.createElement('span');
      dot.className = 'w-2.5 h-2.5 rounded-full shrink-0';
      dot.style.background = palette[index % palette.length];
      const name = document.createElement('span');
      name.className = 'truncate';
      name.textContent = name.title = group.name;
      const status = document.createElement('span');
      status.className = 'text-xs shrink-0';
      function paint() {
        label.style.background = input.checked ? 'rgba(239,68,68,0.09)' : 'var(--surface-subtle)';
        label.style.boxShadow = 'inset 0 0 0 1px ' + (input.checked ? 'rgba(239,68,68,0.32)' : 'var(--border-hairline)');
        status.textContent = input.checked ? '已隐藏' : '公开';
        status.style.color = input.checked ? '#dc2626' : 'var(--text-muted)';
      }
      input.addEventListener('change', () => {
        if (input.checked) hiddenGroups.add(group.id);
        else hiddenGroups.delete(group.id);
        paint();
        changed();
      });
      paint();
      label.append(input, dot, name, status);
      controls.append(label);
    });
  }

  function changed() {
    if (!saved) return;
    const otherChanges = el('cfg-title').value.trim() !== saved.title ||
      el('cfg-name-mode').value !== saved.nameMode ||
      el('cfg-gateway-totals').checked !== !!saved.showGatewayTotals ||
      el('cfg-cache').valueAsNumber !== saved.cacheSeconds ||
      el('cfg-credits').valueAsNumber !== saved.creditHours ||
      el('cfg-show-queues').checked !== (saved.showQueues !== false) ||
      el('cfg-sub-mode').value !== (saved.subMode || 'full') ||
      el('cfg-sub-hours').valueAsNumber !== (saved.subHours || 24) ||
      hiddenGroups.size !== saved.hiddenGroups.length ||
      saved.hiddenGroups.some(id => !hiddenGroups.has(id));
    dirty = connectionChanged() || otherChanges;
    el('btn-save-connection').textContent = otherChanges ? '保存全部设置' : '保存连接';
    const mode = el('cfg-name-mode').value;
    const warning = mode === 'full_email' ? '公开看板会向所有访客展示账号的完整邮箱，请注意隐私。'
      : mode === 'remark' ? '公开展示 CPR 账号名称（name）。请先检查是否含私人信息。' : '';
    el('admin-name-warning').textContent = warning;
    display('admin-name-warning', !!warning);
    message('admin-save-message', dirty ? '有未保存的更改' : '');
    message('admin-connection-message', serviceUrl.value.trim() !== saved.url && saved.keySet
      ? '更换地址需重新输入密钥。新连接将使用脱敏代号，隐藏分组需重新选择。' : '');
    renderConnection();
  }

  function renderSettings(config) {
    saved = { ...config, hiddenGroups: config.hiddenGroups || [] };
    serviceUrl.value = saved.url;
    apiKey.value = '';
    el('cfg-title').value = saved.title;
    el('cfg-name-mode').value = saved.nameMode;
    el('cfg-gateway-totals').checked = !!saved.showGatewayTotals;
    el('cfg-cache').value = saved.cacheSeconds;
    el('cfg-credits').value = saved.creditHours;
    el('cfg-show-queues').checked = saved.showQueues !== false;
    el('cfg-sub-mode').value = saved.subMode || 'full';
    el('cfg-sub-hours').value = saved.subHours || 24;
    hiddenGroups.clear();
    saved.hiddenGroups.forEach(id => hiddenGroups.add(id));
    renderGroups(saved.groups);
    changed();
    window.updateSiteTitle(saved.title);
    display('admin-login-box', false);
    display('admin-opening', false);
    display('admin-panel', true);
  }

  function stamp(iso) {
    const date = new Date(iso);
    return iso && Number.isFinite(date.getTime()) && date.getFullYear() > 1
      ? date.toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false }) : '';
  }

  function renderSync(sync) {
    running = sync.running;
    const last = stamp(sync.lastAt), next = stamp(sync.nextAt);
    const count = sync.total ? `（${sync.done}/${sync.total}）` : '';
    const status = running ? '正在错峰同步' + count :
      last ? '上次同步 ' + last + count : '尚未同步';
    el('sync-summary').textContent = status + (!running && next ? ' · 下次 ' + next : '');
    el('sync-state').textContent = running ? '同步中' : last ? '已结束' : '等待中';
    el('sync-state').style.color = running ? '#d97706' : 'var(--text-muted)';
    el('btn-sync-credits').textContent = running ? '错峰同步中…' : '立即错峰刷新重置卡';
    const list = el('sync-lines');
    list.replaceChildren();
    for (const entry of sync.logs || []) {
      const row = document.createElement('li');
      row.textContent = entry;
      list.append(row);
    }
    display('sync-details', !!list.childElementCount);
    renderConnection();
  }

  function renderSubSync(sync) {
    subRunning = !!sync.running;
    const last = stamp(sync.lastAt), next = stamp(sync.nextAt);
    const count = sync.total ? `（${sync.done}/${sync.total}）` : '';
    const status = subRunning ? '正在错峰同步订阅' + count
      : sync.unsupported ? '当前 CPR 版本暂不支持订阅接口（需 v3.71.0+）'
      : last ? '上次同步 ' + last + count : '尚未同步';
    el('sub-sync-summary').textContent = status + (!subRunning && next ? ' · 下次 ' + next : '');
    el('sub-sync-state').textContent = subRunning ? '同步中' : sync.unsupported ? '需 v3.71+' : last ? '已结束' : '等待中';
    el('sub-sync-state').style.color = subRunning ? '#d97706' : 'var(--text-muted)';
    el('btn-sync-subs').textContent = subRunning ? '错峰同步中…' : '立即错峰刷新订阅';
    const list = el('sub-sync-lines');
    list.replaceChildren();
    for (const entry of sync.logs || []) {
      const row = document.createElement('li');
      row.textContent = entry;
      list.append(row);
    }
    display('sub-sync-details', !!list.childElementCount);
    renderConnection();
  }

  // Poll only the local job status. An explicit button press is the only browser
  // operation that can start an upstream credit refresh.
  function schedule() {
    clearTimeout(pollTimer);
    if (!saved || document.hidden) return;
    const warming = saved.configured && !saved.updatedAt;
    pollTimer = setTimeout(() => refreshStatus(warming || saved.stale), running || subRunning || warming ? 3000 : 20000);
  }

  async function refreshStatus(reloadSettings = false, manual = false) {
    if (!saved || busy) return;
    clearTimeout(pollTimer);
    const current = ++generation;
    try {
      if (reloadSettings) {
        const settings = await api('settings');
        if (current !== generation) return;
        if (!dirty) renderSettings(settings);
      }
      const [status, subStatus] = await Promise.all([api('credits'), api('subscriptions')]);
      if (current !== generation) return;
      renderSync(status);
      renderSubSync(subStatus);
      if (manual) window.showToast(dirty ? '同步状态已更新，保留未保存的设置' : '管理设置已刷新');
    } catch (error) {
      if (current !== generation) return;
      if (manual || error.status === 401) fail(error);
      el('sync-state').textContent = '状态待更新';
    } finally {
      if (current === generation) schedule();
    }
  }

  async function openAdmin() {
    if (busy) return;
    const current = ++generation;
    try {
      const session = await api('session');
      if (current !== generation) return;
      if (!session.authenticated) {
        showLogin(session.setupRequired);
        return;
      }
      const settings = await api('settings');
      if (current !== generation) return;
      renderSettings(settings);
      await refreshStatus();
    } catch (error) {
      if (current !== generation) return;
      if (error.status === 401) return showLogin();
      lock();
      el('admin-opening-message').textContent = error.message;
      display('admin-retry', true);
    }
  }

  async function action(target, perform) {
    if (busy) return;
    busy = true;
    generation++;
    clearTimeout(pollTimer);
    const controls = el('view-admin').querySelectorAll('button, input, select');
    controls.forEach(control => { control.disabled = true; });
    try {
      await perform();
    } catch (error) {
      fail(error, target);
    } finally {
      busy = false;
      controls.forEach(control => { control.disabled = false; });
      if (saved) {
        renderConnection();
        schedule();
      }
    }
  }

  function connection(testing) {
    const url = serviceUrl.value.trim();
    const key = apiKey.value.trim();
    if (!url && (testing || key || saved.keySet)) throw new Error('请填写 CPR 服务地址。');
    if (url && !key && (!saved.keySet || saved.url !== url)) {
      throw new Error(saved.keySet ? '更换地址时请重新输入 Admin API Key。' : '请填写 Admin API Key。');
    }
    return { url, key };
  }

  login.addEventListener('submit', event => {
    event.preventDefault();
    action('admin-login-error', async () => {
      message('admin-login-error', '');
      const input = el('admin-pwd-input');
      try {
        await api('login', { password: input.value });
      } finally {
        input.value = '';
      }
      renderSettings(await api('settings'));
      renderSync(await api('credits'));
      renderSubSync(await api('subscriptions'));
      window.showToast('已进入管理设置');
    });
  });

  el('admin-logout').addEventListener('click', () => {
    action('admin-save-message', async () => {
      await api('logout', {});
      showLogin();
      window.showToast('已退出管理设置');
    });
  });

  form.addEventListener('input', event => {
    if (event.target.id === 'cfg-title') window.updateSiteTitle(event.target.value);
    if (event.target.type !== 'checkbox') changed();
  });
  el('cfg-name-mode').addEventListener('change', changed);
  el('cfg-gateway-totals').addEventListener('change', changed);
  el('cfg-show-queues').addEventListener('change', changed);
  el('cfg-sub-mode').addEventListener('change', changed);

  el('btn-test').addEventListener('click', () => {
    action('admin-connection-message', async () => {
      const body = connection(true);
      message('admin-connection-message', '正在测试 CPR 连接…');
      const result = await api('test', body);
      const text = result.message || '连接测试通过';
      message('admin-connection-message', text + (connectionChanged() ? '，请保存连接。' : ''));
      window.showToast(text);
    });
  });

  form.addEventListener('submit', event => {
    event.preventDefault();
    const top = event.submitter?.id === 'btn-save-connection';
    const target = top ? 'admin-connection-message' : 'admin-save-message';
    action(target, async () => {
      const title = el('cfg-title').value.trim();
      if (!title) throw new Error('请填写看板标题。');
      const body = {
        ...connection(false), title, nameMode: el('cfg-name-mode').value,
        showGatewayTotals: el('cfg-gateway-totals').checked,
        hiddenGroups: Array.from(hiddenGroups), cacheSeconds: el('cfg-cache').valueAsNumber,
        creditHours: el('cfg-credits').valueAsNumber,
        showQueues: el('cfg-show-queues').checked,
        subMode: el('cfg-sub-mode').value,
        subHours: el('cfg-sub-hours').valueAsNumber
      };
      message(target, '正在保存…');
      await api('settings', body);
      apiKey.value = '';
      renderSettings(await api('settings'));
      message('admin-save-message', '设置已保存');
      window.showToast('设置已保存');
      renderSync(await api('credits'));
      renderSubSync(await api('subscriptions'));
    });
  });

  el('btn-sync-credits').addEventListener('click', () => {
    action('admin-save-message', async () => {
      try {
        await api('credits', {});
        window.showToast('已提交重置卡错峰同步');
      } catch (error) {
        if (error.status !== 409) throw error;
        window.showToast('已有错峰同步任务运行中');
      }
      el('sync-details').open = true;
      renderSync(await api('credits'));
    });
  });

  el('btn-sync-subs').addEventListener('click', () => {
    action('admin-save-message', async () => {
      try {
        await api('subscriptions', {});
        window.showToast('已提交订阅错峰同步');
      } catch (error) {
        if (error.status !== 409) throw error;
        window.showToast('已有订阅同步任务运行中');
      }
      el('sub-sync-details').open = true;
      renderSubSync(await api('subscriptions'));
    });
  });

  password.addEventListener('submit', event => {
    event.preventDefault();
    action('password-message', async () => {
      if (dirty) throw new Error('请先保存上方设置，再修改密码。');
      const newPassword = el('pwd-new').value;
      if (newPassword !== el('pwd-confirm').value) throw new Error('两次输入的新密码不一致。');
      await api('password', { password: el('pwd-current').value, newPassword });
      showLogin();
      window.showToast('密码已更新，请重新登录');
    });
  });

  el('admin-retry').addEventListener('click', openAdmin);
  el('admin-check').addEventListener('click', openAdmin);
  window.refreshAdmin = () => saved ? refreshStatus(true, true) : openAdmin();
  window.addEventListener('pagehide', lock);
  window.addEventListener('pageshow', event => {
    if (event.persisted) openAdmin();
  });
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) clearTimeout(pollTimer);
    else if (saved) refreshStatus(true);
  });

  openAdmin();
})();
