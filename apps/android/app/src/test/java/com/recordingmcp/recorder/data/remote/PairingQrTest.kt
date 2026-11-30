package com.recordingmcp.recorder.data.remote

import kotlinx.serialization.json.Json
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Test
import java.io.IOException
import java.nio.file.Files
import java.nio.file.Path

class PairingQrTest {
    private fun fixture(): String {
        var dir = Path.of(System.getProperty("user.dir")).toAbsolutePath()
        repeat(8) {
            val candidate = dir.resolve("fixtures/pairing/qr-v1.json")
            if (Files.exists(candidate)) return Files.readString(candidate)
            dir = dir.parent ?: dir
        }
        error("fixtures/pairing/qr-v1.json not found")
    }

    @Test
    fun `shared encoder successes decode without metadata`() {
        val root = Json.parseToJsonElement(fixture()).jsonObject
        for (row in root.getValue("encode_cases").jsonArray) {
            val entry = row.jsonObject
            val payload = entry["expected_payload"]?.jsonObject ?: continue
            val decoded = parsePairingQr(payload.toString())
            assertEquals(entry.getValue("name").jsonPrimitive.content, payload.getValue("server").jsonPrimitive.content, decoded.serverUrl)
            assertEquals(payload.getValue("code").jsonPrimitive.content, decoded.pairingCode)
        }
    }

    @Test
    fun `shared decoder accepts only the QR wrapper contract`() {
        val root = Json.parseToJsonElement(fixture()).jsonObject
        for (row in root.getValue("decode_cases").jsonArray) {
            val entry = row.jsonObject
            val name = entry.getValue("name").jsonPrimitive.content
            val payload = entry.getValue("payload").jsonPrimitive.content
            if (entry["error"]?.jsonPrimitive?.content == "true") {
                val error = runCatching { parsePairingQr(payload) }.exceptionOrNull()
                assertNotNull(name, error)
                assertFalse(name, error!!.message.orEmpty().contains("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"))
                assertFalse(name, error.message.orEmpty().contains(payload))
            } else {
                val decoded = parsePairingQr(payload)
                assertEquals(name, entry.getValue("expected_server").jsonPrimitive.content, decoded.serverUrl)
                assertEquals(name, entry.getValue("expected_code").jsonPrimitive.content, decoded.pairingCode)
            }
        }
    }

    @Test
    fun `manual pairing code validates whole draft without truncating`() {
        val code = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
        assertEquals(code, normalizePairingCode("  ${code.lowercase()}  "))
        for (invalid in listOf(code + "A", "A" + code, code.dropLast(1), "0".repeat(32), code.take(10) + " " + code.drop(10))) {
            assertEquals("invalid draft must not become a usable code", null, normalizePairingCode(invalid))
        }
    }

    @Test
    fun `pair failures expose safe Chinese actions`() {
        val messages = mapOf(
            "pairing_code_invalid" to "配对码无效或已使用，请重新签发",
            "pairing_code_expired" to "配对码已过期",
            "rate_limited" to "请求过于频繁，请稍后再试",
            "validation_failed" to "请核对服务地址和配对码",
        )
        for ((code, expected) in messages) {
            assertEquals(expected, pairingErrorMessage(ApiError(400, code, "sensitive raw body")))
        }
        assertEquals("无法连接采集服务，请检查网络和地址", pairingErrorMessage(IOException("sensitive address")))
        assertFalse(pairingErrorMessage(IllegalStateException("sensitive raw body")).contains("sensitive"))
        assertFalse(pairingErrorMessage(ApiError(500, "unknown", "sensitive raw body")).contains("sensitive"))
    }
}
