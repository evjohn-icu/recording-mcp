export type BriefScopeSeed = {
  kind: 'conversation' | 'topic'
  conversationIds: string[]
  topicIds: string[]
  explicit: boolean
  error?: string
}

const scopeError = '简报范围链接无效，请重新选择'
const idKeys = ['conversation_id', 'topic_id', 'person_id', 'project_id']

function normalizedIds(ids: readonly string[]): string[] | null {
  const unique = new Set(ids.map((id) => id.trim()))
  if (!unique.size || unique.has('')) return null
  return [...unique]
}

export function briefScopeSeedFromParams(params: URLSearchParams): BriefScopeSeed {
  const scopes = params.getAll('scope')
  const explicit = scopes.length > 0 || idKeys.some((key) => params.has(key))
  const empty: BriefScopeSeed = { kind: 'conversation', conversationIds: [], topicIds: [], explicit }
  if (!explicit) return empty

  const kind = scopes[0]
  if (scopes.length !== 1 || (kind !== 'conversation' && kind !== 'topic')) {
    return { ...empty, error: scopeError }
  }
  const key = `${kind}_id`
  const ids = normalizedIds(params.getAll(key))
  if (!ids || idKeys.some((other) => other !== key && params.has(other))) {
    return { ...empty, kind, error: scopeError }
  }
  return { kind, explicit, conversationIds: kind === 'conversation' ? ids : [], topicIds: kind === 'topic' ? ids : [] }
}

export function briefScopeLink(kind: BriefScopeSeed['kind'], ids: readonly string[]): string {
  const uniqueIds = normalizedIds(ids)
  if (!uniqueIds) throw new Error(scopeError)
  const params = new URLSearchParams({ scope: kind })
  for (const id of uniqueIds) params.append(`${kind}_id`, id)
  return `/brief?${params}`
}
