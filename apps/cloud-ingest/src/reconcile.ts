// cron 回收（wrangler.toml [triggers] 17 3 * * *）：
//   1) 删除超过 EVENT_RETENTION_DAYS 的事件行；
//   2) 回收超过 24h 且没有 manifest 的 R2 孤儿音频，保留零字节标记用于条件重传；
//   3) 清理 1h 前的 rate_counters 固定窗口。

import type { Env } from "./index";

const ORPHAN_GRACE_MS = 24 * 60 * 60 * 1000;
const RATE_WINDOW_MINUTES = 60;

export async function runReconcile(env: Env): Promise<void> {
  const now = new Date();

  const parsed = Number.parseInt(env.EVENT_RETENTION_DAYS ?? "30", 10);
  const retentionDays = Number.isFinite(parsed) && parsed > 0 ? parsed : 30;
  const eventCutoff = new Date(now.getTime() - retentionDays * 24 * 60 * 60 * 1000).toISOString();
  await env.DB.prepare("DELETE FROM events WHERE created_at < ?").bind(eventCutoff).run();

  // R2 孤儿：对象存在但 chunks.r2_key 无对应行，且上传时间超过宽限期。
  let cursor: string | undefined = undefined;
  for (;;) {
    const page = await env.AUDIO.list(cursor === undefined ? {} : { cursor });
    for (const object of page.objects) {
      const uploaded = object.uploaded.getTime();
      if (object.size === 0 || now.getTime() - uploaded <= ORPHAN_GRACE_MS) continue;
      // R2 timestamps have millisecond resolution. Include a millisecond of margin
      // in both the claim and the R2 cutoff so the listed generation is eligible.
      const cutoff = uploaded + 1;

      // Fence this generation against manifest commits before touching its bytes.
      // Repeating the claim also resumes collection after a worker interruption.
      const claim = await env.DB.prepare(
        "INSERT INTO orphan_gc(r2_key, uploaded_through_ms) SELECT ?, ? WHERE NOT EXISTS " +
          "(SELECT 1 FROM chunks WHERE r2_key = ?) ON CONFLICT(r2_key) DO UPDATE SET " +
          "uploaded_through_ms = MAX(orphan_gc.uploaded_through_ms, excluded.uploaded_through_ms)",
      ).bind(object.key, cutoff, object.key).run();
      if (claim.meta.changes === 0) continue;

      // R2 delete has no generation precondition. A late collector may replace only
      // an object at or below its own claim, even after a retry restored identical PCM.
      await env.AUDIO.put(object.key, new Uint8Array(0), {
        onlyIf: { uploadedBefore: new Date(cutoff), secondsGranularity: false },
      });
    }
    if (!page.truncated) break;
    cursor = page.cursor;
  }

  const currentWindow = Math.floor(now.getTime() / 60_000);
  await env.DB.prepare("DELETE FROM rate_counters WHERE window_start < ?").bind(currentWindow - RATE_WINDOW_MINUTES).run();
}
