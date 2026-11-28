#!/usr/bin/env python3
"""Signed receive-only workload and an independent witness for forbidden outbound work."""
import argparse
import base64
from concurrent.futures import ThreadPoolExecutor
import hashlib
import hmac
import json
import os
from pathlib import Path
import struct
import threading
import time
from urllib.error import HTTPError, URLError
import zlib

from migration_drill import SNOW_ACTION_PORT, SNOW_EVENT_PORT, require
from mixed_load_fixture import MODEL_PORT, Witness, admin_read, ask, encoded, listen, quantiles

SCENE_COUNT = 100
RECALLS = 250
MEMES = 5000
EVENTS = 2000
BURST = 5
INTERVAL_NS = 80_000_000
ROUTES = ("settings", "scenes", "status", "memes?pageSize=12")
SCENES = tuple("ob:s:" + encoded(["snowluma", "42", "group", str(200001 + i)]) for i in range(SCENE_COUNT))
FIRST_MESSAGE = 300001


class ReceiveFailure(RuntimeError):
    """Only a fixed fixture code, never a request body or peer error."""

    def __init__(self, code, status=None, **timing):
        super().__init__(code)
        self.code = code
        self.status = status
        self.timing = timing


def has_image(i):
    return i % 20 == (i // 100) % 20


def synthetic_image(seed=0):
    width, height = 384, 256

    def chunk(name, data):
        return struct.pack(">I", len(data)) + name + data + struct.pack(">I", zlib.crc32(name + data))

    rows = (bytes([0] + [c for x in range(width) for c in (
        (x + y + seed * 17) % 256, (x // 2 + y * 2) % 256, (x * 3 // 4 + y // 2) % 256)]) for y in range(height))
    png = (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0))
           + chunk(b"IDAT", zlib.compress(b"".join(rows))) + chunk(b"IEND", b""))
    return base64.b64encode(png).decode()


class ReceiveWitness(Witness):
    def model(self, path, body):
        with self.lock:
            self.counts["model_requests"] += 1
        raise RuntimeError("unexpected model request")

    def action(self, path, body):
        if path == "/get_group_info":
            with self.lock:
                self.counts["group_profile_requests"] += 1
        if path == "/get_image":
            with self.lock:
                self.counts["media_lookup_requests"] += 1
            return {"status": "ok", "retcode": 0, "data": {"file": ""}}, None
        if path in ("/get_login_info", "/get_group_info"):
            return super().action(path, body)
        with self.lock:
            self.counts["unexpected_actions"] += 1
        raise RuntimeError("unexpected action")


def reference_image(i):
    return {"url": f"https://media.fixture.invalid/photo/{i}.png", "file": f"synthetic-file-{i}"}


def peer_counts(raw, count_media=False):
    """Count token lookups separately from unexpected outbound work.

    The photo URL is intentionally unroutable in the isolated benchmark.
    """
    receipt = json.loads(raw)
    profiles = receipt["counts"].pop("group_profile_requests", 0)
    media = receipt["counts"].pop("media_lookup_requests", 0) if count_media else 0
    require(receipt == {"counts": {}, "acks": {}, "errors": 0, "observations": 0},
            "receive-only workload attempted model or outbound actions")
    return {"group_profile_requests": profiles, "media_lookup_requests": media}


def scene_config(i):
    return dict(id=SCENES[i], kind="group", adapterId="snowluma", accountId="42",
                platformSceneId=str(200001 + i), name=f"Synthetic receive group {i}",
                participationEnabled=False, learningEnabled=False, proactiveEnabled=False)


def post_event(i, timestamp, token, recall=False, image=None):
    body = dict(self_id=42, group_id=200001 + i % SCENE_COUNT, user_id=7 + i % 20,
                message_id=FIRST_MESSAGE + i, time=timestamp)
    if recall:
        body.update(post_type="notice", notice_type="group_recall", operator_id=body["user_id"])
    else:
        body.update(post_type="message", message_type="group", sub_type="normal",
                    message=[dict(type="text", data={"text": f"Synthetic receive {i}."})],
                    sender=dict(user_id=body["user_id"], nickname="Synthetic sender"))
        if image is not None:
            body["message"].append(dict(type="image", data={"base64": image} if isinstance(image, str) else image))
    signature = hmac.new(token.encode(), json.dumps(body).encode(), hashlib.sha1).hexdigest()
    before = time.monotonic_ns()
    try:
        status, _ = ask(SNOW_EVENT_PORT, "/onebot/events", "POST", body,
                        {"X-Self-ID": "42", "Content-Type": "application/json", "X-Signature": "sha1=" + signature})
    except HTTPError as failure:
        status = failure.code
    except (URLError, TimeoutError) as failure:
        raise ReceiveFailure("image_transport" if image else "text_transport") from failure
    if status != 204:
        raise ReceiveFailure("image_status" if image else "text_status", status)
    return time.monotonic_ns() - before


def wait_until(deadline):
    time.sleep(max(0, (deadline - time.monotonic_ns()) / 1e9))


def expected_id(i):
    return SCENES[i % SCENE_COUNT] + ":m:" + encoded(str(FIRST_MESSAGE + i))


def verify_live(port, admin, with_images):
    images = 0
    history_ns = []
    for scene in range(SCENE_COUNT):
        path = f"/api/scenes/{SCENES[scene]}/history?source=local"
        started = time.monotonic_ns()
        items = admin_read(port, admin, path)["items"]
        history_ns.append(time.monotonic_ns() - started)
        available = {item["id"]: item for item in items if item.get("status") == "available"}
        expected = {expected_id(n): n for n in range(scene, EVENTS, SCENE_COUNT)}
        require(available.keys() == expected.keys(), "receive history mismatch")
        if with_images:
            for id, n in expected.items():
                parts = available[id]["parts"]
                require([p["type"] for p in parts] == (["text", "media"] if has_image(n) else ["text"]),
                        "caption or image part missing or out of order")
                images += int(has_image(n))
    status = admin_read(port, admin, "/api/learning/status")
    require(not any(status[k] for k in ("accepted", "queued", "active", "completed", "failed", "retried")),
            "learning ran in receive-only workload")
    return {"retained_live": EVENTS, **({"retained_live_image_parts": images, "history_metadata_http": quantiles(history_ns)}
                                          if with_images else {})}


def drive(port, timestamp, admin, token, with_images, with_references=False):
    photos = tuple(synthetic_image(n) for n in range(8)) if with_images and not with_references else ()
    ask(SNOW_ACTION_PORT, "/reset", "POST", {})
    start = time.monotonic_ns() + 250_000_000
    bursts = EVENTS // BURST

    def reads():
        samples = {path: [] for path in ROUTES}
        for j in range(bursts // 2):
            wait_until(start + (2 * j) * INTERVAL_NS + 10_000_000)
            path = ROUTES[j % len(ROUTES)]
            begin = time.monotonic_ns()
            try:
                value = admin_read(port, admin, "/api/" + path)
            except HTTPError as failure:
                raise ReceiveFailure("admin_status", failure.code) from failure
            except (URLError, TimeoutError) as failure:
                raise ReceiveFailure("admin_transport") from failure
            samples[path].append(time.monotonic_ns() - begin)
            if path == ROUTES[-1]:
                if value["total"] != MEMES or len(value["items"]) != 12:
                    raise ReceiveFailure("meme_page")
        return {path: quantiles(ns) for path, ns in samples.items()}

    def submit_event(i, due):
        delay = time.monotonic_ns() - due
        photo = None
        if with_images and has_image(i):
            photo = reference_image(i) if with_references else photos[(i // 20) % len(photos)]
        return post_event(i, timestamp, token, image=photo), delay

    with ThreadPoolExecutor(max_workers=BURST + 1) as pool:
        reader = pool.submit(reads)
        inflight = []
        lateness = 0
        for burst in range(bursts):
            due = start + burst * INTERVAL_NS
            wait_until(due)
            lateness = max(lateness, time.monotonic_ns() - due)
            inflight.extend(pool.submit(submit_event, i, due)
                            for i in range(burst * BURST, (burst + 1) * BURST))
        end = start + (bursts + 25) * INTERVAL_NS
        wait_until(end)
        reader_pending = not reader.done()
        if reader_pending or not all(result.done() for result in inflight):
            raise ReceiveFailure("fixed_window", burst_lateness_ns=lateness,
                                 pending_events=sum(not result.done() for result in inflight),
                                 pending_reader=int(reader_pending))
        latencies, delays = zip(*(result.result() for result in inflight), strict=True)
        admin_http = reader.result()
    dispatch_delay = max(delays)
    if lateness >= INTERVAL_NS or dispatch_delay >= 500_000_000:
        raise ReceiveFailure("burst_deadline", burst_lateness_ns=lateness, dispatch_delay_ns=dispatch_delay,
                             dispatch_over_deadline=sum(delay >= 500_000_000 for delay in delays),
                             ack_p95_us=round(quantiles(latencies)["p95_ms"] * 1000))
    _, raw = ask(SNOW_ACTION_PORT, "/receipt")
    try:
        peer = peer_counts(raw, count_media=with_references)
    except (RuntimeError, KeyError, ValueError) as failure:
        raise ReceiveFailure("peer_witness") from failure
    result = {"events": EVENTS, "model_requests": 0, "outbound_sends": 0,
            **peer,
            "ingress_http": quantiles(latencies), "admin_http": admin_http,
            "max_burst_lateness_ms": lateness / 1e6, "max_dispatch_delay_ms": dispatch_delay / 1e6}
    if with_images:
        result["image_ingress_http"] = quantiles([ns for i, ns in enumerate(latencies) if has_image(i)])
        result["text_ingress_http"] = quantiles([ns for i, ns in enumerate(latencies) if not has_image(i)])
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("mode", choices=("serve", "recall", "drive", "verify", "receipt"))
    parser.add_argument("--owner-port", type=int)
    parser.add_argument("--timestamp", type=int)
    images = parser.add_mutually_exclusive_group()
    images.add_argument("--with-images", action="store_true")
    images.add_argument("--with-reference-images", action="store_true")
    args = parser.parse_args()
    if args.mode == "serve":
        path = Path("/tmp/receive-witness")
        path.mkdir()
        action, model = listen(ReceiveWitness(path), SNOW_ACTION_PORT, MODEL_PORT, os.environ["HE_MIX_SNOW_TOKEN"])
        threading.Thread(target=model.serve_forever, daemon=True).start()
        action.serve_forever()
    elif args.mode == "recall":
        for i in range(-RECALLS, 0):
            post_event(i, args.timestamp, os.environ["HE_MIX_EVENT_TOKEN"], recall=True)
    elif args.mode == "drive":
        try:
            result = drive(args.owner_port, args.timestamp, os.environ["HUMANENGINE_ADMIN_TOKEN"],
                           os.environ["HE_MIX_EVENT_TOKEN"], args.with_images or args.with_reference_images,
                           args.with_reference_images)
        except ReceiveFailure as failure:
            result = {"fixture_failure": failure.code, "http_status": failure.status, **failure.timing}
        print(json.dumps(result))
    elif args.mode == "receipt":
        _, body = ask(SNOW_ACTION_PORT, "/receipt")
        print(body.decode())
    else:
        print(json.dumps(verify_live(args.owner_port, os.environ["HUMANENGINE_ADMIN_TOKEN"], args.with_images or args.with_reference_images)))


if __name__ == "__main__":
    main()
