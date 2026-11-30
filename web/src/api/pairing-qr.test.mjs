import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createPairingQR } from './pairing-qr.ts'

const fixture = JSON.parse(readFileSync(new URL('../../../fixtures/pairing/qr-v1.json', import.meta.url), 'utf8'))

for (const entry of fixture.encode_cases) {
  test(`pairing QR encode: ${entry.name}`, () => {
    if (entry.error) {
      assert.throws(() => createPairingQR(entry.server_url, entry.pairing_input), (error) => {
        assert.ok(error instanceof Error)
        assert.match(error.message, /[\u4e00-\u9fff]/)
        assert.ok(!error.message.includes('ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'))
        assert.ok(!error.message.includes(entry.pairing_input), 'error must not echo invalid pairing input')
        assert.ok(!error.message.includes(entry.server_url), 'error must not echo server input')
        return true
      })
      return
    }
    const result = createPairingQR(entry.server_url, entry.pairing_input)
    assert.deepEqual(JSON.parse(result.payload), entry.expected_payload)
    assert.equal(result.payload, JSON.stringify(entry.expected_payload))
    assert.equal(result.expiresAt, entry.expected_expires_at)
    assert.ok(Buffer.byteLength(result.payload, 'utf8') <= 512)
    assert.deepEqual(Object.keys(JSON.parse(result.payload)), ['kind', 'v', 'server', 'code'])
  })
}
