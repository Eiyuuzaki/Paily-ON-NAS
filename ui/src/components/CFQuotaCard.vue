<script setup lang="ts">
import { ref, onMounted, onUnmounted, computed } from 'vue'
import { getCFSummary, getCFAccounts, getAccountUsage, type CFAccount } from '../api/cf'

const accounts = ref<CFAccount[]>([])
const usageMap = ref<Record<string, number>>({})
const alive = ref<number | null>(null)
const total = ref<number | null>(null)
const loaded = ref(false)
const loadFailed = ref(false)
const loading = ref(false)
// 每号每日配额，来自接口的 quota_daily；100000 只是它当前的默认值。
const serverQuota = ref<number | undefined>(undefined)
const enabledAccounts = computed(() => accounts.value.filter((a) => a.enabled))
const quotaPerAccount = ref(100000)

// 段/圆点配色映射到左卡同款类（airport=primary / free=tertiary）
const SEGS = ['split-airport', 'split-free']
const DOTS = ['dot-airport', 'dot-free']

const rows = computed(() => {
  const out: { id: string; name: string; used: number; pct: number; pctOfAccount: number; segClass: string; dotClass: string; unknown: boolean }[] = []
  let i = 0
  for (const a of enabledAccounts.value) {
    const u = usageMap.value[a.id]
    const unknown = u === undefined || u < 0
    const used = unknown ? 0 : u
    out.push({
      id: a.id,
      name: a.name,
      used,
      pct: 0,
      pctOfAccount: unknown || quotaPerAccount.value === 0 ? 0 : Math.min(100, Math.round((used / quotaPerAccount.value) * 1000) / 10),
      segClass: SEGS[i % SEGS.length],
      dotClass: DOTS[i % DOTS.length],
      unknown,
    })
    i++
  }
  for (const r of out) r.pct = totalQuota.value === 0 ? 0 : Math.min(100, Math.round(r.used / totalQuota.value * 1000) / 10)
  return out.sort((x, y) => y.used - x.used)
})

// Astra-18：服务端的 0 表示无可用额度，不能当作字段缺失；老后端才按启用账号推算。
// 条宽和用量都只覆盖启用账号，避免禁用账号把配额池虚增。
const totalQuota = computed(() =>
  typeof serverQuota.value === 'number' ? serverQuota.value : enabledAccounts.value.length * quotaPerAccount.value,
)

// The countdown must cross UTC midnight without a remount (A26).
const now = ref(Date.now())
const clock = setInterval(() => { now.value = Date.now() }, 30_000)
onUnmounted(() => clearInterval(clock))

const resetText = computed(() => {
  const current = new Date(now.value)
  const reset = new Date(Date.UTC(current.getUTCFullYear(), current.getUTCMonth(), current.getUTCDate() + 1))
  const mins = Math.round((reset.getTime() - now.value) / 60000)
  return mins >= 60 ? `${Math.floor(mins / 60)} 小时 ${mins % 60} 分` : `${mins} 分钟`
})
let loadGeneration = 0

async function fetchData(generation: number) {
  const [sum, acc] = await Promise.all([getCFSummary(), getCFAccounts()])
  if (generation !== loadGeneration) return
  // No await between this guard and the following state writes.
  alive.value = sum.data.cf_alive ?? 0
  total.value = sum.data.cf_total ?? 0
  quotaPerAccount.value = typeof sum.data.quota_daily === 'number' ? sum.data.quota_daily : 100000
  serverQuota.value = typeof sum.data.quota_total === 'number' ? sum.data.quota_total : undefined
  accounts.value = acc.data.data
  loaded.value = true
  for (const a of enabledAccounts.value) {
    if (generation !== loadGeneration) return
    let u: Awaited<ReturnType<typeof getAccountUsage>> | null = null
    for (let k = 0; k < 2; k++) {
      try {
        u = await getAccountUsage(a.id)
        if (generation !== loadGeneration) return
        break
      } catch (e) {
        if (generation !== loadGeneration) return
        console.warn('[CFQuotaCard] usage', a.name, 'attempt', k, e instanceof Error ? e.message : e)
      }
    }
    const value = (u?.data as { total_today?: unknown } | null | undefined)?.total_today
    if (generation !== loadGeneration) return
    usageMap.value[a.id] = typeof value === 'number' && Number.isFinite(value) ? value : -1
  }
}

async function loadWithRetry() {
  const generation = ++loadGeneration
  loading.value = true
  loaded.value = false
  usageMap.value = {}
  loadFailed.value = false
  const delays = [1500, 4000, 8000]
  try {
    for (let attempt = 0; attempt < delays.length + 1; attempt++) {
      if (generation !== loadGeneration) return
      if (attempt > 0) await new Promise(r2 => setTimeout(r2, delays[attempt - 1]))
      if (generation !== loadGeneration) return
      try {
        await fetchData(generation)
        if (generation !== loadGeneration) return
        break
      } catch (e) {
        if (generation !== loadGeneration) return
        console.warn('[CFQuotaCard] attempt', attempt, 'failed:', e instanceof Error ? e.message : e)
      }
    }
    if (generation === loadGeneration && !loaded.value) loadFailed.value = true
  } finally {
    if (generation === loadGeneration) loading.value = false
  }
}

// The dashboard refresh button must reach this card too (A26).
function reload() {
  void loadWithRetry()
}

defineExpose({ reload, loading })
onMounted(() => { void loadWithRetry() })</script>

<template>
  <v-card rounded="xl" flat class="bg-surface-container-low">
    <div class="card-head">
      <v-icon icon="mdi-cloud-outline" size="20" class="mr-2" style="color: rgb(var(--v-theme-on-surface-variant))" />
      <span class="md3-title-medium">CF 号池配额</span>
      <v-spacer />
      <span class="md3-label-small text-disabled mr-2">{{ resetText }}后重置</span>
    </div>
    <div class="card-body">
      <div class="split-bar">
        <div v-for="r in rows" :key="r.id" class="split-seg" :class="r.segClass"
             :style="{ width: r.pct + '%' }" />
      </div>
      <!-- 配额轴标：0 → 启用账号的总配额 -->
      <div class="bar-axis md3-label-small">
        <span>0</span>
        <span>{{ totalQuota.toLocaleString() }}</span>
      </div>
      <div v-if="loadFailed" class="md3-body-small" style="color: rgb(var(--v-theme-on-surface-variant))">
        加载失败，请刷新页面重试
      </div>
      <div v-else-if="loaded && totalQuota === 0" class="md3-body-small" style="color: rgb(var(--v-theme-on-surface-variant))">
        无可用额度（无启用账号）
      </div>
      <div class="split-legend" v-else-if="rows.length">
        <div class="legend-item" v-for="r in rows" :key="r.id">
          <span class="dot" :class="r.dotClass" />
          <div>
            <div class="md3-label-medium legend-name">{{ r.name }} 号</div>
            <div class="md3-title-large legend-val">{{ r.unknown ? '—' : r.used.toLocaleString() }}</div>
            <div class="md3-body-small legend-pct">{{ r.unknown ? '未知' : `${r.pctOfAccount}%` }} · 剩余 {{ r.unknown ? '—' : Math.max(0, quotaPerAccount - r.used).toLocaleString() }}</div>
          </div>
        </div>
      </div>
      <div v-else class="md3-body-small" style="color: rgb(var(--v-theme-on-surface-variant))">
        {{ loaded ? '暂无用量数据' : '加载中…' }}
      </div>
      <v-divider class="my-3" />
      <div class="md3-body-medium" style="color: rgb(var(--v-theme-on-surface))">
        存活节点 {{ alive ?? '—' }} / {{ total ?? '—' }} · 探测与实际流量共用配额
      </div>
    </div>
  </v-card>
</template>

<style scoped>
.card-head {
  display: flex;
  align-items: center;
  padding: 20px 20px 0;
  color: rgb(var(--v-theme-on-surface));
}
.card-body {
  padding: 16px 20px 20px;
}
.split-bar {
  display: flex;
  height: 12px;
  border-radius: 6px;
  overflow: hidden;
  background: rgb(var(--v-theme-surface-container-high));
}
.split-seg {
  transition: width 0.4s ease;
}
.split-airport {
  background: rgb(var(--v-theme-primary));
}
.split-free {
  background: rgb(var(--v-theme-tertiary));
}
.bar-axis {
  display: flex;
  justify-content: space-between;
  margin-top: 4px;
  color: rgb(var(--v-theme-on-surface-variant));
}
.split-legend {
  display: flex;
  gap: 32px;
  margin-top: 20px;
}
.legend-item {
  display: flex;
  gap: 10px;
  align-items: flex-start;
}
.dot {
  width: 12px;
  height: 12px;
  border-radius: 50%;
  margin-top: 4px;
  flex-shrink: 0;
}
.dot-airport {
  background: rgb(var(--v-theme-primary));
}
.dot-free {
  background: rgb(var(--v-theme-tertiary));
}
.legend-name {
  color: rgb(var(--v-theme-on-surface-variant));
}
.legend-val {
  font-weight: 500;
  color: rgb(var(--v-theme-on-surface));
  line-height: 1.2;
}
.legend-pct {
  color: rgb(var(--v-theme-on-surface-variant));
}
.total-row {
  display: flex;
  justify-content: space-between;
  color: rgb(var(--v-theme-on-surface));
}
.total-label {
  color: rgb(var(--v-theme-on-surface-variant));
}
.total-val {
  font-weight: 500;
}

</style>
