import { useEffect, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { getCapabilities, getTopics, search, searchHybrid } from '../api/client'
import {
  availableRetrievalVersions,
  resolveDefaultRetrievalVersion,
  resolveEffectiveFusion,
  type FusionMode,
} from '../api/retrieval-version'
import type { HybridView, Item, SearchHit, SearchPageView, Topic } from '../api/types'
import { useApi } from '../hooks/useApi'
import { Filters, type FilterValues } from '../components/Filters'
import { SearchResults } from '../components/SearchResults'
import { StateView } from '../components/StateView'
import { SufficiencyPanel } from '../components/SufficiencyPanel'

type Scope = 'raw' | 'derived' | 'both'

// The "(默认)" marker follows the backend's advertised default so a daily v2
// deployment no longer labels v1 as the default (legacy deployments keep the
// old labels because default_version is absent there).
function versionLabels(defaultVersion: string | undefined) {
  return {
    v1: `v1${defaultVersion === 'v1' ? '（默认）' : ''}`,
    v2: `v2${defaultVersion === 'v2' ? '（默认）' : '（实验；质量因查询而异）'}`,
    v3: `v3${defaultVersion === 'v3' ? '（默认）' : '（实验；证据准入）'}`,
  }
}

function itemToHit(item: Item, titles: Record<string, string>, isHybrid: boolean): SearchHit {
  const isTurn = item.kind === 'turn'
  return {
    kind: item.kind,
    id: item.id,
    text: item.content || item.summary || item.title || '',
    conversation_id: item.conversation_id,
    why: isHybrid ? 'hybrid' : isTurn ? 'turn' : 'note',
    score: 0,
    evidence_turn_ids: item.evidence_turn_ids,
    global_start_ms: item.global_start_ms,
    speaker_person_id: item.speaker_person_id,
    stale: item.stale,
    ambient: item.ambient,
    derived_from: item.derived_from,
    conversation_title: titles[item.conversation_id] || '',
  }
}

function Diagnostics({ hybrid }: { hybrid: HybridView }) {
  const rerankMissing = hybrid.degrade_reason.toLowerCase().includes('rerank')
  return (
    <details className="diagnostics">
      <summary>诊断（实验）</summary>
      <div className="diagnostics-body">
        {hybrid.degraded && (
          <p className="diagnostics-degraded" role="status">
            降级：{rerankMissing ? '未配置重排' : '语义不可用或索引为空'} — {hybrid.degrade_reason}
          </p>
        )}
        {hybrid.trace.fusion && (
          <p>融合方式：{hybrid.trace.fusion === 'rrf' ? 'RRF（检索融合）' : '原始分支分数'}</p>
        )}
        <p>语义索引条目：{hybrid.trace.semantic.indexed}</p>
        <p>字面命中：{hybrid.trace.lexical.hit_ids.length} 条</p>
        <p>语义命中：{hybrid.trace.semantic.hit_ids.length} 条</p>
        {hybrid.trace.lexical.hit_ids.length > 0 && (
          <p className="diagnostics-ids">字面 hit_ids：{hybrid.trace.lexical.hit_ids.join(', ')}</p>
        )}
        {hybrid.trace.semantic.hit_ids.length > 0 && (
          <p className="diagnostics-ids">语义 hit_ids：{hybrid.trace.semantic.hit_ids.join(', ')}</p>
        )}
        {hybrid.gaps.length > 0 && (
          <ul className="diagnostics-gaps">
            {hybrid.gaps.map((gap) => <li key={`${gap.kind}-${gap.detail}`}>{gap.kind}：{gap.detail}</li>)}
          </ul>
        )}
        <table className="diagnostics-table">
          <thead>
            <tr><th>条目</th><th>来源</th><th>分数</th></tr>
          </thead>
          <tbody>
            {hybrid.ranking.map((entry) => (
              <tr key={entry.item_id}>
                <td>{entry.kind} {entry.item_id}</td>
                <td>{entry.retrieval_sources.join(' + ') || '—'}</td>
                <td>{entry.retrieval_score.toFixed(4)}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    </details>
  )
}

export function SearchPage() {
  const [params] = useSearchParams()
  const signature = JSON.stringify(['hybrid', 'retrieval_version', 'fusion'].map((key) => params.getAll(key)))
  const explicit = ['hybrid', 'retrieval_version', 'fusion'].some((key) => params.has(key))
  const [advancedOpen, setAdvancedOpen] = useState(explicit)
  useEffect(() => { if (explicit) setAdvancedOpen(true) }, [signature])
  return <SearchPageContent key={params.toString()} advancedOpen={advancedOpen} onAdvancedToggle={setAdvancedOpen} />
}

function SearchPageContent({ advancedOpen, onAdvancedToggle }: { advancedOpen: boolean; onAdvancedToggle: (open: boolean) => void }) {
  const [params, setParams] = useSearchParams()
  const inputRef = useRef<HTMLInputElement>(null)
  const q = params.get('q') || ''
  const scope = (params.get('scope') as Scope | null) || 'both'
  const capabilities = useApi((signal) => getCapabilities(signal), [])
  const retrieval = capabilities.data?.retrieval
  // Capabilities are "resolved" once they loaded or definitively failed; on
  // failure the page keeps working on the legacy path (v1, hybrid off).
  const capabilitiesResolved = capabilities.data !== undefined || capabilities.error !== undefined
  const dailySearch = retrieval?.daily_search === true
  const backendDefaultVersion = retrieval?.default_version
  // hybrid=1 forces hybrid on, hybrid=0 keeps it explicitly off, and with no
  // parameter a daily deployment defaults to hybrid while legacy stays lexical.
  const hybridParam = params.get('hybrid')
  const hybridEnabled = hybridParam === '1' || (hybridParam === null && dailySearch)
  const mode = hybridEnabled ? 'hybrid' : 'lexical'
  const v3Available = retrieval?.v3_available === true
  const retrievalVersion = resolveDefaultRetrievalVersion(params.get('retrieval_version'), backendDefaultVersion)
  const explicitHybrid = hybridParam === '1' && ['v1', 'v2', 'v3'].includes(params.get('retrieval_version') || '')
  const hybridReady = capabilitiesResolved || explicitHybrid
  const fusion: FusionMode = resolveEffectiveFusion({
    urlFusion: params.get('fusion'),
    retrievalVersion,
    hybridEnabled,
    topicId: params.get('topic_id') || undefined,
    dailySearch,
    backendDefaultFusion: retrieval?.default_fusion,
  })
  const pickerVersions = availableRetrievalVersions(v3Available || retrievalVersion === 'v3')
  const versionLabelsMap = versionLabels(capabilitiesResolved ? backendDefaultVersion : undefined)
  const filters: FilterValues = {
    startedAfter: params.get('started_after') || undefined,
    startedBefore: params.get('started_before') || undefined,
    topicId: params.get('topic_id') || undefined,
  }
  const filterKey = JSON.stringify(filters)
  const [input, setInput] = useState(q)
  const [cursor, setCursor] = useState<string | undefined>(undefined)
  const [extraHits, setExtraHits] = useState<SearchHit[]>([])
  const [nextCursor, setNextCursor] = useState<string | undefined>(undefined)

  useEffect(() => {
    setInput(q)
  }, [q])

  useEffect(() => {
    if (input === q) return
    const timer = window.setTimeout(() => {
      const updated = new URLSearchParams(params)
      if (input) updated.set('q', input)
      else updated.delete('q')
      setCursor(undefined)
      setExtraHits([])
      setParams(updated, { replace: true })
    }, 300)
    return () => window.clearTimeout(timer)
  }, [input, q, params, setParams])

  const lexical = useApi(
    (signal) =>
      capabilitiesResolved && !hybridEnabled && q.trim()
        ? search(
            {
              q,
              scope,
              topic_id: filters.topicId,
              started_after: filters.startedAfter,
              started_before: filters.startedBefore,
              cursor,
              limit: 50,
            },
            signal,
          ).then((page) => ({ page, cursor }))
        : Promise.resolve({ page: { hits: [], degraded: false } as SearchPageView, cursor }),
    [q, scope, filterKey, cursor, hybridEnabled, capabilitiesResolved],
  )

  const hybrid = useApi(
    (signal) =>
      hybridReady && hybridEnabled && q.trim()
        ? searchHybrid(
            {
              q,
              mode,
              retrieval_version: retrievalVersion,
              fusion,
              topic_id: filters.topicId,
              started_after: filters.startedAfter,
              started_before: filters.startedBefore,
              max_items: 20,
            },
            signal,
          )
        : Promise.resolve<HybridView | undefined>(undefined),
    [q, mode, retrievalVersion, fusion, filterKey, hybridEnabled, hybridReady],
  )

  const topics = useApi((signal) => getTopics(undefined, signal), [])

  useEffect(() => {
    const result = lexical.data
    if (!result || result.cursor !== cursor) return
    const page = result.page
    setExtraHits((previous) => {
      const combined = cursor ? [...previous, ...page.hits] : page.hits
      const seen = new Set<string>()
      return combined.filter((hit) => {
        const identity = `${hit.kind}:${hit.id}`
        if (seen.has(identity)) return false
        seen.add(identity)
        return true
      })
    })
    setNextCursor(page.next_cursor)
  }, [lexical.data, cursor])

  useEffect(() => {
    setExtraHits([])
    setNextCursor(undefined)
  }, [q, scope, retrievalVersion, fusion, filterKey, hybridEnabled])

  function updateParams(next: Partial<Record<string, string | undefined>>) {
    const updated = new URLSearchParams(params)
    for (const [key, value] of Object.entries(next)) {
      if (value === undefined || value === '') updated.delete(key)
      else updated.set(key, value)
    }
    setCursor(undefined)
    setExtraHits([])
    setParams(updated, { replace: true })
  }

  function updateFilters(next: FilterValues) {
    updateParams({
      started_after: next.startedAfter,
      started_before: next.startedBefore,
      topic_id: next.topicId,
    })
  }

  const hybridHits = hybrid.data ? hybrid.data.items.map((item) => itemToHit(item, hybrid.data!.conversation_titles, true)) : []
  const hits = hybridEnabled ? hybridHits : extraHits
  const loading = hybridEnabled ? hybrid.loading : lexical.loading
  const error = hybridEnabled ? hybrid.error : lexical.error
  const topicList: Topic[] = topics.data?.topics ?? []
  const searched = q.trim().length > 0

  return (
    <section className="page">
      <header className="page-header">
        <h1>搜索</h1>
        <p className="page-subtitle">在原始转录与 AI 归纳中查找记忆</p>
      </header>
      <div className="search-controls">
        <label className="search-input-label">
          关键词
          <input
            type="search"
            data-search-input="true"
            value={input}
            ref={inputRef}
            onChange={(event) => setInput(event.target.value)}
            placeholder="输入关键词，按 / 聚焦"
          />
        </label>
        <label>
          范围
          <select value={hybridEnabled ? 'both' : scope} disabled={hybridEnabled} onChange={(event) => updateParams({ scope: event.target.value })}>
            <option value="both">{hybridEnabled ? '全部类型（混合检索）' : '全部'}</option>
          {!hybridEnabled && <><option value="raw">仅原始转录</option>
            <option value="derived">仅AI归纳</option></>}
          </select>
        </label>
      </div>
      <Filters value={filters} topics={topicList} onChange={updateFilters} showStatus={false} />
      <details className="search-advanced diagnostics" open={advancedOpen} onToggle={(event) => onAdvancedToggle(event.currentTarget.open)}>
        <summary>高级检索设置</summary>
        <div className="search-controls">
        <label className="toggle-label">
          <input
            type="checkbox"
            checked={hybridEnabled}
            onChange={(event) => updateParams({ hybrid: event.target.checked ? '1' : '0' })}
          />
          混合检索（实验）
        </label>
        {hybridEnabled && (
          <label>
            检索版本
            <select aria-label="检索版本" value={retrievalVersion} onChange={(event) => updateParams({ retrieval_version: event.target.value })}>
              {pickerVersions.map((version) => (
                <option key={version} value={version}>{versionLabelsMap[version]}</option>
              ))}
            </select>
          </label>
        )}
        </div>
        {hybridEnabled && hybrid.data && <Diagnostics hybrid={hybrid.data} />}
      </details>
      {hybridEnabled && hybrid.data?.degraded && <p role="status">搜索服务部分不可用，结果可能不完整</p>}
      {hybridEnabled && hybrid.data && <SufficiencyPanel pkg={hybrid.data} retrievalVersion={retrievalVersion} />}
      {!searched ? (
        <div className="state-view empty-state">输入关键词开始搜索</div>
      ) : (
        <StateView
          loading={loading && hits.length === 0}
          error={hits.length === 0 ? error : undefined}
          onRetry={hybridEnabled ? hybrid.reload : lexical.reload}
          empty={!loading && !error && hits.length === 0}
          emptyMessage="没有匹配的结果"
        >
          <SearchResults hits={hits} />
          {error && hits.length > 0 && <p role="alert">加载失败：{error.message} <button type="button" onClick={hybridEnabled ? hybrid.reload : lexical.reload}>重试</button></p>}
          {hybridEnabled && hybrid.data && hybrid.data.items.length >= 20 && <p role="status">结果最多显示 20 条，可能已截断。</p>}
          {!hybridEnabled && nextCursor && (
            <button type="button" className="load-more" onClick={() => setCursor(nextCursor)} disabled={loading}>
              {loading ? '加载中…' : '加载更多'}
            </button>
          )}
        </StateView>
      )}
      {searched && !loading && !error && hits.length === 0 && <div className="search-empty-actions">
        <button type="button" onClick={() => inputRef.current?.focus()}>修改关键词</button>
        <button type="button" onClick={() => updateFilters({})}>清除筛选</button>
      </div>}
    </section>
  )
}
