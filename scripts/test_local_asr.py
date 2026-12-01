#!/usr/bin/env python3
"""Unit tests for the offline ASR runner's window planning and dry-run output."""
from __future__ import annotations

import importlib.util
import json
import os
import pathlib
import subprocess
import sys
import tempfile
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "scripts" / "local-asr.py"


def load_runner():
    spec = importlib.util.spec_from_file_location("local_asr_runner", SCRIPT)
    module = importlib.util.module_from_spec(spec)
    assert spec.loader is not None
    spec.loader.exec_module(module)
    return module


class WindowPlanTests(unittest.TestCase):
    def test_windows_share_overlap_and_clamp_last(self):
        runner = load_runner()
        self.assertEqual(
            runner.plan_windows(31000, 30000, 2000),
            [(0, 30000), (28000, 31000)],
        )
        self.assertEqual(runner.plan_windows(30000, 30000, 2000), [(0, 30000)])
        self.assertEqual(runner.plan_windows(0, 30000, 2000), [])

    def test_invalid_overlap_is_rejected(self):
        runner = load_runner()
        with self.assertRaises(ValueError):
            runner.plan_windows(1000, 30000, 30000)
        with self.assertRaises(ValueError):
            runner.plan_windows(1000, 0, 0)

    def test_clean_text_strips_special_tokens(self):
        runner = load_runner()
        self.assertEqual(runner.clean_text(" <|zh|> 你好   世界 <|end|> "), "你好 世界")


class DryRunTests(unittest.TestCase):
    def test_dry_run_emits_window_plan_without_model(self):
        with tempfile.TemporaryDirectory() as tmp:
            pcm = pathlib.Path(tmp) / "audio.pcm"
            pcm.write_bytes(b"\0" * (31000 * 32))
            proc = subprocess.run(
                [sys.executable, str(SCRIPT), "--backend", "ark", "--model", "unused",
                 "--pcm", str(pcm), "--window-ms", "30000", "--overlap-ms", "2000", "--dry-run"],
                capture_output=True, text=True, check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            payload = json.loads(proc.stdout)
            self.assertEqual(payload["backend"], "ark")
            self.assertEqual(
                [(w["start_ms"], w["end_ms"], w["text"]) for w in payload["windows"]],
                [(0, 30000, ""), (28000, 31000, "")],
            )

    def test_dry_run_rejects_empty_pcm(self):
        with tempfile.TemporaryDirectory() as tmp:
            pcm = pathlib.Path(tmp) / "empty.pcm"
            pcm.write_bytes(b"")
            proc = subprocess.run(
                [sys.executable, str(SCRIPT), "--backend", "ark", "--model", "unused",
                 "--pcm", str(pcm), "--dry-run"],
                capture_output=True, text=True, check=False,
            )
            self.assertNotEqual(proc.returncode, 0)
            self.assertIn("empty PCM", proc.stderr)


if __name__ == "__main__":
    unittest.main()


class _FakeSlice:
    def __init__(self, raw: bytes):
        self.raw = raw

    def tobytes(self) -> bytes:
        return self.raw


class _FakeSamples:
    def __init__(self, path: str):
        with open(path, "rb") as handle:
            self.raw = handle.read()

    def __getitem__(self, item):
        return _FakeSlice(self.raw[item.start * 2:item.stop * 2])


class FakeNumpy:
    """Stands in for numpy.memmap so protocol tests never need the real wheel."""

    def memmap(self, path, dtype, mode):
        return _FakeSamples(path)


class ProtocolTests(unittest.TestCase):
    """Probe/stream/skip/timeout protocol; the model itself is faked."""

    def setUp(self):
        self.runner = load_runner()

    def run_main(self, argv):
        import contextlib
        import io
        from unittest import mock

        out, err = io.StringIO(), io.StringIO()
        with mock.patch.object(sys, "argv", ["local-asr.py", *argv]), \
             mock.patch.dict(sys.modules, {"numpy": FakeNumpy()}), \
             contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            try:
                code = self.runner.main()
            except SystemExit as exc:
                if isinstance(exc.code, int):
                    code = exc.code
                else:
                    code = 1
                    print(exc.code, file=err)
        return code, out.getvalue(), err.getvalue()

    def pcm(self, tmp, seconds):
        path = pathlib.Path(tmp) / "audio.pcm"
        path.write_bytes(b"\0" * (seconds * 1000 * 32))
        return str(path)

    def test_probe_prints_one_json_object(self):
        self.runner.load_model_with_timeout = lambda args: ("ark", None)
        code, out, _ = self.run_main(
            ["--backend", "ark", "--device", "cpu", "--probe", "--load-timeout", "5"])
        self.assertEqual(code, 0)
        payload = json.loads(out)
        self.assertEqual(payload["device"], "cpu")
        self.assertEqual(payload["dtype"], "float16")
        self.assertEqual(payload["vram_total_mb"], 0)
        self.assertIn("model_load_ms", payload)
        self.assertEqual(payload["revision"], self.runner.DEFAULT_REVISIONS["ark"])

    def test_probe_load_failure_exits_4(self):
        def boom(args):
            raise RuntimeError("no CUDA device")

        self.runner.load_model_with_timeout = boom
        code, out, err = self.run_main(["--backend", "qwen", "--probe"])
        self.assertEqual(code, 4)
        self.assertEqual(out, "")
        self.assertIn("model load failed: no CUDA device", err)

    def test_stream_skips_committed_windows(self):
        self.runner.load_model_with_timeout = lambda args: ("ark", None)
        seen = []

        def fake(args, handle, wav):
            seen.append(os.path.basename(wav))
            return "text", ""

        self.runner.transcribe_window = fake
        with tempfile.TemporaryDirectory() as tmp:
            code, out, _ = self.run_main([
                "--backend", "ark", "--model", "unused", "--pcm", self.pcm(tmp, 31),
                "--window-ms", "30000", "--overlap-ms", "2000", "--stream", "--skip", "2",
                "--device", "cpu"])
        self.assertEqual(code, 0)
        lines = [json.loads(line) for line in out.splitlines() if line.strip()]
        self.assertEqual([line["index"] for line in lines], [1])
        self.assertEqual(lines[0]["text"], "text")
        self.assertEqual(len(seen), 1)

    def test_skip_outside_plan_is_rejected(self):
        with tempfile.TemporaryDirectory() as tmp:
            code, out, err = self.run_main([
                "--backend", "ark", "--model", "unused", "--pcm", self.pcm(tmp, 31),
                "--stream", "--skip", "7"])
        self.assertNotEqual(code, 0)
        self.assertIn("outside the", err)

    def test_window_timeout_exits_5(self):
        import time

        self.runner.load_model_with_timeout = lambda args: ("ark", None)

        def slow(args, handle, wav):
            time.sleep(2)
            return "", ""

        self.runner.transcribe_window = slow
        with tempfile.TemporaryDirectory() as tmp:
            code, _, err = self.run_main([
                "--backend", "ark", "--model", "unused", "--pcm", self.pcm(tmp, 4),
                "--stream", "--device", "cpu", "--window-timeout", "1"])
        self.assertEqual(code, 5)
        self.assertIn("window timeout", err)


class _FakeWord:
    def __init__(self, start: float, end: float, word: str):
        self.start, self.end, self.word = start, end, word


class _FakeSegment:
    def __init__(self, start: float, end: float, text: str, words):
        self.start, self.end, self.text, self.words = start, end, text, words


class _FakeInfo:
    def __init__(self, language: str = "en"):
        self.language = language
        self.language_probability = 0.9


class _FakeWhisperModel:
    """Records transcribe kwargs and replays canned faster-whisper segments."""

    def __init__(self, segments):
        self._segments = segments
        self.calls = []

    def transcribe(self, audio, language=None, word_timestamps=False, max_new_tokens=None, **kwargs):
        self.calls.append({
            "audio": audio,
            "language": language,
            "word_timestamps": word_timestamps,
            "max_new_tokens": max_new_tokens,
        })
        return iter(self._segments), _FakeInfo()


def _fake_faster_whisper_module(recorder=None):
    """A stand-in faster_whisper module so protocol tests never need the wheel."""

    class FakeFasterWhisperModule:
        @staticmethod
        def WhisperModel(model_size_or_path, **kwargs):
            if recorder is not None:
                recorder["path"] = model_size_or_path
                recorder.update(kwargs)
            return _FakeWhisperModel([])

    return FakeFasterWhisperModule


class WhisperProtocolTests(unittest.TestCase):
    """Whisper backend protocol: alias pins, dtypes, language codes, timed
    segments, honest VRAM probe and the NVIDIA lib re-exec guard."""

    def setUp(self):
        self.runner = load_runner()

    def run_main(self, argv, extra_modules=None):
        import contextlib
        import io
        from unittest import mock

        out, err = io.StringIO(), io.StringIO()
        modules = {"numpy": FakeNumpy()}
        if extra_modules:
            modules.update(extra_modules)
        with mock.patch.object(sys, "argv", ["local-asr.py", *argv]), \
             mock.patch.dict(sys.modules, modules), \
             mock.patch.object(os, "execve", side_effect=AssertionError("execve leaked into a unit test")), \
             contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            try:
                code = self.runner.main()
            except SystemExit as exc:
                if isinstance(exc.code, int):
                    code = exc.code
                else:
                    code = 1
                    print(exc.code, file=err)
        return code, out.getvalue(), err.getvalue()

    def pcm(self, tmp, seconds):
        path = pathlib.Path(tmp) / "audio.pcm"
        path.write_bytes(b"\0" * (seconds * 1000 * 32))
        return str(path)

    def test_whisper_builtin_alias_resolution(self):
        self.runner.load_model_with_timeout = lambda args: ("whisper", None)
        cases = [
            ([], "Systran/faster-whisper-large-v3", "edaa852ec7e145841d8ffdb056a99866b5f0a478"),
            (["--model", "large-v3"], "Systran/faster-whisper-large-v3", "edaa852ec7e145841d8ffdb056a99866b5f0a478"),
            (["--model", "turbo"], "mobiuslabsgmbh/faster-whisper-large-v3-turbo", "0a363e9161cbc7ed1431c9597a8ceaf0c4f78fcf"),
            (["--model", "Systran/faster-whisper-large-v3"], "Systran/faster-whisper-large-v3", "edaa852ec7e145841d8ffdb056a99866b5f0a478"),
            (["--model", "acme/custom"], "acme/custom", ""),
        ]
        for extra, want_model, want_revision in cases:
            code, out, err = self.run_main(
                ["--backend", "whisper", "--probe", "--device", "cpu", "--load-timeout", "5", *extra])
            self.assertEqual(code, 0, err)
            payload = json.loads(out)
            self.assertEqual(payload["model"], want_model)
            self.assertEqual(payload["revision"], want_revision)

    def test_whisper_dtype_rules(self):
        self.runner.load_model_with_timeout = lambda args: ("whisper", None)
        code, out, err = self.run_main(
            ["--backend", "whisper", "--probe", "--device", "cpu", "--dtype", "int8_float16"])
        self.assertEqual(code, 0, err)
        self.assertEqual(json.loads(out)["dtype"], "int8_float16")
        code, _, err = self.run_main(
            ["--backend", "ark", "--probe", "--device", "cpu", "--dtype", "int8_float16"])
        self.assertNotEqual(code, 0)
        self.assertIn("float16", err)
        code, _, err = self.run_main(
            ["--backend", "whisper", "--probe", "--device", "cpu", "--dtype", "int8"])
        self.assertNotEqual(code, 0)
        self.assertIn("int8_float16", err)

    def test_whisper_language_names_normalize_to_codes(self):
        normalize = self.runner.normalize_whisper_language
        for name, want in [
            ("English", "en"), ("english", "en"), ("EN", "en"),
            ("French", "fr"), ("Chinese", "zh"), ("Romanian", "ro"),
            ("Portuguese", "pt"), ("en", "en"), ("  Chinese  ", "zh"),
        ]:
            self.assertEqual(normalize(name), want, name)
        self.assertEqual(normalize(""), "")
        self.assertEqual(normalize(None), "")
        with self.assertRaises(SystemExit) as ctx:
            normalize("Klingon")
        self.assertIn("unknown whisper language 'Klingon'", str(ctx.exception))

    def test_whisper_cli_language_reaches_model_as_code(self):
        model = _FakeWhisperModel([])
        self.runner.load_model_with_timeout = lambda args: ("whisper", model)
        with tempfile.TemporaryDirectory() as tmp:
            model_dir = pathlib.Path(tmp) / "whisper-model"
            model_dir.mkdir()
            code, out, err = self.run_main([
                "--backend", "whisper", "--model", str(model_dir), "--pcm", self.pcm(tmp, 1),
                "--language", "English", "--device", "cpu"])
        self.assertEqual(code, 0, err)
        self.assertEqual(model.calls[0]["language"], "en")

    def test_whisper_unknown_language_fails_loudly(self):
        self.runner.load_model_with_timeout = lambda args: ("whisper", None)
        code, _, err = self.run_main([
            "--backend", "whisper", "--probe", "--device", "cpu", "--language", "Klingon"])
        self.assertNotEqual(code, 0)
        self.assertIn("unknown whisper language 'Klingon'", err)

    def test_ark_language_passes_through_unchanged(self):
        seen = []

        def fake(args, handle, wav):
            seen.append(args.language)
            return "text", ""

        self.runner.load_model_with_timeout = lambda args: ("ark", None)
        self.runner.transcribe_window = fake
        with tempfile.TemporaryDirectory() as tmp:
            code, _, err = self.run_main([
                "--backend", "ark", "--model", "unused", "--pcm", self.pcm(tmp, 1),
                "--language", "French", "--device", "cpu"])
        self.assertEqual(code, 0, err)
        self.assertEqual(seen, ["French"])

    def test_whisper_max_new_tokens_respects_decoder_limit(self):
        args = type("Args", (), {})()
        args.max_new_tokens = 512
        self.assertIsNone(self.runner.whisper_max_new_tokens(args))
        args.max_new_tokens = 600
        self.assertIsNone(self.runner.whisper_max_new_tokens(args))
        args.max_new_tokens = 448
        self.assertEqual(self.runner.whisper_max_new_tokens(args), 448)
        args.max_new_tokens = 0
        self.assertIsNone(self.runner.whisper_max_new_tokens(args))

    def test_whisper_default_cli_uses_model_default_cap(self):
        model = _FakeWhisperModel([])
        self.runner.load_model_with_timeout = lambda args: ("whisper", model)
        with tempfile.TemporaryDirectory() as tmp:
            model_dir = pathlib.Path(tmp) / "whisper-model"
            model_dir.mkdir()
            code, out, err = self.run_main([
                "--backend", "whisper", "--model", str(model_dir), "--pcm", self.pcm(tmp, 1),
                "--device", "cpu"])
            self.assertEqual(code, 0, err)
            self.assertIsNone(model.calls[-1]["max_new_tokens"])
            model.calls.clear()
            code, out, err = self.run_main([
                "--backend", "whisper", "--model", str(model_dir), "--pcm", self.pcm(tmp, 1),
                "--device", "cpu", "--max-new-tokens", "128"])
        self.assertEqual(code, 0, err)
        self.assertEqual(model.calls[-1]["max_new_tokens"], 128)

    def test_whisper_stream_segments_split_on_word_gaps(self):
        model = _FakeWhisperModel([
            _FakeSegment(0.0, 3.0, "Hello world", [
                _FakeWord(0.0, 1.0, "Hello"),
                _FakeWord(1.8, 3.0, "world"),
            ]),
        ])
        self.runner.load_model_with_timeout = lambda args: ("whisper", model)
        with tempfile.TemporaryDirectory() as tmp:
            model_dir = pathlib.Path(tmp) / "whisper-model"
            model_dir.mkdir()
            code, out, err = self.run_main([
                "--backend", "whisper", "--model", str(model_dir), "--pcm", self.pcm(tmp, 4),
                "--stream", "--device", "cpu"])
        self.assertEqual(code, 0, err)
        lines = [json.loads(line) for line in out.splitlines() if line.strip()]
        self.assertEqual(len(lines), 1)
        line = lines[0]
        self.assertTrue(model.calls[0]["word_timestamps"])
        self.assertEqual(line["segments"], [
            {"start_ms": 0, "end_ms": 1000, "text": "Hello"},
            {"start_ms": 1800, "end_ms": 3000, "text": "world"},
        ])
        self.assertEqual(line["text"], "Hello world")
        self.assertEqual(line["language"], "en")

    def test_whisper_overlap_words_are_owned_once_and_resume_independently(self):
        windows = [
            [_FakeSegment(27.0, 28.8, "Before overlap", [
                _FakeWord(27.0, 27.5, "Before"),
                _FakeWord(28.2, 28.8, " overlap"),
            ])],
            [_FakeSegment(0.2, 2.8, "overlap after", [
                _FakeWord(0.2, 0.8, " overlap"),
                _FakeWord(2.2, 2.8, " after"),
            ])],
        ]

        class WindowModel:
            def transcribe(self, audio, **kwargs):
                index = int(pathlib.Path(audio).stem.split("-")[-1]) - 1
                return iter(windows[index]), _FakeInfo()

        self.runner.load_model_with_timeout = lambda args: ("whisper", WindowModel())
        for stream, skip in [(True, ""), (False, ""), (True, "1")]:
            with self.subTest(stream=stream, skip=skip), tempfile.TemporaryDirectory() as tmp:
                model_dir = pathlib.Path(tmp) / "whisper-model"
                model_dir.mkdir()
                argv = ["--backend", "whisper", "--model", str(model_dir),
                        "--pcm", self.pcm(tmp, 31), "--device", "cpu"]
                if stream:
                    argv.append("--stream")
                if skip:
                    argv.extend(["--skip", skip])
                code, out, err = self.run_main(argv)
                self.assertEqual(code, 0, err)
                rows = [json.loads(line) for line in out.splitlines()] if stream else json.loads(out)["windows"]
                words = [word for row in rows for part in row["segments"] for word in part["text"].split()]
                self.assertEqual(words, ["overlap", "after"] if skip else ["Before", "overlap", "after"])

    def test_whisper_segment_without_word_timings_not_split(self):
        model = _FakeWhisperModel([_FakeSegment(0.0, 3.0, "Hello world", None)])
        self.runner.load_model_with_timeout = lambda args: ("whisper", model)
        with tempfile.TemporaryDirectory() as tmp:
            model_dir = pathlib.Path(tmp) / "whisper-model"
            model_dir.mkdir()
            code, out, err = self.run_main([
                "--backend", "whisper", "--model", str(model_dir), "--pcm", self.pcm(tmp, 4),
                "--stream", "--device", "cpu"])
        self.assertEqual(code, 0, err)
        line = json.loads([l for l in out.splitlines() if l.strip()][0])
        self.assertEqual(line["segments"], [{"start_ms": 0, "end_ms": 3000, "text": "Hello world"}])

    def test_whisper_silence_emits_empty_segments(self):
        model = _FakeWhisperModel([])
        self.runner.load_model_with_timeout = lambda args: ("whisper", model)
        with tempfile.TemporaryDirectory() as tmp:
            model_dir = pathlib.Path(tmp) / "whisper-model"
            model_dir.mkdir()
            code, out, err = self.run_main([
                "--backend", "whisper", "--model", str(model_dir), "--pcm", self.pcm(tmp, 4),
                "--stream", "--device", "cpu"])
        self.assertEqual(code, 0, err)
        line = json.loads([l for l in out.splitlines() if l.strip()][0])
        self.assertEqual(line["segments"], [])
        self.assertEqual(line["text"], "")

    def test_whisper_word_gap_threshold_override(self):
        words = [_FakeWord(0.0, 0.5, " a"), _FakeWord(0.9, 1.0, " b")]
        model = _FakeWhisperModel([_FakeSegment(0.0, 1.0, "a b", words)])
        self.runner.load_model_with_timeout = lambda args: ("whisper", model)
        with tempfile.TemporaryDirectory() as tmp:
            model_dir = pathlib.Path(tmp) / "whisper-model"
            model_dir.mkdir()
            code, out, err = self.run_main([
                "--backend", "whisper", "--model", str(model_dir), "--pcm", self.pcm(tmp, 4),
                "--stream", "--device", "cpu"])
            self.assertEqual(code, 0, err)
            line = json.loads([l for l in out.splitlines() if l.strip()][0])
            self.assertEqual(line["segments"], [{"start_ms": 0, "end_ms": 1000, "text": "a b"}])
            code, out, err = self.run_main([
                "--backend", "whisper", "--model", str(model_dir), "--pcm", self.pcm(tmp, 4),
                "--stream", "--device", "cpu", "--word-gap-ms", "300"])
        self.assertEqual(code, 0, err)
        line = json.loads([l for l in out.splitlines() if l.strip()][0])
        self.assertEqual(line["segments"], [
            {"start_ms": 0, "end_ms": 500, "text": "a"},
            {"start_ms": 900, "end_ms": 1000, "text": "b"},
        ])

    def test_whisper_document_includes_segments_and_ark_does_not(self):
        model = _FakeWhisperModel([
            _FakeSegment(0.0, 1.0, "Hello", [_FakeWord(0.0, 1.0, "Hello")]),
        ])
        self.runner.load_model_with_timeout = lambda args: ("whisper", model)
        with tempfile.TemporaryDirectory() as tmp:
            model_dir = pathlib.Path(tmp) / "whisper-model"
            model_dir.mkdir()
            code, out, err = self.run_main([
                "--backend", "whisper", "--model", str(model_dir), "--pcm", self.pcm(tmp, 1),
                "--device", "cpu"])
            self.assertEqual(code, 0, err)
            payload = json.loads(out)
            self.assertEqual(payload["windows"][0]["segments"],
                             [{"start_ms": 0, "end_ms": 1000, "text": "Hello"}])
            self.runner.load_model_with_timeout = lambda args: ("ark", None)
            self.runner.transcribe_window = lambda args, handle, wav: ("text", "")
            code, out, err = self.run_main([
                "--backend", "ark", "--model", "unused", "--pcm", self.pcm(tmp, 1),
                "--device", "cpu"])
        self.assertEqual(code, 0, err)
        payload = json.loads(out)
        self.assertNotIn("segments", payload["windows"][0])

    def test_whisper_load_uses_compute_type_and_device_index(self):
        from unittest import mock

        recorder = {}
        with mock.patch.dict(sys.modules, {"faster_whisper": _fake_faster_whisper_module(recorder)}):
            with tempfile.TemporaryDirectory() as tmp:
                model_dir = pathlib.Path(tmp) / "whisper-model"
                model_dir.mkdir()
                self.runner.load_whisper(str(model_dir), "cuda:1", "edaa852ec7e145841d8ffdb056a99866b5f0a478", "int8_float16")
        self.assertEqual(recorder["device"], "cuda")
        self.assertEqual(recorder["device_index"], 1)
        self.assertEqual(recorder["compute_type"], "int8_float16")

    def test_whisper_remote_download_fetches_runtime_files_only(self):
        """Offline caches only hold the runtime files; the snapshot request
        must not demand README/.gitattributes metadata."""
        from unittest import mock

        recorded = {}

        class FakeHubModule:
            @staticmethod
            def snapshot_download(**kwargs):
                recorded.update(kwargs)
                return "/fake/snapshot"

        with mock.patch.dict(sys.modules, {
            "faster_whisper": _fake_faster_whisper_module({}),
            "huggingface_hub": FakeHubModule,
        }):
            self.runner.load_whisper("Systran/faster-whisper-large-v3", "cpu",
                                     "edaa852ec7e145841d8ffdb056a99866b5f0a478", "float16")
        self.assertEqual(recorded["repo_id"], "Systran/faster-whisper-large-v3")
        self.assertEqual(recorded["revision"], "edaa852ec7e145841d8ffdb056a99866b5f0a478")
        patterns = recorded["allow_patterns"]
        for want in ("config.json", "preprocessor_config.json", "model.bin", "tokenizer.json"):
            self.assertIn(want, patterns)
        self.assertTrue(any(p.startswith("vocabulary") for p in patterns), patterns)
        for banned in ("README", ".gitattributes", "*"):
            self.assertNotIn(banned, patterns)

    def test_whisper_probe_vram_uses_nvidia_smi(self):
        from unittest import mock

        self.runner.load_model_with_timeout = lambda args: ("whisper", None)
        with tempfile.TemporaryDirectory() as tmp:
            nsmi = pathlib.Path(tmp) / "nvidia-smi"
            nsmi.write_text("#!/bin/sh\necho '8192, 3000, 5192'\n")
            nsmi.chmod(0o700)
            with mock.patch.object(self.runner, "find_nvidia_lib_dirs", lambda: []), \
                 mock.patch.dict(os.environ, {"PATH": str(tmp) + os.pathsep + os.environ.get("PATH", "")}), \
                 mock.patch.dict(os.environ, {"LOCAL_ASR_REEXEC": "1"}):
                code, out, err = self.run_main(["--backend", "whisper", "--probe", "--device", "cuda:0"])
        self.assertEqual(code, 0, err)
        payload = json.loads(out)
        self.assertEqual(payload["vram_total_mb"], 8192)
        self.assertEqual(payload["vram_free_mb"], 5192)
        self.assertEqual(payload["vram_peak_mb"], 3000)
        self.assertNotEqual(payload["model_load_ms"], 0)

    def test_find_nvidia_lib_dirs_scans_site_packages(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = pathlib.Path(tmp)
            for rel in (("nvidia", "cublas", "lib"), ("nvidia", "cudnn", "lib"), ("not_nvidia", "lib")):
                (root.joinpath(*rel)).mkdir(parents=True)
            dirs = self.runner.find_nvidia_lib_dirs([str(root)])
            self.assertEqual(sorted(dirs), [
                str(root / "nvidia" / "cublas" / "lib"),
                str(root / "nvidia" / "cudnn" / "lib"),
            ])

    def test_whisper_cuda_libs_reexec_only_when_needed(self):
        import types
        from unittest import mock

        args = types.SimpleNamespace(backend="whisper", device="cuda:0")
        calls = []

        def fake_execve(exe, argv, env):
            calls.append((exe, argv, env))

        with mock.patch.object(sys, "argv", ["local-asr.py", "--backend", "whisper", "--device", "cuda:0"]):
            with mock.patch.object(self.runner, "find_nvidia_lib_dirs", lambda: []):
                self.runner.maybe_reexec_with_nvidia_libs(args)
            self.assertEqual(calls, [])

            with mock.patch.object(self.runner, "find_nvidia_lib_dirs", lambda: ["/opt/nvidia/lib"]):
                with mock.patch.dict(os.environ, {"LD_LIBRARY_PATH": "/opt/nvidia/lib"}):
                    self.runner.maybe_reexec_with_nvidia_libs(args)
                self.assertEqual(calls, [])

                with mock.patch.dict(os.environ):
                    os.environ.pop("LD_LIBRARY_PATH", None)
                    with mock.patch.object(os, "execve", fake_execve):
                        self.runner.maybe_reexec_with_nvidia_libs(args)
                self.assertEqual(len(calls), 1)
                exe, argv, env = calls[0]
                self.assertEqual(exe, sys.executable)
                self.assertEqual(argv, [sys.executable, "local-asr.py", "--backend", "whisper", "--device", "cuda:0"])
                self.assertEqual(env["LOCAL_ASR_REEXEC"], "1")
                self.assertIn("/opt/nvidia/lib", env["LD_LIBRARY_PATH"])

                calls.clear()
                with mock.patch.dict(os.environ, {"LOCAL_ASR_REEXEC": "1"}):
                    with mock.patch.object(os, "execve", fake_execve):
                        self.runner.maybe_reexec_with_nvidia_libs(args)
                self.assertEqual(calls, [])

                args_cpu = types.SimpleNamespace(backend="whisper", device="cpu")
                self.runner.maybe_reexec_with_nvidia_libs(args_cpu)
                self.assertEqual(calls, [])

                args_ark = types.SimpleNamespace(backend="ark", device="cuda:0")
                self.runner.maybe_reexec_with_nvidia_libs(args_ark)
                self.assertEqual(calls, [])
