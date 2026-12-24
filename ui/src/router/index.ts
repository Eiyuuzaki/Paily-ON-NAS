import { createRouter, createWebHistory, type RouteRecordRaw } from 'vue-router'
import { useAuthStore } from '../stores/auth'

declare module 'vue-router' {
  interface RouteMeta {
    requiresAuth?: boolean
  }
}

const routes: RouteRecordRaw[] = [
  {
    path: '/login',
    name: 'Login',
    component: () => import('../pages/Login.vue'),
    meta: { requiresAuth: false },
  },
  {
    path: '/',
    redirect: '/dashboard',
  },
  {
    path: '/',
    component: () => import('../layouts/AdminLayout.vue'),
    meta: { requiresAuth: true },
    children: [
      {
        path: 'dashboard',
        name: 'Dashboard',
        component: () => import('../pages/Dashboard.vue'),
      },
      {
        path: 'nodes',
        name: 'Nodes',
        component: () => import('../pages/Nodes.vue'),
      },
      {
        path: 'sources',
        name: 'Sources',
        component: () => import('../pages/Sources.vue'),
      },
      {
        path: 'sponsors',
        name: 'Sponsors',
        component: () => import('../pages/Sponsors.vue'),
      },
      {
        path: 'filter',
        name: 'Filter',
        component: () => import('../pages/Filter.vue'),
      },
      {
        path: 'config',
        name: 'Config',
        component: () => import('../pages/Config.vue'),
      },
      {
        path: 'format-configs',
        name: 'FormatConfigs',
        component: () => import('../pages/FormatConfigs.vue'),
      },
      {
        path: 'logs',
        name: 'Logs',
        component: () => import('../pages/Logs.vue'),
      },
      {
        path: 'cf',
        name: 'CFPanel',
        component: () => import('../pages/CFPanel.vue'),
      },
      {
        path: 'about',
        name: 'About',
        component: () => import('../pages/About.vue'),
      },
    ],
  },
  // Catch-all: without it an unknown path matches nothing and router-view renders
  // blank - no message, no way back except editing the address by hand. The guard
  // below sends authenticated users here from anywhere, and this sends them to a
  // page that exists.
  { path: '/:pathMatch(.*)*', redirect: '/dashboard' },
]

const router = createRouter({
  history: createWebHistory(),
  routes,
})

router.beforeEach((to) => {
  const authStore = useAuthStore()
  if (to.meta.requiresAuth && !authStore.isLoggedIn) {
    return '/login'
  }
})

router.afterEach((_to, _from, failure) => {
  // Only a successful navigation proves the current entry/chunks work;
  // a duplicated/aborted/cancelled one must not re-arm the reload guard
  // (cross-review R14).
  if (failure) return
  try {
    sessionStorage.removeItem('paily-chunk-reload')
  } catch {
    // Ignore storage failures; navigation has already completed.
  }
})

// An old tab may still reference a chunk removed by a UI upgrade. Retry with
// the new entry point once per tab; persistent failures must not reload forever.
router.onError((error, to) => {
  if (!/Failed to fetch dynamically imported module|Importing a module script failed|error loading dynamically imported module|Loading chunk \S+ failed|Unable to preload CSS for \S+/i.test(String(error))) {
    return
  }
  try {
    const key = 'paily-chunk-reload'
    if (sessionStorage.getItem(key)) return
    sessionStorage.setItem(key, '1')
  } catch {
    // Without persistent storage there is no reliable reload-loop guard.
    return
  }
  const href = router.resolve(to).href
  if (new URL(href, window.location.href).href === window.location.href) {
    window.location.reload()
  } else {
    window.location.replace(href)
  }
})

export default router
