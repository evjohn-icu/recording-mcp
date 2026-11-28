import { request } from './client'

// Consolidations reuse the deterministic brief request: the registration pins
// the exact scope that was confirmed at creation time.
export type ConsolidationRequest = {
  scope: { kind: 'person' | 'topic' | 'conversation' | 'project'; person_ids?: string[]; topic_ids?: string[]; conversation_ids?: string[] }
  started_after?: string; started_before?: string
  max_items?: number; max_evidence?: number; max_bytes?: number
}

export interface ConsolidationSummary {
  text: string
  evidence_entry_ids: string[]
  assertion_state: 'proposed' | string
}

export interface ConsolidationCoverage {
  eligible_turns: number; selected_turns: number; selected_notes: number
  omitted_turns: number; omitted_notes: number; omitted_items: number
}

export interface ConsolidationResult {
  summaries: ConsolidationSummary[]
  coverage: ConsolidationCoverage
  gaps: { kind: string; detail: string }[]
  truncated: boolean
  snapshot_id: string
  model: string
  dropped_invalid?: number
}

export type ConsolidationStatus = 'empty' | 'pending' | 'ready' | 'failed'

export interface ConsolidationView {
  id: string
  request: ConsolidationRequest
  auto_maintain: boolean
  version: number
  status: ConsolidationStatus
  stale?: boolean
  stale_reason?: string
  result?: ConsolidationResult
  model?: string
}

export interface ConsolidationListResponse { consolidations: ConsolidationView[] }

// List is metadata only: the backend never serializes result bodies here.
export function listConsolidations(limit?: number, signal?: AbortSignal): Promise<ConsolidationListResponse> {
  return request<ConsolidationListResponse>(`/api/consolidations${limit ? `?limit=${limit}` : ''}`, { signal })
}

export function createConsolidation(body: { request: ConsolidationRequest; auto_maintain: boolean; consent: boolean }): Promise<ConsolidationView> {
  return request<ConsolidationView>('/api/consolidations', { method: 'POST', body: JSON.stringify(body) })
}

// Single read goes through the snapshot-checked Current path: stale=true means
// the backend has already dropped the old body.
export function getConsolidation(id: string, signal?: AbortSignal): Promise<ConsolidationView> {
  return request<ConsolidationView>(`/api/consolidations/${encodeURIComponent(id)}`, { signal })
}

export function updateConsolidationAutoMaintain(id: string, body: { auto_maintain: boolean; consent: boolean; expected_version: number }): Promise<ConsolidationView> {
  return request<ConsolidationView>(`/api/consolidations/${encodeURIComponent(id)}`, { method: 'PATCH', body: JSON.stringify(body) })
}

export function refreshConsolidation(id: string, body: { request_id: string; consent: true }): Promise<{ job_id: string; status: string }> {
  return request<{ job_id: string; status: string }>(`/api/consolidations/${encodeURIComponent(id)}/refresh`, { method: 'POST', body: JSON.stringify(body) })
}

export function deleteConsolidation(id: string, expectedVersion: number): Promise<void> {
  return request<void>(`/api/consolidations/${encodeURIComponent(id)}?expected_version=${expectedVersion}`, { method: 'DELETE' })
}
