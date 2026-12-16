import { defineConfig, loadEnv } from 'vite'
import vue from '@vitejs/plugin-vue'
import vuetify from 'vite-plugin-vuetify'

export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, process.cwd())
  // 代理目标与前端 baseURL 分开：VITE_API_BASE 会被 request.ts 当作 axios baseURL，
  // 设了它浏览器就会跨域直连后端被 CORS 拦下。dev 时指向远端 core 请用 VITE_PROXY_TARGET。
  const apiBase = env.VITE_PROXY_TARGET || env.VITE_API_BASE || 'http://localhost:21380'

  return {
    // Package the dependency graph, including lazy routes, with the release.
    build: { manifest: 'release-manifest.json' },
    plugins: [
      vue(),
      // 按需自动引入 Vuetify 组件与样式，控制包体
      vuetify({ autoImport: true }),
    ],
    server: {
      proxy: {
        '/api': apiBase,
        '/clash': apiBase,
        '/singbox': apiBase,
        '/base64': apiBase,
      },
    },
  }
})
