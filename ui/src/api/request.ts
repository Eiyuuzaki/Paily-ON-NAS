import axios, { type AxiosRequestConfig, type AxiosResponse, type InternalAxiosRequestConfig } from 'axios'
import { useAuthStore } from '../stores/auth'

declare module 'axios' {
  interface AxiosRequestConfig {
    suppressGlobalError?: boolean
  }
}

const request = axios.create({
  // 空字符串 = 走相对路径，由 nginx 同源反代到 core（生产环境）
  baseURL: (import.meta.env.VITE_API_BASE as string) || '',
  timeout: 10000,
})

type SessionRequest = InternalAxiosRequestConfig & { _session?: number; _retry?: boolean }

// 刷新接口自身也可能返回 401。若它也进入下面的自动刷新分支，就会无限递归，
// 所以这里显式跳过，并用 single-flight 锁合并并发刷新。
const authPaths = new Set(['/api/v1/auth/login', '/api/v1/auth/refresh'])
let refreshInFlight: { session: number; promise: Promise<void> } | undefined

request.interceptors.request.use(async (config: SessionRequest) => {
  const authStore = useAuthStore()
  const sessionAtEntry = authStore.session
  if (config._session !== undefined && config._session !== authStore.session) {
    throw new axios.CanceledError('Session changed')
  }
  // A refresh is already replacing the access token: sending now would
  // carry the known-expired token and bounce off a 401 (then retry).
  // Wait for the refresh and stamp the new token instead (R11). Auth
  // paths are exempt — the refresh request itself must not wait on
  // its own promise.
  if (!authPaths.has(config.url ?? '') && refreshInFlight?.session === authStore.session) {
    try {
      await refreshInFlight.promise
    } catch {
      // Refresh failed: fall through with whatever token remains; the
      // response interceptor decides logout vs transient failure.
    }
    // A request without a stamped session must not adopt a session created
    // while it was waiting for refresh (audit E-2).
    if (config._session === undefined && authStore.session !== sessionAtEntry) {
      throw new axios.CanceledError('Session changed')
    }
    if (config._session !== undefined && config._session !== authStore.session) {
      throw new axios.CanceledError('Session changed')
    }
  }
  config._session = authStore.session
  if (authStore.accessToken) {
    config.headers.Authorization = `Bearer ${authStore.accessToken}`
  }
  return config
})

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
        } catch (refreshError) {
          // Only a definitive rejection (401 from the refresh endpoint,
          // or no refresh token at all) ends the session. A transient
          // failure — network drop, timeout, 5xx — must not log the
          // user out; the next request retries the refresh (R11).
          const status = axios.isAxiosError(refreshError) ? refreshError.response?.status : undefined
          const definitive =
            status === 401 ||
            (refreshError instanceof Error && refreshError.message === 'No refresh token')
          if (definitive && session === auth.session) {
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
    if (!cfg?.suppressGlobalError) {
      window.dispatchEvent(new CustomEvent('paily-api-error', { detail: msg }))
    }
    return Promise.reject(error)
  }
)

export default request
