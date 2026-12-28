import request from './request'
import type { AxiosResponse } from 'axios'
import type { NodeListResponse, NodeDetail, InitialCheckListResponse, DeepCheckListResponse } from '../types/api'

export function getNodes(params?: Record<string, unknown>): Promise<AxiosResponse<NodeListResponse>> {
  return request.get<NodeListResponse>('/api/v1/nodes', { params, suppressGlobalError: true })
}

export function getNode(id: string): Promise<AxiosResponse<NodeDetail>> {
  return request.get<NodeDetail>(`/api/v1/nodes/${id}`)
}

export function searchNodes(data: { expr: string; page?: number; limit?: number }): Promise<AxiosResponse<NodeListResponse>> {
  // Expression search scans the whole pool server-side (a22d17e); the
  // global 10s timeout aborts it on large pools while nginx allows 120s
  // (reaudit4 frontend M2). 110s leaves margin under the proxy timeout.
  return request.post<NodeListResponse>('/api/v1/nodes/search', data, { suppressGlobalError: true, timeout: 110000 })
}

export function deleteNode(id: string): Promise<AxiosResponse<void>> {
  return request.delete(`/api/v1/nodes/${id}`)
}

export function getInitialChecks(id: string, params?: Record<string, unknown>): Promise<AxiosResponse<InitialCheckListResponse>> {
  return request.get<InitialCheckListResponse>(`/api/v1/nodes/${id}/checks/initial`, { params })
}

export function getDeepChecks(id: string, params?: Record<string, unknown>): Promise<AxiosResponse<DeepCheckListResponse>> {
  return request.get<DeepCheckListResponse>(`/api/v1/nodes/${id}/checks/deep`, { params })
}
