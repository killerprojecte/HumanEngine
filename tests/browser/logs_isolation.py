"""Playwright regression against the generated frontend, with only the API mocked.

Generate with HUMANENGINE_BUILD_GO_PREVIEW_UI=1 npx nuxt generate, then run
python tests/browser/logs_isolation.py .output/public [--chromium /path/to/chrome].
"""
import argparse
from contextlib import contextmanager
from functools import partial
from http.server import SimpleHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Thread
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect, sync_playwright


class StaticUI(SimpleHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/logs":
            self.path = "/200.html"
        super().do_GET()

    def log_message(self, *_):
        pass


@contextmanager
def serve(root):
    with ThreadingHTTPServer(("127.0.0.1", 0), partial(StaticUI, directory=root)) as server:
        loop = Thread(target=server.serve_forever, daemon=True)
        loop.start()
        try:
            yield f"http://127.0.0.1:{server.server_port}"
        finally:
            server.shutdown()
            loop.join()


def check(page, origin, screenshot=None):
    phase = "initial"
    requests = []
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    date = "2026-12-03T17:00:00Z"
    counters = {
        key: 0
        for key in (
            "acceptedRecords", "writtenRecords", "rejectedRecords", "rejectedBytes",
            "failedRecords", "unconfirmedRecords", "pendingRecords", "pendingBytes", "maxPendingBytes",
        )
    }
    memory = {key: 0 for key in (
        "retainedRecords", "retainedBytes", "evictedRecords", "oversizedRecords", "maxBytes", "maxRecords"
    )}

    def reply(route):
        path = urlsplit(route.request.url).path
        if path == "/api/auth/session":
            return route.fulfill(json={"ok": True})
        requests.append(path)
        if path == "/api/logs":
            return route.fulfill(json=[{
                "id": phase, "at": date, "level": "info", "module": "fixture",
                "code": f"fixture.{phase}", "message": f"Browser log: {phase}",
            }])
        if path == "/api/diagnostics":
            query = parse_qs(urlsplit(route.request.url).query)
            assert query.get("view") == ["summary"], query
            if phase == "diagnostics-aborted":
                return route.abort("failed")
            return route.fulfill(json=[{
                "id": phase, "at": date, "modelId": f"capture-{phase}", "role": "planner",
                **({"input": "Synthetic input", "output": "Synthetic output"}
                   if phase in query.get("detail", []) else {}),
            }])
        assert path == "/api/logs/status", path
        if phase == "delivery-aborted":
            return route.abort("failed")
        degraded = phase == "diagnostics-aborted"
        return route.fulfill(json={
            "file": {
                **counters, "state": "degraded" if degraded else "ready",
                "backpressured": False, "lastFailure": "fixture-write" if degraded else None,
            },
            "stdout": None, "initializationFailed": False, "unserializableRecords": 0,
            "shutdownComplete": None, "closed": False, "closedRejectedRecords": 0, "memory": memory,
        })

    page.route(f"{origin}/api/**", reply)
    page.goto(f"{origin}/logs")
    # Use the console's DOM boundary, independent of its translated name.
    console = page.locator(".workspace-console")
    refresh = page.get_by_role("button", name="Refresh displayed logs", exact=True)
    expect(console.get_by_role("button", name="Expand safe identifier context: fixture.initial", exact=True)).to_be_visible()
    expect(page.get_by_text("capture-initial", exact=False)).to_be_visible()
    page.get_by_role("button", name="Pause view", exact=True).click()

    # No model I/O before user action. Expansion is an explicit read even
    # when polling is paused; closing it discards both rendered payloads.
    detail = page.locator("details").filter(has_text="capture-initial")
    expect(detail.locator("pre")).to_have_count(0)
    detail.locator("summary").click()
    expect(detail.get_by_text("Synthetic output", exact=True)).to_be_visible()
    detail.locator("summary").click()
    expect(detail.locator("pre")).to_have_count(0)
    detail.locator("summary").click()
    expect(detail.get_by_text("Synthetic input", exact=True)).to_be_visible()

    phase = "diagnostics-aborted"
    expect(refresh).to_be_enabled()
    refresh.click()
    expect(console.get_by_role("button", name="Expand safe identifier context: fixture.diagnostics-aborted", exact=True)).to_be_visible()
    expect(page.get_by_text("Log delivery is incomplete", exact=True)).to_be_visible()
    expect(page.get_by_text("Could not read model diagnostics", exact=True)).to_be_visible()
    expect(page.get_by_text("capture-initial", exact=False)).to_have_count(0)
    expect(page.get_by_text("Latest log fetch failed; displayed entries may be stale")).to_have_count(0)
    if screenshot:
        page.screenshot(path=screenshot, full_page=True, animations="disabled")

    count = len(requests)
    page.wait_for_timeout(2700)
    assert len(requests) == count, "automatic requests continued while paused"

    phase = "delivery-aborted"
    refresh.click()
    expect(console.get_by_role("button", name="Expand safe identifier context: fixture.delivery-aborted", exact=True)).to_be_visible()
    expect(page.get_by_text("Could not read log delivery status", exact=True)).to_be_visible()
    expect(page.get_by_text("capture-delivery-aborted", exact=False)).to_be_visible()
    expect(page.get_by_text("Could not read model diagnostics", exact=True)).to_have_count(0)

    phase = "recovered"
    page.get_by_role("button", name="Resume following", exact=True).click()
    expect(console.get_by_role("button", name="Expand safe identifier context: fixture.recovered", exact=True)).to_be_visible()
    expect(page.get_by_text("capture-recovered", exact=False)).to_be_visible()
    expect(page.get_by_text("Could not read log delivery status", exact=True)).to_have_count(0)
    assert not errors, errors


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("ui", type=Path)
    parser.add_argument("--chromium")
    parser.add_argument("--screenshot", type=Path)
    args = parser.parse_args()
    assert (args.ui / "200.html").is_file(), "generate the static frontend first"
    with serve(args.ui) as url, sync_playwright() as driver:
        browser = driver.chromium.launch(executable_path=args.chromium, chromium_sandbox=True)
        page = browser.new_page(locale="en-US", viewport={"width": 1440, "height": 960}, color_scheme="dark")
        check(page, url, args.screenshot)
        print("PASS: isolated diagnostics/health failure, pause, and recovery")
