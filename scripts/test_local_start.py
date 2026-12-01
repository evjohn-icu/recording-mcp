import json
import os
import shutil
import subprocess
import tempfile
import textwrap
import time
import unittest
from pathlib import Path

WORKER = """#!/usr/bin/env python3
import json, os, signal, sys, time
role = 'worker'
open(os.environ['ARGS_LOG'], 'a').write(role + ' ' + json.dumps(sys.argv[1:]) + '\\n')
signal.signal(signal.SIGTERM, lambda *_: (open(os.environ['STOP_MARKER'], 'w').write('stopped'), sys.exit(0)))
open(os.environ['READY_MARKER'] + '.' + role, 'w').write('ready')
if os.environ['FAIL_CHILD'] == role:
 deadline = time.time() + 5
 while not os.path.exists(os.environ['READY_MARKER'] + '.web') and time.time() < deadline:
  time.sleep(.02)
 time.sleep(.1)
 sys.exit(7)
while True: time.sleep(1)
"""

WEB = """#!/usr/bin/env python3
import json, os, signal, sys, time
role = 'web'
open(os.environ['ARGS_LOG'], 'a').write(role + ' ' + json.dumps(sys.argv[1:]) + '\\n')
signal.signal(signal.SIGTERM, lambda *_: (open(os.environ['STOP_MARKER'], 'w').write('stopped'), sys.exit(0)))
if os.environ.get('IGNORE_TERM') == '1':
 signal.signal(signal.SIGTERM, lambda *_: open(os.environ['STOP_MARKER'], 'w').write('ignored'))
 signal.alarm(15)
open(os.environ['READY_MARKER'] + '.' + role, 'w').write('ready')
if os.environ['FAIL_CHILD'] == role:
 deadline = time.time() + 5
 while not os.path.exists(os.environ['READY_MARKER'] + '.worker') and time.time() < deadline:
  time.sleep(.02)
 time.sleep(.1)
 sys.exit(9)
while True: time.sleep(1)
"""


def flag_value(argv: list[str], flag: str) -> str:
    index = argv.index(flag)
    return argv[index + 1]


class LocalStartTests(unittest.TestCase):
    def run_fake_pair(self, failing, configured=False, local_asr=False, embedding=False, extra_env=None):
        with tempfile.TemporaryDirectory(prefix="local-start-test-") as tmp:
            root = Path(tmp)
            (root / "scripts").mkdir()
            (root / "bin").mkdir()
            (root / "web" / "dist").mkdir(parents=True)
            (root / "web" / "dist" / "index.html").write_text("fixture")
            shutil.copy(Path(__file__).parents[1] / "scripts" / "local-start.sh", root / "scripts" / "local-start.sh")
            log = root / "args.log"
            stopped = root / "peer-stopped"
            for name, body in {"context-worker": WORKER, "context-web": WEB}.items():
                path = root / "bin" / name
                path.write_text(textwrap.dedent(body))
                path.chmod(0o755)
            env = {k: v for k, v in os.environ.items()
                   if not k.startswith(("GENERATOR_", "WORLDLINE_", "BRIEF_POLISH_", "ASR_",
                                        "EMBED_", "SEMANTIC_", "CONSOLIDATE_"))
                   and k not in ("DAILY_SEARCH", "WORKER_STAGES", "WORKER_HEALTH_PORT", "ALLOW_SYNTHETIC")}
            env.update(ARGS_LOG=str(log), STOP_MARKER=str(stopped), READY_MARKER=str(root / "ready"),
                       FAIL_CHILD=failing)
            if local_asr:
                env.update(ASR_PROVIDER="ark", ASR_BACKEND="ark", ASR_MODEL="/models/ark",
                           ASR_SCRIPT="/opt/asr/run.py",
                           ASR_PYTHON="/opt/asr/bin/python", ASR_DEVICE="cuda:1", ASR_REVISION="deadbeef")
            if embedding:
                env.update(EMBED_PROVIDER="local", EMBED_ENDPOINT="http://127.0.0.1:8790/v1/embeddings",
                           EMBED_MODEL="Qwen/Qwen3-Embedding-0.6B", EMBED_DIMS="1024", EMBED_KEY_ENV="",
                           SEMANTIC_PROVIDER="openai", SEMANTIC_ENDPOINT="http://127.0.0.1:8790/v1/embeddings",
                           SEMANTIC_MODEL="Qwen/Qwen3-Embedding-0.6B", SEMANTIC_DIMS="1024", SEMANTIC_KEY_ENV="")
            if configured:
                env.update(BRIEF_POLISH_PI_PROVIDER="fixture-provider", BRIEF_POLISH_MODEL="fixture-model",
                           BRIEF_POLISH_PI_MODELS_FILE="/tmp/synthetic models.json",
                           GENERATOR_PROVIDER="openai",
                           GENERATOR_ENDPOINT="http://127.0.0.1:18080/v1/chat/completions",
                           GENERATOR_MODEL="synthetic-config-only",
                           WORLDLINE_DECISION_URL="http://127.0.0.1:18799/v1/systemone")
            if extra_env:
                env.update(extra_env)
            proc = subprocess.run(
                [str(root / "scripts" / "local-start.sh"), "fixture", "28771", str(root / "profiles with spaces")],
                env=env, capture_output=True, text=True, timeout=10,
            )
            self.assertEqual(proc.returncode, 7 if failing == "worker" else 9, proc.stderr)
            self.assertTrue(stopped.exists(), "the surviving child was not stopped")
            argv = {}
            for line in log.read_text().splitlines():
                role, payload = line.split(" ", 1)
                argv[role] = json.loads(payload)
            self.assertEqual(set(argv), {"web", "worker"})
            for role in ("web", "worker"):
                self.assertEqual(flag_value(argv[role], "--profile"), "fixture")
                self.assertEqual(flag_value(argv[role], "--profiles-root"), str(root / "profiles with spaces"))
            if configured:
                web = argv["web"]
                self.assertEqual(flag_value(web, "--brief-polish-pi-provider"), "fixture-provider")
                self.assertEqual(flag_value(web, "--brief-polish-model"), "fixture-model")
                self.assertEqual(flag_value(web, "--brief-polish-pi-models-file"), "/tmp/synthetic models.json")
                self.assertNotIn("--brief-polish-endpoint", web)
                self.assertEqual(flag_value(argv["worker"], "--generator"), "openai")
                self.assertEqual(flag_value(argv["worker"], "--generator-url"),
                                 "http://127.0.0.1:18080/v1/chat/completions")
                self.assertEqual(flag_value(argv["worker"], "--generator-model"), "synthetic-config-only")
                self.assertEqual(flag_value(argv["worker"], "--worldline-decision-url"),
                                 "http://127.0.0.1:18799/v1/systemone")
                self.assertEqual(flag_value(web, "--worldline-decision-url"),
                                 "http://127.0.0.1:18799/v1/systemone")
            else:
                self.assertEqual(flag_value(argv["worker"], "--generator"), "off")
                if not embedding:
                    self.assertEqual(flag_value(argv["worker"], "--embed-provider"), "hash")
                    self.assertNotIn("--embed-input-type", argv["worker"])
                    self.assertNotIn("--semantic-input-type", argv["web"])
                for role in ("web", "worker"):
                    self.assertNotIn("--brief-polish", argv[role])
            if embedding:
                worker, web = argv["worker"], argv["web"]
                self.assertEqual(flag_value(worker, "--embed-provider"), "openai")
                self.assertEqual(flag_value(worker, "--embed-endpoint"), "http://127.0.0.1:8790/v1/embeddings")
                self.assertEqual(flag_value(worker, "--embed-model"), "Qwen/Qwen3-Embedding-0.6B")
                self.assertEqual(flag_value(worker, "--embed-dims"), "1024")
                self.assertEqual(flag_value(worker, "--embed-key-env"), "")
                self.assertNotIn("--embed_endpoint", worker)
                self.assertIn("--embed-input-type", worker)
                self.assertEqual(flag_value(web, "--semantic-provider"), "openai")
                self.assertEqual(flag_value(web, "--semantic-endpoint"), "http://127.0.0.1:8790/v1/embeddings")
                self.assertEqual(flag_value(web, "--semantic-model"), "Qwen/Qwen3-Embedding-0.6B")
                self.assertEqual(flag_value(web, "--semantic-dims"), "1024")
                self.assertEqual(flag_value(web, "--semantic-key-env"), "")
                self.assertNotIn("--semantic_endpoint", web)
                self.assertIn("--semantic-input-type", web)
            if local_asr:
                for role in ("web", "worker"):
                    args = argv[role]
                    self.assertEqual(flag_value(args, "--asr-provider"), "ark")
                    self.assertEqual(flag_value(args, "--asr-backend"), "ark")
                    self.assertEqual(flag_value(args, "--asr-model"), "/models/ark")
                    self.assertEqual(flag_value(args, "--asr-python"), "/opt/asr/bin/python")
                    self.assertEqual(flag_value(args, "--asr-device"), "cuda:1")
                    self.assertEqual(flag_value(args, "--asr-revision"), "deadbeef")
                    self.assertEqual(flag_value(args, "--asr-script"), "/opt/asr/run.py")
            return argv

    def test_worker_exit_stops_web_and_propagates_status(self):
        self.run_fake_pair("worker")

    def test_worker_failure_reaps_web_even_when_it_ignores_term(self):
        self.run_fake_pair("worker", extra_env={"IGNORE_TERM": "1"})

    def test_web_exit_stops_worker_and_propagates_status(self):
        self.run_fake_pair("web")

    def test_explicit_model_configuration_reaches_both_services(self):
        self.run_fake_pair("worker", configured=True)

    def test_local_asr_configuration_reaches_both_services(self):
        self.run_fake_pair("worker", local_asr=True)

    def test_whisper_precision_language_and_audio_config_reach_both_services(self):
        argv = self.run_fake_pair("worker", extra_env={
            "ASR_PROVIDER": "whisper", "ASR_MODEL": "turbo",
            "ASR_DTYPE": "int8_float16", "ASR_LANGUAGE": "French",
            "AUDIO_ANALYSIS_CONFIG": "/tmp/synthetic analysis.json",
        })
        for args in argv.values():
            self.assertEqual(flag_value(args, "--asr-provider"), "whisper")
            self.assertEqual(flag_value(args, "--asr-model"), "turbo")
            self.assertEqual(flag_value(args, "--asr-dtype"), "int8_float16")
            self.assertEqual(flag_value(args, "--asr-language"), "French")
            self.assertEqual(flag_value(args, "--audio-analysis-config"), "/tmp/synthetic analysis.json")

    def test_embedding_configuration_reaches_both_services(self):
        self.run_fake_pair("worker", embedding=True)

    def test_pi_consolidation_omits_implicit_generator_flag(self):
        argv = self.run_fake_pair("worker", extra_env={
            "CONSOLIDATE_PI_PROVIDER": "fixture-provider",
            "CONSOLIDATE_PI_MODELS_FILE": "/tmp/synthetic models.json",
            "CONSOLIDATE_MODEL": "saved-model",
        })
        worker = argv["worker"]
        self.assertNotIn("--consolidate-generator", worker)
        self.assertEqual(flag_value(worker, "--consolidate-pi-provider"), "fixture-provider")
        self.assertEqual(flag_value(worker, "--consolidate-pi-models-file"), "/tmp/synthetic models.json")
        self.assertEqual(flag_value(worker, "--consolidate-model"), "saved-model")
        self.assertNotIn("--consolidate-pi-provider", argv["web"])

    def test_pi_consolidation_preserves_explicit_generator_for_validation(self):
        for generator in ("off", "openai", "synthetic"):
            with self.subTest(generator=generator):
                argv = self.run_fake_pair("worker", extra_env={
                    "CONSOLIDATE_PI_PROVIDER": "fixture-provider",
                    "CONSOLIDATE_PROVIDER": generator,
                })
                self.assertEqual(flag_value(argv["worker"], "--consolidate-generator"), generator)
                self.assertEqual(flag_value(argv["worker"], "--consolidate-pi-provider"), "fixture-provider")

    def test_selected_stages_only_reach_worker(self):
        argv = self.run_fake_pair("worker", extra_env={"WORKER_STAGES": "embed,consolidate"})
        self.assertEqual(flag_value(argv["worker"], "--stages"), "embed,consolidate")
        self.assertNotIn("--stages", argv["web"])

    def test_daily_search_is_explicit_and_only_reaches_web(self):
        for enabled in ("1", "0"):
            with self.subTest(enabled=enabled):
                argv = self.run_fake_pair("worker", embedding=True, extra_env={"DAILY_SEARCH": enabled})
                self.assertEqual("--daily-search" in argv["web"], enabled == "1")
                self.assertNotIn("--daily-search", argv["worker"])

    def test_missing_built_site_fails_before_launch(self):
        with tempfile.TemporaryDirectory(prefix="local-start-test-") as tmp:
            root = Path(tmp)
            (root / "scripts").mkdir()
            (root / "bin").mkdir()
            (root / "web" / "dist").mkdir(parents=True)
            shutil.copy(Path(__file__).parents[1] / "scripts" / "local-start.sh", root / "scripts" / "local-start.sh")
            for name in ("context-web", "context-worker"):
                path = root / "bin" / name
                path.write_text("#!/bin/sh\nexit 99\n")
                path.chmod(0o755)
            proc = subprocess.run([str(root / "scripts" / "local-start.sh"), "fixture"],
                                  capture_output=True, text=True, timeout=2)
            self.assertEqual(proc.returncode, 1)
            self.assertIn("run make web first", proc.stderr)


if __name__ == "__main__":
    unittest.main()
