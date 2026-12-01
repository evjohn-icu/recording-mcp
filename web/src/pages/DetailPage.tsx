import { useEffect, useRef, useState } from 'react'
import { Link, useParams, useSearchParams } from 'react-router-dom'
import { briefScopeLink } from '../api/brief-scope'
import { ApiError, editNote, getAnnotationHistory, getConversation, getItem, getTurns, getProcessing, retryProcessing } from '../api/client'
import type {
  AnnotationSnapshot,
  ConversationView,
  NoteView,
  RecordingView,
  TurnView,
  ProcessingSnapshot,
} from '../api/types'
import { useApi } from '../hooks/useApi'
import { EvidencePanel } from '../components/EvidencePanel'
import { NoteCard, noteKindLabel } from '../components/NoteCard'
import { DiffView } from '../components/DiffView'
import { StateView } from '../components/StateView'
import { StatusBadge } from '../components/StatusBadge'
import { useAudio } from '../components/AudioBar'
import { CLOSE_EVENT } from '../keyboard'
import { processingMessage } from '../setup'
import { CorrectionPanel, SpeakerReviewPanel } from '../components/CorrectionPanels'
import { getTranscriptSource, observeFact } from '../api/client'
import { ForgetAction } from '../components/ForgetAction'
import { SuppressAction } from '../components/SuppressAction'
import type { ForgetRequest } from '../api/retention'
import { HighlightPanel } from '../components/HighlightPanel'
import { speakerLabel } from '../speaker'
import { onSessionReset, sessionGeneration } from '../session-state'

const INDEXING_LABELS: Record<string, string> = {
  pending: '语义索引待更新',
  ready: '已索引',
  failed: '索引失败',
  disabled: '语义索引已关闭',
}

function formatDate(value: string | null): string {
  if (!value) return '时间未知'
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return '时间未知'
  const pad = (part: number) => String(part).padStart(2, '0')
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ${pad(date.getHours())}:${pad(date.getMinutes())}`
}

function offsetTime(milliseconds: number | null): string {
  if (milliseconds === null || !Number.isFinite(milliseconds)) return '时间未知'
  const total = Math.max(0, milliseconds) / 1000
  const minutes = Math.floor(total / 60)
  const seconds = total - minutes * 60
  return `+${String(minutes).padStart(2, '0')}:${seconds.toFixed(1).padStart(4, '0')}`
}

function playDisabledReason(status: string): string | null {
  if (status === 'available') return null
  if (status === 'offset_unknown') return '该片段缺少时间信息，无法定位音频'
  if (status === 'out_of_range') return '音频时间超出录音范围'
  if (status === 'deleted') return '录音已删除（转写与归纳保留）'
  if (status === 'missing') return '本机找不到音频文件'
  return '此录音没有本地音频'
}

function FactCapture({ turnId, onDone }: { turnId: string; onDone: () => void }) {
  const [content, setContent] = useState('')
  const [validAt, setValidAt] = useState('')
  const [revision, setRevision] = useState('')
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  useEffect(() => {
    let active = true
    getTranscriptSource(turnId).then((result) => { if (active) setRevision(result.result.source.transcript_revision) })
      .catch((e) => { if (active) setError(e instanceof Error ? e.message : '无法读取当前转写来源') })
      .finally(() => { if (active) setLoading(false) })
    return () => { active = false }
  }, [turnId])
  async function submit(e: React.FormEvent) {
    e.preventDefault()
    if (!validAt) { setError('请提供陈述的适用时间；系统不会替您推测。'); return }
    setBusy(true); setError('')
    try {
      const at = new Date(validAt).toISOString()
      await observeFact({ id: crypto.randomUUID(), type: 'fact.observed', timestamp: at, valid_from: at, source: 'local-user', content, confidence: 0, structured_data: { dimension: 'topic' } }, [{ turn_id: turnId, revision }])
      onDone()
    } catch (e) { setError(e instanceof Error ? e.message : '提交失败') } finally { setBusy(false) }
  }
  return <form className="temporal-form" onSubmit={submit}>
    <strong>记录一条来源报告（不是已确认事实）</strong>
    {loading ? <p role="status">正在核对当前转写版本…</p> : revision ? <>
      <label>报告内容<textarea value={content} onChange={(e) => setContent(e.target.value)} required /></label>
      <label>陈述适用时间（必填，不推测）<input type="datetime-local" value={validAt} onChange={(e) => setValidAt(e.target.value)} required /></label>
      <p className="page-subtitle">记录时间由本地服务记录；适用时间未知时目前不能提交。</p>
    </> : <p role="alert">{error || '缺少当前来源版本'}</p>}
    {error && <p role="alert" className="note-error">{error}</p>}
    <div className="turn-actions"><button disabled={busy || loading || !revision}>{busy ? '提交中…' : '保存报告'}</button><button type="button" className="secondary-button" onClick={onDone}>取消</button></div>
  </form>
}

function TurnRow({ turn, recordingId, onOpenEvidence, onChanged, onCorrectionSuccess }: { turn: TurnView; recordingId: string; onOpenEvidence: (turnId: string) => void; onChanged: () => void; onCorrectionSuccess: () => void }) {
  const { play } = useAudio()
  const [factEntry, setFactEntry] = useState(false)
  const reason = playDisabledReason(turn.audio_status)
  return (
    <article className={`turn-row ${turn.ambient ? 'turn-ambient' : ''}`.trim()} data-turn-id={turn.id}>
      <header className="turn-header">
        <span className="turn-time">{offsetTime(turn.global_start_ms)}</span>
        <span className="turn-speaker">
          {turn.speaker_scoped_id ? `${speakerLabel(turn.speaker_scoped_id)} ` : ''}
          {turn.speaker_confirmed === true && turn.speaker_person_id ? `（${turn.speaker_person_id}）` : '未确认身份'}
        </span>
        {turn.ambient && <span className="ambient-tag">环境音</span>}
      </header>
      <p className="turn-text">{turn.content || '（无文本）'}</p>
      <div className="turn-actions">
        {reason === null ? (
          <button type="button" className="secondary-button" onClick={() => play(turn.id)}>播放</button>
        ) : (
          <button type="button" className="secondary-button" disabled title={reason}>{reason}</button>
        )}
        <button type="button" className="link-button" onClick={() => onOpenEvidence(turn.id)}>查看证据</button>
      </div>
      <details className="turn-more" onKeyDown={(event) => {
        if (event.key !== 'Escape' || event.defaultPrevented || (event.target instanceof Element && event.target.closest('[role="dialog"]'))) return
        event.preventDefault()
        event.stopPropagation()
        event.currentTarget.open = false
        event.currentTarget.querySelector('summary')?.focus()
      }}>
        <summary>更多操作</summary>
        <div className="turn-actions">
        {!turn.ambient && <button type="button" className="secondary-button" onClick={() => setFactEntry((value) => !value)}>记录事实变化</button>}
        <CorrectionPanel turnId={turn.id} onChanged={onChanged} onSuccess={onCorrectionSuccess} />
        <ForgetAction profile={sessionStorage.getItem('recording-profile') || ''} request={{ scope: 'turn', turn_id: turn.id }} label="永久遗忘这句话" onDone={onChanged} />
        {turn.speaker_scoped_id && <SpeakerReviewPanel recordingId={recordingId} turnId={turn.id} speakerId={turn.speaker_scoped_id} onChanged={onChanged} />}
      </div>
      {factEntry && <FactCapture turnId={turn.id} onDone={() => { setFactEntry(false); onChanged() }} />}
      </details>
    </article>
  )
}

function RecordingTurns({
  conversationId,
  recording,
  includeAmbient,
  onOpenEvidence,
  onChanged,
  refreshVersion,
}: {
  conversationId: string
  recording: RecordingView
  includeAmbient: boolean
  onOpenEvidence: (turnId: string) => void
  onChanged: () => void
  refreshVersion: number
}) {
  const [offset, setOffset] = useState(0)
  const [items, setItems] = useState<TurnView[]>([])
  const [nextOffset, setNextOffset] = useState<number | null>(null)
  const [autoPages, setAutoPages] = useState(0)
  const [correctionSubmitted, setCorrectionSubmitted] = useState(false)

  const requestKey = `${conversationId}:${recording.recording_id}:${includeAmbient}:${offset}:${refreshVersion}`
  const { data: result, loading, error, reload } = useApi(
    (signal) =>
      getTurns(
        conversationId,
        { recording_id: recording.recording_id, include_ambient: includeAmbient, offset, limit: 200 },
        signal,
      ).then((page) => ({ key: requestKey, page })),
    [requestKey],
  )
  const data = result?.key === requestKey ? result.page : undefined

  useEffect(() => {
    setOffset(0)
    setItems([])
    setNextOffset(null)
    setAutoPages(0)
  }, [conversationId, includeAmbient, recording.recording_id])

  useEffect(() => {
    if (!data) return
    setItems((previous) => {
      const combined = offset === 0 ? data.items : [...previous.filter((item) => !data.items.some((next) => next.id === item.id)), ...data.items]
      const seen = new Set<string>()
      return combined.filter((item) => {
        const key = item.kind === 'turn' ? `turn:${item.id}` : `other:${item.id}`
        if (seen.has(key)) return false
        seen.add(key)
        return true
      })
    })
    setNextOffset(data.next_offset)
  }, [data, offset])

  useEffect(() => {
    if (!data || loading) return
    const hasTurns = data.items.some((item) => item.kind === 'turn')
    if (!hasTurns && data.next_offset !== null && autoPages < 5) {
      setAutoPages((value) => value + 1)
      setOffset(data.next_offset)
    }
  }, [data, loading, autoPages])

  const turns = items.filter((item) => item.kind === 'turn')

  return (
    <section className="recording-group" aria-label={`录音 ${recording.recording_id}`}>
      <header className="recording-header">
        <h3>{formatDate(recording.started_at)}</h3>
        <StatusBadge status={recording.local_audio} />
        <ForgetAction profile={sessionStorage.getItem('recording-profile') || ''} request={{ scope: 'recording', recording_id: recording.recording_id }} label="永久遗忘此录音" onDone={onChanged} />
      </header>
      {correctionSubmitted && <p role="status">已提交；后续处理已排队，尚未完成。</p>}
      <StateView loading={loading && turns.length === 0} error={turns.length === 0 ? error : undefined} onRetry={reload} empty={!loading && !error && turns.length === 0} emptyMessage="该录音没有转写片段">
        {turns.map((turn) => <TurnRow turn={turn} recordingId={recording.recording_id} onChanged={() => { reload(); onChanged() }} onCorrectionSuccess={() => setCorrectionSubmitted(true)} onOpenEvidence={onOpenEvidence} key={turn.id} />)}
      </StateView>
      <HighlightPanel recordingId={recording.recording_id} conversationId={conversationId} turns={turns.map((turn) => ({ id: turn.id, global_start_ms: turn.global_start_ms, global_end_ms: turn.global_end_ms, text: turn.content || '' }))} onEvidence={onOpenEvidence} />
      {nextOffset !== null && (
        <>
          {error && turns.length > 0 && <p className="note-error" role="alert">后续片段加载失败：{error.message}</p>}
          <button type="button" className="load-more" onClick={() => error ? reload() : setOffset(nextOffset)} disabled={loading}>
            {loading ? '加载中…' : error ? '重试加载' : '加载更多'}
          </button>
        </>
      )}
    </section>
  )
}

function TranscriptTab({ conversation, onOpenEvidence, onChanged }: { conversation: ConversationView; onOpenEvidence: (turnId: string) => void; onChanged: () => void }) {
  const [includeAmbient, setIncludeAmbient] = useState(false)
  return (
    <div className="tab-panel">
      <p className="tab-note">转写保留 ASR 原文；纠错会生成新修订。说话人身份需人工确认。</p>
      <label className="toggle-label">
        <input type="checkbox" checked={includeAmbient} onChange={(event) => setIncludeAmbient(event.target.checked)} />
        环境音（默认隔离）
      </label>
      {conversation.recordings.length === 0
        ? <div className="state-view empty-state">此会话没有录音</div>
        : conversation.recordings.map((recording) => (
          <RecordingTurns
            conversationId={conversation.conversation_id}
            recording={recording}
            includeAmbient={includeAmbient}
            onOpenEvidence={onOpenEvidence}
            onChanged={onChanged}
            refreshVersion={conversation.processing.original_turns}
            key={recording.recording_id}
          />
        ))}
    </div>
  )
}

interface ConflictState {
  submitted: string
  baseSummary: string
  currentSummary: string | null
  baseVersion: string
  currentVersion: string
}

interface ConversationDraft {
  rowId: string
  draft: string
  baseSummary: string
  expectedVersion: string
  baseVersion: string
  note: NoteView
}

const conversationDrafts = new Map<string, ConversationDraft>()
onSessionReset(() => conversationDrafts.clear())

function NotesTab({
  conversation,
  onChanged,
  onOpenEvidence,
  highlightedItem,
}: {
  conversation: ConversationView
  onChanged: () => void
  onOpenEvidence: (turnId: string) => void
  highlightedItem: string
}) {
  const draftKey = `${sessionGeneration()}:${conversation.conversation_id}`
  const [editingRow, setEditingRow] = useState<string | null>(null)
  const [draft, setDraft] = useState('')
  const [baseSummary, setBaseSummary] = useState('')
  const [expectedVersion, setExpectedVersion] = useState(conversation.annotation_version)
  const [baseVersion, setBaseVersion] = useState(conversation.annotation_version)
  const [newVersion, setNewVersion] = useState('')
  const [editingNote, setEditingNote] = useState<NoteView | null>(null)
  const [saving, setSaving] = useState(false)
  const [editError, setEditError] = useState('')
  const [conflict, setConflict] = useState<ConflictState | null>(null)
  const [copied, setCopied] = useState(false)
  const conflictDialogRef = useRef<HTMLDivElement>(null)
  const conflictCloseRef = useRef<HTMLButtonElement>(null)
  const restoreFocusRef = useRef<HTMLElement | null>(null)

  useEffect(() => {
    const saved = conversationDrafts.get(draftKey)
    const note = saved && (conversation.notes.find((entry) => entry.row_id === saved.rowId) || saved.note)
    if (!saved || !note) return
    setEditingRow(note.row_id)
    setEditingNote(note)
    setDraft(saved.draft)
    setBaseSummary(saved.baseSummary)
    setExpectedVersion(saved.expectedVersion)
    setBaseVersion(saved.baseVersion)
    setNewVersion(`web-${crypto.randomUUID()}`)
  }, [draftKey])

  useEffect(() => {
    if (!conflict) return
    restoreFocusRef.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
    conflictCloseRef.current?.focus()
    const dialog = conflictDialogRef.current
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault()
        setConflict(null)
        return
      }
      if (event.key !== 'Tab' || !dialog) return
      const focusable = Array.from(dialog.querySelectorAll<HTMLElement>('button:not([disabled]), [href], input:not([disabled]), textarea:not([disabled]), select:not([disabled]), [tabindex]:not([tabindex="-1"])'))
      if (focusable.length === 0) return
      const first = focusable[0]
      const last = focusable[focusable.length - 1]
      if (event.shiftKey && (document.activeElement === first || !dialog.contains(document.activeElement))) {
        event.preventDefault()
        last.focus()
      } else if (!event.shiftKey && (document.activeElement === last || !dialog.contains(document.activeElement))) {
        event.preventDefault()
        first.focus()
      }
    }
    document.addEventListener('keydown', onKeyDown)
    return () => {
      document.removeEventListener('keydown', onKeyDown)
      restoreFocusRef.current?.focus()
    }
  }, [conflict])

  useEffect(() => {
    const onClose = () => setConflict(null)
    window.addEventListener(CLOSE_EVENT, onClose)
    return () => window.removeEventListener(CLOSE_EVENT, onClose)
  }, [])

  function startEdit(note: NoteView) {
    setEditingRow(note.row_id)
    setEditingNote(note)
    setDraft(note.summary)
    conversationDrafts.set(draftKey, {
      rowId: note.row_id,
      draft: note.summary,
      baseSummary: note.summary,
      expectedVersion: conversation.annotation_version,
      baseVersion: conversation.annotation_version,
      note,
    })
    setBaseSummary(note.summary)
    setExpectedVersion(conversation.annotation_version)
    setBaseVersion(conversation.annotation_version)
    setNewVersion(`web-${crypto.randomUUID()}`)
    setEditError('')
    setCopied(false)
    setConflict(null)
  }

  async function submitEdit(rowId: string, version = expectedVersion, versionId = newVersion) {
    setSaving(true)
    setEditError('')
    try {
      if (Array.from(draft).length > 4000) {
        setEditError('摘要最多 4000 个字符')
        return
      }
      await editNote(conversation.conversation_id, rowId, version, versionId, draft)
      conversationDrafts.delete(draftKey)
      setEditingRow(null)
      setEditingNote(null)
      setConflict(null)
      onChanged()
    } catch (error) {
      if (error instanceof ApiError && error.code === 'annotation_version_conflict') {
        const details = (error.details || {}) as {
          current_version?: string
          current_note?: { summary?: string } | null
        }
        setConflict({
          submitted: draft,
          baseSummary,
          currentSummary: details.current_note ? details.current_note.summary ?? '' : null,
          baseVersion,
          currentVersion: details.current_version || '',
        })
      } else if (error instanceof ApiError) {
        setEditError(error.message)
      } else {
        setEditError('无法连接本地服务')
      }
    } finally {
      setSaving(false)
    }
  }

  async function copyMine() {
    try {
      await navigator.clipboard.writeText(draft)
      setCopied(true)
    } catch {
      setCopied(false)
    }
  }

  function retryOnCurrent() {
    if (!conflict?.currentVersion || conflict.currentSummary === null) return
    const saved = conversationDrafts.get(draftKey)
    if (saved) {
      conversationDrafts.set(draftKey, {
        ...saved,
        expectedVersion: conflict.currentVersion,
        baseVersion: conflict.currentVersion,
        baseSummary: conflict.currentSummary,
      })
    }
    setExpectedVersion(conflict.currentVersion)
    setBaseVersion(conflict.currentVersion)
    setBaseSummary(conflict.currentSummary)
    const retryVersion = `web-${crypto.randomUUID()}`
    setNewVersion(retryVersion)
    setConflict(null)
    if (editingNote) void submitEdit(editingNote.row_id, conflict.currentVersion, retryVersion)
  }

  if (conversation.annotation_version === '' && !editingNote) {
    return <div className="tab-panel"><p className="tab-note">尚未生成 AI 归纳</p></div>
  }

  return (
    <div className="tab-panel">
      {conversation.notes.length === 0
        ? <div className="state-view empty-state">该版本没有归纳条目</div>
        : conversation.notes.map((note) => (
          <NoteCard
            highlighted={highlightedItem === note.note_id || highlightedItem === note.row_id}
            note={note}
            editing={editingRow === note.row_id}
            draft={draft}
            saving={saving}
            onDraftChange={(value) => {
              setDraft(value)
              if (editingNote) {
                const saved = conversationDrafts.get(draftKey)
                if (saved) conversationDrafts.set(draftKey, { ...saved, draft: value })
              }
            }}
            onStartEdit={() => startEdit(note)}
            onCancelEdit={() => {
              conversationDrafts.delete(draftKey)
              setEditingRow(null)
              setEditingNote(null)
              setConflict(null)
              setEditError('')
            }}
            onSubmitEdit={() => void submitEdit(note.row_id)}
            onOpenEvidence={onOpenEvidence}
            suppressionAction={<SuppressAction conversationId={conversation.conversation_id} rowId={note.row_id} version={conversation.annotation_version} onDone={onChanged} />}
            key={note.row_id}
          />
        ))}
      {editingNote && !conversation.notes.some((note) => note.row_id === editingNote.row_id) && (
        <section className="note-card" aria-label="已移除条目的未保存修改">
          <h3>该条目已从当前版本移除</h3>
          <p>草稿仍保留，可复制；无法重试已删除的条目。</p>
          <textarea aria-label="保留的未保存草稿" value={draft} readOnly rows={4} />
          <button type="button" className="secondary-button" onClick={() => void copyMine()}>复制草稿</button>
        </section>
      )}
      {editError && <p className="note-error" role="alert">{editError}</p>}
      {conflict && (
        <div className="modal-backdrop">
          <div className="modal" ref={conflictDialogRef} role="dialog" aria-modal="true" aria-labelledby="conflict-title" tabIndex={-1}>
            <h2 id="conflict-title">版本冲突</h2>
            <div className="conflict-columns">
              <section>
                <h3>基准版本（{conflict.baseVersion}）</h3>
                <DiffView before={conflict.baseSummary} after={conflict.submitted} beforeLabel="基准摘要" afterLabel="已提交草稿" />
              </section>
              <section>
                <h3>当前版本</h3>
                {conflict.currentSummary === null ? <p>该条目已被其他版本移除</p> : <DiffView before={conflict.baseSummary} after={conflict.currentSummary} beforeLabel="基准摘要" afterLabel="当前摘要" />}
              </section>
            </div>
            {conflict.currentVersion && <p className="conflict-version">当前版本：{conflict.currentVersion}</p>}
            {copied && <p className="conflict-copied" role="status">已复制</p>}
            <div className="modal-actions">
              <button type="button" onClick={() => void copyMine()}>保留我的修改并复制</button>
              <button type="button" className="secondary-button" onClick={retryOnCurrent} disabled={!conflict.currentVersion || conflict.currentSummary === null}>基于当前版本重试（保留草稿）</button>
              <button ref={conflictCloseRef} type="button" className="secondary-button" onClick={() => setConflict(null)}>关闭</button>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

function HistoryTab({ conversationId, current }: { conversationId: string; current: NoteView[] }) {
  const { data, loading, error, reload } = useApi((signal) => getAnnotationHistory(conversationId, signal), [conversationId])
  const revisions: AnnotationSnapshot[] = data?.revisions ?? []
  const [selected, setSelected] = useState<number | null>(null)
  const activeIndex = selected ?? revisions.length - 1
  const snapshot = revisions[activeIndex]
  const currentById = new Map(current.map((note) => [note.note_id, note]))

  return (
    <div className="tab-panel">
      <StateView loading={loading} error={error} onRetry={reload} empty={revisions.length === 0} emptyMessage="没有历史版本">
        <div className="history-layout">
          <ol className="history-list">
            {revisions.map((revision, index) => (
              <li key={`${revision.version}-${index}`}>
                <button
                  type="button"
                  className={`history-item ${index === activeIndex ? 'history-active' : ''}`.trim()}
                  aria-current={index === activeIndex}
                  onClick={() => setSelected(index)}
                >
                  <span>第 {index + 1} 版</span>
                  <span className="history-version">{revision.version}</span>
                  <span className={revision.current ? 'history-badge-current' : 'history-badge-old'}>
                    {revision.current ? '当前' : '已被更新'}
                  </span>
                </button>
              </li>
            ))}
          </ol>
          {snapshot && (
            <section className="history-detail" aria-label={`第 ${activeIndex + 1} 版内容`}>
              <h3>第 {activeIndex + 1} 版（{snapshot.version}）</h3>
              {snapshot.basis && <p className="history-basis">{snapshot.basis}</p>}
              {(snapshot.annotations.notes ?? []).length === 0 && <p>该版本没有归纳条目</p>}
              {(snapshot.annotations.notes ?? []).map((note) => {
                const live = currentById.get(note.id)
                return (
                  <article className="history-note" key={note.id}>
                    <header>
                      <span className="note-kind">{noteKindLabel(note.kind)}</span>
                      {!live && <span className="history-badge-old">当前版本已移除</span>}
                    </header>
                    {live && live.summary !== note.summary ? (
                      <DiffView before={note.summary} after={live.summary} beforeLabel={`第 ${activeIndex + 1} 版`} afterLabel="当前版本" />
                    ) : (
                      <p>{note.summary}</p>
                    )}
                  </article>
                )
              })}
              {(snapshot.annotations.notes ?? [])
                .filter((note) => !currentById.has(note.id))
                .map((note) => (
                  <p className="history-removed" key={`removed-${note.id}`}>移除：{note.summary}</p>
                ))}
              {current
                .filter((note) => !(snapshot.annotations.notes ?? []).some((entry) => entry.id === note.note_id))
                .map((note) => (
                  <p className="history-added" key={`added-${note.note_id}`}>新增：{note.summary}</p>
                ))}
            </section>
          )}
        </div>
      </StateView>
    </div>
  )
}

const PHASE_LABELS: Record<string, string> = { ingest: '音频接收', asr: '语音转写', extract: '信息提炼', publish: '发布', index: '索引' }
const PHASE_STATE_LABELS: Record<string, string> = { pending: '等待', running: '处理中', done: '完成', failed: '失败', skipped: '跳过' }

function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)} KB`
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

function formatDuration(ms: number): string {
  const total = Math.round(ms / 1000)
  const minutes = Math.floor(total / 60)
  const seconds = total % 60
  return minutes > 0 ? `${minutes}分${seconds}秒` : `${seconds}秒`
}

export function DetailPage() {
  const { conversationId = '' } = useParams()
  const [searchParams] = useSearchParams()
  const itemId = searchParams.get('item') || ''
  const { data: linkedItem } = useApi((signal) => itemId ? getItem(itemId, signal) : Promise.resolve(undefined as never), [itemId])
  const { data, loading, error, reload } = useApi((signal) => getConversation(conversationId, signal), [conversationId])
  const [processing, setProcessing] = useState<ProcessingSnapshot | null>(null)
  const [processingRefresh, setProcessingRefresh] = useState(0)
  const [retryError, setRetryError] = useState('')
  const retryRequestIDs = useRef(new Map<string, string>())
  const [tab, setTab] = useState<'transcript' | 'notes' | 'history'>('transcript')
  const [evidenceTurn, setEvidenceTurn] = useState<string | null>(null)
  const [highlightedItem, setHighlightedItem] = useState('')
  const tabRefs = useRef<Record<string, HTMLButtonElement | null>>({})

  useEffect(() => {
    if (!conversationId) return
    let active = true
    let continuePolling = true
    let pollInterval = 10000
    let timer: number | undefined
    let controller: AbortController | undefined
    const poll = async () => {
      if (document.visibilityState !== 'visible') return
      controller?.abort(); controller = new AbortController()
      try { const value = await getProcessing(conversationId, controller.signal); if (active) { setProcessing(value); setRetryError(''); const jobs = value.jobs ?? []; const terminal = jobs.every((j) => ['succeeded', 'failed', 'cancelled'].includes(j.status)); const analysis = value.status?.analysis_status ?? 'pending'; const indexing = value.status?.indexing_status ?? 'pending'; const pending = ['pending', 'running'].includes(analysis) || ['pending', 'running'].includes(indexing); continuePolling = !terminal || pending; pollInterval = jobs.some((job) => ['queued', 'running', 'retry_wait'].includes(job.status)) ? 2000 : 10000 } }
      catch (e) { if (active && !(e instanceof DOMException && e.name === 'AbortError')) setRetryError(e instanceof Error ? e.message : '无法读取处理状态') }
      finally { if (active && continuePolling && document.visibilityState === 'visible') timer = window.setTimeout(poll, pollInterval) }
    }
    const visibility = () => { if (document.visibilityState === 'visible') { if (timer) window.clearTimeout(timer); void poll() } else { if (timer) window.clearTimeout(timer); controller?.abort() } }
    void poll(); document.addEventListener('visibilitychange', visibility)
    return () => { active = false; if (timer) window.clearTimeout(timer); controller?.abort(); document.removeEventListener('visibilitychange', visibility) }
  }, [conversationId, processingRefresh])

  async function retryJob(jobId: string, attempt: number) {
    setRetryError('')
    const key = `${jobId}:${attempt}`
    let requestID = retryRequestIDs.current.get(key)
    if (!requestID) { requestID = crypto.randomUUID(); retryRequestIDs.current.set(key, requestID) }
    try { await retryProcessing(conversationId, jobId, attempt, requestID); setProcessing(await getProcessing(conversationId)); retryRequestIDs.current.delete(key); setProcessingRefresh((value) => value + 1) }
    catch (e) { setRetryError(e instanceof Error ? e.message : '重试失败') }
  }

  function refreshConversationAndProcessing() { reload(); setProcessingRefresh((value) => value + 1) }

  useEffect(() => {
    function onClose() {
      setEvidenceTurn(null)
    }
    window.addEventListener(CLOSE_EVENT, onClose)
    return () => window.removeEventListener(CLOSE_EVENT, onClose)
  }, [])

  const previousStageRef = useRef('')
  useEffect(() => {
    if (!processing) return
    const stage = processing.current_stage || ''
    if (previousStageRef.current !== 'completed' && stage === 'completed') {
      // The page may have loaded before ingest/asr produced any rows; refresh
      // once the pipeline reports completion so the transcript appears without
      // a manual reload.
      reload()
    }
    previousStageRef.current = stage
  }, [processing, reload])
  useEffect(() => {
    const count = processing?.status?.original_turns
    if (data && typeof count === 'number' && count !== data.processing.original_turns) reload()
  }, [processing?.status?.original_turns, data?.processing.original_turns, reload])

  useEffect(() => {
    setTab('transcript')
    setEvidenceTurn(null)
    setHighlightedItem('')
  }, [conversationId])

  useEffect(() => {
    if (!linkedItem || linkedItem.item.conversation_id !== conversationId) return
    const item = linkedItem.item
    if (item.kind === 'note' || item.annotation_version !== undefined) {
      setTab('notes')
      setHighlightedItem(item.id)
    } else {
      setTab('transcript')
      setEvidenceTurn(item.id)
    }
  }, [linkedItem, conversationId])

  const tabs: { id: 'transcript' | 'notes' | 'history'; label: string }[] = [
    { id: 'transcript', label: '转写' },
    { id: 'notes', label: 'AI 归纳' },
    { id: 'history', label: '历史' },
  ]

  return (
    <section className="page detail-page">
      {data ? (
        <>
          {loading && <div className="state-view" aria-busy="true">刷新中…</div>}
          {error && <div className="state-view error-state" role="alert">刷新失败；仍显示上次加载的内容。<button type="button" onClick={reload}>重试</button></div>}
          <>
            <header className="detail-header">
              <h1>{data.title || '未命名会话'}</h1>
              <Link to={briefScopeLink('conversation', [conversationId])}>生成本次简报</Link>
              <ForgetAction profile={sessionStorage.getItem('recording-profile') || ''} request={{ scope: 'conversation', conversation_id: conversationId }} label="永久遗忘整个会话" onDone={reload} />
              <p className="detail-meta">
                <time dateTime={data.recording_started_at || undefined}>{formatDate(data.recording_started_at)}</time>
                {data.recordings?.[0]?.source_file && (
                  <span data-testid="recording-source-meta">
                    {data.recordings[0].source_file}
                    {data.recordings[0].source_bytes ? ` · ${formatBytes(data.recordings[0].source_bytes)}` : ''}
                    {data.recordings[0].duration_ms ? ` · ${formatDuration(data.recordings[0].duration_ms)}` : ''}
                  </span>
                )}
                <StatusBadge status={data.processing.analysis_status} />
                <span className="annotation-version">
                  {data.annotation_version === '' ? '尚未生成 AI 归纳' : `归纳版本 ${data.annotation_version}`}
                </span>
              </p>
              <details className="diagnostics">
                <summary>诊断（实验）</summary>
                <div className="diagnostics-body">
                  <p>语义索引：{INDEXING_LABELS[data.processing.indexing_status] || data.processing.indexing_status}</p>
                  <p>未分类轮次：{data.processing.unclassified_turns}</p>
                  <p>环境音轮次：{data.processing.ambient_turns}</p>
                  <p>身份未确认轮次：{data.processing.identity_unconfirmed_turns}</p>
                </div>
              </details>
              {processing && <section className="processing-progress" aria-live="polite">
                <header className="processing-header">
                  <strong data-testid="processing-summary">{processingMessage(processing)}</strong>
                  <span data-testid="asr-capability">
                    {processing.asr_provider && processing.asr_provider !== 'off'
                      ? processing.asr_available ? '后台报告转写可用' : '后台尚未报告可用转写'
                      : '语音转写：未配置'}
                    {' · '}
                    {processing.worker_alive ? '工作进程在线' : '未检测到工作进程'}
                  </span>
                  <details className="diagnostics"><summary>诊断详情</summary>
                  <p>转写配置：{processing.asr_provider || 'off'}；后台报告：{String(processing.asr_available)}</p>
                  {(() => {
                    const worker = (processing.workers ?? []).filter((w) => w.alive).sort((a, b) => (b.last_seen_at || '').localeCompare(a.last_seen_at || ''))[0]
                    if (!worker || (!worker.gpu_name && !worker.asr_error)) return null
                    const parts = [worker.gpu_name]
                    if (worker.vram_total_mb > 0) parts.push(`显存 ${Math.round(worker.vram_free_mb / 1024)}/${Math.round(worker.vram_total_mb / 1024)} GiB 空闲`)
                    if (worker.asr_device) parts.push(`${worker.asr_device} ${worker.asr_dtype || ''}`.trim())
                    if (worker.asr_error) parts.push(worker.asr_error)
                    return <span data-testid="asr-gpu-status">{parts.filter(Boolean).join(' · ')}</span>
                  })()}
                  </details>
                  <span>{processing.generator_enabled ? '已开启AI归纳' : processing.worker_alive ? '未开启AI归纳' : '候选生成器状态未知'}</span>
                </header>
                  {(() => {
                    const coverage = processing.status ?? data.processing
                    if (!coverage.asr_state || coverage.asr_state === 'none') return null
                    return (
                      <p data-testid="asr-coverage">
                        转写覆盖：{coverage.asr_completed_chunks ?? 0}/{coverage.asr_expected_chunks ?? 0} 窗口
                        {coverage.asr_state === 'partial' ? '（部分完成）' : ''}
                        {`（${formatDuration(coverage.asr_coverage_ms ?? 0)}/${formatDuration(coverage.asr_duration_ms ?? 0)}）`}
                        {coverage.asr_last_error ? `：${coverage.asr_last_error}` : ''}
                      </p>
                    )
                  })()}

                <ol className="processing-phases" data-testid="processing-phases">
                  {(processing.phases ?? []).map((phase) => (
                    <li key={phase.name} data-testid={`phase-${phase.name}`} data-state={phase.state} className={`phase phase-${phase.state}`.trim()}>
                      <span className="phase-name">{PHASE_LABELS[phase.name] || phase.name}</span>
                      <span className="phase-state">{PHASE_STATE_LABELS[phase.state] || phase.state}</span>
                      {phase.state === 'failed' && (
                        <div className="phase-error">
                          {phase.error && <span>{phase.error}</span>}
                          {phase.error_action && <span className="phase-action">下一步：{phase.error_action}</span>}
                          {phase.job_id && <button type="button" className="secondary-button" onClick={() => void retryJob(phase.job_id as string, phase.attempt ?? 0)}>重试</button>}
                        </div>
                      )}
                    </li>
                  ))}
                </ol>
                {retryError && <p role="alert" className="note-error">{retryError}</p>}
              </section>}
            </header>
            <div className="tabs" role="tablist" aria-label="详情视图">
              {tabs.map((entry, index) => (
                <button
                  type="button"
                  role="tab"
                  id={`tab-${entry.id}`}
                  aria-selected={tab === entry.id}
                  aria-controls={`panel-${entry.id}`}
                  tabIndex={tab === entry.id ? 0 : -1}
                  ref={(element) => { tabRefs.current[entry.id] = element }}
                  className={`tab ${tab === entry.id ? 'tab-active' : ''}`.trim()}
                  onClick={() => setTab(entry.id)}
                  onKeyDown={(event) => {
                    const direction = event.key === 'ArrowRight' ? 1 : event.key === 'ArrowLeft' ? -1 : 0
                    if (!direction && event.key !== 'Home' && event.key !== 'End') return
                    event.preventDefault()
                    const next = event.key === 'Home' ? 0 : event.key === 'End' ? tabs.length - 1 : (index + direction + tabs.length) % tabs.length
                    setTab(tabs[next].id)
                    tabRefs.current[tabs[next].id]?.focus()
                  }}
                  key={entry.id}
                >
                  {entry.label}
                </button>
              ))}
            </div>
            <div role="tabpanel" id="panel-transcript" aria-labelledby="tab-transcript" hidden={tab !== 'transcript'}>
              <TranscriptTab conversation={data} onOpenEvidence={setEvidenceTurn} onChanged={refreshConversationAndProcessing} />
            </div>
            <div role="tabpanel" id="panel-notes" aria-labelledby="tab-notes" hidden={tab !== 'notes'}>
              <NotesTab key={data.conversation_id} conversation={data} onChanged={refreshConversationAndProcessing} onOpenEvidence={setEvidenceTurn} highlightedItem={highlightedItem} />
            </div>
            <div role="tabpanel" id="panel-history" aria-labelledby="tab-history" hidden={tab !== 'history'}>
              <HistoryTab key={`${data.conversation_id}:${data.annotation_version}`} conversationId={data.conversation_id} current={data.notes} />
            </div>
            {evidenceTurn && <EvidencePanel turnId={evidenceTurn} onClose={() => setEvidenceTurn(null)} />}
          </>
        </>
      ) : (
        <StateView loading={loading} error={error} onRetry={reload} />
      )}
    </section>
  )
}
