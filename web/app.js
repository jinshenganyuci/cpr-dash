// The public endpoint sends only a server-redacted snapshot. Browser interactions
// filter that snapshot locally and never trigger an upstream credit request.
(() => {
  'use strict';

  const el = id => document.getElementById(id);
  const text = value => typeof value === 'string' ? value : '';
  const escape = value => text(value).replace(/[&<>"']/g, c => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
  })[c]);
  const finite = n => Number.isFinite(n) ? n : null;
  const num = (n, decimals = 1) => finite(n) == null ? '—' : n.toLocaleString('en-US', { maximumFractionDigits: decimals });
  const compact = n => finite(n) == null ? '—' : n.toLocaleString('en-US', { notation: 'compact', maximumFractionDigits: 1 });
  const percent = n => finite(n) == null ? '—' : num(n) + '%';
  const formatUsdInt = n => finite(n) == null ? '—' : '$' + Math.round(n).toLocaleString('en-US');
  const formatUsdExact = n => finite(n) == null ? '—' : '$' + n.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 });
  const clampPct = pct => Math.max(0, Math.min(100, finite(pct) ?? 0));
  const urgent = days => days !== null && days <= 7;
  const arr = value => Array.isArray(value) ? value : [];
  const reducedMotion = () => window.matchMedia('(prefers-reduced-motion: reduce)').matches;

  const state = {
    theme: 'light', admin: /^\/admin\/?$/.test(location.pathname),
    chartMode: 'health', selectedGroup: 'all', forecastMode: 'weekly',
    drawerAccountId: null, tlHoverActive: false, trHoverActive: false,
    lastIsMobileTl: null, snapshot: null, offline: false
  };
  let groups = [], accounts = [], metrics = {}, timeline = [], hourlyTimeline = [];
  let dateFormat, refreshTimer, toastTimer, forecastTimer, busy = false;
  const groupIndex = new Map();
  const palette = ['#7c3aed', '#0ea5e9', '#3b82f6', '#ef4444', '#d97706', '#10b981', '#db2777'];
  const fallbackGroup = { name: '未分组', id: '', color: '#94a3b8', soft: '#94a3b824', order: Infinity };
  const getGroup = id => groupIndex.get(id) || fallbackGroup;
  const primaryWindow = a => a.windows.at(-1) || { label: '暂无额度窗口', usedPercent: null, resetAt: '' };
  const groupFor = a => getGroup(a.groupIds.includes(state.selectedGroup) ? state.selectedGroup : a.groupIds[0]);
  const groupNames = a => a.groupIds.map(id => getGroup(id).name).join('、') || '未分组';
  const displayPlan = name => ({
    __proto__: null,
    promax: 'Pro 500',
    pro500: 'Pro 500',
    pro: 'Pro 200',
    pro200: 'Pro 200',
    prolite: 'Pro 100',
    pro100: 'Pro 100',
    businesspremium: 'Business Premium',
    selfservebusinessprolite: 'Business Premium',
    business: 'Business',
    team: 'Team',
    plus: 'Plus'
  })[text(name).toLowerCase().replace(/[\s_-]/g,'')] || text(name) || '未知套餐';
  const parseTime = value => Date.parse(text(value)) || 0;
  const dateString = value => parseTime(value) ? dateFormat.format(parseTime(value)).replaceAll('/', '-') : '时间未知';
  const shortDate = value => {
    const ms = parseTime(value);
    if (!ms) return '';
    return dateString(value).slice(5, 10);
  };
  const daysUntil = value => {
    const ms = parseTime(value);
    if (!ms) return null;
    return Math.max(0, Math.ceil((ms - Date.now()) / 86400000));
  };

  function ago(value) {
    if (!parseTime(value)) return '—';
    const age = Math.max(0, (Date.now() - parseTime(value)) / 1000);
    if (age < 10) return '刚刚';
    if (age < 60) return Math.floor(age) + ' 秒前';
    if (age < 3600) return Math.floor(age / 60) + ' 分钟前';
    if (age < 86400) return Math.floor(age / 3600) + ' 小时前';
    return Math.floor(age / 86400) + ' 天前';
  }

  function remaining(at) {
    const secs = Math.ceil((at - Date.now()) / 1000);
    if (secs <= 0) return '';
    const days = Math.floor(secs / 86400), hours = Math.floor(secs / 3600) % 24;
    const mins = Math.floor(secs / 60) % 60, seconds = secs % 60;
    if (days) return `${days}天${hours ? hours + '时' : ''}`;
    if (hours) return `${hours}时${mins ? mins + '分' : ''}`;
    if (mins) return `${mins}分${seconds ? seconds + '秒' : ''}`;
    return seconds + '秒';
  }

  function clockLabel(at, action, kind) {
    if (kind === 'ago') return ago(new Date(at).toISOString());
    const left = remaining(at);
    if (!left) return '等待更新';
    return kind === 'duration' ? '剩 ' + left : left + '后' + action;
  }

  function clock(value, action = '', kind = 'countdown') {
    const at = parseTime(value);
    if (!at) return kind === 'ago' ? '—' : '时间未知';
    return `<span data-clock="${at}" data-kind="${kind}" data-action="${action}" title="${dateString(value)}">${clockLabel(at, action, kind)}</span>`;
  }

  function updateClocks() {
    document.querySelectorAll('[data-clock]').forEach(node => {
      const next = clockLabel(Number(node.dataset.clock), node.dataset.action, node.dataset.kind);
      if (next !== node.textContent) node.textContent = next;
    });
  }

  function normalizePoint(p, idx) {
    const hhmm = minutes => String(Math.floor(minutes / 60) % 24).padStart(2, '0') + ':' + String(minutes % 60).padStart(2, '0');
    const ok = finite(p?.ok) ?? 0, fail = finite(p?.fail) ?? 0;
    const known = ['idle','stable','degraded','outage','low_sample'].includes(p?.status);
    return {
      range: escape(p?.range) || hhmm(idx * 15) + '–' + hhmm(idx * 15 + 15),
      ok, fail, rpm: finite(p?.rpm), tokensM: finite(p?.tokensM),
      reliability: ok + fail ? percent(ok / (ok + fail) * 100) : '—',
      status: known ? p.status : 'idle'
    };
  }

  function hourlyPoints(points) {
    return Array.from({ length: 24 }, (_, hour) => {
      const slice = points.slice(hour * 4, hour * 4 + 4);
      const active = slice.filter(p => p.status !== 'idle');
      const ok = active.reduce((sum, p) => sum + p.ok, 0);
      const fail = active.reduce((sum, p) => sum + p.fail, 0);
      const samples = active.filter(p => p.rpm != null);
      const rpm = samples.length ? samples.reduce((sum, p) => sum + p.rpm, 0) / samples.length : null;
      const status = ['outage', 'degraded', 'stable', 'low_sample'].find(s => active.some(p => p.status === s)) || 'idle';
      const hh = n => String(n % 24).padStart(2, '0') + ':00';
      return { range: hh(hour) + '–' + hh(hour + 1), ok, fail, rpm, status,
        reliability: ok + fail ? percent(ok / (ok + fail) * 100) : '—' };
    });
  }

  function projection(data) {
    const usdNum = finite(data?.usdNum), tokens = finite(data?.tokens);
    return {
      usdNum, usd: formatUsdInt(usdNum), lowSample: !!data?.lowSample,
      tokens: tokens == null ? null : compact(tokens),
      reason: escape(data?.reason) || '暂不可预测',
      valid: usdNum !== null || tokens !== null
    };
  }

  function normalizeCredits(raw) {
    const projected = arr(raw?.items).map(item => {
      const expiry = parseTime(item.expiresAt);
      return { title: escape(item.title) || '重置卡', expiresAt: dateString(item.expiresAt),
        expiresInDays: expiry ? Math.ceil((expiry - Date.now()) / 86400000) : null };
    });
    const items = projected.filter(c => c.expiresInDays == null || c.expiresInDays > 0);
    const count = finite(raw?.availableCount);
    const availableCount = count == null ? null : Math.max(0, count - (projected.length - items.length));
    const placeholder = raw?.supported ? '待同步' : '不支持';
    const nearest = items.reduce((min,c) => Math.min(min, c.expiresInDays ?? Infinity), Infinity);
    return { availableCount, items, nearest: finite(nearest), stale: !!raw?.stale, placeholder, syncedAt: raw?.syncedAt };
  }

  function normalizeAccount(a) {
    const limits = arr(a.recovery?.modelLimits).map(m => ({ model: escape(m.model) || '未知模型', until: m.until }));
    let recovery = null;
    if (a.recovery) {
      const until = a.recovery.until;
      const action = ['quota_paused','quota_exhausted'].includes(a.status) ? '重置' : '恢复';
      recovery = { reason: escape(a.recovery.reason), until, modelLimits: limits,
        badge: until ? clock(until, action) : '恢复时间未知' };
    }
    return {
      id: text(a.id), name: text(a.name) || '未命名账号', groupIds: arr(a.groupIds).map(text),
      plan: displayPlan(a.plan), status: text(a.status), available: !!a.available,
      usedSlots: finite(a.usedSlots), totalSlots: finite(a.totalSlots), costUsd: finite(a.costUsd),
      requestCount: finite(a.requestCount), tokens: finite(a.tokens), tokensDisplay: compact(a.tokens), cacheHitRate: percent(a.cacheHitRate),
      lastUsedAt: text(a.lastUsedAt), recovery,
      queue: a.queue ? {
        ordinary: { waiting: finite(a.queue.ordinary?.waiting), inFlight: finite(a.queue.ordinary?.inFlight) },
        reserved: { waiting: finite(a.queue.reserved?.waiting), inFlight: finite(a.queue.reserved?.inFlight) }
      } : null,
      subscription: a.subscription ? {
        supported: !!a.subscription.supported,
        syncedAt: text(a.subscription.syncedAt),
        stale: !!a.subscription.stale,
        planType: text(a.subscription.planType),
        isActive: typeof a.subscription.isActive === 'boolean' ? a.subscription.isActive : null,
        isDelinquent: typeof a.subscription.isDelinquent === 'boolean' ? a.subscription.isDelinquent : null,
        delinquentSince: text(a.subscription.delinquentSince),
        graceEndsAt: text(a.subscription.graceEndsAt),
        startsAt: text(a.subscription.startsAt),
        expiresAt: text(a.subscription.expiresAt),
        willRenew: typeof a.subscription.willRenew === 'boolean' ? a.subscription.willRenew : null,
        billingPeriod: text(a.subscription.billingPeriod)
      } : null,
      windows: arr(a.windows).map(w => ({
        label: escape(w.label) || '额度窗口', usedPercent: finite(w.usedPercent), resetAt: w.resetAt,
        tokens: finite(w.tokens), costUsd: finite(w.costUsd)
      })),
      hourlyBuckets: arr(a.hourlyBuckets).slice(-24).map(b => ({ label: text(b.label), count: finite(b.count) ?? -1 })),
      resetCredits: normalizeCredits(a.resetCredits),
      forecast: { weekly: projection(a.forecast?.weekly), monthly: projection(a.forecast?.monthly) }
    };
  }

  function normalizeSnapshot(snapshot) {
    const dateOptions = { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' };
    try {
      dateFormat = new Intl.DateTimeFormat('zh-CN', { ...dateOptions, timeZone: snapshot.timezone || undefined });
    } catch {
      dateFormat = new Intl.DateTimeFormat('zh-CN', dateOptions);
    }
    groups = arr(snapshot.groups).map((g, order) => {
      const color = palette[order % palette.length];
      return { id: text(g.id), name: text(g.name) || '未分组', color, soft: color + '1f', order };
    });
    groupIndex.clear();
    for (const group of groups) groupIndex.set(group.id, group);
    accounts = arr(snapshot.accounts).map(normalizeAccount);
    metrics = snapshot.limited ? {} : snapshot.metrics || {};
    const points = arr(metrics.timeline);
    timeline = Array.from({ length: 96 }, (_, idx) => normalizePoint(points[idx], idx));
    hourlyTimeline = hourlyPoints(timeline);
  }

  const countSlots = slots => slots === 0 ? '∞' : num(slots);
  const peakNote = '今日峰值按 60 秒滑动采样，历史空缺使用 15 分钟均值回补';

  function setChartMetrics() {
    const values = {
      rpm: num(metrics.currentRpm), peak: num(metrics.peakRpm),
      ttft: metrics.ttftMs == null ? '—' : num(metrics.ttftMs / 1000, 2) + 's',
      speed: finite(metrics.p50Tps) == null ? '—' : num(metrics.p50Tps) + ' tok/s',
      cache: percent(metrics.cacheHitRate)
    };
    const hints = { rpm: '每分钟请求数', peak: peakNote, ttft: '平均首字延迟', speed: 'P50 输出速度', cache: '缓存命中率' };
    document.querySelectorAll('[data-metric]').forEach(node => {
      node.textContent = values[node.dataset.metric];
      node.title = hints[node.dataset.metric];
    });
    el('health-pct').textContent = percent(metrics.availability);
    const healthy = metrics.availability != null && metrics.availability >= 95;
    const color = healthy ? '#059669' : metrics.availability == null ? 'var(--text-muted)' : '#d97706';
    el('health-pct').parentNode.style.color = color;
    el('chart-dot').style.backgroundColor = color;
    el('chart-dot').style.boxShadow = healthy ? '0 0 8px rgba(16,185,129,0.55)' : 'none';
  }
  function meterGradient(pct) {
    if (pct >= 90) return 'linear-gradient(90deg, #f87171, #dc2626)';
    if (pct >= 70) return 'linear-gradient(90deg, #fbbf24, #d97706)';
    return 'linear-gradient(90deg, #34d399, #059669)';
  }

  function planRank(plan) {
    const p = String(plan || '').trim().toLowerCase().replace(/[\s_-]+/g, '');
    if (p === 'promax' || p === 'pro500') return -1;
    if (p === 'prolite' || p === 'pro100' || (p.includes('pro') && p.includes('lite'))) return 1;
    if (p === 'pro' || p === 'pro200' || p.startsWith('pro')) return 0;
    if (p.includes('business') && p.includes('premium')) return 2;
    if (p.includes('business') || p === 'team') return 3;
    if (p.includes('plus')) return 4;
    return 5;
  }

  function compareDefaultAccounts(a, b) {
    const tierDiff = planRank(a.plan) - planRank(b.plan);
    if (tierDiff !== 0) return tierDiff;
    const ua = primaryWindow(a).usedPercent, ub = primaryWindow(b).usedPercent;
    if (ua == null || ub == null) {
      if (ua !== ub) return Number(ua == null) - Number(ub == null);
    } else if (ua !== ub) {
      return ua - ub;
    }
    const ta = a.tokens, tb = b.tokens;
    if (ta == null || tb == null) {
      if (ta !== tb) return Number(ta == null) - Number(tb == null);
    } else if (ta !== tb) {
      return ta - tb;
    }
    const ca = a.costUsd, cb = b.costUsd;
    if (ca == null || cb == null) {
      if (ca !== cb) return Number(ca == null) - Number(cb == null);
    } else if (ca !== cb) {
      return ca - cb;
    }
    return groupFor(a).order - groupFor(b).order;
  }

  function meterTextColor(pct) {
    if (pct >= 90) return '#dc2626';
    if (pct >= 70) return '#d97706';
    return '#059669';
  }

  function planBadgeHtml(plan) {
    const clsMap = {
      __proto__: null,
      'Pro 500': 'plan-promax',
      'Pro 200': 'plan-pro',
      'Pro 100': 'plan-prolite',
      'Business Premium': 'plan-biz',
      'Business': 'plan-biz-std',
      'Team': 'plan-biz-std',
      'Plus': 'plan-plus'
    };
    const cls = clsMap[plan] || 'plan-other';
    const isMetallic = cls !== 'plan-other';
    return `<span title="${escape(plan)}" class="plan-badge inline-flex items-center gap-1 ${isMetallic ? '' : 'px-2 py-0.5 rounded-md font-semibold'} text-xs whitespace-nowrap ${cls}"><span class="truncate">${escape(plan)}</span></span>`;
  }

  function statusCellHtml(a, inlineMobile = false) {
    const map = {
      __proto__: null,
      disabled: { dot: '#94a3b8', glow: 'transparent', text: '已停用', color: 'var(--text-muted)' },
      unknown: { dot: '#94a3b8', glow: 'transparent', text: '状态未知', color: 'var(--text-muted)' },
      normal: { dot: '#10b981', glow: 'rgba(16,185,129,0.45)', text: '正常', color: '#059669' },
      rate_limited: { dot: '#f59e0b', glow: 'rgba(245,158,11,0.5)', text: a.available ? '模型限流' : '账号限流', color: '#d97706' },
      quota_paused: { dot: '#f59e0b', glow: 'rgba(245,158,11,0.5)', text: '达上限暂停', color: '#d97706' },
      quota_exhausted: { dot: '#ef4444', glow: 'rgba(239,68,68,0.5)', text: '额度耗尽', color: '#dc2626' },
      error: { dot: '#ef4444', glow: 'rgba(239,68,68,0.5)', text: '异常', color: '#dc2626' }
    };
    const s = map[a.status] || map.unknown;
    const firstModel = a.recovery && a.recovery.modelLimits && a.recovery.modelLimits[0] ? a.recovery.modelLimits[0].model : null;
    const chipCls = a.status === 'quota_exhausted' || a.status === 'error' ? 'alert-chip-danger' : 'alert-chip-warn';

    if (inlineMobile) {
      return `
        <div class="flex flex-wrap items-center gap-2">
          <span class="inline-flex items-center gap-1.5 text-xs font-semibold whitespace-nowrap" style="color:${s.color};">
            <span class="w-2 h-2 rounded-full shrink-0" style="background:${s.dot}; box-shadow: 0 0 6px ${s.glow};"></span>
            <span>${s.text}</span>
          </span>
          ${a.recovery ? `<span class="inline-flex items-center gap-1 px-2 py-0.5 rounded-md text-xs font-medium tabular-nums status-chip ${chipCls}">${a.recovery.badge}${firstModel ? `<span class="truncate"> · ${firstModel}</span>` : ''}</span>` : ''}
        </div>`;
    }

    return `
      <div>
        <span class="inline-flex items-center gap-2 text-xs font-semibold whitespace-nowrap" style="color:${s.color};">
          <span class="w-2 h-2 rounded-full shrink-0" style="background:${s.dot}; box-shadow: 0 0 8px ${s.glow};"></span>
          <span>${s.text}</span>
        </span>
        ${a.recovery ? `
          <div class="mt-1.5 space-y-1">
            <span class="inline-flex items-center gap-1 px-2 py-0.5 rounded-md text-xs font-medium tabular-nums status-chip ${chipCls}">
              <svg class="w-3 h-3 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2"><circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/></svg>
              ${a.recovery.badge}
            </span>
            ${firstModel ? `<div class="text-xs font-mono truncate max-w-[140px]" style="color: var(--text-muted);" title="受限模型 ${firstModel}">${firstModel}</div>` : ''}
          </div>` : ''}
      </div>`;
  }

  function accountAvatarHtml(group) {
    return `
      <span class="w-8 h-8 sm:w-9 sm:h-9 rounded-xl flex items-center justify-center shrink-0"
            style="background: linear-gradient(145deg, ${group.soft}, transparent); box-shadow: inset 0 0 0 1px ${group.color}33, 0 2px 6px -2px ${group.color}28; color: ${group.color};">
        <svg class="w-4 h-4 sm:w-[18px] sm:h-[18px]" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round">
          <path d="M12 3a6 6 0 0 1 5.2 3 6 6 0 0 1 1.6 6.8 6 6 0 0 1-5.2 5.2A6 6 0 0 1 6.8 18a6 6 0 0 1-1.6-6.8A6 6 0 0 1 12 3z"/>
          <circle cx="12" cy="12" r="2.2" fill="currentColor" stroke="none"/>
        </svg>
      </span>`;
  }

  function concurrencyVisualHtml(used, total) {
    if (used == null || !total) return `<span class="text-xs tabular-nums whitespace-nowrap" style="color:var(--text-muted)">${num(used)}/${countSlots(total)}</span>`;
    const full = used >= total && total > 0;
    const accent = full ? '#d97706' : (used > 0 ? '#10b981' : 'var(--text-muted)');
    if (total <= 5) {
      const blocks = Array.from({ length: total }, (_, idx) => {
        const on = idx < used;
        return `<span class="w-2.5 h-2.5 rounded-[3px]" style="${
          on
            ? `background:${full ? '#f59e0b' : '#10b981'}; box-shadow: 0 0 6px ${full ? 'rgba(245,158,11,0.45)' : 'rgba(16,185,129,0.45)'};`
            : `background: var(--track-bg);`
        }"></span>`;
      }).join('');
      return `<span class="inline-flex items-center gap-1.5 tabular-nums whitespace-nowrap"><span class="inline-flex items-center gap-0.5">${blocks}</span><span class="text-xs font-semibold" style="color:${accent};">${used}/${total}</span></span>`;
    }
    return `<span class="inline-flex items-center gap-1 px-2 py-0.5 rounded-md text-xs font-semibold tabular-nums whitespace-nowrap" style="background:${used > 0 ? 'rgba(16,185,129,0.12)' : 'var(--surface-subtle)'}; color:${accent};">
      <svg class="w-3 h-3 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2"><rect x="3" y="3" width="18" height="18" rx="3"/><path d="M12 3v18M3 12h18"/></svg>
      <span>${used}/${total}</span>
    </span>`;
  }

  function queueWaitingOf(a) {
    if (!a.queue || state.snapshot?.showQueues === false) return 0;
    return (a.queue.ordinary.waiting || 0) + (a.queue.reserved.waiting || 0);
  }

  function concurrencyWithQueueHtml(a) {
    const base = concurrencyVisualHtml(a.usedSlots, a.totalSlots);
    const wait = queueWaitingOf(a);
    if (wait <= 0) return base;
    const ordW = a.queue?.ordinary.waiting || 0;
    const resW = a.queue?.reserved.waiting || 0;
    const tip = resW > 0 ? `普通池排队 ${ordW} · Guardian 预留池排队 ${resW}` : `当前 ${ordW} 个请求正在排队等待该账号`;
    return `<span class="inline-flex items-center gap-1.5 shrink-0">${base}<span title="${tip}" class="queue-pill tabular-nums"><span class="queue-dot"></span>排队 ${wait}</span></span>`;
  }

  function subInlineHtml(a) {
    const mode = state.snapshot?.subMode || 'full';
    const s = a.subscription;
    if (!s || mode === 'hidden') return '';
    if (s.isDelinquent === true) {
      const gd = daysUntil(s.graceEndsAt);
      const tail = gd != null ? ` · 宽限剩 ${gd} 天` : '';
      return `<div class="mt-1"><span class="delinquent-pill">⚠ 付款逾期${tail}</span></div>`;
    }
    const left = daysUntil(s.expiresAt);
    if (s.willRenew === false && left != null && left <= 7) {
      return `<div class="mt-1"><span class="norenew-pill">剩 ${left} 天 · 不续费</span></div>`;
    }
    if (mode === 'alert_only') return '';
    if (s.willRenew === false && left != null) {
      return `<div class="text-[11px] mt-1 tabular-nums whitespace-nowrap" style="color: var(--text-muted);">剩 ${left} 天 · 到期不续</div>`;
    }
    const sd = shortDate(s.expiresAt);
    if (sd) {
      const tag = s.willRenew === true ? '自动续费' : '到期';
      return `<div class="text-[11px] mt-1 tabular-nums whitespace-nowrap" style="color: var(--text-muted);">${sd} ${tag}</div>`;
    }
    return '';
  }

  function positionThumb(segId, thumbId) {
    const seg = document.getElementById(segId);
    const thumb = document.getElementById(thumbId);
    if (!seg || !thumb) return;
    const active = seg.querySelector('.seg-btn[data-active="true"]');
    if (!active) return;
    thumb.style.width = active.offsetWidth + 'px';
    thumb.style.transform = `translateX(${active.offsetLeft - 3}px)`;
  }

  // On touch, leave a readout visible long enough to read it after a tap.
  // Each new interaction supersedes the previous tap's pending dismissal.
  let tipTimer;
  function hideChartTips() {
    clearTimeout(tipTimer);
    el('tl-tooltip').dataset.open = 'false';
    el('tr-tooltip').dataset.open = 'false';
    el('tr-crosshair')?.setAttribute('opacity', '0');
    el('tr-dot')?.setAttribute('opacity', '0');
    state.tlHoverActive = state.trHoverActive = false;
  }

  function leaveChart(e) {
    clearTimeout(tipTimer);
    if (e.pointerType === 'touch') tipTimer = setTimeout(hideChartTips, 2600);
    else hideChartTips();
  }

  /* 响应式渲染健康时间线：手机端 24 根圆角宽柱，桌面端 96 根 15 分钟刻度 */
  function renderTimeline(force = false) {
    const isMobile = window.innerWidth < 768;
    if (!force && state.lastIsMobileTl === isMobile) return;
    state.lastIsMobileTl = isMobile;

    const wrap = document.getElementById('timeline-bars');
    const tip = document.getElementById('tl-tooltip');
    const dataset = isMobile ? hourlyTimeline : timeline;
    hideChartTips();

    const colorMap = {
      stable: 'linear-gradient(180deg, #34d399, #10b981)',
      degraded: 'linear-gradient(180deg, #fbbf24, #f59e0b)',
      outage: 'linear-gradient(180deg, #fb7185, #e11d48)',
      low_sample: '#94a3b8',
      idle: 'var(--bar-idle)'
    };
    const labelMap = {
      stable: { text: '平稳', color: '#059669' },
      degraded: { text: '波动', color: '#d97706' },
      outage: { text: '异常', color: '#dc2626' },
      low_sample: { text: '样本不足', color: 'var(--text-secondary)' },
      idle: { text: '未到', color: 'var(--text-muted)' }
    };

    wrap.innerHTML = dataset.map((p, idx) =>
      `<div class="tl-bar" data-idx="${idx}" style="background:${colorMap[p.status]};"></div>`
    ).join('');

    const showBarTip = bar => {
      clearTimeout(tipTimer);
      const p = dataset[Number(bar.dataset.idx)];
      if (!p) return;
      const st = labelMap[p.status];
      const barRect = bar.getBoundingClientRect();
      const parentRect = wrap.getBoundingClientRect();
      const halfTip = 86;
      const centerX = Math.max(halfTip, Math.min(parentRect.width - halfTip, barRect.left - parentRect.left + barRect.width / 2));

      tip.style.left = centerX + 'px';
      tip.style.bottom = '33px';
      tip.innerHTML = p.status === 'idle'
        ? `<div class="font-semibold tabular-nums">${p.range}</div><div class="mt-0.5" style="color:var(--text-muted);">暂无样本</div>`
        : `<div class="flex items-center justify-between gap-2.5"><span class="font-semibold tabular-nums">${p.range}</span><span class="font-semibold" style="color:${st.color};">${st.text} ${p.reliability}</span></div>
           <div class="mt-0.5 tabular-nums" style="color:var(--text-muted);">成功 ${p.ok} · 失败 ${p.fail} · ${num(p.rpm, 2)} RPM</div>`;

      pinTip(tip, parentRect.width, barRect.left - parentRect.left + barRect.width / 2);
      tip.setAttribute('data-instant', state.tlHoverActive ? 'true' : 'false');
      tip.setAttribute('data-open', 'true');
      state.tlHoverActive = true;
    };

    wrap.onpointerover = e => {
      const bar = e.target.closest('.tl-bar');
      if (bar) showBarTip(bar);
    };
    wrap.onpointermove = e => {
      if (e.pointerType !== 'touch') return;
      const bar = document.elementFromPoint(e.clientX, e.clientY)?.closest('.tl-bar');
      if (bar) showBarTip(bar);
    };
    wrap.onpointerdown = e => {
      const bar = e.target.closest('.tl-bar');
      if (bar) showBarTip(bar);
    };
    wrap.onpointerleave = leaveChart;
  }

  function renderTrafficChart() {
    const svg = document.getElementById('traffic-svg');
    const wrap = document.getElementById('traffic-chart-wrap');
    const tip = document.getElementById('tr-tooltip');
    const w = 1000, h = 100, padY = 12;
    const activePts = timeline.map((p, i) => ({ ...p, i })).filter(p => p.rpm !== null);
    hideChartTips();
    wrap.classList.toggle('hidden', !activePts.length);
    el('traffic-empty').hidden = !!activePts.length;
    if (!activePts.length) return;
    const maxRpm = Math.max(...activePts.map(p => p.rpm), 10) * 1.12;

    const xOf = i => (i / 95) * w;
    const yOf = val => h - padY - (val / maxRpm) * (h - padY * 2);

    // Missing intervals break both the line and fill.
    const paths = [];
    for (const pt of activePts) {
      const last = paths.at(-1);
      if (!last || last.at(-1).i !== pt.i - 1) paths.push([pt]);
      else last.push(pt);
    }
    const line = pts => pts.map((p, idx) => `${idx === 0 ? 'M' : 'L'} ${xOf(p.i).toFixed(1)} ${yOf(p.rpm).toFixed(1)}`).join(' ');
    const linePath = paths.map(line).join(' ');
    const areaPath = paths.map(pts => `${line(pts)} L ${xOf(pts.at(-1).i).toFixed(1)} ${h} L ${xOf(pts[0].i).toFixed(1)} ${h} Z`).join(' ');
    const peakPt = activePts.reduce((a, b) => (b.rpm > a.rpm ? b : a), activePts[0]);

    svg.setAttribute('viewBox', `0 0 ${w} ${h}`);
    svg.innerHTML = `
      <defs>
        <linearGradient id="trAreaGrad" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" stop-color="#6366f1" stop-opacity="0.28"/>
          <stop offset="68%" stop-color="#6366f1" stop-opacity="0.06"/>
          <stop offset="100%" stop-color="#6366f1" stop-opacity="0"/>
        </linearGradient>
      </defs>
      <line x1="0" y1="${yOf(maxRpm * 0.5).toFixed(1)}" x2="${w}" y2="${yOf(maxRpm * 0.5).toFixed(1)}" stroke="var(--grid-line)" stroke-dasharray="4 4"/>
      <path d="${areaPath}" fill="url(#trAreaGrad)"/>
      <path d="${linePath}" fill="none" stroke="#6366f1" stroke-width="2.4" stroke-linecap="round" stroke-linejoin="round"/>
      <circle cx="${xOf(peakPt.i).toFixed(1)}" cy="${yOf(peakPt.rpm).toFixed(1)}" r="4.5" fill="#6366f1" stroke="var(--surface-solid)" stroke-width="2"/>
      <line id="tr-crosshair" x1="0" y1="4" x2="0" y2="${h}" stroke="#6366f1" stroke-width="1.2" stroke-dasharray="3 3" opacity="0"/>
      <circle id="tr-dot" cx="0" cy="0" r="4" fill="#10b981" stroke="var(--surface-solid)" stroke-width="2" opacity="0"/>
    `;

    const updateHover = e => {
      clearTimeout(tipTimer);
      const rect = svg.getBoundingClientRect();
      const ratio = Math.max(0, Math.min(1, (e.clientX - rect.left) / rect.width));
      const idx = Math.round(ratio * 95);
      const p = timeline[idx];
      const cx = document.getElementById('tr-crosshair');
      const dot = document.getElementById('tr-dot');
      if (!p || p.rpm === null) {
        cx.setAttribute('opacity', '0'); dot.setAttribute('opacity', '0');
        tip.setAttribute('data-open', 'false'); state.trHoverActive = false;
        return;
      }
      const sx = xOf(idx), sy = yOf(p.rpm);
      cx.setAttribute('x1', sx); cx.setAttribute('x2', sx); cx.setAttribute('opacity', '0.75');
      dot.setAttribute('cx', sx); dot.setAttribute('cy', sy); dot.setAttribute('opacity', '1');

      const px = Math.max(88, Math.min(rect.width - 88, (idx / 95) * rect.width));
      tip.style.left = px + 'px';
      tip.style.bottom = 'calc(100% + 2px)';
      tip.innerHTML = `<div class="flex items-center justify-between gap-2.5"><span class="font-semibold tabular-nums">${p.range}</span><span class="font-semibold tabular-nums" style="color:#6366f1;">${num(p.rpm, 2)} RPM</span></div>
        <div class="mt-0.5 tabular-nums" style="color:var(--text-muted);">请求 ${p.ok + p.fail} · Token ${p.tokensM == null ? "—" : compact(p.tokensM * 1e6)}</div>`;
      pinTip(tip, rect.width, (idx / 95) * rect.width);
      tip.setAttribute('data-instant', state.trHoverActive ? 'true' : 'false');
      tip.setAttribute('data-open', 'true');
      state.trHoverActive = true;
    };
    wrap.onpointermove = updateHover;
    wrap.onpointerdown = updateHover;
    wrap.onpointerleave = leaveChart;
  }

  function setChartMode(mode) {
    if (state.chartMode === mode) return;
    hideChartTips();
    state.chartMode = mode;
    document.getElementById('chart-health').setAttribute('data-active', mode === 'health');
    document.getElementById('chart-traffic').setAttribute('data-active', mode === 'traffic');
    positionThumb('chart-seg', 'chart-seg-thumb');
    document.getElementById('chart-card-title').textContent = mode === 'health' ? '今日网关健康' : '今日流量趋势';
    document.getElementById('chart-panel-health').classList.toggle('hidden', mode !== 'health');
    document.getElementById('chart-panel-traffic').classList.toggle('hidden', mode !== 'traffic');
    if (mode === 'traffic') renderTrafficChart();
  }


  function pinTip(tip, width, x) {
    const half = Math.min(width / 2, tip.offsetWidth / 2 + 1);
    tip.style.left = Math.max(half, Math.min(width - half, x)) + 'px';
    const panel = tip.closest('section');
    if (!panel) return;
    const overflow = panel.getBoundingClientRect().top + 3 - tip.getBoundingClientRect().top;
    if (overflow > 0) tip.style.bottom = Math.max(0, parseFloat(getComputedStyle(tip).bottom) - overflow) + 'px';
  }

  function splitQuotaWindows(a) {
    if (a.windows.length < 2) return null;
    const main = primaryWindow(a);
    const short = a.windows.slice(0, -1).find(w => /5\s*(h|小时)/i.test(w.label)) ?? a.windows[0];
    const shortLabel = /5\s*(h|小时)/i.test(short.label) ? '5h 额度' : short.label;
    return [
      { label: shortLabel, w: short },
      { label: main.label, w: main }
    ];
  }

  function renderSplitWindowsHtml(pair) {
    return `<div class="space-y-2 pt-0.5">${pair.map(({ label, w }) => `
      <div class="space-y-1">
        <div class="flex items-center justify-between gap-2 text-xs tabular-nums">
          <span class="truncate" style="color: var(--text-muted);"><strong class="font-medium" style="color: var(--text-secondary);">${label}</strong>${w.resetAt ? ' · ' + clock(w.resetAt, '重置') : ''}</span>
          <span class="font-semibold shrink-0" style="color:${meterTextColor(w.usedPercent)};">${percent(w.usedPercent)}</span>
        </div>
        <div class="w-full h-1.5 rounded-full meter-track overflow-hidden">
          <div class="h-full rounded-full meter-fill" style="width:${clampPct(w.usedPercent)}%; background:${meterGradient(w.usedPercent)};"></div>
        </div>
      </div>`).join('')}</div>`;
  }

  function desktopQuotaCellHtml(a, pw) {
    const pair = splitQuotaWindows(a);
    if (pair) {
      return `
        <div class="mobile-data flex items-center justify-between gap-2 text-xs tabular-nums">
          <div class="flex items-center gap-1.5 min-w-0">
            <span class="font-semibold text-[13px] whitespace-nowrap" style="color: var(--text-primary);">${a.tokensDisplay} <span class="font-normal text-xs" style="color: var(--text-muted);">Tok</span></span>
            <span class="px-1.5 py-0.5 rounded-md text-xs font-semibold whitespace-nowrap cost-chip">${formatUsdExact(a.costUsd)}</span>
          </div>
          ${concurrencyWithQueueHtml(a)}
        </div>
        ${renderSplitWindowsHtml(pair)}`;
    }
    return `
      <div class="mobile-data flex items-center justify-between gap-2 text-xs tabular-nums">
        <div class="flex items-center gap-1.5 min-w-0">
          <span class="font-semibold text-[13px] whitespace-nowrap" style="color: var(--text-primary);">${a.tokensDisplay} <span class="font-normal text-xs" style="color: var(--text-muted);">Tok</span></span>
          <span class="px-1.5 py-0.5 rounded-md text-xs font-semibold whitespace-nowrap cost-chip">${formatUsdExact(a.costUsd)}</span>
        </div>
        <span class="font-semibold shrink-0" style="color:${meterTextColor(pw.usedPercent)};">${percent(pw.usedPercent)}</span>
      </div>
      <div class="w-full h-2 rounded-full meter-track overflow-hidden">
        <div class="h-full rounded-full meter-fill" style="width:${clampPct(pw.usedPercent)}%; background:${meterGradient(pw.usedPercent)};"></div>
      </div>
      <div class="flex items-center justify-between gap-2 text-xs" style="color: var(--text-muted);">
        <span class="truncate">${pw.label}${pw.resetAt ? ' · ' + clock(pw.resetAt, '重置') : ''}</span>
        ${concurrencyWithQueueHtml(a)}
      </div>`;
  }

  function mobileQuotaBlockHtml(a, pw) {
    const pair = splitQuotaWindows(a);
    if (pair) {
      return `
        <div class="mobile-data flex items-center justify-between gap-2 text-xs tabular-nums">
          <div class="flex items-baseline gap-1.5 min-w-0">
            <span class="text-[13px] font-semibold whitespace-nowrap" style="color: var(--text-primary);">${a.tokensDisplay}</span>
            <span class="opacity-35">·</span>
            <span class="font-semibold whitespace-nowrap" style="color: var(--text-secondary);">${formatUsdExact(a.costUsd)}</span>
          </div>
          <div class="flex items-center gap-2 shrink-0">
            ${concurrencyWithQueueHtml(a)}
            <span class="whitespace-nowrap" style="color:var(--text-muted)">${num(a.requestCount,0)}次</span>
          </div>
        </div>
        ${renderSplitWindowsHtml(pair)}`;
    }
    return `
      <div class="mobile-data flex items-center justify-between gap-2 text-xs tabular-nums">
        <div class="flex items-baseline gap-1.5 min-w-0">
          <span class="text-[13px] font-semibold whitespace-nowrap" style="color: var(--text-primary);">${a.tokensDisplay}</span>
          <span class="opacity-35">·</span>
          <span class="font-semibold whitespace-nowrap" style="color: var(--text-secondary);">${formatUsdExact(a.costUsd)}</span>
        </div>
        <div class="flex items-center gap-2 shrink-0">
          ${concurrencyWithQueueHtml(a)}
          <span class="font-bold" style="color:${meterTextColor(pw.usedPercent)};">${percent(pw.usedPercent)}</span>
        </div>
      </div>
      <div class="w-full h-1.5 rounded-full meter-track overflow-hidden">
        <div class="h-full rounded-full meter-fill" style="width:${clampPct(pw.usedPercent)}%; background:${meterGradient(pw.usedPercent)};"></div>
      </div>
      <div class="text-xs flex items-center gap-2 justify-between" style="color:var(--text-muted)">
        <span class="truncate">${pw.label}${pw.resetAt ? ' · ' + clock(pw.resetAt,'重置') : ''}</span>
        <span class="whitespace-nowrap tabular-nums">${num(a.requestCount,0)} 次请求</span>
      </div>`;
  }

  function slotsFor(scope, key) {
    // CPR uses null for an uncapped live pool, but 0 for an uncapped account.
    if (state.selectedGroup === 'all' && !state.snapshot?.limited &&
        (metrics.usedSlots != null || metrics.totalSlots != null)) {
      if (key === 'totalSlots' && metrics.totalSlots == null) return Infinity;
      return finite(metrics[key]);
    }
    if (!scope.length) return null;
    const subset = key === 'totalSlots' ? scope.filter(a => a.available) : scope;
    if (key === 'totalSlots' && subset.some(a => a.totalSlots === 0)) return Infinity;
    if (subset.some(a => a[key] === null)) return null;
    return subset.reduce((sum, a) => sum + a[key], 0);
  }

  function renderPublic(withStagger = false) {
    if (state.admin) return;
    const visible = accounts;
    const visibleGroups = groups;
    if (!groups.some(g => g.id === state.selectedGroup)) state.selectedGroup = 'all';
    const modeNames = { code: '脱敏代号', email: '邮箱打码', remark: 'CPR 备注名', full_email: '完整邮箱' };
    const modeLabel = modeNames[state.snapshot?.nameMode] || modeNames.code;
    el('active-rule-badge').textContent = modeLabel;
    el('th-forecast').textContent = state.forecastMode === 'weekly' ? '周额度预测' : '月额度预测';

    const scopeList = state.selectedGroup === 'all' ? visible : visible.filter(a => a.groupIds.includes(state.selectedGroup));
    const normalCount = scopeList.filter(a => a.available).length;
    const limitedCount = scopeList.filter(a => !a.available).length;
    const errors = scopeList.filter(a => ['error', 'disabled', 'quota_exhausted'].includes(a.status)).length;
    const totalWaiting = scopeList.reduce((sum, a) => sum + queueWaitingOf(a), 0);
    const subMode = state.snapshot?.subMode || 'full';
    const delinqList = subMode !== 'hidden' ? scopeList.filter(a => a.subscription?.isDelinquent === true) : [];
    const delinqBanner = el('delinquent-banner');
    if (delinqBanner) {
      if (delinqList.length) {
        const first = delinqList[0];
        const gd = daysUntil(first.subscription.graceEndsAt);
        const graceTxt = gd != null ? `，宽限期剩 ${gd} 天` : '';
        el('delinquent-banner-text').textContent = `检测到 ${delinqList.length} 个账号付款逾期（${first.name}${graceTxt}），请及时处理续费避免掉订阅。`;
        el('delinquent-banner-btn').onclick = () => openDrawer(first.id);
        delinqBanner.hidden = false;
        delinqBanner.classList.remove('hidden');
      } else {
        delinqBanner.hidden = true;
        delinqBanner.classList.add('hidden');
      }
    }
    const usedSlots = slotsFor(scopeList, 'usedSlots');
    const totalSlots = slotsFor(scopeList, 'totalSlots');
    const slotPct = Number.isFinite(totalSlots) && totalSlots > 0 && usedSlots !== null ? Math.round((usedSlots / totalSlots) * 100) : null;
    const counted = scopeList.filter(a => a.resetCredits.availableCount !== null);
    const missing = scopeList.some(a => a.resetCredits.stale || a.resetCredits.availableCount == null && a.resetCredits.placeholder !== '不支持');
    const totalCredits = counted.length ? counted.reduce((s,a) => s + a.resetCredits.availableCount, 0) : null;
    const minExpiry = finite(counted.reduce((min,a) => Math.min(min, a.resetCredits.nearest ?? Infinity), Infinity));
    const fcKey = state.forecastMode;
    const fcValid = scopeList.filter(a => a.forecast[fcKey].usdNum != null);
    const totalFcUsd = fcValid.length ? fcValid.reduce((s, a) => s + a.forecast[fcKey].usdNum, 0) : null;
    const delta = finite(metrics.costDeltaPct);
    const deltaText = delta == null ? '—' : (delta > 0 ? '↑' : delta < 0 ? '↓' : '') + num(Math.abs(delta)) + '%';
    const deltaColor = delta < 0 ? '#059669' : '#4f46e5';
    const hasData = !!state.snapshot?.updatedAt || visible.length > 0;

    // A multi-group account contributes once to the bar, and can be filtered by any membership.
    const distribution = new Map();
    const membership = new Map();
    for (const account of scopeList) {
      const id = groupFor(account).id;
      distribution.set(id, (distribution.get(id) || 0) + 1);
    }
    for (const account of visible) {
      for (const id of account.groupIds) membership.set(id, (membership.get(id) || 0) + 1);
    }
    const groupDistBar = visibleGroups.map(g => {
      const cnt = distribution.get(g.id);
      if (!cnt || !scopeList.length) return '';
      return `<div style="width:${(cnt / scopeList.length) * 100}%; background:${g.color};"></div>`;
    }).join('');

    const r = 16;
    const circ = 2 * Math.PI * r;
    const dashOffset = circ * (1 - clampPct(slotPct) / 100);
    const ringColor = slotPct >= 85 ? '#ef4444' : slotPct >= 65 ? '#f59e0b' : '#10b981';
    const staggerCls = withStagger ? 'stagger-card' : '';

    // 5 张 KPI：所有元素严格 whitespace-nowrap，手机 2 列像 iOS 小组件一样绝不折行错位！
    document.getElementById('kpi-grid').innerHTML = `
      <!-- KPI 1：可用账号 -->
      <div class="elevated-card kpi-card ${staggerCls} rounded-2xl p-3.5 sm:p-4 flex flex-col justify-between gap-2 min-w-0">
        <div class="flex items-center justify-between gap-1.5">
          <span class="text-xs font-medium whitespace-nowrap" style="color: var(--text-muted);">可用账号</span>
          ${limitedCount > 0
            ? `<span class="px-1.5 py-0.5 rounded-md text-xs font-semibold whitespace-nowrap alert-chip-warn">${errors && errors === limitedCount ? errors + ' 异常' : errors ? (limitedCount - errors) + '冷却 ' + errors + '异常' : limitedCount + ' 冷却'}</span>`
            : `<span class="px-1.5 py-0.5 rounded-md text-xs font-semibold whitespace-nowrap" style="background: rgba(16,185,129,0.12); color: #059669;">${scopeList.length ? '正常' : '—'}</span>`}
        </div>
        <div class="flex items-baseline gap-1 whitespace-nowrap">
          <span class="text-2xl sm:text-[26px] font-bold metric-num">${hasData ? normalCount : '—'}</span>
          <span class="text-xs" style="color: var(--text-muted);">/ ${hasData ? scopeList.length : '—'} 可用</span>
        </div>
        <div class="space-y-1.5">
          <div class="h-1.5 w-full rounded-full overflow-hidden flex gap-0.5" style="background: var(--track-bg);">${groupDistBar}</div>
          <div class="text-xs truncate" style="color: var(--text-muted);">${new Set(scopeList.flatMap(a => a.groupIds)).size} 个活跃分组${delinqList.length ? ` · <strong style="color:#dc2626;">${delinqList.length} 付款逾期</strong>` : ''}</div>
        </div>
      </div>

      <!-- KPI 2：实时并发 & RPM -->
      <div class="elevated-card kpi-card ${staggerCls} rounded-2xl p-3.5 sm:p-4 flex flex-col justify-between gap-2 min-w-0">
        <div class="flex items-center justify-between gap-1.5">
          <span class="text-xs font-medium whitespace-nowrap" style="color: var(--text-muted);">实时并发</span>
          ${totalWaiting > 0
            ? `<span class="queue-pill tabular-nums"><span class="queue-dot"></span>排队 ${totalWaiting}</span>`
            : `<span class="text-xs font-semibold tabular-nums whitespace-nowrap" style="color:${ringColor};">${percent(slotPct)}</span>`}
        </div>
        <div class="flex items-center justify-between gap-1">
          <div class="flex items-baseline gap-1 whitespace-nowrap">
            <span class="text-2xl sm:text-[26px] font-bold metric-num">${num(usedSlots)}</span>
            <span class="text-xs tabular-nums" style="color: var(--text-muted);">/ ${totalSlots === Infinity ? '∞' : num(totalSlots)}</span>
          </div>
          <!-- 桌面端显示环形仪表，手机端用干净进度条避免挤压数字 -->
          <div class="hidden sm:flex relative w-11 h-11 shrink-0 items-center justify-center">
            <svg class="w-11 h-11 -rotate-90" viewBox="0 0 40 40">
              <circle cx="20" cy="20" r="${r}" fill="none" stroke="var(--track-bg)" stroke-width="3.8"/>
              <circle cx="20" cy="20" r="${r}" fill="none" stroke="${ringColor}" stroke-width="3.8" stroke-linecap="round"
                stroke-dasharray="${circ}" stroke-dashoffset="${dashOffset}"
                style="transition: stroke-dashoffset 450ms var(--ease-out);"/>
            </svg>
            <span class="absolute text-xs font-bold tabular-nums">${percent(slotPct)}</span>
          </div>
        </div>
        <div class="space-y-1.5">
          <div class="sm:hidden h-1.5 w-full rounded-full overflow-hidden meter-track">
            <div class="h-full rounded-full" style="width:${clampPct(slotPct)}%; background:${meterGradient(slotPct)};"></div>
          </div>
          <div class="text-xs tabular-nums truncate" style="color: var(--text-muted);">
            RPM <strong style="color: var(--text-primary);">${num(metrics.currentRpm)}</strong> · 峰 <span title="${peakNote}" style="color:#6366f1;" class="font-semibold">${num(metrics.peakRpm)}</span>
          </div>
        </div>
      </div>

      <!-- KPI 3：今日总用量 $ -->
      <div class="elevated-card kpi-card ${staggerCls} rounded-2xl p-3.5 sm:p-4 flex flex-col justify-between gap-2 min-w-0">
        <div class="flex items-center justify-between gap-1.5">
          <span class="text-xs font-medium whitespace-nowrap" style="color: var(--text-muted);" title="今日已统计的美元费用">今日用量</span>
          <span class="px-1.5 py-0.5 rounded-md text-xs font-semibold tabular-nums whitespace-nowrap"
                title="仅统计已定价的美元费用，费用不完整时不比较昨日全日变化" style="background: rgba(99,102,241,0.12); color: ${deltaColor};">${deltaText}</span>
        </div>
        <div class="text-xl sm:text-[26px] font-bold metric-num truncate">${formatUsdExact(metrics.costUsd)}</div>
        <div class="text-xs tabular-nums truncate" style="color: var(--text-muted);">
          <strong style="color: var(--text-secondary);">${compact(metrics.tokens)}</strong> · ${compact(metrics.requests)}次
        </div>
      </div>

      <!-- KPI 4：可用重置卡 -->
      <div class="elevated-card kpi-card ${staggerCls} rounded-2xl p-3.5 sm:p-4 flex flex-col justify-between gap-2 min-w-0">
        <div class="flex items-center justify-between gap-1.5">
          <span class="text-xs font-medium whitespace-nowrap" style="color: var(--text-muted);">重置卡</span>
          ${minExpiry !== null && minExpiry <= 7
            ? `<span class="px-1.5 py-0.5 rounded-md text-xs font-semibold whitespace-nowrap credit-ticket-warn">剩${minExpiry}天</span>`
            : `<span class="px-1.5 py-0.5 rounded-md text-xs font-semibold whitespace-nowrap credit-ticket">${totalCredits == null ? '—' : missing ? '部分' : totalCredits ? '充裕' : '暂无'}</span>`}
        </div>
        <div class="flex items-center justify-between gap-1">
          <div class="flex items-baseline gap-1 whitespace-nowrap">
            <span class="text-2xl sm:text-[26px] font-bold metric-num">${num(totalCredits)}</span>
            <span class="text-xs" style="color: var(--text-muted);">张可用</span>
          </div>
          <div class="hidden sm:block relative w-9 h-6 shrink-0">
            <div class="absolute right-0 top-0 w-7 h-5 rounded-md" style="background: rgba(16,185,129,0.2); transform: rotate(6deg);"></div>
            <div class="absolute left-0 bottom-0 w-7 h-5 rounded-md flex items-center justify-center" style="background: linear-gradient(135deg, #10b981, #059669); color:#fff;">
              <svg class="w-3 h-3" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.4"><path d="M21 12a9 9 0 1 1-2.64-6.36L21 8"/><path d="M21 3v5h-5"/></svg>
            </div>
          </div>
        </div>
        <div class="text-xs truncate" style="color: var(--text-muted);">
          ${minExpiry !== null ? `最早 <strong style="color:${minExpiry <= 7 ? '#d97706' : 'var(--text-primary)'};">${minExpiry}天</strong> 过期${missing ? ' · 部分' : ''}` : totalCredits == null ? (missing ? '等待同步' : '暂无数据') : totalCredits ? '有效期未知' : '暂无可用'}
        </div>
      </div>

      <!-- KPI 5：预计周/月总产能（手机端横跨两列，左右舒展不拥挤） -->
      <div class="elevated-card kpi-card ${staggerCls} col-span-2 lg:col-span-1 rounded-2xl p-3.5 sm:p-4 flex flex-col justify-between gap-2 relative overflow-hidden min-w-0">
        <div class="flex items-center justify-between gap-2 relative z-10">
          <span class="text-xs font-medium whitespace-nowrap" style="color: var(--text-muted);">${fcKey === 'weekly' ? '预计周总产能' : '预计月总产能'}</span>
          <span class="text-xs tabular-nums whitespace-nowrap" style="color: var(--text-muted);">有效样本 ${fcValid.length}/${scopeList.length}</span>
        </div>
        <div class="flex items-baseline gap-1.5 relative z-10 crossfade-value whitespace-nowrap" data-fc-swap="true">
          <span class="text-2xl sm:text-[26px] font-bold metric-num">${formatUsdInt(totalFcUsd)}</span>
          <span class="text-xs font-medium" style="color: var(--text-muted);">等价 USD</span>
        </div>
        <div class="text-xs relative z-10 truncate" style="color: var(--text-muted);">基于本周期已观测进度线性外推</div>
        <svg class="absolute bottom-0 right-0 w-28 h-12 pointer-events-none opacity-80" viewBox="0 0 128 56" preserveAspectRatio="none">
          <defs>
            <linearGradient id="sparkFill" x1="0" y1="0" x2="0" y2="1">
              <stop offset="0%" stop-color="#6366f1" stop-opacity="0.22"/>
              <stop offset="65%" stop-color="#6366f1" stop-opacity="0.05"/>
              <stop offset="100%" stop-color="#6366f1" stop-opacity="0"/>
            </linearGradient>
          </defs>
          <path d="M0 48 C 22 44, 34 30, 56 32 C 78 34, 96 14, 128 10 L128 56 L0 56 Z" fill="url(#sparkFill)"/>
          <path d="M0 48 C 22 44, 34 30, 56 32 C 78 34, 96 14, 128 10" fill="none" stroke="#6366f1" stroke-width="1.8" stroke-linecap="round" opacity="0.6"/>
        </svg>
      </div>
    `;

    // 分组胶囊
    const tabs = [
      `<button data-group="all" aria-pressed="${state.selectedGroup === 'all'}" class="pressable inline-flex items-center gap-1.5 px-3 py-1.5 rounded-[10px] text-xs font-medium whitespace-nowrap shrink-0" style="${
        state.selectedGroup === 'all'
          ? 'background: var(--text-primary); color: var(--surface-solid); box-shadow: 0 2px 8px -2px rgba(15,23,42,0.28);'
          : 'background: var(--surface-subtle); color: var(--text-secondary);'
      }"><span>全部</span><span class="opacity-70 tabular-nums">${visible.length}</span></button>`
    ];
    visibleGroups.forEach(g => {
      const cnt = membership.get(g.id) || 0;
      const active = state.selectedGroup === g.id;
      tabs.push(`
        <button data-group="${escape(g.id)}" aria-pressed="${active}" class="pressable inline-flex items-center gap-1.5 px-3 py-1.5 rounded-[10px] text-xs font-medium whitespace-nowrap shrink-0" style="${
          active
            ? `background: ${g.color}; color: #ffffff; box-shadow: 0 4px 12px -3px ${g.color}88;`
            : `background: var(--surface-subtle); color: var(--text-secondary); box-shadow: inset 0 0 0 1px var(--border-hairline);`
        }">
          <span class="w-2 h-2 rounded-full shrink-0" style="background:${active ? '#ffffff' : g.color};"></span>
          <span>${escape(g.name)}</span>
          <span class="opacity-75 tabular-nums">${cnt}</span>
        </button>
      `);
    });
    document.getElementById('group-tabs').innerHTML = tabs.join('');


    const kw = el('search-input').value.trim().toLowerCase();
    const list = scopeList.filter(a => !kw || [a.name, a.plan, groupNames(a)].some(value => value.toLowerCase().includes(kw)));
    const sortBy = el('sort-select').value;
    const sortValue = {
      cost_desc: a => a.costUsd,
      usage_desc: a => primaryWindow(a).usedPercent,
      usage_asc: a => primaryWindow(a).usedPercent,
      slots_desc: a => a.usedSlots,
      credits_desc: a => a.resetCredits.availableCount,
      forecast_desc: a => a.forecast[fcKey].usdNum
    }[sortBy];
    list.sort((a,b) => {
      if (sortBy === 'group') return groupFor(a).order - groupFor(b).order;
      if (!sortValue) return compareDefaultAccounts(a, b);
      const x = sortValue(a), y = sortValue(b);
      if (x == null || y == null) return Number(x == null) - Number(y == null);
      return sortBy === 'usage_asc' ? x - y : y - x;
    });
    const emptyMessage = visible.length ? '未找到匹配的账号' : '暂无公开账号';
    const desktopSection = el('desktop-accounts-section');
    if (desktopSection) {
      let maxGroupPx = 104;
      for (const a of list) {
        const name = groupFor(a).name || '';
        let w = 38;
        for (const ch of name) w += ch.charCodeAt(0) > 127 ? 12.5 : 7.5;
        if (w > maxGroupPx) maxGroupPx = Math.ceil(w);
      }
      desktopSection.style.setProperty('--group-col-min', `${Math.min(184, maxGroupPx)}px`);
    }
    // 桌面端独立悬浮圆角卡片行（每条账号分开独立圆角展示 + 左侧状态/分组微色条）
    const tbody = document.getElementById('accounts-tbody');
    if (!list.length) {
      tbody.innerHTML = `<div class="elevated-card rounded-2xl py-14 text-center text-xs" style="color: var(--text-muted);">${emptyMessage}</div>`;
    } else {
      tbody.innerHTML = list.map(a => {
        const grp = groupFor(a);
        const pw = primaryWindow(a);
        const near = a.resetCredits.nearest;
        const fc = a.forecast[fcKey];
        const leftAccentColor = a.status === 'quota_exhausted' || a.status === 'error' || (subMode !== 'hidden' && a.subscription?.isDelinquent === true)
          ? '#ef4444'
          : a.status !== 'normal'
            ? '#f59e0b'
            : grp.color;

        const creditCell = a.resetCredits.availableCount > 0
          ? `<div class="space-y-1">
              <span class="inline-flex items-center gap-1 px-2 py-0.5 rounded-lg text-xs font-semibold tabular-nums whitespace-nowrap ${urgent(near) ? 'credit-ticket-warn' : 'credit-ticket'}">
                <svg class="w-3 h-3 shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2"><rect x="2" y="5" width="20" height="14" rx="2"/><path d="M2 10h20"/></svg>
                ${a.resetCredits.availableCount} 张可用
              </span>
              <div class="text-xs tabular-nums whitespace-nowrap" style="color:${urgent(near) ? '#d97706' : 'var(--text-muted)'};">${near == null ? '有效期未知' : `最早 ${near} 天后过期`}</div>
            </div>`
          : `<span class="inline-flex items-center px-2 py-0.5 rounded-md text-xs whitespace-nowrap" style="background: var(--surface-subtle); color: var(--text-muted);">${a.resetCredits.availableCount == null ? a.resetCredits.placeholder : '暂无可用'}</span>`;

        const forecastCell = fc.valid
          ? `<div class="space-y-1 tabular-nums crossfade-value" data-fc-swap="true">
              <div class="text-sm font-semibold whitespace-nowrap" style="color: var(--text-primary); letter-spacing:-0.015em;">
                ${fc.tokens ?? '—'} <span class="text-xs font-normal" style="color: var(--text-muted);">Tok</span>
              </div>
              <div class="text-xs flex items-center gap-1.5 whitespace-nowrap" style="color: var(--text-secondary);">
                <span class="font-medium">≈ ${fc.usd}</span>
                ${fc.lowSample ? `<span class="px-1.5 py-[1px] rounded text-[11px]" style="background: var(--surface-subtle); color: var(--text-muted);">偏少</span>` : ''}
              </div>
            </div>`
          : `<div class="text-xs crossfade-value leading-snug" data-fc-swap="true" style="color: var(--text-muted);">${fc.reason}</div>`;

        return `
          <div data-account="${escape(a.id)}" role="button" aria-haspopup="dialog" tabindex="0" class="desktop-account-card desktop-grid-cols rounded-2xl px-4 xl:px-5 py-3.5 cursor-pointer overflow-hidden">
            <span aria-hidden="true" class="absolute left-0 top-0 bottom-0 w-[3.5px]" style="background:${leftAccentColor};"></span>
            <!-- 列 1：账号与请求数（绝不折行） -->
            <div class="flex items-center gap-2.5 min-w-0">
              ${accountAvatarHtml(grp)}
              <div class="min-w-0">
                <div class="account-name text-sm font-semibold truncate" title="${escape(a.name)}" style="color: var(--text-primary);">${escape(a.name)}</div>
                <div class="text-xs mt-0.5 tabular-nums whitespace-nowrap" style="color: var(--text-muted);">${num(a.requestCount,0)} 次请求</div>
              </div>
            </div>

            <!-- 列 2：状态与恢复倒计时 -->
            <div class="min-w-0">${statusCellHtml(a, false)}</div>

            <!-- 列 3：订阅与续费状态 -->
            <div class="min-w-0">${planBadgeHtml(a.plan)}${subInlineHtml(a)}</div>

            <!-- 列 4：用量与实时并发（单窗口紧凑条 / 5h+周双窗口独立分行清晰展示） -->
            <div class="min-w-0 space-y-1.5">
              ${desktopQuotaCellHtml(a, pw)}
            </div>

            <!-- 列 5：重置卡 -->
            <div class="min-w-0">${creditCell}</div>

            <!-- 列 6：周/月预测 -->
            <div class="min-w-0">${forecastCell}</div>

            <!-- 列 7：分组 -->
            <div class="min-w-0">
              <span title="${escape(groupNames(a))}" class="inline-flex max-w-full items-center gap-1.5 px-2.5 py-1 rounded-lg text-xs font-medium whitespace-nowrap"
                    style="background: ${grp.soft}; color: ${grp.color}; box-shadow: inset 0 0 0 1px ${grp.color}28;">
                <span class="w-2 h-2 rounded-full shrink-0" style="background:${grp.color};"></span>
                <span class="truncate">${escape(grp.name)}</span>
              </span>
            </div>

            <!-- 列 8：最后使用 + 展开箭头 -->
            <div class="flex items-center justify-end gap-1.5 text-xs tabular-nums whitespace-nowrap" style="color: var(--text-muted);">
              <span>${clock(a.lastUsedAt,'','ago')}</span>
              <svg class="w-3.5 h-3.5 row-chevron shrink-0" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.2"><path d="m9 18 6-6-6-6"/></svg>
            </div>
          </div>
        `;
      }).join('');
    }

    // 移动端独立悬浮卡片（独立阴影 + 12px 灰底间隔 + 顶部状态色条 + 去噪精简 + 底部浅灰通栏）
    document.getElementById('accounts-mobile').innerHTML = list.length ? list.map(a => {
      const grp = groupFor(a);
      const pw = primaryWindow(a);
      const near = a.resetCredits.nearest;
      const fc = a.forecast[fcKey];
      const isWarn = a.status !== 'normal';
      const stackIdentity = state.snapshot?.nameMode === 'full_email' || a.plan === 'Business Premium';
      const leftAccent = a.status === 'quota_exhausted' || a.status === 'error' || (subMode !== 'hidden' && a.subscription?.isDelinquent === true)
        ? 'border-left: 3px solid #ef4444;'
        : isWarn
          ? 'border-left: 3px solid #f59e0b;'
          : `border-left: 3px solid ${grp.color};`;

      return `
        <div data-account="${escape(a.id)}" role="button" aria-haspopup="dialog" tabindex="0" class="pressable elevated-card rounded-2xl overflow-hidden cursor-pointer" style="${leftAccent}">
          <!-- 主内容区 -->
          <div class="px-3.5 pt-3.5 pb-3 space-y-2.5">
            <!-- 长邮箱或套餐占用独立一行，避免挤压分组和时间。 -->
            <div class="flex items-center justify-between gap-2 ${stackIdentity ? 'stacked-identity' : ''}">
              <div class="flex items-center gap-2 min-w-0">
                <span class="account-name text-[15px] font-semibold truncate" title="${escape(a.name)}" style="color: var(--text-primary);">${escape(a.name)}</span>
                ${planBadgeHtml(a.plan)}
              </div>
              <span class="primary-info text-xs font-medium shrink-0 whitespace-nowrap" style="color: var(--text-muted);">${escape(grp.name)} · ${clock(a.lastUsedAt,'','ago')}</span>
            </div>

            <!-- 状态、限流恢复与订阅异常 -->
            <div class="flex flex-wrap items-center gap-2">${statusCellHtml(a, true)}${subInlineHtml(a)}</div>

            <!-- 用量（干净数字不堆彩色药丸）+ 并发 + 独立进度条 -->
            <div class="space-y-1.5 pt-0.5">
              ${mobileQuotaBlockHtml(a, pw)}
            </div>
          </div>

          <!-- 底部浅灰通栏：把整张卡的边界牢牢收住 -->
          <div class="mobile-footer px-3.5 py-2 grid grid-cols-2 gap-3 text-xs tabular-nums"
               style="background-color: var(--surface-subtle); box-shadow: inset 0 1px 0 var(--border-hairline);">
            <div class="flex items-center justify-between gap-1">
              <span style="color: var(--text-muted);">重置卡</span>
              <span class="font-semibold whitespace-nowrap" style="color:${near !== null && urgent(near) ? '#d97706' : 'var(--text-primary)'};">
                ${a.resetCredits.availableCount == null ? a.resetCredits.placeholder : `${a.resetCredits.availableCount}张${near == null ? '' : ' · 剩' + near + '天'}`}
              </span>
            </div>
            <div class="flex items-center justify-between gap-1 pl-3" style="box-shadow: inset 1px 0 0 var(--border-hairline);">
              <span style="color: var(--text-muted);">${fcKey === 'weekly' ? '周预测' : '月预测'}</span>
              <span class="mobile-forecast font-semibold whitespace-nowrap" data-fc-swap="true" style="color: var(--text-primary);">${fc.valid ? (fc.usdNum != null ? fc.usd : fc.tokens + ' Tok') : fc.reason}</span>
            </div>
          </div>
        </div>
      `;
    }).join('') : `<div class="elevated-card rounded-2xl py-10 text-center text-xs" style="color: var(--text-muted);">${emptyMessage}</div>`;

    document.getElementById('table-footer-left').textContent = `共展示 ${list.length} 个账号`;
    const mFooter = document.getElementById('mobile-footer-left');
    if (mFooter) mFooter.textContent = `共展示 ${list.length} 个账号 · ${modeLabel}`;
    if (state.drawerAccountId) {
      if (visible.some(a => a.id === state.drawerAccountId)) renderDrawerContent(state.drawerAccountId);
      else closeDrawer();
    }
  }

  function openDrawer(accountId) {
    state.drawerAccountId = accountId;
    document.documentElement.classList.add('drawer-open');
    el('drawer-body').scrollTop = 0;
    el('app-stage').inert = true;
    renderDrawerContent(accountId);
    document.getElementById('drawer-scrim').setAttribute('data-open', 'true');
    const panel = document.getElementById('detail-drawer');
    panel.setAttribute('data-open', 'true');
    panel.setAttribute('aria-hidden', 'false');
    el('close-drawer').focus({ preventScroll: true });
    document.getElementById('app-stage').setAttribute('data-dimmed', 'true');
  }

  function closeDrawer() {
    const accountId = state.drawerAccountId;
    state.drawerAccountId = null;
    el('app-stage').inert = false;
    document.documentElement.classList.remove('drawer-open');
    const target = Array.from(document.querySelectorAll('[data-account]')).find(node => node.dataset.account === accountId && node.offsetWidth);
    (target || el('nav-public')).focus({ preventScroll: true });
    document.getElementById('drawer-scrim').setAttribute('data-open', 'false');
    const panel = document.getElementById('detail-drawer');
    panel.setAttribute('data-open', 'false');
    panel.setAttribute('aria-hidden', 'true');
    el('drawer-title').textContent = '';
    el('drawer-title').removeAttribute('title');
    document.getElementById('app-stage').setAttribute('data-dimmed', 'false');
  }

  document.addEventListener('keydown', e => {
    if (e.key === 'Escape' && state.drawerAccountId) closeDrawer();
  });

  function renderDrawerContent(accountId) {
    const a = accounts.find(x => x.id === accountId);
    if (!a) return;
    const body = el('drawer-body');
    const scrollTop = body.scrollTop;
    el('drawer-title').textContent = a.name;
    el('drawer-title').title = a.name;
    el('drawer-heading').classList.toggle('full-email', state.snapshot?.nameMode === 'full_email');
    document.getElementById('drawer-plan-badge').innerHTML = planBadgeHtml(a.plan);
    document.getElementById('drawer-subtitle').textContent = `${groupNames(a)} · 并发 ${num(a.usedSlots)}/${countSlots(a.totalSlots)} · ${ago(a.lastUsedAt)}`;

    let recoveryBlock = '';
    if (a.recovery) {
      const chipCls = a.status === 'quota_exhausted' || a.status === 'error' ? 'alert-chip-danger' : 'alert-chip-warn';
      const modelsHtml = (a.recovery.modelLimits || []).map(m => `
        <div class="flex items-center justify-between gap-2 pt-2 mt-2 text-xs" style="border-top: 1px solid rgba(245,158,11,0.2);">
          <span class="font-mono font-semibold">${m.model}</span>
          <span class="tabular-nums whitespace-nowrap">${m.until ? clock(m.until, '', 'duration') + '<br>' + dateString(m.until) : '恢复时间未知'}</span>
        </div>
      `).join('');
      recoveryBlock = `
        <div class="p-3.5 rounded-xl space-y-1 ${chipCls}">
          <div class="flex items-center justify-between gap-2 text-xs font-semibold">
            <span>当前受限与恢复</span>
            <span class="tabular-nums whitespace-nowrap">${a.recovery.badge}</span>
          </div>
          <p class="text-xs opacity-90 recovery-detail">${a.recovery.reason}</p>
          ${a.recovery.until ? `<p class="text-xs tabular-nums">预计恢复 ${dateString(a.recovery.until)}</p>` : ''}
          ${modelsHtml}
        </div>`;
    }

    const maxH = Math.max(...a.hourlyBuckets.map(b => b.count), 1);
    const hourlyBarsHtml = a.hourlyBuckets.map((b, i) => {
      const pct = Math.max(10, Math.round((b.count / maxH) * 100));
      return `<div class="hr-bar" data-hr-idx="${i}"
        style="height:${b.count <= 0 ? 12 : pct}%; background:${b.count <= 0 ? 'var(--bar-idle)' : 'linear-gradient(180deg, #818cf8, #4f46e5)'};"></div>`;
    }).join('');

    const windowsHtml = a.windows.map(w => `
      <div class="p-3 rounded-xl space-y-2" style="background-color: var(--surface-subtle); box-shadow: inset 0 0 0 1px var(--border-hairline);">
        <div class="flex items-center justify-between text-xs">
          <span class="font-semibold">${w.label}</span>
          <span class="font-bold tabular-nums" style="color:${meterTextColor(w.usedPercent)};">已用 ${percent(w.usedPercent)}</span>
        </div>
        <div class="w-full h-1.5 rounded-full meter-track overflow-hidden">
          <div class="h-full rounded-full meter-fill" style="width:${clampPct(w.usedPercent)}%; background:${meterGradient(w.usedPercent)};"></div>
        </div>
        <div class="flex justify-between text-xs tabular-nums" style="color: var(--text-muted);">
          <span>${w.resetAt ? clock(w.resetAt, '重置') : '重置时间未知'}</span>
          <span>${w.resetAt ? dateString(w.resetAt) : ''}</span>
        </div>
        ${w.tokens != null || w.costUsd != null ? `<div class="text-xs tabular-nums">${compact(w.tokens)} Tok · ${formatUsdExact(w.costUsd)}</div>` : ''}
      </div>
    `).join('');

    const creditsHtml = a.resetCredits.items.length
      ? a.resetCredits.items.map((c, idx) => `
          <div class="p-3 rounded-xl flex items-center justify-between gap-2.5" style="background-color: var(--surface-subtle); box-shadow: inset 0 0 0 1px var(--border-hairline);">
            <div class="flex items-center gap-2.5 min-w-0">
              <div class="w-7 h-7 rounded-lg flex items-center justify-center shrink-0 ${urgent(c.expiresInDays) ? 'credit-ticket-warn' : 'credit-ticket'}">
                <svg class="w-3.5 h-3.5" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><rect x="2" y="5" width="20" height="14" rx="2"/><path d="M2 10h20"/></svg>
              </div>
              <div class="min-w-0">
                <div class="text-xs font-semibold truncate">${c.title} #${idx + 1}</div>
                <div class="text-xs tabular-nums truncate" style="color: var(--text-muted);">${c.expiresAt}</div>
              </div>
            </div>
            <span class="px-2 py-0.5 rounded-md text-xs font-semibold tabular-nums shrink-0 whitespace-nowrap ${urgent(c.expiresInDays) ? 'credit-ticket-warn' : 'credit-ticket'}">
              ${c.expiresInDays == null ? '有效期未知' : `剩 ${c.expiresInDays} 天`}
            </span>
          </div>
        `).join('')
      : `<div class="p-3.5 rounded-xl text-center text-xs" style="background-color: var(--surface-subtle); color: var(--text-muted);">${a.resetCredits.availableCount == null ? a.resetCredits.placeholder : a.resetCredits.availableCount > 0 ? '上游未提供单卡明细' : '暂无可用重置卡'}</div>`;

    const fcW = a.forecast.weekly;
    const fcM = a.forecast.monthly;

    const ordQ = a.queue?.ordinary || null;
    const resQ = a.queue?.reserved || null;
    const dwWait = queueWaitingOf(a);
    const queueDrawerBlock = (a.queue && state.snapshot?.showQueues !== false) ? `
      <div class="p-3 rounded-xl space-y-2" style="background-color: var(--surface-subtle); box-shadow: inset 0 0 0 1px var(--border-hairline);">
        <div class="flex items-center justify-between gap-2 text-xs">
          <span class="font-semibold">实时并发与排队</span>
          ${dwWait > 0 ? `<span class="queue-pill tabular-nums"><span class="queue-dot"></span>总排队 ${dwWait}</span>` : `<span style="color:#059669;" class="font-semibold">当前顺畅 · 0 排队</span>`}
        </div>
        <div class="grid grid-cols-2 gap-2 text-xs tabular-nums">
          <div class="p-2.5 rounded-lg" style="background-color: var(--surface-card); box-shadow: inset 0 0 0 1px var(--border-hairline);">
            <div style="color: var(--text-muted);">普通并发池</div>
            <div class="font-bold mt-0.5">执行 ${num(ordQ?.inFlight, 0)} <span class="font-normal" style="color:var(--text-muted);">· 排队</span> <span style="color:${(ordQ?.waiting || 0) > 0 ? '#d97706' : 'var(--text-primary)'};">${num(ordQ?.waiting, 0)}</span></div>
          </div>
          <div class="p-2.5 rounded-lg" style="background-color: var(--surface-card); box-shadow: inset 0 0 0 1px var(--border-hairline);">
            <div style="color: var(--text-muted);">Guardian 预留池</div>
            <div class="font-bold mt-0.5">执行 ${num(resQ?.inFlight, 0)} <span class="font-normal" style="color:var(--text-muted);">· 排队</span> <span style="color:${(resQ?.waiting || 0) > 0 ? '#d97706' : 'var(--text-primary)'};">${num(resQ?.waiting, 0)}</span></div>
          </div>
        </div>
      </div>` : '';

    const s = a.subscription;
    const subVisible = s && (state.snapshot?.subMode || 'full') !== 'hidden';
    const subLeft = subVisible ? daysUntil(s.expiresAt) : null;
    const graceLeft = subVisible ? daysUntil(s.graceEndsAt) : null;
    const periodLabel = s?.billingPeriod === 'monthly' ? '按月计费' : s?.billingPeriod === 'yearly' ? '按年计费' : (s?.billingPeriod || '订阅周期');
    const subDrawerBlock = subVisible ? `
      <div class="p-3 rounded-xl space-y-2" style="background-color: ${s.isDelinquent === true ? 'rgba(239,68,68,0.08)' : 'var(--surface-subtle)'}; box-shadow: inset 0 0 0 1px ${s.isDelinquent === true ? 'rgba(239,68,68,0.32)' : 'var(--border-hairline)'};">
        <div class="flex items-center justify-between gap-2 text-xs">
          <span class="font-semibold">订阅与账单状态</span>
          <span style="color: var(--text-muted);">${s.syncedAt ? (s.stale ? '缓存 · ' : '') + '同步于 ' + dateString(s.syncedAt) : '等待同步'}</span>
        </div>
        ${s.isDelinquent === true ? `
          <div class="p-2.5 rounded-lg text-xs space-y-0.5" style="background: rgba(239,68,68,0.12); color: #dc2626;">
            <div class="font-bold">⚠ 付款逾期${graceLeft != null ? ` · 宽限期剩 ${graceLeft} 天` : ''}</div>
            <div class="tabular-nums">${s.delinquentSince ? '逾期始于 ' + dateString(s.delinquentSince) : ''}${s.graceEndsAt ? (s.delinquentSince ? ' · ' : '') + '宽限截止 ' + dateString(s.graceEndsAt) : ''}</div>
          </div>` : ''}
        <div class="grid grid-cols-2 gap-2 text-xs tabular-nums">
          <div class="p-2.5 rounded-lg" style="background-color: var(--surface-card); box-shadow: inset 0 0 0 1px var(--border-hairline);">
            <div style="color: var(--text-muted);">当前账单周期</div>
            <div class="font-semibold mt-0.5">${shortDate(s.startsAt) || '—'} → ${shortDate(s.expiresAt) || '—'}</div>
            <div class="mt-0.5" style="color: var(--text-muted);">${s.isDelinquent === true ? '已逾期待扣款' : subLeft != null ? `还剩 ${subLeft} 天` : '结束时间未知'}</div>
          </div>
          <div class="p-2.5 rounded-lg" style="background-color: var(--surface-card); box-shadow: inset 0 0 0 1px var(--border-hairline);">
            <div style="color: var(--text-muted);">自动续费</div>
            <div class="font-semibold mt-0.5" style="color:${s.willRenew === true ? '#059669' : s.willRenew === false ? '#d97706' : 'var(--text-primary)'};">${s.willRenew === true ? '已开启自动续费' : s.willRenew === false ? '到期不续费' : '状态未知'}</div>
            <div class="mt-0.5" style="color: var(--text-muted);">${escape(periodLabel)}</div>
          </div>
        </div>
      </div>` : '';

    document.getElementById('drawer-body').innerHTML = `
      ${recoveryBlock}
      ${subDrawerBlock}
      ${queueDrawerBlock}

      <div class="grid grid-cols-2 gap-2.5">
        <div class="p-3 rounded-xl min-w-0" style="background-color: var(--surface-subtle); box-shadow: inset 0 0 0 1px var(--border-hairline);">
          <div class="text-xs whitespace-nowrap" style="color: var(--text-muted);">本周期已用费用</div>
          <div class="text-base sm:text-lg font-bold metric-num mt-1 truncate" style="color:#4f46e5;">${formatUsdExact(a.costUsd)}</div>
        </div>
        <div class="p-3 rounded-xl min-w-0" style="background-color: var(--surface-subtle); box-shadow: inset 0 0 0 1px var(--border-hairline);">
          <div class="text-xs whitespace-nowrap" style="color: var(--text-muted);">本周期请求 · 缓存</div>
          <div class="text-base sm:text-lg font-bold metric-num mt-1 truncate">${num(a.requestCount,0)} <span class="text-xs font-semibold" style="color:#059669;">${a.cacheHitRate}</span></div>
        </div>
      </div>

      <div class="p-3 rounded-xl space-y-2" style="background-color: var(--surface-subtle); box-shadow: inset 0 0 0 1px var(--border-hairline);">
        <div class="flex items-center justify-between gap-2 text-xs">
          <span class="font-semibold whitespace-nowrap">近 24h 活跃</span>
          <span id="drawer-hr-readout" class="tabular-nums truncate" style="color: var(--text-muted);">点按柱条看读数</span>
        </div>
        <div id="drawer-hr-bars" class="w-full flex items-end gap-[2.5px] h-11 pt-1">${hourlyBarsHtml || '<span class="text-xs m-auto" style="color:var(--text-muted)">暂无小时明细</span>'}</div>
        <div class="flex justify-between text-xs tabular-nums" style="color: var(--text-muted);">
          <span>24h前</span><span>12h前</span><span>现在</span>
        </div>
      </div>

      <div class="space-y-2">
        <div class="text-xs font-semibold" style="color: var(--text-muted);">额度窗口</div>
        ${windowsHtml || '<div class="text-xs" style="color:var(--text-muted)">暂无额度窗口</div>'}
      </div>

      <div class="space-y-2">
        <div class="flex items-center justify-between text-xs">
          <span class="font-semibold" style="color: var(--text-muted);">重置卡（${num(a.resetCredits.availableCount)} 张）</span>
          <span style="color: var(--text-muted);">${a.resetCredits.stale ? '缓存 · ' : ''}${a.resetCredits.syncedAt ? '同步于 ' + dateString(a.resetCredits.syncedAt) : a.resetCredits.placeholder}</span>
        </div>
        <div class="space-y-2">${creditsHtml}</div>
      </div>

      <div class="space-y-2">
        <div class="text-xs font-semibold" style="color: var(--text-muted);">周 / 月容量预测</div>
        <div class="grid grid-cols-2 gap-2.5">
          <div class="p-3 rounded-xl space-y-1 min-w-0" style="background-color: var(--surface-subtle); box-shadow: inset 0 0 0 1px var(--border-hairline);">
            <div class="text-xs" style="color: var(--text-muted);">周预测（7天）</div>
            ${fcW.valid
              ? `<div class="text-base font-bold metric-num">${fcW.tokens ?? '—'}</div>
                 <div class="text-xs font-medium tabular-nums" style="color: var(--text-secondary);">等价 ${fcW.usd}${fcW.lowSample ? ' · 样本偏少' : ''}</div>`
              : `<div class="text-xs pt-0.5" style="color: var(--text-muted);">${fcW.reason}</div>`}
          </div>
          <div class="p-3 rounded-xl space-y-1 min-w-0" style="background-color: var(--surface-subtle); box-shadow: inset 0 0 0 1px var(--border-hairline);">
            <div class="text-xs" style="color: var(--text-muted);">月预测（30天）</div>
            ${fcM.valid
              ? `<div class="text-base font-bold metric-num">${fcM.tokens ?? '—'}</div>
                 <div class="text-xs font-medium tabular-nums" style="color: var(--text-secondary);">等价 ${fcM.usd}${fcM.lowSample ? ' · 样本偏少' : ''}</div>`
              : `<div class="text-xs pt-0.5" style="color: var(--text-muted);">${fcM.reason}</div>`}
          </div>
        </div>
      </div>
    `;

    const hrWrap = document.getElementById('drawer-hr-bars');
    const hrReadout = document.getElementById('drawer-hr-readout');
    const updateHrReadout = e => {
      const b = e.target.closest('.hr-bar');
      if (!b) return;
      const item = a.hourlyBuckets[Number(b.dataset.hrIdx)];
      hrReadout.textContent = `${item.label} · ${item.count < 0 ? '—' : item.count + ' 次'}`;
      hrReadout.style.color = 'var(--text-primary)';
    };
    hrWrap.addEventListener('pointerover', updateHrReadout);
    hrWrap.addEventListener('pointerdown', updateHrReadout);
    body.scrollTop = scrollTop;
    if (!a.hourlyBuckets.length) hrReadout.textContent = '';
    hrWrap.addEventListener('pointerleave', e => {
      if (e.pointerType === 'touch' || !a.hourlyBuckets.length) return;
      hrReadout.textContent = '点按柱条看读数';
      hrReadout.style.color = 'var(--text-muted)';
    });
  }

  function setForecastMode(mode) {
    if (state.forecastMode === mode) return;
    state.forecastMode = mode;
    document.getElementById('fc-weekly').setAttribute('data-active', mode === 'weekly');
    document.getElementById('fc-monthly').setAttribute('data-active', mode === 'monthly');
    positionThumb('fc-seg', 'fc-seg-thumb');

    document.querySelectorAll('[data-fc-swap="true"]').forEach(el => el.setAttribute('data-swapping', 'true'));
    clearTimeout(forecastTimer);
    if (reducedMotion()) renderPublic(false);
    else forecastTimer = setTimeout(() => renderPublic(false), 110);
  }

  function toggleTheme() {
    const app = document.getElementById('app');
    const icon = document.getElementById('theme-icon');
    const metaTheme = document.getElementById('meta-theme-color');
    if (state.theme === 'light') {
      state.theme = 'dark';
      app.classList.remove('theme-light');
      app.classList.add('theme-dark');
      if (metaTheme) metaTheme.setAttribute('content', '#0b0d13');
      icon.innerHTML = '<circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41"/>';
    } else {
      state.theme = 'light';
      app.classList.remove('theme-dark');
      app.classList.add('theme-light');
      if (metaTheme) metaTheme.setAttribute('content', '#f4f5f8');
      icon.innerHTML = '<path d="M12 3a6 6 0 0 0 9 9 9 9 0 1 1-9-9Z"/>';
    }
  }


  function showToast(message, error = false) {
    const toast = el('sonner-toast');
    el('toast-text').textContent = message;
    toast.dataset.error = String(error);
    toast.querySelector('path').setAttribute('d', error ? 'M6 6l12 12M18 6L6 18' : 'M20 6 9 17l-5-5');
    toast.dataset.visible = 'true';
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => toast.dataset.visible = 'false', error ? 4600 : 2300);
  }

  function updateSiteTitle(title) {
    const value = text(title).trim() || 'CPR 账号池全景';
    document.title = state.admin ? '管理设置 · ' + value : value;
    el('site-title').textContent = value;
    el('site-title-mobile').textContent = value === 'CPR 账号池全景' ? 'CPR 号池' : value;
    el('site-title-mobile').title = value;
  }

  window.showToast = showToast;
  window.updateSiteTitle = updateSiteTitle;

  function renderStatus() {
    const s = state.snapshot;
    const ready = !!parseTime(s?.updatedAt);
    const warning = state.offline || (s?.configured && (s.stale || s.partial));
    const waiting = !!warning || !s?.configured || !ready;
    el('pool-badge').dataset.waiting = String(waiting);
    el('pool-state').textContent = state.offline ? '连接中断' : !s?.configured ? '待配置'
      : s.stale ? (ready ? '缓存数据' : '同步异常') : s.partial ? '部分更新' : ready ? '运行正常' : '同步中';

    const lastSync = accounts.reduce((max, a) => Math.max(max, parseTime(a.resetCredits.syncedAt)), 0);
    const creditText = lastSync ? '最近同步 ' + clock(new Date(lastSync).toISOString(), '', 'ago') : '等待同步';
    const frequency = finite(s?.creditHours) ?? 24;
    el('sync-status-line').innerHTML = ready
      ? `<span>账号与并发 · ${clock(s.updatedAt, '', 'ago')}同步</span>
         <span class="opacity-40">/</span>
         <span>重置卡缓存 · ${creditText}（每${frequency}h错峰）</span>`
      : state.offline ? '暂时无法连接看板服务' : s?.configured ? '等待上游数据' : '等待管理员连接 CPR';

    const status = el('public-status');
    let message = '';
    if (state.offline || (s?.configured && s.stale)) {
      message = ready ? `同步暂不可用，正在显示 ${dateString(s.updatedAt)} 的缓存。` : '暂时无法取得最新数据，稍后将自动重试。';
    } else if (!s?.configured) {
      message = '尚未配置 CPR 连接。管理员可前往 <a href="/admin">管理设置</a> 接入账号池。';
    } else if (!ready) {
      message = '正在同步账号与网关数据，完成后会自动更新。';
    } else {
      if (s.partial) message += '部分指标或预测暂未更新，已保留可用数据。';
      if (s.limited) message += '仅展示公开分组，全站网关统计已隐藏。';
      if (!accounts.length) message += '当前没有公开的账号。';
    }
    status.innerHTML = message;
    status.hidden = !message;
    status.dataset.warn = String(!!warning);
  }

  async function refresh(manual = false) {
    if (busy) return;
    busy = true;
    clearTimeout(refreshTimer);
    const controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), 12000);
    const initial = !state.snapshot;
    try {
      const response = await fetch('/api/dashboard', {
        signal: controller.signal, cache: 'no-store', credentials: 'omit',
        headers: { Accept: 'application/json' }
      });
      if (!response.ok) throw new Error('dashboard');
      const snapshot = await response.json();
      if (!snapshot || typeof snapshot.configured !== 'boolean') throw new Error('snapshot');
      normalizeSnapshot(snapshot);
      state.snapshot = snapshot;
      state.offline = false;
      if (!state.admin || initial && !el('cfg-title')?.value) updateSiteTitle(snapshot.title);
      renderStatus();
      if (!state.admin) {
        setChartMetrics();
        renderTimeline(true);
        if (state.chartMode === 'traffic') renderTrafficChart();
        renderPublic(initial);
      }
      if (manual && !state.admin) showToast(snapshot.stale ? '已读取上次同步的缓存' : '已读取最新看板缓存');
    } catch (error) {
      state.offline = true;
      if (initial) {
        normalizeSnapshot({});
        if (!state.admin) {
          setChartMetrics();
          renderTimeline(true);
          renderPublic(true);
        }
      }
      renderStatus();
      if (manual && !state.admin) showToast('刷新失败，稍后将自动重试', true);
    } finally {
      clearTimeout(timeout);
      busy = false;
      const interval = state.snapshot?.configured && !state.snapshot.updatedAt ? 3
        : Math.min(300, Math.max(3, finite(state.snapshot?.cacheSeconds) || 5));
      if (!document.hidden && !state.admin) refreshTimer = setTimeout(refresh, interval * 1000);
    }
  }

  const positionSliders = () => {
    positionThumb('view-seg', 'view-seg-thumb');
    if (!state.admin) {
      positionThumb('fc-seg', 'fc-seg-thumb');
      positionThumb('chart-seg', 'chart-seg-thumb');
    }
  };

  function setup() {
    try {
      if (localStorage.getItem('cpr-dash-theme') === 'dark') toggleTheme();
    } catch { /* Storage disabled */ }
    el('theme-toggle-btn').addEventListener('click', () => {
      toggleTheme();
      try { localStorage.setItem('cpr-dash-theme', state.theme); } catch { /* Session only */ }
    });
    el('refresh-button').addEventListener('click', () => {
      if (!reducedMotion()) {
        el('refresh-icon').animate?.(
          [{ transform: 'rotate(0deg)' }, { transform: 'rotate(360deg)' }],
          { duration: 420, easing: 'cubic-bezier(0.23, 1, 0.32, 1)' }
        );
      }
      if (state.admin) window.refreshAdmin?.();
      refresh(true);
    });
    for (const view of ['public', 'admin']) {
      const active = state.admin === (view === 'admin');
      el('nav-' + view).dataset.active = String(active);
      if (active) el('nav-' + view).setAttribute('aria-current', 'page');
      el('view-' + view)?.classList.toggle('hidden', !active);
      el('nav-' + view).addEventListener('click', () => {
        if (!active) location.assign(view === 'admin' ? '/admin' : '/');
      });
    }
    if (!state.admin) {
      for (const mode of ['health','traffic']) el('chart-' + mode).addEventListener('click', () => setChartMode(mode));
      for (const mode of ['weekly','monthly']) el('fc-' + mode).addEventListener('click', () => setForecastMode(mode));
      el('search-input').addEventListener('input', () => renderPublic());
      el('sort-select').addEventListener('change', () => renderPublic());
      el('group-tabs').addEventListener('click', event => {
        const tab = event.target.closest('[data-group]');
        if (!tab) return;
        state.selectedGroup = tab.dataset.group;
        renderPublic();
        const active = el('group-tabs').querySelector('[aria-pressed="true"]');
        active?.focus({ preventScroll: true });
        active?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
      });
      el('view-public').addEventListener('click', event => {
        const card = event.target.closest('[data-account]');
        if (card) openDrawer(card.dataset.account);
      });
      el('view-public').addEventListener('keydown', event => {
        if (event.key !== 'Enter' && event.key !== ' ') return;
        const card = event.target.closest('[data-account]');
        if (!card) return;
        event.preventDefault();
        openDrawer(card.dataset.account);
      });
      el('drawer-scrim').addEventListener('click', closeDrawer);
      el('close-drawer').addEventListener('click', closeDrawer);
      el('detail-drawer').addEventListener('keydown', event => {
        if (event.key === 'Tab') {
          event.preventDefault();
          el('close-drawer').focus();
        }
      });
      let touchStart = null;
      el('detail-drawer').addEventListener('touchstart', event => {
        touchStart = event.target.closest('#drawer-body') ? null : event.touches[0]?.clientY;
      }, { passive: true });
      el('detail-drawer').addEventListener('touchend', event => {
        if (touchStart != null && window.innerWidth < 640 && event.changedTouches[0]?.clientY - touchStart > 70) closeDrawer();
        touchStart = null;
      }, { passive: true });
      document.addEventListener('visibilitychange', () => {
        clearTimeout(refreshTimer);
        if (!document.hidden) refresh();
      });
      window.addEventListener('pageshow', e => { if (e.persisted) refresh(); });
    }
    requestAnimationFrame(positionSliders);
    window.addEventListener('resize', () => {
      if (!state.admin && timeline.length) renderTimeline();
      positionSliders();
    });
    setInterval(() => { if (!document.hidden) updateClocks(); }, 1000);
    refresh();
  }

  setup();
})();
