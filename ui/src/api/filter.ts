import request from './request'
import type { AxiosResponse } from 'axios'
import type { FilterPreviewRequest, FilterPreviewResponse } from '../types/api'

export function previewFilter(data: FilterPreviewRequest): Promise<AxiosResponse<FilterPreviewResponse>> {
  // Preview evaluates the expression over the pool like search does;
  // widen past the global 10s timeout (reaudit4 frontend M2).
  return request.post<FilterPreviewResponse>('/api/v1/filter/preview', data, { timeout: 110000 })
}
