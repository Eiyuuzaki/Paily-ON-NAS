export function formatHostForUrl(host: string): string {
  let value = host.trim()
  if (value.startsWith('[') && value.endsWith(']')) value = value.slice(1, -1)
  if (!value.includes(':')) return value
  return `[${value.replace(/%/g, '%25')}]`
}

// Bare IPv6 is a host; an explicit IPv6 port must use [IPv6]:port.
export function formatPublicHostForUrl(value: string): string {
  const authority = value.trim().replace(/^[a-z][a-z\d+.-]*:\/\//i, '').split('/')[0] ?? ''
  if (authority.startsWith('[')) {
    const end = authority.indexOf(']')
    if (end !== -1) {
      return formatHostForUrl(authority.slice(0, end + 1)) + authority.slice(end + 1)
    }
  }
  const colon = authority.indexOf(':')
  if (colon !== -1 && colon === authority.lastIndexOf(':')) {
    return formatHostForUrl(authority.slice(0, colon)) + authority.slice(colon)
  }
  return formatHostForUrl(authority)
}

// 把节点 raw（clash 结构对象或 JSON 字符串）转成可导入的分享 URI
// 支持 vless / trojan（ss 的加密格式客户端兼容性差，暂不支持）
export function rawToShareUri(raw: string | Record<string, unknown>): string {
  let o: Record<string, unknown>
  if (typeof raw === 'object' && raw !== null) {
    o = raw as Record<string, unknown>
  } else {
    try { o = JSON.parse(raw as string) } catch { return '' }
  }
  if (!o || typeof o !== 'object' || Array.isArray(o)) return ''
  const name = encodeURIComponent(String(o.name || ''))
  const frag = (u: URLSearchParams) => u.toString() ? '?' + u.toString() + '#' + name : '#' + name
  const u = new URLSearchParams()
  const host = formatHostForUrl(String(o.server ?? ''))
  const port = String(o.port ?? '').trim()
  const authority = host + (port ? `:${port}` : '')
  if (o.type === 'vless') {
    u.set('type', String(o.network || 'tcp'))
    u.set('security', o.tls ? 'tls' : 'none')
    if (o.servername) u.set('sni', String(o.servername))
    if (o['client-fingerprint']) u.set('fp', String(o['client-fingerprint']))
    const ws = o['ws-opts'] as Record<string, unknown> | undefined
    if (ws) {
      u.set('path', String(ws.path || '/'))
      const h = ws.headers as Record<string, string> | undefined
      if (h?.Host) u.set('host', h.Host)
    }
    const ech = o['ech-opts'] as Record<string, unknown> | undefined
    if (ech?.enable && ech.config) u.set('ech', String(ech.config))
    return `vless://${encodeURIComponent(String(o.uuid ?? ''))}@${authority}${frag(u)}`
  }
  if (o.type === 'trojan') {
    if (o.servername) u.set('sni', String(o.servername))
    if (o['client-fingerprint']) u.set('fp', String(o['client-fingerprint']))
    const ws = o['ws-opts'] as Record<string, unknown> | undefined
    if (ws) {
      u.set('type', String(o.network || 'tcp'))
      u.set('path', String(ws.path || '/'))
      const h = ws.headers as Record<string, string> | undefined
      if (h?.Host) u.set('host', h.Host)
    }
    return `trojan://${encodeURIComponent(String(o.password ?? ''))}@${authority}${frag(u)}`
  }
  return ''
}
