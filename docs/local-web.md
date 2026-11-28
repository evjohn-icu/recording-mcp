# 本地 Web 浏览器运行手册

本地 Web 服务是一个默认绑定且只允许 loopback 的浏览器界面，使用 `context-web` 的实际参数：

- `--db`：SQLite memory database；默认 `data/context-memory.db`；
- `--audio-dir`：只允许服务该目录下的 `.pcm` 文件，默认 `data/synced-audio`；
- `--addr`：监听地址，默认 `127.0.0.1:8788`；
- `--web-dir`：已构建的前端目录，默认 `web/dist`；
- `--semantic-provider`：`off`、离线确定性的 `hash`，或需要凭据的 `openai`。

另有 profile 模式：`--profile <name>`（可配 `--profiles-root`，缺省 `data/profiles`）启用受密码保护的
本地 profile，数据库、音频与事件平面都放在 profile 目录内；它与 `--db`/`--audio-dir` 互斥。Docker 部署
即使用该模式，备份与恢复也按 profile 布局走，见下文。

本手册覆盖 legacy 单库与 Profile 两种模式。日常 Profile 的创建、迁入与启动见 [本机使用说明](local-v2.md)；记忆重点、确定性简报、独立模型润色和跨会话归纳见 [简报运行说明](memory-highlights-context-brief.md)。普通 Web 搜索页默认走 legacy/v1 字面检索（lexical），混合检索需显式开启；此时混合检索的默认语义 provider 为 hash、融合为 raw。显式启用日常检索后，搜索页才默认 hybrid/v2/RRF，配置见下文。

## 合成演示（推荐的首次检查）

```sh
make build
make web
make web-demo                 # 127.0.0.1:8788
# make web-demo PORT=8790     # 换一个 loopback 端口
```

`scripts/web-demo.sh` 只接受一个可选端口参数。它总是在 `/tmp` 下 `mktemp -d`，并把
`context-eval` 指向这个新目录中的数据库；脚本不接受数据库或 data 目录参数，也不会
删除、重置或打开已有 `data/`。`context-eval` 本身会重建传入的 `--db` 路径，因此这
个“只允许新路径”的约束是有意的。脚本会打印：

- `SYNTHETIC DATA ONLY` 标签；
- synthetic SQLite、PCM 目录和 eval report 的绝对路径；
- synthetic fixture 中实际的 `source_attachments` provider `recording_id` 和
  `device_id` 映射；
- `context-web` 的启动日志。

PCM 是 Python 标准库生成的确定性 16 kHz、单声道、s16le 原始 PCM。脚本根据数据库中
每个录音的真实 `global_start_ms`/`global_end_ms` 留出尾部，再写入 `sync_recordings`
的 `stitched_path`；因此演示中的播放 offset 有效。它不是实际录音，也不能证明 ASR
质量。`context-eval` 已经直接完成合成摄入、修订、notes、pipeline、链接和离线 hash
索引，不需要 worker。

启动日志会打印类似下面的随机 bootstrap 地址：

```text
context-web: open http://127.0.0.1:8788/#token=<single-use-token> (single use, 10 min)
```

将完整 URL 粘贴到本机浏览器。token 只交换一次，10 分钟后失效；不要把 token 写入
文档或脚本，也不要用 `--addr 0.0.0.0` 暴露服务。停止演示只会停止该演示进程；脚本
打印的临时目录会保留，便于检查，确认不再需要后可手动删除。

## 使用已有本地库

已有库不要经过 `context-eval`，也不要使用 `make web-demo` 的 synthetic 路径。构建
前端和 Go 二进制后，显式启动 loopback 服务：

```sh
make build
make web
bin/context-web \
  --db data/context-memory.db \
  --audio-dir data/synced-audio \
  --addr 127.0.0.1:8788 \
  --web-dir web/dist \
  --semantic-provider hash
```

`context-web` 启动时运行内置 migration runner，当前 SQLite 版本为 v26。升级前停止 Web、worker、同步及其他写入进程并备份完整 Profile；迁移不需要手工 SQL。v26 新增归纳数据及清理 capability 屏障，旧二进制不能执行其遗忘、抑制或退休清理。升级与回滚要求见 [部署手册](productization/deployment.md#升级)，不要用 synthetic eval 升级已有库。

worker 是另一个生命周期：真实摄入需要时，在单独终端按实际 generator 配置运行
`bin/context-worker --db data/context-memory.db ...`。启动 Web 不会隐式启动 worker，
合成演示也不需要它。

### 日常检索与归纳

`context-web --daily-search` 要求 `--semantic-provider openai`，并将该 Web 的默认搜索设为混合检索、v2、RRF。先为同一 Profile 使用相同 provider/model/dimensions 建立真实 embedding 索引；启动器的完整配置见 [日常检索与归纳](local-v2.md#日常检索与归纳)。该开关不改变 MCP 或普通部署的默认值。

页面遵循服务端 capabilities，保留显式 v1/v3 URL 和 `hybrid=0`。带主题筛选、v1/v3 或关闭混合时会清除不适用的 RRF 请求；HTTP 显式传入非法 `fusion=rrf` 组合仍返回 400。缺 reranker/assessor 时响应如实标记 degraded；`trace.semantic.indexed` 是本次查询命中数，不是全库索引数。检索机制与限制见 [混合检索](hybrid-retrieval.md)。

跨会话归纳需要独立配置的 worker，注册范围、手动生成和开启自动维护均在“上下文简报”页操作。配置模型不会自动注册范围或授权自动维护；每条结果始终是待核对的 `proposed`，来源变化时隐藏旧正文。日常实例可用 `WORKER_STAGES=embed,consolidate` 保留历史提炼任务；此时不会自动消费 extract、curate 或 worldline 阶段。Web 可选简报润色另行配置，不随归纳模型开启。

## 数据与操作边界

### 删除录音只删除音频

`recording.deleted` 的同步事件会删除本地录音分块并把 `sync_recordings.state` 设为
`deleted`。它**只影响音频可用性**：转写 turns、revision 历史、notes、证据和派生
记忆保留。Web 上对应的录音/片段会显示 `deleted`，播放接口返回 410，并提示“录音已
删除（转写与归纳保留）”。删除音频不会抹除审计证据，也不是删除会话或记忆的操作。

### 转写修订与说话人复核

详情页支持纠正整个 segment 的文字并提交新 transcript revision。请求携带预期 revision，冲突时保留草稿；旧 revision 留作历史，依赖它的派生内容失效。入口为 `GET /api/turns/{id}/transcript-source` 与 `POST /api/conversations/{id}/recordings/{recordingID}/segments/{segmentID}/correction`，不直接覆盖旧 turns。note summary 修订是另一条操作路径。

说话人标签按录音内的 revision 提议并由人工确认、拒绝或撤销，确认不会跨新 revision 自动继承，也不代表跨录音自动识别身份。操作及遗忘语义见 [审阅、修正与删除](local-v2.md#审阅修正与删除)。

### 备份：单库 SQLite backup 的适用范围

本节适用于上面的 legacy 单库模式（`--db data/context-memory.db`）。这套数据除了 memory 数据库，还有事件
平面 `data/context-memory.db.events.db`（`--db` 路径加 `.events.db` 后缀）和 `--audio-dir` 下的 PCM；
下面的 Python 备份只覆盖 memory 数据库本身。

不要用 `cp` 在数据库仍有 WAL 写入时复制单个 `.db` 文件。可以先停写入进程，或使用
SQLite online backup API 创建一致副本：

```sh
mkdir -p /absolute/path/backups
python3 - /absolute/path/data/context-memory.db \
  /absolute/path/backups/context-memory-$(date +%Y%m%d-%H%M%S).db <<'PY'
import sqlite3
import sys

source = sqlite3.connect(sys.argv[1])
destination = sqlite3.connect(sys.argv[2])
try:
    with destination:
        source.backup(destination)
finally:
    destination.close()
    source.close()
PY
```

单库副本只用于崩溃安全副本与文件级检查，**不是**可恢复部署的完整备份：

- 不含事件平面与音频 PCM。只恢复 `.db` 后，`sync_recordings.stitched_path` 指向的音频文件不会随之恢复，
  播放会报音频缺失；事件平面也不随库回滚，两边可能不一致。
- 恢复一个旧的 `.db` 副本没有任何遗忘屏障校验：永久遗忘之前拍的副本会把已遗忘的录音与内容原样带回来。
  需要考虑遗忘屏障的恢复必须走 profile 布局的 `context-backup restore`（见下）。
- `context-web` 当前没有只读启动模式，`memory.Open` 启动时运行内置 migration runner；打开副本做“检查”
  也可能触发迁移，不要把这一步当作只读校验。

若数据库属于 profile 布局（`--profile`/`--profiles-root` 运行，或 Docker 部署），数据位于
`<profiles-root>/<profile>/db/context-memory.db`，音频在 `<profile>/audio/`，事件平面在
`<profile>/plane/events.db`。这种布局的完整备份/恢复/校验走 `context-backup`（备份要求停写并显式传
`--confirm-writers-stopped`，恢复以停写的受信 live root 校验遗忘屏障），命令、恢复前置条件与错误码见
[docs/productization/deployment.md](productization/deployment.md)。`context-backup verify` 适用于 profile
布局（未完成遗忘或损坏音频引用会被拒绝），对 legacy 单库布局会因找不到 profile 数据库而失败。

备份文件应有严格的本地权限，并在恢复演练中验证副本能被程序打开。备份不包含云端 R2/D1 的远端生命周期操作；
那些部分按 [docs/cloud-deploy.md](cloud-deploy.md) 的流程另行备份。

## 发布、回滚与证据口径

1. 发布前停止所有写入进程并做带时间戳的完整备份。Profile 布局使用 [部署手册](productization/deployment.md#升级) 的 `context-backup` 归档；legacy 模式需同时保全 memory SQLite、事件平面与音频，上面的单库副本不足以恢复部署。记录 binary、`web/dist` 和 loopback 端口。
2. 停止旧进程后替换 binary/前端并启动，以 `/healthz` 及对应的 Profile 登录或 legacy bootstrap token 检查。启动时检查迁移日志与实际 schema 版本。
3. 回滚前核对 schema 与清理能力兼容性，不能只换回旧 binary。v26 的清理 capability 会阻止旧程序执行遗忘、抑制和退休；需要数据库恢复时，只使用经过最新遗忘屏障校验的完整备份。不要用 synthetic DB 或历史单库副本覆盖当前资料。
4. 记录结果时区分真实证据：合成 eval、合成正弦 PCM 和 loopback UI 检查不能替代
   真实 ASR、真实云端、Android 真机或生产数据验证。没有相应日志/设备/凭据的项目
   必须标为 `NOT_RUN`，不能因为合成演示通过就写成 PASS；例如真实 ASR 准确率、真实
   Cloudflare 部署、真机行为和公网暴露检查均应在没有证据时保持 `NOT_RUN`。


早期 Web 交付记录见 [local-web-verification.md](local-web-verification.md)，本地 v2 验证见 [local-v2-verification.md](local-v2-verification.md)，日常接入、真实模型及跨会话归纳的最新证据见 [简报验证记录](memory-highlights-context-brief-validation.md)。各报告的 PASS/FAIL/NOT_RUN 限于其记录的版本与执行范围。
