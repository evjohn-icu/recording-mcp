# Memory Highlights / Context Brief 验证记录

下文 P0/P1 与最初 P2 验证仅使用临时 SQLite、合成转写、模拟 PCM 和临时 Profile。当时未读取真实录音或真实用户数据库。用户后来授权的真实来源只读诊断另见 [真实来源检索诊断](real-source-retrieval-diagnostic.md)，不与合成回归结果混同。

## 基线

- checkout/main/远端 main：ba43cad4193ab0f012b0d66f9f206f355ccf1fdf；开始时工作树干净。
- 分支：feat/memory-highlights-context-brief；迁移 v18 → v19。
- 此节记录 P0/P1 交付（691d186）；当时 P2 未实施。后续 P2 结果见文末补充。

## 测试先行记录

- 子代理先新增 `internal/contextbrief/brief_test.go`，执行 `go test ./internal/contextbrief`，因 Build/Request 等尚未实现而编译失败；测试提交 5633506。
- 子代理先新增 `internal/memory/highlights_test.go`，执行 `go test ./internal/memory -run 'TestHighlight' -count=1`，因 Highlight API 尚未实现而编译失败；测试提交 7473084。
- HTTP 契约测试提交 fb3ec79；首次执行被同期 memory 未完成符号阻塞，不能作为 HTTP 行为红灯证据。
- 后续安全回归及浏览器测试在实现迭代期间增加；不能声称所有测试都先于实现。

## 中间执行结果

- `go test ./internal/memory ./internal/contextbrief ./internal/app ./internal/web ./cmd/context-memory`：FAIL。memory 测试发现合成来源 ID 使用错误；MCP 精确工具清单需要增加两个只读工具。该次 app/web/contextbrief 通过，但不是最终全量结论。
- `python3 scripts/run-local-browser-tests.py --help`：PASS，确认支持 --skip-build、--artifacts、--browser。
- `openspec` 裸命令：环境未安装全局可执行文件；使用仓库可用 `npx openspec`。

最终命令结果将在验收完成后更新；未运行项目不得标记 PASS。

## 安全审查

独立 Luna 审查与主 Agent 集成审查均已进行；实际修复包括：

- 未知 Highlight 的错误映射由 500 修正为 404；跨 Profile 同 ID 不读取另一库。
- 读取标记时再次校验 tombstone；旧 attachment/revision 不展示原话，ambient 原话不进入结果。
- 请求删除/遗忘后清除 payload 摘要，保留最小重放拒绝标识；退休清理新表并保留退休屏障。
- 纯时间标记及带 turn 的 range 必须让全部重叠证据满足 Brief 硬范围，不能借一个范围内 turn 带入范围外备注。
- Brief 原来的全库待关联标记计数已移除，避免范围外标记改变范围内快照；note、link 和 highlight 查询按已选择来源收窄。
- 新增两独立 SQLite 连接的 CAS 回归，先观察到 SQLITE_BUSY 失败（测试提交 d985143），再通过事务开始时预取写锁修复；重复三轮专项测试通过。
- 新增 Profile 清理测试发现 annotation_history 外键清理顺序问题，现先清历史再清 conversations。
- 录音遗忘合成链路检查托管备份删除、SQLite/WAL 中备注明文不残留、账本摘要为空。
- API 错误不回显备注和原话；新代码不记录私密正文。没有新增依赖、事件队列、向量数据库或自动确认事实路径。

## 测试过程中的已知波动

一次全量普通测试与浏览器/构建并行时，既有 `TestWorldlineMutationVersionIsAtomicAcrossServiceInstances` 返回 SQLITE_BUSY。随后该原有测试连续 10 次独立复测通过；没有删除、放宽或跳过它的断言。此项波动与新 Highlights 的两连接 CAS 回归分别记录，不以专项通过替代全量结果。

## 范围与限制

- P0/P1 验收时 P2 为 NOT_IMPLEMENTED；后续已补充，详见文末。确定性正式基线仍无模型依赖。
- 真实私人录音、真实用户数据库、外部模型质量和云端部署：NOT_RUN，本次未接触。
- Brief 保留当前原话及已保存的矛盾线索，不自动判定真伪；没有新的真值引擎。
- 单次音频最多 120 秒；范围内来源读取有 5000 轮次保护上限，超出明确标记截断。字节预算可返回带标记的短摘录。
- 迁移只在合成临时数据库验证，不能宣称真实用户数据库已升级。旧二进制不理解新表的遗忘规则，不应用于 v19 数据库的隐私清理。

## 最终验证结果

| 实际命令 | 结果 |
| --- | --- |
| `make spec-validate` | PASS：10 项 OpenSpec，57 场景映射；保留仓库原有 workflow.no-tdd-inference pending |
| `go test ./...` | PASS：最终完整重跑通过；过程中一次既有并发测试失败见上文 |
| `go test -race ./...` | PASS：最终完整重跑通过 |
| `go vet ./...` | PASS |
| `make build web` | PASS |
| `cd web && npm run typecheck` | PASS |
| `python3.14 scripts/run-local-browser-tests.py --skip-build --browser /usr/bin/google-chrome` | PASS：15 项新功能检查，以及既有 local-v2 / worldline / processing 套件 |
| `python3 -m unittest discover -s scripts -p 'test_browser_runner.py' -v` | PASS：3 项；既有测试提示未关闭 socket 的 ResourceWarning，不影响退出状态 |
| `go test ./internal/app -run TestWorldlineMutationVersionIsAtomicAcrossServiceInstances -count=10` | PASS：10 次独立复测 |
| `go test ./internal/memory -run TestHighlightCASAcrossIndependentStoreConnections -count=3` | PASS：跨连接写锁修复后重复验证 |
| `git diff --check` | PASS |
| `git diff --name-only ba43cad -- contracts/ingest-v1/` | PASS：无输出，冻结契约无修改 |

浏览器报告（全部为合成数据）：`/tmp/recording-browser-k66799kt/highlights-brief-browser-results.json`，包含 15 项 PASS 与空 page_errors。最终重复构建的浏览器目录为 `/tmp/recording-browser-9ahvyh7o`；15 项新功能报告保存在仓库 `docs/evals/highlights-brief-browser.json`。

两个 OpenSpec 变更各 5/5 个实施任务完成；未归档，便于审阅。运行方式、API/MCP 与升级说明见 `docs/memory-highlights-context-brief.md`。所有实现与测试均在 feature branch 提交，未合并 main、未推送远端。

## 文件清单

A 表示新增，M 表示修改；不包含生成的 bin/web/dist 或临时浏览器 Profile。

```text
M	README.md
M	cmd/context-memory/main.go
M	cmd/context-memory/main_stdio_test.go
M	cmd/context-memory/main_test.go
A	docs/evals/highlights-brief-browser.json
A	docs/memory-highlights-context-brief-validation.md
A	docs/memory-highlights-context-brief.md
A	internal/app/highlight_audio.go
A	internal/app/highlight_audio_test.go
A	internal/app/highlights.go
A	internal/app/highlights_brief_integration_test.go
M	internal/app/worldline.go
A	internal/contextbrief/brief.go
A	internal/contextbrief/brief_scope_test.go
A	internal/contextbrief/brief_test.go
M	internal/contextbuild/scope.go
M	internal/memory/forget.go
M	internal/memory/forget_profile.go
A	internal/memory/highlights.go
A	internal/memory/highlights_test.go
M	internal/memory/transcript_correction.go
M	internal/memory/turnscope.go
A	internal/migrations/highlights.go
A	internal/migrations/highlights_test.go
M	internal/migrations/migrations.go
M	internal/migrations/migrations_test.go
M	internal/migrations/processing_runtime_test.go
M	internal/migrations/profile_retirement.go
A	internal/projection/note_input.go
M	internal/web/audio.go
A	internal/web/highlights.go
A	internal/web/highlights_brief_test.go
M	internal/web/server.go
A	openspec/changes/2026-10-25-context-brief/.openspec.yaml
A	openspec/changes/2026-10-25-context-brief/design.md
A	openspec/changes/2026-10-25-context-brief/proposal.md
A	openspec/changes/2026-10-25-context-brief/specs/context-brief/spec.md
A	openspec/changes/2026-10-25-context-brief/tasks.md
A	openspec/changes/2026-10-25-memory-highlights/.openspec.yaml
A	openspec/changes/2026-10-25-memory-highlights/design.md
A	openspec/changes/2026-10-25-memory-highlights/proposal.md
A	openspec/changes/2026-10-25-memory-highlights/specs/memory-highlights/spec.md
A	openspec/changes/2026-10-25-memory-highlights/tasks.md
M	openspec/test-map.json
A	scripts/highlights-brief-browser.py
M	scripts/run-local-browser-tests.py
M	web/src/App.tsx
A	web/src/api/brief.ts
A	web/src/api/highlights.ts
M	web/src/api/types.ts
M	web/src/components/AudioBar.tsx
A	web/src/components/HighlightPanel.tsx
A	web/src/pages/BriefPage.tsx
M	web/src/pages/DetailPage.tsx
```

## P2 增量验证（2026-10-25）

起点为干净工作树 `691d186`，继续同一 feature branch。增量 OpenSpec 为 `openspec/changes/2026-10-25-brief-polish-experience/`。不追加迁移，schema 仍为 v19。

### 测试先行与中间结果

- 应用层 consent/default-off/snapshot 测试先执行 `go test ./internal/app -run TestBriefPolish -count=1`：FAIL（缺少新符号），测试提交 `3aae0c1`；实现后 PASS。
- Web 测试 `go test ./internal/web -run TestBriefPolishRoutesConsentAndCSRF -count=1`：FAIL（新 config 路由 404），测试提交 `5b8b938`；注册路由后 PASS。
- 配置测试 `go test ./cmd/context-web -run TestBriefPolisherConfigurationIsExplicit`：FAIL（缺少配置函数），测试提交 `30f0e95`；实现后 PASS。
- 适配器第一轮符号缺失红灯由子代理执行；证据成员校验补测确实失败（接受不在 brief 的 evidence），再修复通过。对无效引用的负例已改为有效 proposed 状态，避免被错误状态提前拦截而掩盖引用校验。
- 主 Agent 增加 `TestPolishRejectsSupersededOrUnavailableEvidence`，先观察到接受 superseded 证据的 FAIL，补充当前状态校验后 PASS；随后修正合成 fixture 补齐有效 current 状态，并执行普通/race 测试通过。
- 真实响应省略空范围数组导致导出失败的回归已补齐；格式和异步 UI 修改并非每项都有实现前失败测试。Highlights UI 最初直接修改后 typecheck，没有声称它完成了测试先行。
- 首轮浏览器新增 P2 检查通过，既有复制检查失败：脚本测试精简下载后未恢复详细模板，旧断言要求「来源说明」。修正脚本状态，不删除旧断言。
- 误用 `python3 -m unittest discover -s scripts -p 'test_local_browser_runner.py'`：NO TESTS RAN（退出 5），不计 PASS。改用实际文件 `test_browser_runner.py` 后 3 个测试 PASS（既有 unclosed socket ResourceWarning 仍存在）。

### 已执行命令

| 命令 | 结果 |
| --- | --- |
| `make spec-validate` | PASS：11 items，63 scenarios；仅既有 workflow.no-tdd-inference pending |
| `go test ./...` | PASS |
| `go test -race ./...` | PASS |
| `go vet ./...` | PASS |
| `make build web` | PASS |
| `go test -race ./internal/contextbrief` | PASS：最后的 current 状态补强后重新执行 |
| `go vet ./internal/contextbrief` | PASS：最后的补强后重新执行 |
| `cd web && npm run typecheck` | PASS |
| `cd web && node --experimental-strip-types --test src/api/brief-markdown.test.mjs` | PASS：4/4 |
| `python3.14 -m unittest discover -s scripts -p 'test_browser_runner.py'` | PASS：3/3，含既有 ResourceWarning |
| `git diff --check` | PASS |

全量 Go 命令在最后补强前已通过；补强后追加该包 ordinary/race/vet，并重建 context-web。全部数据都是合成输入，浏览器模型端点为 loopback 假服务。

### P2 专项安全审查

独立子代理与主 Agent 均审查；验证调用前后重建快照，修订/遗忘时不发布旧候选；另一 Profile 的私密标记不进入模型输入；确认 speaker binding 与硬范围仍由原 Builder 强制。候选只接受原 entry 的完整 current evidence 集合，状态仅 proposed；不写 Memory/Worldline、不保留隐私缓存。客户端不能传端点、正文或 Profile 切换参数。端点/密钥只由启动配置控制，默认关闭、逐次同意、禁重定向、超时和大小上限，错误不含模型响应正文。UI 草稿在 CAS 冲突时保留，显式查看新版后重试；保存中禁用本条编辑，避免清除新输入。Markdown 对不可信文本转义，候选与原简报分开。

未变更 ingest-v1，未新增依赖。结构校验不能证明模型文字真实，故候选需人工核对；外部模型质量/真实服务互通、真实用户数据与部署为 NOT_RUN。没有独立性能调优项目，取消过期请求和资源预算属于本次体验改进。复制或明确发送给外部服务的内容不能由本地遗忘撤回。


### P2 浏览器最终结果

`python3.14 scripts/run-local-browser-tests.py --skip-build --browser /usr/bin/google-chrome`：PASS，退出 0。Highlights/Brief 21/21，page_errors=[]；其余已有 local-v2、Worldline、processing-poll 浏览器流程均完成。最终目录 `/tmp/recording-browser-d_cp6yl_/`，机器可读结果已更新到 `docs/evals/highlights-brief-browser.json`。首轮 20/21 的脚本状态问题保留在 `/tmp/recording-browser-bf24rnqh/`。假模型第二次故意返回 503 用于验证降级，非外部模型调用。

新增检查包含：标签筛选空态与服务器冲突信息、未同意前模型调用数为零、同意后独立 proposed 候选可展开证据、模型失败不改变确定性内容、精简/详细文件真实下载。原有音频、转写修订、重新关联和永久遗忘断言保留且通过。

### P2 文件清单

- `cmd/context-web/brief_polish.go`
- `cmd/context-web/brief_polish_test.go`
- `cmd/context-web/main.go`
- `docs/evals/highlights-brief-browser.json`
- `docs/memory-highlights-context-brief-validation.md`
- `docs/memory-highlights-context-brief.md`
- `internal/app/brief_polish.go`
- `internal/app/brief_polish_safety_test.go`
- `internal/app/brief_polish_test.go`
- `internal/app/service.go`
- `internal/contextbrief/polish.go`
- `internal/contextbrief/polish_test.go`
- `internal/web/highlights.go`
- `internal/web/highlights_brief_test.go`
- `openspec/changes/2026-10-25-brief-polish-experience/.openspec.yaml`
- `openspec/changes/2026-10-25-brief-polish-experience/design.md`
- `openspec/changes/2026-10-25-brief-polish-experience/proposal.md`
- `openspec/changes/2026-10-25-brief-polish-experience/specs/brief-polish/spec.md`
- `openspec/changes/2026-10-25-brief-polish-experience/tasks.md`
- `openspec/test-map.json`
- `scripts/highlights-brief-browser.py`
- `scripts/run-local-browser-tests.py`
- `web/src/api/brief-markdown.test.mjs`
- `web/src/api/brief-markdown.ts`
- `web/src/api/brief.ts`
- `web/src/components/HighlightPanel.tsx`
- `web/src/pages/BriefPage.tsx`
- `web/src/styles.css`

## Pi 配置与真实模型接入补充

用户授权复用已有 Pi 配置。只检查模型端点/模型名与鉴权是否存在，不输出密钥；没有读取 Pi 会话、私人录音、真实 Profile 或数据库。之前 NOT_RUN 的「真实服务互通」已由以下合成验证补齐；真实私人资料/部署仍未执行。

- `go test ./cmd/context-web -run TestBriefPolisherPiConfigUsesOnlyExplicitProvider` 首次 FAIL：未实现的配置函数；实现后普通与 race 通过。
- `python3 -m unittest discover -s scripts -p 'test_local_start.py'` 首次 FAIL：启动脚本未转发新标志；修复后 4/4 PASS。原有退出传播/清理断言保留。
- `go test ./cmd/context-web`、`go test -race ./cmd/context-web`、`go vet ./cmd/context-web`：PASS。
- `go build -o bin/context-web ./cmd/context-web`：PASS。
- `python3.14 scripts/verify-brief-polish-live.py --pi-provider nexusdock-lt --model gpt-6-luna`：PASS，7/7 检查：确定性生成、显式同意、真实模型返回、证据闭集与 proposed、快照未变、候选证据展开、无页面异常。
- 产物：`/tmp/recording-brief-live-xs0lbiwr/`；报告复制到 `docs/evals/brief-polish-live.json`。测试服务已停止。

本增量只更改模型启动配置，未修改 schema、默认模型行为或候选状态；不重复宣称跑过新的全量测试。最后一轮全量结果见 P2 前文，本增量执行上述相关测试与 spec 校验。额外文件：`scripts/verify-brief-polish-live.py`、`docs/evals/brief-polish-live.json`；修改 `cmd/context-web/brief_polish.go`、`cmd/context-web/brief_polish_test.go`、`cmd/context-web/main.go`、`scripts/local-start.sh`、`scripts/test_local_start.py`、`.env.example` 及运行文档/OpenSpec。

独立审查发现 Pi API 模式未过滤；先增加 `TestBriefPolisherPiRejectsUnsupportedProtocol` 观察 FAIL，再拒绝非兼容 API 模式（包含模型级覆盖），普通/race/vet 与启动脚本 4 项测试复测 PASS。现有已实测的 Responses gateway 仍经 chat-completions 路径调用，未宣称实现 Responses wire。

协议校验补强后的最终真实模型浏览器复测同样 7/7 PASS，退出 0；最终产物 `/tmp/recording-brief-live-8zx9d_ei/`，报告已同步到 `docs/evals/brief-polish-live.json`。

## 跨会话归纳实施验证

本次只使用临时 SQLite、合成转写、合成 generator 与 loopback 假模型；未访问真实资料库或录音，未调用外部模型。测试在实现过程中分批补充，不能据此声称全部测试都先于实现。运行过程发现迁移重复应用缺少 `IF NOT EXISTS`、默认预算规范化错误和抑制测试夹具缺少标题，均修正后验证。

| 实际命令或场景 | 结果 |
| --- | --- |
| `go test -count=1 ./internal/consolidate ./internal/contextbrief ./internal/migrations ./internal/generate ./internal/memory -timeout 180s` | PASS：153 项，含生成期间来源变化/删除/租约失效、坏引用、空结果、关联原地改写、同会话精确遗忘、自动扫描公平性、v25 升级与退休屏障 |
| `go test -count=1 ./internal/process ./internal/app ./cmd/context-worker` | PASS：207 项，含归纳心跳往返、能力上报和 off 自动入队门控 |
| `make spec-validate` | PASS：17 项结构校验、297 个场景映射；保留 `CE04-A3-07`、`CE04-C3-07`、`workflow.no-tdd-inference` 的既有 pending；CLI 仍报告部分 requirement 过长警告 |
| 临时程序执行真实 `bin/context-worker --db <新建临时库> --stages consolidate --consolidate-generator synthetic --allow-synthetic --embed-provider off --once` | PASS：Create → Enqueue → 实际 worker → ready/proposed；修改来源后 Current 返回 stale 且无旧正文。初轮暴露日志把 `worker.ErrFinalized` 误记 failed，修正后再次执行显示 done；临时程序已删除 |
| `go test -count=1 ./internal/web ./cmd/context-web ./cmd/context-memory -timeout 180s` | Web、context-web 和 context-memory 首轮发现 4 个清单/夹具问题；修正后 `go test -count=1 ./cmd/context-memory` 35 项通过，Web 套件与 MCP 入口通过最终浏览器和专项验证 |
| `go test -count=1 ./cmd/context-memory` | PASS：35 项，含真实 stdio、列表无正文、按 ID 现场失效复核、nil 服务拒绝与 20/100 条列表预算 |
| `make build` | PASS：全部 Go 程序构建完成 |
| `npm --prefix web run typecheck && make web` | PASS：TypeScript、npm ci、Vite 正式构建 |
| `npm --prefix web run typecheck && npm --prefix web run build && python3 scripts/run-local-browser-tests.py --skip-build --browser /usr/bin/google-chrome` | PASS：现有合成 Profile 套件全部通过；新增跨会话归纳套件 13 项通过、页面错误 0，覆盖注册、同意门控、实际 worker 生成 proposed、来源核对、来源编辑后 stale 隐藏、自动维护重算、并发版本冲突和刷新采纳 |

最终浏览器产物保留在 `/tmp/recording-browser-7ia13_i6/`，归纳套件报告为 `/tmp/recording-browser-7ia13_i6/consolidation-suite/consolidation-synthetic-browser.json`；全部数据为一次性合成 Profile。

真实 worker 合成报告保留在 `/tmp/recording-consolidation-cli-1731351673/cli-smoke.json`，不包含真实用户资料。`TestConsolidationCleanupRequiresProcessCapability` 使用未注册函数的独立 `sqlite.Driver` 验证旧写路径 fail-closed：Commit/Resume/CompleteForget、BeginRetirement、Purge（含空匹配 DELETE）和 Suppress 均拒绝；失败事务回滚，当前连接仍可执行清理。此验证没有假设新 `migrations.Apply` 能约束旧二进制。

### 聚合审查修正验证

复核延迟反馈后，修正仍存在的详情响应竞态、列表失败空状态、自动维护同意复用、MCP 单项包装、来源说明转义和队列取消重排问题；已经完成的迁移/遗忘屏障及旧浏览器问题没有重复修改。

- `go test -count=1 ./internal/consolidate ./internal/memory ./internal/web ./cmd/context-memory -timeout 180s`：PASS，188 项。新增回归覆盖等价请求别名与完成状态、不同快照不共享活动任务、版本变化取消后的同来源重排、删除重建不复用旧任务、已完成 attempt 的敏感载荷清理、恶意换行/伪 header 来源说明的编码往返。
- `npm --prefix web run typecheck && npm --prefix web run build`：PASS。
- `go build -o bin/context-worker ./cmd/context-worker` 与 `go build -o bin/context-web ./cmd/context-web`：PASS。
- 独立 `scripts/consolidation-synthetic-browser.py`：PASS，16 项，页面错误 0。新增检查自动维护同意重置、列表 HTTP 500 不显示空列表、延迟 A 的真实详情响应后切换 B 仍保持 B；使用两个临时合成注册，并对列表故障和响应延迟作受控注入。真实生成、来源编辑失效、自动重算和双会话版本冲突仍通过。

本轮报告：`/tmp/consolidation-review.Ib7Skf/consolidation-suite/consolidation-synthetic-browser.json`。未重复执行已通过的完整浏览器 runner 或仓库全量测试；本轮未访问真实用户数据或外部模型。

### 自动维护关闭与扫描交错

自动扫描改走专用入队路径：入队写事务重读开关与版本，并重建/比较扫描时的快照和来源指纹；失配时返回未入队，不写 processing_jobs、consolidation_requests 或 last_job/fingerprint。手动请求沿用原入口。

`TestAutoEnqueueRechecksScanSelection` 确定性交错扫描读取与用户修改：先保存选中的注册与快照，再关闭自动维护（或关闭后重新开启、修改来源），然后调用扫描使用的自动入队路径，断言任务/请求行均为 0 且入队状态未改变；关闭后显式手动请求仍能入队。无测试专用生产 hook。

实际执行 `go test -race -count=1 ./internal/consolidate -timeout 120s`：PASS，34 项。只使用临时合成数据库；本轮无前端变更，未重复浏览器或全仓检查。

## 真实来源小规模试用（2026-11-28）

### 数据口径

- 对象为一个真实主 Profile（原 schema17）：47 会话、47 录音、7233 轮次、6176 notes，原始 embedding 为 0。历史库 schema12 计数相同、未合并，本轮只在主 Profile 口径下运行，不能据此宣称全部历史库已同等评测。
- 原库以 SQLite `mode=ro`/`query_only` 只读检查，再 backup 到权限 0700 的临时目录；升级到 v26、全部归纳与读取都在该临时副本上完成。未读取音频，未在原库运行迁移或 context-eval。
- 全部场景结束后再次核对，主来源库主文件 SHA-256 与测试前一致，schema 仍为 17，embedding 仍为 0；来源修改场景只改临时副本。
- 生成使用既有用户配置的真实模型端点（非 synthetic generator），只发送封闭选中条目，不发送音频或整库内容。本文档只写匿名聚合结果，不含用户正文、标识、问题或私有路径。

### 显式范围与预算

三组显式注册范围均使用预算 MaxItems=24、MaxEvidence=48、MaxBytes=32768，最终 status 均为 ready：

| 范围 | 注册范围 | eligible turns | selected turns | selected notes | entries | 入模证据会话 | truncated | 生成条数 | 耗时 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| A | 94 个 topic IDs | 44 | 21 | 0 | 21 | 4 | true（omitted turns 23、omitted notes 558） | 3 | 15.13s |
| B | 5 个 topic IDs | 10 | 10 | 5 | 15 | 3 | false | 1 | 11.10s |
| C | 2 个 conversation IDs | 1418 | 24 | 0 | 24 | 2 | true（omitted turns 1394） | 0 | 10.01s |

- 范围 C 返回 0 条摘要：模型未给出空结果原因。这只能记录为该预算下此范围的一次空返回，不能当成"全量来源无可总结内容"的证明。
- 语料背景（聚合口径）：全库共 36 个有转写会话，其中 7 个尚无 notes；distinct note summaries 6010；7233 条原始转写中 2562 条少于 8 字、中位 12 字。短片段与上下文不足处不做推断，不猜测说话者身份。

### 结构核验与已知缺陷

- 4 条非空摘要的全部引用条目都在各自封闭选中集合内，分别跨 3、2、2、3 个不同会话，assertion_state 均为 proposed。这是结构核验，不证明语义全部准确。
- 主代理逐条对照正文与引用，发现范围 A 其中 1 条存在措辞补全与引用漏项：摘要提及的某连接方式未完整落入该条选中的引用中，该条不可称全部准确。其余 3 条未见同类缺陷。

### 真实来源检索对照

固定 SHA256 种子按会话选取当前非 ambient speech turn（长度 80–500 字符且 ≥40 汉字，18 片段/18 会话）。模型生成问题因引用校验失败整批作废、未进入计分；随后按原片段逐条核对编写 17 个自然问句，剔除 1 个纯数数片段。问题由助手根据来源编写，不是用户人工金标，也没有负相关性标注；指标为 target-source hit@k，不是正式相关性 recall。未按结果调整参数。

调用现有 `contextbuild.Build`，所有配置使用 `retrieval_version=v2`、MaxItems=12、MaxBytes=65536、IncludeRawEvidence=true，无话题范围或 recency。hash 与 Qwen 各有完整 13409 项索引（7233 turns + 6176 notes）。真实 embedding 为本地 Qwen3-Embedding-0.6B，revision `97b0c614be4d77ee51c0cef4e5f07c00f9eb65b3`，1024 维、float16、max_length=512、query/document 角色指令开启；不向外部发送整库做 embedding。

| 配置 | 目标来源 hit@1 | 目标来源 hit@5 | 目标来源 hit@12 |
| --- | --- | --- | --- |
| lexical / raw | 10/17 | 13/17 | 13/17 |
| hash / raw | 9/17 | 13/17 | 13/17 |
| hash / RRF | 3/17 | 7/17 | 12/17 |
| Qwen / raw | 10/17 | 13/17 | 13/17 |
| Qwen / RRF | 13/17 | 16/17 | 16/17 |

85 次构建均完成。此次未配置 decision reranker 和 evidence assessor，全部明确返回 `degraded=true`，原因均为 `decision rerank not configured; deterministic assembly; evidence assessor not configured`；这是相同下游条件下的召回/融合对照，不是完整 v2 模型链路验收。Qwen 两种融合的 17 次结果都携带 semantic 来源。执行顺序和 embedding 缓存未控制，不据单次时延作性能结论。

Qwen+RRF 将 3 个 raw 前 12 条未命中的目标带到第 3、2、1 位；剩余一问虽未返回指定目标片段，但召回了同会话内容相近的建议，仍需相关性复核。小样本支持这一配置的探索价值；hash+RRF 明显退化，不能外推为所有 provider 的收益，默认 raw 与 v1+hash 保持不变。

### 共享候选补召回

两个真实会话分别调用现有 `pipeline.BuildCuratorInput`，比较不配置语义与完整 Qwen 索引；未调用模型确认或写入关联裁决。

| 样本 | 词法候选话题 | 加语义后候选话题 | 新进入/被替换话题 | 词法证据 | 加语义后证据 | 加语义后 truncated |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 60 | 60 | 19/19 | 87 | 93 | true |
| 2 | 60 | 60 | 18/18 | 93 | 120 | true |

两次 semantic_status 均为 ready。抽样能找到有用的跨会话候选，也能看到无关叙述进入候选、部分原有相关候选被挤出；固定预算下不是单纯增加相关条目。未建立相关性金标，不报告候选 precision/recall；本轮没有用真实决策模型验收世界线建议裁决质量。

### 来源失效与实际执行范围

在副本中修改一条已被真实归纳引用的原始 turn，现有 `consolidate.Current` 返回 `stale=true` 且 `result=nil`，旧正文被隐藏。临时 Go 入口实际调用 `Create → Enqueue → process.Claim → Handler.Execute → Current`，三组真实模型任务完成；检索 85 次、候选 4 次、来源修改失效场景均完成。入口源码已删除，原话、问题、引用和数据库副本均不进入仓库；本文是一次探索性观察记录，不是冻结的可重复发布门禁。

本轮实际执行 `make spec-validate`：17 项通过、0 失败；297 个场景的映射结构有效，3 项明确保留为待执行自动检查，映射不证明覆盖充分或测试先后。README 的 32 个本地文档链接及锚点检查通过。本轮未重复此前已记录的 Go 全套、Web 构建或浏览器检查。


## 日常接入（2026-11-28）

本轮经用户明确要求，把能力接入既有日常 Profile。先停写创建完整 Profile 归档，归档置于受管备份目录、权限 0600；再由现有 `context-embed` / migration runner 将主库从 v17 升到 v26，为 7233 turns 与 6176 notes 建立完整 13409 项本机 Qwen 索引。旧的 705 个 extract 队列任务保留；日常 worker 显式运行 `embed,consolidate`，未消费历史提炼任务。

新增 `context-web --daily-search` 与 `local-start.sh DAILY_SEARCH=1`，只在显式配置真实 embedding 时启用。该部署的 capabilities 宣告 v2/RRF，Web 缺省使用混合检索；普通部署和 MCP 仍保持原默认。主题筛选、切换 v1/v3 和 `hybrid=0` 不携带不合法 RRF 组合，HTTP 显式非法请求仍返回 400。浏览器中明确关闭混合后刷新仍关闭。

归纳 worker 可经显式 `--consolidate-pi-provider` / `--consolidate-pi-models-file` 复用既有模型；简报润色使用同一个安全配置解析器，日常服务未启用独立润色。模型密钥未写入仓库、unit 或命令行；不执行命令型密钥。注册和每个范围的自动维护未自动建立或开启。

实际执行与结果：

- `go test -race -count=1 ./internal/generate ./internal/app ./internal/web ./cmd/context-web ./cmd/context-worker -timeout 180s` 首轮发现新增测试的变量作用域和充分性 JSON 类型错误；修正后 `./internal/web ./cmd/context-worker` 回归中又发现错误路径附带返回值的无关断言，已改为验证缺少 provider 时不会读取不存在的配置文件。`./internal/generate`、`./internal/app`、`./cmd/context-web` 首轮通过，`./internal/web` 后续通过，`./cmd/context-worker` 其余 40 项及修正后的专项均通过。未把首轮失败写成整条命令通过。
- `go build -o bin/context-web ./cmd/context-web` 与 `go build -o bin/context-worker ./cmd/context-worker` 通过。
- `node --test web/src/api/retrieval-version.test.mjs` 最终 13 项通过；新增显式 RRF URL 与 topic/v1/v3/关闭混合的交叉回归先失败，修正解析优先级后通过。`npm --prefix web run typecheck`、`npm --prefix web run build`、`bash -n scripts/local-start.sh`、`python3 -m unittest scripts.test_local_start -v`（6 项）通过。
- `make spec-validate`：17 项通过，297 个场景的映射结构有效；既有 3 个 pending 自动检查保持如实记录。用户级 systemd units 校验通过，运行文档 40 个本地链接/锚点有效。
- 在独立临时合成 Profile 上以真实本机 Qwen 和保存的真实归纳模型运行浏览器：9 项通过、页面错误 0。覆盖裸搜索默认 v2/RRF、真实索引参与、topic 筛选修正陈旧 RRF URL、显式 v1/v3、关闭混合后刷新、生成同意门控，以及保存的 Pi 模型产生 1 条 proposed 摘要且自动维护仍关闭。截图仅含合成资料。

用户级日常服务通过 `recording-mcp-worldline.service` 管理 Web/worker，并随用户登录启动本机 embedding 服务；仅监听 loopback。embedding 使用项目共享 GPU 锁。模型服务是弱依赖，故障时保留 Web 字面检索和来源读取；没有把检索模型故障扩大为整个 Web 不可用。该锁只能协调使用相同锁的项目进程，不能约束独立的第三方 GPU 服务。

实际主 Profile 的已认证 HTTP 搜索返回 RRF、64 条语义候选和 20 个预算内结果。`trace.semantic.indexed` 在当前实现表示本次查询命中数，不是全库索引行数；全库 13409 项由数据库独立核对。未配置 decision reranker / evidence assessor，结果仍明确标记 degraded，不声称完整模型链路或充分性已验收。日常服务不自动开启 ASR 上传或历史候选提炼。

真实日常 Profile 已通过浏览器登录，搜索页默认混合/v2、跨会话归纳面板可见、页面错误 0，未保存私人页面截图。Web 8788、worker 8789、embedding 8790 三个健康端点均返回 200；实时能力报告归纳可用。主库注册数仍为 0，未代用户建立范围、发送真实来源做归纳或开启自动维护。


### 日常启动接线回归补充

`scripts.test_local_start` 补充 Pi 选择时省略隐式 generator flag、显式 generator 仍交 worker 冲突校验、指定 stages 只传 worker、日常开关只传 Web 的回归，并隔离宿主的模型和阶段变量。向测试进程故意注入冲突的 `DAILY_SEARCH` / `WORKER_STAGES` / embedding / consolidation 环境后运行 `python3 -m unittest scripts.test_local_start -v`，10 项通过；全部使用临时合成程序和配置。

日常私有环境显式固定 Pi models.json 路径，服务重启成功。对实际进程参数核验：worker 使用该固定路径和 `embed,consolidate`；embedding 使用共享 GPU 锁。已认证能力仍宣告日常检索，归纳心跳 enabled/available 均为 1，注册数仍为 0。未新增模型调用或自动维护范围。

### 运行文档全面同步（2026-11-28）

本轮仅同步文档及环境样例，共 26 份 Markdown 与 `.env.example`：README、MCP/HTTP 契约入口、检索默认与融合、共享策展输入、世界线、归纳与 Pi 配置、本机/容器/GPU 部署及 v26 升级回滚。修正早期 Web“不支持转写纠错”、处理链路当前 v23、旧工具计数与索引口径；区分普通/MCP 默认与日常 Web、原生启动器变量与 Compose 实际转发能力。历史报告补充当前入口，原始指标、FAIL/NOT_RUN 与未完成计划不改写。

实际执行：Eval 临时校验器检查上述 26 份 Markdown 的本地链接与标题锚点，首次发现部署文档中的两处跨目录路径错误，修正后 170 个链接/锚点全部有效；`bash -n .env.example` 退出 0；`make spec-validate` 退出 0，OpenSpec 17 项通过、297 个场景映射结构有效。原有 requirement 长度警告及 CE04-A3-07、CE04-C3-07、workflow.no-tdd-inference 三个 pending 自动检查仍保留。映射不证明覆盖质量、执行或测试先行。

未运行 Go/Web 测试、构建、浏览器或真实模型；未访问 Profile、私人录音或密钥，未更改运行服务、冻结 ingest-v1、默认检索行为及自动维护范围。

### 文档默认语义与服务关系修正

全面同步提交 `3cf6bc9` 推送后，审阅指出三处仍有歧义的说明，本轮追加修正，不改写已推送历史。普通 Web 搜索页默认走 legacy/v1 字面检索（lexical），日常模式才默认 hybrid/v2/RRF；hash/raw 指普通混合检索入口的 provider/融合默认，SQLite exact 与可选 ANN 则是语义分支的后端配置。README、Web、本地 v2、检索及 MCP 运行说明同步区分这三个层次。

会话记忆入口同时澄清：当前 `context-memory` 在同一 MCP 服务注册记忆和事件工具；早期 `recording-mcp` 仍可独立运行，才需要不同客户端服务名。对应数据库 schema 会自动迁移，但旧事件记录不会因此转换为会话转写与记忆。

修正后重新执行 Eval 临时链接校验：26 份 Markdown、170 个本地链接/锚点全部有效。此次仅改文字，没有重跑应用测试、浏览器、模型或 OpenSpec；前段 OpenSpec 结果属于全面同步时的实际执行记录，不代表本次另行运行。

### README 与 Decision 示例补充修正

后续审阅指出 README 仍残留“精确检索仍为默认”和“v19 升级”，现改为普通 Web 字面检索、显式日常 hybrid/v2/RRF 与当前 v26 升级。处理手册中的命令示例统一连接其实际展示的 `127.0.0.1:8799` Decision 沙盒；如改用 8765 真实服务，须同时修改 worker URL。首个评估示例显式使用 `--generator off`，注释说明仅记录覆盖、不产候选或入队候选发布；下一例显式配置 OpenAI 生成器。

实际执行 Eval 临时校验：提取处理手册的命令块交给 `bash -n`，语法通过；解析命令参数，两个 worker 的 Decision URL 均匹配沙盒地址 8799，首个 worker 的 generator 为 off；26 份 Markdown 的 170 个本地链接/锚点再次通过。未启动这些示例、调用模型或访问示例中的数据路径，语法与参数一致性检查不代表完整端到端运行。
