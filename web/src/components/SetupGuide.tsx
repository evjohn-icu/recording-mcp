import { useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { getCapabilities } from '../api/client'
import { useApi } from '../hooks/useApi'
import type { Capabilities } from '../api/types'
import { capabilityMessage, localSetupCommands } from '../setup'

// Static setup guidance shared by the settings page and the login page.
// Commands come from fixed templates; the profile name is the only
// interpolated value and only after it passes the launcher's validation rule.
// No key value is ever entered, stored or echoed here, and the page never
// executes commands or calls private capability APIs in create-profile mode.

type Deployment = 'docker' | 'native'
type TranscriptionPath = 'empty' | 'local' | 'doubao' | 'fixture'
type LocalBackend = 'ark' | 'qwen' | 'whisper'

export interface SetupGuideProps {
  mode: 'create-profile' | 'transcription'
  profileName?: string
}

const PROFILE_PATTERN = /^[A-Za-z0-9_-]+$/
const PROFILE_HINT = '资料名只能包含字母、数字、下划线或连字符'
const LOCAL_PROVIDERS = ['ark', 'qwen', 'whisper', 'local']

interface CommandBlock {
  title: string
  lines: string[]
  note?: string
}

function readSessionProfile(): string {
  try { return sessionStorage.getItem('recording-profile') || '' } catch { return '' }
}

async function copyText(text: string): Promise<boolean> {
  try {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text)
      return true
    }
  } catch { /* fall through to the legacy path */ }
  try {
    const area = document.createElement('textarea')
    area.value = text
    area.setAttribute('readonly', 'true')
    area.style.position = 'fixed'
    area.style.opacity = '0'
    document.body.appendChild(area)
    area.select()
    const ok = document.execCommand('copy')
    area.remove()
    return ok
  } catch { return false }
}

function CopyBlock({ title, lines, note }: CommandBlock) {
  const [status, setStatus] = useState('')
  async function copy() {
    const ok = await copyText(lines.join('\n'))
    setStatus(ok ? '已复制到剪贴板' : '复制失败，请手动选择命令文本')
  }
  return (
    <div className="setup-command">
      <div className="setup-command-head">
        <h3>{title}</h3>
        <button type="button" className="secondary-button" onClick={() => void copy()}>复制命令</button>
      </div>
      <pre>{lines.join('\n')}</pre>
      {note ? <p className="setup-note">{note}</p> : null}
      {status ? <p role="status">{status}</p> : null}
    </div>
  )
}

function DiagnosticsDetails({ caps }: { caps: Capabilities }) {
  const asr = caps.asr
  // The import capability is part of the shared contract; read it defensively
  // so diagnostics still render for services that omit the field.
  const importCaps = (caps as Capabilities & { import?: { available: boolean; reason?: string; action?: string } }).import
  const rows = [
    `provider：${asr.provider}`,
    `configured：${asr.configured ? 'true' : 'false'}`,
    `worker：${caps.worker.alive ? `alive（count ${caps.worker.count}）` : 'offline'}`,
    `worker_available：${asr.worker_available ? 'true' : 'false'}`,
  ]
  if (asr.reason) rows.push(`asr.reason：${asr.reason}`)
  if (asr.gpu_name) rows.push(`gpu_name：${asr.gpu_name}`)
  if (asr.vram_total_mb > 0) rows.push(`显存：${Math.round(asr.vram_free_mb / 1024)}/${Math.round(asr.vram_total_mb / 1024)} GiB 空闲`)
  if (asr.device) rows.push(`device：${asr.device}`)
  if (asr.dtype) rows.push(`dtype：${asr.dtype}`)
  if (asr.error) rows.push(`error：${asr.error}`)
  if (importCaps) {
    rows.push(`import.available：${importCaps.available ? 'true' : 'false'}`)
    if (importCaps.reason) rows.push(`import.reason：${importCaps.reason}`)
  }
  return (
    <details className="setup-diagnostics">
      <summary>诊断详情</summary>
      <ul>
        {rows.map((row) => <li key={row}>{row}</li>)}
      </ul>
      <p className="setup-note">以上为服务报告的原始能力信息，仅用于排查；页面说明与命令以上方内容为准。</p>
    </details>
  )
}

function CreateProfileGuide({ profileName }: { profileName?: string }) {
  const [deployment, setDeployment] = useState<Deployment>('docker')
  const [profile, setProfile] = useState(profileName ?? '')
  const profileValid = PROFILE_PATTERN.test(profile)
  const blocks: CommandBlock[] = []
  if (profileValid) {
    if (deployment === 'docker') {
      blocks.push({
        title: 'Docker 部署：创建第一个资料库',
        lines: [
          '# 在仓库根目录执行；没有 .env 时先复制样例：',
          'cp .env.example .env',
          '# 在终端设置资料名和密码（先将示例密码替换为自己的强密码）：',
          `export RECORDING_PROFILE=${profile}`,
          "export MEMORY_PROFILE_PASSWORD='替换为至少12字符的强密码'",
          '# 构建并启动：',
          'docker compose up -d --build',
        ],
        note: '启动完成后回到本页刷新登录，用该资料名与密码登录。',
      })
    } else {
      blocks.push({
        title: '原生部署：创建第一个资料库',
        lines: [
          '# 在终端导出资料库密码（只出现在你的终端，不要输入到网页）：',
          "export MEMORY_PROFILE_PASSWORD='替换为至少12字符的强密码'",
          '# 在仓库根目录创建资料库：',
          `bin/context-profile create --profiles-root ./data/profiles --name ${profile}`,
          '# 按你原来的部署方式启动 Web，然后刷新本登录页，用该资料名与密码登录',
        ],
      })
    }
  }
  return (
    <div className="setup-guide">
      <fieldset>
        <legend>选择部署方式与资料名</legend>
        <label htmlFor="setup-create-deployment">部署方式</label>
        <select id="setup-create-deployment" value={deployment} onChange={(event) => setDeployment(event.target.value as Deployment)}>
          <option value="docker">Docker Compose（容器）</option>
          <option value="native">原生（宿主机进程）</option>
        </select>
        <label htmlFor="setup-create-profile">资料名</label>
        <input
          id="setup-create-profile"
          value={profile}
          onChange={(event) => setProfile(event.target.value)}
          spellCheck={false}
          autoComplete="off"
          placeholder="例如 home"
        />
        {profile && !profileValid ? <p role="alert" className="auth-error">{PROFILE_HINT}</p> : null}
        {!profileValid ? <p className="setup-note">填写合法资料名后才会生成命令。</p> : null}
      </fieldset>
      <fieldset>
        <legend>命令</legend>
        <p className="setup-note">命令从仓库根目录执行。本页面只展示与复制命令，不会执行命令，也不接收或保存密码。</p>
        {blocks.map((block) => (
          <CopyBlock key={block.title} title={block.title} lines={block.lines} note={block.note} />
        ))}
      </fieldset>
    </div>
  )
}

function TranscriptionGuide({ profileName }: { profileName?: string }) {
  const navigate = useNavigate()
  const caps = useApi((signal) => getCapabilities(signal), [])
  const [deployment, setDeployment] = useState<Deployment>('docker')
  const [path, setPath] = useState<TranscriptionPath>('empty')
  const [backend, setBackend] = useState<LocalBackend>('qwen')
  const [profile, setProfile] = useState(() => profileName ?? readSessionProfile())
  const [suggestedNative, setSuggestedNative] = useState(false)
  const presetRef = useRef(false)

  // Preselect once from the first successful capability read; later reloads
  // must not clobber choices the user already made. The capability payload has
  // no deployment field, so the native preselect is only a suggestion.
  useEffect(() => {
    if (presetRef.current || !caps.data) return
    presetRef.current = true
    const provider = caps.data.asr.provider
    if (provider === 'doubao') {
      setPath('doubao')
      return
    }
    if (LOCAL_PROVIDERS.includes(provider)) {
      setPath('local')
      setDeployment('native')
      setSuggestedNative(true)
      if (provider === 'ark' || provider === 'whisper') setBackend(provider)
    }
  }, [caps.data])

  const profileValid = PROFILE_PATTERN.test(profile)


  const blocks: CommandBlock[] = []
  let warning = ''
  let noCommand = ''
  if (path === 'empty') {
    noCommand = '请先在第一步选择转写路径；未选择路径时不生成运行命令。'
  } else if (deployment === 'docker') {
    if (path === 'local') {
      warning = '当前容器不包含本机模型运行时，请切换原生部署'
    } else {
      const lines = [
        '# 编辑 .env：',
      ]
      if (path === 'doubao') {
        lines.push('ASR_PROVIDER=doubao')
        lines.push('VOLC_API_KEY=替换为你的豆包AgentPlan密钥')
      } else {
        lines.push('ASR_PROVIDER=fixture')
      }
      lines.push('# 先停止原部署（docker compose stop），再应用新配置：')
      lines.push('docker compose up -d --force-recreate web worker')
      if (path === 'doubao') {
        blocks.push({
          title: 'Docker：切换到云端 Doubao 转写',
          lines,
          note: '在现有部署的 .env 中修改后，重建 web 与 worker 容器。',
        })
      } else {
        blocks.push({
          title: 'Docker：切换到合成演示转写',
          lines,
          note: '演示模式：输出是合成转写，仅供体验流程。',
        })
        warning = '演示模式：输出是合成转写，仅供体验流程。'
      }
    }
  } else if (profileValid) {
    if (path === 'doubao') {
      blocks.push({
        title: '原生：切换到云端 Doubao 转写',
        lines: [
          '# 在终端导出（密钥只出现在你的终端，不要输入到网页）：',
          'export ASR_PROVIDER=doubao',
          "export VOLC_API_KEY='替换为你的豆包AgentPlan密钥'",
          '# 先停止原部署的原生进程，再从仓库根目录以已有资料名启动：',
          `scripts/local-start.sh ${profile}`,
        ],
      })
    } else if (path === 'fixture') {
      blocks.push({
        title: '原生：切换到合成演示转写',
        lines: [
          '# 先停止原部署的原生进程，再从仓库根目录启动：',
          `ASR_PROVIDER=fixture scripts/local-start.sh ${profile}`,
        ],
      })
      warning = '演示模式：输出是合成转写，仅供体验流程。'
    } else {
      blocks.push({
        title: `本机离线（${backend}）：首次准备`,
        lines: localSetupCommands(profile, backend, true),
        note: backend === 'whisper'
          ? 'Whisper 使用独立 .venv-whisper，默认模型 turbo、dtype float16。'
          : '本机默认 backend 为 qwen；ark/qwen 仅支持 float16。',
      })
      blocks.push({
        title: `本机离线（${backend}）：已准备，仅重检`,
        lines: localSetupCommands(profile, backend, false),
        note: '运行时与模型已就绪时跳过首次准备，直接重检后启动。',
      })
    }
  } else {
    noCommand = `请先在第一步填写合法资料名（${PROFILE_HINT}）。`
  }

  return (
    <div className="setup-guide">
      <div className="setup-status">
        {caps.loading ? <p>正在读取本地能力…</p>
          : caps.error ? (
            <p role="alert">
              无法读取转写状态
              <button type="button" className="secondary-button" onClick={() => caps.reload()}>重新检查</button>
            </p>
          ) : <p>{capabilityMessage(caps.data ?? null)}</p>}
      </div>
      <fieldset>
        <legend>第一步：选择部署方式与转写路径</legend>
        <label htmlFor="setup-deployment">部署方式</label>
        <select
          id="setup-deployment"
          value={deployment}
          onChange={(event) => setDeployment(event.target.value as Deployment)}
        >
          <option value="docker">Docker Compose（容器）</option>
          <option value="native">原生（宿主机进程）</option>
        </select>
        <p className="setup-note">
          {suggestedNative && deployment === 'native'
            ? '当前服务报告本机转写 provider，已预选原生仅作为建议；'
            : '页面不会自动检测部署方式，默认选择 Docker；'}
          请按实际部署选择。
        </p>
        <label htmlFor="setup-path">转写路径</label>
        <select
          id="setup-path"
          value={path}
          onChange={(event) => setPath(event.target.value as TranscriptionPath)}
        >
          <option value="empty">未选择</option>
          <option value="local">本机离线</option>
          <option value="doubao">云端 Doubao</option>
          <option value="fixture">合成演示（fixture）</option>
        </select>
        {path === 'local' ? (
          <>
            <label htmlFor="setup-backend">本机模型</label>
            <select
              id="setup-backend"
              value={backend}
              onChange={(event) => setBackend(event.target.value as LocalBackend)}
            >
              <option value="ark">ARK-ASR（本机）</option>
              <option value="qwen">Qwen3-ASR（本机）</option>
              <option value="whisper">Whisper（本机）</option>
            </select>
          </>
        ) : null}
        <label htmlFor="setup-profile">资料名（PROFILE）</label>
        <input
          id="setup-profile"
          value={profile}
          onChange={(event) => setProfile(event.target.value)}
          spellCheck={false}
          autoComplete="off"
        />
        {profile && !profileValid ? <p role="alert" className="auth-error">{PROFILE_HINT}</p> : null}
      </fieldset>
      <fieldset>
        <legend>第二步：依赖、配置与命令</legend>
        <p className="setup-note">
          命令从仓库根目录执行；先停止原有部署（容器：docker compose stop；原生：结束原
          context-web/context-worker 进程）再运行。本页面只展示与复制命令，不会执行命令，也不接收或保存任何密钥。
        </p>
        <p>依赖：Docker 部署需要 Docker Compose；原生启动器需要已构建的 bin/context-web 与 bin/context-worker，以及 ffmpeg/ffprobe。本机离线模型另需 uv、Python 3.12、兼容的 NVIDIA GPU/CUDA 运行环境与足够显存；下载模型需要网络和磁盘空间。Doubao 使用 Agent Plan 语音服务密钥。</p>
        {warning ? <p className="import-warning">{warning}</p> : null}
        {deployment === 'docker' && path === 'local' ? (
          <p>
            <button type="button" className="secondary-button" onClick={() => setDeployment('native')}>
              切换到原生部署说明
            </button>
          </p>
        ) : null}
        {noCommand ? <p className="setup-note">{noCommand}</p> : null}
        {blocks.map((block) => (
          <CopyBlock key={block.title} title={block.title} lines={block.lines} note={block.note} />
        ))}
      </fieldset>
      <fieldset>
        <legend>第三步：验证</legend>
        <p className="setup-note">应用新配置并重启服务后，回到本页重新检查能力状态。</p>
        <div className="setup-actions">
          <button type="button" className="secondary-button" onClick={() => caps.reload()}>重新检查</button>
          <button type="button" className="secondary-button" onClick={() => navigate('/recordings')}>返回录音</button>
        </div>
      </fieldset>
      {caps.data ? <DiagnosticsDetails caps={caps.data} /> : null}
    </div>
  )
}

export function SetupGuide({ mode, profileName }: SetupGuideProps) {
  if (mode === 'create-profile') return <CreateProfileGuide profileName={profileName} />
  return <TranscriptionGuide profileName={profileName} />
}
