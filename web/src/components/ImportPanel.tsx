import { useEffect, useRef, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { ApiError, getCapabilities, importRecording } from '../api/client'
import { useApi } from '../hooks/useApi'
import { capabilityDiagnostics, capabilityMessage } from '../setup'
import { useImportDraft } from './ImportDraft'

const ACCEPTED = '.wav,.m4a,.mp3,.aac,.flac,.ogg,.opus'

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

function fallbackAction(code: string): string {
  switch (code) {
    case 'asr_unavailable': return '打开转写设置核对转写配置'
    case 'import_disabled': return '此服务未开启导入，请联系部署者开启录音导入'
    case 'decoder_unavailable': return '安装 ffmpeg 与 ffprobe 后重试'
    case 'unsupported_format': return '转换为 WAV、MP3 等支持的格式后再导入'
    case 'file_too_large': return '压缩音频或分段后再导入'
    case 'import_conflict': return '同一录音已存在，可在录音列表中查找'
    case 'empty_file': return '请选择包含音频内容的文件'
    default: return ''
  }
}

function errorText(error: unknown): { message: string; action: string; guide: boolean } {
  if (error instanceof ApiError) {
    const details = error.details as { action?: string } | undefined
    const guide = error.code === 'asr_unavailable' || error.code === 'import_disabled'
    return { message: guide ? error.code === 'asr_unavailable' ? '当前无法导入，请检查语音转写配置' : '此服务未开启录音导入' : error.message, action: guide ? fallbackAction(error.code) : details?.action || fallbackAction(error.code), guide }
  }
  return { message: error instanceof Error ? error.message : '上传失败', action: '', guide: false }
}

export function ImportPanel({ onImported }: { onImported?: () => void }) {
  const navigate = useNavigate()
  const capsQuery = useApi((signal) => getCapabilities(signal), [])
  const [file, setFile] = useImportDraft()
  const [busy, setBusy] = useState(false)
  const [message, setMessage] = useState('')
  const [action, setAction] = useState('')
  const [guideLink, setGuideLink] = useState(false)
  // Fail closed across rechecks: useApi keeps the previous payload during a
  // reload, so a recheck click invalidates the old capability immediately,
  // before the hook's loading effect can run.
  const [capabilityStale, setCapabilityStale] = useState(false)
  const inputRef = useRef<HTMLInputElement | null>(null)
  const caps = capsQuery.data ?? null

  useEffect(() => {
    if (capsQuery.loading) setCapabilityStale(false)
  }, [capsQuery.loading])

  // Rechecks only refresh capabilities; the chosen file is kept and nothing is
  // ever uploaded automatically.
  function recheck() {
    setCapabilityStale(true)
    capsQuery.reload()
  }

  const importReady = caps?.import?.available === true && !capsQuery.loading && !capsQuery.error && !capabilityStale
  const canUpload = Boolean(file) && importReady && !busy
  const extension = file ? (file.name.match(/\.[^.]+$/) || [''])[0].toLowerCase() : ''
  const submitLabel = !importReady || (Boolean(caps?.worker.alive) && Boolean(caps?.asr.available))
    ? '导入并转写'
    : caps?.worker.alive ? '导入并等待修复' : '导入并等待处理'
  const capabilityLine = capsQuery.error
    ? '无法读取转写状态'
    : capsQuery.loading ? '正在读取本地能力…' : capabilityMessage(caps)

  async function submit() {
    if (!file || !importReady || busy) return
    setBusy(true)
    setMessage('')
    setAction('')
    setGuideLink(false)
    try {
      const result = await importRecording(file)
      setFile(null)
      onImported?.()
      navigate(`/c/${encodeURIComponent(result.conversation_id)}`)
    } catch (error) {
      const info = errorText(error)
      setMessage(info.message)
      setAction(info.action)
      if (info.guide) {
        // Point at the setup guide and refresh the capability probe; the file
        // stays selected for an explicit resubmit, never a silent retry.
        setGuideLink(true)
        recheck()
      }
    } finally {
      setBusy(false)
    }
  }

  return (
    <section className="import-panel" data-testid="import-panel">
      <header className="import-panel-header">
        <h2>导入录音</h2>
        <p className="import-hint" data-testid="import-capability">{capabilityLine}</p>
      </header>
      <div className="import-controls">
        <input
          ref={inputRef}
          type="file"
          accept={ACCEPTED}
          data-testid="import-file-input"
          aria-label="选择音频文件"
          onChange={(event) => {
            setFile(event.target.files?.[0] ?? null)
            setMessage('')
            setAction('')
            setGuideLink(false)
          }}
        />
        {file && (
          <dl className="import-file-meta">
            <dt>文件</dt>
            <dd data-testid="import-file-name">{file.name}</dd>
            <dt>大小</dt>
            <dd data-testid="import-file-size">{formatBytes(file.size)}</dd>
            <dt>格式</dt>
            <dd data-testid="import-file-format">{extension.replace('.', '')}</dd>
          </dl>
        )}
        <button
          type="button"
          className="primary-button"
          data-testid="import-submit"
          disabled={!canUpload}
          aria-busy={busy}
          onClick={() => void submit()}
        >
          {busy ? '上传中…' : submitLabel}
        </button>
        <button
          type="button"
          className="secondary-button"
          data-testid="import-recheck"
          disabled={busy || capsQuery.loading || capabilityStale}
          onClick={recheck}
        >
          重新检查
        </button>
      </div>
      {!capsQuery.loading && !capsQuery.error && caps && !caps.import?.available && <p className="import-warning"><Link to="/settings#transcription">设置语音转写</Link></p>}
      {(capsQuery.loading || capsQuery.error) && caps?.asr.provider === 'fixture' && <p>演示模式：输出是合成转写</p>}
      {caps && (
        <details className="import-diagnostics diagnostics">
          <summary>诊断详情</summary>
          <div className="diagnostics-body">
            <p>{capabilityDiagnostics(caps)}</p>
            <p>导入前置检查：{caps.import?.available ? '通过' : `未通过${caps.import?.reason ? `（${caps.import.reason}）` : '（未知原因）'}`}</p>
            {caps.import?.action && <p>服务端建议：{caps.import.action}</p>}
          </div>
        </details>
      )}
      {(message || action || guideLink) && (
        <p className="note-error" role="alert" data-testid="import-error">
          {message}
          {action && <span className="import-action">下一步：{action}</span>}
          {guideLink && <Link to="/settings#transcription">打开转写设置</Link>}
        </p>
      )}
    </section>
  )
}
