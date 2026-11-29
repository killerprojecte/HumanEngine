from hashlib import sha256
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from urllib.error import HTTPError

import packaged_mixed_benchmark as benchmark
from packaged_mixed_benchmark import mix, verify_limits


class MixedBenchmarkTests(unittest.TestCase):
    def test_go_comparison_records_exact_arms_on_the_same_fixture(self):
        baseline, candidate = "a" * 40, "b" * 40
        with tempfile.TemporaryDirectory() as scratch:
            report = Path(scratch) / "evidence.json"
            argv = ["receive", "--ts-image", "ts", "--ts-tools-image", "tools",
                    "--go-image", "candidate", "--go-revision", candidate,
                    "--go-baseline-image", "baseline", "--go-baseline-revision", baseline,
                    "--receive-only", "--external-snow-package", scratch, "--evidence", str(report)]
            with (patch("sys.argv", argv), patch.object(benchmark, "load_packages", return_value={}),
                  patch.object(Path, "read_text", return_value='{"version":"synthetic"}'),
                  patch.object(benchmark.os, "sched_getaffinity", return_value={0, 1}),
                  patch.object(benchmark.ReceiveOnly, "run", autospec=True) as run,
                  patch.object(benchmark.ReceiveOnly, "cleanup", return_value=True)):
                self.assertEqual(benchmark.main(), 0)
                trial, = run.call_args.args
                self.assertEqual(trial.order, ("go_baseline", "go", "go", "go_baseline"))
                self.assertEqual(trial.args.go_baseline_image, "baseline")
                self.assertEqual(trial.args.go_image, "candidate")
            evidence = json.loads(report.read_text())
            self.assertEqual(evidence["kind"], "paired_go_receive_only")
            self.assertEqual(evidence["go_baseline_revision"], baseline)
            self.assertEqual(evidence["go_revision"], candidate)

    def test_inline_guest_arms_share_host_and_mount_distinct_packages(self):
        revision = "a" * 40
        with tempfile.TemporaryDirectory() as scratch:
            root = Path(scratch)
            for name in ("baseline", "candidate"):
                package = root / name
                package.mkdir()
                for plugin, filename in benchmark.PACKAGES.items():
                    artifact = filename.removesuffix(".v2.json") + ".wasm"
                    data = name.encode() if plugin == "snowluma" else plugin.encode()
                    (package / artifact).write_bytes(data)
                    (package / filename).write_text(json.dumps(
                        dict(id=plugin, apiVersion=2, version=name if plugin == "snowluma" else "other",
                             artifact=artifact, artifactSha256=sha256(data).hexdigest())))
            report = root / "evidence.json"
            argv = ["receive", "--ts-image", "ts", "--ts-tools-image", "tools",
                    "--go-image", "same-host", "--go-revision", revision,
                    "--go-baseline-snow-package", str(root / "baseline"),
                    "--external-snow-package", str(root / "candidate"),
                    "--receive-only", "--receive-images", "--evidence", str(report)]

            def check_window(trial, arm, timestamp, index):
                class Started(Exception):
                    pass

                name = "baseline" if arm == "go_baseline" else "candidate"
                with patch.object(trial, "start", side_effect=Started) as start:
                    with self.assertRaises(Started):
                        benchmark.Mixed.window(trial, arm, timestamp, index)
                self.assertEqual(start.call_args.args, ("go",))
                self.assertEqual(start.call_args.kwargs["image"], "same-host")
                self.assertIn(f"type=bind,source={root / name},target=/app/plugins,readonly",
                              start.call_args.kwargs["runtime_args"])
                # Return only the evidence fields printed by main.
                return dict.fromkeys(("engine", "owner_cgroup", "admin_http", "model_requests", "outbound_sends",
                                      "group_profile_requests", "durable_arrivals", "ingress_http",
                                      "image_ingress_http", "text_ingress_http", "retained_live_image_parts",
                                      "history_metadata_http", "media_lookup_requests",
                                      "media_lookup_requests_after_history", "snowluma_artifact_sha256"), None)

            with (patch("sys.argv", argv),
                  patch.object(benchmark.os, "sched_getaffinity", return_value={0, 1}),
                  patch.object(benchmark.ReceiveOnly, "image", side_effect=lambda name, _: name) as image,
                  patch.object(Path, "is_file", return_value=True),
                  patch.object(benchmark.ReceiveOnly, "start_peer"),
                  patch.object(benchmark.ReceiveOnly, "seed_pair"),
                  patch.object(benchmark.ReceiveOnly, "clone", autospec=True,
                               side_effect=lambda trial, name: trial.created.append(trial.active_volume)),
                  patch.object(benchmark.ReceiveOnly, "window", autospec=True, side_effect=check_window) as window,
                  patch.object(benchmark.ReceiveOnly, "cleanup", return_value=True),
                  patch.object(benchmark, "docker"),
                  patch("builtins.print")):
                self.assertEqual(benchmark.main(), 0, report.read_text())
                self.assertEqual([call.args[1] for call in window.call_args_list],
                                 ["go_baseline", "go", "go", "go_baseline"])
                self.assertEqual(image.call_args_list[-1].args, ("same-host", revision))
                self.assertEqual(image.call_count, 3)
            evidence = json.loads(report.read_text())
            self.assertEqual(evidence["kind"], "paired_snowluma_guest_inline_receive")
            for section, data in (("baseline_packages", b"baseline"), ("external_packages", b"candidate")):
                self.assertEqual(evidence[section]["snowluma"]["artifact"], sha256(data).hexdigest())

    def test_mixed_drive_cli_encodes_signed_ingress_rejection(self):
        def ask(port, path, *args):
            if path == "/onebot/events":
                raise HTTPError("http://fixture.invalid", 422, "untrusted failure detail", {}, None)
            return 200, b"{}"

        with (patch("sys.argv", ["mixed", "drive", "--owner-port", "7", "--timestamp", "10"]),
              patch.dict(mix.os.environ, HUMANENGINE_ADMIN_TOKEN="synthetic", HE_MIX_EVENT_TOKEN="synthetic"),
              patch.object(mix, "admin_read", return_value={"completed": 0}),
              patch.object(mix, "ask", side_effect=ask), patch.object(mix.time, "sleep"),
              patch.object(mix, "READS", 1), patch("builtins.print") as output):
            mix.main()
        result = json.loads(output.call_args.args[0])
        self.assertEqual(result, dict(fixture_failure="mixed_ingress", http_status=422, event_index=0))
        report = {}
        with self.assertRaisesRegex(RuntimeError, "synthetic mixed fixture failed"):
            benchmark.require_fixture_success(result, report)
        self.assertEqual(report, dict(fixture_failure="mixed_ingress", fixture_http_status=422,
                                      fixture_mixed_evidence={"event_index": 0}))

    def test_ack_failure_reports_model_counts_and_missing_ack_without_payload(self):
        def ask(port, path, *args):
            if path == "/receipt":
                return 200, json.dumps({
                    "errors": 0, "observations": mix.COUNT // 2, "counts": mix.COUNTS, "acks": {}
                }).encode()
            return (204 if path == "/onebot/events" else 200), b""

        with (patch.object(mix, "admin_read", return_value={"completed": 0}),
              patch.object(mix, "ask", side_effect=ask), patch.object(mix.time, "sleep"),
              patch.object(mix, "READS", 0), self.assertRaises(mix.DriveFailure) as failed):
            mix.drive(7, 10, "synthetic", "synthetic")
        result = failed.exception.receipt
        self.assertEqual(result["fixture_failure"], "mixed_ack_window")
        self.assertEqual(result["acks_missing"], mix.COUNT)
        self.assertEqual(result["model_counts"], mix.COUNTS)

        result["extra_payload"] = "should not be reported"
        result["model_counts"] = {**mix.COUNTS, "untrusted": 1, "vision": "untrusted string"}
        result["witness_errors"] = True
        report = {}
        with self.assertRaisesRegex(RuntimeError, "synthetic mixed fixture failed"):
            benchmark.require_fixture_success(result, report)
        evidence = report["fixture_mixed_evidence"]
        self.assertNotIn("extra_payload", evidence)
        self.assertNotIn("witness_errors", evidence)
        self.assertEqual(evidence["acks_missing"], mix.COUNT)
        self.assertEqual(evidence["model_counts"], {key: value for key, value in mix.COUNTS.items() if key != "vision"})

    def test_limits_require_one_cpu_equal_ram_and_no_swap(self):
        with tempfile.TemporaryDirectory() as scratch:
            cage = Path(scratch)
            for name, value in (("cpu.max", "100000 100000"), ("memory.max", str(1536 * 1024**2)),
                                ("memory.swap.max", "0")):
                (cage / name).write_text(value)
            self.assertEqual(verify_limits(cage)["cpu_max_usec"], {"quota": 100000, "period": 100000})
            (cage / "memory.swap.max").write_text("1048576")
            with self.assertRaisesRegex(RuntimeError, "cgroup limits"):
                verify_limits(cage)

    def test_physical_ack_requires_exact_quoted_output_and_is_not_replayable(self):
        with tempfile.TemporaryDirectory() as scratch:
            witness = mix.Witness(Path(scratch))
            body = dict(group_id=900, message=[dict(type="reply", data={"id": "101"}),
                                              dict(type="text", data={"text": mix.REPLY})])
            response, lane = witness.action("/send_group_msg", body)
            self.assertEqual(response["data"]["message_id"], 999)
            self.assertEqual(lane, 0)
            self.assertEqual(witness.snapshot()["acks"], {})
            witness.ack(lane)
            self.assertGreater(witness.snapshot()["acks"][lane], 0)
            with self.assertRaisesRegex(RuntimeError, "duplicate"):
                witness.ack(lane)
            body["message"][0]["data"]["id"] = "102"
            with self.assertRaisesRegex(RuntimeError, "wrong reply wire"):
                witness.action("/send_group_msg", body)
            witness.reset()
            self.assertEqual(witness.snapshot()["acks"], {})

    def test_planner_requires_the_right_scene_and_uses_input_target(self):
        with tempfile.TemporaryDirectory() as scratch:
            witness = mix.Witness(Path(scratch))
            stages = [{"function": {"name": "participation__decide"}}]
            messages = [{"id": mix.SOURCES[1], "parts": [{"text": f"Mix sample 1: {mix.FACTS[1]}"}]}]

            def call():
                return witness.model("/v1/chat/completions",
                                     {"model": "mixed-load", "tools": stages,
                                      "messages": [{"role": "user", "content": json.dumps({"messages": messages})}]})
            reply = call()["choices"][0]["message"]["tool_calls"][0]["function"]
            self.assertEqual(json.loads(reply["arguments"])["targetMessageIds"], [mix.SOURCES[1]])
            messages.append({"id": mix.SOURCES[10], "parts": []})
            with self.assertRaisesRegex(RuntimeError, "foreign scene"):
                call()
            self.assertEqual(witness.snapshot()["counts"], {"participation__decide": 1})

    def test_publication_workflow_uses_separate_local_artifacts_and_no_release(self):
        workflow = (Path(__file__).resolve().parents[3] / ".github/workflows/golang-package-mixed-benchmark.yml").read_text()
        self.assertIn("branches: [feat/refactor-golang]", workflow)
        self.assertIn("PREVIEW_PLUGIN_PROFILE=without-snowluma", workflow)
        self.assertIn("wasm-snowluma-http-preview", workflow)
        self.assertIn('--external-snow-package "$RUNNER_TEMP/snowluma-preview"', workflow)
        self.assertIn("--target build", workflow)
        self.assertIn("paired-mixed.json", workflow)
        self.assertNotRegex(workflow, r"docker (push|login)|push: true|permissions: write")
