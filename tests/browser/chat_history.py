"""Test the generated Chat UI with the Go timeout response fixture.

Run after nuxt generate: python tests/browser/chat_history.py .output/public
"""
import argparse
import json
import re
from datetime import datetime, timezone
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

from logs_isolation import serve
from playwright.sync_api import expect, sync_playwright

FIXTURE = Path(__file__).resolve().parents[2] / "backend/internal/app/testdata/remote-history-source.json"


def check(browser, origin, ui, width, screenshots):
    payload = json.loads(FIXTURE.read_text())
    timed_out = next(case["body"] for case in payload["cases"] if case["mode"] == "timeout")
    scene = dict(payload["scene"], name="Synthetic group", avatarUrl=None)
    initial = {"items": payload["retained"], "coverage": "partial", "reason": "local_history_window"}
    phase = "initial"
    page = browser.new_page(locale="en-US", timezone_id="UTC", color_scheme="dark",
                            viewport={"width": width, "height": 900 if width > 375 else 830})
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.clock.set_fixed_time(datetime(2026, 12, 4, 1, 10, tzinfo=timezone.utc))

    def reply(route):
        url = urlsplit(route.request.url)
        if url.path == "/api/auth/session":
            return route.fulfill(json={"ok": True})
        if url.path == "/api/simulations":
            return route.fulfill(json={"id": "synthetic"})
        if url.path == "/api/scenes":
            return route.fulfill(json=[scene])
        assert url.path == "/api/scenes/fixture/history", url.path
        if parse_qs(url.query).get("source") == ["local"] or phase == "initial":
            return route.fulfill(json=initial)
        if phase == "platform-timeout":
            return route.fulfill(json=timed_out)
        if phase == "transport":
            return route.abort("failed")
        return route.fulfill(json={"items": [], "coverage": "unavailable", "reason": "context_cancelled"})

    page.route(f"{origin}/chat", lambda route: route.fulfill(path=ui / "200.html"))
    page.route(f"{origin}/api/**", reply)
    page.goto(f"{origin}/chat")
    page.get_by_role("button", name=re.compile("Synthetic group")).click()
    transcript = page.locator('[aria-label="Conversation transcript"]')
    refresh = page.get_by_role("button", name="Refresh", exact=True)
    expect(transcript.get_by_text("Retained sensitive synthetic text", exact=True)).to_be_visible()
    expect(refresh).to_be_enabled()

    phase = "platform-timeout"
    page.clock.set_fixed_time(datetime(2026, 12, 4, 1, 20, tzinfo=timezone.utc))
    refresh.click()
    expect(transcript.get_by_text("New local arrival", exact=True)).to_be_visible()
    expect(transcript.get_by_text("Fresh local body", exact=True)).to_be_visible()
    expect(transcript.get_by_text("Retained sensitive synthetic text", exact=True)).to_have_count(0)
    expect(page.get_by_text("Platform history is unavailable. Showing locally retained messages.", exact=True)).to_be_visible()
    expect(page.get_by_text(re.compile(r"Local messages updated at 01:20|Local messages updated at 1:20"))).to_be_visible()
    assert page.evaluate("document.documentElement.scrollWidth === innerWidth")
    if screenshots:
        page.screenshot(path=screenshots / f"chat-history-{width}.png", animations="disabled")
    if width == 375:
        page.get_by_role("button", name="Back to conversations").click()
    expect(page.get_by_role("button", name=re.compile("Synthetic group.*Fresh local body", re.S))).to_be_visible()
    if width == 375:
        page.get_by_role("button", name=re.compile("Synthetic group")).click()
        expect(refresh).to_be_enabled()

    page.clock.set_fixed_time(datetime(2026, 12, 4, 1, 30, tzinfo=timezone.utc))
    for phase in ("transport", "ambiguous-empty"):
        refresh.click()
        expect(refresh).to_be_enabled()
        expect(page.get_by_text(re.compile(r"Refresh failed · showing snapshot from 0?1:20"))).to_be_visible()
        expect(transcript.get_by_text("New local arrival", exact=True)).to_be_visible()
    assert not errors, errors
    page.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("ui", type=Path)
    parser.add_argument("--chromium")
    parser.add_argument("--screenshots", type=Path)
    args = parser.parse_args()
    with serve(args.ui) as origin, sync_playwright() as driver:
        browser = driver.chromium.launch(executable_path=args.chromium, chromium_sandbox=True)
        for width in (1440, 375):
            check(browser, origin, args.ui, width, args.screenshots)
        print("PASS: desktop and mobile apply fresh local rows on a platform timeout; preserve the snapshot on transport failure")
