"""Small, self-contained CPR 3.70 test upstream. Never connects to a provider.

Set FAKE_CPR_KEY to a synthetic secret. GET /_stats returns aggregate route
counts only. For outage tests set FAKE_CPR_FAILURE_FILE to a test-owned file
and write * or one full path per line into it. Remove the file to recover.
"""
import argparse
from collections import Counter
from datetime import datetime, timedelta, timezone
from hmac import compare_digest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import math
import os
from pathlib import Path
from threading import Lock
from urllib.parse import parse_qs, urlsplit

TZ = timezone(timedelta(hours=8))
BASE = "/api/admin"
GROUPS = [
    {"id": group_id, "name": name, "color": color, "enabled": True}
    for group_id, name, color in [
        ("grp_pro", "Pro20x", "#7C3AEDFF"), ("grp_plus", "Plus", "#0EA5E9FF"),
        ("grp_comm", "群友", "#3B82F6FF"), ("grp_test", "测试", "#EF4444FF"),
    ]
]
# Group index, display name, email, plan, state, occupied/capacity, usage,
# cost, requests, hit percentage, minutes since last use, utilization,
# credit expiry days, weekly tokens and dollars.
LONG_EMAIL = "operations+" + "a" * 48 + "@" + "b" * 43 + ".example"
ROWS = [
    (0, "主力 Pro-A", "alice@pro.demo", "Pro", "normal", 1, 3, 153700000, 112.40, 1184, 95.8, 2, 5, [5, 19], 3100000000, 2187),
    (0, "主力 Pro-B", "beta@pro.demo", "Pro", "rate_limited", 2, 3, 152000000, 214.85, 1492, 94.1, 1, 8, [12], 1900000000, 2866),
    (0, "主力 Pro-C", None, "Pro", "normal", 0, 3, 110300000, 91.52, 820, 92.5, 9, 4, [3, 24], None, None),
    (0, "轻量 ProLite", "delta@lite.demo", "ProLite", "normal", 0, 3, 143700000, 71.58, 936, 96.7, 2, 8, [14], 1800000000, 895),
    (1, "常规 Plus-1", "plus@mail.demo", "Plus", "quota_paused", 0, 1, 14000000, 21.77, 312, 91.0, 7, 20, [], 73800000, 109),
    (2, "高并发车队号", LONG_EMAIL, "Business Premium", "normal", 15, 50, 1200000000, 1045.10, 13261, 96.9, 1, 39, [9, 28], 3100000000, 2680),
    (3, "内部测试号", "test@lab.demo", "Pro", "normal", 0, 3, 1100, 0.02, 3, 0, 120, 0, [21], None, None),
]
SUMMARY = dict(total=len(ROWS), normal=5, quotaPaused=1, quotaExhausted=0,
               rateLimited=1, disabled=0, error=0)
COUNT = Counter()
LOCK = Lock()
STARTED = datetime.now(TZ).replace(microsecond=0)


def iso(value):
    return value.astimezone(timezone.utc).isoformat().replace("+00:00", "Z")


def parse_time(value):
    return datetime.fromisoformat(value.replace("Z", "+00:00")).astimezone(TZ)


def next_reset(now, duration):
    """Anchor the countdown between refreshes and roll to a new cycle on expiry."""
    return STARTED + duration * (1 + (now - STARTED) // duration)


def analytics(now):
    return dict(state="ready", coverageStart=iso(now.replace(hour=0, minute=0, second=0)),
                coverageEnd=iso(now), generatedAt=iso(now), lagSeconds=0,
                percentilesApproximate=True, schemaVersion=1, histogramVersion=1)


def page(items, query):
    num = int(query.get("page", 1))
    size = int(query.get("pageSize", 50))
    if num < 1 or not 1 <= size <= 200:
        raise ValueError("pagination")
    return dict(items=items[(num - 1) * size:num * size],
                page=dict(page=num, pageSize=size, total=len(items),
                          totalPages=math.ceil(len(items) / size)))


def costs(usd):
    return [dict(currency="USD", estimatedAmount=f"{usd:.2f}", estimatedAmountDisplay=f"${usd:.2f}")]


def hourly(i, start):
    count = round(ROWS[i-1][9] / 80 * (1.2 + math.sin((start.hour + 2*i) * 0.61)))
    return dict(bucketStart=iso(start), requestCount=count,
                label=f"{start:%m-%d %H:%M}–{start+timedelta(hours=1):%H:%M} · {count} 次请求")


def buckets(i, now):
    hour = now.replace(minute=0, second=0, microsecond=0)
    return [hourly(i, hour - timedelta(hours=n)) for n in range(23, -1, -1)]


def account(i, now):
    (group, name, email, plan, state, used, limit, tokens, usd, requests,
     hit, minutes, percent, _, _, _) = ROWS[i-1]
    last = now - timedelta(minutes=minutes)
    inputs = round(tokens * .95)
    counts = dict(requestCount=requests, totalTokens=tokens,
                  inputTokens=inputs, outputTokens=tokens-inputs,
                  cachedInputTokens=round(inputs * hit / 100))
    usage = dict(**counts, windowKind="weekly", costs=costs(usd), lastUsedAt=iso(last),
                 lastUsedAtFullDisplay=f"{last:%Y-%m-%d %H:%M:%S}",
                 costEstimateStatus="known", models=[], knownCostCount=requests,
                 partialCostCount=0, unknownCostCount=0, cacheWriteInputTokens=0)
    reset = next_reset(now, timedelta(days=6, hours=18-i))
    quota = dict(modelRateLimits=[], pausedWindows=[], refreshedAt=iso(last), credits=None,
                 limitReached=False, rateLimitedUntil=None, rateLimitReason=None,
                 recoveryProbeRequired=False, protectionRules=[], windows=[])
    quota["windows"].append(dict(
        key="secondary", group="codex", accountWide=True, role="secondary",
        labelDisplay="周通用额度", windowLabelDisplay="周通用额度", windowSeconds=604800,
        usedPercent=percent, usedPercentDisplay=f"{percent}%", limitReached=False,
        resetAt=iso(reset), resetAtDisplay=f"{reset:%Y-%m-%d %H:%M}", stale=False,
        # Some accounts only have hourly observations in dashboard/diagnostics.
        localUsage=dict(**counts, requestBuckets=buckets(i, now) if i in (2, 5, 6) else [])))
    if state == "rate_limited":
        until = next_reset(now, timedelta(minutes=14, seconds=22))
        quota["modelRateLimits"] = [
            dict(model="gpt-6.3-astra", until=iso(until), untilDisplay=f"{until:%Y-%m-%d %H:%M}")
        ]
    if state == "quota_paused":
        quota["pausedWindows"] = ["primary"]
        reset5 = next_reset(now, timedelta(hours=3, minutes=24))
        quota["windows"].insert(0, dict(
            key="primary", group="codex", accountWide=True, role="primary",
            windowSeconds=18000, labelDisplay="5小时窗口", windowLabelDisplay="5小时窗口",
            usedPercent=95, usedPercentDisplay="95%", limitReached=False, stale=False,
            resetAt=iso(reset5), resetAtDisplay=f"{reset5:%Y-%m-%d %H:%M}",
            localUsage=dict(totalTokens=6300000, requestCount=140, requestBuckets=[])))
    return dict(
        id=f"demo-{i}", name=name, email=email, groups=[GROUPS[group]], status=state,
        provider="openai", enabled=True, planType=plan.lower(), planTypeDisplay=plan,
        authenticationKind="oauth", notes="PRIVATE-NOTE-FIXTURE", accountId=f"PRIVATE-PROVIDER-{i}",
        resourceRef=f"PRIVATE-RESOURCE-{i}", userId=f"PRIVATE-USER-{i}", hasRefreshToken=True,
        concurrencyLimit=limit, capacity=dict(usedSlots=used, totalSlots=limit),
        capabilities=dict(resetCredits=True, quotaForecast=True, quota=True, subscription=True,
                          credentialRefresh=True, consumeResetCredit=True),
        quota=quota, usage=usage, addedAt=iso(STARTED - timedelta(days=50)), updatedAt=iso(last))


def forecast(i, now):
    row = account(i, now)
    weekly = row["quota"]["windows"][-1]
    tokens, usd = ROWS[i-1][-2:]
    reason = None
    if i == 3:
        reason = "有效额度进度不足 5 个百分点或采样边界无效"
    if i == 7:
        reason = "本周期没有网关用量记录，无法预测额度"
    projections = {}
    for period, days in (("weekly", 7), ("monthly", 30)):
        num_tokens = round(tokens * days / 7) if tokens is not None else None
        amount = round(usd * days / 7, 2) if usd is not None else None
        projections[period] = dict(
            period=period, targetDays=days, extrapolated=days == 30,
            unavailableReason=reason, lowSample=i in (1, 2, 4),
            incompleteCost=False, incompleteTokens=False, estimatedTokens=num_tokens,
            estimatedUsd=amount, estimatedTokensDisplay=str(num_tokens or "—"),
            estimatedUsdDisplay=f"${amount:.2f}" if amount is not None else "—",
            source=dict(label=weekly["labelDisplay"], usedPercent=weekly["usedPercent"],
                        usedPercentDisplay=weekly["usedPercentDisplay"], resetAt=weekly["resetAt"],
                        observedAt=row["quota"]["refreshedAt"], tokensDisplay=str(ROWS[i-1][7]),
                        usdDisplay=f"${ROWS[i-1][8]:.2f}"))
    # v3.70 uses arrays. Exercise the explicitly supported map variant too.
    return dict(accountId=row["id"], generatedAt=iso(now),
                forecasts=list(projections.values()) if i % 2 else projections)


def credits(i):
    results = []
    for days in ROWS[i-1][13]:
        expiry = STARTED + timedelta(days=days, minutes=-1)
        results.append(dict(id=f"PRIVATE-CREDIT-{i}-{days}", title="周额度重置卡",
                            status="available", resetType="weekly", expiresAt=iso(expiry),
                            expiresAtDisplay=f"{expiry:%Y-%m-%d %H:%M:%S}"))
    return dict(availableCount=len(results), credits=results)


def dashboard(now):
    start = now.replace(hour=0, minute=0, second=0, microsecond=0)
    points, traffic = [], []
    for index in range(96):
        stamp = start + timedelta(minutes=index * 15)
        rpm = 42.8 if index == 46 else max(4.2, 14 + math.sin((index-16)/14)*12
                                           + (15 if 36 < index < 52 else 0) + index*29 % 9 - 4)
        minutes = min(15, max(0, (now-stamp).total_seconds()/60))
        count = round(rpm * minutes)
        failed = min(count, 2 if index % 7 == 0 else int(index % 5 == 0))
        if index in (18, 40, 51):
            failed = max(failed, math.ceil(count * .08))
        elif index == 39:
            failed = count = 21 if count else 0
        status = ("future" if not minutes else "unavailable" if failed == count and count >= 3
                  else "unstable" if count and failed/count > .05 else "stable" if count else "no_data")
        label = f"{stamp:%H:%M}"
        points.append(dict(bucketStart=iso(stamp), time=label, status=status,
                           successRequests=count-failed, failedRequests=failed, incompleteRequests=0,
                           cancelledRequests=0, callerErrorRequests=0,
                           reliabilityDisplay=f"{(1-failed/count):.2%}" if count else "—"))
        if minutes:
            traffic.append(dict(bucket=iso(stamp), time=label, label=label, requestsValue=count,
                                tokensValue=(count-failed)*206666, errorsValue=failed,
                                cacheHitRateValue=.962, outputThroughputP50=34))
    ok = sum(p["successRequests"] for p in points)
    failed = sum(p["failedRequests"] for p in points)
    accounts = []
    for i in range(1, 5):
        row = account(i, now)
        accounts.append(dict(id=row["id"], provider="openai", email=row["email"],
                             requestBuckets=buckets(i, now), requestCount=row["usage"]["requestCount"],
                             usageWindow=row["quota"]["windows"][-1], lastUsedAt=row["usage"]["lastUsedAt"]))
    info = analytics(now)
    return dict(
        analytics=info, asOf=iso(now), asOfDisplay=f"{now:%Y-%m-%d %H:%M:%S}",
        cards=dict(
            credentials=dict(totalValue=7, availableValue=6, unavailableValue=1),
            traffic=dict(todayRequestsValue=25100, yesterdayRequestsValue=22004, totalRequests="111K"),
            tokens=dict(todayTokensValue=3300000000, yesterdayTokensValue=2800000000,
                        totalBillingAmountUsd="5700.00"),
            cache=dict(todayHitRateValue=.962, averageFirstTokenLatencyMs="1.14 s")),
        capacityInfo=dict(usedSlots=18, totalSlots=65, availableSlots=47, maxConcurrentPerAccount=3),
        poolSummary=SUMMARY, accountUsage=accounts, usageRecords=[],
        healthTimeline=dict(points=points, successRequests=ok, failedRequests=failed,
                            incompleteRequests=0, cancelledRequests=0, callerErrorRequests=0),
        trend=dict(analytics=info, kind="usage", points=traffic, summary=[]))


def usage(query, now):
    if "startTime" in query and "endTime" in query:
        interval = parse_time(query["endTime"]) - parse_time(query["startTime"])
        short = interval <= timedelta(seconds=60)
        previous = not short
    else:
        short = False
        previous = now.date() < datetime.now(TZ).date()
    requests, tokens, usd = ((19, 2194000, .22) if short else
                             (22004, 2800000000, 1248.66) if previous else
                             (25100, 3300000000, 1478.42))
    return dict(analytics=analytics(now), averageLatencyMsValue=2543,
                logicalRequests=dict(requestCount=requests, totalTokens=tokens,
                                     inputTokens=round(tokens*.95), cachedInputTokens=round(tokens*.95*.962)),
                attempts=dict(attemptCount=requests, costs=costs(usd),
                              costCoverage=dict(known=requests, partial=0, unknown=0, notBillable=0)))


def dispatch(path, query):
    now = datetime.now(TZ).replace(microsecond=0)
    if "asOf" in query:
        now = datetime.fromtimestamp(int(query["asOf"]) / 1000, TZ)
    if path == "/accounts":
        return dict(**page([account(i, now) for i in range(1, len(ROWS)+1)], query), summary=SUMMARY)
    if path == "/account-groups/options":
        return page(GROUPS, query)
    if path in ("/accounts/reset-credits", "/accounts/quota-forecast"):
        i = int(query["accountId"].removeprefix("demo-"))
        if query["accountId"] != f"demo-{i}" or not 1 <= i <= len(ROWS):
            return None
        return credits(i) if path.endswith("reset-credits") else forecast(i, now)
    if path == "/dashboard/summary":
        return dashboard(now)
    if path == "/usage/records/summary":
        return usage(query, now)
    if path == "/usage/insights/performance" and query.get("metric") == "throughput":
        return dict(analytics=analytics(now), granularity="15m", metric="throughput",
                    data=dict(summary=dict(p10=19, p50=34, p90=56), points=[]))
    if path == "/usage/insights/diagnostics" and query.get("dimension") == "account":
        stamp = parse_time(query["startTime"])
        return dict(analytics=analytics(now), dimension="account", items=[
            dict(key=f"demo-{i}", requestCount=hourly(i, stamp)["requestCount"],
                 successCount=hourly(i, stamp)["requestCount"]) for i in range(1, len(ROWS)+1)
        ])
    return None


class FakeHandler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def send_json(self, status, payload):
        raw = json.dumps(payload, ensure_ascii=False, separators=(",", ":")).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.send_header("Cache-Control", "no-store")
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        parsed = urlsplit(self.path)
        if parsed.path == "/_stats":
            with LOCK:
                counts = dict(COUNT)
            return self.send_json(200, counts)
        if not compare_digest(self.headers.get("x-api-key", "").encode(), self.server.key):
            return self.send_json(401, dict(code=40103, message="管理密钥无效"))
        if not parsed.path.startswith(BASE + "/"):
            return self.send_json(404, dict(code=40401, message="未知接口"))
        # Never log or store caller-supplied secrets or query strings.
        path = parsed.path[len(BASE):]
        fail = self.server.fail_file
        if fail and fail.is_file():
            errors = fail.read_text().splitlines()
            if "*" in errors or parsed.path in errors:
                return self.send_json(503, dict(code=50301, message="模拟 CPR 暂时不可用"))
        try:
            query = {k: v[0] for k, v in parse_qs(parsed.query).items()}
            data = dispatch(path, query)
        except (KeyError, ValueError, OverflowError):
            return self.send_json(400, dict(code=40001, message="请求参数不合法"))
        if data is None:
            return self.send_json(404, dict(code=40401, message="未知接口或账号"))
        with LOCK:
            COUNT[parsed.path] += 1
        return self.send_json(200, dict(code=200, message="OK", data=data))


if __name__ == "__main__":
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--bind", default="127.0.0.1")
    cli.add_argument("--port", default=8099, type=int)
    args = cli.parse_args()
    key = os.getenv("FAKE_CPR_KEY")
    if not key:
        cli.error("Set FAKE_CPR_KEY to a test-only value.")
    failure_file = os.getenv("FAKE_CPR_FAILURE_FILE")
    with ThreadingHTTPServer((args.bind, args.port), FakeHandler) as server:
        server.key = key.encode()
        server.fail_file = Path(failure_file) if failure_file else None
        server.serve_forever()
