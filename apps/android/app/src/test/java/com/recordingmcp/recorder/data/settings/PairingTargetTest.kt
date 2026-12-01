package com.recordingmcp.recorder.data.settings

import kotlinx.coroutines.runBlocking
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import org.junit.Assert.*
import org.junit.Test

class PairingTargetTest {
    @Test
    fun `only an intact pre-upgrade pairing can adopt legacy rows`() {
        fun decode(url: String, device: String?, token: String?, generation: String?) =
            PairingTarget.from(url, device, token, generation)
        val original = decode("https://old.example", "dev_a", "a", null)!!
        assertEquals(original.id, original.legacyRecordingTarget)
        assertEquals(original.id, decode("https://old.example", "dev_a", "a", null)!!.id)
        assertNotEquals(original.id, decode("https://new.example", "dev_a", "a", null)!!.id)
        assertNotEquals(original.id, decode("https://old.example", "dev_b", "b", null)!!.id)
        assertNull(decode("https://old.example", null, "a", null))
        assertNull(decode("https://old.example", "dev_a", null, null))
        val replacement = decode("https://old.example", "dev_a", "b", "generation-b")!!
        assertNull(replacement.legacyRecordingTarget)
        assertNull(replacement.apiFor(original.id))
        assertNull(replacement.apiFor(null))
        assertNotNull(replacement.apiFor(replacement.id))
    }

    @Test
    fun `work admitted before re-pairing keeps the original endpoint and bearer`() {
        MockWebServer().use { old ->
            MockWebServer().use { next ->
                val target = PairingTarget.from(old.url("/").toString(), "dev_a", "old-token", "a")!!
                val inFlight = target.apiFor(target.id)!!
                val replacement = PairingTarget.from(next.url("/").toString(), "dev_b", "new-token", "b")!!
                assertNull(replacement.apiFor(target.id))
                old.enqueue(MockResponse().setBody("""{"recording_id":"r","state":"deleted","created_at":"2026-01-01T00:00:00Z"}"""))
                runBlocking { inFlight.deleteRecording("r") }
                assertEquals("Bearer old-token", old.takeRequest().getHeader("Authorization"))
                assertEquals(0, next.requestCount)
            }
        }
    }
}
