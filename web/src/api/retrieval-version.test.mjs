import test from 'node:test'
import assert from 'node:assert/strict'
import {
  availableRetrievalVersions,
  resolveDefaultRetrievalVersion,
  resolveEffectiveFusion,
  resolveRetrievalVersion,
} from './retrieval-version.ts'

test('v3 is only offered when the backend advertises it', () => {
  assert.deepEqual(availableRetrievalVersions(false), ['v1', 'v2'])
  assert.deepEqual(availableRetrievalVersions(true), ['v1', 'v2', 'v3'])
})

test('default stays v1 without a URL parameter and without capabilities', () => {
  assert.equal(resolveDefaultRetrievalVersion(null, null), 'v1')
  assert.equal(resolveDefaultRetrievalVersion(undefined, undefined), 'v1')
  assert.equal(resolveDefaultRetrievalVersion('', ''), 'v1')
})

test('legacy capabilities without default_version keep v1 default', () => {
  assert.equal(resolveDefaultRetrievalVersion(null, undefined), 'v1')
  assert.equal(resolveDefaultRetrievalVersion(null, ''), 'v1')
  assert.equal(resolveDefaultRetrievalVersion(null, 'v1'), 'v1')
})

test('daily default follows the backend default version', () => {
  assert.equal(resolveDefaultRetrievalVersion(null, 'v2'), 'v2')
  assert.equal(resolveDefaultRetrievalVersion(null, 'v3'), 'v3')
})

test('explicit URL version overrides the capabilities default', () => {
  assert.equal(resolveDefaultRetrievalVersion('v1', 'v2'), 'v1')
  assert.equal(resolveDefaultRetrievalVersion('v3', 'v2'), 'v3')
})

test('unknown URL version falls back to the capabilities default', () => {
  assert.equal(resolveDefaultRetrievalVersion('v9', 'v2'), 'v2')
  assert.equal(resolveDefaultRetrievalVersion('V2', 'v2'), 'v2')
})

test('explicit v3 URL literal is preserved even when v3 is not advertised', () => {
  assert.equal(resolveRetrievalVersion('v3'), 'v3')
  assert.equal(availableRetrievalVersions(false).includes('v3'), false)
})

const base = {
  urlFusion: null,
  retrievalVersion: 'v2',
  hybridEnabled: true,
  topicId: undefined,
  dailySearch: true,
  backendDefaultFusion: null,
}

test('daily hybrid v2 without topic sends rrf by default', () => {
  assert.equal(resolveEffectiveFusion(base), 'rrf')
  // Backend contract default_fusion=rrf yields the same result.
  assert.equal(resolveEffectiveFusion({ ...base, backendDefaultFusion: 'rrf' }), 'rrf')
  // A backend advertising raw (or absent daily flags) does not force rrf.
  assert.equal(resolveEffectiveFusion({ ...base, backendDefaultFusion: 'raw' }), 'raw')
  assert.equal(resolveEffectiveFusion({ ...base, dailySearch: false }), 'raw')
})

test('hybrid=0 (lexical only) never sends rrf', () => {
  assert.equal(resolveEffectiveFusion({ ...base, hybridEnabled: false }), 'raw')
  assert.equal(resolveEffectiveFusion({ ...base, hybridEnabled: false, urlFusion: 'rrf' }), 'raw')
})

test('v1 and v3 requests use raw fusion', () => {
  assert.equal(resolveEffectiveFusion({ ...base, retrievalVersion: 'v1' }), 'raw')
  assert.equal(resolveEffectiveFusion({ ...base, retrievalVersion: 'v3' }), 'raw')
  assert.equal(resolveEffectiveFusion({ ...base, retrievalVersion: 'v1', urlFusion: 'rrf' }), 'raw')
  assert.equal(resolveEffectiveFusion({ ...base, retrievalVersion: 'v3', urlFusion: 'rrf' }), 'raw')
})

test('topic-scoped queries use raw fusion', () => {
  assert.equal(resolveEffectiveFusion({ ...base, topicId: 'topic-1' }), 'raw')
  assert.equal(resolveEffectiveFusion({ ...base, topicId: 'topic-1', urlFusion: 'rrf' }), 'raw')
})

test('explicit URL fusion overrides defaults on supported v2 requests', () => {
  assert.equal(resolveEffectiveFusion({ ...base, urlFusion: 'raw' }), 'raw')
  assert.equal(resolveEffectiveFusion({ ...base, urlFusion: 'rrf' }), 'rrf')
  assert.equal(resolveEffectiveFusion({ ...base, urlFusion: 'raw', topicId: 'topic-1' }), 'raw')
})

test('unknown URL fusion values are ignored, not sent', () => {
  assert.equal(resolveEffectiveFusion({ ...base, urlFusion: 'weighted' }), 'rrf')
  assert.equal(resolveEffectiveFusion({ ...base, urlFusion: '' }), 'rrf')
})
