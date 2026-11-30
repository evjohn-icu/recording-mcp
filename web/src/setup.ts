import type { Capabilities, ProcessingSnapshot } from './api/types'

function gpuDetail(caps: Capabilities): string {
  const parts: string[] = []
  if (caps.asr.gpu_name) parts.push(caps.asr.gpu_name)
  if (caps.asr.vram_total_mb > 0) parts.push(`显存 ${Math.round(caps.asr.vram_free_mb / 1024)}/${Math.round(caps.asr.vram_total_mb / 1024)} GiB 空闲`)
  if (caps.asr.device) parts.push(caps.asr.device)
  if (caps.asr.error) parts.push(caps.asr.error)
  return parts.length > 0 ? `：${parts.join('，')}` : ''
}

export function capabilityDiagnostics(caps: Capabilities): string {
  return `provider：${caps.asr.provider}${gpuDetail(caps)}`
}

// Shared user-facing copy for the import capability probe. The import field is
// authoritative: it reflects the server-side configuration preflight (ASR and
// decoder readiness) and never claims model or network availability. Callers
// render read errors themselves; null only ever means the probe is loading.
export function capabilityMessage(caps: Capabilities | null): string {
  if (!caps) return '正在读取本地能力…'
  const base = capabilityBaseMessage(caps)
  return caps.asr.provider === 'fixture' ? `${base}；演示模式：输出是合成转写` : base
}

function capabilityBaseMessage(caps: Capabilities): string {
  const importCap = caps.import
  if (!importCap || typeof importCap.available !== 'boolean') return '无法确认导入能力，请更新或重启服务'
  if (!importCap.available) {
    switch (importCap.reason) {
      case 'import_disabled':
        return '此服务未开启录音导入'
      case 'asr_unavailable':
        return caps.asr.configured ? '转写器初始化未完成' : '还未设置语音转写'
      case 'decoder_unavailable':
        return '缺少音频解码工具'
      case 'gpu_unavailable':
        return '本机转写需修复'
      case 'model_probe_failed':
        return '本机转写需修复'
      // worker_asr_mismatch only means the worker has not confirmed the
      // configured provider; it does not compare providers, so this copy must
      // not claim a proven configuration inconsistency.
      case 'worker_asr_mismatch':
        return '后台尚未报告可用转写'
      default:
        return '当前无法导入音频'
    }
  }
  // Readiness passed; queueing is acceptable, so worker liveness and the
  // worker's own ASR report only change the wording, not the permission.
  if (!caps.worker.alive) return '后台处理未运行，可先导入排队'
  if (!caps.asr.available) {
    return caps.asr.reason === 'gpu_unavailable' || caps.asr.reason === 'model_probe_failed'
      ? '后台尚未报告可用转写；本机转写需修复'
      : '后台尚未报告可用转写'
  }
  return '后台报告转写可用'
}

// Ordered user-facing processing status. Failure and active work outrank
// completed transcription; this label never hides existing transcript data and
// is derived only from the snapshot the page already polled.
export function processingMessage(snapshot: ProcessingSnapshot): string {
  const phases = snapshot.phases ?? []
  if (phases.some((phase) => phase.state === 'failed')) return '处理失败，可重试'
  if (snapshot.current_stage === 'completed') return '处理完成'
  if (phases.some((phase) => phase.name === 'asr' && phase.state === 'running')) return '正在转写'
  if (phases.some((phase) => phase.state === 'running')) return '后台处理中'
  const asrState = snapshot.status?.asr_state
  if (asrState === 'partial') return '转写部分完成，等待后续处理'
  if (asrState === 'done') return '转写完成'
  const waiting = phases.some((phase) => phase.state === 'pending')
    || (snapshot.jobs ?? []).some((job) => job.status === 'queued' || job.status === 'retry_wait' || job.status === 'pending')
  if (waiting) return '等待后台处理'
  return '等待处理状态'
}

// Fixed deployment templates, with the launcher's profile-name boundary.
export function localSetupCommands(profile: string, backend: 'ark' | 'qwen' | 'whisper', firstTime: boolean): string[] {
  if (!/^[A-Za-z0-9_-]+$/.test(profile)) throw new Error('资料名只能包含字母、数字、下划线或连字符')
  const lines: string[] = []
  if (firstTime) {
    const runtime = backend === 'whisper' ? '.venv-whisper' : '.venv-asr'
    const requirements = backend === 'whisper' ? 'requirements-whisper.txt' : 'requirements-local-asr.txt'
    lines.push(`uv venv --python 3.12 ${runtime}`, `uv pip install --python ${runtime}/bin/python -r ${requirements}`,
      '# 下载整组已钉住模型并校验可用 hash', `PYTHON=${runtime}/bin/python scripts/fetch-local-models.sh`)
  }
  const start = `scripts/local-gpu-up.sh --profile ${profile} --backend ${backend}${backend === 'whisper' ? ' --model turbo --dtype float16' : ''}`
  lines.push('# 先预检，成功后去掉 --check 启动', `${start} --check`, start)
  return lines
}
