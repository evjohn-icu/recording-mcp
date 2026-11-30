import { useEffect, useMemo, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { ApiError, getConversation, getTopics, listConversations } from '../api/client'
import { briefScopeSeedFromParams, type BriefScopeSeed } from '../api/brief-scope'
import { assertionStateLabel, sourceStateLabel } from '../api/brief-state'
import { getBriefPolishConfig, listBriefPeople, polishBrief, previewBrief, type BriefRequest, type BriefResult, type PolishResponse } from '../api/brief'
import { createConsolidation, deleteConsolidation, getConsolidation, listConsolidations, refreshConsolidation, updateConsolidationAutoMaintain, type ConsolidationRequest, type ConsolidationView } from '../api/consolidations'
import { exportBriefMarkdown, type BriefMarkdownFormat } from '../api/brief-markdown'
import { useApi } from '../hooks/useApi'
import { useAudio } from '../components/AudioBar'

type ScopePickerKind = 'person' | 'topic' | 'conversation' | 'project'
type ConversationOption = { conversation_id: string; title: string }
const scopeLabels = { person: '人物', topic: '主题', conversation: '会话', project: '项目' }

const sectionLabels: Record<string, string> = {
  background: '背景', previous_discussions: '过往讨论', follow_up_candidates: '待跟进候选', changes_conflicts: '变化与冲突', unknowns: '未知事项',
}
function ids(value: string): string[] { return value.split(/[\s,，]+/).map((item) => item.trim()).filter(Boolean) }
function asRFC3339(value: string): string | undefined { return value ? new Date(value).toISOString() : undefined }

function consolidationStatusLabel(status: string, stale?: boolean): string {
  if (stale) return '已生成 · 来源已变化'
  switch (status) {
    case 'empty': return '未生成'
    case 'pending': return '生成中'
    case 'ready': return `已生成（${assertionStateLabel('proposed')}）`
    case 'failed': return '生成失败'
    default: return '状态未知'
  }
}
function consolidationScopeLabel(request: ConsolidationRequest): string {
  const scope = request.scope
  const ids = [...(scope.person_ids ?? []), ...(scope.topic_ids ?? []), ...(scope.conversation_ids ?? [])]
  const kindLabel = scopeLabels[scope.kind]
  const shown = ids.slice(0, 3).join('、') + (ids.length > 3 ? ` 等 ${ids.length} 项` : '')
  return `跨会话归纳 · ${kindLabel}（${shown || '未指定'}）`
}
function consolidationErrorMessage(error: unknown, fallback: string): string {
  if (error instanceof ApiError) {
    if (error.code === 'consent_required') return '该操作需要先勾选同意。'
    if (error.code === 'version_conflict') return '注册已更新，请刷新后重试。'
    if (error.code === 'request_conflict') return '同一请求编号已用于不同内容；请使用新的生成操作重试。'
    if (error.status === 503) return '跨会话归纳服务未启用。'
    return error.message || fallback
  }
  return error instanceof Error ? error.message : fallback
}

function GapSummary({ gaps }: { gaps: BriefResult['gaps'] }) {
  if (!gaps.length) return null
  const messages: Record<string, string> = {
    empty_section: '部分栏目没有当前来源', unknown_time_excluded: '部分来源的录音时间未知，已从日期范围中排除',
    source_scan_cap: '已达到来源扫描上限', evidence_budget: '证据数量已达到上限',
    scope_or_budget: '部分符合范围的轮次未纳入', byte_budget: '结果大小已达到上限',
  }
  const descriptions = [...new Set(gaps.map((gap) => messages[gap.kind] || '部分资料存在缺口'))]
  return <p>数据缺口（{gaps.length}） · {descriptions.join(' · ')}</p>
}

function GapDetails({ gaps }: { gaps: BriefResult['gaps'] }) {
  return gaps.length > 0 && <ul>{gaps.map((gap, index) => <li key={index}>{gap.kind}：{gap.detail}</li>)}</ul>
}

export function BriefPage() {
  const [params] = useSearchParams()
  return <BriefForm key={params.toString()} seed={briefScopeSeedFromParams(params)} />
}

function BriefForm({ seed }: { seed: BriefScopeSeed }) {
  const [initialScope] = useState(seed)
  const [cursor, setCursor] = useState<string>()
  const [loadedPages, setLoadedPages] = useState<ConversationOption[]>([])
  const conversations = useApi((signal) => listConversations({ limit: 100, cursor }, signal), [cursor])
  const [sourceWarning, setSourceWarning] = useState(seed.error || '')
  const [deniedIds, setDeniedIds] = useState<string[]>([])
  const [seedOptions, setSeedOptions] = useState<ConversationOption[]>([])
  const [unresolvedIds, setUnresolvedIds] = useState(initialScope.conversationIds)
  const [checkSources, setCheckSources] = useState(0)
  const [checkingSources, setCheckingSources] = useState(initialScope.conversationIds.length > 0)
  const people = useApi(() => listBriefPeople(), [])
  const topics = useApi((signal) => getTopics(undefined, signal), [])
  const [kind, setKind] = useState<ScopePickerKind>(seed.kind)
  const [conversationIds, setConversationIds] = useState(seed.conversationIds)
  const [topicIds, setTopicIds] = useState(seed.topicIds)
  useEffect(() => {
    if (!initialScope.conversationIds.length) return
    const controller = new AbortController()
    setCheckingSources(true)
    void Promise.allSettled(initialScope.conversationIds.map((id) => getConversation(id, controller.signal))).then((responses) => {
      if (controller.signal.aborted) return
      const available: ConversationOption[] = [], denied: string[] = [], unresolved: string[] = []
      responses.forEach((response, index) => {
        const id = initialScope.conversationIds[index]
        if (response.status === 'fulfilled') available.push({ conversation_id: id, title: response.value.title })
        else if (response.reason instanceof ApiError && [403, 404, 410].includes(response.reason.status)) denied.push(id)
        else unresolved.push(id)
      })
      setSeedOptions(available)
      setDeniedIds(denied)
      setUnresolvedIds(unresolved)
      if (denied.length) {
        setConversationIds((selected) => selected.filter((id) => !denied.includes(id)))
        setSourceWarning('来源不可用或无权访问')
      }
      setCheckingSources(false)
    })
    return () => controller.abort()
  }, [initialScope, checkSources])
  const [personIdsText, setPersonIdsText] = useState('')
  const [after, setAfter] = useState('')
  const [before, setBefore] = useState('')
  const [result, setResult] = useState<BriefResult | null>(null)
  const [savedRequest, setSavedRequest] = useState<BriefRequest | null>(null)
  const [error, setError] = useState('')
  const [copyStatus, setCopyStatus] = useState('')
  const [busy, setBusy] = useState(false)
  const [format, setFormat] = useState<BriefMarkdownFormat>('compact')
  const [polishConfig, setPolishConfig] = useState<{ loading: boolean; enabled: boolean }>({ loading: true, enabled: false })
  const [polishConsent, setPolishConsent] = useState(false)
  const [polishBusy, setPolishBusy] = useState(false)
  const [polishError, setPolishError] = useState('')
  const [polishResult, setPolishResult] = useState<PolishResponse | null>(null)
  const polishAbort = useRef<AbortController | null>(null)
  const polishGeneration = useRef(0)
  const previewAbort = useRef<AbortController | null>(null)
  const previewGeneration = useRef(0)
  const [openEvidence, setOpenEvidence] = useState<Record<string, boolean>>({})
  const [consolidations, setConsolidations] = useState<ConsolidationView[]>([])
  const [consolidationsEnabled, setConsolidationsEnabled] = useState(true)
  const [consolidationsLoading, setConsolidationsLoading] = useState(true)
  const [selectedConsolidationId, setSelectedConsolidationId] = useState<string | null>(null)
  const [consolidationDetail, setConsolidationDetail] = useState<ConsolidationView | null>(null)
  const [consolidationError, setConsolidationError] = useState('')
  const [consolidationStatus, setConsolidationStatus] = useState('')
  const [consolidationBusy, setConsolidationBusy] = useState(false)
  const [generateConsent, setGenerateConsent] = useState(false)
  const [autoMaintainConsent, setAutoMaintainConsent] = useState(false)
  const [createWithAuto, setCreateWithAuto] = useState(false)
  const consolidationPoll = useRef<number | null>(null)
  const consolidationDetailAbort = useRef<AbortController | null>(null)
  const formMounted = useRef(true)
  const consolidationDetailGeneration = useRef(0)
  const consolidationPanel = useRef<HTMLDetailsElement>(null)
  const pendingConsolidation = consolidations.some((view) => view.status === 'pending' || view.status === 'failed')
  useEffect(() => {
    if (consolidationPanel.current && (consolidationBusy || consolidationError || selectedConsolidationId || pendingConsolidation)) consolidationPanel.current.open = true
  }, [consolidationBusy, consolidationError, selectedConsolidationId, pendingConsolidation])
  const audio = useAudio()
  const evidenceById = useMemo(() => new Map((result?.evidence ?? []).map((item) => [item.id, item])), [result])
  useEffect(() => {
    const controller = new AbortController()
    getBriefPolishConfig(controller.signal).then((config) => setPolishConfig({ loading: false, enabled: config.enabled })).catch(() => setPolishConfig({ loading: false, enabled: false }))
    return () => controller.abort()
  }, [])
  useEffect(() => () => { polishAbort.current?.abort(); previewAbort.current?.abort() }, [])
  useEffect(() => {
    const controller = new AbortController()
    listConsolidations(50, controller.signal)
      .then((page) => { setConsolidations(page.consolidations); setConsolidationsEnabled(true); setConsolidationsLoading(false) })
      .catch((error: unknown) => {
        if (controller.signal.aborted) return
        setConsolidationsLoading(false)
        if (error instanceof ApiError && (error.code === 'consolidation_disabled' || error.status === 503)) {
          setConsolidationsEnabled(false)
        } else {
          setConsolidationError(consolidationErrorMessage(error, '读取归纳注册失败'))
        }
      })
    return () => controller.abort()
  }, [])
  useEffect(() => {
    formMounted.current = true
    return () => {
      formMounted.current = false
      consolidationDetailAbort.current?.abort()
      if (consolidationPoll.current !== null) window.clearTimeout(consolidationPoll.current)
    }
  }, [])
  function stopConsolidationPoll() {
    if (consolidationPoll.current !== null) { window.clearTimeout(consolidationPoll.current); consolidationPoll.current = null }
  }
  function scheduleConsolidationPoll(id: string, attempt: number) {
    if (!formMounted.current) return
    stopConsolidationPoll()
    consolidationPoll.current = window.setTimeout(() => { void loadConsolidationDetail(id, attempt + 1) }, 1500)
  }
  function cancelConsolidationDetail() {
    stopConsolidationPoll()
    consolidationDetailAbort.current?.abort()
    consolidationDetailGeneration.current++
  }
  async function loadConsolidationDetail(id: string, attempt = 0) {
    if (!formMounted.current) return
    cancelConsolidationDetail()
    if (attempt === 0 && id !== selectedConsolidationId) { setGenerateConsent(false); setConsolidationDetail(null) }
    setSelectedConsolidationId(id)
    const controller = new AbortController()
    consolidationDetailAbort.current = controller
    const generation = consolidationDetailGeneration.current
    try {
      const view = await getConsolidation(id, controller.signal)
      if (controller.signal.aborted || generation !== consolidationDetailGeneration.current) return
      setConsolidationError('')
      setConsolidationDetail(view)
      setConsolidations((prev) => prev.map((item) => item.id === view.id
        ? { ...item, status: view.status, version: view.version, auto_maintain: view.auto_maintain }
        : item))
      const awaitingMaintenance = view.auto_maintain && view.stale && view.status !== 'failed'
      if ((view.status === 'pending' || awaitingMaintenance) && attempt < 40) scheduleConsolidationPoll(id, attempt)
    } catch (error) {
      if (!controller.signal.aborted && generation === consolidationDetailGeneration.current) setConsolidationError(consolidationErrorMessage(error, '读取归纳状态失败'))
    } finally {
      if (consolidationDetailAbort.current === controller) consolidationDetailAbort.current = null
    }
  }
  async function createConsolidationRegistration() {
    if (!scopeReady || consolidationBusy || busy) return
    if (createWithAuto && !autoMaintainConsent) { setConsolidationError('启用自动维护前，请先勾选自动维护同意。'); return }
    setConsolidationBusy(true); setConsolidationError(''); setConsolidationStatus('')
    cancelConsolidationDetail()
    try {
      const view = await createConsolidation({ request: requestBody(), auto_maintain: createWithAuto, consent: createWithAuto && autoMaintainConsent })
      if (createWithAuto) setAutoMaintainConsent(false)
      setGenerateConsent(false)
      setConsolidations((prev) => [view, ...prev.filter((item) => item.id !== view.id)])
      setSelectedConsolidationId(view.id); setConsolidationDetail(view)
      setConsolidationStatus(`已创建注册 ${view.id}；生成前请先勾选同意。`)
    } catch (error) { setConsolidationError(consolidationErrorMessage(error, '创建注册失败')) } finally { setConsolidationBusy(false) }
  }
  async function generateConsolidation(view: ConsolidationView) {
    if (!generateConsent) { setConsolidationError('生成归纳需要先勾选同意。'); return }
    setConsolidationBusy(true); setConsolidationError(''); setConsolidationStatus('')
    try {
      const requestId = `manual-${Date.now()}-${Math.random().toString(36).slice(2, 8)}`
      const enqueued = await refreshConsolidation(view.id, { request_id: requestId, consent: true })
      setGenerateConsent(false)
      setConsolidationStatus(`已入队 ${enqueued.job_id}（${enqueued.status}）`)
      await loadConsolidationDetail(view.id)
    } catch (error) { setConsolidationError(consolidationErrorMessage(error, '生成归纳失败')) } finally { setConsolidationBusy(false) }
  }
  async function toggleAutoMaintain(view: ConsolidationView, next: boolean) {
    setConsolidationError('')
    if (next && !autoMaintainConsent) { setConsolidationError('启用自动维护前，请先勾选自动维护同意。'); return }
    if (consolidationBusy) return
    setConsolidationBusy(true)
    cancelConsolidationDetail()
    try {
      const updated = await updateConsolidationAutoMaintain(view.id, { auto_maintain: next, consent: next, expected_version: view.version })
      if (next) setAutoMaintainConsent(false)
      setConsolidations((prev) => prev.map((item) => item.id === updated.id
        ? { ...item, auto_maintain: updated.auto_maintain, version: updated.version }
        : item))
      if (selectedConsolidationId === view.id) {
        setConsolidationDetail(updated)
        if (next && updated.stale && updated.status !== 'failed') scheduleConsolidationPoll(view.id, 0)
      }
      setConsolidationStatus(next ? '已启用自动维护；来源变化后会自动重新生成。' : '已关闭自动维护。')
    } catch (error) { setConsolidationError(consolidationErrorMessage(error, '切换自动维护失败')) } finally { setConsolidationBusy(false) }
  }
  async function removeConsolidation(view: ConsolidationView) {
    setConsolidationBusy(true); setConsolidationError('')
    cancelConsolidationDetail()
    try {
      await deleteConsolidation(view.id, view.version)
      setConsolidations((prev) => prev.filter((item) => item.id !== view.id))
      if (selectedConsolidationId === view.id) { setSelectedConsolidationId(null); setConsolidationDetail(null); stopConsolidationPoll() }
      setConsolidationStatus('已删除注册及其关联任务。')
    } catch (error) { setConsolidationError(consolidationErrorMessage(error, '删除注册失败')) } finally { setConsolidationBusy(false) }
  }
  function toBriefRequest(request: ConsolidationRequest): BriefRequest {
    return {
      scope: {
        kind: request.scope.kind,
        person_ids: request.scope.person_ids ?? [],
        topic_ids: request.scope.topic_ids ?? [],
        conversation_ids: request.scope.conversation_ids ?? [],
      },
      started_after: request.started_after,
      started_before: request.started_before,
      max_items: request.max_items,
      max_evidence: request.max_evidence,
      max_bytes: request.max_bytes,
    }
  }
  // Source verification reuses the deterministic brief preview: the
  // registration's exact request rebuilds the package and expands the cited
  // entries so evidence text and conversation links stay resolvable.
  async function verifyConsolidationSources(view: ConsolidationView, entryIDs: string[]) {
    const generation = ++previewGeneration.current
    previewAbort.current?.abort()
    const controller = new AbortController(); previewAbort.current = controller
    setBusy(true); setError('')
    const request = toBriefRequest(view.request)
    try {
      const next = await previewBrief(request, controller.signal)
      if (generation !== previewGeneration.current || controller.signal.aborted) return
      setResult(next); setSavedRequest(request)
      setOpenEvidence((prev) => { const open = { ...prev }; for (const id of entryIDs) open[id] = true; return open })
      setConsolidationStatus('已按该注册的范围重建简报；在上方简报预览展开对应条目即可核对来源原文与会话链接。')
      document.querySelector('.brief-result')?.scrollIntoView({ behavior: 'smooth', block: 'start' })
    } catch (error) {
      if (!controller.signal.aborted && generation === previewGeneration.current) setError(error instanceof Error ? error.message : '重建简报失败')
    } finally { if (generation === previewGeneration.current) setBusy(false) }
  }
  const requestBody = (): BriefRequest => ({ scope: { kind, person_ids: kind === 'person' ? ids(personIdsText) : [], topic_ids: kind === 'topic' || kind === 'project' ? topicIds : [], conversation_ids: kind === 'conversation' || kind === 'project' ? conversationIds : [] }, started_after: asRFC3339(after), started_before: asRFC3339(before), max_items: 40, max_evidence: 80, max_bytes: 100000 })
  const draftIsStale = Boolean(result && savedRequest && JSON.stringify(requestBody()) !== JSON.stringify(savedRequest))
  useEffect(() => {
    previewGeneration.current += 1
    previewAbort.current?.abort()
    setBusy(false)
    setPolishConsent(false)
    polishGeneration.current += 1
    polishAbort.current?.abort()
    setPolishResult(null)
    setPolishError('')
    setPolishBusy(false)
  }, [kind, conversationIds, topicIds, personIdsText, after, before])
  async function submit(event: React.FormEvent) {
    event.preventDefault()
    if (!scopeReady || busy) return
    setBusy(true); setError(''); setCopyStatus(''); setPolishResult(null); setPolishError(''); setPolishConsent(false); setPolishBusy(false); polishGeneration.current += 1; polishAbort.current?.abort()
    const generation = ++previewGeneration.current
    previewAbort.current?.abort()
    const controller = new AbortController(); previewAbort.current = controller
    const body = requestBody()
    try { const next = await previewBrief(body, controller.signal); if (generation === previewGeneration.current) { setResult(next); setSavedRequest(body) } } catch (e) { if (!controller.signal.aborted && generation === previewGeneration.current) setError(e instanceof Error ? e.message : '生成预览失败') } finally { if (generation === previewGeneration.current) setBusy(false) }
  }
  function toggleId(values: string[], value: string, set: (next: string[]) => void) { set(values.includes(value) ? values.filter((x) => x !== value) : [...values, value]) }
  async function copyMarkdown() {
    if (!result) return
    try { await navigator.clipboard.writeText(exportBriefMarkdown(result, format)); setCopyStatus('Markdown 已复制。') } catch { setCopyStatus('复制失败，请检查剪贴板权限。') }
  }
  function downloadMarkdown() {
    if (!result) return
    const blob = new Blob([exportBriefMarkdown(result, format)], { type: 'text/markdown;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const anchor = document.createElement('a'); anchor.href = url; anchor.download = `brief-${result.snapshot_id}.md`; anchor.click()
    URL.revokeObjectURL(url); setCopyStatus('Markdown 文件已下载。')
  }
  async function requestPolish() {
    if (!result || !savedRequest || !polishConsent || !polishConfig.enabled) return
    const generation = ++polishGeneration.current
    polishAbort.current?.abort()
    const controller = new AbortController(); polishAbort.current = controller
    const snapshot = result.snapshot_id; setPolishBusy(true); setPolishConsent(false); setPolishError(''); setPolishResult(null)
    try {
      const candidate = await polishBrief({ request: savedRequest, snapshot_id: snapshot, consent: true }, controller.signal)
      if (generation === polishGeneration.current && candidate.snapshot_id === result.snapshot_id) setPolishResult(candidate)
    } catch (e) { if (!controller.signal.aborted && generation === polishGeneration.current) setPolishError(e instanceof Error ? e.message : '润色请求失败；确定性简报仍可使用。') }
    finally { if (generation === polishGeneration.current) setPolishBusy(false) }
  }
  const convs = useMemo(() => {
    const byId = new Map<string, ConversationOption>()
    for (const option of [...loadedPages, ...(conversations.data?.items ?? []), ...seedOptions]) {
      if (!deniedIds.includes(option.conversation_id)) byId.set(option.conversation_id, option)
    }
    return [...byId.values()]
  }, [loadedPages, conversations.data, seedOptions, deniedIds])
  const topicItems = topics.data?.topics ?? []
  const usesConversations = kind === 'conversation' || kind === 'project'
  const usesTopics = kind === 'topic' || kind === 'project'
  const missingTopics = topics.data && !topics.loading && !topics.error ? topicIds.filter((id) => !topicItems.some((topic) => topic.id === id)) : []
  const hasSelection = (usesConversations && conversationIds.length > 0) || (usesTopics && topicIds.length > 0) || (kind === 'person' && ids(personIdsText).length > 0)
  const needsConversationCheck = usesConversations && conversationIds.some((id) => unresolvedIds.includes(id))
  const needsTopicCheck = usesTopics && topicIds.length > 0 && (topics.loading || topics.error || !topics.data || missingTopics.length > 0)
  const scopeReady = hasSelection && !sourceWarning && !needsConversationCheck && !needsTopicCheck
  const scopeNames = result ? [
    ...(result.scope.person_ids ?? []).map((id) => people.data?.people.find((person) => person.id === id)?.label || id),
    ...(result.scope.topic_ids ?? []).map((id) => topicItems.find((topic) => topic.id === id)?.title || id),
    ...(result.scope.conversation_ids ?? []).map((id) => convs.find((conv) => conv.conversation_id === id)?.title || id),
  ] : []
  return <section className="page brief-page">
    <header className="page-header"><h1>记忆简报</h1><p className="page-subtitle">根据已保存的转写与归纳生成可核对的预览；断言不会自动升级为已确认事实。</p></header>
    <form className="temporal-form" onSubmit={(e) => void submit(e)}>
      <label>范围类型<select value={kind} onChange={(e) => setKind(e.target.value as ScopePickerKind)}>{[['person','人物'],['topic','主题'],['conversation','会话'],['project','项目（主题与会话）']].map(([v,l]) => <option value={v} key={v}>{l}</option>)}</select></label>
      {sourceWarning && <p className="note-error" role="alert">{sourceWarning}</p>}
      {usesConversations && <fieldset><legend>{kind === 'project' ? '项目内会话' : '会话'}</legend>
        {convs.map((c) => <label className="toggle-label" key={c.conversation_id}><input type="checkbox" checked={conversationIds.includes(c.conversation_id)} onChange={(event) => {
          if (event.target.checked) setSourceWarning('')
          toggleId(conversationIds, c.conversation_id, setConversationIds)
        }} />{c.title || c.conversation_id}</label>)}
        {conversations.loading && <p role="status">正在加载会话…</p>}
        {conversations.error && <p role="alert">会话列表加载失败。<button type="button" onClick={conversations.reload}>重试加载会话</button></p>}
        {!conversations.loading && !conversations.error && conversations.data?.next_cursor && <button type="button" onClick={() => {
          setLoadedPages(convs)
          setCursor(conversations.data?.next_cursor)
        }}>加载更多会话</button>}
        {needsConversationCheck && (checkingSources ? <p role="status">正在核对所选会话…</p> : <p role="alert">无法读取所选会话。<button type="button" onClick={() => setCheckSources((attempt) => attempt + 1)}>重试读取会话</button></p>)}
        {!conversations.loading && !conversations.error && !convs.length && !needsConversationCheck && <p>没有可选择的会话。</p>}
      </fieldset>}
      {usesTopics && <fieldset><legend>主题</legend>
        {topicItems.map((t) => <label className="toggle-label" key={t.id}><input type="checkbox" checked={topicIds.includes(t.id)} onChange={(event) => {
          if (event.target.checked) setSourceWarning('')
          toggleId(topicIds, t.id, setTopicIds)
        }} />{t.title}</label>)}
        {topics.loading && <p role="status">正在加载主题…</p>}
        {topics.error && <p role="alert">主题列表加载失败。<button type="button" onClick={topics.reload}>重试读取主题</button></p>}
        {missingTopics.length > 0 && <div><p role="alert">来源不可用，请移除缺失的主题或重试。</p>
          {missingTopics.map((id) => <label key={id}><input type="checkbox" checked onChange={() => toggleId(topicIds, id, setTopicIds)} />不可用主题 {id}</label>)}
          <button type="button" onClick={topics.reload}>重试读取主题</button>
        </div>}
        {!topics.loading && !topics.error && !topicItems.length && <p>没有可选择的主题。</p>}
      </fieldset>}
      {kind === 'person' && <fieldset><legend>当前已确认关联的人物</legend>
        {people.data?.people.map((p) => <label className="toggle-label" key={p.id}><input type="checkbox" checked={ids(personIdsText).includes(p.id)} onChange={(event) => {
          if (event.target.checked) setSourceWarning('')
          toggleId(ids(personIdsText), p.id, (next) => setPersonIdsText(next.join(', ')))
        }} />{p.label}</label>)}
        {!people.data?.people.length && <p>没有当前有效的已确认人物关联。</p>}
        <details><summary>高级范围设置</summary><label>人物 ID（逗号分隔）<input value={personIdsText} onChange={(event) => {
          if (ids(event.target.value).length) setSourceWarning('')
          setPersonIdsText(event.target.value)
        }} placeholder="person-…" /></label></details>
      </fieldset>}
      <div className="filter-row"><label>开始时间<input type="datetime-local" value={after} onChange={(e) => setAfter(e.target.value)} /></label><label>结束时间<input type="datetime-local" value={before} onChange={(e) => setBefore(e.target.value)} /></label></div>
      {!hasSelection && <p>先选择至少一个来源</p>}
      <button type="submit" disabled={busy || !scopeReady}>{busy ? '生成中…' : '生成简报预览'}</button>
    </form>
    {error && <p role="alert" className="note-error">{error}</p>}
    {result && <section className="brief-result" aria-label="简报预览"><header><h2>简报预览</h2><div className="turn-actions"><label>导出格式<select aria-label="Markdown 导出格式" value={format} onChange={(e) => setFormat(e.target.value as BriefMarkdownFormat)}><option value="compact">精简</option><option value="detailed">详细</option></select></label><button type="button" className="secondary-button" onClick={() => void copyMarkdown()}>复制 Markdown</button><button type="button" className="secondary-button" onClick={downloadMarkdown}>下载 .md</button></div></header>
      {draftIsStale && <p className="status-badge" role="status">表单已修改；下方仍是上次生成的结果。重新生成后才会更新。</p>}
      {copyStatus && <p className="page-subtitle" role="status">{copyStatus}</p>}
      <p>范围：{scopeLabels[result.scope.kind]} · {scopeNames.join('、')}{savedRequest?.started_after && ` · 自 ${savedRequest.started_after}`}{savedRequest?.started_before && ` · 至 ${savedRequest.started_before}`}</p>
      <p>已选择 {result.coverage.selected_turns} / {result.coverage.eligible_turns} 个轮次 · 笔记 {result.coverage.selected_notes} · 未纳入轮次 {result.coverage.omitted_turns} · 未纳入笔记 {result.coverage.omitted_notes} · {result.truncated ? '结果已截断' : '完整返回'}{result.degraded && ' · 部分资料存在缺口'}</p>
      {Object.entries(result.sections).map(([key, entries]) => <section key={key}><h3>{sectionLabels[key] || key}</h3>{entries.length ? entries.map((entry) => <article className="note-card" key={entry.id}><p>{entry.text} {entry.text_truncated && <span className="status-badge">节选已截断</span>}</p><p className="page-subtitle">{sourceStateLabel(entry.source_state)} · {assertionStateLabel(entry.assertion_state)}</p>
        {entry.evidence_ids.length > 0 && <button type="button" className="link-button" onClick={() => setOpenEvidence((s) => ({ ...s, [entry.id]: !s[entry.id] }))}>{openEvidence[entry.id] ? '收起证据' : `查看证据（${entry.evidence_ids.length}）`}</button>}
        {openEvidence[entry.id] && entry.evidence_ids.map((id) => { const ev = evidenceById.get(id); return ev ? <blockquote key={id}>{ev.text}<div className="turn-actions"><button type="button" className="secondary-button" onClick={() => audio.play(ev.turn_id)}>播放证据</button><span>{sourceStateLabel(ev.source_state)}</span></div></blockquote> : <p key={id}>证据不在当前返回中</p> })}
      </article>) : <p className="page-subtitle">栏目没有当前来源</p>}</section>)}
      <section><h3>证据（{result.evidence.length}）</h3>{result.evidence.map((ev) => <article className="note-card" key={ev.id}>
        <p>{ev.text} {ev.text_truncated && <span className="status-badge">节选已截断</span>}</p><p className="page-subtitle">{sourceStateLabel(ev.source_state)}</p>
        <p className="page-subtitle">录音时间：{ev.started_at || '未知'}</p>
        <div className="turn-actions"><button type="button" className="secondary-button" onClick={() => audio.play(ev.turn_id, { startMs: ev.global_start_ms ?? null, endMs: ev.global_end_ms ?? null })}>播放证据</button><a href={`/c/${encodeURIComponent(ev.conversation_id)}?item=${encodeURIComponent(ev.turn_id)}`}>打开完整来源</a></div>
      </article>)}</section>
      <GapSummary gaps={result.gaps} />
      <details><summary>来源与技术详情</summary><p>快照 {result.snapshot_id}</p>
        {Object.values(result.sections).flat().map((entry) => <p key={entry.id}>条目 {entry.id} · {entry.source_state} · {entry.assertion_state} · 证据 {entry.evidence_ids.join('、') || '无'}</p>)}
        {result.evidence.map((ev) => <div key={ev.id}><p>证据 {ev.id} · {ev.source_state} · 轮次 {ev.turn_id}{ev.global_start_ms != null && ` · ${ev.global_start_ms} ms`}</p>
          {ev.transcript_revision && <p>转写修订：{ev.transcript_revision}</p>}
          {ev.source_attachment_id && <p>来源附件：{ev.source_attachment_id}</p>}
          {ev.provenance && <p>来源说明：{ev.provenance}</p>}
        </div>)}
        <GapDetails gaps={result.gaps} />
      </details>
      <section className="brief-polish" aria-labelledby="brief-polish-title"><h3 id="brief-polish-title">可选 AI 润色</h3>
        {polishConfig.loading ? <p role="status">正在读取润色服务状态…</p> : !polishConfig.enabled ? <p>润色服务未启用；确定性简报仍可复制或下载。</p> : <>
          <p>润色会把此快照范围内的简报请求发送到服务端配置的模型处理；该模型可能由外部服务提供。只会在你勾选同意并点击按钮后发送。已发送的数据和导出的副本无法撤回。</p>
          <label className="toggle-label"><input type="checkbox" checked={polishConsent} onChange={(e) => setPolishConsent(e.target.checked)} />我同意将此范围的简报内容发送给服务端配置的模型进行润色。</label>
          <button type="button" className="secondary-button" disabled={!polishConsent || polishBusy || busy || draftIsStale} onClick={() => void requestPolish()}>{polishBusy ? '润色中…' : '生成独立候选'}</button>
          {draftIsStale && <p>表单已修改，请先重新生成快照，再请求润色。</p>}
          {polishBusy && <p role="status">正在等待候选文本…</p>}
          {polishError && <p role="alert" className="note-error">{polishError} 确定性简报仍可使用。</p>}
          {polishResult && polishResult.snapshot_id === result.snapshot_id && <div className="brief-candidates" aria-label="AI 润色候选"><h4>独立候选（待审核）</h4>
            {polishResult.degraded && <p>候选服务部分降级</p>}
            {polishResult.degraded && polishResult.reason && <details><summary>来源与技术详情</summary>{polishResult.reason}</details>}
            {polishResult.candidates.map((candidate) => <article className="note-card" key={candidate.entry_id}><p>{candidate.text}</p>
              <p className="page-subtitle">候选状态：{assertionStateLabel(candidate.assertion_state)}</p>
              <details><summary>来源与技术详情</summary><p>{candidate.assertion_state} · 来源条目：{candidate.entry_id} · 证据 ID：{candidate.evidence_ids.join('、') || '无'}</p></details>
              {candidate.evidence_ids.length > 0 && <button type="button" className="link-button" onClick={() => setOpenEvidence((s) => ({ ...s, [`candidate:${candidate.entry_id}`]: !s[`candidate:${candidate.entry_id}`] }))}>{openEvidence[`candidate:${candidate.entry_id}`] ? '收起关联证据' : '查看关联证据'}</button>}
              {openEvidence[`candidate:${candidate.entry_id}`] && candidate.evidence_ids.map((id) => { const ev = evidenceById.get(id); return ev ? <blockquote key={id}>{ev.text}<div className="turn-actions"><button type="button" className="secondary-button" onClick={() => audio.play(ev.turn_id, { startMs: ev.global_start_ms ?? null, endMs: ev.global_end_ms ?? null })}>播放证据</button><span>{sourceStateLabel(ev.source_state)}</span></div></blockquote> : <p key={id}>证据不在当前返回中</p> })}
            </article>)}
          </div>}
        </>}
      </section>
    </section>}
    {consolidationsEnabled && <details className="brief-consolidations" aria-label="跨会话归纳" ref={consolidationPanel}>
      <summary><h2>跨会话归纳</h2></summary>
      <p className="page-subtitle">把显式选择的跨会话范围注册为可维护的归纳。结果是待核对建议，不会写入已确认内容；来源变化后旧正文立即隐藏，需要重新生成并核对。</p>
      <div className="turn-actions">
        <button type="button" className="secondary-button" disabled={!scopeReady || consolidationBusy || busy} onClick={() => void createConsolidationRegistration()}>从当前简报范围创建注册</button>
        <label className="toggle-label"><input type="checkbox" checked={createWithAuto} onChange={(e) => setCreateWithAuto(e.target.checked)} />同时启用自动维护</label>
        <label className="toggle-label"><input type="checkbox" checked={autoMaintainConsent} onChange={(e) => setAutoMaintainConsent(e.target.checked)} />我同意对固定范围自动调用模型维护归纳。</label>
      </div>
      {consolidationsLoading && <p role="status">正在读取注册…</p>}
      {consolidationError && <p role="alert" className="note-error">{consolidationError}</p>}
      {consolidationStatus && <p role="status" className="page-subtitle">{consolidationStatus}</p>}
      {!consolidationsLoading && !consolidationError && !consolidations.length && <p className="page-subtitle">还没有注册；在上方确认简报范围后即可创建。</p>}
      <ul className="consolidation-list">
        {consolidations.map((view) => <li key={view.id} className={view.id === selectedConsolidationId ? 'consolidation-item selected' : 'consolidation-item'}>
          <div className="consolidation-row">
            <button type="button" className="link-button" disabled={consolidationBusy} onClick={() => void loadConsolidationDetail(view.id)}>{consolidationScopeLabel(view.request)}</button>
            <span className={`status-badge consolidation-status-${view.status}`}>{consolidationStatusLabel(view.status, view.stale)}</span>
            {view.auto_maintain && <span className="status-badge">自动维护中</span>}
            <span className="page-subtitle">版本 {view.version}</span>
            <label className="toggle-label"><input type="checkbox" disabled={consolidationBusy} checked={view.auto_maintain} onChange={(e) => void toggleAutoMaintain(view, e.target.checked)} />自动维护</label>
            <button type="button" className="secondary-button" disabled={consolidationBusy} onClick={() => void removeConsolidation(view)}>删除</button>
          </div>
          {view.id === selectedConsolidationId && consolidationDetail && consolidationDetail.id === view.id && <div className="consolidation-detail">
            <div className="turn-actions">
              <label className="toggle-label"><input type="checkbox" checked={generateConsent} onChange={(e) => setGenerateConsent(e.target.checked)} />我同意将该注册范围的当前内容发送给服务端配置的模型生成归纳。</label>
              <button type="button" className="secondary-button" disabled={!generateConsent || consolidationBusy} onClick={() => void generateConsolidation(consolidationDetail)}>生成归纳</button>
              <button type="button" className="secondary-button" disabled={consolidationBusy} onClick={() => void loadConsolidationDetail(consolidationDetail.id)}>刷新状态</button>
            </div>
            <p className="page-subtitle">状态 {consolidationStatusLabel(consolidationDetail.status, consolidationDetail.stale)} · 版本 {consolidationDetail.version} · 模型 {consolidationDetail.result?.model || consolidationDetail.model || '未生成'}</p>
            <details><summary>来源与技术详情</summary><p>注册 {view.id}</p>
              {consolidationDetail.result && <><p>快照 {consolidationDetail.result.snapshot_id}</p><GapDetails gaps={consolidationDetail.result.gaps} /></>}
            </details>
            {consolidationDetail.stale
              ? <p role="alert" className="note-error">来源已变化，之前的归纳正文已隐藏；请重新生成后再核对。</p>
              : consolidationDetail.result && <div className="consolidation-result">
                {consolidationDetail.result.truncated && <p className="status-badge">结果已截断：只覆盖预算内的内容，不代表全部历史。</p>}
                {consolidationDetail.result.dropped_invalid ? <p className="page-subtitle">已丢弃 {consolidationDetail.result.dropped_invalid} 条无效候选（引用缺失或未覆盖两个会话）。</p> : null}
                {consolidationDetail.result.summaries.map((summary, index) => <article className="note-card" key={index}>
                  <p>{summary.text}</p>
                  <p className="page-subtitle">断言状态：{assertionStateLabel(summary.assertion_state)}</p>
                  <details><summary>来源与技术详情</summary><p>{summary.assertion_state} · 引用条目：{summary.evidence_entry_ids.join('、') || '无'}</p></details>
                  <button type="button" className="link-button" onClick={() => void verifyConsolidationSources(consolidationDetail, summary.evidence_entry_ids)}>核对来源（按注册范围重建简报并展开证据）</button>
                </article>)}
                {!consolidationDetail.result.summaries.length && <p className="page-subtitle">本次没有可保留的摘要；请查看数据缺口。</p>}
                <h4>覆盖</h4>
                <p className="page-subtitle">已选择 {consolidationDetail.result.coverage.selected_turns} / {consolidationDetail.result.coverage.eligible_turns} 个轮次 · 笔记 {consolidationDetail.result.coverage.selected_notes} · 未纳入轮次 {consolidationDetail.result.coverage.omitted_turns} · 未纳入笔记 {consolidationDetail.result.coverage.omitted_notes}</p>
                <GapSummary gaps={consolidationDetail.result.gaps} />
              </div>}
            {consolidationDetail.status === 'failed' && <p role="alert" className="note-error">上次生成失败；来源未变化时可重新生成。</p>}
          </div>}
        </li>)}
      </ul>
    </details>}
  </section>
}
