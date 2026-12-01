# 处理链路现状

本文描述当前已实现的处理链路：接收统一 ASR 结果、原子入队处理任务、Worker 领取并在租约保护下执行、决策判断的持久记录、候选记忆的生成校验与会话级发布，以及分析覆盖记录。对应[开发执行计划](development-plan.md)中的 A（存储与任务）、B（决策服务与执行器）与 C（候选记忆与会话级发布）切片；D 切片的基础检索工具（`list_conversations` / `get_evidence_context` / `search_memory`）已落地，文末有对照表。事实以代码为准，主要入口是 `internal/memory/ingestion.go`、`internal/memory/retrieval.go`、`internal/process`、`internal/worker`、`internal/pipeline`、`internal/generate`、`internal/decision` 与 `cmd/context-worker`；可选音频分析（见下文独立小节）的主要入口是 `internal/audioanalysis`、`internal/ingest/audio.go` 与 `cmd/context-audio`。

决策判断仍处于 **shadow 模式**：Worker 对每个分析窗口调用 Decision 引擎并把问题和回答完整写入 `decision_runs` / `decision_answers`，但不依据判断结果修改注释，也不跳过任何基线提炼。C 切片在此基础上新增了一条独立于判断结果的自动链路：每个窗口在决策记录之后由生成器产出候选记忆，经证据校验后写入 `memory_candidates`，再由独立的 publish 任务合并进会话注释（标注为未经人工复核）。既有的 `apply_annotations` 显式提交路径不受影响。

Web 录音页用 `GET /api/capabilities` 的 `import` 字段判断能否接收上传：`available` 只表示 Web 已配置转写器和解码器；不可用时返回 `reason` 与 `action`。这项只读检查不加载模型、不访问外部服务，也不要求 worker 在线。worker 转写报告仍在 `asr` / `worker` 字段中，允许上传不代表文件已通过格式、容量或解码验证。`/settings#transcription` 提供部署指引和重新检查；浏览器不保存密钥或执行部署命令。

详情页处理摘要优先显示失败、完成和运行中的阶段，再显示部分转写、已完成转写及排队状态。关闭生成器单独提示“未开启AI归纳”，不表示转写链路失败；已有原话仍可浏览、搜索和回听。

## 处理链路

```text
供应商响应 → Adapter → asr-input/0.1
  → IngestTranscript（单事务）：
      turns / attachment_turns / source_attachments 入库
      + process.EnqueueTx 创建 extract 任务
  → context-worker（process.Claim 领取，随机租约令牌）
  → pipeline.ExtractHandler：
      LoadConversationTurns → BuildWindows → RenderState
      → decision.Engine.Evaluate → RecordDecisionRun
      → generator.Generate（每个窗口一次）→ 候选校验
      → InsertCandidates → process.Enqueue 创建 publish 任务
      → RecordCoverage（窗口成功完成后）
  → decision_runs / decision_answers 落库（shadow，不据此发布）
  → memory_candidates 落库（validated / rejected）
  → context-worker 领取 publish 任务 → pipeline.PublishHandler：
      ListCandidates(validated) → CurrentAnnotations → 合并
      → ApplyAnnotations → publication_runs（committed / conflict）
      → process.Enqueue 创建 curate 任务（仅 committed 版本）
  → context-worker 领取 curate 任务 → pipeline.CurateHandler：
      BuildCuratorInput（封闭候选输入，单一读取事务 + 语义补召回）
      → 运行 --curator-command（内置 scripts/curator.py 读取 $CONTEXT_CURATE_INPUT，
        或外部 MCP agent 只读调查，把提议写入 $CONTEXT_PROPOSALS）
      → DecodeProposalFile → 单一事务内复核来源快照与证据 → InsertLinks（status=proposed）
      → process.CompleteTx 完成租约
```

- **接收与入队原子**：`IngestTranscript` 在同一数据库事务内写入原话、来源附件并调用 `process.EnqueueTx`，来源保存和任务创建不会半途分离。重复导入相同分片时，附件和任务都幂等（`INSERT OR IGNORE`），返回已存在的任务 ID，不会产生重复业务任务。
- **任务标识**：任务 ID 为 `"job:" + sha256(幂等键)`；extract 幂等键由附件 ID 与处理器版本派生；附件 ID 作为任务的 `input_snapshot_id` 单独保存，payload 携带 `conversation_id`、`recording_id`、`segment_id` 与 `turn_ids`。
- **任务协议所有权**：`internal/jobproto` 集中阶段常量、extract / publish / curate / embed payload 与 `ExtractProcessorVersion`，生产者和执行器引用同一份定义，既有 JSON、幂等键和 `extract-v1` 值保持。`internal/process` 只处理队列状态；会话归属和当前来源重试检查由 `memory.Store.RetryFailedForConversation` 提供，并通过通用 guard 在重新排队的同一事务内执行。
- **分析范围与覆盖记录**：payload 的 `turn_ids` 是本次分片实际入库的原话 ID（空白文本轮次不入库也不入列表）。`pipeline.ExtractHandler` 优先按 `turn_ids` 加载轮次并按确定性顺序切块，形成 per-segment 分析窗口；payload 未携带 `turn_ids` 的旧任务则回退为整会话分析。每个窗口在**成功完成**决策记录、候选生成校验入库与发布入队之后（未配置生成器时则在决策记录之后）调用 `pipeline.RecordCoverage` 把窗口内每个轮次写入 `analysis_coverage`：一行记录 (会话, 轮次, 处理器版本) 已被分析，`run_id` 记录对应的决策 run；`INSERT OR IGNORE` 使重复记录幂等，空列表为 no-op。生成或入库失败时不记录覆盖，任务按可重试错误交回队列，重试时这些轮次仍是未覆盖状态。`pipeline.UncoveredTurnIDs` 可按处理器版本列出尚未覆盖的轮次（顺序与 `LoadConversationTurns` 一致），`pipeline.ListCoverage` 按会话读取覆盖记录。
- **执行器**：`internal/worker` 不含业务逻辑，只负责领取、续租和收尾；`worker.Executor` 接口返回结果引用。执行器失败会作为可重试错误交回队列，直到尝试次数耗尽。
- **能力上报**：`internal/workerstatus` 拥有心跳字段、读写和在线阶段查询；`internal/process` 不再包含 ASR、GPU、embedding 或归纳能力类型。音频恢复和事务内 live claimer 检查仍使用 30 秒窗口，健康检查保留 90 秒阈值。
- **终态信号**：`execution_finished` 仅表示执行器返回，`job_committed` 表示队列终态事务已提交；提交失败记录 `finalization_failed` 并向启动器返回错误。续租异常记录 `lease_renewal_failed`，租约丢失记录 `lease_lost`。这些日志只含任务、阶段、attempt、worker 和错误类型，不包含执行结果正文。关停后的收尾使用独立的 10 秒期限。
- **解码期限**：后台导入的 ffprobe 最长 2 分钟，ffmpeg 转 PCM 最长 2 小时；更短的父 context 优先。取消或超时后最多等待管道收尾 2 秒，未完成的临时 PCM 不会发布。健康检查表示进程/数据库活性，不表示业务进展。
- **候选生成**：每个窗口在决策记录后调用 `generate.Generator.Generate(ctx, state, windowTurnIDs)`，返回候选草稿与模型名。候选与证据校验结果在同一窗口内入库，extract 任务的 resultRef 形如 `decision-run:<runID>+candidates:<validatedCount>`；未配置生成器时跳过生成，resultRef 保持 `decision-run:<runID>`。

## 候选记忆与会话级发布（C 切片）

### 生成器（internal/generate）

生成器实现 `Generator` 接口：输入渲染后的窗口状态与证据轮次 ID 列表，输出 `Draft`（`Kind`、`Summary`、`TopicTitle`、`EvidenceTurnIDs`、`InterpretationNote`）列表与模型名。两个实现：

- **Synthetic**：确定性合成生成器，由状态哈希派生 0–2 条候选草稿，不依赖外部服务。
- **OpenAICompat**：调用 OpenAI 兼容的 chat 端点，`POST {model, messages:[system,user], temperature?}`（`temperature` 为指针：未配置时整个键从请求体省略，兼容不支持该参数的端点；`--generator-temperature` ≥0 时下发）；提示词要求返回严格 JSON `{"candidates":[{"kind","summary","topic","evidence_turn_ids","interpretation_note"}]}`，解析容忍 ```json 代码围栏；非 2xx 响应或坏 JSON 都返回错误。

`context-worker` 通过 `--generator off|synthetic|openai`（默认 `off`）选择；`openai` 模式需配合 `--generator-url`（端点地址），API key 从 `--generator-key-env` 指定的环境变量读取（默认 `GENERATOR_API_KEY`），`--generator-model` 指定模型名（默认 `glm-5.3-flash`），`--generator-temperature` 配置采样温度（负数 = 请求体省略该字段，兼容不支持该参数的端点）。`off`（默认）= 诚实降级：extract 只记录覆盖、不产候选、不入队 publish，进入"仅原话可检索"模式（原话由摄入时的 embed 任务 + 字面检索保证可查）。`synthetic` 生成占位候选，仅限演示/测试：必须显式传 `--allow-synthetic`，否则 worker 启动即报错。

生成器及 Decision adapter 的运行错误保留本地错误分类、HTTP 状态和读取字节数，生成器可附带格式受限的 request ID；不回显服务端错误正文或非法候选内容。Decision 调用在未指定有限客户端总超时时使用 45 秒总期限，并保留更短的父 deadline。原话与模型审计表的既有存储边界不因错误脱敏而改变。

本机统一走 **Agent Plan** 地址 `https://ark.cn-beijing.volces.com/api/plan/v3/chat/completions`（key 放 `VOLC_API_KEY`；`glm-5.3-flash`、`deepseek-v4.1-flash` 实测可用，`doubao-seed-2.0-mini` 亦可用但偶发超时）。不要用 `https://ark.cn-beijing.volces.com/api/v3`——那是按量计费入口；plan/coding 是订阅制路由。

### 候选校验与入库（internal/pipeline）

每个窗口生成后立即校验，规则：

- `kind` 必须在允许枚举内；
- `summary` 非空且不超过 1000 个 rune；
- `evidence_turn_ids` 非空，且全部属于当前窗口的轮次。

违规候选不会被丢弃，而是以 `status=rejected` 连同 `rejection_reason` 入库，便于后续审计生成质量。允许的 kind 枚举为 `observation / suggestion / request / constraint / intention`。`InsertCandidates` 的候选 ID 是内容确定性的 `"cand:" + hex(sha256(conversationID|kind|summary|evidenceJSON))[:32]`，不含 run/attempt，配合 `INSERT OR IGNORE`：同一会话内相同内容的候选无论来自哪次 run 或重试都映射到同一行，重放不会产生重复行；`run_id` / `job_id` 仅作为来源列，重复候选保留首个生产者的值。`ListCandidates(conversationID, status)` 按会话（可选按状态）读取候选，`status` 为空表示全部。校验完成后 extract 任务调用 `process.Enqueue`（事务包装 `EnqueueTx`）创建 publish 任务：`Spec{Stage: "publish", InputSnapshotID: conversationID, IdempotencyKey: "publish|<conversationID>|<setHash>", Payload: {"conversation_id": …}, MaxAttempts: 5}`，其中 `setHash` 是 `hex(sha256(该会话当前全部 validated 候选 ID 排序后以 | 连接))[:16]`，无 validated 候选时为 `none`；幂等键由候选集合派生，重试或重复窗口在候选集合不变时不会产生新的 publish 任务。

### 发布器（pipeline.PublishHandler）

`PublishHandler{DB, Store}` 实现 `worker.Executor`，`context-worker` 的 pipeline 执行器按任务 stage 分发：extract → `ExtractHandler`，publish → `PublishHandler`，curate → `CurateHandler`。发布任务从共享 payload 读取 `conversation_id` 后执行：

1. `ListCandidates` 读取该会话全部 `validated` 候选；没有候选时直接返回 `"publish:noop"`。
2. 通过 `memory.Store.CurrentAnnotations` 读取当前注释（`conversations.annotations_json` + `annotation_version`；为空时得到零值注释和空版本）。
3. 合并候选：保留已有 Topics、Notes、TurnTopics；新 topic ID 为 `"topic:auto:" + hex(sha256(title))[:16]`，新 note ID 为 `"note:auto:" + hex(sha256(candidateID))[:16]`，note 的 kind、topic、summary、证据轮次来自候选；已存在的 ID 跳过——因此重复合并是幂等的。
4. 合并结果的 `AnnotationVersion` 设为 `"auto-" + hex(sha256(candidateIDs 以 | 连接))[:12]`，`AnnotationBasis` 设为 `自动分析；未经人工复核`；合并结果没有标题时取 `conversations.title`。
5. 以当前版本为期望版本调用 `ApplyAnnotations`：成功则写一条 `publication_runs`（`committed`）并返回 `publish:<version>`；版本冲突通过 `errors.As` 识别 `*memory.AnnotationConflictError`，先写 `conflict` 记录，再交回队列按可重试处理；其他应用失败先写 `failed` 记录再返回错误，不依赖错误文案分类。

失败与冲突都会记入 `publication_runs`：冲突行保留当时读取的期望版本，下次尝试会重新读取最新注释再合并；由于候选 ID 与 note ID 都确定性派生，重试不会注入重复内容。发布任务的默认 `max_attempts=5`，退避语义与 extract 任务一致。提交成功后还会入队 curate 任务（见下节）；重放同一次发布不会重复入队。

### 策展触发器（pipeline.CurateHandler）

每次 publish 提交后自动入队一个 curate 任务，幂等键为 `curate|<conversation_id>|<annotation_version>`，payload 携带 `conversation_id` 与 `annotation_version`，`max_attempts=3`。`publish:noop`（没有 validated 候选）与冲突/失败路径不入队，因此 curator 只在会话注释真正变化后运行。

`CurateHandler{DB, DBPath, Command, Timeout, Model}` 执行一次策展；关联解码、校验、事务内写入和人工复核由 `internal/memorylink` 拥有，pipeline 仅协调处理阶段：

1. payload 缺少 `conversation_id` 或 `annotation_version`、或版本带前后空白时任务直接报错——publish 入队的 payload 总是携带 `auto-<hash>` 版本，这类值只能来自手工构造的坏任务。
2. `Command` 为空时任务以 `curate:<version>+skipped:no-command` 成功结束，不写任何记录、不读数据库——未配置策展的部署不会陷入重试风暴，任务记录本身说明原因。
3. 新鲜度检查（在 no-command 之后、运行 curator 之前）：读取 `conversations.annotation_version` 与 payload 版本逐字节比对。版本不一致说明该任务对应的注释已被后续提交取代（新的 publish 或手工 `apply_annotations` 都会改版本），任务以 `curate:<version>+skipped:superseded` 成功结束——不运行 curator、不写任何链接；会话不存在则报错。curator 运行结束后、写入前会再查一次版本，运行期间被取代同样以 `+skipped:superseded` 收尾、不写入。陈旧任务按成功收尾（而非报错）是为了不被 `max_attempts=3` 反复重试后标成 `failed`。
4. 否则在私有临时目录里构建候选输入并运行命令。输入由 `pipeline.BuildCuratorInput`（`internal/pipeline/curator_input.go`）构建：版本 `curator-input-v1`，只含**已发布 current notes**——note 非 stale、摘要非空且全部证据满足 `memory.CurrentSpeechTurnPredicate` 才合格，任一失效/ambient/缺失证据则整条 note 排除；未发布 candidate 不进入策展。目标证据最多 200 行、其它会话证据最多 120 行，每条最多 100 个真实 turn ID、摘要最多 1000 rune，整份 payload 上限 2 MiB（超出整次报错，不静默裁剪）。配置了真实 embedding provider（非 `hash`/`off`）时按目标 topic 标题做有限语义补召回（最多 8 次 query），状态记入 `semantic_status`（`not_configured` / `index_empty` / `unavailable` / 正常）；来源指纹（notes 版本、turn 内容哈希、topic 归属）在构建后复核，来源变化返回 `curator input sources changed`，不运行外部命令。构建/写入失败直接使 job 失败，不降级到没有指纹校验的执行。输入文件以 0600 写入临时目录并注入 `CONTEXT_CURATE_INPUT`；原有四个环境变量保留供外部 MCP 命令使用。

   两条内置/外部策展命令的差异（完整契约见 [associations.md](associations.md) 的“自动触发”）：

   - **内置 `scripts/curator.py`**：不读数据库、不做 MCP 调查。它必须读取并校验 `CONTEXT_CURATE_INPUT`（版本、目标会话与注释版本），只对输入 shortlist 提议：两端必须来自输入、至少一端属于目标、每条提议的证据必须是实际发送证据的子集且两端各有引用；有向关系（`follow_up`/`update`）要求两端话题的提及时间已知且可比较。非法引用、NaN confidence 等使命令非零退出，不剪引用或钳制数字后保存；合法空输入写空 proposals 且零模型调用。管理员经环境变量配置模型端点（不读取 payload URL）。
   - **外部 MCP 命令**（如 `scripts/run-curator.sh`）：沿用原有 agent 会话式调查，读 `CONTEXT_DB` 把 MCP 客户端指向同一个库，只读调查后把提议写入 `CONTEXT_PROPOSALS`。handler 不要求外部命令遵守本次 shortlist，但提交时的复核规则相同。

5. 命令失败、超时（`--curator-timeout`，默认 15 分钟）、没有写出提议文件或 JSON 非法，都作为可重试错误交回队列；输入文件缺失、无效 UTF-8/JSON 或超限同样非零退出。Unix 上命令在独立进程组运行，超时或父上下文取消时终止整组；输出管道等待也有上限，避免后代进程持有管道使 handler 挂起。
6. 读到提议后在一个提交事务内完成：复核 manifest 未变、两端 topic 仍存在、每条证据 turn 满足 `memory.CurrentSpeechTurnPredicate` **且非 ambient**，然后在同一事务内写 proposed links 并 `process.CompleteTx`。任一复核失败以 `curate:<version>+skipped:source-changed` 成功结束，不写任何链接。结果引用形如 `curate:<version>+proposals:<通过数>+rejected:<被拒数>+written:<实际写入行数>`；`written` 只统计新建或刷新的行，重放同一提议为 0，被拒绝过的行保持原判不动。公共 `context-associate` 的 `ValidateTopicLinks` CLI 契约保持原样（见 [associations.md](associations.md)），handler 内新增的 ambient 检查不影响它。

人工复核仍由 MCP 工具 `list_memory_links` / `review_memory_link` 执行（见 [associations.md](associations.md)），自动触发只负责产出 `status=proposed` 的建议。

## 表结构摘要

迁移集中在 `internal/migrations`（当前版本 28）。v1–v27 覆盖原话、队列、决策、候选、语义索引、云同步、遗忘、退休、心跳、音频分析、归纳与说话人映射；v28 为 `worker_heartbeats` / `processing_retry_requests` 增加退休写入围栏，清理已退役库的运行时残留并增加 embedding provider/model/dims 索引。时间列为 unix 毫秒 INTEGER。

### processing_jobs（迁移 v2 processing-queue）

| 列 | 说明 |
| --- | --- |
| `id` | 主键，`job:<hash>` |
| `stage` | 阶段名：`extract`、`publish`、`curate`、`embed`、`consolidate`、`audio_<capability>`（及 `ingest`/`asr` 等摄入阶段） |
| `input_snapshot_id` | 不可变输入快照（附件）ID |
| `idempotency_key` | 唯一；幂等键决定任务 ID |
| `status` | `queued / running / succeeded / retry_wait / failed / cancelled`（`cancelled` 有实际写入路径：依赖冲突、跨会话归纳注册删除、来源遗忘与归纳失效会取消未完成任务并清空其 payload/租约） |
| `priority`、`payload_json` | 领取排序按 `priority DESC, available_at ASC, created_at ASC` |
| `max_attempts` / `attempt_count` | 默认 3 次 |
| `available_at` | 下次可领取时间（重试退避在此之后） |
| `lease_token` / `lease_expires_at` / `worker_id` | 当前租约；未持有时为 NULL |

### processing_attempts（迁移 v2）

每次执行一行：`id`（`attempt:<hash>`，`(job_id, attempt)` 唯一）、`worker_id`、`lease_token`、`processor_version`、`started_at`、`finished_at`、`outcome`（`running / succeeded / retryable_error / fatal_error / lease_lost / cancelled`）、`error_json`、`result_ref`、`usage_json`。领取消耗一次 `attempt_count`。

### decision_runs / decision_answers（迁移 v3 decision-log）

| 表 | 列 |
| --- | --- |
| `decision_runs` | `id`（主键）、`job_id`（可空）、`attempt`、`input_snapshot_id`、`input_hash`、`model`、`weights_version`、`endpoint`、`questions_json`、`usage_json`、`created_at` |
| `decision_answers` | `run_id`、`question_id`、`question_type`、`answer_json`、`distribution_json`，主键 `(run_id, question_id)` |

`RecordDecisionRun` 的 run ID 是确定性的 `"run:" + sha256(job_id|attempt|input_hash)[:32]`：run 行 `INSERT OR IGNORE`，回答行 `INSERT OR REPLACE`，因此同一 (job, attempt, input) 重放保留首次 run 并以最新回答覆盖，run 与回答在同一事务写入。

### memory_candidates / publication_runs（迁移 v4 memory-candidates）

`memory_candidates` 一行一个候选草稿，校验失败的候选同样入库：

| 列 | 说明 |
| --- | --- |
| `id` | 主键，`cand:<hash>`，由会话、kind、summary 与证据列表确定性派生（不含 run/attempt）；相同内容跨 run 映射到同一行，重复候选 `INSERT OR IGNORE` |
| `conversation_id` | 所属会话 |
| `run_id` / `job_id` | 产出候选的 decision run 与 extract 任务，可为空；重复候选保留首个生产者的值 |
| `kind` | 候选类型，允许枚举之外走 rejected |
| `summary` / `topic_title` | 候选摘要与主题标题 |
| `evidence_turn_ids_json` | 证据轮次 ID 列表 |
| `interpretation_note` | 生成器的解读说明 |
| `status` | `validated / rejected` |
| `rejection_reason` | 校验失败原因，通过校验为空 |
| `generator_model` | 产出候选的生成器模型名 |
| `created_at` | unix 毫秒 |

索引 `memory_candidates_conv` 覆盖 `(conversation_id, status)`，对应 `ListCandidates` 的读取模式。

`publication_runs` 一行一次发布尝试的终态记录：

| 列 | 说明 |
| --- | --- |
| `id` | 主键，`pub:<hash>`，由会话、期望版本、候选集合与状态确定性派生；同一 run 重试会替换旧行（`INSERT OR REPLACE`），更新其终态 |
| `conversation_id` | 发布目标会话 |
| `expected_version` | 提交时读到的注释版本 |
| `committed_version` | 实际写入的新版本；`conflict` / `failed` 时为空 |
| `candidate_ids_json` | 本次合并的候选 ID 列表 |
| `status` | `committed / conflict / failed`：`conflict` 为注释版本冲突，`failed` 为其他应用失败 |
| `error` | 冲突或失败详情 |
| `created_at` | unix 毫秒 |

### analysis_coverage（迁移 v5 analysis-coverage）

分析覆盖账本：一行记录某个处理器版本已经分析过某条原话，供查询覆盖情况并避免未来增量重分析时重复处理。

| 列 | 说明 |
| --- | --- |
| `conversation_id` / `turn_id` | 所属会话与被覆盖的原话 |
| `processor_version` | 完成分析的处理器版本；覆盖按版本隔离，不同版本互不掩盖 |
| `run_id` | 对应的 decision run ID，可为空字符串 |
| `covered_at` | unix 毫秒 |

主键 `(conversation_id, turn_id, processor_version)` 配合 `INSERT OR IGNORE`：同一会话的同一轮次在同一处理器版本下重复记录时保留首行，重放不会产生重复行。`pipeline.RecordCoverage` 每个窗口一次写入，`pipeline.UncoveredTurnIDs`（LEFT JOIN 反查）与 `pipeline.ListCoverage` 提供读取。

### annotation_history / derived_artifacts / derived_artifact_sources（迁移 v7–v8）

`annotation_history` 记录被替换的注释快照（主键 `(conversation_id, annotation_version)`），由 `ApplyAnnotations` 在每次完整替换前归档；v7 之前该表由旧版本在运行时惰性创建，迁移用 `CREATE TABLE IF NOT EXISTS` 接管，两者兼容。

失效传播账本：

| 表 | 列 |
| --- | --- |
| `derived_artifacts` | `kind`（`note` / `candidate`）、`artifact_id`、`conversation_id`、`stale`、`stale_reason`、`stale_at`；主键 `(kind, artifact_id)` |
| `derived_artifact_sources` | `kind`、`artifact_id`、`attachment_id`；把派生记录连接到构建它的转录附件，主键三者联合 |

写入路径直接落账（候选入库与 `ApplyAnnotations` 都会重建自己的行），转录修订替换时 `markStaleForAttachment` 把旧附件的派生记录一次性标记为 stale；`Store.InvalidateDerivedArtifacts` 是对外的幂等失效入口，`WHERE stale=0` 使重复调用不产生额外变化。当前检索默认排除 stale 笔记与来自非活动附件的原话，`include_stale` 是显式审计开关；发布器在合并候选时同样跳过 stale 候选，stale 内容从不出现在新版本哈希中。v8 迁移的 backfill 为存量笔记与候选推导同样的初始状态。

### 修订失效后的 current projection 语义

transcript 被 supersede 后,系统对“历史”与“当前”做如下划分:

- **A. 历史 taxonomy / 审计**:`topics`、`topic_conversations`、`turn_topics` 行、`annotation_history` 快照、旧 `source_attachments`/`turns` 行都保留不删。`list_topics` 与 `get_annotation_history` 是审计视图,会如实显示这些历史映射。
- **B. current source-derived projection**:所有 current-state 检索与统计(`query_context` / `get_context_item` / `search_memory` / `list_conversations` / `get_processing_status` / `build_context`)只统计 active revision 的原话与未标记 stale 的派生记忆;`include_stale` 是显式审计开关。话题成员判定只认 current 轮次(`CurrentTurnPredicate`),因此一个只剩 superseded 成员的 stale 话题映射不会把 current 检索绕回历史内容。

### 环境音分离（migration v11：`turn_classes`）

转写轮次按内容分为真人对话与环境音（语音助手指令、交通/商超广播、歌词、媒体播放）。分类是内容寻址的确定性判定：`internal/turnclass` 的规则在 ingest 时对命中轮次立即落 `turn_classes`（method=rule）；规则无法判定的轮次（歌词、有声剧等）由 `bin/turnclass-refill` 批量交模型判定（method=model），缺失分类行始终表示"未判定"而非环境音。语义派生只看对话内容：extract 窗口排除环境音轮次（但为其记录 analysis 覆盖，状态视图不误报缺口）；读面分离覆盖 `search_memory`、`query_context`、`get_conversation_context` 与 `build_context`（后三者经 `Store.Query` 自动继承），默认不混入环境音、`include_ambient=true` 显式纳入并带 `ambient` 标记（笔记按其首要证据轮次归类），`get_processing_status` 把环境音计入独立 `ambient_turns` 桶而不算未归类缺口。`get_evidence_context` 是唯一的全量审计例外：按 turn_id 展开原话证据时保留环境音，供核对转写事实。环境音保留可查可审计，只是不进业务语义层。

剩余工作(TODO):话题 taxonomy 本身尚未做 revision-aware 重建——publish 替换注释时 `topic_conversations` 的成员关系会保留历史痕迹,`list_topics` 仍会列出只有 stale 成员的话题。这不影响 current 内容隔离(成员查询已按 current 轮次过滤),完整方案需要在注释替换时重建话题成员或为 topic 建立 derived 状态。

### speaker_bindings / speaker_binding_events（迁移 v9 speaker-binding）

局部分说话人标签到真实人物的绑定契约（本实现不含声学识别，只存人工/模型确认的绑定）：`speaker_bindings` 以 `(recording_id, speaker_scoped_id)` 为标签作用域、`transcript_revision` 为修订作用域——同一个 diarization 标签在不同转写修订间可能被复用，身份绝不跨修订继承。状态 `proposed / confirmed / rejected / revoked`，`version` 是行在标签组内的稳定序号（复核不改写）；`speaker_binding_events` 每次动作追加一行（`propose` / `confirm` / `reject` / `revoke`，actor 与备注）。`Store.SpeakerProjection(recordingID, transcriptRevision)` 只返回该修订下 `confirmed` 的行，撤销立即生效；未确认身份仍是未知。生命周期策略（文档化并有测试）：proposed 行是可刷新草稿；confirmed 同修订重放幂等；其他终态行（不同修订的 confirmed、rejected、revoked）是不可变历史，新提议创建下一个版本行，因此撤销后可基于新证据重新提议，被拒绝也不阻塞未来的新主张。同一标签在另一录音中不受影响。

MCP 面已暴露（`context-memory`）：写入 `propose_speaker_binding` / `review_speaker_binding`，只读 `get_speaker_projection` / `list_speaker_bindings`；current 检索返回的原话条目带 `speaker_person_id`（confirmed 投影解析结果，`turns.speaker_entity_id` 始终保持 NULL——身份永远是投影，不是行内实名）。

#### diarization 说话人投影（migration v27：`speaker_turn_map`）

Community-1 diarization 产出 run-local 匿名标签（`SPEAKER_00` 等），转写里并不存在。`speaker_turn_map` 把它们接进 turn 读取：每个可保守归属的 `(run, turn)` 一行，标签格式 `diar:<run_id>:<SPEAKER_xx>`——run id 在标签内，因此重跑（新 generation → 新 run id）永不继承已确认身份。写入只有两个事务入口：diarization run 提交成功时（audioanalysis `Commit`，与 events/head 原子）与 `IngestTranscript`（修订替换/纠错后按当前 revision 的 turns 重放；immutable asrinput 快照不动）。映射规则保守（`memory.AssignDiarizationSpeakers`）：turn 无可用时间、已带 ASR speaker 标签（转写自身声明优先，绝不生成 map 行）、相交 diarization 段含 `source_kind=ambiguous`、相交 label 不止一个、或唯一 label 的并集覆盖不足 turn 时长 50%——一律不写行（unknown），绝不拆分 turn。

读侧统一走共享 guard（`speaker_turn_map` 行所属 run 必须仍是该 recording 的 current/active/succeeded diarization run）：`Query`（含 speaker 过滤 `OR stm.speaker_scoped_id=?`）、`GetItem`、`GetCurrentTurns`、evidence 窗口、`searchTurns` 命中与 identity 解析（`speaker_person_id`）取 `COALESCE(turn 标签, map 标签)`；propose/confirm 的证据与 binding 校验（app `requireActiveSpeakerEvidence`/`requireActiveBinding`）与 brief person 选择同样接受 map 标签。新 generation 入队即清空该 recording 的投影并失效旧 run——旧标签与身份在排队/运行/失败期间立即消失；propose/confirm 对已失效 diar 标签直接拒绝（`diarLabelCurrent`）。遗忘（recording/conversation/turn/purge）随音频分析一并删除投影行。升级回填在 v27 迁移事务内一次性完整执行（无 cap，与运行时共享 `internal/diarization` 的同一保守算法；仅针对有 current diarization run 的 recording，合法空映射不重算）；之后行缺失只能通过新 diarization run 或重新 ingest 重建。Web/MCP 无需新组件：DetailPage 的 `turn.speaker_scoped_id` 直接是 run-scoped 标签，SpeakerReviewPanel 沿用 propose/review API。

### 语义索引（migration v12：`memory_embeddings`）

混合检索的语义分支由离线索引支撑：`bin/context-embed --db ... --provider hash`（默认）或 `--provider openai` 接入 OpenAI 兼容嵌入端点，把当前非 stale 的笔记与轮次嵌入到 `memory_embeddings`（主键 `(kind, artifact_id, provider_id, model_id)`，`content_sha256` 使重复索引幂等）。当前环境音工件也会被索引——隔离不变量由查询路径执行（见 `internal/semantic` 的候选 SQL：轮次过 `CurrentTurnPredicate` + ambient 排除，笔记过 `NoteStalePredicate` + 主证据 ambient 排除），这样"语义检索绝不复活 stale/ambient"是可测试的性质。工件被删除后用 `--prune` 清理孤儿行。提供方边界在 `internal/semantic.Provider`，检索边界在 `SemanticRetriever`（空索引或未配置时优雅降级，绝不让检索失败）。

### 可选音频分析（migration v23：`audio_analysis_runs` / `audio_analysis_events` / `audio_speaker_embeddings` / `audio_analysis_heads`）

音频分析是独立于 ASR 的可选阶段，支持 `vad`（语音活动）、`tagging`（声学事件标签）、`diarization`（说话人分段）和 `speaker`（声纹分析）。分析事件保存在独立表中，声纹向量只写入 `audio_speaker_embeddings`。 [音频分析内部契约](engineering/audio-analysis-v1.md)

**配置**：`audio-analysis-config-v1` JSON，worker / web / context-memory 用 `--audio-analysis-config`、context-audio 用 `--config` 指向同一份文件，**缺省 = 音频分析整体关闭**。每能力 `enabled` / `model_id` / `model_revision` / `files[]`（本地路径 + 64 hex SHA-256，相对路径相对配置文件目录解析）/ `device`（空默认 `cpu`）/ `frontend_id`；顶层 `python`（默认 `python3`）、`runner`（默认 `scripts/audio-analysis.py`，相对配置目录解析）、`gpu_lock`（空 = 用户级默认锁路径，见 [GPU 部署](productization/gpu-deployment.md)）、`lock/load/run_timeout_seconds`（默认 600 / 300 / 7200 秒）。校验按能力隔离：缺模型或哈希不符只把该能力标 `audio_model_unavailable`，其余能力照常。

**排队**：worker / web / context-memory 加载配置后，ingest 事务在导入时自动为已启用的 vad / tagging / diarization 入队（generation 为 `ingest-<hash>`，派生自源音频、能力、模型 revision 与 config 哈希；能力不可解析时跳过，不阻塞 ASR）。依赖边由 `processing_job_dependencies` 表达：ASR 任务依赖 VAD 终态，diarization 依赖 ASR 终态（失败也算终止，ASR 失败后 diarization 仍可独立分析），等待不消耗 attempt（`TestJobDependenciesWaitWithoutAttempts`）。`speaker` 是显式操作：`bin/context-audio enqueue --recording-id ID --capabilities speaker --request-id <generation> --config <文件>`——它要求 diarization 已有期望任务并依赖其终态，失败/缺失返回 `audio_dependency_unavailable`；vad/tagging/diarization 也可用它显式重跑。同一 generation 重复入队幂等返回；同 generation 但请求体不同 → `audio_request_conflict`。入队原子写 `processing_jobs`（stage `audio_<capability>`，max_attempts 3）+ `audio_analysis_runs`（status=running）+ `audio_analysis_heads.desired_job_id`（`current_run_id` 置 NULL，旧 run 立即 invalidated）。

**执行与状态**：worker 领取 `audio_vad` / `audio_tagging` / `audio_diarization` / `audio_speaker` stage；Runner 在同一事务校验 desired head、租约令牌、forget 屏障与当前附件后写 events / active / head 并终结 job（worker 跳过通用 Complete/Fail，`TestAudioAnalysisEndToEnd`）。可重试错误保留 running 等待重试，非可重试置 run failed + active=0。未配置或模型不可用的能力，其可领取任务在 worker 启动时被 `FailUnclaimed` 以 `audio_disabled` / 对应 code 终结为 failed（`TestAudioFailUnclaimedReleasesDependents`），ASR 依赖不被挂住。推理是受管子进程：临时目录内生成 16k 单声道 PCM 窗口（`input_sha256` 校验）与请求文件，环境变量白名单（不带 API key，`HF_HUB_OFFLINE=1`），stderr 上限 4 KiB 且只允许安全错误码，结果校验 run 身份与窗口边界后才落库。device 为 cuda 的能力在整个子进程生命周期内持有 GPU 锁，空闲显存 < 1024 MiB 报 `audio_gpu_busy`。

**读投影**：`AudioAnalysisView` 挂在 `get_context_item` 的可选 `audio_analysis` 字段与 Web 会话详情 `recordings[].audio_analysis`：每能力状态 `disabled|unavailable|not_requested|queued|running|succeeded|failed|invalidated` 加原因/动作（如 disabled 提示"configure --audio-analysis-config"），另附 current run 与事件元数据（不含向量）；`succeeded` 且 events 为空是合法结果（真实无检出），与 unavailable 可区分。`GET /api/audio-analysis/events/{id}/audio` 按服务端起止输出有界 WAV，仅 current / active / 未遗忘的 run 可读；事件时间是窗口内时钟，读侧加 `run_start_ms` 换算回录音时钟。状态语义见 [音频分析内部契约](engineering/audio-analysis-v1.md#7-状态投影)。

**失效与遗忘**：新 generation 入队即把旧 run 置 invalidated，diarization 同时清空该 recording 的 `speaker_turn_map` 投影（旧标签与身份立即不可见）；成功提交在同一事务重投影。转写修订替换把 pin 到被替换附件的 speaker 映射 run 置 invalidated 并清 head（纯声学 run——`source_attachment_ids` 为空——保持有效），并在 ingest 事务内按新 revision 的 turns 重放 diarization 投影；重跑需显式新 generation，不复制旧确认；turn 级遗忘保守地使该 recording 的全部声学分析失效并清向量（投影行一并删除）；profile 退休 / purge 先删依赖再删行（含 `speaker_turn_map`）。

**证据边界**：v0.4 轮内真实模型推理（Silero / Zipformer / Community-1 / CAM++）为 NOT_RUN/BLOCKED（见 [v0.4 发布报告](engineering/context-engine-v04-release-report.md) Sprint C）；已验证的是契约、存储迁移、生命周期/遗忘/revision 失效、队列依赖与 Python 适配器协议（`go test ./internal/audioanalysis`、`scripts/test_audio_analysis.py` 68 项、`go test ./internal/gpulock`）。speaker 身份质量保持 EXPERIMENTAL，本实现只产生 `speaker_identity_proposal` 提案，不自动写确认。

### 读取时上下文投影（internal/projection）

`get_current_context` 在读取时从当前证据推导 person / topic / commitment / preference / event 对象（状态 current / superseded / unresolved，`conflicting` 保留），带证据轮次、来源与冲突对；无投影表、无 LLM、确定性输出。规则、否定线索清单与"明确不投影的内容"见 [context-projection.md](context-projection.md)。评估用 `fixtures/eval/projection.json` 与 `internal/eval` 的投影指标（`evidence_valid`、`stale_not_current`、`superseded_not_current`、`conflicting_honest`、`deterministic`）守护。

## 状态机与租约语义

```text
queued → running → succeeded
   ↑         │
   │         ├─ 可重试失败（attempt_count < max_attempts）→ retry_wait →（available_at 到期再领取）
   │         └─ 尝试耗尽或不可修复 → failed
   └─ retry_wait 到期后可再次进入 running
```

- **领取（Claim）**：单个事务内先回收过期租约——过期 running 的 attempt 记为 `lease_lost`；`attempt_count >= max_attempts` 的任务转入 `failed`，其余转回 `retry_wait`；然后按优先级选出下一个 `queued/retry_wait` 且 `available_at` 到期的任务，条件更新独占并生成新的随机租约令牌，同时写入一条 `running` attempt。丢失条件的领取返回无任务。
- **续租（Renew）与收尾（Complete/Fail）**：全部校验当前租约令牌，失去令牌的操作返回 `ErrLeaseLost` 且不会改动任务。失去租约的旧 Worker 无权提交结果。
- **心跳**：`internal/worker` 以租约的 1/3 为间隔调用 `Renew`；若续租发现租约已被抢走，会取消执行上下文并且不提交任何结果，任务由接管方继续。
- **重试退避**：`RetryBackoff(attempt) = 5s × 2^(attempt-1)`，上限 60 秒，写入 `available_at`。
- **失败分类**：当前 Worker 把执行器返回的所有错误按可重试处理，错误详情记入 attempt 的 `error_json`；尝试耗尽后任务转为 `failed`。即使进程被关闭信号打断，收尾也会记录已完成或已失败的一次尝试，而不是等租约自然过期。

## 命令示例

```sh
make build

# 接收：适配器输出统一格式，导入原子入库并入队 extract 任务
./bin/adapter-doubao --input ./examples/asr/doubao-final.jsonl \
  --metadata ./examples/asr/doubao-metadata.json --output ./data/normalized.json
./bin/import-transcript --db ./data/context-memory.db --input ./data/normalized.json

# pipeline 执行器处理一次（默认 --executor pipeline）
./bin/context-worker --db ./data/context-memory.db --once

# 判断服务：以下示例启动离线/CI 确定性沙盒，weights_version 如实标注为 sandbox。
# 如改用实际运行在 127.0.0.1:8765 的真实 Decision 服务，需同时修改下方 worker 的 URL。
./bin/context-decision --addr 127.0.0.1:8799

# 可选决策评估：连接上面的 8799 沙盒并记录判断。
# generator 默认 off：记录处理覆盖，不产候选，也不入队候选发布；这里显式写出 off。
./bin/context-worker --db ./data/context-memory.db \
  --executor pipeline --decision-url http://127.0.0.1:8799/v1/systemone \
  --decision-model jev-style-2b-v2 --generator off

# openai 兼容生成器：显式开启远程候选生成，Decision 仍连接上面的 8799 沙盒
./bin/context-worker --db ./data/context-memory.db \
  --executor pipeline --decision-url http://127.0.0.1:8799/v1/systemone \
  --generator openai --generator-url https://ark.cn-beijing.volces.com/api/plan/v3/chat/completions \
  --generator-model glm-5.3-flash --generator-key-env VOLC_API_KEY

# 自动策展：publish 提交后运行 curator 命令；命令必须把提议写入 $CONTEXT_PROPOSALS，
# 校验与入库由 worker 完成（scripts/run-curator.sh 会按 CONTEXT_DB 配置 MCP）
./bin/context-worker --db ./data/context-memory.db \
  --executor pipeline --stages extract,publish,curate,embed \
  --curator-command 'scripts/run-curator.sh' \
  --curator-model volces-agent-01/glm-5.3-flash
```

### 可选音频分析（启用与显式入队）

```sh
# 1) worker / web / context-memory 指向同一份 audio-analysis-config-v1
#    （模型路径相对配置文件目录解析；未传 --stages 时已启用的 audio_* stage 自动领取）
./bin/context-worker --profile sprint3 --profiles-root data/profiles \
  --audio-analysis-config ./audio-analysis.json
./bin/context-web --profile sprint3 --profiles-root data/profiles \
  --audio-analysis-config ./audio-analysis.json

# 2) ingest 自动排队 vad/tagging/diarization；speaker 由 context-audio 显式入队
#    （--request-id 即 generation：换新值强制新 run；模型升级/重跑必须换 generation）
./bin/context-audio enqueue --profile sprint3 --profiles-root data/profiles \
  --recording-id "$RECORDING_ID" --capabilities speaker \
  --request-id "$AUDIO_ANALYSIS_REQUEST_ID" --config ./audio-analysis.json

# 3) 观察状态：get_context_item / 会话详情的 audio_analysis 投影，或
#    GET /api/audio-analysis/events/{id}/audio 播放事件片段
```

### embed stage（发布后自动增量索引；M1 起）

两个入队点：**摄入事务内**（`Store.IngestTranscript` 与 extract 任务同一事务，幂等键 `embed|<attachmentID>`，保证 generator=off / publish noop 时原话也被索引）与 **publish 提交后**（`publish:committed` 之后入队，幂等键 `embed|<conversationID>|<version>`；`publish:noop` 不入队）。处理复用 `internal/semantic.Indexer`（内容哈希幂等、stale 排除、`PruneConversation` 清孤儿行），结果引用形如 `embed:hash-ngram-v1/hash-ngram-v1+notes:N+turns:N+skipped:N+pruned:N`。

`get_processing_status` 新增 `indexing_status`：`pending`（无 embed 任务或排队/执行/重试中）、`ready`（最近一次 embed 成功且真实索引）、`failed`（3 次重试耗尽；恢复命令为手动 `bin/context-embed --db ... --conversation <id>`，后续成功的 embed 任务会把状态带回 `ready`）、`disabled`（worker 以 `--embed-provider off` 运行，embed 任务以 `embed:skipped:no-provider` 成功结束）。

worker 嵌入端与查询端默认一致（`hash`/256，开箱匹配）；`openai` 需两侧 flags 对齐（`--embed-provider openai --embed-endpoint ... --embed-model ... --embed-dims ... --embed-key-env EMBED_API_KEY` 与 `context-memory --semantic-provider openai ...`），不一致时查询侧降级到字面分支并在 `gaps` 说明，不报错。新增 flags：`--embed-provider`（默认 `hash`）、`--embed-dims`（默认 256）、`--embed-endpoint`、`--embed-model`、`--embed-key-env`（默认 `EMBED_API_KEY`）、`--allow-synthetic`（放行占位候选生成器）、`--generator-temperature`（默认 -1 = 请求体省略 temperature）。

`context-worker` 的完整参数：`--db`（必填）、`--worker-id`（默认 主机名+随机后缀）、`--stages`（默认 `ingest,asr,extract,publish,curate,embed,consolidate`；配置音频分析后自动追加已启用的 `audio_<capability>` stage，显式传 `--stages` 则以显式值为准）、`--lease`（默认 30s）、`--poll`（默认 1s）、`--once`、`--executor`（`synthetic|pipeline`，默认 `pipeline`；`synthetic` 仅演示/测试，运行时打 stderr 警告）、`--decision-url`（默认空 = 不做 Decision 评估，extract 照常提炼；配置时 HTTP 超时 30s）、`--decision-model`（默认 `jev-style-2b-v2`）、`--generator`（`off|synthetic|openai`，默认 `off`；`synthetic` 需 `--allow-synthetic`）、`--generator-url`、`--generator-model`（默认 `glm-5.3-flash`）、`--generator-key-env`（默认 `GENERATOR_API_KEY`）、`--generator-timeout`（默认 180s）、`--curator-command`（默认空，空则 curate 任务以 skipped 结束）、`--curator-timeout`（默认 15m）、`--curator-model`（默认 `curator`）、`--audio-analysis-config`（默认空 = 音频分析整体关闭；与 web / context-memory / context-audio 指向同一份 `audio-analysis-config-v1`）、`--embed-input-type`（向 Qwen 嵌入服务发送 `input_type` 字段）、`--health-addr`（worker 健康端点）、`--synthetic-delay`、`--consolidate-generator`（`off|synthetic|openai`，默认 `off`）、`--consolidate-url`、`--consolidate-model`（默认 `glm-5.3-flash`）、`--consolidate-key-env`（默认 `CONSOLIDATE_API_KEY`）、`--consolidate-timeout`（默认 60s）、`--consolidate-pi-provider`、`--consolidate-pi-models-file`（见下节）。启动时会先执行 `migrations.Apply`。`--executor synthetic` 运行时打 stderr 警告 `synthetic executor acknowledges jobs without real processing (demo/test only)`，并注明 embed 任务被空转确认、`get_processing_status.indexing_status` 停留 `pending`；`--generator openai` 未提供 `--generator-url` 时启动即报错。

### consolidate stage（跨会话归纳；默认 off）

`internal/consolidate` 基于上下文简报的 scope 建立持久注册（迁移 v26 三张表），生成 `assertion_state=proposed` 的跨会话摘要，**不进入检索、不写入任何已确认字段**；读取入口与 Web/MCP 表面详见 [memory-highlights-context-brief-validation.md](memory-highlights-context-brief-validation.md)。

- **生成器选择**：`--consolidate-generator off|synthetic|openai`（默认 `off` = 不归纳、不自动维护）。`synthetic` 与候选生成器同一 `--allow-synthetic` 守卫；`openai` 需要 `--consolidate-url`，key 从 `--consolidate-key-env` 读取。独立于候选生成器：归纳关闭时 extract 照常运行。
- **Pi 通道**：显式传 `--consolidate-pi-provider`（配合 `--consolidate-model`，可选 `--consolidate-pi-models-file` 指定 Pi `models.json` 路径）即启用真实 OpenAI 兼容归纳，不再需要 `--consolidate-generator`。它与**显式**设置 `--consolidate-generator`（连显式 `off` 也冲突）、`--consolidate-url`、`--consolidate-key-env` 互斥（默认 key-env 名不算显式设置）；文件里缺该 provider 时启动拒绝；未选择 Pi 时根本不读 Pi 配置；任何路径都不执行 key 获取命令。
- **心跳与能力**：`ConsolidateEnabled` 表示配置了非 off 生成器，`ConsolidateAvailable` 还要求 `consolidate` stage 在本 worker 的 stages 中；能力面据此判定归纳可用（都不可用时如实返回 `no_consolidate_worker`，不是服务故障）。
- **自动维护**：仅对用户显式注册且同意（`consent`）开启 `auto_maintain` 的固定 scope 运行，worker 不自动新建范围。stage 启用且生成器非 off 时，`consolidate.ScanAuto` 在 worker 启动和每次 5 秒心跳 tick 中各扫一轮、每轮最多 10 个注册：先对每个注册重建快照并比对指纹，内容无变化不入队、不调用模型；每检查一条（无论入队、无变化或出错）都推进 `auto_checked_at` 游标，坏注册不阻塞后续。上一轮自动 job `failed` 时不会用同一指纹无限重入队，等来源变化或用户手动 refresh。
- **执行与提交**：领取 `consolidate` job 后重建快照；`snapshot_id`/指纹/注册版本与 payload 不符则以 `consolidate:stale` 幂等收尾（`cancelled` 请求、`CompleteTx`、返回 `ErrFinalized`），不写结果也不递增版本。合格来源覆盖不足 2 个会话时写空结果，不调用生成器。模型调用在事务外，返回后在**同一写事务**内重读注册版本与快照、复核证据会话覆盖、写 `consolidation_sources` 与结果、递增 `version`、完成请求与 job；任何复核失败回滚。非法模型条目被丢弃并计数，全部非法时记 `no_valid_summaries` 且 job 成功，不无限重试。
- **读取失效**：每次读取结果都实时重建快照并与存储指纹比对；来源变化（含 note 抑制、转写修订、`InsertLinks` 原地刷新 link 正文、speaker 绑定变更）即隐藏旧正文并标记 stale，不依赖调度器已运行。
- **遗忘**：永久遗忘按精确来源（实际被删的 note/turn ID）清除受影响归纳的正文、来源与历史，取消未完成的 consolidate job；整会话/整录音遗忘仍会枚举并命中全部相关注册。Profile 退休清理同样清空这三张表（退休写入屏障拒绝残留写入）；因此 v26 库不能用旧 binary 执行遗忘/退休路径。
- **升级注意**：升级到 v26 前应对完整 Profile 停写并备份（`context-backup` 输出在 profiles-root 之外，确认后才移入受管 backups）。
- **本地脚本**：`scripts/local-start.sh` 透传 `CONSOLIDATE_PROVIDER/CONSOLIDATE_ENDPOINT/CONSOLIDATE_MODEL/CONSOLIDATE_KEY_ENV/CONSOLIDATE_TIMEOUT` 与 `CONSOLIDATE_PI_PROVIDER`、`CONSOLIDATE_PI_MODELS_FILE`；Pi provider 存在且未设 `CONSOLIDATE_PROVIDER` 时不传 generator flag；`WORKER_STAGES` 透传为 `--stages`。

## 与开发计划的对应

开发计划以工作包 A–F 划分（见[开发执行计划](development-plan.md)），当前进度：

| 工作包 | 已完成 | 未完成 |
| --- | --- | --- |
| A 存储与任务 | `internal/migrations` v1–v9（含 `analysis_coverage` 覆盖账本、`memory_links` 关联表、`derived_artifacts` 失效状态与 `speaker_bindings` 绑定契约）；`IngestTranscript` 与 `process.EnqueueTx` 原子提交；`Claim/Renew/Complete/Fail` 租约与幂等；重复导入幂等 | outbox 形式的跨命令任务、`processing_windows` 落表 |
| B 决策服务与执行器 | `internal/decision` Engine 契约（choice/noul/score，完整分布校验，非法结果整体拒绝）；Synthetic 与本地 `SystemOneClient` 两个 Adapter；`worker.Run/RunOnce`；`pipeline.ExtractHandler` shadow 记录 | 本地权重实际部署与加载、三个小模型对比、TypeSafe 托管 Adapter、路由启用 |
| C 提炼与发布 | `internal/generate`（Synthetic 与 OpenAI 兼容生成器）；候选校验（kind 枚举、summary 长度、证据⊆窗口）与 `memory_candidates` 入库；`pipeline.PublishHandler` 会话级发布、`publication_runs` 冲突/提交记录；`process.Enqueue` 包装 | 发布内容的人工复核与精化（合并/去重策略）、候选质量评测 |
| D 层级检索与 MCP | `list_conversations` / `get_evidence_context` / `search_memory`（`internal/memory` 检索接口 + `cmd/context-memory` 注册，游标分页）；实验性 `build_context`（`internal/contextbuild`：预算受限的任务上下文包，来源证据、覆盖缺口、确定性 trace，可选决策重排） | 完整层级视图、快照分页与双时间查询 |
| E/F | 话题关联建议层：`memory_links`（内容寻址、proposed/confirmed/rejected）、`context-associate` 校验入库、MCP `list_memory_links` / `review_memory_link` 复核、publish 提交后自动触发 `pipeline.CurateHandler`；转写修订替换（`supersedes_revision`）与派生记忆失效传播（migration v7–v8：`derived_artifacts` / `derived_artifact_sources`，stale 过滤与 `include_stale` 审计，自动重析）；说话人绑定契约（migration v9：`speaker_bindings` / `speaker_binding_events`） | 模型评测、确认后的话题合并视图 |

计划中的 Processing 层判断记录（`decision_runs` / `decision_answers`）已按拟议接口落地；窗口表尚未独立建表，窗口构建在 `internal/pipeline` 内存中完成（v1：默认单窗口，超过 200 轮按顺序切块；渲染超过 8000 字符截断并标注）。确定性保证：原话顺序为"有 `global_start_ms` 的按升序在前，再按 `segment_index`，再按 `original_turn_id`"，缺失时间仍有确定的来源序；输入哈希由 Decision 契约对 state 与问题集计算，缓存键与运行 ID 都可复现。候选与发布链路同样以确定性 ID 为基础：候选 ID、topic/note ID 与 publication run ID 都由内容哈希派生，重放不会产生重复行。

后续启用路由前需完成：shadow 数据评测、阈值校准（计划要求 ≥98% 关键窗口保留召回）、候选质量评测。注意自动发布不经人工复核，发布内容均带 `自动分析；未经人工复核` 标注；注释版本冲突会记入 `publication_runs` 并按可重试处理，与显式 `apply_annotations` 提交互不干扰。届时本文档应更新为描述实际启用状态。
