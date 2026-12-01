# 会话记忆实验实现

这个实现将分析后的录音转写、话题和带证据的讨论记录保存到 SQLite，再通过 MCP 查询。它用于验证从真实沟通到可追溯记忆的完整流程。接口带有 `experimental: true`，尚未实现 Context Layer 0.1 草案的全部契约。

## 保存内容

每场沟通保存录音标识、来源哈希、逐句文字、录音内的时间位置、局部说话人标签、主题和讨论记录。讨论记录区分观察、建议、请求、约束和意向；这几种记录不会自动生成承诺或已验证事实。

说话人的真实身份默认为未知。分片内相同的编号不能证明跨片或跨录音身份相同。缺少的时间保持为空，录音绝对时间不从文件名推断。上游 ASR 的分片末句可能略超分片结束位置；实验实现允许最多 5 毫秒的分片结束容差并保留原值，整段录音边界仍需合法。话题和摘要是对转写的解释，使用前应查看所引用的原话。

下述旧 `import-conversation` 导入排除空白文字和已标记的重叠重复句，但不改写来源文件。记录以稳定 ID 保存；同一批来源重放不重复插入，同 ID 内容变化会报冲突。`apply_annotations` 可修订派生记忆并保留历史；转写分片可通过 `supersedes_revision` 替换，Web 也支持带预期 revision 的完整 segment 纠错。旧修订保留为审计历史，其派生记忆标记 stale 并入队重算；是否执行取决于 worker 与阶段配置。供应商无关输入和完整工具列表见 [运行说明](context-layer-runtime.md)，Profile、纠错与遗忘操作见 [本机使用说明](local-v2.md)。

## 构建与导入

在项目根目录运行：

```sh
make build
./bin/import-conversation \
  --db ./data/context-memory.db \
  --transcript ./data/full-transcription/transcript.json \
  --annotations ./data/full-transcription/annotations.json \
  --run ./data/full-transcription/run.json
```

这里的输入路径表示使用者自己的本地分析产物，不随代码公开分发。`transcript.json` 来自录音分析步骤；`run.json` 保存来源和处理信息；`annotations.json` 包含会话标题、摘要、主题、讨论记录及其原话引用。导入命令本身不会调用语音服务或语言模型。

## MCP 查询

启动独立服务：

```sh
./bin/context-memory --db ./data/context-memory.db
```

客户端配置模板见 [context-memory.json](../examples/context-memory.json)，使用前替换绝对路径。

| 工具 | 用途 |
| --- | --- |
| `list_topics` | 发现已导入的话题 |
| `query_context` | 按关键词、话题、会话或局部说话人筛选；明确指定 `include_turns` 才检索原话 |
| `get_conversation_context` | 查看一场沟通的记录，可显式包含原话并分页 |
| `get_context_item` | 展开一条记录及其引用的原话证据 |
| `build_context` | 有预算的上下文包；可显式选择 v2、融合策略与真实语义 provider，响应保留 trace、来源和降级信息 |
| `get_current_context` | 从当前证据确定性投影人物、话题、承诺等对象及冲突；候选不会自动变为确认事实 |
| `list_highlights` / `build_context_brief` | 当前 Profile 的记忆重点和显式范围确定性简报 |
| `get_decision_trail` | 人工复核、历史候选及来源失效状态组成的决策轨迹 |
| `list_consolidations` | 无 ID 返回归纳注册元数据；指定 ID 返回经过当前来源复核的单条 View，来源变化时隐藏旧正文 |

各工具的精确输入由 MCP `tools/list` 公布；完整记忆家族为 23 个工具（18 只读、5 写入），同一二进制还注册 8 个事件原型工具。旧查询使用 `limit/offset` 分页；`build_context`、简报等入口有各自的字节预算，但尚未实现草案要求的统一 ContextEnvelope、快照游标和通用双时间查询协议。`get_current_context` 已支持确定性状态推导，不能将其误写为完全不支持状态。

`search_memory` / `query_context` 的关键词检索是字面匹配；`build_context` 可选语义召回，普通 MCP 默认 v1＋离线 hash/raw。worker 的 embed 阶段可增量建索引，`context-embed` 也可为已有库一次性建立索引；查询与索引必须使用相同 provider/model/dimensions。日常 Web 可显式启用 v2＋真实 embedding＋RRF，配置不会改变 MCP 默认。话题合并和自动人物身份确认尚未实现，身份只来自人工确认的 speaker binding。

`query_context` 与条目展开会校验 stale、来源修订、话题和环境音等附加信息；元数据查询失败或已存话题 JSON 损坏时返回错误，不把“无法核实”解释为 current 或空来源。没有来源附件的旧导入记录仍可正常读取，合法的空元数据不属于故障。

跨会话归纳通过 Web 显式注册与同意，再由独立配置的 consolidate worker 生成；结果始终为 `proposed`，MCP 仅提供只读入口，不自动参与检索或确认事实。配置与 HTTP 契约见 [记忆重点与上下文简报](memory-highlights-context-brief.md#跨会话归纳)。

## 与既有代码的关系

当前 `context-memory` 在同一 MCP 服务中注册记忆家族与事件原型工具，通常只需配置这一个服务。`recording-mcp` 二进制仍保留为早期事件原型入口；若另行运行它，应使用不同的客户端服务器名称区分工具契约。事件平面与会话记忆保留各自的数据布局：Profile 模式分别使用 `plane/events.db` 与 `db/context-memory.db`。打开数据库时会运行对应的 schema migration runner；这不表示会把旧事件原型记录转换或导入为会话转写与记忆。

SQLite 数据库、真实转写、录音以及真实注释文件均放在被忽略的 `data/` 目录。公开分发规则见 [公开发布约定](publication.md)。
