package com.recordingmcp.recorder.data.remote

import kotlinx.serialization.DeserializationStrategy
import kotlinx.serialization.descriptors.buildClassSerialDescriptor
import kotlinx.serialization.descriptors.element
import kotlinx.serialization.encoding.CompositeDecoder
import kotlinx.serialization.encoding.Decoder
import kotlinx.serialization.encoding.decodeStructure
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonPrimitive
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull
import java.io.IOException

data class PairingQr(val serverUrl: String, val pairingCode: String)

private fun invalidQr(): Nothing = throw IllegalArgumentException("配对二维码无效，请重新扫描")

private val originPattern = Regex(
    """https://(?:\[[^\[\]/@?#\\]+\]|[^:/@?#\\\[\]]+)(?::[0-9]+)?/?""",
    RegexOption.IGNORE_CASE,
)
private val codePattern = Regex("[A-Za-z2-7]{32}")

internal fun normalizePairingCode(value: String): String? {
    val trimmed = value.trim()
    return if (codePattern.matches(trimmed)) trimmed.uppercase() else null
}

private fun pairingOrigin(server: String): String {
    // Check the original authority before OkHttp normalizes separators and dot segments.
    if (server.any { it.isWhitespace() || it.isISOControl() } || !originPattern.matches(server)) invalidQr()
    val url = server.toHttpUrlOrNull() ?: invalidQr()
    val origin = url.toString().removeSuffix("/")
    if (origin.length > 256) invalidQr()
    return origin
}

// Decode fields as they arrive so a second occurrence cannot overwrite a checked value.
private object PairingQrDecoder : DeserializationStrategy<PairingQr> {
    override val descriptor = buildClassSerialDescriptor("PairingQr") {
        element<String>("kind")
        element<Int>("v")
        element<String>("server")
        element<String>("code")
    }

    override fun deserialize(decoder: Decoder): PairingQr = decoder.decodeStructure(descriptor) {
        var hasKind = false
        var hasVersion = false
        var server: String? = null
        var code: String? = null
        while (true) {
            when (val field = decodeElementIndex(descriptor)) {
                0 -> {
                    if (hasKind || decodeStringElement(descriptor, field) != "recordingmcp.pair") invalidQr()
                    hasKind = true
                }
                1 -> {
                    val version = decodeSerializableElement(descriptor, field, JsonPrimitive.serializer())
                    if (hasVersion || version.isString || version.content != "1") invalidQr()
                    hasVersion = true
                }
                2 -> {
                    if (server != null) invalidQr()
                    server = pairingOrigin(decodeStringElement(descriptor, field))
                }
                3 -> {
                    if (code != null) invalidQr()
                    code = normalizePairingCode(decodeStringElement(descriptor, field)) ?: invalidQr()
                }
                CompositeDecoder.DECODE_DONE -> break
                else -> invalidQr()
            }
        }
        if (!hasKind || !hasVersion) invalidQr()
        PairingQr(server ?: invalidQr(), code ?: invalidQr())
    }
}

fun parsePairingQr(content: String): PairingQr {
    if (content.length > 512 || content.toByteArray(Charsets.UTF_8).size > 512) invalidQr()
    return try {
        Json.decodeFromString(PairingQrDecoder, content)
    } catch (_: IllegalArgumentException) {
        // The JSON decoder can include the original input in its exception message.
        invalidQr()
    }
}

fun pairingErrorMessage(error: Throwable): String {
    if (error is IOException) return "无法连接采集服务，请检查网络和地址"
    return when ((error as? ApiError)?.code) {
        "pairing_code_invalid" -> "配对码无效或已使用，请重新签发"
        "pairing_code_expired" -> "配对码已过期"
        "rate_limited" -> "请求过于频繁，请稍后再试"
        "validation_failed" -> "请核对服务地址和配对码"
        else -> "配对失败，请检查配对设置后再试"
    }
}
