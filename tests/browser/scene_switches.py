"""Run against a disposable, writable Go host serving the generated frontend.

Set HUMANENGINE_ADMIN_TOKEN to the disposable instance's token. Both the API
and browser use the same test instance; only the read-failure scenario is mocked.
"""
import argparse
import os
import re
from pathlib import Path
from uuid import uuid4

from playwright.sync_api import expect, sync_playwright


def switch(page, label):
    return page.get_by_role("switch", name=re.compile(rf"^{re.escape(label)}(?:$|:)"))


def request_is(response, method, path):
    return response.request.method == method and response.url.endswith(path)


def check(browser, origin, token, screenshots=None):
    scene = {
        "id": f"ui-fixture-{uuid4().hex}", "kind": "group", "adapterId": "fixture",
        "accountId": "fixture-account", "platformSceneId": "901", "name": "UI regression fixture",
        "participationEnabled": True, "learningEnabled": True, "proactiveEnabled": False,
    }
    path = "/api/scenes/" + scene["id"]
    context = browser.new_context(viewport={"width": 1440, "height": 1000}, color_scheme="dark")
    a = context.new_page()
    errors = []
    a.on("pageerror", lambda error: errors.append(str(error)))
    headers = {"Authorization": f"Bearer {token}"}
    assert context.request.put(origin + path, headers=headers, data=scene).ok
    a.goto(origin + "/scenes")
    a.locator('input[type="password"]').fill(token)
    a.get_by_role("button", name="Connect", exact=True).click()
    expect(switch(a, "Learn from messages")).to_be_checked()

    b = context.new_page()
    b.on("pageerror", lambda error: errors.append(str(error)))
    b.goto(origin + "/scenes")
    expect(switch(b, "Learn from messages")).to_be_checked()
    expect(switch(b, "Allow replies")).to_be_checked()

    with a.expect_response(lambda r: request_is(r, "PUT", path)) as first:
        switch(a, "Learn from messages").click()
    assert first.value.ok and first.value.json()["learningEnabled"] is False
    expect(switch(b, "Learn from messages")).to_be_checked()

    with b.expect_response(lambda r: request_is(r, "PUT", path)) as second:
        switch(b, "Allow replies").click()
    assert second.value.ok
    saved = second.value.json()
    assert (saved["learningEnabled"], saved["participationEnabled"]) == (False, False), saved
    for page in (a, b):
        page.reload()
        expect(switch(page, "Learn from messages")).not_to_be_checked()
        expect(switch(page, "Allow replies")).not_to_be_checked()
    server = context.request.get(origin + "/api/scenes", headers=headers)
    assert server.ok
    saved = next(row for row in server.json() if row["id"] == scene["id"])
    assert (saved["learningEnabled"], saved["participationEnabled"]) == (False, False)

    writes = []
    b.on("request", lambda req: writes.append(req.url) if req.method == "PUT" else None)
    endpoint = origin + "/api/scenes"
    b.route(endpoint, lambda route: route.abort("failed"))
    switch(b, "Learn from messages").click()
    expect(b.get_by_role("status").filter(has_text="Could not read the latest switches.")).to_be_visible()
    expect(switch(b, "Learn from messages")).not_to_be_checked()
    assert not writes, writes
    b.unroute(endpoint)
    b.get_by_role("button", name="Refresh and verify switches", exact=True).click()
    expect(switch(b, "Learn from messages")).to_be_enabled()
    expect(switch(b, "Learn from messages")).not_to_be_checked()

    if screenshots:
        screenshots.mkdir(parents=True, exist_ok=True)
        b.screenshot(path=screenshots / "scene-switches-desktop.png", animations="disabled")
        b.set_viewport_size({"width": 375, "height": 830})
        expect(switch(b, "Learn from messages")).to_be_visible()
        assert b.evaluate("document.documentElement.scrollWidth === innerWidth")
        b.screenshot(path=screenshots / "scene-switches-mobile.png", animations="disabled")
    assert not errors, errors
    context.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("origin")
    parser.add_argument("--chromium")
    parser.add_argument("--screenshots", type=Path)
    args = parser.parse_args()
    with sync_playwright() as driver:
        browser = driver.chromium.launch(executable_path=args.chromium, chromium_sandbox=True)
        check(browser, args.origin, os.environ["HUMANENGINE_ADMIN_TOKEN"], args.screenshots)
        print("PASS: two tabs preserve independent switches; failed pre-read sends no write")
