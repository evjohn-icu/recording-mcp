# Local-first Beta 部署指南

本文记录已验证的容器与本地部署步骤。所有命令在仓库根目录执行。

## 前置条件

- Docker 29.x（含 compose 插件）
- 2 GiB 可用内存；首次构建需要能拉取 `golang:1.27.1-bookworm`、`node:22-bookworm-slim`、`debian:bookworm-slim`
- 宿主端口 `127.0.0.1:8788` 空闲

## 配置

复制 `.env.example` 为 `.env` 并至少设置：

```sh
RECORDING_PROFILE=home
MEMORY_PROFILE_PASSWORD=<至少 12 个字符的本地密码>
WEB_PORT=8788                # 宿主发布端口（可选；容器内固定 8788）
ASR_PROVIDER=off            # off | fixture | doubao
GENERATOR_PROVIDER=off
EMBED_PROVIDER=hash
VOLC_API_KEY=               # 仅 ASR_PROVIDER=doubao 时需要
```

`.env` 不提交。密码只通过环境变量进入容器，不写入镜像。

### 容器转发与本地启动器的环境变量边界

Compose 使用以下部署输入（见 `docker-compose.yml`）：`RECORDING_PROFILE`、
`MEMORY_PROFILE_PASSWORD`、`WEB_PORT`、`DATA_VOLUME`、`ASR_PROVIDER`、`VOLC_API_KEY`；
候选生成使用 `GENERATOR_PROVIDER`、`GENERATOR_ENDPOINT`、`GENERATOR_MODEL`、`GENERATOR_API_KEY`；
Web 查询与 Worker 索引共用 `EMBED_PROVIDER`、`EMBED_ENDPOINT`、`EMBED_MODEL`、`EMBED_DIMS`、`EMBED_API_KEY`。
`openai` 端点必须填容器可达的完整 URL（chat 为 `/v1/chat/completions`，embedding 为 `/v1/embeddings`），
embedding 模型及输出维数必须与已建索引一致。免认证的 embedding 端点可将 key 留空。
Compose 不读取 `WORKER_STAGES`、`DAILY_SEARCH`、`SEMANTIC_*`、`CONSOLIDATE_*`、`BRIEF_POLISH_*`
等原生专用配置；仅把它们写入 `.env` 不会启用功能。
`scripts/local-start.sh` 不加载 `.env`，只读取调用 shell 已导出的变量。`scripts/local-gpu-up.sh`
使用 `set -a` 加载 `--env-file`（默认仓库根 `.env`，要求属主为本用户且 `chmod 600`），
文件内赋值会自动导出给子进程，并覆盖同名的继承环境变量；不需要逐行加 `export`。

Whisper 的宿主机配置使用 `ASR_PROVIDER=whisper`、`ASR_MODEL=large-v3|turbo`、`ASR_DTYPE=float16|int8_float16`，可加 `ASR_LANGUAGE`。先按[本地 ASR](local-asr.md)安装独立 `.venv-whisper`；容器镜像不包含此运行时。`AUDIO_ANALYSIS_CONFIG` 在原生启动器中同时传给 Web 与 worker，用于 Community-1 说话人分段与状态读取。

默认镜像仅支持 off/fixture/远端 doubao ASR、off/远端 OpenAI 候选生成，以及 hash/off/远端 OpenAI embedding。
默认 Compose 不读取 `AUDIO_ANALYSIS_CONFIG`，也不包含 Python、音频分析 runner 或模型文件。
音频分析使用原生部署；定制镜像须自行安装 runner、Python 和模型，并通过 override 同时挂载配置及模型、
向 Web 和 Worker 传入容器内可读路径。宿主绝对路径不会自动进入容器；配置不可读时应修复部署，不能忽略加载错误。

## 启动

```sh
docker compose up -d --build
docker compose ps
curl -fsS http://127.0.0.1:8788/healthz
```

首次启动顺序：`init` 创建或校验 profile（失败则不启动 web/worker）；`web` 先启动，健康检查通过后
`worker` 才启动。浏览器打开 <http://127.0.0.1:8788>，选择 profile 并输入密码。

Web、Worker 异常退出时由 `on-failure:5` 有限重启，init 不自动重启。
该策略只处理进程退出；容器变为 unhealthy 不会自动重启，健康探针也不证明某个任务正在推进。

未配置 ASR（`ASR_PROVIDER=off`）时：

- 服务正常启动，`GET /api/capabilities` 返回 `asr.available=false`、`reason=asr_not_configured`；
- 上传接口返回 409 `asr_unavailable` 与下一步 action，不会静默排队；
- 已有录音的浏览、搜索与决策轨迹仍可用。

## 原生日常使用（local-start.sh，非容器）

容器默认配置为检索 v1/raw、hash embedding、无归纳模型；可按上文启用 OpenAI provider。原生日常接入的全部开关见
[本机运行说明](../local-v2.md#日常检索与归纳)；要点如下，所有变量均为显式 opt-in，默认关闭：

- **语义检索**：`SEMANTIC_PROVIDER=openai`（或 `EMBED_PROVIDER=local`）指向本机 Qwen embedding
  服务（`EMBED_ENDPOINT` 等）。全局与 MCP 默认仍是 v1/hash/raw；只有 Web 加 `DAILY_SEARCH=1`
  时日常检索才默认混合 v2/RRF，且该开关要求真实 semantic provider，hash/off 会被拒绝启动。
  `capabilities` 在日常部署宣告 `retrieval.default_version=v2` 与 `daily_search=true`。
- **worker 阶段**：`WORKER_STAGES` 透传给 `context-worker --stages`（默认
  `ingest,asr,extract,publish,curate,embed,consolidate`）。例如只想跑嵌入与归纳可设
  `WORKER_STAGES=embed,consolidate`。ASR/候选抽取/简报润色/归纳互相独立，任一未配置只是该项
  不可用（如实 degraded），不等于服务故障。
- **跨会话归纳**：两种互斥入口——(a) `CONSOLIDATE_PI_PROVIDER` + `CONSOLIDATE_MODEL`
  （可选 `CONSOLIDATE_PI_MODELS_FILE`）复用 Pi 配置；(b) `CONSOLIDATE_PROVIDER/ENDPOINT/MODEL/KEY_ENV/TIMEOUT`
  显式端点。两者混用会被 worker 拒绝（显式 `CONSOLIDATE_PROVIDER` 即使设为 `off` 也与 Pi 选择冲突；
  不设任何归纳变量时 worker 默认 `--consolidate-generator off`，默认密钥环境名
  `CONSOLIDATE_API_KEY` 不构成冲突）。**unset 所有归纳变量即关闭归纳**。synthetic 生成器仅用于
  演示，需要额外 `ALLOW_SYNTHETIC=1`。归纳结果一律为 proposed，不进入检索；自动维护默认关闭，
  启用需 Web 当次勾选同意。
- **简报润色**：`BRIEF_POLISH_*` 只传给 Web，与候选抽取和归纳互不影响。

本机（SMART-01）当前已把 Web/worker/embedding 作为 **systemd 用户服务** 运行在
`127.0.0.1:8788/8789/8790`，配置位于 `~/.config/recording-mcp/worldline.env`。这是该机器的
实际部署示例，不是仓库提供的安装器；此处不复制其私有配置值。在其它机器上请按上文变量与
`scripts/local-start.sh` 自行配置。

## 停止与重启

```sh
docker compose stop          # 保留数据卷
docker compose restart web worker
docker compose down          # 保留命名卷 recording-mcp-data
docker compose down -v       # 删除数据卷（不可恢复）
```

### 改密、配置变更与容器重建

Web 改密只更新 Profile 的密码校验值，并撤销现有会话；不会修改宿主 `.env`、服务环境或保存明文密码。
改密成功后，立即把该 Profile 所有启动入口的 `MEMORY_PROFILE_PASSWORD` 更新为新密码，包括 Compose、
原生 Worker 与 MCP 进程。Profile dispatcher Web 在登录时验证密码，固定 Profile 的进程则在启动时验证。

Compose 的环境变量和 command 在创建容器时确定。修改 `.env` 后使用下面命令重新创建服务，
单独执行 `docker compose restart` 不会加载新的环境变量：

```sh
docker compose up -d --force-recreate
```

只修改 provider 参数无需重新构建镜像；修改源码、runner 或镜像依赖后需要 `docker compose up -d --build`。
Profile 备份包含密码校验值和数据，不包含宿主 `.env`、API key 或外部模型安装。
恢复时应重新注入与恢复的 Profile 密码匹配的启动凭据，以及对应的模型配置；不要用旧环境反复重启。

## 备份

备份只允许在**停写**状态进行。`context-backup` 在拷贝前后比较数据库、WAL/SHM 与受管音频的完整文件清单和
hash，任何变化都会以 `writers_active` 失败且不发布归档；归档记录 `backup-archive-manifest-v1`（profile、
相对路径、大小、hash、schema、音频引用状态）。原生备份/恢复必须显式传入 `--confirm-writers-stopped`，
它只是操作员断言，工具不会声称能阻止未参与加锁的进程。

归档前，每个 profile 的永久遗忘清理必须完成。未完成的 tombstone、待清理文件或缺少清理完成记录的已退役 profile 都会返回 `forget_unfinished`。旧版本退役的 profile 可通过原账号密码验证后重试退役，补记清理完成状态。

归档要求受管音频引用完整。缺文件、越界或 chunk hash 不符都会失败。输出路径必须位于 profiles root 之外，已有同名归档返回 `archive_exists`。脚本用 `01777` 创建不存在的 `--out` 目录，使 UID 10001 的备份容器可写入。复用已有目录时请保证该用户可写。

已完成 turn 遗忘且有匹配 provider fence 的保留块可以清空原始 SHA。备份、验证与恢复仍核对这类块的受管路径、文件存在性和字节数，恢复时对归档中的每个条目核验 manifest SHA。

Docker（推荐，使用 `DATA_VOLUME`）：

```sh
python3 scripts/backup-profile-volume.py backup \
  --data-volume "${DATA_VOLUME:-recording-mcp-data}" \
  --out ./backups --compose-project recording-mcp
```

脚本先 `docker compose -p recording-mcp stop`（失败即中止），再枚举仍挂载该卷的 running 容器；
存在其它 writer 时拒绝继续，不会替用户停止它。

原生安装：

```sh
bin/context-backup backup --profiles-root /srv/recording-mcp/profiles \
  --out /srv/backups/context-engine-$(date +%Y%m%d).tgz --confirm-writers-stopped
```

## 恢复

恢复需要一份**停写且包含最新永久遗忘**的受信 live root 作为屏障来源。归档缺少其中任一屏障时返回
`backup_predates_forget`；profile 不匹配、来源缺失、来源未完成遗忘或屏障在恢复期间变化时返回
`forget_barrier_unverifiable`。没有存活可信 root 的灾难恢复不受支持——工具无法仅凭两个静态副本证明
哪一份更新，不提供绕过开关。

```sh
docker volume create recording-mcp-restore
python3 scripts/backup-profile-volume.py restore \
  --archive ./backups/context-engine-20261113.tgz \
  --data-volume recording-mcp-restore \
  --barrier-source-volume "${DATA_VOLUME:-recording-mcp-data}" \
  --compose-project recording-mcp
python3 scripts/backup-profile-volume.py verify --data-volume recording-mcp-restore
```

原生安装的 `context-backup restore` 需要 `--archive`、`--dest`、`--barrier-source` 与
`--confirm-writers-stopped`；`--dest` 必须为空或不存在，且不能与屏障来源互相包含：

```sh
mv /srv/recording-mcp/profiles /srv/recording-mcp/profiles.stopped
bin/context-backup restore \
  --archive /srv/backups/context-engine-20261113.tgz \
  --dest /srv/recording-mcp/profiles \
  --barrier-source /srv/recording-mcp/profiles.stopped \
  --confirm-writers-stopped
bin/context-backup verify --profiles-root /srv/recording-mcp/profiles
```

备份、验证和恢复会在私有副本中重放 WAL，对每个 profile 的 `db/context-memory.db` 执行
`integrity_check`（唯一 `ok`）与 `foreign_key_check`；存在 `plane/events.db` 时也执行独立的
`integrity_check`，没有事件库的旧 Profile 仍可处理。源数据库及其 WAL 不会被验证操作改写。
同时检查受管音频引用：缺文件、越界、chunk hash 不符都会失败；已声明 deleted 的录音不算缺失。

用**新的 compose project、新端口、新 env 文件**启动恢复栈，并把 `DATA_VOLUME` 指向恢复卷：

```sh
DATA_VOLUME=recording-mcp-restore WEB_PORT=8790 docker compose -p recording-mcp-restored \
  --env-file restore.env up -d
```

之后不要再用旧 env 重启原栈，否则会写回未恢复的卷。

`restore.env` 需至少包含 `MEMORY_PROFILE_PASSWORD`（与原 profile 相同，否则 `init` 校验失败）、
`RECORDING_PROFILE`、`WEB_PORT` 与 `DATA_VOLUME`；缺少密码时 compose 会直接退出。

原生恢复：`--dest` 是新 root。SQLite 会正确恢复，但受管音频以绝对路径存于 `sync_recordings`，因此原生
恢复应把 `--dest` 设回原 profiles 绝对路径（先整体移走旧目录），否则播放会报告音频缺失；Docker 卷始终
挂载在 `/data`，不存在该问题。备份工具校验音频引用时会按当前 audio root 重锚定路径，`verify` 因此可能
通过；但应用播放端只接受 audio 目录内的原始绝对路径，`verify` 通过不等于播放可用。

## 升级

1. 先按[备份](#备份)的停写步骤做一次 `context-backup` 归档；
2. `git pull` 后 `docker compose build`；
3. 迁移在启动时自动执行：v20 worker 能力列、v21 `recordings.source_bytes` 与 v22 ASR 进度/GPU 心跳列是
   新增列；v23 新建 audio analysis 表并补挂退役 fence，不是加列；v24 `profile-retirement-cleanup`、
   v25 `forget-audio-staging` 与 v26 `cross-session-consolidation`（新增 consolidations /
   consolidation_sources / consolidation_requests 三张表、归纳心跳列与退休写入 fence）按版本号顺序
   一次性应用；v27 `speaker-turn-map` 新增说话人派生映射；v28 `runtime-retirement-fences` 为运行时
   元数据补齐退休写入围栏，清理已退役库的残留运行时行，并增加 embedding provider/model/dims 索引。
   SQLite 最新 schema 为 v28；
4. 升级前必须做完整 Profile 停写备份（`context-backup backup`）。v26 起，旧版本二进制
   无法在该库上执行遗忘与 Profile 退休清理（capability fence），因此备份是回滚前的唯一完整快照；
   备份输出路径必须位于 profiles root 之外，生成后可再移入受管 `backups` 目录。
   注意：一旦库已升级到 v26，用旧二进制回滚**不能**重新执行遗忘/退休流程；只能整体恢复到升级前的
   备份。当前 schema 不支持降级到 v25 及更早版本；
   v27 的 `speaker_turn_map` 不保存正文或声纹，随完整 SQLite 备份恢复；它不会改写原始 ASR 附件，不能把映射标签当作已确认真人身份。请使用匹配 schema 的当前二进制执行遗忘/退休，不以旧版工具修改已升级数据库。
   若已有 current/active/succeeded 的 diarization 结果，v27 在迁移事务内按同一保守规则一次性回填映射，不重新推理、不复制人物确认。没有已有分析结果的录音仍需先配置模型并显式排队分析；之后的重新分析使用新 request-id。
5. `docker compose up -d`；`init` 会校验现有 profile 密码；
6. 若启动失败，保留日志 `docker compose logs web worker`，不要删除数据卷。

## 安全边界

- 容器以 UID/GID `10001` 运行，`read_only` 根文件系统 + `/tmp` tmpfs；
- `cap_drop: ALL`、`no-new-privileges`；
- 宿主只发布 `127.0.0.1:8788`；容器内监听 `0.0.0.0:8788` 需要显式 `--container-bind`；
- worker 健康端点只在容器内 `127.0.0.1:8789`，不发布；
- 数据卷 `recording-mcp-data` 保存 profile、数据库、事件平面与音频。

## 排障

| 症状 | 检查 |
|---|---|
| `init` 失败 `MEMORY_PROFILE_PASSWORD is required` | `.env` 未设置密码 |
| `init` 失败 `verification failed` | 现有 profile 密码与 `.env` 不一致 |
| web 健康检查失败 | `docker compose logs web`；确认 `/data` 可写 |
| worker 健康检查失败 | `docker compose logs worker`；心跳超过 90s 视为过期 |
| 上传 409 `asr_unavailable` | 设置 `ASR_PROVIDER` 并重启 web 与 worker |
| 上传 503 `import_disabled` | web 启动时没有导入器；按响应的 action 以 `--asr-provider` 和音频目录重启 context-web |
| 数据库 `SQLITE_BUSY` | 确认进程使用 WAL 与 `_txlock=immediate`；不要用只读卷 |
