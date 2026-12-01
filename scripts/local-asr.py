#!/usr/bin/env python3
"""Offline ASR runner for the recording-mcp worker.

Reads a 16 kHz mono S16LE PCM file, splits it into overlapping windows, runs a
local model, and prints one JSON document:

    {"backend": "...", "model": "...", "language": "...",
     "windows": [{"index": 1, "start_ms": 0, "end_ms": 30000, "text": "..."}]}

The whisper backend (faster-whisper/CTranslate2, no torch) additionally
attaches window-relative segments to each window:

    "segments": [{"start_ms": 0, "end_ms": 4500, "text": "hello"}, ...]

Segments come from word_timestamps=True and are split at real inter-word
pauses (>= --word-gap-ms) so downstream speaker diarization sees utterance
bounds instead of whole windows; a segment without word timing stays whole
(bounds are never fabricated). Silence yields an empty segment list.

With --stream the document is replaced by one JSON line per completed window;
with --skip those 1-based window indexes are not decoded, so a restarted job
only pays for work it has not committed yet. --probe loads the model and prints
one JSON object with device, dtype and VRAM, so a launcher can prove the model
works before starting the stack. Whisper VRAM is measured through nvidia-smi
(CTranslate2 allocates outside torch, so torch counters do not apply).

Progress goes to stderr; stdout stays machine-readable. Model weights are never
bundled here: pass a local directory, a built-in alias (large-v3/turbo) or a
pinned Hugging Face id.
"""
from __future__ import annotations

import argparse
import json
import os
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time
import wave

SAMPLE_RATE = 16000
BYTES_PER_MS = 32  # S16LE mono 16 kHz

EXIT_MODEL_LOAD = 4
EXIT_WINDOW_TIMEOUT = 5

# Pinned snapshots shared with internal/asrprovider/select.go and
# scripts/model-revisions.json; the runner must not silently follow main.
DEFAULT_MODELS = {
    "ark": "Edge0/ARK-ASR-0.6B",
    "qwen": "Qwen/Qwen3-ASR-1.7B",
}
DEFAULT_REVISIONS = {
    "ark": "45776b56d58cdfb2e2eb632f7e110f38684633e0",
    "qwen": "7278e1e70fe206f11671096ffdd38061171dd6e5",
}

# Whisper built-in aliases resolve to the canonical pinned faster-whisper
# snapshots verified on the RTX 2070 bench (artifacts/whisper-2070-20261129);
# also mirrored in internal/asrprovider/select.go and model-revisions.json.
WHISPER_MODELS = {
    "large-v3": "Systran/faster-whisper-large-v3",
    "turbo": "mobiuslabsgmbh/faster-whisper-large-v3-turbo",
}
WHISPER_REVISIONS = {
    "large-v3": "edaa852ec7e145841d8ffdb056a99866b5f0a478",
    "turbo": "0a363e9161cbc7ed1431c9597a8ceaf0c4f78fcf",
}
# Default split threshold for real inter-word pauses inside one whisper
# segment (word_timestamps=True); used for speaker diarization boundaries.
WHISPER_WORD_GAP_MS = 500

# Whisper decoder positional limit (faster-whisper WhisperModel.max_length);
# prompt + max_new_tokens above it raises ValueError. --max-new-tokens values
# beyond it fall back to the model's own default cap.
WHISPER_MAX_NEW_TOKENS = 448

# Full English name -> ISO 639-1 code map for Whisper languages. faster-whisper
# expects codes ("en"), while this project's --asr-language convention passes
# full English names ("English"). Production resolves the table from
# faster_whisper.tokenizers.WHISPER_LANGUAGES; this static copy is only the
# fallback when that import is unavailable. Aliases for alternative English
# spellings are included so both are accepted.
WHISPER_LANGUAGE_FALLBACK = {
    "afrikaans": "af", "albanian": "sq", "amharic": "am", "arabic": "ar",
    "armenian": "hy", "assamese": "as", "azerbaijani": "az", "bashkir": "ba",
    "basque": "eu", "belarusian": "be", "bengali": "bn", "bosnian": "bs",
    "breton": "br", "bulgarian": "bg", "burmese": "my", "cantonese": "yue",
    "castilian": "es", "catalan": "ca", "chinese": "zh", "croatian": "hr",
    "czech": "cs", "danish": "da", "dutch": "nl", "english": "en",
    "estonian": "et", "farsi": "fa", "finnish": "fi", "french": "fr",
    "galician": "gl", "georgian": "ka", "german": "de", "greek": "el",
    "gujarati": "gu", "hausa": "ha", "hebrew": "he", "hindi": "hi",
    "hungarian": "hu", "icelandic": "is", "indonesian": "id", "italian": "it",
    "japanese": "ja", "kannada": "kn", "kazakh": "kk", "khmer": "km",
    "korean": "ko", "lao": "lo", "latvian": "lv", "lingala": "ln",
    "lithuanian": "lt", "macedonian": "mk", "malay": "ms", "malayalam": "ml",
    "maltese": "mt", "maori": "mi", "marathi": "mr", "mongolian": "mn",
    "nepali": "ne", "norwegian": "no", "norwegian nynorsk": "nn",
    "nynorsk": "nn", "occitan": "oc", "oriya": "or", "panjabi": "pa",
    "pashto": "ps", "persian": "fa", "polish": "pl", "portuguese": "pt",
    "punjabi": "pa", "pushto": "ps", "romanian": "ro", "russian": "ru",
    "sanskrit": "sa", "serbian": "sr", "shona": "sn", "sindhi": "sd",
    "sinhala": "si", "slovak": "sk", "slovenian": "sl", "somali": "so",
    "spanish": "es", "sundanese": "su", "swahili": "sw", "swedish": "sv",
    "tagalog": "tl", "tajik": "tg", "tamil": "ta", "tatar": "tt",
    "telugu": "te", "thai": "th", "tibetan": "bo", "turkish": "tr",
    "turkmen": "tk", "ukrainian": "uk", "urdu": "ur", "uzbek": "uz",
    "vietnamese": "vi", "welsh": "cy", "yiddish": "yi", "yoruba": "yo",
}

MODEL_LOAD_TIMEOUT = 300
WINDOW_TIMEOUT = 300


class WindowTimeout(Exception):
    """Raised by the SIGALRM handler when one window exceeds its budget."""


def plan_windows(duration_ms: int, window_ms: int, overlap_ms: int) -> list[tuple[int, int]]:
    if window_ms <= 0:
        raise ValueError("window-ms must be positive")
    if overlap_ms < 0 or overlap_ms >= window_ms:
        raise ValueError("overlap-ms must be in [0, window-ms)")
    step = window_ms - overlap_ms
    out: list[tuple[int, int]] = []
    start = 0
    while start < duration_ms:
        end = min(start + window_ms, duration_ms)
        out.append((start, end))
        if end >= duration_ms:
            break
        start += step
    return out


def parse_skip(raw: str, window_count: int) -> set[int]:
    """Parse --skip into validated 1-based indexes; anything else is an error."""
    out: set[int] = set()
    for part in (raw or "").split(","):
        part = part.strip()
        if not part:
            continue
        try:
            index = int(part)
        except ValueError:
            raise ValueError(f"--skip value {part!r} is not an integer")
        if index < 1 or index > window_count:
            raise ValueError(f"--skip index {index} is outside the {window_count}-window plan")
        out.add(index)
    return out


def write_wav(path: str, samples) -> None:
    with wave.open(path, "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(SAMPLE_RATE)
        w.writeframes(samples.tobytes())


def clean_text(text: str) -> str:
    text = re.sub(r"<\|[^|]*\|>", " ", text or "")
    return re.sub(r"\s+", " ", text).strip()


_WHISPER_LANGUAGES_CACHE: dict[str, str] | None = None


def whisper_languages() -> dict[str, str]:
    """Return the Whisper full-name -> code table.

    faster-whisper's own table wins when importable so new languages keep
    working; the static copy above is the fallback for environments where the
    tokenizers module cannot be imported.
    """
    global _WHISPER_LANGUAGES_CACHE
    if _WHISPER_LANGUAGES_CACHE is None:
        try:
            from faster_whisper.tokenizers import WHISPER_LANGUAGES

            _WHISPER_LANGUAGES_CACHE = dict(WHISPER_LANGUAGES)
        except ImportError:
            _WHISPER_LANGUAGES_CACHE = dict(WHISPER_LANGUAGE_FALLBACK)
    return _WHISPER_LANGUAGES_CACHE


def normalize_whisper_language(language: str) -> str:
    """Map --asr-language onto a Whisper language code.

    Full English names ("English", "French", "Chinese") are normalized to ISO
    codes ("en", "fr", "zh"); ISO codes pass through unchanged; an empty value
    stays empty (auto-detect). Unknown values fail loudly instead of silently
    falling back to auto-detect.
    """
    value = (language or "").strip()
    if not value:
        return ""
    lowered = value.lower()
    languages = whisper_languages()
    if lowered in languages:
        return languages[lowered]
    if lowered in languages.values():
        return lowered
    raise SystemExit(
        f"local-asr: unknown whisper language {value!r}; pass a full English name "
        "(e.g. English, French, Chinese, Romanian, Portuguese) or an ISO code (e.g. en, fr, zh)"
    )


def log(message: str) -> None:
    print(f"local-asr: {message}", file=sys.stderr, flush=True)


def find_nvidia_lib_dirs(paths=None) -> list[str]:
    """Locate pip-installed NVIDIA runtime lib dirs (``nvidia/*/lib*``).

    The whisper stack runs without torch, so the CUDA libraries shipped as pip
    wheels (nvidia-cublas-cu12, nvidia-cudnn-cu12) are not on LD_LIBRARY_PATH
    by default. Callers re-exec with these directories so ctranslate2 can
    dlopen cublas/cudnn without inheriting another venv's environment.
    """
    if paths is None:
        paths = []
        try:
            import sysconfig

            paths.append(sysconfig.get_paths()["purelib"])
        except Exception:  # noqa: BLE001 - discovery must never crash the runner
            pass
        paths.extend(p for p in sys.path if p and os.path.isdir(p))
    out: list[str] = []
    seen: set[str] = set()
    for root in paths:
        nvidia = os.path.join(str(root), "nvidia")
        if not os.path.isdir(nvidia):
            continue
        for name in sorted(os.listdir(nvidia)):
            package = os.path.join(nvidia, name)
            if not os.path.isdir(package):
                continue
            for entry in sorted(os.listdir(package)):
                if entry.startswith("lib") and os.path.isdir(os.path.join(package, entry)):
                    directory = os.path.join(package, entry)
                    if directory not in seen:
                        seen.add(directory)
                        out.append(directory)
    return out


def maybe_reexec_with_nvidia_libs(args) -> None:
    """Re-exec once with pip NVIDIA lib dirs on LD_LIBRARY_PATH.

    glibc caches LD_LIBRARY_PATH at process startup, so setting os.environ in
    the running process does not change dlopen search paths; a guarded re-exec
    does. Only whisper + CUDA devices need this: torch backends bundle their
    own CUDA runtime.
    """
    if args.backend != "whisper" or not str(args.device or "").lower().startswith("cuda"):
        return
    if os.environ.get("LOCAL_ASR_REEXEC") == "1":
        return
    directories = find_nvidia_lib_dirs()
    if not directories:
        return
    current = [p for p in os.environ.get("LD_LIBRARY_PATH", "").split(os.pathsep) if p]
    missing = [d for d in directories if d not in current]
    if not missing:
        return
    env = dict(os.environ)
    env["LD_LIBRARY_PATH"] = os.pathsep.join([*missing, *current])
    env["LOCAL_ASR_REEXEC"] = "1"
    log("re-exec with pip NVIDIA runtime libs: " + ", ".join(missing))
    os.execve(sys.executable, [sys.executable, *sys.argv], env)


def load_ark(model_path: str, device: str, revision: str):
    import torch
    from transformers import AutoModelForCausalLM, AutoProcessor, AutoTokenizer

    log(f"loading ARK-ASR from {model_path}@{revision or 'main'} (float16, {device})")
    revision = revision or None
    processor = AutoProcessor.from_pretrained(model_path, trust_remote_code=True, revision=revision)
    tokenizer = AutoTokenizer.from_pretrained(model_path, trust_remote_code=True, revision=revision)
    try:
        model = AutoModelForCausalLM.from_pretrained(
            model_path, trust_remote_code=True, dtype=torch.float16, attn_implementation="sdpa", revision=revision
        )
    except TypeError:
        model = AutoModelForCausalLM.from_pretrained(
            model_path, trust_remote_code=True, torch_dtype=torch.float16, attn_implementation="sdpa", revision=revision
        )
    model = model.to(device).eval()
    eos = tokenizer.eos_token_id
    keep = {eos} if isinstance(eos, int) else set(eos or [])
    bad_ids = set(tokenizer.all_special_ids) - keep
    bad_ids.update(
        token_id
        for token, token_id in tokenizer.get_added_vocab().items()
        if token.startswith("<") and token.endswith(">") and token_id not in keep
    )
    bad_words_ids = [[token_id] for token_id in sorted(bad_ids)]
    return processor, tokenizer, model, bad_words_ids


def transcribe_ark_window(args, bundle, wav_path: str) -> str:
    import torch

    processor, tokenizer, model, bad_words_ids = bundle
    conversation = [
        {
            "role": "user",
            "content": [
                {"type": "audio", "path": wav_path},
                {"type": "text", "text": (f"Please transcribe this audio in {args.language}."
                                          if args.language else "Please transcribe this audio.")},
            ],
        }
    ]
    inputs = processor.apply_chat_template(
        conversation,
        add_generation_prompt=True,
        return_tensors="pt",
        sampling_rate=SAMPLE_RATE,
        audio_padding="longest",
        text_kwargs={"padding": "longest"},
        audio_max_length=args.window_ms * SAMPLE_RATE // 1000,
    )
    inputs = inputs.to(args.device)
    if "audios" in inputs:
        inputs["audios"] = inputs["audios"].to(dtype=torch.float16)
    with torch.inference_mode():
        outputs = model.generate(
            **inputs,
            do_sample=False,
            max_new_tokens=args.max_new_tokens,
            pad_token_id=tokenizer.pad_token_id,
            eos_token_id=tokenizer.eos_token_id,
            bad_words_ids=bad_words_ids,
        )
    text = tokenizer.batch_decode(
        outputs[:, inputs.input_ids.shape[1]:], skip_special_tokens=True
    )[0]
    del inputs, outputs
    torch.cuda.empty_cache()
    return clean_text(text)


def run_ark(args, wavs: list[str]) -> tuple[list[str], str]:
    bundle = load_ark(args.model, args.device, args.revision)
    texts: list[str] = []
    for i, wav_path in enumerate(wavs, 1):
        log(f"window {i}/{len(wavs)}")
        texts.append(transcribe_ark_window(args, bundle, wav_path))
    return texts, args.language or ""


def load_qwen(model_path: str, device: str, max_new_tokens: int, revision: str):
    import torch
    from qwen_asr import Qwen3ASRModel

    log(f"loading Qwen3-ASR from {model_path}@{revision or 'main'} (float16, {device})")
    model = Qwen3ASRModel.from_pretrained(
        model_path,
        dtype=torch.float16,
        device_map=device,
        max_inference_batch_size=1,
        max_new_tokens=max_new_tokens,
        revision=revision or None,
    )
    return model


def transcribe_qwen_window(args, model, wav_path: str) -> tuple[str, str]:
    import torch

    langs = [args.language] if args.language else None
    results = model.transcribe(audio=[wav_path], language=langs)
    text = ""
    language = args.language or ""
    for result in results:
        text = clean_text(getattr(result, "text", ""))
        if not language:
            language = getattr(result, "language", "") or ""
    torch.cuda.empty_cache()
    return text, language


def run_qwen(args, wavs: list[str]) -> tuple[list[str], str]:
    model = load_qwen(args.model, args.device, args.max_new_tokens, args.revision)
    texts: list[str] = []
    language = args.language or ""
    for i, wav_path in enumerate(wavs, 1):
        log(f"window {i}/{len(wavs)}")
        text, detected = transcribe_qwen_window(args, model, wav_path)
        texts.append(text)
        if not language:
            language = detected
    return texts, language


def load_whisper(model_path: str, device: str, revision: str, dtype: str):
    """Load faster-whisper with a pinned snapshot and no torch dependency.

    faster-whisper's own downloader cannot pin a revision, so remote models are
    resolved through huggingface_hub snapshot_download first and the local
    snapshot directory is handed to WhisperModel.
    """
    from faster_whisper import WhisperModel

    device_name, _, raw_index = str(device).partition(":")
    index = 0
    if raw_index:
        try:
            index = int(raw_index)
        except ValueError:
            raise SystemExit(f"local-asr: invalid device {device!r}") from None
    if not os.path.isdir(model_path):
        from huggingface_hub import snapshot_download

        log(f"fetching {model_path}@{revision or 'main'} (pinned snapshot)")
        # Only the runtime files faster-whisper needs (the same list its own
        # downloader fetches). Pulling the whole repo would require README and
        # .gitattributes metadata that a pre-seeded offline cache does not
        # have and would wrongly fail HF_HUB_OFFLINE runs.
        model_path = snapshot_download(
            repo_id=model_path,
            revision=revision or None,
            allow_patterns=[
                "config.json",
                "preprocessor_config.json",
                "model.bin",
                "tokenizer.json",
                "vocabulary.*",
            ],
        )
    log(f"loading faster-whisper from {model_path} ({dtype}, {device_name}:{index})")
    return WhisperModel(model_path, device=device_name, device_index=index, compute_type=dtype)


def split_segment_words(segment, word_gap_s: float, owned_end_s: float | None = None) -> list[tuple[float, float, str]]:
    """Split one segment at real inter-word pauses; never fabricate bounds.

    Boundaries come from word_timestamps only, so a segment without word
    timing stays whole even when it spans a speaker change.
    """
    words = getattr(segment, "words", None)
    if not words:
        if owned_end_s is not None:
            if segment.start >= owned_end_s:
                return []
            if segment.end > owned_end_s:
                raise ValueError("whisper: word timestamps are required to assign text across an overlapping window boundary")
        return [(segment.start, segment.end, getattr(segment, "text", "") or "")]
    if owned_end_s is not None:
        words = [word for word in words if (word.start + word.end) / 2 < owned_end_s]
        if not words:
            return []
    parts: list[tuple[float, float, list[str]]] = []
    start = words[0].start
    end = words[0].end
    texts = [words[0].word]
    for prev, word in zip(words, words[1:]):
        if word.start - prev.end >= word_gap_s:
            parts.append((start, end, texts))
            start, texts = word.start, []
        end = word.end
        texts.append(word.word)
    parts.append((start, end, texts))
    return [(s, e, "".join(t)) for s, e, t in parts]


def whisper_max_new_tokens(args) -> int | None:
    """Resolve the effective max_new_tokens for whisper.

    faster-whisper raises ValueError when prompt + max_new_tokens exceed the
    decoder's 448-token positional limit, and this project defaults
    --max-new-tokens to 512 for the torch backends. Values above the limit
    therefore fall back to the model's own default cap (logged, not silent);
    explicit values within the limit pass through validated.
    """
    value = getattr(args, "max_new_tokens", 0) or 0
    if value <= 0:
        return None
    if value > WHISPER_MAX_NEW_TOKENS:
        log(f"whisper: --max-new-tokens {value} exceeds the {WHISPER_MAX_NEW_TOKENS} decoder limit; using the model default cap")
        return None
    return value


def transcribe_whisper_window(args, model, wav_path: str) -> tuple[str, str, list[dict]]:
    """Transcribe one window, returning text, language and timed segments.

    Timestamps are window-relative milliseconds; the Go side adds the window
    offset. Segments with no real text (silence) are dropped, never padded.
    """
    language_code = normalize_whisper_language(args.language)
    segments_iter, info = model.transcribe(
        wav_path,
        language=language_code or None,
        word_timestamps=True,
        max_new_tokens=whisper_max_new_tokens(args),
    )
    word_gap_s = args.word_gap_ms / 1000.0 if args.word_gap_ms > 0 else float("inf")
    owned_end_ms = getattr(args, "whisper_owned_end_ms", None)
    owned_end_s = owned_end_ms / 1000.0 if owned_end_ms is not None else None
    segments: list[dict] = []
    for segment in segments_iter:
        for start, end, text in split_segment_words(segment, word_gap_s, owned_end_s):
            cleaned = clean_text(text)
            if not cleaned:
                continue
            segments.append({
                "start_ms": int(round(start * 1000)),
                "end_ms": int(round(end * 1000)),
                "text": cleaned,
            })
    text = " ".join(segment["text"] for segment in segments)
    language = args.language or getattr(info, "language", "") or ""
    return text, language, segments


def load_model(args):
    """Load the selected model once and return a backend handle."""
    if args.backend == "ark":
        return ("ark", load_ark(args.model, args.device, args.revision))
    if args.backend == "whisper":
        return ("whisper", load_whisper(args.model, args.device, args.revision, args.dtype))
    return ("qwen", load_qwen(args.model, args.device, args.max_new_tokens, args.revision))


def transcribe_window(args, handle, wav_path: str) -> tuple[str, str]:
    kind, payload = handle
    if kind == "ark":
        return transcribe_ark_window(args, payload, wav_path), args.language or ""
    return transcribe_qwen_window(args, payload, wav_path)


def load_model_with_timeout(args):
    """Load the model in a daemon thread so a wedged import cannot hang startup.

    The thread cannot be joined after the deadline without reintroducing the
    hang, so the process exits with a code the Go side maps to
    asr_model_load_failed.
    """
    outcome: dict = {}

    def target():
        try:
            outcome["value"] = load_model(args)
        except BaseException as exc:  # noqa: BLE001 - reported at the boundary
            outcome["error"] = exc

    worker = threading.Thread(target=target, daemon=True)
    worker.start()
    worker.join(args.load_timeout)
    if worker.is_alive():
        print(f"local-asr: model load timed out after {args.load_timeout}s", file=sys.stderr, flush=True)
        os._exit(EXIT_MODEL_LOAD)
    if "error" in outcome:
        raise outcome["error"]
    return outcome["value"]


def _alarm(_signum, _frame):
    raise WindowTimeout()


def with_window_timeout(seconds: int, fn, *fn_args):
    if seconds <= 0:
        return fn(*fn_args)
    previous = signal.signal(signal.SIGALRM, _alarm)
    signal.setitimer(signal.ITIMER_REAL, seconds)
    try:
        return fn(*fn_args)
    finally:
        signal.setitimer(signal.ITIMER_REAL, 0)
        signal.signal(signal.SIGALRM, previous)


def cuda_stats(device: str) -> tuple[int, int, int]:
    """Return (total_mb, free_mb, peak_mb); zeros on CPU devices."""
    if not device.startswith("cuda"):
        return 0, 0, 0
    import torch

    if not torch.cuda.is_available():
        return 0, 0, 0
    index = 0
    if ":" in device:
        try:
            index = int(device.split(":", 1)[1])
        except ValueError:
            index = 0
    free, total = torch.cuda.mem_get_info(index)
    peak = torch.cuda.max_memory_allocated(index)
    mib = 1024 * 1024
    return total // mib, free // mib, peak // mib


def cuda_stats_nvidia_smi(device: str) -> tuple[int, int, int]:
    """Return (total_mb, used_mb, free_mb) for the device index via nvidia-smi.

    CTranslate2 allocates outside torch, so the torch counters in cuda_stats
    cannot describe whisper memory; nvidia-smi reports the real GPU state.
    Zeros when nvidia-smi is unavailable (e.g. CPU hosts).
    """
    index = 0
    if ":" in device:
        try:
            index = int(device.split(":", 1)[1])
        except ValueError:
            index = 0
    try:
        out = subprocess.check_output(
            [
                "nvidia-smi", "--query-gpu=memory.total,memory.used,memory.free",
                "--format=csv,noheader,nounits", "-i", str(index),
            ],
            text=True, timeout=10, stderr=subprocess.DEVNULL,
        )
    except Exception:  # noqa: BLE001 - probe diagnostics stay best-effort
        return 0, 0, 0
    fields = [f.strip() for f in out.strip().split(",")]
    if len(fields) != 3 or not all(f.isdigit() for f in fields):
        return 0, 0, 0
    return int(fields[0]), int(fields[1]), int(fields[2])


def probe(args) -> int:
    started = time.monotonic()
    peak_used_mb = 0
    stop = None
    if args.backend == "whisper" and args.device.startswith("cuda"):
        # Sample the real GPU usage while the model loads; the peak is the
        # observed high-water mark, never a torch allocation counter.
        stop = threading.Event()

        def sample() -> None:
            nonlocal peak_used_mb
            while not stop.is_set():
                peak_used_mb = max(peak_used_mb, cuda_stats_nvidia_smi(args.device)[1])
                stop.wait(0.2)

        threading.Thread(target=sample, daemon=True).start()
    try:
        load_model_with_timeout(args)
    except BaseException as exc:  # noqa: BLE001 - reported at the boundary
        if stop is not None:
            stop.set()
        print(f"local-asr: model load failed: {exc}", file=sys.stderr, flush=True)
        return EXIT_MODEL_LOAD
    if stop is not None:
        stop.set()
        time.sleep(0.3)
    elapsed = int((time.monotonic() - started) * 1000)
    if args.backend == "whisper":
        total, used, free = cuda_stats_nvidia_smi(args.device)
        peak = max(peak_used_mb, used)
    else:
        total, free, peak = cuda_stats(args.device)
    payload = {
        "backend": args.backend,
        "model": args.model,
        "revision": args.revision,
        "device": args.device,
        "dtype": args.dtype,
        "model_load_ms": elapsed,
        "vram_total_mb": total,
        "vram_free_mb": free,
        "vram_peak_mb": peak,
    }
    json.dump(payload, sys.stdout, ensure_ascii=False)
    sys.stdout.write("\n")
    sys.stdout.flush()
    return 0


def parse_args() -> argparse.Namespace:
    p = argparse.ArgumentParser(description="offline ASR runner (float16; whisper also int8_float16)")
    p.add_argument("--backend", choices=["ark", "qwen", "whisper"], required=True)
    p.add_argument("--model", default="", help="local model dir, built-in alias (whisper: large-v3/turbo) or Hugging Face id")
    p.add_argument("--revision", default="", help="Hugging Face revision (commit); empty uses the pinned snapshot of the built-in model")
    p.add_argument("--pcm", default="", help="16 kHz mono S16LE PCM input (required unless --probe)")
    p.add_argument("--dtype", default="float16", help="float16 everywhere; whisper additionally accepts int8_float16")
    p.add_argument("--device", default="cuda:0")
    p.add_argument("--language", default="",
                   help="optional language hint, e.g. Chinese; whisper accepts full English names or ISO codes (en, fr, zh), unknown values fail")
    p.add_argument("--word-gap-ms", type=int, default=WHISPER_WORD_GAP_MS,
                   help="whisper only: split segments at real word pauses >= this many ms (0 disables splitting)")
    p.add_argument("--window-ms", type=int, default=30000)
    p.add_argument("--overlap-ms", type=int, default=2000)
    p.add_argument("--max-new-tokens", type=int, default=512)
    p.add_argument("--max-windows", type=int, default=0, help="debug: limit processed windows")
    p.add_argument("--dry-run", action="store_true", help="emit the window plan without loading a model")
    p.add_argument("--probe", action="store_true", help="load the model and print device/dtype/VRAM diagnostics only")
    p.add_argument("--stream", action="store_true", help="emit one JSON line per completed window")
    p.add_argument("--skip", default="", help="comma-separated 1-based window indexes already committed")
    p.add_argument("--load-timeout", type=int, default=MODEL_LOAD_TIMEOUT, help="seconds allowed for model loading")
    p.add_argument("--window-timeout", type=int, default=WINDOW_TIMEOUT, help="seconds allowed per window")
    return p.parse_args()


def main() -> int:
    args = parse_args()
    allowed_dtypes = ("float16", "int8_float16") if args.backend == "whisper" else ("float16",)
    if args.dtype not in allowed_dtypes:
        hint = "float16 or int8_float16" if args.backend == "whisper" else "float16"
        raise SystemExit(f"local-asr: only --dtype {hint} is supported for backend {args.backend}")
    if args.backend == "whisper":
        if args.model == "":
            args.model = "large-v3"
        if args.model in WHISPER_MODELS:
            args.model = WHISPER_MODELS[args.model]
        if not args.revision:
            for alias, repo in WHISPER_MODELS.items():
                if args.model == repo:
                    args.revision = WHISPER_REVISIONS[alias]
                    break
        # faster-whisper expects ISO codes; the project convention passes full
        # English names. Normalize once, fail loudly on unknown values; the
        # ark/qwen backends keep their own language handling.
        args.language = normalize_whisper_language(args.language)
    else:
        if args.model == "" and args.backend in DEFAULT_MODELS:
            args.model = DEFAULT_MODELS[args.backend]
        if not args.revision and args.model == DEFAULT_MODELS.get(args.backend):
            args.revision = DEFAULT_REVISIONS[args.backend]
    # The pip NVIDIA runtime (cublas/cudnn) must be dlopen-able before
    # ctranslate2 loads; whisper+cuda may re-exec once with the lib dirs.
    maybe_reexec_with_nvidia_libs(args)
    if args.probe:
        if args.pcm:
            raise SystemExit("local-asr: --probe does not read --pcm")
        return probe(args)
    if not args.pcm:
        raise SystemExit("local-asr: --pcm is required unless --probe is set")
    if not os.path.exists(args.pcm):
        raise SystemExit(f"local-asr: PCM file not found: {args.pcm}")
    size = os.path.getsize(args.pcm)
    duration_ms = size // BYTES_PER_MS
    if duration_ms <= 0:
        raise SystemExit("local-asr: empty PCM input")
    windows = plan_windows(duration_ms, args.window_ms, args.overlap_ms)
    if args.max_windows > 0:
        windows = windows[: args.max_windows]
    try:
        skip = parse_skip(args.skip, len(windows))
    except ValueError as exc:
        raise SystemExit(f"local-asr: {exc}")
    if args.dry_run:
        emit(args, [(i, start, end, "", None) for i, (start, end) in enumerate(windows, 1)], "")
        return 0
    import numpy as np

    samples = np.memmap(args.pcm, dtype="<i2", mode="r")
    log(f"{duration_ms}ms audio, {len(windows)} window(s), backend={args.backend}")
    try:
        handle = load_model_with_timeout(args)
    except BaseException as exc:  # noqa: BLE001 - reported at the boundary
        print(f"local-asr: model load failed: {exc}", file=sys.stderr, flush=True)
        return EXIT_MODEL_LOAD
    log(f"model loaded from {args.model}@{args.revision or 'main'}")
    results: list[tuple[int, int, int, str, list[dict] | None]] = []
    language = args.language or ""
    tmp_parent = os.path.dirname(os.path.abspath(args.pcm))
    with tempfile.TemporaryDirectory(prefix=".local-asr-", dir=tmp_parent) as tmp:
        for index, (start_ms, end_ms) in enumerate(windows, 1):
            if index in skip:
                log(f"window {index}/{len(windows)} skipped (already committed)")
                continue
            path = os.path.join(tmp, f"window-{index:04d}.wav")
            write_wav(path, samples[start_ms * 16:end_ms * 16])
            log(f"window {index}/{len(windows)}")
            try:
                if handle[0] == "whisper":
                    # Every window owns words up to the next window's start.
                    # The overlapping tail is context only. This deterministic
                    # partition also holds when earlier windows are skipped.
                    args.whisper_owned_end_ms = windows[index][0] - start_ms if index < len(windows) else None
                    text, detected, segments = with_window_timeout(
                        args.window_timeout, transcribe_whisper_window, args, handle[1], path
                    )
                else:
                    text, detected = with_window_timeout(
                        args.window_timeout, transcribe_window, args, handle, path
                    )
                    segments = None
            except WindowTimeout:
                print(f"local-asr: window timeout after {args.window_timeout}s", file=sys.stderr, flush=True)
                return EXIT_WINDOW_TIMEOUT
            except Exception as exc:  # noqa: BLE001 - one bad window fails the run
                detail = str(exc)
                if "out of memory" in detail.lower() or "cudaerrormemoryallocation" in detail.lower():
                    print(f"CUDA out of memory: {detail}", file=sys.stderr, flush=True)
                raise
            finally:
                if os.path.exists(path):
                    os.unlink(path)
            if not language and detected:
                language = detected
            results.append((index, start_ms, end_ms, text, segments))
            if args.stream:
                line = {
                    "index": index,
                    "start_ms": start_ms,
                    "end_ms": end_ms,
                    "text": text,
                    "language": language,
                }
                if segments is not None:
                    line["segments"] = segments
                sys.stdout.write(json.dumps(line, ensure_ascii=False) + "\n")
                sys.stdout.flush()
    if args.stream:
        return 0
    emit(args, results, language)
    return 0


def emit(args: argparse.Namespace, results: list[tuple[int, int, int, str, list[dict] | None]], language: str) -> None:
    windows = []
    for index, start, end, text, segments in results:
        window = {"index": index, "start_ms": start, "end_ms": end, "text": text}
        if segments is not None:
            window["segments"] = segments
        windows.append(window)
    payload = {
        "backend": args.backend,
        "model": args.model,
        "language": language,
        "windows": windows,
    }
    json.dump(payload, sys.stdout, ensure_ascii=False)
    sys.stdout.write("\n")
    sys.stdout.flush()


if __name__ == "__main__":
    try:
        raise SystemExit(main())
    except KeyboardInterrupt:
        raise SystemExit(130)
    except SystemExit:
        raise
    except Exception as exc:  # noqa: BLE001 - runner boundary
        import traceback

        traceback.print_exc()
        raise SystemExit(f"local-asr: {exc}")
