#!/usr/bin/env python3
"""Assert every code path agrees on the pinned model snapshots.

A pin that lives only in a document is not a pin: the runner, the Go selector
and the retrieval evaluation must all resolve the same repository revision.
This test reads the constants out of the source instead of importing them, so
it fails loudly when one side drifts.
"""
from __future__ import annotations

import json
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
PINS = ROOT / "scripts" / "model-revisions.json"
SELECT_GO = ROOT / "internal" / "asrprovider" / "select.go"
ASR_PY = ROOT / "scripts" / "local-asr.py"


def load_pins() -> dict:
    return json.loads(PINS.read_text(encoding="utf-8"))["models"]


def go_const(name: str) -> str:
    source = SELECT_GO.read_text(encoding="utf-8")
    match = re.search(rf'^\s*{re.escape(name)}\s*=\s*"([^"]+)"', source, re.MULTILINE)
    if not match:
        raise AssertionError(f"internal/asrprovider/select.go has no constant {name}")
    return match.group(1)


def python_dict(name: str) -> dict[str, str]:
    source = ASR_PY.read_text(encoding="utf-8")
    match = re.search(rf"^{re.escape(name)}\s*=\s*\{{(.*?)^\}}", source, re.MULTILINE | re.DOTALL)
    if not match:
        raise AssertionError(f"scripts/local-asr.py has no {name}")
    return dict(re.findall(r'"([^"]+)"\s*:\s*"([^"]+)"', match.group(1)))


class ModelPinTests(unittest.TestCase):
    def test_go_selector_matches_pins(self) -> None:
        pins = load_pins()
        self.assertEqual(go_const("defaultARKModel"), pins["asr_ark"]["repo_id"])
        self.assertEqual(go_const("defaultARKRevision"), pins["asr_ark"]["revision"])
        self.assertEqual(go_const("defaultQwenModel"), pins["asr_qwen"]["repo_id"])
        self.assertEqual(go_const("defaultQwenRevision"), pins["asr_qwen"]["revision"])

    def test_runner_defaults_match_pins(self) -> None:
        pins = load_pins()
        self.assertEqual(python_dict("DEFAULT_MODELS"), {
            "ark": pins["asr_ark"]["repo_id"],
            "qwen": pins["asr_qwen"]["repo_id"],
        })
        self.assertEqual(python_dict("DEFAULT_REVISIONS"), {
            "ark": pins["asr_ark"]["revision"],
            "qwen": pins["asr_qwen"]["revision"],
        })

    def test_go_whisper_selector_matches_pins(self) -> None:
        pins = load_pins()
        self.assertEqual(go_const("defaultWhisperLargeV3Model"), pins["asr_whisper_large_v3"]["repo_id"])
        self.assertEqual(go_const("defaultWhisperLargeV3Revision"), pins["asr_whisper_large_v3"]["revision"])
        self.assertEqual(go_const("defaultWhisperTurboModel"), pins["asr_whisper_turbo"]["repo_id"])
        self.assertEqual(go_const("defaultWhisperTurboRevision"), pins["asr_whisper_turbo"]["revision"])

    def test_runner_whisper_aliases_match_pins(self) -> None:
        pins = load_pins()
        self.assertEqual(python_dict("WHISPER_MODELS"), {
            "large-v3": pins["asr_whisper_large_v3"]["repo_id"],
            "turbo": pins["asr_whisper_turbo"]["repo_id"],
        })
        self.assertEqual(python_dict("WHISPER_REVISIONS"), {
            "large-v3": pins["asr_whisper_large_v3"]["revision"],
            "turbo": pins["asr_whisper_turbo"]["revision"],
        })

    def test_whisper_pins_carry_model_bin_sha256(self) -> None:
        pins = load_pins()
        for name in ("asr_whisper_large_v3", "asr_whisper_turbo"):
            with self.subTest(model=name):
                self.assertRegex(pins[name]["model_bin_sha256"], r"^[0-9a-f]{64}$")

    def test_pins_are_commit_shas(self) -> None:
        for name, model in load_pins().items():
            with self.subTest(model=name):
                self.assertRegex(model["revision"], r"^[0-9a-f]{40}$")
                self.assertTrue(model["repo_id"])
                digest = model.get("safetensors_sha256")
                if digest is not None:
                    self.assertRegex(digest, r"^[0-9a-f]{64}$")


if __name__ == "__main__":
    unittest.main()
