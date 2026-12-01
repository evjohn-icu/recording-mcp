package com.recordingmcp.recorder.ui

import android.content.pm.PackageManager
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Slider
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import com.google.zxing.client.android.Intents
import com.journeyapps.barcodescanner.ScanContract
import com.journeyapps.barcodescanner.ScanOptions
import com.recordingmcp.recorder.Graph
import com.recordingmcp.recorder.data.remote.IngestApi
import com.recordingmcp.recorder.data.remote.normalizePairingCode
import com.recordingmcp.recorder.data.remote.pairingErrorMessage
import com.recordingmcp.recorder.data.remote.parsePairingQr
import com.recordingmcp.recorder.data.settings.SettingsStore
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/** 设置页：服务地址、配对/撤销凭据、块时长、仅 Wi-Fi、删除已上传音频、隐私说明。 */
@Composable
fun SettingsScreen(graph: Graph) {
    val scope = rememberCoroutineScope()
    val settings = remember { graph.settings }

    val serverUrl by settings.serverUrlFlow.collectAsState(initial = settings.serverUrl())
    val deviceId by settings.deviceIdFlow.collectAsState(initial = settings.deviceId())
    val pairing by settings.pairingInProgress.collectAsState()
    val chunkSeconds by settings.chunkSecondsFlow.collectAsState(initial = SettingsStore.DEFAULT_CHUNK_SECONDS)
    val wifiOnly by settings.wifiOnlyFlow.collectAsState(initial = false)
    val deleteAfterAck by settings.deleteAfterAckFlow.collectAsState(initial = false)

    var serverInput by remember(serverUrl) { mutableStateOf(serverUrl) }
    var pairingCodeInput by remember { mutableStateOf("") }
    var deviceNameInput by remember { mutableStateOf(android.os.Build.MODEL ?: "Pixel 8") }
    var message by remember { mutableStateOf<String?>(null) }
    var scanned by remember { mutableStateOf(false) }
    var advanced by remember { mutableStateOf(false) }
    val normalizedCode = normalizePairingCode(pairingCodeInput)

    Column(
        Modifier
            .fillMaxSize()
            .verticalScroll(rememberScrollState())
            .padding(16.dp),
        verticalArrangement = Arrangement.spacedBy(14.dp),
    ) {
        // ---- 服务地址 ----
        Card(Modifier.fillMaxWidth()) {
            Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text("服务地址", style = MaterialTheme.typography.titleSmall)
                OutlinedTextField(
                    value = if (deviceId == null) serverInput else serverUrl,
                    onValueChange = {
                        serverInput = it
                        scanned = false
                        message = null
                    },
                    readOnly = deviceId != null,
                    enabled = !pairing,
                    label = { Text("ingest 服务 URL") },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth(),
                )
                if (deviceId == null && !scanned) {
                    Button(enabled = !pairing, onClick = {
                        settings.setServerUrl(serverInput)
                        message = "服务地址已保存"
                    }) { Text("保存") }
                } else if (deviceId != null) {
                    Text("更换服务地址前，请先撤销本地凭据。")
                }
            }
        }

        // ---- 配对 ----
        Card(Modifier.fillMaxWidth()) {
            Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text("设备配对", style = MaterialTheme.typography.titleSmall)
                Text("每次配对只上传属于该配对的录音。撤销或重新配对后，旧录音的上传、完成确认和云端操作暂停；旧文件仍可导出，不会自动发往新目标。", style = MaterialTheme.typography.bodySmall)
                if (deviceId != null) {
                    Text("已配对：$deviceId", style = MaterialTheme.typography.bodySmall)
                    OutlinedButton(onClick = {
                        settings.clearDeviceCredentials()
                        message = "已撤销本地凭据（云端设备仍需管理面 revoke）"
                    }) { Text("撤销本地凭据") }
                } else {
                    val context = LocalContext.current
                    val hasCamera = remember(context) {
                        context.packageManager.hasSystemFeature(PackageManager.FEATURE_CAMERA_ANY)
                    }
                    val launcher = rememberLauncherForActivityResult(ScanContract()) { result ->
                        val content = result.contents
                        if (content == null) {
                            val denied = result.originalIntent?.getBooleanExtra(Intents.Scan.MISSING_CAMERA_PERMISSION, false) == true
                            message = if (denied) "未授予相机权限，可手动输入配对码。" else "已取消扫码，可继续手动配对。"
                        } else {
                            try {
                                val qr = parsePairingQr(content)
                                serverInput = qr.serverUrl
                                pairingCodeInput = qr.pairingCode
                                scanned = true
                                message = null
                            } catch (error: IllegalArgumentException) {
                                message = "无效的配对二维码，请重新扫码或手动输入。"
                            }
                        }
                    }
                    OutlinedButton(enabled = hasCamera && !pairing, onClick = {
                        launcher.launch(ScanOptions()
                            .setDesiredBarcodeFormats(ScanOptions.QR_CODE)
                            .setPrompt("扫描设置页的设备配对二维码")
                            .setBeepEnabled(false)
                            .setBarcodeImageEnabled(false))
                    }) { Text("扫码配对") }
                    if (!hasCamera) Text("设备没有可用相机，请手动输入服务地址和配对码。")
                    OutlinedTextField(
                        value = pairingCodeInput,
                        onValueChange = {
                            pairingCodeInput = it
                            scanned = false
                            message = null
                        },
                        visualTransformation = PasswordVisualTransformation(),
                        enabled = !pairing,
                        label = { Text("配对码（32 位 base32）") },
                        isError = pairingCodeInput.isNotBlank() && normalizedCode == null,
                        supportingText = { if (pairingCodeInput.isNotBlank() && normalizedCode == null) Text("配对码必须为完整的 32 位字母或数字 2 至 7") },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    OutlinedTextField(
                        value = deviceNameInput,
                        onValueChange = { deviceNameInput = it.take(128) },
                        enabled = !pairing,
                        label = { Text("设备名称") },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth(),
                    )
                    if (scanned) {
                        Card(Modifier.fillMaxWidth()) {
                            Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(4.dp)) {
                                Text("确认配对信息 · 尚未连接", style = MaterialTheme.typography.titleSmall)
                                Text("目标服务器：$serverInput")
                                Text("设备名称：${deviceNameInput.ifBlank { "未填写" }}")
                                Text("配对码：•••• ${pairingCodeInput.takeLast(4)}")
                            }
                        }
                    }
                    Button(enabled = !pairing && serverInput.isNotBlank() && normalizedCode != null, onClick = {
                        val candidateServer = serverInput.trim()
                        val code = normalizePairingCode(pairingCodeInput) ?: return@Button
                        val name = deviceNameInput.ifBlank { null }
                        scope.launch {
                            if (!settings.beginPairing()) return@launch
                            message = null
                            try {
                                val id = withContext(Dispatchers.IO) {
                                    val response = IngestApi(candidateServer).pair(code, name)
                                    settings.setPairedDevice(candidateServer, response.deviceId, response.deviceToken)
                                    response.deviceId
                                }
                                pairingCodeInput = ""
                                scanned = false
                                message = "配对成功：$id"
                            } catch (error: CancellationException) {
                                throw error
                            } catch (error: Exception) {
                                message = pairingErrorMessage(error)
                            } finally {
                                settings.endPairing()
                            }
                        }
                    }) { Text(if (pairing) "正在配对…" else "配对") }
                }
                message?.let { Text(it, style = MaterialTheme.typography.bodySmall) }
            }
        }

        // ---- 上传偏好 ----
        Card(Modifier.fillMaxWidth()) {
            Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(8.dp)) {
                Text("上传偏好", style = MaterialTheme.typography.titleSmall)
                ToggleRow("仅 Wi-Fi 上传", wifiOnly) { settings.setWifiOnly(it) }
                ToggleRow("云端确认后删除本地音频", deleteAfterAck) { settings.setDeleteAfterAck(it) }
                OutlinedButton(
                    onClick = { advanced = !advanced },
                    modifier = Modifier.semantics { stateDescription = if (advanced) "已展开" else "已收起" },
                ) { Text("高级设置") }
                if (advanced) {
                    Text("分块时长：${chunkSeconds}s（15–60s）", style = MaterialTheme.typography.bodyMedium)
                    Slider(
                        value = chunkSeconds.toFloat(),
                        onValueChange = { settings.setChunkSeconds(it.toInt()) },
                        valueRange = 15f..60f,
                        steps = 8,
                    )
                }
            }
        }

        // ---- 隐私说明 ----
        Card(Modifier.fillMaxWidth()) {
            Column(Modifier.padding(12.dp), verticalArrangement = Arrangement.spacedBy(6.dp)) {
                Text("存储与隐私", style = MaterialTheme.typography.titleSmall)
                Text(
                    "录音仅保存在应用私有目录并经你配置的服务上传；APK 内不含 ASR 密钥或云端管理凭据，" +
                        "只有你配对得到的设备 token。删除录音会尽力删除本地文件与云端对象，" +
                        "但已派生的记忆数据不会被回溯删除。设备 token 以 SHA-256 存于服务端。",
                    style = MaterialTheme.typography.bodySmall,
                )
            }
        }
    }
}

@Composable
private fun ToggleRow(label: String, checked: Boolean, onChange: (Boolean) -> Unit) {
    Row(
        Modifier.fillMaxWidth(),
        horizontalArrangement = Arrangement.SpaceBetween,
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Text(label, style = MaterialTheme.typography.bodyMedium)
        Switch(checked = checked, onCheckedChange = onChange)
    }
}
