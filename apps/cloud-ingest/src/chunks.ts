// 音频分块上传（契约 §4.4）：校验 → R2 put → D1 batch(manifest + event) → durable ACK。
// 200 仅在 R2 对象、manifest 行、事件行三者全部持久化后返回（契约 §5 durable ACK）。

import type { Env } from "./index";
import { ApiError, isRfc3339, isSha256Hex, json } from "./errors";
import { authenticate, base64UrlDecode, requireRole, sha256Hex } from "./auth";
import { MAX_CHUNK_BODY_BYTES, RATE_LIMITS, rateLimit, readBodyWithLimit } from "./limits";
import { eventStatement } from "./recordings";
import { FAULT_FAILING_SQL, debugFault } from "./debugfaults";

const MAX_SEQ = 9_999_999;

// R2 key 模板（契约冻结）：owners/{owner}/recordings/{recording_id}/chunks/{seq:08d}.pcm
export function r2Key(owner: string, recordingId: string, seq: number): string {
  return `owners/${owner}/recordings/${recordingId}/chunks/${String(seq).padStart(8, "0")}.pcm`;
}

function parseSeq(text: string): number {
  if (!/^\d{1,7}$/.test(text) || Number(text) > MAX_SEQ) {
    throw new ApiError("validation_failed", "seq must be an integer in [0, 9999999]");
  }
  return Number(text);
}

interface ChunkMeta {
  sample_offset: number;
  sample_count: number;
  duration_ms: number;
  content_sha256: string;
  recorded_at: string | null;
}

function parseChunkMeta(request: Request): ChunkMeta {
  const header = request.headers.get("x-chunk-meta");
  if (!header) throw new ApiError("validation_failed", "missing X-Chunk-Meta header");
  let parsed: unknown;
  try {
    parsed = JSON.parse(new TextDecoder().decode(base64UrlDecode(header)));
  } catch {
    throw new ApiError("validation_failed", "X-Chunk-Meta must be base64url(JSON)");
  }
  if (typeof parsed !== "object" || parsed === null) {
    throw new ApiError("validation_failed", "X-Chunk-Meta must decode to a JSON object");
  }
  const meta = parsed as Record<string, unknown>;
  if (typeof meta.sample_offset !== "number" || !Number.isInteger(meta.sample_offset) || meta.sample_offset < 0) {
    throw new ApiError("validation_failed", "sample_offset must be a non-negative integer");
  }
  if (typeof meta.sample_count !== "number" || !Number.isInteger(meta.sample_count) || meta.sample_count < 1) {
    throw new ApiError("validation_failed", "sample_count must be a positive integer");
  }
  if (typeof meta.duration_ms !== "number" || !Number.isInteger(meta.duration_ms) || meta.duration_ms < 1000 || meta.duration_ms > 90000) {
    throw new ApiError("validation_failed", "duration_ms must be an integer in [1000, 90000]");
  }
  if (!isSha256Hex(meta.content_sha256)) {
    throw new ApiError("validation_failed", "content_sha256 must be 64 lowercase hex chars");
  }
  if (meta.recorded_at !== undefined && meta.recorded_at !== null && !isRfc3339(meta.recorded_at)) {
    throw new ApiError("validation_failed", "recorded_at must be RFC3339 or null");
  }
  return {
    sample_offset: meta.sample_offset,
    sample_count: meta.sample_count,
    duration_ms: meta.duration_ms,
    content_sha256: meta.content_sha256,
    recorded_at: meta.recorded_at === undefined ? null : (meta.recorded_at as string | null),
  };
}

export async function handlePutChunk(request: Request, env: Env, recordingId: string, seqText: string): Promise<Response> {
  const principal = await authenticate(request, env);
  requireRole(principal, "device");
  await rateLimit(env, `chunk:${principal.deviceId}`, RATE_LIMITS.chunkPutPerMinute);

  const seq = parseSeq(seqText);
  const meta = parseChunkMeta(request);
  const body = await readBodyWithLimit(request, MAX_CHUNK_BODY_BYTES);

  if (body.byteLength !== meta.sample_count * 2) {
    throw new ApiError("validation_failed", `body is ${body.byteLength} bytes, expected ${meta.sample_count * 2}`);
  }
  const expectedMs = meta.sample_count / 16;
  if (Math.abs(meta.duration_ms - expectedMs) > 20) {
    throw new ApiError("validation_failed", `duration_ms ${meta.duration_ms} deviates more than 20ms from ${expectedMs}`);
  }
  const checksum = await sha256Hex(body);
  if (checksum !== meta.content_sha256) {
    throw new ApiError("validation_failed", "content_sha256 does not match body bytes");
  }

  const key = r2Key(principal.owner, recordingId, seq);
  const ack = { seq, state: "committed", r2_key: key, checksum, durable: true };
  const checkRecording = async (afterPut: boolean): Promise<Response | null> => {
    const row = await env.DB.prepare(
      "SELECT r.state, c.sha256 FROM recordings r LEFT JOIN chunks c " +
        "ON c.owner = r.owner AND c.recording_id = r.recording_id AND c.seq = ? WHERE r.owner = ? AND r.recording_id = ?",
    ).bind(seq, principal.owner, recordingId).first<{ state: string; sha256: string | null }>();
    if (!row || row.state === "deleted") {
      if (afterPut) await env.AUDIO.delete(key);
      throw new ApiError("recording_not_found", "recording does not exist for this owner");
    }
    if (row.sha256 !== null) {
      if (row.sha256 === checksum) return json({ ...ack, duplicate: true });
      throw new ApiError("conflict_checksum", "chunk already committed with different content");
    }
    if (row.state === "complete") {
      // Terminal state and no manifest row: no later request can commit this key.
      if (afterPut) await env.AUDIO.delete(key);
      throw new ApiError("validation_failed", "recording is already complete; new chunks are rejected");
    }
    return null;
  };
  const existing = await checkRecording(false);
  if (existing) return existing;

  const fault = debugFault(request, env);
  let stored = await env.AUDIO.put(key, body, {
    onlyIf: new Headers({ "If-None-Match": "*" }), sha256: checksum,
  });
  if (!stored) {
    const raced = await checkRecording(true);
    if (raced) return raced;
    // Resume a prior R2-only write. Older objects predate the stored SHA-256 checksum.
    const object = await env.AUDIO.head(key);
    if (!object) throw new ApiError("internal", "chunk object disappeared during upload");
    if (object.size !== 0) {
      let storedSha = object.checksums.toJSON().sha256;
      if (!storedSha) {
        const legacy = await env.AUDIO.get(key);
        if (!legacy || legacy.version !== object.version) throw new ApiError("internal", "chunk object changed during upload");
        storedSha = await sha256Hex(new Uint8Array(await legacy.arrayBuffer()));
      }
      if (storedSha !== checksum) throw new ApiError("conflict_checksum", "chunk object already exists with different content");
    }
    const fence = await env.DB.prepare("SELECT uploaded_through_ms FROM orphan_gc WHERE r2_key = ?")
      .bind(key).first<{ uploaded_through_ms: number }>();
    if (object.size === 0 || (fence && object.uploaded.getTime() <= fence.uploaded_through_ms)) {
      // A zero-byte marker is never valid PCM. Replace it (or refresh the same
      // bytes claimed by an interrupted collector) only if its ETag still matches.
      stored = await env.AUDIO.put(key, body, { onlyIf: { etagMatches: object.etag }, sha256: checksum });
      if (!stored) {
        const committed = await checkRecording(true);
        if (committed) return committed;
        throw new ApiError("internal", "chunk object changed during recovery");
      }
    } else {
      stored = object;
    }
  }
  if (fault === "r2-after-write") throw new ApiError("internal", "injected fault: r2-after-write");

  // 第 2 步：D1 batch 原子写 manifest 行 + 事件行。
  const now = new Date().toISOString();
  const payload = {
    seq,
    sample_offset: meta.sample_offset,
    sample_count: meta.sample_count,
    bytes: body.byteLength,
    duration_ms: meta.duration_ms,
    content_sha256: checksum,
    r2_key: key,
  };
  const statements = [
    env.DB.prepare(
      "INSERT INTO chunks(owner, recording_id, seq, sample_offset, sample_count, bytes, duration_ms, sha256, r2_key, uploaded_at) " +
        "SELECT owner, recording_id, ?,?,?,?,?,?,?,? FROM recordings WHERE owner = ? AND recording_id = ? AND state = 'recording' " +
        "AND NOT EXISTS (SELECT 1 FROM orphan_gc WHERE r2_key = ? AND uploaded_through_ms >= ?) " +
        "ON CONFLICT(owner, recording_id, seq) DO NOTHING",
    ).bind(seq, meta.sample_offset, meta.sample_count, body.byteLength, meta.duration_ms, checksum, key, now,
      principal.owner, recordingId, key, stored.uploaded.getTime()),
    eventStatement(env, principal.owner, "chunk.committed", recordingId, seq, payload, now),
    env.DB.prepare("DELETE FROM orphan_gc WHERE r2_key = ? AND changes() = 1").bind(key),
  ];
  if (fault === "d1-manifest") statements[0] = env.DB.prepare(FAULT_FAILING_SQL);
  if (fault === "d1-event") statements[1] = env.DB.prepare(FAULT_FAILING_SQL);
  const [manifest] = await env.DB.batch(statements);
  if (manifest.meta.changes === 0) {
    const raced = await checkRecording(true);
    if (raced) return raced;
    throw new ApiError("internal", "chunk manifest was not committed");
  }

  // 第 3 步：全部落定后才响应（response-drop 注入点在提交之后）。
  if (fault === "response-drop") throw new ApiError("internal", "injected fault: response-drop");
  return json(ack);
}
