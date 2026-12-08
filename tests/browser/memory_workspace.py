"""Test the generated memory workspace UI with scoped synthetic API responses.

Generate with HUMANENGINE_BUILD_GO_PREVIEW_UI=1 npx nuxt generate, then run
python tests/browser/memory_workspace.py .output/public --chromium /path/to/chrome.
"""
import argparse
import re
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

from logs_isolation import serve
from playwright.sync_api import expect, sync_playwright


SCENE = {"id": "memory-fixture", "kind": "group", "name": "Synthetic photo group / 示例拍摄群"}
NOW = "2026-12-08T03:00:00.000Z"
CONTENT = "Friday's photo shoot is on floor four. / 周五拍摄改到四楼。"
EARLIER = "The organizer originally announced floor two. / 最早定在二楼。"
EPISODE = "A participant suggested changing the floor. / 有人提议换一层。"
SOURCE = {"sceneId": SCENE["id"], "messageId": "synthetic-source-17", "senderId": "organizer"}
MEMORY = {
    "id": "floor-memory",
    "scope": {"kind": "scene", "sceneId": SCENE["id"]},
    "content": CONTENT,
    "kind": "fact", "importance": "medium", "confidence": 0.82,
    "status": "active", "locked": False, "origin": "learned",
    "epistemicKind": "explicit", "lineageStatus": "verified",
    "learnedAt": NOW, "validFrom": "2026-12-09T00:00:00.000Z",
    "revision": {"version": 2, "deletionEpoch": 0}, "sources": [SOURCE],
}


def check(browser, origin, ui, width, chinese, screenshots):
    page = browser.new_page(
        locale="zh-CN" if chinese else "en-US",
        color_scheme="light" if chinese else "dark",
        timezone_id="UTC",
        viewport={"width": width, "height": 850 if width < 400 else 950},
        has_touch=width < 400,
    )
    page.context.add_cookies([{
        "name": "i18n_redirected", "value": "zh-CN" if chinese else "en", "url": origin,
    }])
    phase = "initial"
    calls = []
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    local = lambda en, zh: zh if chinese else en

    def reply(route):
        url = urlsplit(route.request.url)
        params = parse_qs(url.query)
        calls.append((url.path, params))
        if url.path == "/api/auth/session":
            return route.fulfill(json={"ok": True})
        if url.path == "/api/scenes":
            return route.fulfill(json=[SCENE])
        if url.path == "/api/embedding-index":
            return route.fulfill(json={"schemaVersion": 1, "reason": "not_configured", "job": None})
        if url.path == "/api/memories/page":
            return route.fulfill(json={"items": [MEMORY], "total": 1, "matched": 1,
                                       "page": 1, "limit": 20, "personIds": []})
        if url.path == "/api/memory-assertion-history":
            assert params["sceneId"] == [SCENE["id"]] and params["memoryId"] == [MEMORY["id"]]
            return route.fulfill(json={
                "revisions": [{
                    "version": 1, "recordedAt": NOW, "validFrom": None,
                    "validTo": MEMORY["validFrom"], "content": EARLIER, "status": "superseded",
                    "epistemicKind": "explicit", "validityCoverage": "known",
                }],
                "coverage": {"status": "complete"},
            })
        if url.path == "/api/memory-episodes":
            assert params["sceneId"] == [SCENE["id"]]
            return route.fulfill(json={
                "enabled": True, "interpretation": "independent_qualified_records_not_synthesized_episodes",
                "sourceBodyCoverage": "unavailable",
                "coverage": {"status": "complete", "returned": 1, "omittedEntries": 0},
                "items": [{
                    "kind": "reported_experience",
                    "record": {
                        "id": "synthetic-experience", "content": EPISODE,
                        "kind": "experience", "epistemicKind": "reported", "status": "active",
                        "learnedAt": NOW, "sources": [SOURCE],
                    },
                    "time": {"occurredAt": None, "recordedAt": NOW},
                }],
            })
        if url.path == "/api/memory-working-set":
            assert params["sceneId"] == [SCENE["id"]]
            return route.fulfill(status=503, json={"error": "fixture_unavailable"})
        if url.path == "/api/learning/status":
            if phase == "failure":
                return route.fulfill(status=503, json={"error": "fixture_unavailable"})
            idle = phase == "recovered"
            return route.fulfill(json={
                "accepted": 31, "completed": 20, "failed": 1, "overflow": 0, "retried": 2,
                "queued": 0 if idle else 7, "active": 0 if idle else 3, "retrying": 0, "paused": 0,
                "failures": [] if idle else [{
                    "id": "synthetic-batch", "sceneId": SCENE["id"], "attempt": 1,
                    "messageCount": 1, "partial": False, "canRetry": True, "createdAt": NOW,
                }],
            })
        if url.path == "/api/logs":
            assert not params, "browser-only filtering must not modify the log API"
            return route.fulfill(json=[
                {"id": "noise", "at": NOW, "level": "info", "module": "fixture", "code": "fixture.noise",
                 "reason": "low_information", "message": "Synthetic low-information skip"},
                {"id": "other", "at": NOW, "level": "info", "module": "fixture", "code": "fixture.other",
                 "reason": "accepted", "message": "Synthetic unrelated log"},
            ])
        if url.path == "/api/diagnostics":
            return route.fulfill(json=[])
        if url.path == "/api/logs/status":
            return route.fulfill(json={})
        raise AssertionError(url.path)

    page.route(f"{origin}/memories", lambda route: route.fulfill(path=ui / "200.html"))
    page.route(f"{origin}/api/**", reply)
    page.goto(f"{origin}/memories")
    row = page.get_by_role("button", name=CONTENT)
    expect(row).to_be_visible()
    page.evaluate("window.scrollTo(0, 0)")
    assert not any(path == "/api/learning/status" for path, _ in calls)
    assert page.evaluate("document.documentElement.scrollWidth === innerWidth")
    if screenshots:
        page.screenshot(path=screenshots / f"memory-records-{width}.png", animations="disabled", timeout=90_000)

    row.focus()
    row.press("Enter")
    dialog = page.get_by_role("dialog")
    history = dialog.get_by_role("button", name=local("Memory revision history", "记忆版本历史"))
    expect(history).to_be_visible()
    assert not any(path.endswith("assertion-history") for path, _ in calls)
    history.click()
    expect(dialog.get_by_text(EARLIER, exact=True)).to_be_visible()
    expect(dialog.get_by_label(local("Known by", "最晚何时知道"))).to_be_visible()
    effective = dialog.get_by_label(local("Effective on", "何时生效"))
    expect(effective).to_be_visible()
    dialog.get_by_label(local("Known by", "最晚何时知道")).fill("2026-12-08T05:00")
    effective.fill("2026-12-09T12:00")
    with page.expect_request(lambda request: "asOfRecorded=" in request.url) as requested:
        dialog.get_by_role("button", name=local("Query history", "查询历史")).click()
    temporal = parse_qs(urlsplit(requested.value.url).query)
    assert temporal["asOfRecorded"] == ["2026-12-08T05:00:00.000Z"]
    assert temporal["validAt"] == ["2026-12-09T12:00:00.000Z"]
    expect(dialog.get_by_text(EARLIER, exact=True)).to_be_visible()
    if screenshots:
        page.screenshot(path=screenshots / f"memory-history-{width}.png", animations="disabled", timeout=90_000)
    page.keyboard.press("Escape")
    expect(dialog).to_have_count(0)

    page.get_by_role("tab", name=local("Experience & evidence", "经历与依据"), exact=True).click()
    expect(page.get_by_text(local(
        "Choose a conversation to see its experiences and potential reply context.",
        "选择一个会话，查看它的经历和可能用于回复的记忆。",
    ))).to_be_visible()
    page.get_by_role("combobox", name=local("Scene", "所属场景"), exact=True).click()
    page.get_by_role("option", name=SCENE["name"]).click()
    expect(page.get_by_text(EPISODE, exact=True)).to_be_visible()
    page.get_by_text(local("Source and identifier details", "来源与标识详情"), exact=False).click()
    expect(page.get_by_text("synthetic-source-17", exact=True)).to_be_visible()
    if screenshots:
        page.get_by_role("heading", name=local("Experience & evidence", "经历与依据")).evaluate(
            "el => el.scrollIntoView({block: 'nearest', behavior: 'instant'})"
        )
        page.screenshot(path=screenshots / f"memory-evidence-{width}.png", animations="disabled", timeout=90_000)
    page.get_by_role("tab", name=local("Recall candidates", "召回候选")).click()
    expect(page.get_by_text(local(
        "Recall candidates are unavailable. Refresh to try again.", "暂时无法读取召回候选，请刷新重试。",
    ))).to_be_visible()
    page.get_by_role("tab", name=local("Experiences", "经历"), exact=True).click()
    expect(page.get_by_text(EPISODE, exact=True)).to_be_visible()

    queue_tab_name = local("Learning queue", "学习队列")
    page.get_by_role("tab", name=queue_tab_name).click()
    queue = page.get_by_role("region", name=queue_tab_name)
    warning = queue.get_by_text(local(
        "Failed batches that need review: 1", "待查看的失败批次：1",
    ))
    expect(warning).to_be_visible()
    ratio = warning.evaluate("""(el) => {
      const cvs = document.createElement('canvas');
      cvs.width = cvs.height = 1;
      const ctx = cvs.getContext('2d');
      const levels = [];
      for (let n = el; n; n = n.parentElement) levels.unshift(n);
      for (const n of levels) {
        ctx.fillStyle = getComputedStyle(n).backgroundColor;
        ctx.fillRect(0, 0, 1, 1);
      }
      const luma = rgb => 0.2126 * rgb[0] + 0.7152 * rgb[1] + 0.0722 * rgb[2];
      const channel = value => value <= 10.31475
        ? value / (255 * 12.92)
        : Math.pow((value / 255 + 0.055) / 1.055, 2.4);
      const sample = () => luma(Array.from(ctx.getImageData(0, 0, 1, 1).data).map(channel));
      const background = sample();
      ctx.fillStyle = getComputedStyle(el).color;
      ctx.fillRect(0, 0, 1, 1);
      const foreground = sample();
      return (Math.max(background, foreground) + 0.05) / (Math.min(background, foreground) + 0.05);
    }""")
    assert ratio >= 4.5, f"queue warning contrast: {ratio:.2f}:1"
    expect(queue.get_by_role("link", name=local(
        "Manage queue and failed batches", "管理队列和失败批次",
    ))).to_have_attribute("href", "/settings#learning-status")
    expect(queue.get_by_text("7", exact=True)).to_be_visible()
    assert page.evaluate("document.documentElement.scrollWidth === innerWidth")
    if screenshots:
        page.screenshot(path=screenshots / f"memory-learning-{width}.png", animations="disabled", timeout=90_000)

    admission = queue.get_by_text(local("Which messages enter learning?", "哪些消息会进入学习？"), exact=True)
    expect(admission).to_be_visible()
    admission.click()
    skipped = queue.get_by_role("link", name=local("View low-information skips", "查看低信息消息的跳过记录"))
    expect(skipped).to_have_attribute("href", "/logs?q=low_information")
    expect(skipped).to_be_visible()
    if screenshots:
        page.screenshot(path=screenshots / f"memory-admission-{width}.png", full_page=True, animations="disabled", timeout=90_000)

    refresh = queue.get_by_role("button", name=local("Refresh", "刷新"), exact=True)
    phase = "failure"
    refresh.click()
    expect(queue.get_by_text(local(
        "Learning status is unavailable. Refresh to try again.", "暂时无法读取学习状态，请刷新重试。",
    ))).to_be_visible()
    expect(queue.get_by_text("7", exact=True)).to_have_count(0)
    phase = "recovered"
    refresh.click()
    expect(queue.get_by_text(local(
        "No messages are currently waiting or in progress.", "当前没有排队或处理中的消息。",
    ))).to_be_visible()
    assert sum(path == "/api/learning/status" for path, _ in calls) == 3
    skipped.click()
    expect(page).to_have_url(f"{origin}/logs?q=low_information")
    console = page.locator(".workspace-console")
    expect(console.get_by_role("button", name=re.compile(r"fixture\.noise"))).to_be_visible()
    expect(console.get_by_role("button", name=re.compile(r"fixture\.other"))).to_have_count(0)
    filter_input = page.get_by_placeholder(local('Search codes, modules or IDs…', '搜索代码、模块或 ID…'))
    expect(filter_input).to_have_value("low_information")
    filter_input.fill("")
    expect(console.get_by_role("button", name=re.compile(r"fixture\.other"))).to_be_visible()
    assert not errors, errors
    page.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("ui", type=Path)
    parser.add_argument("--chromium")
    parser.add_argument("--screenshots", type=Path)
    args = parser.parse_args()
    assert (args.ui / "200.html").is_file(), "generate the static frontend first"
    if args.screenshots:
        args.screenshots.mkdir(parents=True, exist_ok=True)
    with serve(args.ui) as url, sync_playwright() as driver:
        browser = driver.chromium.launch(executable_path=args.chromium)
        for width, chinese in ((1440, False), (375, True)):
            check(browser, url, args.ui, width, chinese, args.screenshots)
            print(f"PASS: {width}px scoped evidence, revision clocks, and learning queue")
        browser.close()
