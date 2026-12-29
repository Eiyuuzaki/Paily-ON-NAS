import request from './request'
import type { AxiosRequestConfig } from 'axios'

export interface ExtAccessInfo {
  token: string
  enabled: boolean
  // When the token is empty, require_token determines whether subscription
  // endpoints reject all requests (true, HTTP 401) or allow access (false).
  require_token: boolean
  public_host: string
  urls: { clash: string; singbox: string; base64: string }
  lan_port: number
  lan_bind?: string
  lan_via_ui?: boolean
}

export interface ExtTestResult {
  ok: boolean
  http_code: number
  latency_ms: number
  error?: string
}

export function getExtAccess(config?: AxiosRequestConfig): Promise<{ data: ExtAccessInfo }> {
  return request.get('/api/v1/extaccess', config)
}

export function setExtToken(token: string): Promise<{ data: { token: string } }> {
  return request.put('/api/v1/extaccess/token', { token })
}

export function rotateExtToken(): Promise<{ data: { token: string } }> {
  return request.post('/api/v1/extaccess/token/rotate')
}

export function setExtHost(public_host: string): Promise<{ data: { public_host: string } }> {
  return request.put('/api/v1/extaccess/host', { public_host })
}

export function testExtAccess(): Promise<{ data: ExtTestResult }> {
  return request.post('/api/v1/extaccess/test', null, { timeout: 30000 })
}
