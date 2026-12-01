# recording-mcp

A local-first Context Layer that turns long-form recordings into revision-aware, evidence-backed memory consumable through MCP.

把随身录音变成可检索、可审计的会话记忆。系统支持转写修订与失效追踪、候选记忆抽取与发布、说话人和话题关联的人工复核、环境音隔离、混合检索与上下文投影。记忆与嵌入向量保存在本地 SQLite，托管录音保存在文件系统，可通过本地 Web 和 MCP 查询。云端采集与外部模型服务均为可选配置。

## 架构

```mermaid
flowchart TD
    A[音频/ASR] --> B[asr-ingest<br/>cmd/asr-ingest]
    R[Android 录音<br/>apps/android] --> X[Cloudflare ingest<br/>apps/cloud-ingest]
    X --> S[context-sync<br/>cmd/context-sync]
    S --> C[来源附件与转写修订<br/>internal/memory ingestion]
    B --> C
    C --> G
    C --> D[extract：候选记忆<br/>internal/pipeline ExtractHandler]
    D --> E[publish：发布为笔记与话题<br/>internal/pipeline PublishHandler]
    E --> G
    E --> F[curate：可选关联建议<br/>worker / context-associate]
    F --> G[hybrid retrieval<br/>internal/contextbuild + internal/semantic]
    C --> H[ambient 分类<br/>internal/turnclass]
    G --> I[context projection<br/>internal/projection]
    I --> J[MCP / Agent<br/>cmd/context-memory]
    G --> J
    G --> K[本地 Web<br/>cmd/context-web]
```

- 索引与评估旁路：`bin/context-embed` 构建 `memory_embeddings`（迁移 v12），`bin/context-eval` 离线评估检索与投影。
- Worker 通过任务队列租约处理转写、提炼、发布、关联和索引，可配置独立的音频分析阶段。 [处理链路](docs/processing.md)

原话摄入后即可检索；候选提炼、笔记发布和关联建议提供额外结果，生成器默认关闭。Web 与 MCP 共用业务服务，分别提供浏览器界面和 Agent 工具接口。

内部依赖按职责划分：`asrprovider` 提供同步无关的转写接口与适配器；`jobproto` 定义持久任务的阶段、payload 与处理器版本；`workerstatus` 拥有 worker 心跳及能力上报；`memorylink` 拥有关联校验、存储与复核，检索和投影无需依赖处理流水线。Web 与 MCP 通过 `app.Service` 调用业务操作。SQLite 仍是本地共享存储，修订失效与遗忘继续在同一事务内协调各数据所有者。

Web 启动能力与 worker 心跳类型由 Go 的实际 JSON 类型生成到 `web/src/api/generated-runtime.ts`。修改相关 DTO 后运行 `go run ./cmd/web-contract`，`make web-contract-check` 检查生成结果是否漂移。

存储读取按数据职责集中到 `memory`、`memorylink` 与 `audioanalysis` 的具名接口；`retention` 集中音频和归纳的修订失效、遗忘清理及预览摘要查询。`memory` 仍是本地持久化事务的协调者：原话、任务、派生来源与遗忘围栏共享一个 SQLite 事务，领域包尚不能独立替换数据库。

## 已实现 / 实验 / 计划

- ✅ 已实现：转写摄入与修订取代（stale 追踪）、extract/publish 候选记忆链路、话题关联提议与人工复核、说话人绑定与修订级身份投影、环境音分离、混合检索（字面 + 语义 + 已确认链接分支 + 融合打分与逐条来源 `retrieval_sources`）、上下文投影 v0（`get_current_context`）、确定性离线评估、任务队列 worker、跨设备采集链路（Android 分块录音 → Cloudflare ingest-v1 → `context-sync` 拉取入库）。
- 跨会话归纳（实验）：在上下文简报页把显式范围注册为归纳来源，手动生成或经当次同意开启自动维护；结果只读地展示为 `proposed` 摘要，见下文「跨会话归纳」。
- 共享候选评分：策展输入复用 Go 端词法评分，配置真实 embedding 时补召回语义候选（hash/off 时仅词法）；过滤 stale、ambient、未发布候选与无效证据。世界线在固定预算内补充跨话题候选，同一 entry 可同时呈现多条可独立复核的语义建议。 [话题关联](docs/associations.md) · [Topic 世界线](docs/worldline.md)
- ✅ 转写配套工具：lite 兜底转写流水线、ASR 修复提案与服务健康判别（`scripts/`，见下文「转写工具链」）。
- ✅ 本地智能：`scripts/local-gpu-up.sh` 一条命令完成 GPU 预检、模型探针、启动/健康检查/可重复启停与降级诊断；长录音按窗口断点续跑（已提交窗口不重复计费）；搜索结果展示证据充分性（充分/不足/无法判定）与可点击证据引用。
- 🧪 实验：`build_context` 的上下文包与投影 v0 规则集。普通部署默认 `v1` + 离线 `hash` 嵌入器，`v2` 可显式选择。显式 `fusion=rrf` 仅作用于 v2、非空 query 且无 `now`/`topic_ids` 的请求，只融合 lexical/semantic 直接排名；省略或 `raw` 保持默认融合。本轮真实来源小样本中 Qwen+RRF 有收益，hash+RRF 则退化；合成诊断未达既有质量门槛，因此全局默认仍 raw、v1+hash。日常 Web 可通过下文的 `DAILY_SEARCH=1` 与真实 embedding 显式启用 v2＋RRF；结果与限制见 [验证记录](docs/memory-highlights-context-brief-validation.md)。`v3` 证据准入仍关闭，真实校准未通过时延门禁，尚无选定策略。 [检索配置](docs/retrieval-quality-v2.md#使用) · [检索 v3 报告](docs/engineering/retrieval-v3-report.md)
- 🚧 计划：FTS5 字面索引与字面分支的 n-gram 覆盖率打分、真值引擎（`conflicting` 状态）、模型辅助的投影增强、`project` 记忆类型。

Context Engine v0.4 发布记录将 `v1` + `hash` 候选标为合并就绪，生产发布仍受阻。真实音频质量评分等待人工金标和裁决。 [发布证据](docs/engineering/context-engine-v04-release-report.md#7-后续跟进第二轮2026-11-13)

## 快速开始

需要 Go 1.27.1+。

```sh
make build
# 一分钟闭环演示（临时目录，不触碰 data/，无需任何 API key）
make demo

# 真实摄入（转写并入库；需 VOLC_API_KEY）
bin/asr-ingest --db data/context-memory.db --audio recording.wav \
  --conversation-id conv-1 --recording-id rec-1
# 真实提炼（以 Agent Plan 订阅端点为例，需 VOLC_API_KEY；其他服务使用其完整 chat URL）
# Decision 可选，未配置时仍可提炼候选
bin/context-worker --db data/context-memory.db \
  --generator openai --generator-url https://ark.cn-beijing.volces.com/api/plan/v3/chat/completions \
  --generator-model glm-5.3-flash --generator-key-env VOLC_API_KEY
# 不配 generator（默认 off）也可用：只记录覆盖、不产候选，原话仍可检索；
# 发布/摄入后 embed stage 自动增量索引，无需手动跑 context-embed
# 启动 MCP 服务器
bin/context-memory --db data/context-memory.db
```

### Local-first Beta（Docker，推荐）

```sh
cp .env.example .env          # 设置 MEMORY_PROFILE_PASSWORD（至少 12 个字符）
docker compose up -d --build
# 打开 http://127.0.0.1:8788，选择 profile 并登录
```

- 登录默认进入 `/recordings`，可直接搜索录音内容；主题世界线位于 `/worldline`。`/settings#transcription` 提供既有部署的配置步骤与能力重检，网页仅展示或复制命令。导入许可来自 `capabilities.import` 的配置前置检查；worker 离线仍可排队，文件格式、容量和解码由上传接口验证。
- 搜索保留关键词、内容范围、日期和主题筛选；混合检索、检索版本及诊断位于“高级检索设置”。显式 URL 参数保持原请求含义，展开状态不会因关键词去抖更新而丢失；降级提示和证据充分性在外部可见。
- 逐句转写常显播放和查看证据；纠错、事实报告、说话人审核与永久遗忘位于“更多操作”。折叠不会卸载未提交表单；Escape 先由弹窗处理，其余情况下收起操作并返回摘要焦点。
- 详情页可“生成本次简报”，世界线可按真实来源主题“生成主题简报”。链接只预选范围，仍须主动生成；缺失、无权访问或未选来源时禁止生成。来源有效状态与断言确认状态分开展示，中文标签用于页面和 Markdown，原始标识保留在技术详情与导出中。
- `/settings#pairing` 将采集服务 HTTPS 地址和管理员在终端签发的一次性码转换为二维码；页面不调用管理 API、不保存配对码。Android 扫码只预填，核对目标地址后点击“配对”才交换设备凭据。
- `ASR_PROVIDER=off` 时服务可用但不能上传：`/api/capabilities` 返回 `asr_not_configured`，上传返回 409 并给出下一步。配置 `ASR_PROVIDER=doubao` + `VOLC_API_KEY`（或使用明确的 `fixture` 演示模式）后，Web 与 worker 必须使用同一个值。宿主机离线 ASR 支持 `ark|qwen|whisper`；Whisper 可选 `--asr-model large-v3|turbo`，使用独立 `.venv-whisper`，支持 `float16` 或 `int8_float16`（[本地 ASR](docs/productization/local-asr.md)）。
- 上传上限 2 GiB；服务端先按扩展名过滤，再用 `ffprobe` 真实探测；失败返回 `invalid_audio`。
- 阶段进度：音频接收 → 语音转写 → 信息提炼 → 发布 → 索引；失败阶段带 `error_code`/`error_action` 与重试。
- Profile 整体备份和恢复使用 `context-backup`，操作前停止所有写入者，恢复时用可信 profile 根目录校验遗忘屏障。 [部署、备份、升级与排障](docs/productization/deployment.md)
- Compose 可通过 `GENERATOR_*` 配置候选生成，通过 `EMBED_PROVIDER/ENDPOINT/MODEL/DIMS/API_KEY` 同时配置 Web 查询与 Worker 索引；OpenAI 兼容端点须使用容器可达的完整 URL。`DAILY_SEARCH`、`SEMANTIC_*`、`CONSOLIDATE_*` 和 `AUDIO_ANALYSIS_CONFIG` 属于原生部署配置，默认 Compose 不读取。
- Web 改密后，同步更新各启动入口的 `MEMORY_PROFILE_PASSWORD`；修改 `.env` 后运行 `docker compose up -d --force-recreate`，使容器加载新配置。详细步骤见[改密、配置变更与容器重建](docs/productization/deployment.md#改密配置变更与容器重建)。
- 发布清单与验证记录：[docs/productization/beta-release-checklist.md](docs/productization/beta-release-checklist.md)。
- 本轮模块解耦、健壮性修复与实际验证结果见[实现与交付验证记录](docs/implementation-validation.md#2026-12-01-提交前独立复审)；真实外部模型、GPU 推理与 Android 真机未在该轮验证。

### 本地 Web 浏览器（安全合成演示）

先构建后启动：

```sh
make build
make web
make web-demo                 # 默认只监听 127.0.0.1:8788
# 或：make web-demo PORT=8790
```

`make web-demo` **不会触碰 `data/` 或任何已有数据库**。它在 `/tmp` 下用
`mktemp -d` 创建一个新的目录，运行 `bin/context-eval --db <该目录>/synthetic-eval.db`
（该命令会重建传入的路径），再从合成 fixture 的 `source_attachments` 读取真实的
provider `recording_id`/`device_id`，写入确定性的 16 kHz mono s16le PCM 和
`sync_recordings` 映射，最后启动：

```sh
bin/context-web --db /tmp/<demo>/synthetic-eval.db \
  --audio-dir /tmp/<demo>/synthetic-audio \
  --addr 127.0.0.1:8788 --web-dir web/dist --semantic-provider hash
```

脚本会打印 synthetic 数据库、音频目录和评估报告的完整路径，并明确标记
`SYNTHETIC DATA ONLY`。`context-web` 随机生成一次性 bootstrap token；把启动日志中
形如 `http://127.0.0.1:8788/#token=...` 的**完整 localhost 地址**粘贴到浏览器即可。
token 只可交换一次、10 分钟有效。不要把 `--addr` 改成公网地址，也不要把真实库路径
传给 `context-eval`；后者会删除并重建所给路径。

这个演示已经由 `context-eval` 直接完成合成摄入、revision、extract/publish、链接和
离线 hash 索引，不需要另起 worker。真实库的异步处理则是独立进程，例如另一个终端
运行 `bin/context-worker --db data/context-memory.db ...`；它不是启动 Web UI 的隐含步骤。
演示 PCM 是可定位 offset 的音频夹具，不代表真实 ASR 准确率或真实录音质量。更完整的删除、备份、回滚和证据口径见 [docs/local-web.md](docs/local-web.md)。

### 本地 v2：独立资料库、纠错与遗忘

支持密码保护的独立本地 profile、转写版本纠错、说话人复核、事实时间历史，以及带重同步屏障的本地永久遗忘。Go + SQLite 与现有 MCP 保持兼容。普通 Web 默认字面检索；显式日常模式默认 hybrid/v2/RRF，语义分支的 exact/ANN 后端配置见下文。

启动与旧数据库迁入见 [本地 v2 使用说明](docs/local-v2.md)；测试、浏览器验证、性能门槛及未完成项见 [交付验证记录](docs/local-v2-verification.md)。实验 ANN 未达到百万规模验收门槛，本地 profile 也不等于远程多租户或磁盘加密。

按 Topic 展示的甘特式世界线、录音时间准备与本地副本启动见 [Topic 世界线](docs/worldline.md)，合成浏览器检查见 [世界线验证记录](docs/worldline-validation.md)。未知事实时间与录音提及时间分开展示。 本机真实决策模型启用见 [本地 JEV 接入](docs/worldline-jev.md)。

先创建 profile，再启动 Profile Web 与处理 worker。Profile 密码从环境变量读取：

```sh
make build && make web
export MEMORY_PROFILE_PASSWORD='替换为本地强密码'
bin/context-profile create --profiles-root ./data/profiles --name home
scripts/local-start.sh home
```

`scripts/local-start.sh PROFILE [port] [profiles-root]` 默认只监听 `127.0.0.1:8788`；profile 数据默认位于 `data/profiles/`，也可通过 `RECORDING_PROFILES_ROOT` 或第三个参数指定根目录。脚本只读取 shell 已导出的环境变量，不自动加载 `.env`。生成器默认关闭，因此不会生成新的 AI 摘要或候选；需要时通过 `GENERATOR_PROVIDER`、`GENERATOR_ENDPOINT`、`GENERATOR_MODEL` 和 `GENERATOR_KEY_ENV` 显式配置，密钥值留在对应环境变量中。可选的 Worldline 决策端点使用 `WORLDLINE_DECISION_URL` 和 `WORLDLINE_DECISION_MODEL`。脚本不会自动提供或启用外部模型服务；事件数据库始终使用 profile 自己管理的路径。

录音详情页可标记重点并添加备注；导航“上下文简报”可按人物、主题、会话或显式项目来源生成确定性简报。来源修订会使重点需要重新关联，关注标签不代表事实确认。操作、应用契约及升级说明见[记忆重点与上下文简报](docs/memory-highlights-context-brief.md)。

跨会话归纳（实验）在同一简报页使用：把显式范围注册为归纳来源后可“生成归纳”入队，或在当次勾选同意后开启自动维护。每条摘要均为 `proposed` 并只引用注册范围内的封闭条目，必须覆盖至少两个不同会话。影响该范围的来源变化会隐藏旧正文；只有自动维护已开启且 worker 可用时才自动重算，否则需手动生成。遗忘按精确来源清除正文与任务。worker 的归纳配置独立于候选抽取：`CONSOLIDATE_PROVIDER/ENDPOINT/MODEL/KEY_ENV/TIMEOUT`（对应 `--consolidate-generator off|synthetic|openai` 等 flags，默认 off）。MCP 提供 `list_consolidations` 只读工具。规则、API 与同意门控见 [记忆重点与上下文简报](docs/memory-highlights-context-brief.md#跨会话归纳)，真实试用与浏览器验证见 [验证记录](docs/memory-highlights-context-brief-validation.md)。

日常部署可用 `DAILY_SEARCH=1` 显式启用 Web 的 v2＋RRF 默认搜索，需配置真实 embedding 并先为同一 Profile 建立索引。页面会读取服务端默认值，保留显式 URL 选择；主题筛选自动使用 raw 融合。归纳可通过 `CONSOLIDATE_PI_PROVIDER`、`CONSOLIDATE_MODEL` 复用 Pi 已保存的模型，密钥由 worker 在启动时读取。部署步骤见 [日常检索与归纳](docs/local-v2.md#日常检索与归纳)。

当前 SQLite schema 为 v28：v27 新增说话人分段到转写轮次的派生映射，v28 补齐运行时元数据的退休写入围栏，并增加 embedding provider/model/dims 索引。升级须停写并备份完整 Profile；v26 起的清理 capability 会阻止更旧二进制执行遗忘、抑制和退休。命令与回滚限制见[部署与升级](docs/productization/deployment.md#升级)。当前工作站的用户级 Web/worker 与 embedding 服务操作见[本机运行说明](docs/local-v2.md#日常检索与归纳)；仓库启动器不会自动安装这些 unit。

普通 Web 搜索页默认走 legacy/v1 字面检索（lexical）；上文的 hash/raw 是开启混合检索后采用的 provider 与融合默认。显式 `DAILY_SEARCH=1` 才让页面默认 hybrid/v2/RRF。语义分支使用 SQLite exact 扫描或可选 ANN 是另一项后端配置，不能用它表示页面搜索模式。

## 本机 GPU 一键启动（WSL2 + 本地 ASR）

Windows 11 + WSL2 的受支持路径是宿主原生 web/worker + `.venv-asr`。先构建、拉取钉住模型，再预检：

```sh
make build && make web                        # 启动器默认检查 bin/ 与 web/dist
scripts/fetch-local-models.sh                 # 显式下载 ARK/Qwen3-ASR/Qwen3-Embedding/Jev 快照并校验 SHA-256
scripts/local-gpu-up.sh --profile home --check # GPU/ffmpeg/.venv-asr/模型快照预检 + 真实加载探针
scripts/local-gpu-up.sh --profile home         # 启动 web/worker（默认 127.0.0.1:8788）
scripts/local-gpu-up.sh --profile home --cycles 5 --no-build  # 五轮启停验收
```

默认 `--backend qwen`；也可 `--backend ark` 或 `--backend whisper --model large-v3|turbo --dtype float16|int8_float16`。Whisper 使用独立 `.venv-whisper`；ARK/Qwen 和 embedding 使用 `.venv-asr`。启动器校验 `.env` 属主与 `600` 权限，ASR 与可选 embedding 共用用户级 GPU 锁，SIGTERM 后写 `artifacts/local-gpu/startup.json`。ASR 不可用时服务降级启动，`/api/capabilities` 与详情页显示原因，其他功能保持可用。`AUDIO_ANALYSIS_CONFIG` 同时传给 Web 与 worker 以启用说话人分段。详见 [GPU 部署](docs/productization/gpu-deployment.md) 与 [长音频可靠性](docs/productization/long-audio-reliability.md)。

可选本地 embedding 依赖同一 `.venv-asr`：

```sh
.venv-asr/bin/python -m pip install -r requirements-local-embed.txt
scripts/local-gpu-up.sh --profile home --with-embedding
```

`--with-embedding` 启动 `scripts/local-embed.py` 并自动向 worker/web 传 `--embed-input-type` / `--semantic-input-type`；该字段是本地 Qwen 服务的 query 指令开关，默认**不发送**，以免严格 OpenAI 兼容端点因未知字段拒绝请求。直接配置 `--embed-provider openai`/`--semantic-provider openai` 指向本地服务时需显式加这两个标志，或设置 `EMBED_INPUT_TYPE=1`/`SEMANTIC_INPUT_TYPE=1`。


## MCP 客户端与 Web 运行限制

默认启动时，MCP `tools/list` 可见 31 个工具（23 个记忆工具和 8 个事件原型工具）。下面的请求读取当前上下文中的承诺条目。

```json
{"jsonrpc":"2.0","id":1,"method":"tools/call",
 "params":{"name":"get_current_context","arguments":{"kinds":["commitment"],"limit":5}}}
```

返回的每个对象携带 `evidence_turn_ids`、`derived_from`、`status`（current/proposed/superseded/unresolved；笔记派生的 commitment/preference 一律 proposed/unconfirmed）与 `conflicts`。

## 跨设备采集（Android → Cloudflare → context-sync）

手机录音 → Cloudflare（Workers + D1 + R2）持久化 → `context-sync` 拉取、校验、转写并复用既有摄入链路。协议契约冻结在 [contracts/ingest-v1](contracts/ingest-v1/README.md)（OpenAPI + 跨语言测试向量，幂等矩阵与 durable ACK 语义见该 README）。

```sh
# 本地云端（wrangler miniflare，无需账号）
cd apps/cloud-ingest && npm ci && npx wrangler d1 migrations apply recording-mcp-ingest --local
npx wrangler dev --port 8787        # 另开终端保持运行

# 管理面签发配对码与 sync token（ADMIN_TOKEN 来自 .dev.vars）
curl -s -X POST localhost:8787/v1/admin/pairing-codes \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H "X-Ingest-Version: ingest-v1" \
  -d '{"owner":"default"}'
curl -s -X POST localhost:8787/v1/admin/sync-tokens \
  -H "Authorization: Bearer $ADMIN_TOKEN" -H "X-Ingest-Version: ingest-v1" \
  -d '{"owner":"default","label":"home-vps"}'

# 模拟录音上传（也是契约客户端验证器：7 种场景含断网恢复/崩溃续传/校验和冲突/缺口）
bin/record-sim --server http://127.0.0.1:8787 --pair-code <PAIRING_CODE> \
  --duration 60s --chunk-seconds 30 --report-json /tmp/sim.json

# 拉取入库（--asr fixture 离线确定性转写；--asr doubao 需 VOLC_API_KEY）
CF_SYNC_TOKEN=<token> bin/context-sync --db data/context-memory.db \
  --server http://127.0.0.1:8787 --sync-token-env CF_SYNC_TOKEN --asr fixture --once
```

Android 端构建与真机说明见 [docs/android.md](docs/android.md)；云端部署/备份见 [docs/cloud-deploy.md](docs/cloud-deploy.md)；端到端场景与故障注入见 [docs/end-to-end.md](docs/end-to-end.md)，一键回归：`make e2e-cloud`（本地 wrangler 全场景）。

Android Room schema v2 将历史录音绑定到原配对目标。重新配对后，旧目标或归属未知的录音暂停上传及云端操作，文件保留且可导出；未配对时创建的录音也不会自动归入后续配对。迁移条件见[配对与凭据](docs/android.md#配对与凭据)。

## 转写工具链（ASR 配套）

围绕 `asr-ingest` 的三个离线辅助工具（Python 3 标准库 + ffmpeg/ffprobe；key 走环境变量或
`--key`，不落盘）：

| 工具 | 用途 |
| --- | --- |
| `scripts/lite-transcribe.py` | ASR plan 配额不可用时的兜底转写：`doubao-seed-2.1-lite` 多模态逐字转写，静音对齐分块、VAD 跳过无人声块、逐块质检与块首补转、断点续跑，输出带 `[mm:ss]` 标记的逐字稿（[docs/lite-transcribe.md](docs/lite-transcribe.md)） |
| `scripts/asr-repair.py` | 定向修复：库内 ASR 与 lite 稿按时间分桶比对，最差分歧跨度出提案（`repairs.md`）；仅对空/`(听不清)` 密集的 turn 受控落库，原文留档可回溯（[docs/asr-repair.md](docs/asr-repair.md)） |
| `scripts/asr-health.sh` | `asr-ingest` 批量失败时的三层判别（DNS / TLS / 会话探针），区分网络故障与服务端配额拒绝，`--wait` 轮询恢复后可接续补跑（[docs/asr-health.md](docs/asr-health.md)） |

典型补录流程：`asr-health.sh` 确认配额状态 → 可用则 `asr-ingest` 正常入库；不可用则
`lite-transcribe.py` 出逐字稿，恢复后再 `asr-ingest` 补库、`asr-repair.py` 做质量对齐。

本地模型与 GPU 工具：

| 工具 | 用途 |
| --- | --- |
| `scripts/local-gpu-up.sh` | 预检、探针、启动/健康检查/多轮启停、降级与显存诊断；支持 `--with-embedding` |
| `scripts/local-asr.py` | 离线 ASR runner：`--probe`、`--stream`、`--skip`、加载/窗口超时；环境白名单不继承 API key |
| `scripts/local-embed.py` | OpenAI 兼容本地 embedding 服务（Qwen3-Embedding，query 指令、健康检查、模型 SHA-256 校验、GPU 锁） |
| `scripts/fetch-local-models.sh` | 按 `scripts/model-revisions.json` 下载并校验钉住模型快照 |
| `bin/context-audio enqueue` | 显式排队已配置的 VAD、声音标签、说话人分段或声纹分析，由 worker 执行。 [处理链路](docs/processing.md) |
| `scripts/long-audio-reliability.py` | 长录音 T1–T10 验证：合成故障注入、真实录音指标、覆盖/重复/断点续跑 |

## 核心概念

- **转写修订（transcript revision）**：同一片段的 ASR 结果按 `transcript_revision` 版本化，`supersedes_revision` 声明取代关系；旧修订保留为审计历史。
- **stale**：被取代修订派生的笔记/轮次标记为失效，不再出现在任何当前检索中。
- **证据（evidence）**：每条派生记忆都引用其来源轮次；证据永远是当前状态的。
- **记忆候选（memory candidate）**：extract 阶段生成的结构化记忆提案，publish 校验后成为会话注释。
- **已确认关联（confirmed link）**：人工复核通过的话题关联；它是复核裁决而非来源事实，可作为检索的排序分支。
- **说话人投影（speaker projection）**：人工确认的 speaker binding 按（录音，转录修订）解析为 person id。
- **ambient turn**：语音助手指令、广播、自助点餐提示等环境音，默认与对话内容隔离，仅在显式参数下可见。
- **混合检索（hybrid retrieval）**：字面子串、向量相似、导航与已确认链接参与候选组装，默认按固定权重 raw 融合，逐条携带 `retrieval_sources`；显式 v2/RRF 仅融合字面与语义直接排名，导航/关联扩展仍按既有规则处理。日常 Web 可单独配置为默认 v2/RRF。
- **上下文投影（context projection）**：读取时从当前证据推导 person/topic/commitment/preference/event 对象，带状态与冲突。intention/request/constraint 派生的对象一律为 `proposed`/`unconfirmed`——没有自动确认路径，消费方不得把 proposed 对象当作已确认事实。

## MCP 工具

| 家族 | 工具 | 用途 |
| --- | --- | --- |
| 记忆写入（5） | `ingest_transcript`、`apply_annotations`、`review_memory_link`、`propose_speaker_binding`、`review_speaker_binding` | 摄入转写、应用注释修订、复核关联与说话人绑定 |
| 检索与读取（18） | `search_memory`、`query_context`、`get_conversation_context`、`get_context_item`、`list_conversations`、`list_topics`、`get_evidence_context`、`get_processing_status`、`get_annotation_history`、`build_context`、`get_current_context`、`list_memory_links`、`get_speaker_projection`、`list_speaker_bindings`、`list_highlights`、`build_context_brief`、`get_decision_trail`、`list_consolidations` | 字面/混合检索、上下文包、当前上下文投影、历史、状态、决策轨迹与跨会话归纳只读列表 |
| 事件原型（8） | `search_events`、`get_timeline`、`get_commitments`、`get_conversation_events`、`get_person_context`、`get_current_state`、`ingest_events`、`record_feedback` | 由同一 MCP 服务注册。Profile 模式使用独立的 `plane/events.db` |

记忆家族共 23 个工具（18 只读 + 5 写入）；事件原型工具由同一二进制提供。`get_decision_trail` 只读，返回 `schema_version: "decision-trail-v1"`：确认只来自人工 review，`confidence` 不代表真实性，`valid_from` 未知时不推断，来源失效或已遗忘的内容不返回。`list_consolidations` 只读：省略 `registration_id` 返回无正文注册列表，指定 ID 返回现场复核后的单条 View，来源变化时不返回旧正文。精确字段以 [docs/contract.md](docs/contract.md) 与 [docs/context-layer-runtime.md](docs/context-layer-runtime.md) 为准。

legacy 模式下，Web 与 MCP 对同一个 `--db` 统一使用 `<db>.events.db`。升级前停止旧进程并完整备份记忆库与旧事件 sidecar；首次启动按既有遗忘和抑制屏障过滤后原子合并，冲突时回滚，不写完成标记。不要混用仍写旧事件表的二进制。Profile 模式继续使用自身的 `plane/events.db`，事件读写与投影限定在该 Profile。详见[旧库迁入与事件库升级](docs/local-v2.md)。

## 安全与信任语义

- 生成的记忆可能出错：自动注释未经人工复核，消费方应自行核对证据。
- 已确认关联是复核裁决，不是来源事实；stale 的关联不再参与当前检索。
- 原始证据始终是权威：任何派生对象都能回溯到转录轮次。
- 失效历史保留用于审计，不参与当前结果。
- ambient 音频默认隔离，只在显式参数下可见。
- 语义索引绝不会复活 stale 行：查询路径与字面路径使用同一套当前状态过滤。

## 许可证

本项目以 [GNU AGPL-3.0](LICENSE) 发布（SPDX: `AGPL-3.0-only`）。该协议允许商用；按 §13 网络条款，任何人通过网络（如 SaaS/MCP 服务）使用本软件的修改版本，必须向其使用者提供对应的完整源码。依赖均为宽松协议（BSD-3 / BSD-2），与 AGPL 无冲突。
