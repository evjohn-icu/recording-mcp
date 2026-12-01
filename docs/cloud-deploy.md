# Cloudflare 采集服务部署（apps/cloud-ingest）

ingest-v1 服务：Cloudflare Workers + D1（元数据/事件日志）+ R2（PCM 音频）。契约见 [contracts/ingest-v1/README.md](../contracts/ingest-v1/README.md)；本文件只讲部署与运维。

## 本地开发（wrangler miniflare，无需 Cloudflare 账号）

```sh
cd apps/cloud-ingest
npm ci
npx wrangler d1 migrations apply recording-mcp-ingest --local   # 包括 0002_orphan_gc.sql
cp .dev.vars.example .dev.vars    # ADMIN_TOKEN / PAIRING_PEPPER 本地值
npx wrangler dev --port 8787      # 本地模式；--persist-to <dir> 可隔离状态
curl -s localhost:8787/healthz    # {"status":"ok","version":"ingest-v1",...}
```

本地测试：`npm test`（vitest + @cloudflare/vitest-pool-workers，跑在 workerd 内直连本地 D1/R2）。`test/persistence.test.ts` 通过受控存储交错覆盖并发上传、finish / 删除竞争及删除事务回滚；`test/vectors.test.ts` 重放跨语言冻结向量。

## 生产部署

```sh
npx wrangler d1 create recording-mcp-ingest     # 把返回的 database_id 填入 wrangler.toml
npx wrangler r2 bucket create recording-mcp-audio
npx wrangler d1 migrations apply recording-mcp-ingest --remote
npx wrangler secret put ADMIN_TOKEN             # 管理面 Bearer（未设置时管理路由一律 404）
npx wrangler secret put PAIRING_PEPPER          # 配对码哈希盐：sha256(pepper + ":" + code)
npx wrangler deploy                             # cron "17 3 * * *" 随部署生效
```

首次使用：`POST /v1/admin/sync-tokens` 签发 sync token（明文仅显示一次），`POST /v1/admin/pairing-codes` 签发设备配对码（TTL ≤ 3600 s，一次性）。撤销：`POST /v1/admin/devices/{id}/revoke` / `POST /v1/admin/sync-tokens/{id}/revoke`，撤销后请求返回 `401 token_revoked`。

## 运行参数

| 项 | 默认 | 调整方式 |
| --- | --- | --- |
| 事件保留 | 30 天 | `[vars] EVENT_RETENTION_DAYS`；cron 每日清理 |
| chunk 上传限速 | 300 次/分/设备 | 代码常量（D1 固定窗口 rate_counters） |
| JSON 端点限速 | 120 次/分/token | 同上 |
| pair / admin | 10 / 60 次每分 | 同上 |
| 单块上限 | 5 MiB；JSON 64 KiB | `413 payload_too_large` |
| 故障注入 | 关 | `[vars] ENABLE_DEBUG_FAULTS`，**生产必须为 "0"** |

## 备份与恢复

- D1：`npx wrangler d1 export recording-mcp-ingest --remote --output backup.sql`（建议每日，配合 cron）。
- R2：对象键 `owners/{owner}/recordings/{recording_id}/chunks/{seq:08d}.pcm`，可用 R2 提供的生命周期/复制规则做异地副本。
- 事件日志过期后消费端游标失效：`GET /v1/sync` 返回 `410 cursor_expired + min_available_cursor`，消费端走 `GET /v1/sync/recordings` 全量快照重建（`context-sync` 已内置该恢复路径）。
- 孤儿音频（R2 已写、D1 未落且上传超过 24 h）由 cron 回收。`0002_orphan_gc.sql` 新增每个对象的回收时间上界；回收以条件写入零字节标记释放音频内容，上传重试在提交时核对上界并恢复对象，防止迟到的回收操作删除已确认音频。升级服务前先应用该迁移。

## 删除与隐私边界

- `DELETE /v1/recordings/{id}`：先原子提交 tombstone 与 deleted 事件，再尽力删除 R2 分块对象；下载返回 `404`。数据库事务失败时保留音频并返回错误，客户端可原样重试。
- 消费端（`context-sync`）收到 `recording.deleted` 后删除本地音频副本与分块记录。
- **已派生的记忆数据（turns/笔记/嵌入）不随录音删除回溯清除**——审计边界，v1 明确不做级联遗忘。
- 日志不记录 token、配对码与音频内容。

## 状态一致性说明

chunk 提交顺序：R2 条件创建或校验已有相同字节 → `db.batch()` 在录音仍接受上传时原子写 manifest + 事件 → 200 durable ACK。并发相同内容只保存一次，异内容返回 `409 conflict_checksum`，不得覆盖已确认的音频；故障后原样重试可补齐未提交的 manifest。

finish 在 D1 提交时重新核对录音状态与完整 manifest，校验 `seq 0..total_chunks-1` 无缺口、`SUM(sample_count)` 和全部 offset 连续（包括末块）。只有状态转换成功才产生 finished 事件；录音已删除则返回 `404`，不同完成汇总返回 `409`。上传在 finish / 删除之后提交时不得再追加 manifest 或 committed 事件。
