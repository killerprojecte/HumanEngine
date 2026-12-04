"""Verify the generated real Chat UI against the proposed Go reply trace contract."""

import argparse
import base64
import json
import re
from pathlib import Path
from urllib.parse import parse_qs, unquote, urlsplit

from logs_isolation import serve
from playwright.sync_api import expect, sync_playwright


def scoped_message(scene_id, platform_id):
    suffix = base64.urlsafe_b64encode(json.dumps(platform_id).encode()).decode().rstrip("=")
    return f"{scene_id}:m:{suffix}"


def check(browser, origin, ui, width, screenshots):
    scene = {"id": "ob:s:fixture-A", "kind": "group", "name": "Synthetic release chat",
             "participationEnabled": True, "learningEnabled": True}
    other = dict(scene, id="ob:s:fixture-B", name="Other synthetic chat")
    first, second, absent = [scoped_message(scene["id"], raw) for raw in ("42", "43", "44")]
    other_id = scoped_message(other["id"], "42")
    epoch = 1796374320000
    scoped_sender = "ob:u:WyJvbmVib3QiLCJmaXh0dXJlIiwiYm90Il0"

    def message(scene_id, key, text, sender="bot", origin="live"):
        return {"id": key, "sceneId": scene_id, "senderId": sender, "origin": origin, "status": "available",
                "senderDisplayName": "Synth Bot" if sender != "member" else "Synthetic member",
                "receivedAt": "2026-12-04T09:32:00Z", "sentAt": "2026-12-04T09:32:00Z",
                "parts": [{"type": "text", "text": text}]}

    bodies = ["Synthetic reply: the deploy starts at noon.", "Synthetic follow-up: staging only.", "Synthetic human message"]
    local = [message(scene["id"], key, text, sender)
             for key, text, sender in zip((first, second, absent), bodies, ("bot", "bot", "member"))]
    remote = [dict(row, origin="history", senderId=scoped_sender if row["senderId"] == "bot" else "ob:u:member",
                   senderDisplayName="Synth Bot · platform" if row["senderId"] == "bot" else "Synthetic member")
              for row in local]
    trace = {
        "sceneId": scene["id"], "turnId": "synthetic-turn-2026-12-04", "status": "partial", "reason": "dispatch_unknown",
        "failureCode": "delivery_unknown", "deliveryTool": "messages.send",
        "counts": {"sentSegments": 2, "failedSegments": 0, "unknownSegments": 1, "cancelledSegments": 0},
        "targetMessageIds": [scoped_message(scene["id"], "41")],
        "contextMessageIds": [scoped_message(scene["id"], "40"), scoped_message(scene["id"], "41")],
        "participation": {"action": "reply", "reasonCode": "addressed_directly"},
        "plan": {
            "strategy": "Answer with the confirmed time and clarify that the change is staging only.",
            "constraints": ["Do not claim production was deployed."],
            "facts": [{"text": "The retained message confirmed noon for staging.", "evidenceIds": ["message:fixture-40"]}],
            "expressionGoals": ["Lead with the time."],
        },
        "steps": [
            {"stage": "decision", "status": "completed", "durationMs": 180, "modelId": "fixture-planner"},
            {"stage": "plan", "status": "completed", "durationMs": 420, "modelId": "fixture-planner", "tools": ["messages.search"]},
            {"stage": "tool", "status": "completed", "durationMs": 0, "tools": ["messages.search"], "results": 1},
            {"stage": "replyer", "status": "completed", "durationMs": 681, "modelId": "fixture-replyer"},
        ],
        "deliveries": [{"messageId": key, "sentAtMs": epoch} for key in (first, second)],
    }
    page = browser.new_page(locale="en-US", timezone_id="UTC", color_scheme="dark" if width == 375 else "light",
                            viewport={"width": width, "height": 900 if width > 375 else 830}, is_mobile=width == 375,
                            has_touch=width == 375)
    page.set_default_timeout(7000)
    requests, errors, platform_pending, trace_pending = [], [], [], []
    first_phase = "working"
    platform_ready = False
    page.on("pageerror", lambda e: errors.append(str(e)))

    def reply(route):
        url = urlsplit(route.request.url)
        if url.path == "/api/auth/session":
            return route.fulfill(json={"ok": True})
        if url.path == "/api/scenes":
            return route.fulfill(json=[scene, other])
        if url.path == "/api/simulations":
            return route.fulfill(json={"id": "synthetic"})
        if url.path == "/api/simulations/synthetic/messages":
            return route.fulfill(json=[message("synthetic", "sim-1", "Synthetic simulation reply")])
        if url.path == "/api/simulations/synthetic":
            return route.fulfill(json={"ok": True})
        if unquote(url.path) == f"/api/scenes/{scene['id']}/history":
            if parse_qs(url.query).get("source") == ["local"]:
                return route.fulfill(json={"items": local, "coverage": "partial"})
            if not platform_ready:
                platform_pending.append(route)
                return
            return route.fulfill(json={"items": remote, "coverage": "complete"})
        if unquote(url.path) == f"/api/scenes/{other['id']}/history":
            return route.fulfill(json={"items": [message(other["id"], other_id, "Same raw ID in another group")],
                                       "coverage": "complete"})
        assert url.path == "/api/reply-trace", url.path
        assert route.request.method == "GET"
        assert route.request.headers["x-humanengine-session"] == "1"
        params = parse_qs(url.query)
        pair = (params["sceneId"][0], params["messageId"][0])
        requests.append(pair)
        if pair in ((scene["id"], absent), (other["id"], other_id)):
            return route.fulfill(status=404, json={"error": "reply_trace_not_found"})
        assert pair in ((scene["id"], first), (scene["id"], second)), pair
        if pair[1] == first and first_phase == "error":
            return route.fulfill(status=503, json={"error": "reply_trace_unavailable"})
        if pair[1] == first and first_phase == "older":
            return route.fulfill(json={k: v for k, v in trace.items() if k not in ("participation", "plan")})
        if pair[1] == first and first_phase == "held":
            trace_pending.append(route)
            return
        return route.fulfill(json=trace)

    page.route(f"{origin}/chat", lambda route: route.fulfill(path=ui / "200.html"))
    page.route(f"{origin}/api/**", reply)
    page.goto(f"{origin}/chat")
    page.get_by_role("button", name=re.compile("^Synthetic release chat")).click()
    # The transcript is a focusable scrolling div, not a landmark.
    transcript = page.locator('[aria-label="Conversation transcript"]')
    first_button = transcript.locator("article").filter(has_text=bodies[0]).get_by_role("button", name="Trace", exact=True)
    dialog = page.get_by_role("dialog", name="Reply trace", exact=True)
    expect(first_button).to_be_visible()
    assert requests == []
    first_button.focus()
    first_button.press("Enter")
    expect(dialog.get_by_text("synthetic-turn-2026-12-04")).to_be_visible()
    expect(dialog.get_by_role("heading", name="Model decisions")).to_be_visible()
    expect(dialog.get_by_text("addressed_directly", exact=True)).to_be_visible()
    expect(dialog.get_by_text(trace["plan"]["strategy"], exact=True)).to_be_visible()
    expect(dialog.get_by_text("Replyer", exact=True)).to_be_visible()
    expect(dialog.get_by_text("Results: 1", exact=True)).to_be_visible()
    assert requests == [(scene["id"], first)]
    page.keyboard.press("Escape")
    expect(dialog).not_to_be_visible()
    expect(first_button).to_be_focused()

    assert len(platform_pending) == 1
    platform_ready = True
    platform_pending.pop().fulfill(json={"items": remote, "coverage": "complete"})
    expect(transcript.get_by_text("Synth Bot · platform").first).to_be_visible()
    if screenshots:
        page.screenshot(path=screenshots / f"reply-trace-action-{width}.png", animations="disabled")
    first_button.click()
    expect(dialog.get_by_text("synthetic-turn-2026-12-04")).to_be_visible()
    assert requests == [(scene["id"], first), (scene["id"], first)]
    if screenshots:
        page.screenshot(path=screenshots / f"reply-trace-{width}.png", animations="disabled")
    assert page.evaluate("document.documentElement.scrollWidth === innerWidth")
    page.keyboard.press("Escape")

    transcript.locator("article").filter(has_text=bodies[1]).get_by_role("button", name="Trace", exact=True).click()
    expect(dialog.get_by_text("synthetic-turn-2026-12-04")).to_be_visible()
    dialog.get_by_text("Message references and delivery").click()
    expect(dialog.get_by_text("This message", exact=True)).to_be_visible()
    assert requests[-1] == (scene["id"], second)
    dialog.get_by_text("Evidence, constraints and expression goals").click()
    expect(dialog.get_by_text("Do not claim production was deployed.", exact=True)).to_be_visible()
    expect(dialog.get_by_text("The retained message confirmed noon for staging.", exact=True)).to_be_visible()
    expect(dialog.get_by_text("message:fixture-40", exact=True)).to_be_visible()
    expect(dialog.get_by_text("Lead with the time.", exact=True)).to_be_visible()
    if screenshots:
        dialog.get_by_text("The retained message confirmed noon for staging.", exact=True).scroll_into_view_if_needed()
        page.screenshot(path=screenshots / f"reply-trace-evidence-{width}.png", animations="disabled")
    page.keyboard.press("Escape")

    transcript.locator("article").filter(has_text=bodies[2]).get_by_role("button", name="Trace", exact=True).click()
    expect(dialog.get_by_text("No trace for this message")).to_be_visible()
    expect(dialog.get_by_role("button", name="Retry lookup")).to_have_count(0)
    assert requests[-1] == (scene["id"], absent)
    page.keyboard.press("Escape")

    first_phase = "error"
    first_button.click()
    expect(dialog.get_by_text("Could not load the trace")).to_be_visible()
    first_phase = "working"
    dialog.get_by_role("button", name="Retry lookup").click()
    expect(dialog.get_by_text("synthetic-turn-2026-12-04")).to_be_visible()
    assert requests[-2:] == [(scene["id"], first), (scene["id"], first)]
    page.keyboard.press("Escape")

    first_phase = "older"
    first_button.click()
    expect(dialog.get_by_text("No decision details were recorded for this trace.")).to_be_visible()
    expect(dialog.get_by_text("synthetic-turn-2026-12-04")).to_be_visible()
    page.keyboard.press("Escape")

    first_phase = "held"
    first_button.click()
    expect(dialog.get_by_role("status")).to_be_visible()
    expect(dialog.get_by_text("synthetic-turn-2026-12-04")).to_have_count(0)
    page.keyboard.press("Escape")
    expect(dialog).not_to_be_visible()
    if width == 375:
        page.get_by_role("button", name="Back to conversations").click()
    page.get_by_role("button", name=re.compile("^Other synthetic chat")).click()
    transcript.get_by_role("button", name="Trace", exact=True).click()
    expect(dialog.get_by_text("No trace for this message")).to_be_visible()
    assert requests[-1] == (other["id"], other_id)
    assert len(trace_pending) == 1
    # The original request was aborted, so it cannot replace the new scene's state.
    trace_pending.pop().fulfill(json=trace)
    expect(dialog.get_by_text("synthetic-turn-2026-12-04")).to_have_count(0)
    page.keyboard.press("Escape")

    if width == 375:
        page.get_by_role("button", name="Back to conversations").click()
    page.get_by_role("button", name=re.compile(r"^Chat \(simulation\)")).click()
    page.locator("textarea").fill("Synthetic probe")
    page.get_by_role("button", name="Send", exact=True).click()
    expect(transcript.get_by_text("Synthetic simulation reply")).to_be_visible()
    expect(transcript.get_by_role("button", name="Trace", exact=True)).to_have_count(0)
    assert len(requests) == 9, requests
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
        print("PASS: reply trace on desktop and mobile, canonical ID after history replacement, retry, isolation and simulation")
