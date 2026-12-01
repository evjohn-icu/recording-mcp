# 本地离线 ASR（Whisper large-v3/turbo、ARK-ASR / Qwen3-ASR）

三个模型家族可完全离线运行，不需要云端 key：

| backend | 模型 | 运行栈 | 特点 |
|---|---|---|---|
| `whisper` | `large-v3`（默认）/ `turbo` 别名，或 canonical id/本地目录 | faster-whisper 1.2.1 + CTranslate2（无 torch） | 多语言；窗口内按模型估计的词间停顿（默认 ≥500ms）切出 timed segments，供说话人映射使用；int8_float16 可选 |
| `ark` | `Edge0/ARK-ASR-0.6B` | torch + transformers | 0.6B 解码器 + Whisper 风格编码器；中文 CER 约 4.3%（模型卡） |
| `qwen` | `Qwen/Qwen3-ASR-1.7B` | torch + qwen-asr | 30 语言 + 22 中文方言（合计 52）；中文 CER 约 3.6%（模型卡） |

内置模型默认固定到已验证快照：

| backend | 模型 | revision |
|---|---|---|
| `whisper` | `large-v3` → `Systran/faster-whisper-large-v3` | `edaa852ec7e145841d8ffdb056a99866b5f0a478` |
| `whisper` | `turbo` → `mobiuslabsgmbh/faster-whisper-large-v3-turbo` | `0a363e9161cbc7ed1431c9597a8ceaf0c4f78fcf` |
| `ark` | — | `45776b56d58cdfb2e2eb632f7e110f38684633e0` |
| `qwen` | — | `7278e1e70fe206f11671096ffdd38061171dd6e5` |

Whisper 的 pin 同时带 `model_bin_sha256`（`scripts/model-revisions.json`，来自 RTX 2070 bench
`artifacts/whisper-2070-20261129`），供 `scripts/fetch-local-models.sh` 校验权重文件。
RTX 2070（Turing）没有原生 bf16：ark/qwen 只接受 **float16**；whisper 走 CTranslate2，
接受 **float16**（默认）与 **int8_float16**（Turing 支持，turbo 约 2 GB / large-v3 约 3 GB）。

## 安装运行时

模型权重不进仓库。推荐独立 venv：

```sh
uv venv --python 3.12 .venv-asr
uv pip install --python .venv-asr/bin/python -r requirements-local-asr.txt
# 模型在首次使用时自动下载；也可预先下载：
.venv-asr/bin/python - <<'PY'
from huggingface_hub import snapshot_download
print(snapshot_download("Edge0/ARK-ASR-0.6B"))
print(snapshot_download("Qwen/Qwen3-ASR-1.7B"))
PY
```

Whisper 使用**独立**的 `.venv-whisper`（faster-whisper/CTranslate2，无 torch），避免与
ARK/Qwen 的依赖版本冲突：

```sh
uv venv --python 3.12 .venv-whisper
uv pip install --python .venv-whisper/bin/python -r requirements-whisper.txt
# 预先离线缓存（只取运行所需 runtime 文件，README 等元数据不进缓存）：
.venv-whisper/bin/python - <<'PY'
from huggingface_hub import snapshot_download
for repo, rev in [
    ("Systran/faster-whisper-large-v3", "edaa852ec7e145841d8ffdb056a99866b5f0a478"),
    ("mobiuslabsgmbh/faster-whisper-large-v3-turbo", "0a363e9161cbc7ed1431c9597a8ceaf0c4f78fcf"),
]:
    print(snapshot_download(repo, revision=rev,
          allow_patterns=["config.json", "preprocessor_config.json", "model.bin",
                          "tokenizer.json", "vocabulary.*"]))
PY
```

pip 安装的 NVIDIA 运行库（nvidia-cublas-cu12/nvidia-cudnn-cu12）位于 venv 的
`site-packages/nvidia/*/lib`；runner 在 whisper+cuda 下检测到这些目录后会带
`LD_LIBRARY_PATH` 自我 re-exec 一次，不要求用户继承旧 venv 的环境变量。
runner 对 whisper 的下载/加载只走 `huggingface_hub`，`HF_HUB_OFFLINE=1` 下已缓存的
runtime 文件即可离线运行。

显存参考（float16）：ARK 约 3 GB，Qwen3-ASR-1.7B 约 5 GB；whisper turbo float16 约 3 GB、
int8_float16 约 2 GB，large-v3 float16 约 4.8 GB；8 GB 卡可单模型运行。
首次加载模型约数秒到十几秒（RTX 2070 上 turbo 约 4.5 s）；每个转写任务启动一次 Python 进程，模型随之加载。

## 启动

Web 与 worker 必须使用同一个 provider：

```sh
# Whisper（large-v3 默认 / turbo；dtype 默认 float16）
ASR_PROVIDER=whisper bin/context-worker ... --asr-provider whisper --asr-model turbo
ASR_PROVIDER=whisper bin/context-worker ... --asr-provider whisper --asr-dtype int8_float16

# ARK
ASR_PROVIDER=ark bin/context-web ... --asr-provider ark
ASR_PROVIDER=ark bin/context-worker ... --asr-provider ark

# Qwen3-ASR
ASR_PROVIDER=qwen bin/context-worker ... --asr-provider qwen

# 等价写法
bin/context-worker ... --asr-provider local --asr-backend whisper --asr-model large-v3
```

常用参数：

| 参数 | 默认 | 说明 |
|---|---|---|
| `--asr-python` | whisper 用 `./.venv-whisper/bin/python`（存在时），ark/qwen 用 `./.venv-asr/bin/python`，否则 `python3` | 解释器；启动时按 backend 探测：whisper 探 `faster_whisper`/`ctranslate2`/`numpy`（不探 torch），ark/qwen 探 `torch`/`transformers`/`numpy`（Qwen 另需 `qwen_asr`） |
| `--asr-script` | `scripts/local-asr.py` | runner 路径；从仓库根启动或传绝对路径 |
| `--asr-model` | whisper `large-v3`（canonical `Systran/faster-whisper-large-v3`）；ark/qwen 取模型卡 id | whisper 接受 `large-v3`/`turbo` 别名、canonical repo id 或本地目录；远程自定义 id 必须同时给 revision |
| `--asr-revision` | 内置模型固定到已验证快照 | 自定义模型时显式固定 commit；ARK 使用 `trust_remote_code`，不固定会随 main 变化 |
| `--asr-dtype` | `float16` | ark/qwen 仅 float16；whisper 另接受 `int8_float16` |
| `--asr-device` | `cuda:0` | ARK/Qwen 可用较慢的 `cpu`；Whisper 当前两种支持精度用于 CUDA。CUDA 启动探测按 backend 走 torch 或 `ctranslate2.get_cuda_device_count()` + `get_supported_compute_types` |
| `--asr-window-ms` | `30000` | 窗口长度；ARK 上限 30 s |
| `--asr-overlap-ms` | `2000` | 相邻窗口重叠 |
| `--asr-max-new-tokens` | `512` | 每窗口生成上限；whisper 的解码器上限 448 token，超过 448 的值（含本默认）自动改用模型默认上限并在 stderr 记录，≤448 的显式值原样传递 |
| `--asr-language` | 空（自动） | whisper 接受完整英文名或 ISO code（`English`/`en`、`French`/`fr`、`Chinese`/`zh`…），大小写不敏感；未知值明确报错不回落自动检测。qwen 作为参数传原名，ark 写入提示词 |

runner 也可单独运行，便于排查：

```sh
# Whisper
.venv-whisper/bin/python scripts/local-asr.py \
  --backend whisper --model turbo --language English \
  --pcm /tmp/audio.pcm --dtype float16 --device cuda:0 --overlap-ms 0

# ARK
.venv-asr/bin/python scripts/local-asr.py \
  --backend ark --model Edge0/ARK-ASR-0.6B \
  --pcm /tmp/audio.pcm --dtype float16 --device cuda:0
```

输出一个 JSON 文档（窗口 index/start_ms/end_ms/text），进度写 stderr。whisper 窗口额外带
`segments: [{"start_ms", "end_ms", "text"}]`（窗口内相对毫秒）：由 `word_timestamps=True` 得到，
并在原始 segment 内按模型估计的词间停顿（默认 `--word-gap-ms 500`，0 关闭）再切，增加可供说话人归属的时间边界；停顿本身不表示换人。
没有词级时间的 segment 保持原样（绝不虚构切分边界），但跨重叠区归属边界且缺词级时间时明确报错；无文本输出的窗口 `segments` 为空列表。
Go 侧（`internal/asrprovider/local_asr.go`）把每个 segment 转成一个 `asrinput.Turn`
（全局时间 = 窗口 offset + 相对时间，`original_index` 在窗口内稳定 1..n），每个 30 s 窗口仍是
一份 immutable `asrinput.Result`，`--skip`/窗口 index 断点续跑不变；无 `segments` 的窗口（ark/qwen）
保持原单 turn 行为。bounds 校验：segment 必须落在窗口内（±5 ms 容差）、不重叠、空文本丢弃。

Whisper 的相邻窗口按时间分工：前窗只输出词中点早于下一窗口起点的词，重叠尾部只供上下文使用；后窗负责该起点之后的词。归属仅依赖窗口计划和词时间，流式、整文档及 `--skip` 续跑一致，不依赖上一次进程里的文本缓存。模型时间估计或识别本身仍可能有误，此规则不等于真实录音的无遗漏保证。

## 验证与限制

- 单元测试：`go test ./internal/asrprovider -run 'TestLocalTranscriber|TestSelectTranscriber|TestProbeLocalCUDAForBackend'`；runner 协议：`python3 -m unittest discover -s scripts -p "test_local_asr.py"`；pin 漂移：`python3 scripts/test_model_pins.py`
- 转写时间片段冒烟（真实模型+GPU）：`WHISPER_E2E=1 go test ./internal/asrprovider -run TestWhisperTwoSpeakerFixtureEndToEnd`（合成双说话人夹具，6 轮对话要求 ≥6 个 timed turns；此项只检查转写片段，不证明说话人分段）。完整分人和身份重跑验收见下方实际执行记录。
- 真实模型冒烟：见 [local-asr-smoke.md](local-asr-smoke.md)。
- 真实录音 CER（Qwen 5.6%、ARK 10.4%、magpie doubao-lite 3.8%，单条 120 s）：见 [real-audio-local-asr.md](real-audio-local-asr.md)。
- whisper 词级时间由 `word_timestamps=True` 估计，不是人工对齐真值；窗口边界仍由窗口计划决定。
- 不伪造 `confidence`、录音起始时间或 `valid_from`；说话人标签是 run 级匿名标签，真实姓名只能经
  现有人工确认流程，不从旧 revision 身份继承。
- Docker 镜像不包含 Python/torch；本地 ASR 目前用于宿主机 worker（有 NVIDIA GPU 时）。
- 模型加载按任务计费；长录音建议先用 `--asr-window-ms` 控制单窗口长度。
- ARK 使用 `trust_remote_code=True`，模型代码以 worker 用户身份执行；runner 只继承 `PATH/HOME/CUDA/HF_*` 等白名单变量，不继承 API key 或 profile 密码。自定义模型必须显式固定 revision。
- `scripts/local-start.sh` 会透传 `ASR_BACKEND/ASR_MODEL/ASR_PYTHON/ASR_DEVICE/ASR_REVISION/ASR_DTYPE/ASR_LANGUAGE/AUDIO_ANALYSIS_CONFIG`；compose 不转发这些 ASR 本地运行时变量。

### 2026-11-29 集成验证记录

以下均使用合成夹具与临时数据库，未访问私人录音：

- `go test ./internal/cloudsync -count=1`：通过；`python3 -m unittest scripts.test_local_asr scripts.test_model_pins -v`：35 项通过（含相邻窗口重叠词只输出一次、流式/整文档/续跑一致的回归）。
- `python3 -m unittest scripts.test_local_start scripts.test_local_gpu_up -v`：23 项通过。
- `go test ./internal/memory ./internal/audioanalysis ./internal/app ./internal/migrations ./internal/diarization ./internal/ingest ./internal/pipeline ./cmd/context-worker ./cmd/context-web -count=1`：9 包、492 项通过。
- 重叠区修复后对上述受影响包加 `internal/cloudsync` 运行 `go test -race ... -count=1`：10 包、576 项通过；这些包的 `go vet` 也通过，未声明运行全仓 `go test -race ./...`。
- `node --test web/src/speaker.test.mjs`、`cd web && npm run typecheck && npm run build`：通过；浏览器真实打开转写页，完成“提出绑定→确认身份”，对应说话人的多条文本显示同一确认身份，边界不可靠的片段仍未知。
- `make spec-validate`：17 项结构校验通过；297 个场景映射结构通过，既有显式 pending 项保持 pending。映射不证明测试质量或先后顺序。
- 真实 large-v3 经正式上传/摄入/ASR/排队 diarization/应用复核链路分出 2 个说话人，原始附件哈希不变；真实 MCP stdio `get_context_item` 返回了相同的派生标签与确认人物。结果与浏览器截图保存在本机 `artifacts/whisper-integration/`。
- Turbo 完整分人验收实际执行并通过（严格检查至少两位说话人、原始快照字节/哈希不变、人工确认，以及新 generation 排队时旧标签立即失效、重跑后不继承身份）：
- 重叠归属修复后，Turbo 完整分人验收再次通过，并检查原始 `turns.speaker_scoped_id/speaker_entity_id` 不变；large-v3 默认 2 秒重叠的真实输出中，检查的五个窗口边界短语均只出现一次。

```sh
SPEAKER_E2E=1 \
SPEAKER_E2E_SAMPLE=/absolute/path/to/synthetic-two-speakers.wav \
SPEAKER_E2E_AUDIO_CONFIG=/absolute/path/to/audio-analysis.json \
LOCAL_ASR_PYTHON="$PWD/.venv-whisper/bin/python" \
LOCAL_ASR_MODEL=turbo HF_HUB_OFFLINE=1 \
go test ./internal/pipeline -run TestSpeakerDiarizationEndToEndReal -v -count=1
```

模型输出不等于真实录音准确率验收。此次验证后按使用者要求保持 JEV 与 embedding 服务停用。

## 探针、流式与续跑（Sprint 3）

runner 新增四个可观察行为，供启动器与长录音续跑使用：

| 参数 | 默认 | 说明 |
|---|---|---|
| `--probe` | 关 | 只加载模型，stdout 输出一行 JSON：`backend/model/revision/device/dtype/model_load_ms/vram_total_mb/vram_free_mb/vram_peak_mb`；不需要 `--pcm`。whisper 不依赖 torch：total/free 取 nvidia-smi（按设备 index），peak 为加载期间 nvidia-smi 观测的实际占用高水位，不是 torch 分配计数；nvidia-smi 缺失时为 0 |
| `--stream` | 关 | 每个完成窗口输出一行 JSON（`index/start_ms/end_ms/text/language`，whisper 另带 `segments`）并立即 flush；不再输出最终文档 |
| `--skip` | 空 | 逗号分隔的 1-based 窗口号；越界即报错，被跳过窗口不生成 WAV、不推断文本 |
| `--load-timeout` | 300 秒 | 加载模型超时：守护线程内加载，超时或异常时退出码 4 |
| `--window-timeout` | 300 秒 | 单窗口超时：`SIGALRM` 中断，退出码 5 |

`--dry-run` 行为不变；`--pcm` 仅在 `--probe` 时可省略。窗口计划必须与 Go 的 `asrprovider.PlanWindows` 完全一致，由 `TestPlanWindowsMatchesRunnerDryRun` 锁定；否则 `--skip` 会跳过错误窗口。

worker 侧新增 `--asr-timeout`（默认 2h）、`--asr-load-timeout`（5m）、`--asr-window-timeout`（5m）、`--asr-lock`、`--asr-lock-timeout`（10m）。`--asr-lock` 使用 `flock` 独占，避免 ASR 与本地 embedding 同时占用显存。`scripts/local-gpu-up.sh` 总是传入同一锁路径。
