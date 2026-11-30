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
      <PairingPanel />
    </div>
  )
}
