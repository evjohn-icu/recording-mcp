import { createExecutionContext, env } from "cloudflare:test";
import { expect, it, vi } from "vitest";
import tone from "../../../contracts/ingest-v1/vectors/pcm_1s_440hz.json";
import silence from "../../../contracts/ingest-v1/vectors/pcm_1s_silence.json";
import worker, { type Env } from "../src/index";
import { runReconcile } from "../src/reconcile";
import {
  BASE, VERSION_HEADERS, chunkMetaHeader, createRecording, decodeBase64, deleteRecording, errorCodeOf,
  eventCount, finishRecording, getRecording, jsonObjectOf, pairDevice, putChunk, type Device,
} from "./helpers";

const pcm = decodeBase64(tone.pcm_base64);

// Only the foreground request gets this wrapper. Finish the competing request before
// forwarding the selected storage operation, keeping both requests on real bindings.
function beforeOperation<T extends object>(binding: T, method: keyof T, interleave: () => Promise<void>): T {
  let used = false;
  return new Proxy(binding, {
    get(target, key) {
      const value = Reflect.get(target, key, target);
      if (typeof value !== "function") return value;
      if (key !== method) return value.bind(target);
      return async (...args: unknown[]) => {
        if (!used) {
          used = true;
          await interleave();
        }
        return Reflect.apply(value, target, args);
      };
    },
  });
}

async function recording() {
  const dev = await pairDevice();
  const id = crypto.randomUUID();
  expect((await createRecording(dev, id)).status).toBe(201);
  return { dev, id };
}

function fetchWith(dev: Device, path: string, init: RequestInit, bindings: Partial<Env>) {
  const headers = new Headers(init.headers);
  headers.set("authorization", `Bearer ${dev.token}`);
  headers.set("x-ingest-version", VERSION_HEADERS["x-ingest-version"]!);
  return worker.fetch(new Request(`${BASE}/v1/recordings/${path}`, { ...init, headers }),
    { ...env, ...bindings }, createExecutionContext());
}

function upload(dev: Device, id: string, seq: number, bindings: Partial<Env>, vector = tone) {
  return fetchWith(dev, `${id}/chunks/${seq}`, {
    method: "PUT", body: decodeBase64(vector.pcm_base64),
    headers: { "content-type": "application/octet-stream", "x-chunk-meta": chunkMetaHeader(seq * 16000, 16000, 1000, vector.content_sha256) },
  }, bindings);
}

it.each(["before delete", "before manifest commit"])("preserves durable audio when orphan collection races a retry %s", async (pause) => {
  const { dev, id } = await recording();
  const key = `owners/default/recordings/${id}/chunks/00000000.pcm`;
  expect((await putChunk(dev, id, 0, pcm, tone.content_sha256, { fault: "r2-after-write" })).status).toBe(500);
  const orphan = await env.AUDIO.head(key);
  expect(orphan).not.toBeNull();

  vi.useFakeTimers({ toFake: ["Date"] });
  try {
    vi.setSystemTime(orphan!.uploaded.getTime() + 25 * 60 * 60 * 1000);
    let during: Response | undefined;
    let collected = false;
    if (pause === "before delete") {
      const retryDuringCollection = async () => {
        during = await putChunk(dev, id, 0, pcm, tone.content_sha256);
      };
      const AUDIO = beforeOperation(beforeOperation(env.AUDIO, "put", retryDuringCollection), "delete", retryDuringCollection);
      await runReconcile({ ...env, AUDIO });
    } else {
      const DB = beforeOperation(env.DB, "batch", async () => {
        await runReconcile(env);
        collected = ((await env.AUDIO.head(key))?.size ?? 0) === 0;
      });
      during = await upload(dev, id, 0, { DB });
      expect(collected).toBe(true);
    }
    if (!during) throw new Error("orphan collector did not attempt deletion");
    if (during.status === 200) {
      expect(await jsonObjectOf(during)).toMatchObject({ durable: true, checksum: tone.content_sha256 });
      const object = await env.AUDIO.get(key);
      expect(object).not.toBeNull();
      expect(new Uint8Array(await object!.arrayBuffer())).toEqual(pcm);
    } else {
      expect(during.status).toBe(500);
      expect(await errorCodeOf(during)).toBe("internal");
      expect(await eventCount(id, "chunk.committed")).toBe(0);
      expect((await env.AUDIO.head(key))?.size ?? 0).toBe(0);
    }
  } finally {
    vi.useRealTimers();
  }
  const retry = await putChunk(dev, id, 0, pcm, tone.content_sha256);
  expect(retry.status).toBe(200);
  expect(await jsonObjectOf(retry)).toMatchObject({ durable: true, checksum: tone.content_sha256 });
  const restored = await env.AUDIO.get(key);
  expect(restored).not.toBeNull();
  expect(new Uint8Array(await restored!.arrayBuffer())).toEqual(pcm);
  expect(await eventCount(id, "chunk.committed")).toBe(1);
});

it.each([false, true])("preserves the acknowledged bytes when a second PUT races (identical=%s)", async (identical) => {
  const { dev, id } = await recording();
  const AUDIO = beforeOperation(env.AUDIO, "put", async () => {
    const winner = await putChunk(dev, id, 0, pcm, tone.content_sha256);
    expect(await jsonObjectOf(winner)).toMatchObject({ durable: true, checksum: tone.content_sha256 });
  });
  const second = await upload(dev, id, 0, { AUDIO }, identical ? tone : silence);
  const stored = await env.AUDIO.get(`owners/default/recordings/${id}/chunks/00000000.pcm`);
  expect(stored).not.toBeNull();
  expect(await crypto.subtle.digest("SHA-256", await stored!.arrayBuffer())).toEqual(await crypto.subtle.digest("SHA-256", pcm));
  expect(await eventCount(id, "chunk.committed")).toBe(1);
  if (identical) {
    expect(second.status).toBe(200);
    expect(await jsonObjectOf(second)).toMatchObject({ duplicate: true, durable: true, checksum: tone.content_sha256 });
  } else {
    expect(second.status).toBe(409);
    expect(await errorCodeOf(second)).toBe("conflict_checksum");
  }
});

it.each(["finish", "delete"])("refuses a chunk whose D1 commit follows %s", async (operation) => {
  const { dev, id } = await recording();
  expect((await putChunk(dev, id, 0, pcm, tone.content_sha256)).status).toBe(200);
  const DB = beforeOperation(env.DB, "batch", async () => {
    const result = operation === "finish" ? await finishRecording(dev, id, 1, 16000, 1000) : await deleteRecording(dev, id);
    expect(result.status).toBe(200);
  });
  const result = await upload(dev, id, 1, { DB });
  expect(result.status).toBe(operation === "finish" ? 400 : 404);
  expect(await errorCodeOf(result)).toBe(operation === "finish" ? "validation_failed" : "recording_not_found");
  const detail = await jsonObjectOf(await getRecording(dev.token, id));
  expect(detail.state).toBe(operation === "finish" ? "complete" : "deleted");
  expect(detail.chunks).toEqual([expect.objectContaining({ seq: 0 })]);
  expect(await eventCount(id, "chunk.committed")).toBe(1);
  expect(await env.AUDIO.head(`owners/default/recordings/${id}/chunks/00000001.pcm`)).toBeNull();
});

it.each(["extra chunk", "delete", "different finish"])("rechecks finish at commit after %s", async (operation) => {
  const { dev, id } = await recording();
  expect((await putChunk(dev, id, 0, pcm, tone.content_sha256)).status).toBe(200);
  const DB = beforeOperation(env.DB, "batch", async () => {
    let result: Response;
    if (operation === "extra chunk") result = await putChunk(dev, id, 1, pcm, tone.content_sha256, { sampleOffset: 16000 });
    else if (operation === "delete") result = await deleteRecording(dev, id);
    else result = await finishRecording(dev, id, 1, 16000, 1001);
    expect(result.status).toBe(200);
  });
  const result = await fetchWith(dev, `${id}/finish`, {
    method: "POST", headers: { "content-type": "application/json" },
    body: JSON.stringify({ protocol_version: "ingest-v1", total_chunks: 1, total_samples: 16000, total_duration_ms: 1000 }),
  }, { DB });
  expect(result.status).toBe(operation === "delete" ? 404 : 409);
  expect(await errorCodeOf(result)).toBe(operation === "delete" ? "recording_not_found" : "conflict_payload");
  const detail = await jsonObjectOf(await getRecording(dev.token, id));
  if (operation === "extra chunk") {
    expect(detail.state).toBe("recording");
    expect(detail.chunks).toHaveLength(2);
  } else if (operation === "delete") expect(detail.state).toBe("deleted");
  else expect(detail).toMatchObject({ state: "complete", total_duration_ms: 1001 });
  expect(await eventCount(id, "recording.finished")).toBe(operation === "different finish" ? 1 : 0);
});

it("preserves acknowledged audio when the delete event fails and D1 rolls back", async () => {
  const { dev, id } = await recording();
  expect((await putChunk(dev, id, 0, pcm, tone.content_sha256)).status).toBe(200);
  await env.DB.prepare(`CREATE TRIGGER fail_delete_event BEFORE INSERT ON events WHEN NEW.type = 'recording.deleted'
    BEGIN SELECT RAISE(ABORT, 'injected failure'); END`).run();
  try {
    const result = await deleteRecording(dev, id);
    expect(result.status).toBe(500);
    expect(await errorCodeOf(result)).toBe("internal");
    expect(await eventCount(id, "recording.deleted")).toBe(0);
    expect(await jsonObjectOf(await getRecording(dev.token, id))).toMatchObject({ state: "recording" });
    const object = await env.AUDIO.get(`owners/default/recordings/${id}/chunks/00000000.pcm`);
    expect(object).not.toBeNull();
    expect(new Uint8Array(await object!.arrayBuffer())).toEqual(pcm);
  } finally {
    await env.DB.prepare("DROP TRIGGER fail_delete_event").run();
  }
  expect((await deleteRecording(dev, id)).status).toBe(200);
  expect(await eventCount(id, "recording.deleted")).toBe(1);
});
