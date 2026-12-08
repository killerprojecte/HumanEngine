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


def check_paging(browser, origin, ui, width, screenshots):
    scene = dict(json.loads(FIXTURE.read_text())["scene"], name="Synthetic paging group")
    calls = []
    initial = [
        {
            "id": f"message-{index}", "sceneId": "fixture", "senderId": "synthetic-person",
            "senderDisplayName": "Synthetic person", "origin": "history", "status": "available",
            "sentAt": f"2026-12-04T{index // 60:02}:{index % 60:02}:00.000Z",
            "receivedAt": "2026-12-04T01:10:00.000Z",
            "parts": [{"type": "text", "text": f"Synthetic history message {index}"}],
        }
        for index in range(72)
    ]
    page = browser.new_page(locale="en-US", timezone_id="UTC", color_scheme="dark",
                            viewport={"width": width, "height": 900 if width > 375 else 830},
                            has_touch=width == 375)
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
        query = parse_qs(url.query)
        cursor, source = query.get("cursor", [""])[0], query.get("source", ["remote"])[0]
        if cursor:
            calls.append((source, cursor))
        if source == "local":
            return route.fulfill(json={"items": initial[-30:], "coverage": "partial"})
        if not cursor:
            items, next_cursor = initial[48:], "older-one"
        elif cursor == "older-one":
            items, next_cursor = initial[24:49], "older-two"  # repeated boundary row
        elif cursor == "older-two" and calls.count((source, cursor)) == 1:
            return route.fulfill(status=503, json={"error": "Synthetic history unavailable"})
        else:
            assert cursor == "older-two", cursor
            items, next_cursor = initial[:24], None
        payload = {"items": items, "coverage": "partial"}
        if next_cursor:
            payload["nextCursor"] = next_cursor
        return route.fulfill(json=payload)

    page.route(f"{origin}/chat", lambda route: route.fulfill(path=ui / "200.html"))
    page.route(f"{origin}/api/**", reply)
    page.goto(f"{origin}/chat")
    page.get_by_role("button", name=re.compile("Synthetic paging group")).click()
    transcript = page.locator('[aria-label="Conversation transcript"]')
    messages = transcript.locator('[data-chat-message]')
    expect(messages).to_have_count(24)
    expect(page.get_by_role("button", name="Refresh", exact=True)).to_be_enabled()
    assert calls == [], calls
    page.wait_for_function(
        """document.querySelector('[aria-label="Conversation transcript"]').scrollTop > 120"""
    )
    first = messages.first
    viewport_top = transcript.bounding_box()["y"]
    # Leave one initial row at the top of the viewport, then travel upward.
    transcript.evaluate("(node) => { node.scrollTop = 160 }")
    page.wait_for_function(
        """document.querySelector('[aria-label="Conversation transcript"]').scrollTop <= 160"""
    )
    first_offset_to_view = first.bounding_box()["y"] + transcript.evaluate("(node) => node.scrollTop") - viewport_top
    if width > 375:
        transcript.hover()
        page.mouse.wheel(0, -140)
    else:
        transcript.evaluate("(node) => { node.scrollTop = 20 }")
    expect(messages).to_have_count(48)
    assert calls == [("remote", "older-one")], calls
    original = transcript.get_by_text("Synthetic history message 48", exact=True)
    offset = original.locator("xpath=ancestor::article").bounding_box()["y"] - viewport_top
    assert abs(offset - (first_offset_to_view - 20)) <= 3, (width, offset, first_offset_to_view)
    expect(original).to_have_count(1)
    if screenshots:
        page.screenshot(path=screenshots / f"chat-history-paging-{width}.png", animations="disabled")

    transcript.evaluate("(node) => { node.scrollTop = 0 }")
    retry = page.get_by_role("button", name="Retry older messages", exact=True)
    expect(retry).to_be_visible()
    expect(messages).to_have_count(48)
    retry.click()
    expect(messages).to_have_count(72)
    expect(transcript.get_by_text("Synthetic history message 0", exact=True)).to_have_count(1)
    expect(page.get_by_role("button", name="Load older messages", exact=True)).to_have_count(0)
    assert calls == [("remote", "older-one"), ("remote", "older-two"), ("remote", "older-two")], calls
    assert page.evaluate("document.documentElement.scrollWidth === innerWidth")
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
            check_paging(browser, origin, args.ui, width, args.screenshots)
        print("PASS: desktop and mobile apply fresh fallback rows, load older pages without duplicates, preserve the visible offset and retry a failed page")
