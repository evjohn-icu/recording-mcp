function serverOrigin(value: string): string {
  const invalid = '请输入有效的 HTTPS 采集服务地址，仅包含主机和可选端口。'
  // URL normalizes empty credentials, dot segments, and some control characters.
  const authority = /^https:\/\/([^/@?#\\]+)\/?$/i.exec(value)?.[1]
  if (!authority || authority.endsWith(':') || /[\s\x00-\x1f\x7f-\x9f]/.test(value)) {
    throw new Error(invalid)
  }
  let url: URL
  try {
    url = new URL(value)
  } catch {
    throw new Error(invalid)
  }
  if (!url.hostname || url.port === '0' || url.origin.length > 256) throw new Error(invalid)
  return url.origin
}

// UTC dates on which an inserted leap second made 23:59:60 valid.
const leapSecondDates: Record<string, true> = {
  '1972-06-30': true, '1972-12-31': true, '1973-12-31': true, '1974-12-31': true,
  '1975-12-31': true, '1976-12-31': true, '1977-12-31': true, '1978-12-31': true,
  '1979-12-31': true, '1981-06-30': true, '1982-06-30': true, '1983-06-30': true,
  '1985-06-30': true, '1987-12-31': true, '1989-12-31': true, '1990-12-31': true,
  '1992-06-30': true, '1993-06-30': true, '1994-06-30': true, '1995-12-31': true,
  '1997-06-30': true, '1998-12-31': true, '2005-12-31': true, '2008-12-31': true,
  '2012-06-30': true, '2015-06-30': true, '2016-12-31': true,
}

function validExpiry(value: string): boolean {
  const parts = /^(\d{4})-(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])T([01]\d|2[0-3]):([0-5]\d):([0-5]\d|60)(?:\.\d+)?(Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/i.exec(value)
  if (!parts) return false
  const [, year, month, day, hour, minute, second, zone] = parts
  const y = Number(year)
  const leapYear = y % 4 === 0 && (y % 100 !== 0 || y % 400 === 0)
  const monthDays = [31, leapYear ? 29 : 28, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31]
  if (Number(day) > monthDays[Number(month) - 1]) return false
  if (second !== '60') return true
  const utc = new Date(`${year}-${month}-${day}T${hour}:${minute}:59${zone.toUpperCase()}`).toISOString()
  return utc.endsWith('T23:59:59.000Z') && leapSecondDates[utc.slice(0, 10)] === true
}

export function createPairingQR(serverURL: string, pairingInput: string): { payload: string; expiresAt?: string } {
  const server = serverOrigin(serverURL)
  let input = pairingInput.trim()
  let expiresAt: string | undefined
  if (input.startsWith('{')) {
    let result: unknown
    try {
      result = JSON.parse(input)
    } catch {
      throw new Error('签发结果不是有效的 JSON。')
    }
    if (!result || typeof result !== 'object' || !('pairing_code' in result) || typeof result.pairing_code !== 'string') {
      throw new Error('签发结果缺少有效的配对码。')
    }
    input = result.pairing_code.trim()
    if ('expires_at' in result) {
      if (typeof result.expires_at !== 'string' || !validExpiry(result.expires_at)) {
        throw new Error('签发结果中的到期时间必须是带时区的有效日期时间。')
      }
      expiresAt = result.expires_at
    }
  }
  if (!/^[A-Za-z2-7]{32}$/.test(input)) throw new Error('配对码必须为 32 位，只能包含英文字母和数字 2 至 7。')
  const payload = JSON.stringify({ kind: 'recordingmcp.pair', v: 1, server, code: input.toUpperCase() })
  if (new TextEncoder().encode(payload).length > 512) throw new Error('配对二维码内容过长。')
  return expiresAt === undefined ? { payload } : { payload, expiresAt }
}
