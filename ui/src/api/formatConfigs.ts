import request from './request'
import type { AxiosResponse } from 'axios'
import type { FormatConfigEntry } from '../types/api'

export type FormatName = 'clash' | 'singbox' | 'base64'

export function getFormatConfig(format: FormatName): Promise<AxiosResponse<FormatConfigEntry>> {
  return request.get<FormatConfigEntry>(`/api/v1/format-configs/${format}`)
}

export function updateFormatConfig(format: FormatName, data: { config: Record<string, unknown> }, etag?: string): Promise<AxiosResponse<FormatConfigEntry>> {
  // If-Match carries the ETag from the GET that loaded this tab: the
  // backend answers 409 instead of silently clobbering a save made in
  // another tab/session since (reaudit5 cross-review L7).
  return request.put<FormatConfigEntry>(`/api/v1/format-configs/${format}`, data, {
    headers: etag ? { 'If-Match': etag } : undefined,
  })
}
