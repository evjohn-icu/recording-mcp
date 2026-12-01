package com.recordingmcp.recorder.data.settings

import com.recordingmcp.recorder.data.remote.IngestApi
import java.security.MessageDigest

/** Immutable credentials for one pairing. Queued audio never follows a new pairing. */
class PairingTarget private constructor(
    val id: String,
    val legacyRecordingTarget: String?,
    private val serverUrl: String,
    private val token: String,
) {
    fun apiFor(recordingTarget: String?): IngestApi? =
        if (recordingTarget == id) IngestApi(serverUrl, tokenProvider = { token }) else null

    companion object {
        fun from(serverUrl: String, deviceId: String?, token: String?, generation: String?): PairingTarget? {
            if (serverUrl.isBlank() || deviceId.isNullOrBlank() || token.isNullOrBlank()) return null
            val normalized = serverUrl.trim().trimEnd('/')
            val identity = "$normalized\u0000$deviceId\u0000${generation ?: "legacy"}"
            val id = MessageDigest.getInstance("SHA-256").digest(identity.toByteArray(Charsets.UTF_8))
                .joinToString("") { "%02x".format(it) }
            return PairingTarget(id, if (generation == null) id else null, normalized, token)
        }
    }
}
