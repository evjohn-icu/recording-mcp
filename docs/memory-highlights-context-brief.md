# 记忆重点与上下文简报

两项功能使用当前 Profile 的 SQLite 和托管音频，不调用外部模型，不会确认候选记忆或合并人物身份。标签表示用户关注度，来源有效也不代表陈述已证实。

## 构建与合成体验

执行 `make build web`，再执行 `make web-demo`。只使用该命令创建的临时合成录音，不把真实资料库传给演示脚本。启动与 Profile 登录方式沿用 `docs/local-v2.md`。

录音详情页的“记忆重点”面板支持从轮次创建、编辑备注和标签、查看原话、播放音频、删除及人工重新关联。全局播放器播放期间可标记当前完整录音时间。转写被修订后标记保留并显示“需要重新关联”，旧原话不再显示为当前证据；重新关联不确认事实。并发保存返回 409 时界面保留草稿，刷新服务器版本后由用户再次提交。

导航“上下文简报”支持 Person、Topic、Conversation 和 Project。Project 是本次显式选择的 Topic/Conversation 并集，不创建独立项目事实。选择范围和可选录音时间区间后生成，展开证据并播放原音。未确认的跟进内容标为 proposed；其他来源陈述默认 unverified。无证据栏目显示缺口。未知录音时间不会猜测，有时间筛选时排除并报告。

Markdown 复制仅把用户选择的简报复制到剪贴板。永久遗忘清理本机托管数据及备份，不能自动删除用户已复制到外部系统的内容。

## 应用契约

所有请求复用 Web session、Origin 和 CSRF 保护，JSON 写请求带 `Content-Type: application/json` 和 `X-CSRF-Token`。Profile 由已认证会话绑定，参数不能选择另一个数据库。

`highlights/0.1`：

| 方法与路径 | 用途 |
| --- | --- |
| POST `/api/recordings/{id}/highlights` | 创建；request_id 必填，重复相同内容幂等 |
| GET `/api/recordings/{id}/highlights` | 列出该录音标记 |
| GET `/api/highlights/{id}` | 读取标记、版本、来源状态和当前原话 |
| PATCH `/api/highlights/{id}` | expected_version 加 tag/note_text 或 relink |
| DELETE `/api/highlights/{id}?expected_version=N` | 按版本删除，保留不含正文的请求拒绝标识 |
| GET `/api/highlights/{id}/audio` | 根据服务器保存的锚点播放托管 PCM |

创建字段：`request_id`、`anchor_kind`（point/range/turn）、`start_ms/end_ms`（完整录音毫秒）、可选 `turn_id`、`source_attachment_id`、`transcript_revision`、`tag`（important/follow_up/question）、`note_text`。来源附件 ID 可从当前 turn 的 transcript-source 接口取得；不能用 segment ID 代替。turn 缺少时间时可以保留证据标记，但不能播放。

PATCH 的 `relink` 包含当前 `turn_id/source_attachment_id/transcript_revision`，不悄悄改变时间锚点。版本冲突为 `409 version_conflict`，不同创建载荷重放为 `409 request_conflict`；来源错误为 `409 source_mismatch`，遗忘为 `410 source_forgotten`，已删除请求为 `410 highlight_gone`，退休为 `410 profile_retired`，未知标记为 404。备注上限 8192 UTF-8 字节。

音频不接受客户端路径；区间单次最多播放前 120 秒，时间点默认前后各 5 秒并限制在录音内，窗口与遗忘区间重叠时拒绝播放。响应头 `X-Audio-Start-MS`、`X-Audio-End-MS`、`X-Recording-ID` 表示实际片段位置；播放器 currentTime 仅是片段内偏移。

`POST /api/briefs/preview` 使用 `context-brief/0.1`，输入：

```json
{"scope":{"kind":"conversation","conversation_ids":["显式会话ID"]},"max_items":40,"max_evidence":80,"max_bytes":65536}
```

`GET /api/briefs/people` 返回当前有效的 confirmed 人物关联，供页面选择；没有当前确认依据的人物不会出现在列表中。

其他 scope：person/person_ids、topic/topic_ids、project/topic_ids + conversation_ids。`started_after/started_before` 是可选 RFC3339 录音时间边界。默认预算 40 条内容、80 条证据和 64 KiB；最大 200/400/256 KiB，超出或无法容纳响应骨架的预算返回校验错误。响应包括 snapshot_id、scope、sections、evidence、coverage、gaps、truncated、degraded。证据引用、范围和版本参与确定性快照；简报正文不另行缓存。读取最多 5000 个范围内轮次，达到上限时明确报告截断；字节预算可能缩短摘录，并携带 text_truncated，界面提供完整来源链接。

MCP 新增只读工具 `list_highlights(recording_id)` 和 `build_context_brief`（与 preview 同输入）。只读模式仍提供这两个工具；不会注册 Highlights 写工具。

## 升级与遗忘

记忆重点最初由 SQLite v19 增加 memory_highlights 和 memory_highlight_requests，并安装退休写入屏障；当前最新 schema 为 v26，跨会话归纳与清理 capability 见下文。启动使用原有 migration runner；升级前停止所有写入进程并用 `context-backup` 创建完整 Profile 归档，恢复必须核对最新遗忘和退休 fence。不能用不认识新增数据表的旧二进制执行遗忘、抑制或 Profile 退休。实际升级步骤见 [部署手册](productization/deployment.md#升级)，已部署日常库的执行记录见 [日常接入验证](memory-highlights-context-brief-validation.md#日常接入2026-11-28)。

永久遗忘把标记纳入预览状态摘要，编辑发生后旧预览不能提交。turn 遗忘同时删除重叠的无 turn_id 时间标记；无法判定时保守处理。已删除标记的请求账本不保存备注和 payload 摘要；重放不得复活。整个 Profile 退休清理新表并阻止新增、编辑和重放。

实际命令和结果见 [验证记录](memory-highlights-context-brief-validation.md)。

## P2：可选润色、导出与编辑体验

Brief 页面新增精简/详细 Markdown 模板、复制反馈与 `.md` 下载。两种模板均保留来源 revision、附件、证据 ID、来源/断言状态、未知时间、截断和数据缺口。详细模板另外保留来源说明、人物与 Topic ID。输入文本按纯文本转义；AI 候选不混入确定性导出。

Highlights 可按标签筛选，显示录音绝对时间。409 冲突显示服务器最新版本、标签和备注，同时保留本地草稿；点击「重新加载版本」保留草稿并更新编辑基准，随后保存，或显式点击「以服务器新版为基础重试」。保存期间暂时禁用该条目编辑，避免请求完成时清除新输入。

润色默认关闭，确定性 preview 和 MCP `build_context_brief` 不调用模型。要启用，在原来的 `context-web` 启动命令追加：

```bash
--brief-polish-endpoint http://127.0.0.1:8080/v1/chat/completions \
--brief-polish-model YOUR_LOCAL_MODEL
```

端点是管理员启动配置，不接受网页传入的 URL；HTTP 只接受 loopback，远端必须 HTTPS。需要鉴权时再传 `--brief-polish-key-env YOUR_KEY_ENV`，从指定环境变量读密钥。示例不表示该端口已有模型。Profile 选择模式和单 Profile/legacy 模式均支持这些参数。

用户生成简报后，必须每次勾选「同意发送」并点击「生成独立候选」。服务可能是外部模型，界面明确说明发送内容；默认不发送任何私人资料。P2 首次验证只使用合成内容和 loopback 假模型；后续真实模型的合成冒烟见下文和验证记录，不能将其当作私人来源质量验收。

新增 API（均复用 session/CSRF/Origin/请求体限制）：

- `GET /api/briefs/polish/config` → `{"enabled":false}`（或 true），不公开端点或密钥。
- `POST /api/briefs/polish` → 输入 `{"request":{...原 preview 参数...},"snapshot_id":"...","consent":true}`。
- 输出 `snapshot_id/candidates/degraded/reason`；候选包含 `entry_id/text/evidence_ids/assertion_state`，状态只能是 `proposed`，只能引用原条目的完整证据集合。

未启用返回 `503 polish_disabled`；缺同意或快照返回 400；来源在调用前后变化返回 `409 snapshot_changed`，需重新生成。模型网络/结构/预算失败返回 `degraded=true, reason=polish_unavailable, candidates=[]`，不含模型错误正文。原确定性简报仍可使用。

适配器使用兼容 chat-completions 的 JSON 交换格式；没有新增事实引擎或生成任务队列。现有 `generate.Generator` 用于记忆候选抽取，提示词与领域含义不同，因此没有将润色送入持久化候选流水线，也没有修改其错误处理行为。润色传输是独立的小适配器，最多 40 条、每条 8192 字节、总正文 64 KiB、请求/响应 64 KiB、超时 30 秒，不跟随重定向。超过限制可缩小范围后重试；不会影响原 preview 的资源预算。

候选只在响应与浏览器内存中存在，不存数据库；前后重新构建快照检查修订、遗忘、绑定和范围。结构校验不能证明模型文本真实，必须人工对照关联证据。永久遗忘不能撤回已复制/下载或已明确发送到外部服务的内容。

P2 润色增量本身没有新增数据库迁移（其实施时为 v19），也没有新增 MCP 写工具、依赖或专门的检索性能调优。当前 v26 的持久化归纳是下文单独的 worker 功能。取消过期前端请求、复用证据索引与模型调用预算减少无用工作。

### 复用 Pi 已保存的模型配置

Web 现在支持显式选择 Pi 中已保存的 provider/model；默认读取 `~/.pi/agent/models.json`。以已验证的配置为例，给原来的启动命令添加环境变量：

```bash
BRIEF_POLISH_PI_PROVIDER=nexusdock-lt BRIEF_POLISH_MODEL=gpt-6-luna \
  bash scripts/local-start.sh YOUR_PROFILE 8788 YOUR_PROFILES_ROOT
```

保持既有 `MEMORY_PROFILE_PASSWORD` 解锁流程。启动脚本不自动加载 `.env`。不使用 local-start 时，给 `bin/context-web` 原命令追加 `--brief-polish-pi-provider nexusdock-lt --brief-polish-model gpt-6-luna`。非默认配置文件用 `BRIEF_POLISH_PI_MODELS_FILE` 或 `--brief-polish-pi-models-file`。

这只开启 Web 可选润色，不开启 worker 自动记忆提炼。Pi 的 `baseUrl` 后追加 `/chat/completions`；提供方需要兼容此协议，不能只凭 Pi 的 Responses 配置推断兼容。nexusdock-lt/gpt-6-luna 已通过实际合成测试。provider/model 的有效 API 模式必须为 `openai-completions` 或 `openai-responses`，其他协议会在启动时拒绝；Responses 标签仍需端点实际兼容 chat-completions。模型必须已列在所选 provider 下；密钥可为字面值或已有环境变量名，`!command` 密钥会被拒绝，绝不执行。密钥仅留在 Web 进程内存，不写命令行、仓库或日志。与独立 `--brief-polish-endpoint/--brief-polish-key-env` 配置互斥，默认不读 Pi 文件。

可复现的真实模型冒烟检查（会发送合成文本到指定 provider，不访问现有 Profile）：

```bash
python3.14 scripts/verify-brief-polish-live.py \
  --pi-provider nexusdock-lt --model gpt-6-luna \
  --browser /usr/bin/google-chrome
```

脚本始终在新临时目录中生成 SQLite 和 Profile，启动 Web/worker 并通过真实浏览器登录、生成简报、显式同意、润色和展开证据；完成后停止测试服务。报告与截图保留在打印的临时目录，不包含密钥。需要已有 `make build web` 产物和 Playwright 环境；该网络测试不属于默认自动测试。

## 跨会话归纳

上下文简报页可把显式 Person、Topic、Conversation 或 Project 范围注册为归纳来源。注册只保存范围，不会调用模型；“生成归纳”只把任务放入 `consolidate` 队列。结果始终为 `proposed`，每条必须引用当前范围内至少两个不同会话的条目；证据不足时保存 empty 状态和缺口。模型输出中的未知引用、单会话引用、空正文和超限条目会被丢弃，并显示丢弃数量。归纳不确认事实、不合并人物，也不进入既有检索候选。

worker 使用独立的 `--consolidate-generator off|synthetic|openai`，默认 off；端点、模型、密钥环境变量和超时分别由 `--consolidate-url`、`--consolidate-model`（默认 `glm-5.3-flash`）、`--consolidate-key-env`（默认 `CONSOLIDATE_API_KEY`）、`--consolidate-timeout`（默认 60s）配置。`synthetic` 仅用于合成验证，必须同时提供 `--allow-synthetic`。OpenAI 模式复用现有 chat-completions 传输；外部服务收到选定范围内的简报条目和封闭条目 ID 集合。模型调用在数据库事务外执行，提交事务再次检查注册版本、实时来源快照和有效任务租约。生成失败沿用 worker 的重试和终态机制。

只有显式打开 `auto_maintain` 的注册才参与自动扫描；worker 能力不可用时不会自动入队。扫描有上限并按检查游标轮转。同一来源指纹已完成或失败时不反复生成；因版本变化被取消的任务可以在同一来源指纹下重新入队。自动 request_id 包含来源指纹、注册版本和前一任务身份，避免取消后被旧请求挡住。手动生成可使用新的 `request_id` 重试已失败任务。

自动扫描的选择结果不直接授权入队。自动入队在写事务中重读 `auto_maintain` 和注册版本，并重建简报快照、比较来源指纹；用户在扫描选中后关闭自动维护，或注册版本/来源快照已经变化时，本轮跳过且不写任务、请求账本或入队状态。显式手动生成使用独立入口，不要求开启自动维护。

使用 `local-start.sh` 时，对应环境变量为 `CONSOLIDATE_PROVIDER`、`CONSOLIDATE_ENDPOINT`、`CONSOLIDATE_MODEL`、`CONSOLIDATE_KEY_ENV`、`CONSOLIDATE_TIMEOUT`。合成演示额外设置 `ALLOW_SYNTHETIC=1`。这些配置与已有候选抽取 `GENERATOR_*` 相互独立；默认不会开启归纳模型。MCP 只读工具 `list_consolidations` 接受可选 `registration_id` 和 `limit`（默认 20、上限 100）；省略 ID 返回无正文列表，指定 ID 执行当前来源复核，不新增 MCP 写入或确认路径。

已有 Pi 模型配置时，可用 `CONSOLIDATE_PI_PROVIDER` 和 `CONSOLIDATE_MODEL` 启动 worker，或直接传 `--consolidate-pi-provider`、`--consolidate-model`；可选 `CONSOLIDATE_PI_MODELS_FILE` / `--consolidate-pi-models-file` 指定配置文件。选定 provider 后启用真实 OpenAI 兼容生成器，密钥只在应用启动时从保存的配置或命名环境变量读取，不执行密钥命令。Pi 选择与显式 `--consolidate-generator`、`--consolidate-url`、`--consolidate-key-env` 互斥，连显式 generator=off 也不能混用；使用启动器时应让 `CONSOLIDATE_PROVIDER/ENDPOINT/KEY_ENV` 保持未设置。未选择 Pi 或其他生成器时默认 off，不读取 Pi 文件。日常接入步骤见 [本机运行说明](local-v2.md#日常检索与归纳)。

列表只返回注册元数据，不含归纳正文。读取单个归纳时，在同一读取事务中重建简报并校验保存的来源 manifest；来源修订、正文、人物绑定、记忆重点、关联状态或范围内证据集合变化后，返回 `stale=true`、`stale_reason=sources_changed` 并隐藏旧正文。重新生成后才显示新结果。coverage、gaps、truncated 和 model 随结果保存，不能把有限范围的归纳解释成全部历史。

注册更新和删除必须提供 `expected_version`；成功生成也会推进注册版本。入队 payload 按规范化字段排序计算 SHA-256，包含当前注册版本、简报快照、来源指纹和 `request_id`。相同 request_id、相同哈希返回原任务；任何字段改变返回 `consolidation request conflict`，不得用旧版本覆盖当前 payload 来接受重放。

活动任务仅在注册版本、来源指纹和简报快照一致时合并；每个新 request_id 都保存自己的 payload 哈希与任务映射，任务完成或失效时同步所有别名状态。不同快照不会复用同一活动任务。请求账本负责幂等，队列任务使用独立身份，删除后重建相同范围不会命中已取消的旧任务。删除注册同时清理所有关联任务的 payload、attempt 错误/结果/usage 以及重试账本；未完成任务撤销租约并取消，已完成任务保留运行终态。

MCP `list_consolidations` 省略 `registration_id` 返回 `{"consolidations":[...]}`；提供 ID 时直接返回单条 View，结果不再套列表。前端列表读取失败显示错误；切换注册或离开页面会取消旧详情请求和轮询，并用请求代次阻止迟到响应覆盖当前选择。生成、创建自动注册和开启自动维护成功后清空对应的当次同意，写请求期间禁用自动维护开关。归纳状态中的正文与来源说明均按 JSON 字符串转义，避免换行伪造条目边界。

SQLite v26 增加 `consolidations`、`consolidation_sources`、`consolidation_requests` 和归纳 worker 心跳能力。永久遗忘的状态摘要覆盖这些副本和关联任务；提交时按 manifest 中的精确 turn/note ID 原子清除相关正文、来源清单、请求摘要及任务/attempt 载荷并撤销租约。同会话内只由其它来源支撑的归纳保留。AI note 抑制使用同一精确来源规则；整个 Profile 退休清理新表并阻止后续写入。v26 数据库不能用不认识这些表的旧二进制执行遗忘或退休。

v26 还安装数据库级清理 capability 触发器：`forget_tombstones`、`profile_control` 和 `ai_note_suppressions` 的写入必须能调用当前进程注册的 `recordingmcp_consolidation_cleanup_v26()`。旧二进制没有该函数，SQLite 拒绝其遗忘提交、恢复、完成、抑制与退休写路径；旧退休清理即使已经执行前面的删除，也会在删除 tombstone 时失败并回滚整个事务。capability 不存为可复用的数据库标记；只读查询不受影响。普通 SQLite 工具也不能直接执行这些受保护写操作，应使用当前应用完成隐私清理。

归纳 HTTP 接口沿用已认证 Profile、Origin、CSRF 与请求体大小限制：

| 方法与路径 | 输入与结果 |
| --- | --- |
| GET `/api/consolidations?limit=20` | 最多 100 条注册元数据，不返回正文或逐条计算 stale |
| POST `/api/consolidations` | `request` 复用简报输入，另传 `auto_maintain`；启用自动维护必须同时 `consent=true`；成功 201 |
| GET `/api/consolidations/{id}` | 返回现场复核后的 View；stale 时无 result |
| PATCH `/api/consolidations/{id}` | `auto_maintain`、`expected_version`；启用时必须 `consent=true` |
| POST `/api/consolidations/{id}/refresh` | `request_id`、当次 `consent=true`；返回 job_id/status，不同步调用模型 |
| DELETE `/api/consolidations/{id}?expected_version=N` | 删除注册并取消关联的未完成任务；成功 204 |

缺同意返回 `400 consent_required`；版本冲突 `409 version_conflict`，同 request_id 的不同规范化 payload 返回 `409 request_conflict`，未知注册 404，服务未配置 `503 consolidation_disabled`。`request_id` 为 1–128 个可打印 ASCII 字符。前端「核对来源」按注册保存的 request 重建当前确定性简报、展开引用条目的证据和会话链接；此操作不确认归纳内容。
