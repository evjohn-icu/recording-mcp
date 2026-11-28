import type { RetrievalVersion } from './types'

// The picker offers v3 when the backend advertises it. URL versions are
// normalized independently so an explicit v3 request reaches the backend.
const BASE_VERSIONS: readonly RetrievalVersion[] = ['v1', 'v2']

// The same search-resolution rules the search page uses live here so tests and
// the page share one implementation:
// - Without an explicit `retrieval_version` URL parameter, the backend's
//   advertised default wins (legacy deployments that omit the field stay v1).
// - An explicit URL version always wins and v3 is never silently downgraded.
export function resolveDefaultRetrievalVersion(
  requested: string | null | undefined,
  capabilitiesDefault: string | null | undefined,
): RetrievalVersion {
  if (requested === 'v1' || requested === 'v2' || requested === 'v3') {
    return requested
  }
  if (capabilitiesDefault === 'v2' || capabilitiesDefault === 'v3') {
    return capabilitiesDefault
  }
  return 'v1'
}

export type FusionMode = 'raw' | 'rrf'

// Effective fusion for the request being sent:
// - An explicit URL fusion=raw opts out of RRF; only 'raw'/'rrf' are honored.
// - daily v2 hybrid requests without a topic filter send rrf.
// - v1/v3 or topic-scoped requests send raw (the backend rejects rrf there).
export function resolveEffectiveFusion(options: {
  urlFusion: string | null | undefined
  retrievalVersion: RetrievalVersion
  hybridEnabled: boolean
  topicId: string | undefined
  dailySearch: boolean
  backendDefaultFusion: string | null | undefined
}): FusionMode {
  const version = options.retrievalVersion
  const dailyFusion = options.backendDefaultFusion === 'rrf' || options.backendDefaultFusion === 'raw'
    ? options.backendDefaultFusion
    : options.dailySearch ? 'rrf' : 'raw'
  if (!options.hybridEnabled) return 'raw'
  if (version !== 'v2') return 'raw'
  if (options.topicId) return 'raw'
  if (options.urlFusion === 'raw' || options.urlFusion === 'rrf') return options.urlFusion
  return dailyFusion
}

export function availableRetrievalVersions(v3Available: boolean): RetrievalVersion[] {
  return v3Available ? [...BASE_VERSIONS, 'v3'] : [...BASE_VERSIONS]
}

export function resolveRetrievalVersion(requested: string | null | undefined): RetrievalVersion {
  if (requested === 'v1' || requested === 'v2' || requested === 'v3') {
    return requested
  }
  return 'v1'
}
