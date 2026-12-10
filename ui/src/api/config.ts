import request from './request'
import type { AxiosResponse } from 'axios'
import type { ConfigMap } from '../types/api'

export function getConfig(): Promise<AxiosResponse<ConfigMap>> {
  return request.get<ConfigMap>('/api/v1/config')
}

export function updateConfig(data: ConfigMap, etag = ''): Promise<AxiosResponse<ConfigMap>> {
  return request.put<ConfigMap>('/api/v1/config', data, etag ? { headers: { 'If-Match': etag } } : undefined)
}

// 每个配置项的说明（后端 configs.description，来自 model.ConfigDocs）。
// 单独一个接口：GET /api/v1/config 是扁平的 map<string,string>，
// UI 直接绑定到输入框，加宽值类型会破坏所有字段的绑定。
export function getConfigDocs() {
  return request.get<Record<string, string>>('/api/v1/config/docs')
}
