import { useEffect } from 'react'
import { BrowserRouter, Link, Navigate, Route, Routes, useLocation } from 'react-router-dom'
import { AuthGate } from './auth'
import { PendingForget } from './components/ForgetAction'
import { PendingSuppressions } from './components/PendingSuppressions'
import { TimelinePage } from './pages/TimelinePage'
import { WorldlinePage } from './pages/WorldlinePage'
import { SearchPage } from './pages/SearchPage'
import { DetailPage } from './pages/DetailPage'
import { BriefPage } from './pages/BriefPage'
import { HistoryPage } from './pages/HistoryPage'
import { SettingsPage } from './pages/SettingsPage'
import { ImportDraftProvider } from './components/ImportDraft'
import { installKeyboard } from './keyboard'
import './styles.css'

function KeyboardBridge() {
  const location = useLocation()
  useEffect(() => installKeyboard(), [location.pathname])
  return null
}

function AppShell() {
  const location = useLocation()
  return (
    <ImportDraftProvider>
    <div className="app">
      <header className="app-header">
        <div className="brand">本地记忆</div>
        <nav className="app-nav" aria-label="主导航">
          <Link to="/recordings">录音</Link>
          <Link to="/search">搜索</Link>
          <Link to="/worldline">世界线</Link>
          <Link to="/brief">上下文简报</Link>
          <Link to="/history">事实变化</Link>
          <Link to="/settings">设置</Link>
        </nav>
      </header>
      <main className="app-main">
        <PendingForget profile={sessionStorage.getItem('recording-profile') || ''} />
        <PendingSuppressions />
        <Routes>
          <Route path="/" element={<Navigate replace to={`/recordings${location.search}`} />} />
          <Route path="/worldline" element={<WorldlinePage />} />
          <Route path="/recordings" element={<TimelinePage />} />
          <Route path="/search" element={<SearchPage />} />
          <Route path="/c/:conversationId" element={<DetailPage />} />
          <Route path="/brief" element={<BriefPage />} />
          <Route path="/history" element={<HistoryPage />} />
          <Route path="/settings" element={<SettingsPage />} />
          <Route path="*" element={<p className="not-found">页面不存在</p>} />
        </Routes>
      </main>
    </div>
    </ImportDraftProvider>
  )
}

export function Root() {
  return (
    <BrowserRouter>
      <AuthGate>
        <KeyboardBridge />
        <AppShell />
      </AuthGate>
    </BrowserRouter>
  )
}

export default Root
