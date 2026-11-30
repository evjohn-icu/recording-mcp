import test from 'node:test'
import assert from 'node:assert/strict'
import { processingMessage } from './setup.ts'

function snapshot(phases = [], stage = '', asr = '', jobs = []) {
  return { phases, current_stage: stage, status: { asr_state: asr }, jobs, workers: [], worker_alive: false, generator_enabled: false, asr_provider: 'off', asr_available: false }
}

test('processing status prioritizes failures and active work over completed transcription', () => {
  assert.equal(processingMessage(snapshot([{ name: 'index', state: 'failed' }], 'completed', 'done')), '处理失败，可重试')
  assert.equal(processingMessage(snapshot([], 'completed', 'done')), '处理完成')
  assert.equal(processingMessage(snapshot([{ name: 'asr', state: 'running' }], 'asr', 'partial')), '正在转写')
  assert.equal(processingMessage(snapshot([{ name: 'index', state: 'running' }], 'index', 'done')), '后台处理中')
  assert.equal(processingMessage(snapshot([{ name: 'index', state: 'pending' }], '', 'partial')), '转写部分完成，等待后续处理')
  assert.equal(processingMessage(snapshot([{ name: 'index', state: 'pending' }], '', 'done')), '转写完成')
  assert.equal(processingMessage(snapshot([{ name: 'asr', state: 'pending' }])), '等待后台处理')
  assert.equal(processingMessage(snapshot([], '', '', [{ status: 'retry_wait' }])), '等待后台处理')
  assert.equal(processingMessage(snapshot()), '等待处理状态')
})
