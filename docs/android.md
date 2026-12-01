# Android 录音端（apps/android）

Kotlin + Compose + Room + WorkManager 实现的采集端：16 kHz / mono / PCM S16LE 分块录音（默认 30 s，可配 15–60 s），每块落盘持久化后经 ingest-v1 协议上传 Cloudflare，`durable ACK`（HTTP 200 且 `durable:true`）之前绝不删除本地音频。

## 构建前提

- JDK 17+（本机 OpenJDK 26 + Gradle 9.8.1 + AGP 9.4.0 实测可用，无需降级）。
- Android SDK（本仓库开发机安装方式）：

```sh
# commandline tools → $HOME/Android/Sdk/cmdline-tools/latest
# developer.android.com/studio 当前构建号为准（本轮使用 11076708）
yes | sdkmanager --licenses
sdkmanager "platform-tools" "platforms;android-36" "platforms;android-37.0" "build-tools;36.0.0"
# apps/android/local.properties 写入 sdk.dir（已 gitignore）
```

- Gradle wrapper 已随仓库提交（`gradle-9.8.1`），无需本地安装 Gradle。

## 构建与测试

```sh
cd apps/android
ANDROID_HOME=$HOME/Android/Sdk ./gradlew :app:testDebugUnitTest
ANDROID_HOME=$HOME/Android/Sdk ./gradlew :app:assembleDebug       # 产物 app/build/outputs/apk/debug/app-debug.apk
```

早期构建曾通过 57 个 JVM 单测；本次配对目标隔离修复已通过 65 个 JVM 单测与 `:app:assembleDebug`。这些检查不表示 Android 真机录音、网络切换或扫码矩阵已验证，命令和边界见[验证记录](implementation-validation.md)。

## 版本与已知偏差（相对计划）

| 项 | 计划 | 实际 | 原因 |
| --- | --- | --- | --- |
| Kotlin 插件 | `org.jetbrains.kotlin.android` 2.3.0 | 移除（AGP 9 内置 Kotlin） | AGP 9.0+ 再应用该插件会硬报错；compose/serialization 插件照常叠加 |
| KSP | 2.3.0 | 2.3.4 | AGP 9 内置 Kotlin 要求 KSP ≥ 2.3.4 |
| compileSdk | 36 | 37（targetSdk 仍 36，minSdk 26） | Compose BOM 2026.09.00 → ui 1.12.1 要求 compileSdk ≥ 37 |
| Room | 2.8.5 | 2.8.5 | 无需回退 |

## 组件地图

```
app/src/main/java/com/recordingmcp/recorder/
├── RecorderApp.kt            # Application：通知渠道 recording
├── audio/AudioCapture.kt     # AudioRecord MIC 16k mono PCM16，3200 B/读（100 ms）
├── audio/PcmChunkWriter.kt   # chunk-%05d.pcm.part → 边写边算 SHA-256 → fsync → 原子 rename；
│                             #   满 chunkSeconds 滚动；尾块 <1 s 丢弃
├── service/RecordingService.kt  # 前台服务（foregroundServiceType="microphone"），
│                             #   通知显示时长 + 停止 action；START_NOT_STICKY；仅前台启动
├── data/db/                  # Room：recordings / chunks；ChunkState、RecordingState 枚举
├── data/remote/IngestApi.kt  # OkHttp + kotlinx.serialization；X-Ingest-Version + X-Chunk-Meta
├── data/settings/SettingsStore.kt  # serverUrl/deviceId/deviceToken/chunkSeconds/wifiOnly/deleteAfterAck
├── sync/UploadScheduler.kt   # 唯一 work 名 upload-<rid>-<seq>；EXPONENTIAL 30s；KEEP
├── sync/UploadWorker.kt      # 200 → CLOUD_PERSISTED；validation_failed/conflict_checksum/
│                             #   conflict_payload → FAILED_PERMANENT；网络/5xx → retry
├── sync/FinishWorkflow.kt    # finish 决策（纯 JVM 可测）：显式零块本地成功零网络；manifest 不完整不 POST；
│                             #   总量重算自提交块；持久化汇总不符先 GET 确认；真实冲突永久失败
├── sync/FinishWorker.kt      # 调 FinishWorkflow：durable → COMPLETE；sequence_gap → 按 missing_sequences 补传后重试
├── sync/ReconcileWorker.kt   # 周期 15 min：孤儿 .part 清理、断点重排、DELETE_PENDING、
│                             #   轮询 getRecording 回写 syncedAt/transcriptionState；零块 COMPLETE 跳过
└── ui/                       # 录音 / 历史 / 设置 三页；DisplayState 七态映射
```

## 状态机

- chunk：`WRITING → PERSISTED → UPLOAD_PENDING → UPLOADING → CLOUD_PERSISTED`（或 `FAILED_RETRYABLE` / `FAILED_PERMANENT`）。
- recording：`RECORDING → COMPLETE`（导出/删除路径 `DELETE_PENDING → DELETED`）。
- 展示层 DisplayState：`LOCAL_ONLY → UPLOADING → CLOUD_PERSISTED → SYNCED/TRANSCRIPTION_PENDING/IN_MEMORY`，`PARTIAL_FAILURE` 优先；**CLOUD_PERSISTED 绝不显示为已进入记忆库**（有单测锁定该语义）。

## finish 语义（零块与总量重算）

- 停止/崩溃收尾只把「已提交分块」汇总进 finish 口径：`StopSummary.committedSamples`（捕获总量 `totalSamples` 另存，不含进 finish）。
- 零提交块（<1 s 会话）本地记 `(0 块, 0 采样, 0 ms)` 且不入队 finish；`FinishWorkflow` 对显式零块 COMPLETE 本地成功、零网络请求（兼容旧版本排队任务）；Reconcile 对其不再 GET/重排。
- finish 只在 seq `0..total-1` 连续且全部 `CLOUD_PERSISTED` 后 POST，总量 = 提交块之和（wire 契约不变，ingest-v1 三字段 minimum ≥ 1）。
- 旧版本把丢弃尾块计入的持久化汇总：先 GET 确认——云端已按该汇总 complete → 成功且不重发；否则按重算总量 POST，真实 `conflict_payload` 仍为永久失败。

## 配对与凭据

1. 管理员在服务端 `POST /v1/admin/pairing-codes` 签发 32 位 base32 配对码（TTL 默认 15 min，一次性）。
2. Web `/settings#pairing` 输入采集服务 HTTPS origin（不是本地 Web 地址）和裸码/签发 JSON，本地生成二维码；管理 token 仍只在终端使用。二维码包装仅含 `kind`、`v`、`server`、`code`，不属于 ingest-v1 报文；共享合成边缘案例见 `fixtures/pairing/qr-v1.json`。
3. 未配对 App 可扫码或手填。扫码只预填服务地址和一次性码，显示“尚未连接”的确认卡；用户点击“配对”才向当前草稿地址发 `POST /v1/devices/pair`。取消、拒绝相机或无效二维码保留手填草稿；不会自动消费或重试一次性码。到期与已消费由服务端判断。
4. 配对成功后一次 SharedPreferences 更新保存地址、设备 ID、token 与新配对代次；已配对地址只读。先“撤销本地凭据”才能换地址，云端设备仍须管理面另行撤销。失败不保存候选地址，输入保留供处理。APK 内不含 ASR key、管理 token 或 R2 凭据。

手填保留完整配对码草稿，不截断粘贴内容。提交前与扫码复用完整 32 位 base32 校验，只规范化首尾空白与字母大小写；超长、短码或内部非法字符会禁用“配对”并提示修正。

Room schema v2 在录音行持久化配对目标身份，所有分块、finish、GET/DELETE 对账都沿用所属录音的身份。
重新配对后，旧目标与未知目标的历史录音暂停上传及云端操作，不会自动迁入新服务器；文件保留，可导出。
未配对时创建的录音也不自动归入未来配对。已开始的网络操作固定使用原地址和 token，后续配对变化不会替换其凭据。
v1→v2 迁移只在升级时仍保留完整旧配对、且未产生新代次时为旧行绑定该目标；否则保留未知归属并暂停。

## 权限与隐私

显式声明 `RECORD_AUDIO`、`CAMERA`、`POST_NOTIFICATIONS`、`INTERNET`、`FOREGROUND_SERVICE`、`FOREGROUND_SERVICE_MICROPHONE`；相机 feature 为可选，仅点击扫码时由扫描 Activity 请求相机权限，无相机仍可手填。未新增存储权限或放开全局明文网络。录音文件存于 app 私有目录，导出走 FileProvider/SAF；删除 = 本地清除 + 云端 `DELETE /v1/recordings/{id}`（离线置 `DELETE_PENDING` 由 Reconcile 重试）。

## 已知限制（如实声明）

- **真机场景未验证**（Scenario G 与本轮扫码矩阵均为 NOT_RUN）：历史未发现设备；本轮默认与隔离端口的 adb 探测均超时，未取得可运行设备证据。JVM 单测与 APK 构建不证明相机授权、取景或实际扫码成功；本轮构建结果见 [易用性执行记录](product-usability-verification.md)。
- 不做开机自启 / 隐藏录音：Android 15+ 平台限制后台启动麦克风前台服务，服务仅由用户前台点击启动。
- 上传依赖 WorkManager 网络约束（`CONNECTED` / `wifiOnly` 时 `UNMETERED`），锁屏/断网由已持久化分块 + 恢复协调兜底。
- Room schema 已导出（`app/schemas/.../1.json`），后续迁移必须保持兼容。

## Scenario G 手工步骤（真机，未执行）

1. `adb install -r app/build/outputs/apk/debug/app-debug.apk`；授予 `RECORD_AUDIO`、通知权限。
2. 设置页填 ingest 服务地址 + 配对码，配对成功。
3. 录音 ≥ 2 min → `adb shell dumpsys activity services RecordingService` 观察前台服务与通知。
4. `adb shell cmd jobscheduler run -f com.recordingmcp.recorder 999`（或直接锁屏等待）触发上传；服务端 `GET /v1/recordings/{id}` 确认 chunk 与 finish。
5. 断网（飞行模式）录音 → 恢复网络 → 观察 Reconcile/UploadWorker 补传；服务端核对 `total_chunks` 无缺口。
6. 杀进程（`adb shell am force-stop`）→ 重开 App → 录音列表状态完整（Room 已持久化分块不丢失）。

扫码配对实机矩阵（均须合成一次性码，当前 NOT_RUN）：首次相机授权、拒绝后手填、取消扫描、无效码、扫码后未确认时零配对请求、确认成功与重开持久状态、已消费/过期/断网错误且不保存候选地址。至少一台带相机设备完成真实取景和屏幕二维码识别后才可记录通过。
