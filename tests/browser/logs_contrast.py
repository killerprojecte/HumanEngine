"""Measure rendered log text contrast in the generated UI using synthetic data."""
import argparse
from pathlib import Path
from urllib.parse import urlsplit

from logs_isolation import serve
from playwright.sync_api import expect, sync_playwright


CONTRAST = """element => {
  const context = document.createElement('canvas').getContext('2d');
  const layers = [];
  for (let node = element; node; node = node.parentElement)
    layers.unshift(getComputedStyle(node).backgroundColor);
  // Composite the effective background, including translucent alert fills, in sRGB.
  for (const color of ['white', ...layers]) {
    context.fillStyle = color;
    context.fillRect(0, 0, 1, 1);
  }
  const luminance = () => [...context.getImageData(0, 0, 1, 1).data]
    .slice(0, 3)
    .map(x => x / 255)
    .map(x => x <= 0.04045 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4)
    .reduce((sum, x, i) => sum + x * [0.2126, 0.7152, 0.0722][i], 0);
  const background = luminance();
  context.fillStyle = getComputedStyle(element).color;
  context.fillRect(0, 0, 1, 1);
  const foreground = luminance();
  return (Math.max(foreground, background) + 0.05) / (Math.min(foreground, background) + 0.05);
}"""


def check(browser, origin, theme, width, screenshots):
    mobile = width == 375
    page = browser.new_page(locale="en-US", color_scheme=theme,
                            viewport={"width": width, "height": 900},
                            has_touch=mobile, is_mobile=mobile)
    records = [
        {"id": level, "at": f"2026-12-04T04:00:0{index}Z", "level": level,
         "module": "fixture", "code": f"fixture.{level}", "message": f"Synthetic {level} log",
         "traceId": "fixture-trace-12345", "durationMs": 120 + index}
        for index, level in enumerate(("info", "warn", "error"))
    ]

    def reply(route):
        path = urlsplit(route.request.url).path
        if path == "/api/auth/session":
            return route.fulfill(json={"ok": True})
        if path == "/api/logs":
            return route.fulfill(json=records)
        if path == "/api/diagnostics":
            return route.fulfill(json=[])
        assert path == "/api/logs/status", path
        return route.fulfill(json={"file": {"state": "degraded", "lastFailure": "fixture-write",
                                           "rejectedRecords": 0, "failedRecords": 1, "unconfirmedRecords": 0},
                                   "memory": {"oversizedRecords": 0}})

    page.route(f"{origin}/api/**", reply)
    page.goto(f"{origin}/logs")
    console = page.locator(".workspace-console")
    expect(console.get_by_role("button")).to_have_count(3)
    page.get_by_role("button", name="Pause view", exact=True).click()
    banner_title = page.get_by_text("Log delivery is incomplete", exact=True)
    expect(banner_title).to_be_visible()
    ratios = {
        "warning-title": banner_title.evaluate(CONTRAST),
        "warning-detail": page.get_by_text("Log file: fixture-write", exact=False).evaluate(CONTRAST),
    }
    for log in records:
        level = log["level"]
        row = console.get_by_role("button", name=f"Expand safe identifier context: {log['code']}")
        fields = {
            "severity": row.get_by_text(level, exact=True),
            "module": row.get_by_text("[fixture]", exact=True),
            "trace": row.get_by_text(log["traceId"][-12:], exact=False),
            "duration": row.get_by_text(f"{log['durationMs']} ms", exact=True),
        }
        for state in (("rest",) if mobile else ("rest", "hover")):
            if state == "hover":
                row.hover()
            else:
                page.mouse.move(0, 0)
            for label, field in fields.items():
                ratios[f"{level}/{state}/{label}"] = field.evaluate(CONTRAST)
    page.mouse.move(0, 0)
    if screenshots:
        console.screenshot(path=screenshots / f"console-{theme}-{width}.png", animations="disabled")
        # Capture the independently styled warning banner once for each width and theme.
        banner_title.locator("xpath=../..").screenshot(
            path=screenshots / f"warning-{theme}-{width}.png", animations="disabled"
        )
    page.close()
    failures = {label: round(value, 2) for label, value in ratios.items() if value < 4.5}
    print(f"{theme} {width}px: minimum {min(ratios.values()):.2f}:1; below 4.5:1: {failures}")
    return failures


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
        failed = [check(browser, origin, theme, width, args.screenshots)
                  for theme in ("light", "dark") for width in (375, 1440)]
        if any(failed):
            raise SystemExit(1)
