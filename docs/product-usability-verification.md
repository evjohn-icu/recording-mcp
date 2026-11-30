# 易用性改造执行记录

本轮按批准计划依次实施；仅使用合成夹具和临时目录，不访问已有 `data/` 或私人录音。六项改造均已实现并完成可执行的验收；Android 真实相机矩阵按计划保留 NOT_RUN。

## 第 1 步：录音首页与世界线入口

- 新增 `scripts/usability-browser.py` 首页行为检查。旧根路由失败：实际 URL 停留在 `/?started_after=2026-01-01`，期望 `/recordings?started_after=2026-01-01`。最初 mock 误拦截开发模块，修正为仅处理 `/api/` 路径后临时恢复旧根路由，再次观察到同一行为失败。
- 实现根地址保留查询串跳转、录音搜索表单、筛选空态和 `/worldline` 路由。
- `cd web && npm run build`：通过；本轮构建产物由 Vite preview 在 `127.0.0.1:5178` 提供。
- `BASE_URL=http://127.0.0.1:5178 BROWSER_ARTIFACT_DIR=/tmp/recording-usability-step1-built python3.14 scripts/usability-browser.py --only homepage`：通过。
- 同环境 `python3.14 scripts/worldline-synthetic-browser.py`：23/23 通过，含 390px 无页面溢出。
- 同环境 `python3.14 scripts/decision-trail-browser.py`：14/14 通过，无 page errors。
- 曾仅凭首页检查提前标记本步完成；补齐上述两条迁移流程后才恢复第 2 步实施。

## 第 2 步：配置与导入闭环

失败基线：

- `go test ./internal/ingest -run 'TestImportReadinessMatchesImportPreflight' -count=1`：编译失败，`ImportReadiness` 尚不存在。
- `go test ./internal/web -run 'TestCapabilitiesImportReadiness|TestProfilesAllowsLargeImportUpload' -count=1`：失败，响应缺少 `import` 字段；涵盖关闭导入、未配置 ASR、解码器缺失、离线排队和真实 profile 路由。
- `BASE_URL=http://127.0.0.1:5178 BROWSER_ARTIFACT_DIR=/tmp/recording-usability-step2-red python3.14 scripts/usability-browser.py --only setup`：失败；`import_disabled` 时旧界面仍显示转写已就绪。
- `node --experimental-strip-types --test web/src/setup.test.mjs`：失败，共享状态模块尚不存在。
- `BASE_URL=http://127.0.0.1:5178 python3.14 scripts/processing-poll-browser.py`：失败，旧处理界面没有“处理失败，可重试”摘要。

后端实现后：

- `go test ./internal/ingest -run 'TestImport' -count=1`：13 项通过。
- `go test ./internal/web -run 'TestCapabilities|TestImport|TestProfilesAllowsLargeImportUpload' -count=1`：11 项通过。

- `npm --prefix web run typecheck`、`npm --prefix web run build`、`node --experimental-strip-types --test web/src/setup.test.mjs`：通过。
- 内建 Vite preview 上 `scripts/usability-browser.py --only setup`：通过，涵盖配置前置失败、允许排队、读取失败恢复、旧响应缺字段、向导选择与未登录创建资料库引导。
- `scripts/processing-poll-browser.py`：通过，保留请求 ID 的失败重试与完成后停止轮询，明确处理摘要和关闭归纳提示。
- 增加打开设置再返回录音的检查后先失败（所选文件丢失）；改为认证子树内的 React context 后，`/tmp/recording-usability-file-green/usability-setup.json` 通过。返回页面不自动上传，显式点击才产生第二次 POST。

## 第 3 步：搜索

- `scripts/usability-browser.py --only search` 先失败（没有高级披露区），实现后通过；断言展开保持、无效状态筛选移除、空态操作、降级/充分性可见及实际版本/融合请求。
- `web/src/api/retrieval-version.test.mjs`：13 项通过。
- `scripts/sufficiency-browser.py` 初次 31/32，通过测试发现显式版本请求等待能力响应；修正显式请求门控后 32/32 通过。
- `make build`：本轮全部 Go 命令构建通过。临时 `web-demo.sh 5180` 提供新后端与新前端，`scripts/retrieval-version-browser.py` 3/3 通过，实际核对默认 v1、选择 v2 与刷新恢复请求。

## 第 4 步：逐句操作

- `scripts/usability-browser.py --only turns`：旧页面缺少披露区时失败；实现后通过键盘 Enter/Space、普通 Escape 收起并恢复焦点、遗忘弹窗 Escape 优先、折叠重开保留纠错草稿、不可播放原因与 390px 无溢出检查。
- `npm --prefix web run typecheck`、`npm --prefix web run build`：通过。
- 本轮构建后端、新临时 profile 上 `scripts/local-v2-flow-browser.py`：首次完成全部逐句业务流程后被最后一条旧“时间线”标题断言阻断；更新该标题后使用全新夹具重跑通过，证据位于 `/tmp/recording-usability-step4-live2/`。保留真实播放 currentTime、纠错网络重试与 409 合并、说话人确认撤销、事实报告来源冲突、遗忘预览/确认与 profile 退休检查。

## 第 5 步：简报

- `node --experimental-strip-types --test web/src/api/brief-scope.test.mjs web/src/api/brief-markdown.test.mjs`：先失败，范围模块不存在，中文状态与未知状态的导出断言失败；既有恶意文本转义检查通过。
- `scripts/usability-browser.py --only brief`：先失败；旧界面忽略 URL 的会话范围，第一页外的会话没有补载和预选。
- 实现后范围与 Markdown 检查 9/9 通过，保留既有恶意文本、证据、修订及来源转义检查。
- TypeScript 检查与前端构建通过；`scripts/usability-browser.py --only brief` 通过，覆盖第一页外会话补载、第 101 条加载/去重、无效链接不生成、主题缺失阻止生成、503 重试保留选择、403 后显式重选恢复。初次扩展用例在源请求完成前切换 mock 状态导致超时；改为先等待可见错误和重试入口后通过。
- `scripts/worldline-synthetic-browser.py`：通过，两种视图均核对链接只含真实来源 topic IDs。
- 本轮构建与新临时 profile 的 `scripts/highlights-brief-browser.py`：通过，保留证据回听、候选独立及润色同意门控；人工模型替身仅在本地 HTTP 运行。
- `scripts/consolidation-synthetic-browser.py`：通过，覆盖显式注册、同意生成、中文待核对状态、来源变化立即隐藏旧正文、自动维护与版本冲突。
- `python3 scripts/run-product-browser.py --skip-build --artifacts /tmp/recording-usability-step5-product`：通过，包含首页表单搜索和带会话范围的简报预选/实际请求。

## 第 6 步：二维码配对

- 新增共享合成 `fixtures/pairing/qr-v1.json`：29 个编码案例、20 个解码案例。此文件仅定义客户端二维码包装，不属于冻结 ingest-v1 向量。
- `node --experimental-strip-types --test web/src/api/pairing-qr.test.mjs`：先因模块不存在失败，实现后 29/29 通过。
- `JAVA_HOME=/usr/lib/jvm/java-17-openjdk-amd64 ANDROID_HOME=/home/ev/Android/Sdk ./gradlew :app:testDebugUnitTest --tests '*PairingQrTest'`：先在测试编译时失败，`parsePairingQr` 与 `pairingErrorMessage` 未定义；日志 `/tmp/recording-usability-android-red.log`。
- `scripts/usability-browser.py --only pairing`：先因缺少手机配对区失败，实现后通过裸码/JSON 生成、输入变化移除旧码、清除、离开设置和退出登录释放配对码、无管理请求及敏感 URL/持久存储检查。TypeScript 检查与构建通过。
- 设备探测：默认 `adb devices` 在 10 秒超时；隔离 5038 端口的尝试也未在命令期限内返回；本地 SDK 未安装 emulator 可执行目录。实际相机与扫码界面矩阵尚无可运行设备证据，不能视为通过。
- Android `JAVA_HOME=/usr/lib/jvm/java-17-openjdk-amd64 ANDROID_HOME=/home/ev/Android/Sdk ./gradlew :app:testDebugUnitTest :app:assembleDebug`：通过；JVM XML 汇总 61 项、0 失败、0 错误、0 跳过。APK `apps/android/app/build/outputs/apk/debug/app-debug.apk` 为 13,231,027 字节。
- 合并清单检查通过：CAMERA 已声明，camera/autofocus/front/flash feature 均 `required=false`；没有启用 `usesCleartextTraffic=true`，没有新增外部存储权限。
- 最终托管浏览器截图实际检查：`/tmp/recording-usability-local/pairing-390.png`（390×844）与 `pairing-1440.png`（1440×900），二维码黑白对比与静区清晰，页面无横向溢出。

## 最终整合验收

- `make build web`：通过；使用本轮 Go 二进制与前端构建，没有用旧 bin/dist 验收。
- `node --experimental-strip-types --test web/src/api/brief-scope.test.mjs web/src/api/pairing-qr.test.mjs web/src/api/brief-markdown.test.mjs web/src/api/retrieval-version.test.mjs web/src/setup.test.mjs`：52/52 通过。
- `python3 scripts/run-local-browser-tests.py --skip-build --artifacts /tmp/recording-usability-local`：通过。托管 Vite preview 阶段已接入 usability、decision-trail、sufficiency，均复用管理进程并在 finally 清理；其余合成流程使用新临时 profile。易用性 6/6、世界线 25/25、决策轨迹 14/14、充分性 32/32、检索版本 3/3、local-v2 21/21、highlights/brief 21/21、归纳 16/16；处理轮询脚本也成功退出。
- `python3 scripts/run-product-browser.py --skip-build --artifacts /tmp/recording-usability-product`：18/18 通过，零 page errors；覆盖根地址登录、真实合成 WAV 上传/转写、首页搜索、详情简报范围、证据回听 currentTime、刷新、390px 布局及双 profile 隔离。
- `make spec-validate`：17 项结构通过、297 个场景映射结构通过；已有长 requirement 警告与显式 pending `CE04-A3-07`、`CE04-C3-07`、`workflow.no-tdd-inference` 保持。映射只证明锚点存在，不证明覆盖充分或测试先于实现；失败基线见各步骤记录。

## NOT_RUN

Android 带相机真机的首次授权、拒绝后手填、取消扫描、无效码、扫描后未确认、成功/已用/过期/断网与重开持久状态矩阵未执行；adb 两次探测超时，未取得可用设备。JVM/APK 通过不等于扫码通过。真实 ASR 质量与私人录音不属于本轮验收。

## 聚合评审复核

- 有效问题：Android 手填配对码使用 `take(32)` 截断超长输入；成功导入未清空跨路由文件草稿；错误测试只排除固定示例码。
- Android 手填现在保留完整草稿，扫码与手填复用同一完整 32 位 base32 校验，合法后才启用并允许提交；允许首尾空白与大小写规范化，不删除内部字符。新增长码/短码/非法字符/内部空白边缘检查，先因共享 helper 未实现编译失败，再实现通过。
- 导入成功后释放所选 File，失败路径仍保留。产品用例先失败（返回首页仍可重复导入旧草稿），修复后 `python3 scripts/run-product-browser.py --skip-build --artifacts /tmp/recording-usability-review-green` 19/19 通过。
- Web 负例逐项断言错误不包含该项原始输入或服务地址；Android 负例逐项断言错误不包含扫描原文。`node --experimental-strip-types --test web/src/api/pairing-qr.test.mjs` 29/29；Android `:app:testDebugUnitTest --tests '*PairingQrTest' :app:assembleDebug` 通过，配对测试 4 项，0 失败。未重跑全套 Android JVM 测试。
- `npm --prefix web run typecheck` 与 `npm --prefix web run build` 通过；`scripts/usability-browser.py --only setup` 通过，补充核对各禁用状态的设置链接，并保留进入设置再返回后的显式重提交检查。
- 端口 0、简报分页/恢复结果、全新夹具重跑、录音标题及显式版本请求时序等意见已由此前实现与通过证据解决；未为延迟意见重复修改。Android 真机矩阵仍为 NOT_RUN。
