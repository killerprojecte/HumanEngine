#!/usr/bin/env python3
"""Verify signed synthetic withdrawals on the running candidate and across image changes."""
import argparse
import json
from pathlib import Path
import subprocess
from urllib.parse import quote

from bind_compose_drill import BindDrill, HERE, fixture_service
from migration_drill import SNOW_ACTION_PORT, SNOW_EVENT_PORT, TS_REVISION, require

PREVIOUS_GO = "79c8fb3a45785d65cb078f65090143cffb3aeb9a"
REGISTRY = "ghcr.io/killerprojecte/humanengine@sha256:"
GO_IMAGE = REGISTRY + "b9c79de01b6e5319479e626ee5f74c363f1c851603a114958ead4c9054354dfc"
TS_IMAGE = REGISTRY + "f71f5636eb34bff2a8b9bcd5436285def62fdbf4a8b1d72e8aed7806a37e9d84"

STATE = """
const { DatabaseSync } = require('node:sqlite')
const { b, scene, source } = JSON.parse(require('node:fs').readFileSync(0, 'utf8'))
const db = new DatabaseSync(process.env.HUMANENGINE_DB, { readOnly: true })
const state = db.prepare('SELECT version,deletion_epoch FROM memory_assertion_state WHERE assertion_id=?').get(b)
const notice = db.prepare('SELECT 1 FROM recall_tombstones WHERE scene_id=? AND message_id=?').get(scene, source)
console.log(JSON.stringify([state.version, state.deletion_epoch, !!notice]))
db.close()
"""
ROUTES = {
    "directory": "/api/memory-people?sceneId={}",
    "profile": "/api/memory-people/profile?sceneId={}&personId=linked&page=1&limit=20",
    "relations": "/api/memory-relations?sceneId={}",
}


class MemoryDrill(BindDrill):
    packaged_root = "/opt/humanengine/plugins"

    def seed(self):
        self.phase = "seed-empty-installation"
        self.report["images"]["seed"] = self.image(self.args.seed_image, self.args.go_revision)
        self.report["images"]["oldgo"] = self.image(GO_IMAGE, PREVIOUS_GO)
        # Compose owns the disposable authority volume throughout. The seed-only
        # helper finishes before either production image opens the installation.
        fixture = fixture_service(self.args.seed_image, self.data, self.package, self.published)
        self.baseline.write_text(json.dumps(fixture))
        (self.data / ".memory-roundtrip").touch(exist_ok=False)
        self.compose("run", "--rm", "--pull", "never", "--no-deps", "humanengine")

    def start_old(self):
        if self.old == "ts":
            self.start("ts")
            return
        # Only change the image and expected digest, not the production CLI,
        # health check, port, injected plugin directory or authority.
        images = self.report["images"]
        candidate, candidate_id = self.args.go_image, images["go"]
        self.args.go_image, images["go"] = GO_IMAGE, images["oldgo"]
        try:
            self.start("go")
        finally:
            self.args.go_image, images["go"] = candidate, candidate_id

    def check(self, route, after):
        self.phase = self.leg + "-" + route
        body = self.api("GET", ROUTES[route].format(quote(self.keys["scene"], safe="")))
        serialized = json.dumps(body)
        if route == "directory":
            counts = {p["personId"]: p["recordCount"] for p in body["people"]}
            require(counts == {"linked": 1 if after else 3, "valid": 1}, "directory over- or under-count")
        elif route == "profile":
            ids = [r["id"] for r in body["records"]]
            expected = [self.keys[k] for k in ("b" if after else "abc")]
            require(sorted(ids) == sorted(expected) and body.get("total", len(ids)) == len(expected)
                    and (not after or ("bound-C" not in serialized and "root-A" not in serialized)),
                    "wrong profile or stale profile content")
        else:
            require("Valid control edge" in serialized and ("Stale candidate edge" in serialized) != after,
                    "wrong visible relation")
        self.record(self.phase)

    def rehearse(self):
        self.seed()
        self.keys = json.loads((self.data / ".memory-oracle.json").read_text())
        self.leg = "before"
        self.start("go")
        self.seed_snowluma_credential()
        memory_id = self.seed_unicode_memory()
        for route in ROUTES:
            self.check(route, False)
        require(self.probe_receipt(STATE, self.keys, 10) == [2, 0, False], "incorrect before state")

        package = None
        if self.old == "candidate":
            # Keep the warmed candidate alive through the signed recall and first reads.
            self.leg = "candidate-writer"
            package = dict(self.report["image_packages"]["snowluma"], root=self.packaged_root)
        else:
            self.stop()
            self.leg = "old-writer"
            self.start_old()
        self.verify_unicode_memory(memory_id, self.leg)
        self.verify_snowluma_disabled()
        self.phase = "candidate-image-recall" if package else "old-image-recall"
        receipt = self.probe_receipt((HERE / "memory_downgrade_recall.cjs").read_text(), {
            **self.keys, "actionPort": SNOW_ACTION_PORT, "eventPort": SNOW_EVENT_PORT,
            "token": self.snow_token, "eventToken": self.snow_event_token, "candidatePackage": package,
        }, 60)
        expected = {"login": True, "admitted": 204, "tombstone": True}
        if package:
            expected["connected"] = "snowluma"
        require(receipt == expected, "recall not confirmed")
        self.record(self.phase)
        if package:
            self.report["candidate_recall"] = receipt
            self.report["candidate_state"] = self.probe_receipt(STATE, self.keys, 10)
            require(self.report["candidate_state"] == [3, 1, True], "incorrect candidate recall state")
            for route in ROUTES:
                self.check(route, True)
        else:
            self.report["before_old_shutdown"] = self.probe_receipt(STATE, self.keys, 10)
        self.stop()

        self.leg = "reopen"
        self.start("go")
        self.report["before_first_http"] = self.probe_receipt(STATE, self.keys, 10)
        self.check(self.first, True)
        self.report["after_first_http"] = self.probe_receipt(STATE, self.keys, 10)
        require(self.report["after_first_http"] == [3, 1, True], "lost recall or unstable alternate proof")
        self.leg = "repeat"
        for route in ROUTES:
            self.check(route, True)
        self.verify_unicode_memory(memory_id, self.leg)
        self.stop()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    for arg in ("go-image", "go-revision", "seed-image"):
        parser.add_argument("--" + arg, required=True)
    parser.add_argument("--evidence", type=Path, required=True)
    args = parser.parse_args()
    args.ts_image, args.image_defaults = TS_IMAGE, True
    evidence = {"status": "failed", "go_revision": args.go_revision, "previous_go": PREVIOUS_GO,
                "ts_revision": TS_REVISION, "runs": []}
    with args.evidence.open("x") as stream:
        try:
            for image in (GO_IMAGE, TS_IMAGE):
                subprocess.run(["docker", "pull", "--platform", "linux/amd64", image],
                               check=True, timeout=180)
            for old in ("candidate", "oldgo", "ts"):
                for first in (("profile",) if old == "candidate" else ROUTES):
                    report = {"old": old, "first": first, "checks": []}
                    evidence["runs"].append(report)
                    drill = MemoryDrill(args, report)
                    drill.old, drill.first = old, first
                    try:
                        drill.run()
                    except (OSError, RuntimeError, ValueError, TypeError, KeyError, subprocess.SubprocessError):
                        report["failure_phase"] = drill.phase
                        print(f"{old}/{first} failed: {drill.phase}")
                        return 1
                    print(f"{old}/{first} passed: {len(report['checks'])} checks")
            evidence["status"] = "passed"
        finally:
            json.dump(evidence, stream, indent=2)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
