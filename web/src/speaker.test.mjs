import test from 'node:test'
import assert from 'node:assert/strict'
import { speakerLabel } from './speaker.ts'

test('diarization labels have readable local numbers without exposing run identifiers', () => {
  assert.equal(speakerLabel('diar:run-a:SPEAKER_00'), '说话人 1')
  assert.equal(speakerLabel('diar:run-b:SPEAKER_01'), '说话人 2')
})

test('unknown speakers remain unknown and provider-native labels are preserved', () => {
  assert.equal(speakerLabel(null), '说话人未知')
  assert.equal(speakerLabel(undefined), '说话人未知')
  assert.equal(speakerLabel(''), '说话人未知')
  assert.equal(speakerLabel('segment-01:speaker-0'), 'segment-01:speaker-0')
})
