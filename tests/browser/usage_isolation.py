"""Check independent summary/timeline delivery in the generated Models page."""
import argparse
from pathlib import Path
import re
from urllib.parse import parse_qs, urlsplit

from logs_isolation import serve
from playwright.sync_api import expect, sync_playwright


def check(browser, origin, ui, width, screenshots):
    page = browser.new_page(locale="en-US", timezone_id="Asia/Taipei",
                            viewport={"width": width, "height": 950 if width > 375 else 830})
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    queries, index_reads = [], []
    phase = "chart-http"
    row = {
        "day": "2026-12-03T18:00:00Z", "role": "planner", "modelId": "fixture-model",
        "providerId": "fixture-provider", "apiModelName": "Synthetic model", "calls": 7,
        "inputTokens": 700, "outputTokens": 70, "reportedInputTokens": 700, "reportedOutputTokens": 70,
        "reportedUsageCalls": 7, "cacheReadInputTokens": 350, "cacheReadKnownCalls": 7,
        "cacheWriteInputTokens": 70, "cacheWriteKnownCalls": 7, "cacheKnownCalls": 7,
        "cacheRateInputTokens": 700, "cacheRateReadTokens": 350, "cacheRateKnownCalls": 7,
        "ordinaryInputTokens": 280, "estimatedUsd": 0.07, "ordinaryInputUsd": 0.04,
        "cacheReadUsd": 0.01, "cacheWriteUsd": 0.01, "outputUsd": 0.01, "pricedCalls": 7,
        "partialPricedCalls": 0, "durationMs": 120,
    }

    def reply(route):
        url = urlsplit(route.request.url)
        if url.path == "/api/auth/session":
            return route.fulfill(json={"ok": True})
        if url.path == "/api/models":
            return route.fulfill(json={"providers": [], "models": [], "routes": []})
        if url.path == "/api/model-protocols":
            return route.fulfill(json=[])
        if url.path == "/api/embedding-index":
            index_reads.append(url.path)
            return route.fulfill(json={"state": "unconfigured", "coverage": {"eligible": 0, "indexed": 0, "pending": 0},
                                       "retained": {"generations": 0, "vectors": 0}})
        assert url.path == "/api/usage", url.path
        query = parse_qs(url.query)
        chart = "bucket" in query
        queries.append((phase, query))
        if phase == "chart-transport" and chart:
            return route.abort("failed")
        if (phase == "chart-http" and chart) or (phase == "summary-http" and not chart) or phase == "both-fail":
            return route.fulfill(status=503, json={"error": "Synthetic fixture"})
        return route.fulfill(json=[] if phase == "empty" else [row],
                             headers={"X-Usage-Incomplete": "true"} if phase == "summary-http" else {})

    page.route(f"{origin}/models", lambda route: route.fulfill(path=ui / "200.html"))
    page.route(f"{origin}/api/**", reply)
    page.goto(f"{origin}/models")
    page.get_by_role("button", name="Usage & costs", exact=True).click()
    refresh = page.get_by_role("button", name="Refresh", exact=True)
    summary = page.get_by_role("region", name="Usage summary")
    timeline = page.get_by_role("region", name="Token usage over time")
    summary_failed = page.get_by_text("Could not load the usage summary", exact=True)
    chart_failed = page.get_by_text("Could not load the token timeline", exact=True)
    summary_empty = page.get_by_text("No recorded model usage yet.", exact=True)
    chart_empty = page.get_by_text("No usage in this range", exact=True)
    expected_tokens = timeline.get_by_role("img", name=re.compile(r"700"))
    expect(page.locator('.usage-stat-value[title="7"]')).to_be_visible()
    expect(chart_failed).to_be_visible()
    expect(summary_empty).to_have_count(0)
    expect(chart_empty).to_have_count(0)
    assert page.evaluate("document.documentElement.scrollWidth === innerWidth")
    if screenshots and width > 375:
        summary.evaluate("e => e.scrollIntoView({block:'start'})")
        page.screenshot(path=screenshots / "usage-desktop.png", animations="disabled")

    for phase in ("summary-http", "chart-transport", "both-fail", "empty", "recovered"):
        expect(refresh).to_be_enabled()
        refresh.click()
        expect(refresh).to_be_enabled()
        if phase == "summary-http":
            expect(summary_failed).to_be_visible()
            expect(expected_tokens).to_be_visible()
            expect(timeline.get_by_text("Some older records", exact=False)).to_be_visible()
            expect(summary_empty).to_have_count(0)
            if screenshots and width == 375:
                page.get_by_role("button", name="Bar", exact=True).click()
                expected_tokens.scroll_into_view_if_needed()
                summary.evaluate("e => e.scrollIntoView({block:'start'})")
                page.screenshot(path=screenshots / "usage-mobile.png", animations="disabled")
        if phase == "chart-transport":
            expect(chart_failed).to_be_visible()
            expect(summary.locator('.usage-stat-value[title="7"]')).to_be_visible()
            expect(chart_empty).to_have_count(0)
        if phase == "both-fail":
            expect(summary_failed).to_be_visible()
            expect(chart_failed).to_be_visible()
            expect(summary_empty).to_have_count(0)
            expect(chart_empty).to_have_count(0)
        if phase == "empty":
            expect(summary_empty).to_be_visible()
            expect(chart_empty).to_be_visible()
            expect(summary_failed).to_have_count(0)
            expect(chart_failed).to_have_count(0)
        if phase == "recovered":
            expect(expected_tokens).to_be_visible()
            expect(summary.locator('.usage-stat-value[title="7"]')).to_be_visible()
            expect(summary_failed).to_have_count(0)
            expect(chart_failed).to_have_count(0)
    for _, query in queries:
        assert query.get("timeZone") == (["Asia/Taipei"] if "bucket" in query else None)
    assert len(index_reads) == 1, index_reads
    assert not errors, errors
    page.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("ui", type=Path)
    parser.add_argument("--chromium")
    parser.add_argument("--screenshots", type=Path)
    args = parser.parse_args()
    if args.screenshots:
        args.screenshots.mkdir(parents=True, exist_ok=True)
    with serve(args.ui) as origin, sync_playwright() as driver:
        browser = driver.chromium.launch(executable_path=args.chromium, chromium_sandbox=True)
        for width in (1440, 375):
            check(browser, origin, args.ui, width, args.screenshots)
    print("PASS: summary and timeline independently report success, failure, empty, and recovery")
