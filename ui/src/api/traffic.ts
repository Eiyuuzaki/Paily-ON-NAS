import request from './request'
import type { AxiosResponse } from 'axios'

/** 单个来源的订阅用量增量（按抓取日入账） */
export interface TrafficItem {
  source_id: string
  identifier: string
  priority: number | null
  source_deleted: boolean
  upload: number
  download: number
  recorded_at: string
}

/** 流量统计的时间范围 */
export type TrafficRange = 'day' | 'week' | 'month' | 'all'

export interface TrafficStatsResponse {
  metric: 'subscription_usage_delta'
  sources: TrafficItem[]
  total_upload: number
  total_download: number
  recorded_at: string
  /** 后端实际采用的统计范围 */
  range: TrafficRange
  /** 后端是否配置了 MIHOMO_API_URL。false 表示 reporter 根本没启动。 */
  mihomo_configured: boolean
}

export async function getTrafficStats(
  range: TrafficRange = 'all',
): Promise<AxiosResponse<TrafficStatsResponse>> {
  const response = await request.get<TrafficStatsResponse>('/api/v1/traffic/stats', { params: { range } })
  if (response.data.metric !== 'subscription_usage_delta') {
    throw new Error(`流量统计口径不匹配（metric=${response.data.metric}），请确认前后端版本一致`)
  }
  return response
}
