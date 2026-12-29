/**
 * Cross-origin (e.g. Vercel) deployments inject VITE_API_BASE; subscription
 * links must then point at the API origin, not at the page hostname with a
 * LAN port appended (R13/E-17). Empty in same-origin deployments.
 * Kept in one module so pages/components share the derivation — and so the
 * audit test harness, which extracts component scripts, never sees
 * import.meta outside a module.
 */
export const apiBase: string = ((import.meta.env.VITE_API_BASE as string) || '').replace(/\/+$/, '')

/** A configured API wins. Older cores omit the flag, so use the bundled UI proxy. */
export function linkBase(lanPort: number, viaUI = true): string {
  if (apiBase) return apiBase
  if (viaUI && /^https?:$/.test(window.location.protocol)) return window.location.origin
  return `http://${window.location.hostname || 'localhost'}:${lanPort}`
}
