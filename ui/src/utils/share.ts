export function formatHostForUrl(host: string): string {
  let value = host.trim()
  if (value.startsWith('[') && value.endsWith(']')) value = value.slice(1, -1)
  if (!value.includes(':')) return value
  return `[${value.replace(/%/g, '%25')}]`
}

export function validateShareHost(server: string): string | null {
  let value = server
  if (value.startsWith('[') && value.endsWith(']')) {
    value = value.slice(1, -1)
    if (!value.includes(':')) return null
  }
  if (!value || /[@/?#\\[\]%\s\u0000-\u001f\u007f-\u009f]/u.test(value)) return null
  if (value.includes(':')) {
    // URL's IPv6 parser rejects non-address colon forms without accepting a host:port.
    try {
      if (new URL(`http://[${value}]/`).hostname === '') return null
    } catch {
      return null
    }
  }
  return formatHostForUrl(value)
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
  const host = validateShareHost(String(o.server ?? ''))
  const port = String(o.port ?? '').trim()
  if (!host || !/^\d+$/.test(port) || Number(port) < 1 || Number(port) > 65535) return ''
  const authority = `${host}:${port}`
  const network = String(o.network || '')
  const supportedNetworks = new Set(['tcp', 'ws', 'http', 'httpupgrade', 'grpc', 'h2', 'xhttp'])
  // A transport the share link cannot express must not degrade into a
  // plain link that imports broken (audit A21).
  if (network && !supportedNetworks.has(network)) return ''

  const realityValue = o['reality-opts']
  const reality = realityValue && typeof realityValue === 'object' && !Array.isArray(realityValue)
    ? realityValue as Record<string, unknown>
    : undefined
  // Reality without a public key cannot be expressed; refuse instead
  // of silently downgrading to ordinary TLS (audit A21).
  if (realityValue !== undefined && (!reality || !String(reality['public-key'] || '').trim())) return ''

  const setTLSParams = (sniKey: 'servername' | 'sni') => {
    const sni = String(o[sniKey] || o[sniKey === 'servername' ? 'sni' : 'servername'] || '')
    if (o.tls) u.set('security', 'tls')
    if (sni) u.set('sni', sni)
    if (o['skip-cert-verify']) u.set('allowInsecure', '1')
    if (o['client-fingerprint']) u.set('fp', String(o['client-fingerprint']))
    const alpn = o.alpn
    if (Array.isArray(alpn) && alpn.length) {
      u.set('alpn', alpn.map(String).join(','))
    } else if (typeof alpn === 'string' && alpn) {
      u.set('alpn', alpn)
    }
    if (reality) {
      u.set('security', 'reality')
      u.set('pbk', String(reality['public-key']))
      if (reality['short-id']) u.set('sid', String(reality['short-id']))
    } else if (!o.tls) {
      u.set('security', 'none')
    }
  }

  const http = o['http-opts'] as Record<string, unknown> | undefined
  if (network === 'http' && http?.method !== undefined &&
      String(http.method).toUpperCase() !== 'GET') return ''

  if (network === 'http') {
    const headers = http?.headers
    if (headers !== undefined && headers !== null) {
      if (typeof headers !== 'object' || Array.isArray(headers)) return ''
      if (Object.keys(headers).some(key => key.toLowerCase() !== 'host')) return ''
    }
    if (Array.isArray(http?.host) && http.host.length > 1) return ''
    if (Array.isArray(http?.path) && http.path.length > 1) return ''
  }
  if (network === 'ws' || network === 'httpupgrade') {
    const ws = o['ws-opts'] as Record<string, unknown> | undefined
    const headers = ws?.headers
    if (headers !== undefined && headers !== null) {
      if (typeof headers !== 'object' || Array.isArray(headers)) return ''
      if (Object.keys(headers).some(key => key.toLowerCase() !== 'host')) return ''
    }
  }
  if (o.type === 'vless') {
    if (!String(o.uuid ?? '').trim()) return ''
    if (o.encryption && o.encryption !== 'none') return ''
    if (o['packet-encoding']) return ''
  }
  if (o.type === 'trojan' && !String(o.password ?? '').trim()) return ''

  const setTransportParams = () => {
    if (network) u.set('type', network)
    const getHost = (headers: unknown): string => {
      if (!headers || typeof headers !== 'object' || Array.isArray(headers)) return ''
      const entry = Object.entries(headers as Record<string, unknown>)
        .find(([key]) => key.toLowerCase() === 'host')
      return entry ? String(entry[1] ?? '') : ''
    }
    if (network === 'ws' || network === 'httpupgrade') {
      const ws = o['ws-opts'] as Record<string, unknown> | undefined
      if (network === 'ws' && ws?.['v2ray-http-upgrade'] === true) u.set('type', 'httpupgrade')
      if (ws?.path) u.set('path', String(ws.path))
      const host = getHost(ws?.headers)
      if (host) u.set('host', host)
    } else if (network === 'http') {
      const path = Array.isArray(http?.path) ? http.path[0] : http?.path
      if (typeof path === 'string' && path) u.set('path', path)
      const hosts = http?.host
      const host = (Array.isArray(hosts) ? String(hosts[0] ?? '') : '') ||
        getHost(http?.headers)
      if (host) u.set('host', host)
    } else if (network === 'grpc') {
      const grpc = o['grpc-opts'] as Record<string, unknown> | undefined
      if (grpc?.['grpc-service-name']) u.set('serviceName', String(grpc['grpc-service-name']))
      if (grpc?.['grpc-authority']) u.set('authority', String(grpc['grpc-authority']))
      if (grpc?.['grpc-mode']) u.set('mode', String(grpc['grpc-mode']))
    } else if (network === 'h2') {
      const h2 = o['h2-opts'] as Record<string, unknown> | undefined
      if (h2?.path) u.set('path', String(h2.path))
      const hosts = h2?.host
      if (Array.isArray(hosts) && hosts.length) u.set('host', String(hosts[0]))
    } else if (network === 'xhttp') {
      const xhttp = o['xhttp-opts'] as Record<string, unknown> | undefined
      if (xhttp?.path) u.set('path', String(xhttp.path))
      if (xhttp?.host) u.set('host', String(xhttp.host))
      if (xhttp?.mode) u.set('mode', String(xhttp.mode))
      if (xhttp?.extra) {
        u.set('extra', typeof xhttp.extra === 'string' ? xhttp.extra : JSON.stringify(xhttp.extra))
      }
    }
  }

  if (o.type === 'vless') {
    if (!network) u.set('type', 'tcp')
    setTLSParams('servername')
    setTransportParams()
    if (o.flow) u.set('flow', String(o.flow))
    const ech = o['ech-opts'] as Record<string, unknown> | undefined
    if (ech?.enable && ech.config) u.set('ech', String(ech.config))
    return `vless://${encodeURIComponent(String(o.uuid ?? ''))}@${authority}${frag(u)}`
  }
  if (o.type === 'trojan') {
    setTLSParams('sni')
    // Trojan is TLS by definition; the backend defaults security=tls
    // when the clash entry carries no explicit tls flag.
    if (!u.get('security') || u.get('security') === 'none') u.set('security', 'tls')
    setTransportParams()
    return `trojan://${encodeURIComponent(String(o.password ?? ''))}@${authority}${frag(u)}`
  }
  return ''
}
