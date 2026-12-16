import axios, { type AxiosRequestConfig, type AxiosResponse, type InternalAxiosRequestConfig } from 'axios'
import { useAuthStore } from '../stores/auth'

const request = axios.create({
  // 空字符串 = 走相对路径，由 nginx 同源反代到 core（生产环境）
  baseURL: (import.meta.env.VITE_API_BASE as string) || '',
  timeout: 10000,
})

type SessionRequest = InternalAxiosRequestConfig & { _session?: number; _retry?: boolean }

request.interceptors.request.use((config: SessionRequest) => {
  const authStore = useAuthStore()
  if (config._session !== undefined && config._session !== authStore.session) {
    throw new axios.CanceledError('Session changed')
  }
  config._session = authStore.session
  if (authStore.accessToken) {
    config.headers.Authorization = `Bearer ${authStore.accessToken}`
  }
  return config
})

// 刷新接口自身也可能返回 401。若它也进入下面的自动刷新分支，就会无限递归，
// 所以这里显式跳过，并用 single-flight 锁合并并发刷新。
const authPaths = new Set(['/api/v1/auth/login', '/api/v1/auth/refresh'])
let refreshInFlight: { session: number; promise: Promise<void> } | undefined

request.interceptors.response.use(
  (response: AxiosResponse) => response,
  async (error: unknown) => {
    if (!axios.isAxiosError(error) || axios.isCancel(error)) throw error
    const cfg = error.config as SessionRequest | undefined
    if (error.response?.status === 401 && cfg && !cfg._retry && !authPaths.has(cfg.url ?? '')) {
      const auth = useAuthStore()
      const session = cfg._session
      if (session !== auth.session) throw error
      cfg._retry = true
      // A late 401 may refer to the old access token, even after a refresh completed.
      if (!auth.accessToken || cfg.headers.Authorization === `Bearer ${auth.accessToken}`) {
        if (refreshInFlight?.session !== session) {
          const promise = auth.refreshAccessToken().finally(() => {
            if (refreshInFlight?.session === session) refreshInFlight = undefined
          })
          refreshInFlight = { session, promise }
        }
        try {
          await refreshInFlight.promise
        } catch {
          if (session === auth.session) {
            auth.logout()
            if (!window.location.pathname.startsWith('/login')) window.location.replace('/login')
          }
          throw error
        }
      }
      if (session !== auth.session) throw error
      return request(cfg)
    }
    const msg = error.response?.data?.error || '请求失败'
    // 通过全局事件提示，避免依赖具体 UI 库（AdminLayout 里监听渲染 snackbar）
    window.dispatchEvent(new CustomEvent('paily-api-error', { detail: msg }))
    return Promise.reject(error)
  }
)

export default request
