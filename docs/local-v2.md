# 本地 v2：本机使用说明

本文仅说明当前代码路径；本地数据和密码不要贴入 issue、日志或报告。建议仅在受信任的本机运行，Web 默认绑定 loopback。

## 构建与启动

在仓库根目录构建 Go 命令及前端：

```sh
make build
make web   # npm ci + web production build，生成 web/dist
```

建立私有 profiles 根目录，并分别创建 profile。密码从环境变量读取，不会作为命令行参数传递：

```sh
export MEMORY_PROFILE_PASSWORD='替换为本地强密码'
./bin/context-profile create --profiles-root ./data/profiles --name home
# 换成第二个 profile 的不同密码再执行
export MEMORY_PROFILE_PASSWORD='另一个本地强密码'
./bin/context-profile create --profiles-root ./data/profiles --name work
```

`context-profile list --profiles-root ./data/profiles` 可查看名称。profile 目录保存各自的 SQLite、事件库、音频、任务、索引和托管备份；不要手工复制不同 profile 的文件互相混用。密码验证凭据不是数据库加密：profile 密码**不提供静态数据加密**，磁盘、备份及操作系统权限仍需自行保护。

启动允许在登录界面切换 profile 的 Web：

```sh
./bin/context-web --profiles-root ./data/profiles
```

访问终端提示的 `http://127.0.0.1:8788`。profile 选择模式会在 Web 登录时验证所选 profile 密码；Web 不是远程多用户服务，不要改为公网监听。

MCP 服务及处理 worker 则应明确使用同一 profile 和 profiles root，并在**各自进程环境**提供正确密码：

```sh
export MEMORY_PROFILE_PASSWORD='home 的本地密码'
./bin/context-memory --profile home --profiles-root ./data/profiles
# 另一个终端 / 服务进程：
export MEMORY_PROFILE_PASSWORD='home 的本地密码'
./bin/context-worker --profile home --profiles-root ./data/profiles
```

同样的 profile 参数适用于其他注册了 profile CLI flags 的命令。不要同时指定 `--db` / `--audio-dir` 覆盖 profile 路径。worker 默认 `--generator off`：队列中有任务并不表示会产生候选或被处理；必须主动运行 worker 才会消费任务，而默认 off 的生成器只留下可检索的原始 turns、不生成候选。hash embedding 是离线确定性特征，不是外部语义模型。不要用 `--generator synthetic` 冒充真实分析；合成生成器仅供演示/测试并要求显式 `--allow-synthetic`。

可用 `context-profile adopt` 把旧版本地数据库迁入一个**全新** profile。数据库以只读 SQLite 连接制作一致快照；源数据库和旧音频不会被删除或改写。音频只复制普通文件，不跟随符号链接；如果旧数据库记录了托管音频路径，需提供对应旧目录：

```sh
export MEMORY_PROFILE_PASSWORD='迁移后 profile 的本地强密码'
./bin/context-profile adopt --profiles-root ./data/profiles --name home \
  --db ./data/memory.sqlite --audio-dir ./data/audio --events-db ./data/events.sqlite
```

`--audio-dir` 和 `--events-db` 可省略（没有需要迁移的托管音频或旧事件库时）。命令不会合并已存在的 profile，也不会迁移可重建 sidecar；失败时只回滚本次新建的目标目录。保留源文件并在实际使用前核实 profile 内容。

legacy 模式以同一 `--db` 启动 Web 与 MCP 时，双方现在统一使用 `<db>.events.db`。
升级前停止旧 Web/MCP，保留记忆库及旧 sidecar 的完整停写备份。首次启动会将记忆库内的 prototype
事件与 sidecar 事件在一个事务中合并，并写入一次性完成标记。首次合并先核对全部已完成/待完成的遗忘屏障，
排除丢失原话证据的事件、受影响会话中无精确证据的副本、明确引用已抑制笔记的事件及其依赖反馈；
有独立保留证据的事实继续保留。同 ID 不同载荷返回冲突，目标事务不发布。
冲突时保留两份原文件并检查来源，不要删除一边来强行启动。完成后所有写入均使用 sidecar，不再从旧事件表
重复导入，避免遗忘后的旧事件复活；不要混用升级前仍写记忆库事件表的二进制。
Profile 模式继续使用自身的 `plane/events.db`，MCP 事件读写、反馈目标与投影统一限定到该 Profile scope。

## 审阅、修正与删除

- Web 详情页可查看转写证据、播放片段并纠正 segment 文本。提交携带预期 revision；并发版本冲突时草稿应保留，先重新检查当前版本再决定是否重试。修订会使依赖旧来源的派生内容过期；说话人绑定不会自动跨修订继承。
- Web 笔记草稿以当前认证代次隔离；退出、改密、退休或认证失效会清理缓存。新 ASR 原话到达时保持录音组件和未保存纠错/事实表单，刷新转写列表而不重建整个编辑组件。
- 说话人按录音内标签提议并由用户确认、拒绝或撤销；确认身份是人工审阅，不是自动识别。
- 时间线中如出现事实时间，区分事实适用时间（valid time）与系统记录时间（recorded time）。未知的旧时间不应推造；“某人报告了某事”不等于已验证该事实。录音时间不确定时应选宽泛音频范围，不要把缺失时间静默扩展为更大删除范围；系统当前时间也不等于事实发生时间。
- GUI 的逐条遗忘操作先显示预览和将清理的托管备份数量，再确认提交；预览版本变化时必须重看预览。遗忘会写入 tombstone / replay fence，清理托管的音频、索引及备份副本；清理未完成会显示 pending，需重试/等待完成，不能当作已完成。待处理遗忘与归纳抑制任务保存在服务端；重新登录后可在页面提示中继续重试。AI-note suppression（抑制）只阻止同一来源、同类 note 再出现，保留来源；它不是删除或遗忘事实。
- 托管目录之外的云端副本、手工导出和用户自管备份需另行清理。恢复 profile 时，`context-backup restore` 要求以停写且包含最新永久遗忘状态的可信 profile 根目录校验归档，拒绝早于遗忘屏障的备份。 [备份与恢复](productization/deployment.md#恢复)
- Web profile 选择器支持整体永久删除：在当前 profile 的登录界面调用 `POST /api/profiles/retire`，提交 profile 名称、同名确认和当前密码。删除先持久化 fence 并撤销会话，再清理本地 SQLite、事件库及托管目录；响应 `pending` 表示仍被 fence 阻止访问，可用同名和密码重试，只有 `complete` 表示托管清理已完成。已退休名称不能重新创建。不要通过重建旧 profile 或还原备份规避。

## 日常检索与归纳

Web 可通过 `--daily-search` 或 `local-start.sh` 的 `DAILY_SEARCH=1` 显式启用日常检索默认：混合检索、v2、RRF。该选项要求 `semantic-provider=openai`，不能用 hash/off 冒充真实语义。先启动本机 Qwen embedding 服务，并对同一 Profile 执行索引；索引为空时查询会如实报告缺口。

已有本机 embedding 服务时，配置示例为：

```sh
export EMBED_PROVIDER=local
export EMBED_ENDPOINT=http://127.0.0.1:8790/v1/embeddings
export EMBED_MODEL=Qwen/Qwen3-Embedding-0.6B
export EMBED_DIMS=1024
export EMBED_KEY_ENV=
export SEMANTIC_PROVIDER=openai
export SEMANTIC_ENDPOINT="$EMBED_ENDPOINT"
export SEMANTIC_MODEL="$EMBED_MODEL"
export SEMANTIC_DIMS="$EMBED_DIMS"
export SEMANTIC_KEY_ENV=
export SEMANTIC_INPUT_TYPE=1
export DAILY_SEARCH=1
bin/context-embed --profile home --profiles-root ./data/profiles \
  --provider openai --model-url "$EMBED_ENDPOINT" --model "$EMBED_MODEL" --dims "$EMBED_DIMS"
scripts/local-start.sh home
```

Profile 密码仍由当前进程的 `MEMORY_PROFILE_PASSWORD` 提供。启用前按部署指南停写备份；索引命令使用现有迁移 runner 升级数据库，真实 embedding 只写入该 Profile。字面搜索仍可用页面开关选择，`hybrid=0` 会保留明确关闭的选择；显式 v1/v3 URL 继续优先。带 topic 筛选的 v2 搜索自动改用 raw 融合以保持硬范围约束；显式 HTTP `fusion=rrf` 的非法组合仍返回错误。

手动跨会话归纳还需要可用 worker。可设置 `CONSOLIDATE_PI_PROVIDER` 为 Pi 中已有的 provider 名称、`CONSOLIDATE_MODEL` 为该 provider 已列出的模型，再启动 `local-start.sh`。可选 `CONSOLIDATE_PI_MODELS_FILE` 指定配置文件；worker 对应 flags 为 `--consolidate-pi-provider` / `--consolidate-pi-models-file`。选择 Pi 配置会启用真实归纳生成器；此时须让 `CONSOLIDATE_PROVIDER`、`CONSOLIDATE_ENDPOINT`、`CONSOLIDATE_KEY_ENV` 保持未设置，显式 `off` 也会触发互斥校验。未选择 Pi 时可独立使用 `CONSOLIDATE_PROVIDER/ENDPOINT/MODEL/KEY_ENV/TIMEOUT`。密钥命令不会被执行，模型只在启动时解析。

归纳注册、手动生成与每个范围的自动维护继续沿用当次同意门控。只设置模型不会自动建立范围或开启自动维护。迁入日常库前应检查历史队列；`WORKER_STAGES=embed,consolidate` 可让该实例只维护索引和归纳，保留尚未处理的旧提炼任务，后续按需恢复完整 stages。

当前本机已安装的用户级服务为 `recording-mcp-worldline.service`（Web/worker）和 `recording-mcp-embedding.service`（本机 embedding），随用户登录启动，健康端口分别为 8788、8789、8790，仅监听 loopback。已有该安装时可用以下命令查看或重启：

```sh
systemctl --user status recording-mcp-worldline.service recording-mcp-embedding.service
systemctl --user restart recording-mcp-worldline.service
journalctl --user -u recording-mcp-worldline.service -u recording-mcp-embedding.service -n 80 --no-pager
```

这些 unit 是当前工作站的已部署配置，不由仓库启动器自动安装。私有配置位于 `~/.config/recording-mcp/worldline.env`；本机已固定 Pi 配置文件路径，worker 只运行 `embed,consolidate`，未开启 ASR、旧提炼任务、独立简报润色或自动维护。embedding 通过项目共享 GPU 锁协调显存；`Wants=` / `After=` 与启动后的健康等待用于正常启动，模型服务中断后仍保留 Web 字面检索和来源读取。该锁不能协调未使用相同锁的其他 GPU 服务。

## 检索及验证边界

普通 Web 搜索页默认走 legacy/v1 字面检索（lexical）；日常 Web 显式启用 `--daily-search` 后默认 hybrid/v2/RRF。搜索模式与向量后端是不同配置：启用语义分支时，向量候选默认从 SQLite 存储的向量做 exact 扫描，日常 hybrid/v2/RRF 也可使用该后端。可选纯 Go HNSW sidecar 属实验功能，必须通过 `--semantic-index` 显式启用；sidecar 可重建，SQLite 仍是事实源。

不能仅凭一次查询的速度判断 ANN 合格：设计门槛为 exact-oracle recall@10 ≥ .95、recall@40 ≥ .98。见 [`local-v2-retrieval.json`](local-v2-retrieval.json) 和 [`local-v2-retrieval.md`](local-v2-retrieval.md)：100k 的一组设置 recall@10=.735、@40=.633，未过门槛；另一设置只在 10k 得到 1.0；1m ANN 结果未完成。因此不能声称规模 ANN 已达标。报告中的向量算法测量是**内存中合成向量**，不包括 SQLite 过滤、权威状态复核、sidecar 加载、Profile 生命周期或端到端 MCP 延迟；全链路性能未知，勿据此承诺响应时间。

本地 v2 浏览器状态以 [`local-v2-browser-results.json`](local-v2-browser-results.json) 为准：合成 profile 上的纠错重试与冲突合并、事实/归纳冲突、未编辑 sibling 保留、搜索空结果及命中详情、窄屏键盘、forget 完成和 profile retirement 均记录为 PASS。forget 验收来自真实 API 响应：POST 返回 200，tombstone 查询为 `complete`，被遗忘 turn 的 source 查询返回 404。归纳抑制也来自真实 API 响应：POST 返回 `200/complete`，目标归纳消失而来源仍返回 200。待清理列表刷新和 retry 控件使用浏览器脚本注入的合成 pending 条目验证界面恢复；服务端持久化 pending/retry 由独立后端测试覆盖。该报告只使用合成 fixture，当时真实 ASR、embedding/generator provider、云端与真实录音验证均为 `NOT_RUN`。后续真实来源检索、真实模型合成冒烟及日常 Profile 只读 UI/API 检查见 [最新验证记录](memory-highlights-context-brief-validation.md#日常接入2026-11-28)，不能将后续结果回填为早期报告已验证。

## 数据库迁移状态

当前 SQLite 最新迁移为 v28。v27 增加当前说话人映射，v28 为处理运行时元数据补齐退休围栏并增加 embedding 身份索引。升级前停止所有写入进程，使用 `context-backup` 在 profiles-root 外制作完整归档；启动后核对迁移日志和实际 `schema_migrations`。v26 起不可仅换回旧二进制执行遗忘、抑制或退休，回滚须使用完整停写备份。原本地 v2 迁移计划保留为历史，操作以 [部署与升级](productization/deployment.md#升级) 为准。

## 合成演示

要验证浏览器交互，使用 `make web-demo` 启动临时合成数据演示，不要连接实际 profile、已有 `data/`、真实 provider 或私人音频。合成材料只验证界面和技术流程，不代表对真实转写或事实的验证。
