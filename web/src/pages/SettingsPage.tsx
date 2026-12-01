import { useEffect } from 'react'
import { useLocation } from 'react-router-dom'
import { PairingPanel } from '../components/PairingPanel'
import { SetupGuide } from '../components/SetupGuide'

export function SettingsPage() {
  const location = useLocation()
  // The SPA renders after navigation, so the browser's native anchor jump
  // cannot rely on the element existing yet; scroll explicitly once mounted.
  useEffect(() => {
    if (!location.hash.startsWith('#') || location.hash === '#') return
    const target = document.getElementById(decodeURIComponent(location.hash.slice(1)))
    if (!target) return
    const frame = requestAnimationFrame(() => target.scrollIntoView({ block: 'start' }))
    return () => cancelAnimationFrame(frame)
  }, [location.hash])

  return (
    <div className="settings-page">
      <header className="page-header">
        <h1>设置</h1>
      </header>
      <section id="transcription" aria-labelledby="settings-transcription-title">
        <h2 id="settings-transcription-title">转写设置</h2>
        <p>查看当前服务报告的转写能力，并按实际部署方式获取配置与启动命令。本页不会修改服务配置或执行任何命令。</p>
        <SetupGuide
          mode="transcription"
          profileName={sessionStorage.getItem('recording-profile') || ''}
        />
      </section>
      <section id="profile-password" aria-labelledby="settings-password-title">
        <h2 id="settings-password-title">修改密码后的部署设置</h2>
        <p>修改资料库密码会退出该资料库的所有 Web 会话。请用新密码重新登录。</p>
        <p>如果服务启动时用 <code>MEMORY_PROFILE_PASSWORD</code> 校验此资料库，请同时更新服务的部署凭据。默认 Docker Compose 部署按以下步骤操作：</p>
        <ol>
          <li>在部署项目的 <code>.env</code> 中将 <code>MEMORY_PROFILE_PASSWORD</code> 改为新密码。如果部署使用其他环境文件或由 shell 提供该变量，请更新实际生效的来源。</li>
          <li>在同一项目目录运行 <code>docker compose up -d --force-recreate</code>，沿用部署时的环境文件和项目参数，让 init、Web 和 worker 都读取新密码。</li>
        </ol>
        <p>其他使用该启动密码的服务也需要更新环境并重新启动。仅通过浏览器选择资料库登录的服务无需设置启动密码。</p>
      </section>
      <PairingPanel />
    </div>
  )
}
