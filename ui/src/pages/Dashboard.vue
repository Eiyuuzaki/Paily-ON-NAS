<script setup lang="ts">
import { ref, computed, onMounted, onUnmounted } from 'vue'
import { useDisplay } from 'vuetify'
import { getStats } from '../api/stats'
import {
  getFailReasons,
  getHealthTrend,
  getPathCoverage,
  type FailReasonsResponse,
  type HealthTrendResponse,
  type PathCoverage,
} from '../api/observability'
import { getExtAccess } from '../api/extaccess'
import { getTrafficStats, type TrafficStatsResponse, type TrafficRange } from '../api/traffic'
import { copyText } from '../utils/clipboard'
import { formatPublicHostForUrl } from '../utils/share'
import TrafficSetupGuide from '../components/TrafficSetupGuide.vue'
import DashboardObservability from '../components/DashboardObservability.vue'
import DashboardOverview from '../components/DashboardOverview.vue'
import DashboardTraffic from '../components/DashboardTraffic.vue'
import DashboardSubscriptions from '../components/DashboardSubscriptions.vue'
import type { EChartsOption } from 'echarts'
import { errMsg } from '../utils/error'
import { notify } from '../utils/notify'
import { buildFailOption, buildTrendOption } from '../utils/observabilityOptions'
import { useOneShot } from '../utils/oneShot'
import { linkBase } from '../utils/apiBase'

const oneShot = useOneShot()

// 宽屏用 dialog 承载接入指引（避免展开面板把同 grid 行的卡片拉长），
// 窄屏是单列布局，用 accordion 就地展开。
const { mdAndUp } = useDisplay()
const isWide = computed(() => mdAndUp.value)

const trafficHelpOpen = ref(false)

// 流量统计范围：今天 / 近 7 天 / 近 30 天 / 全部
const trafficRange = ref<TrafficRange>('day')
const rangeOptions: { title: string; value: TrafficRange }[] = [
  { title: '今天', value: 'day' },
  { title: '近 7 天', value: 'week' },
  { title: '近 30 天', value: 'month' },
  { title: '全部', value: 'all' },
]

interface Stats {
  totalNodes: number | null
  aliveNodes: number | null
  totalSources: number | null
  deadSources: number | null
}

const stats = ref<Stats>({
  totalNodes: null,
  aliveNodes: null,
  totalSources: null,
  deadSources: null,
})
const traffic = ref<TrafficStatsResponse | null>(null)
const loading = ref(true)
const trafficLoading = ref(true)
// 失败和「确实没流量」在页面上长得一样，都会落到空状态。
// 分开记录，才能让空状态说明自己是哪一种。
const trafficError = ref('')
const obsError = ref('')

const copiedKey = ref<string | null>(null)

const extToken = ref('')
const extRequireToken = ref(false)
const extAccessReady = ref(false)
const linkMode = ref<'lan' | 'public'>('lan')
// 公网域名来自 extaccess 配置（界面「公网域名」输入框），不再写死：
// 写死的那一份在域名被封后就成了死链，而界面上明明可以改。
const publicHost = ref('')
// R16 E-2: mirror ExtAccessCard — public mode without a public host
// must warn instead of silently serving LAN links under a 公网 label.
const publicMissing = computed(() => linkMode.value === 'public' && extAccessReady.value && !publicHost.value.trim())
// The core reports the LAN port it listens on; it was a literal here.
const lanPort = ref(21380)
const lanViaUI = ref<boolean>()
const lanBind = ref('')

// 订阅链接带访问 token：无 token 的链接在开启鉴权后是 401 死链
const subscriptionDisabled = computed(() =>
  extAccessReady.value && !extToken.value && extRequireToken.value,
)
const subscriptions = computed(() => {
  // Not loaded / load failed / public mode without a host: render no
  // links at all instead of token-less, stale-token or wrong-mode LAN
  // URLs that can still be selected and copied by hand (reaudit5 L1/L2).
  if (!extAccessReady.value || subscriptionDisabled.value || publicMissing.value) return []
  const q = extToken.value ? `?token=${encodeURIComponent(extToken.value)}` : ''
  // 公网模式用后端配置的域名；没配就退回局域网地址，避免拼出死链
  const configured = publicHost.value.trim()
  const lanBase = linkBase(lanPort.value, lanViaUI.value, lanBind.value)
  const base = linkMode.value === 'public' && configured
    ? `https://${formatPublicHostForUrl(configured)}`
    : lanBase
  return [
    { key: 'clash', label: 'Clash', url: `${base}/clash${q}`, desc: 'Clash / Mihomo YAML', icon: 'mdi-shield-half-full' },
    { key: 'singbox', label: 'Sing-box', url: `${base}/singbox${q}`, desc: 'Sing-box JSON', icon: 'mdi-cube-outline' },
    { key: 'base64', label: 'Base64', url: `${base}/base64${q}`, desc: '通用 Base64 订阅', icon: 'mdi-code-braces' },
  ]
})

let extAccessSeq = 0

async function loadExtToken() {
  const seq = ++extAccessSeq
  extAccessReady.value = false
  try {
    const info = (await getExtAccess({ suppressGlobalError: true })).data
    if (seq !== extAccessSeq) return
    extToken.value = info?.token ?? ''
    extRequireToken.value = info?.require_token ?? false
    // 同一份响应里已经带了 public_host，之前只取了 token，公网链接便一直
    // 用硬编码域名——界面上改了「公网域名」这里也不会变。
    publicHost.value = info?.public_host ?? ''
    lanPort.value = info?.lan_port ?? lanPort.value
    lanViaUI.value = info?.lan_via_ui
    lanBind.value = info?.lan_bind ?? ''
    extAccessReady.value = true
  } catch (e) {
    if (seq !== extAccessSeq) return
    console.warn('[Dashboard] extaccess token failed')
    notify('外部访问配置加载失败，订阅链接暂不可用', 'error')
  }
}

// MD3：使用不同容器色阶区分，而不是四种高饱和糖果色
const overview = computed(() => [
  {
    title: '节点总数',
    value: stats.value.totalNodes,
    icon: 'mdi-server-network',
    container: 'primary-container',
    onContainer: 'on-primary-container',
  },
  {
    title: '存活节点',
    value: stats.value.aliveNodes,
    icon: 'mdi-heart-pulse',
    container: 'success-container',
    onContainer: 'success',
  },
  {
    title: '来源总数',
    value: stats.value.totalSources,
    icon: 'mdi-link-variant',
    container: 'tertiary-container',
    onContainer: 'on-tertiary-container',
  },
  {
    title: '死亡来源',
    value: stats.value.deadSources,
    icon: 'mdi-link-variant-off',
    container: 'surface-container-high',
    onContainer: 'on-surface-variant',
  },
])

// Null until both counts are known (and for a genuinely empty pool,
// where the ratio is undefined): a failed first stats load must not
// render as a red 0% (UI-6). All-dead with nodes present stays 0%.
const aliveRatio = computed<number | null>(() => {
  const t = stats.value.totalNodes
  const a = stats.value.aliveNodes
  if (t == null || a == null || t === 0) return null
  return Math.round((a / t) * 100)
})

const ratioColor = computed(() =>
  aliveRatio.value == null
    ? 'surface-container-high'
    : aliveRatio.value >= 50 ? 'success' : aliveRatio.value >= 20 ? 'warning' : 'error',
)

const trafficSplit = computed(() => {
  const list = traffic.value?.sources || []
  let unknown = 0
  let airport = 0
  let free = 0
  for (const s of list) {
    const total = s.upload + s.download
    if (s.source_deleted || s.priority == null) unknown += total
    else if (s.priority === 0) free += total
    else if (s.priority >= 1) airport += total
    else unknown += total
  }
  const sum = airport + free + unknown
  const airportShare = sum ? 100 * airport / sum : 0
  const freeShare = sum ? 100 * free / sum : 0
  const unknownShare = sum ? 100 * unknown / sum : 0
  const raw = [airport, free, unknown].map(value => sum ? 100 * value / sum : 0)
  const rounded = raw.map(Math.floor)
  const deficit = sum ? 100 - rounded.reduce((total, value) => total + value, 0) : 0
  const ranked = raw
    .map((value, index) => ({ index, remainder: value - Math.floor(value) }))
    .sort((a, b) => b.remainder - a.remainder || a.index - b.index)
  for (let i = 0; i < deficit; i++) rounded[ranked[i].index]++
  return {
    airport, free, unknown,
    airportPct: rounded[0],
    freePct: rounded[1],
    unknownPct: rounded[2],
    airportShare, freeShare, unknownShare,
    hasData: sum > 0,
  }
})

async function copyUrl(key: string, url: string) {
  if (!url) return
  const ok = await copyText(url)
  if (ok) {
    copiedKey.value = key
    oneShot(() => (copiedKey.value = null), 1600)
  } else {
    // Clipboard denied / insecure origin: silence read as success (R12).
    notify('复制失败，请手动复制', 'error')
  }
}

// Each of these three is guarded separately: they load independent panels, and two
// of them are re-run when the user switches a time range. Without the guard a slow
// response for the old range lands after the new one and the panel shows numbers
// that belong to a different range than the one selected.
let statsSeq = 0
let trafficSeq = 0
let obsSeq = 0

async function fetchStats() {
  const mySeq = ++statsSeq
  loading.value = true
  try {
    const res = await getStats()
    if (mySeq !== statsSeq) return
    stats.value.totalNodes = res.data.total_nodes
    stats.value.aliveNodes = res.data.alive_nodes
    stats.value.totalSources = res.data.total_sources
    stats.value.deadSources = res.data.dead_sources
  } catch (e) {
    // Without this the cards stayed at "—" and the failure was an unhandled
    // rejection: the page looked like an empty database, not a failed read.
    if (mySeq === statsSeq) {
      console.warn('[Dashboard] stats failed', e)
      notify('概览统计加载失败：' + errMsg(e), 'error')
    }
  } finally {
    if (mySeq === statsSeq) loading.value = false
  }
}

async function fetchTraffic() {
  const mySeq = ++trafficSeq
  trafficLoading.value = true
  try {
    const res = await getTrafficStats(trafficRange.value)
    if (mySeq !== trafficSeq) return
    traffic.value = res.data
    trafficError.value = ''
  } catch (e: unknown) {
    if (mySeq !== trafficSeq) return
    traffic.value = null
    trafficError.value = errMsg(e)
    console.warn('[Dashboard] traffic stats failed', e)
  } finally {
    if (mySeq === trafficSeq) trafficLoading.value = false
  }
}

// 切换范围时重新拉取。空值已在 DashboardTraffic 发事件前过滤。
function onRangeChange() {
  fetchTraffic()
}

// ── 可观测性（失败原因分布 / 池子健康趋势）──────────────────────
const obsHours = ref(48)
const obsRanges = [
  { title: '24h', value: 24 },
  { title: '48h', value: 48 },
  { title: '7天', value: 168 },
]
const obsLoading = ref(true)
const failData = ref<FailReasonsResponse | null>(null)
const trendData = ref<HealthTrendResponse | null>(null)

async function fetchObservability() {
  const mySeq = ++obsSeq
  obsLoading.value = true
  try {
    const [f, t] = await Promise.allSettled([
      getFailReasons(obsHours.value),
      getHealthTrend(obsHours.value),
    ])
    if (mySeq !== obsSeq) return
    const errors: string[] = []
    if (f.status === 'fulfilled') failData.value = f.value.data
    else { failData.value = null; errors.push(errMsg(f.reason)) }
    if (t.status === 'fulfilled') trendData.value = t.value.data
    else { trendData.value = null; errors.push(errMsg(t.reason)) }
    obsError.value = errors.join('；')
    if (errors.length) console.warn('[Dashboard] observability partial failure', errors)
  } finally {
    if (mySeq === obsSeq) obsLoading.value = false
  }
}

const failOption = computed<EChartsOption>(() => buildFailOption(failData.value))
const trendOption = computed<EChartsOption>(() => buildTrendOption(trendData.value))

// 通路验证覆盖率：回答「这个节点为什么没证据还在分发」。
const coverage = ref<PathCoverage | null>(null)
const coverageError = ref('')
const coverageLoading = ref(true)
let coverageSeq = 0
async function fetchCoverage() {
  const mySeq = ++coverageSeq
  coverageLoading.value = true
  try {
    const res = await getPathCoverage()
    if (mySeq !== coverageSeq) return
    coverage.value = res.data
    coverageError.value = ''
  } catch (e) {
    if (mySeq !== coverageSeq) return
    console.warn('[Dashboard] coverage failed', e)
    coverageError.value = errMsg(e)
  } finally {
    if (mySeq === coverageSeq) coverageLoading.value = false
  }
}

// 刷新按钮覆盖页面上全部面板，避免用户以为整页已是最新而实际只刷了一半。
const refreshKey = ref(0)
const quotaLoading = ref(false)

function refreshAll() {
  refreshKey.value++
  void loadExtToken()
  fetchStats()
  fetchTraffic()
  fetchObservability()
  fetchCoverage()
}
const anyLoading = computed(
  () => loading.value || trafficLoading.value || obsLoading.value || coverageLoading.value || quotaLoading.value,
)

function onSourceEntityChanged(e: Event) {
  if ((e as CustomEvent).detail?.kind === 'source') fetchStats()
}
onMounted(() => {
  fetchStats()
  fetchTraffic()
  fetchObservability()
  fetchCoverage()
  loadExtToken()
  window.addEventListener('paily-entity-changed', onSourceEntityChanged)
})
onUnmounted(() => window.removeEventListener('paily-entity-changed', onSourceEntityChanged))
</script>

<template>
  <div>
    <!-- 页头 -->
    <div class="page-head">
      <div>
        <h1 class="md3-headline-small page-title">仪表盘</h1>
        <p class="md3-body-medium page-sub">节点池健康度与订阅分发概览</p>
      </div>
      <v-btn
        icon="mdi-refresh"
        variant="flat"
        class="bg-surface-container-high"
        :loading="anyLoading"
        @click="refreshAll"
      />
    </div>

    <DashboardOverview
      :cards="overview"
      :loading="loading"
    />

    <DashboardTraffic
      :stats="stats"
      :alive-ratio="aliveRatio"
      :ratio-color="ratioColor"
      :traffic="traffic"
      :traffic-split="trafficSplit"
      :traffic-loading="trafficLoading"
      :traffic-error="trafficError"
      :traffic-range="trafficRange"
      :range-options="rangeOptions"
      :is-wide="isWide"
      :refresh-key="refreshKey"
      @quota-loading="quotaLoading = $event"
      @update:range="(v: TrafficRange) => { trafficRange = v; onRangeChange() }"
      @update:traffic-help-open="(v: boolean) => { trafficHelpOpen = v }"
    />

    <v-alert v-if="subscriptionDisabled" type="error" density="compact" variant="tonal" class="mb-4">
      未设置订阅 Token 且已开启强制鉴权：订阅已禁用（链接返回 401）。请到「格式配置」页的外网访问卡片保存或生成令牌。
    </v-alert>

    <DashboardSubscriptions
      :subscriptions="subscriptions"
      :mode="linkMode"
      :copied-key="copiedKey"
      :export-ready="extAccessReady"
      :public-missing="publicMissing"
      @update:mode="(v: 'lan' | 'public') => { linkMode = v }"
      @copy="copyUrl"
    />

    <!-- 可观测性：覆盖率 / 失败原因 / 健康趋势。页面负责取数，图表配置在 utils/observabilityOptions.ts，组件只负责呈现。 -->
    <DashboardObservability
      :coverage="coverage"
      :coverage-error="coverageError"
      :fail-data="failData"
      :trend-data="trendData"
      :obs-error="obsError"
      :obs-loading="obsLoading"
      :obs-hours="obsHours"
      :obs-ranges="obsRanges"
      :fail-option="failOption"
      :trend-option="trendOption"
      @update:hours="(v: number) => { obsHours = v; fetchObservability() }"
    />

    <!-- 订阅用量统计说明（宽屏用 dialog，避免把同 grid 行的卡片拉长） -->
    <v-dialog v-model="trafficHelpOpen" max-width="560" scrollable>
      <v-card rounded="xl">
        <v-card-title class="d-flex align-center">
          <v-icon icon="mdi-information-outline" size="20" class="mr-2" color="primary" />
          订阅用量统计说明
          <v-spacer />
          <v-btn icon="mdi-close" variant="text" size="small" @click="trafficHelpOpen = false" />
        </v-card-title>
        <v-divider />
        <v-card-text>
          <TrafficSetupGuide />
        </v-card-text>
        <v-divider />
        <v-card-actions>
          <v-spacer />
          <v-btn color="primary" variant="flat" @click="trafficHelpOpen = false">知道了</v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>
  </div>
</template>

<style scoped>
.page-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 16px;
  flex-wrap: wrap;
  margin-bottom: 24px;
}
.page-title {
  font-size: 24px;
  line-height: 32px;
  font-weight: 400;
  margin: 0;
  letter-spacing: 0;
  color: rgb(var(--v-theme-on-surface));
}
.page-sub {
  font-size: 14px;
  line-height: 20px;
  margin: 4px 0 0;
  color: rgb(var(--v-theme-on-surface-variant));
}
</style>
