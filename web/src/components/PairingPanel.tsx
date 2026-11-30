import { useState, type FormEvent } from 'react'
import { QRCodeSVG } from 'qrcode.react'
import { createPairingQR } from '../api/pairing-qr'

export function PairingPanel() {
  const [serverURL, setServerURL] = useState('')
  const [pairingInput, setPairingInput] = useState('')
  const [qr, setQR] = useState<{ payload: string; expiresAt?: string } | null>(null)
  const [error, setError] = useState('')

  function clearResult() {
    setQR(null)
    setError('')
  }

  function generate(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    clearResult()
    try {
      setQR(createPairingQR(serverURL, pairingInput))
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : '无法生成二维码，请核对服务地址和配对码。')
    }
  }

  return (
    <section id="pairing" className="pairing-panel" aria-labelledby="settings-pairing-title">
      <h2 id="settings-pairing-title">手机配对</h2>
      <p>在仓库根目录打开终端，设置 ADMIN_TOKEN，将示例地址替换为采集服务地址后签发一次性配对码。ADMIN_TOKEN 仅在终端使用。</p>
      <pre><code>PAIR_SERVER=https://ingest.example.com npm --prefix apps/cloud-ingest run pair</code></pre>
      <form onSubmit={generate} autoComplete="off">
        <label htmlFor="pairing-server">采集服务地址（HTTPS，不是本页地址）</label>
        <input id="pairing-server" inputMode="url" spellCheck={false} value={serverURL} onChange={event => {
          setServerURL(event.target.value)
          clearResult()
        }} />
        <label htmlFor="pairing-input">一次性配对码或签发结果JSON</label>
        <textarea id="pairing-input" spellCheck={false} value={pairingInput} onChange={event => {
          setPairingInput(event.target.value)
          clearResult()
        }} />
        <button type="submit">生成配对二维码</button>
        <button type="button" onClick={() => {
          setServerURL('')
          setPairingInput('')
          clearResult()
        }}>清除</button>
      </form>
      {error && <p role="alert">{error}</p>}
      {qr && (
        <div className="pairing-qr">
          <p>在手机的设置中选择“扫码配对”，扫描后核对服务地址并确认配对。</p>
          <QRCodeSVG value={qr.payload} size={320} level="M" marginSize={4} bgColor="#FFFFFF" fgColor="#000000" title="设备配对二维码" />
          {qr.expiresAt && <p>签发端到期时间，以服务端为准：<time dateTime={qr.expiresAt}>{qr.expiresAt}</time></p>}
        </div>
      )}
    </section>
  )
}
