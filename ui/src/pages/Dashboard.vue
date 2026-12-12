<script setup lang="ts">
import { ref, computed, onMounted, defineAsyncComponent } from 'vue'
import { useDisplay } from 'vuetify'
import { getStats } from '../api/stats'
import { getPathCoverage, type PathCoverage } from '../api/observability'
import { getExtAccess } from '../api/extaccess'
import { getTrafficStats, type TrafficStatsResponse, type TrafficRange } from '../api/traffic'
import { formatBytes } from '../utils/format'
import { copyText } from '../utils/clipboard'
import TrafficSetupGuide from '../components/TrafficSetupGuide.vue'
import CFQuotaCard from '../components/CFQuotaCard.vue'
import DashboardObservability from '../components/DashboardObservability.vue'
import DashboardOverview from '../components/DashboardOverview.vue'
import DashboardTraffic from '../components/DashboardTraffic.vue'
import DashboardSubscriptions from '../components/DashboardSubscriptions.vue'
import {
  getFailReasons,
  getHealthTrend,
  REASON_LABELS,
  type FailReasonsResponse,
  type HealthTrendResponse,
} from '../api/observability'
import type { EChartsOption } from 'echarts'
import { errMsg } from '../utils/error'
import { notify } from '../utils/notify'
import { useOneShot } from '../utils/oneShot'

const oneShot = useOneShot()
const ObservabilityChart = defineAsyncComponent(() => import('../components/ObservabilityChart.vue'))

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
// axios 的 e.message 只是 "Request failed with status code NNN"，后端真正的原因在
// response.data.error；和其他页面的 errMsg() 取法一致。

const copiedKey = ref<string | null>(null)

const extToken = ref('')
const linkMode = ref<'lan' | 'public'>('lan')
// 公网域名来自 extaccess 配置（界面「公网域名」输入框），不再写死：
// 写死的那一份在域名被封后就成了死链，而界面上明明可以改。
const publicHost = ref('')
// The core reports the LAN port it listens on; it was a literal here.
const lanPort = ref(21380)

// 订阅链接带访问 token：无 token 的链接在开启鉴权后是 401 死链
const subscriptions = computed(() => {
  const q = extToken.value ? `?token=${encodeURIComponent(extToken.value)}` : ''
  // 公网模式用后端配置的域名；没配就退回局域网地址，避免拼出死链
  const configured = publicHost.value.trim()
  const lanBase = `${window.location.protocol}//${window.location.hostname}:${lanPort.value}`
  const base = linkMode.value === 'public' && configured
    ? `https://${configured.split('://').pop()}`
    : lanBase
  return [
    { key: 'clash', label: 'Clash', url: `${base}/clash${q}`, desc: 'Clash / Mihomo YAML', icon: 'mdi-shield-half-full' },
    { key: 'singbox', label: 'Sing-box', url: `${base}/singbox${q}`, desc: 'Sing-box JSON', icon: 'mdi-cube-outline' },
    { key: 'base64', label: 'Base64', url: `${base}/base64${q}`, desc: '通用 Base64 订阅', icon: 'mdi-code-braces' },
  ]
})

async function loadExtToken() {
  try {
    const info = (await getExtAccess()).data
    extToken.value = info?.token ?? ''
    // 同一份响应里已经带了 public_host，之前只取了 token，公网链接便一直
    // 用硬编码域名——界面上改了「公网域名」这里也不会变。
    publicHost.value = info.public_host ?? ''
    lanPort.value = info.lan_port ?? lanPort.value
  } catch (e) {
    console.warn('[Dashboard] extaccess token', e)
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

const aliveRatio = computed(() => {
  const t = stats.value.totalNodes || 0
  const a = stats.value.aliveNodes || 0
  return t > 0 ? Math.round((a / t) * 100) : 0
})

const ratioColor = computed(() =>
  aliveRatio.value >= 50 ? 'success' : aliveRatio.value >= 20 ? 'warning' : 'error',
)

const trafficSplit = computed(() => {
  const list = traffic.value?.sources || []
  let airport = 0
  let free = 0
  for (const s of list) {
    const total = s.upload + s.download
    if (s.priority >= 1) airport += total
    else free += total
  }
  const sum = airport + free
  return {
    airport,
    free,
    airportPct: sum > 0 ? Math.round((airport / sum) * 100) : 0,
    freePct: sum > 0 ? Math.round((free / sum) * 100) : 0,
    hasData: sum > 0,
  }
})

// 后端是否配了 MIHOMO_API_URL。用于在空状态下给出正确的排查方向：
// 没配置要改 .env 重启 core，配了但没数据要把设备代理指过来。
const trafficConfigured = computed(() => traffic.value?.mihomo_configured ?? false)

async function copyUrl(key: string, url: string) {
  const ok = await copyText(url)
  if (ok) {
    copiedKey.value = key
    oneShot(() => (copiedKey.value = null), 1600)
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

// 切换范围时重新拉取。用 v-btn-toggle 的 model-value 变化触发。
function onRangeChange(v: unknown) {
  if (!v) return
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
    const [f, t] = await Promise.all([
      getFailReasons(obsHours.value),
      getHealthTrend(obsHours.value),
    ])
    if (mySeq !== obsSeq) return
    failData.value = f.data
    trendData.value = t.data
    obsError.value = ''
  } catch (e: unknown) {
    if (mySeq !== obsSeq) return
    failData.value = null
    trendData.value = null
    obsError.value = errMsg(e)
    console.warn('[Dashboard] observability failed', e)
  } finally {
    if (mySeq === obsSeq) obsLoading.value = false
  }
}

// MD3 容器色对应的固定 hex（echarts 不识别 vuetify token）
const OBS_COLORS = { primary: '#6750A4', error: '#B3261E', warn: '#F9AE3D', success: '#3E9F5B', outline: '#938F99' }

function reasonColor(code: string): string {
  if (code === 'unknown') return OBS_COLORS.outline
  if (code.includes('tls') || code.includes('refused')) return OBS_COLORS.error
  if (code.includes('timeout')) return OBS_COLORS.warn
  return OBS_COLORS.primary
}

const failOption = computed<EChartsOption>(() => {
  const rows = [...(failData.value?.reasons || [])].reverse()
  return {
    tooltip: { trigger: 'axis', axisPointer: { type: 'shadow' } },
    grid: { left: 8, right: 44, top: 8, bottom: 4, containLabel: true },
    xAxis: { type: 'value', splitLine: { lineStyle: { color: 'rgba(147,143,153,0.18)' } }, axisLabel: { show: false } },
    yAxis: {
      type: 'category',
      data: rows.map((r) => REASON_LABELS[r.reason] || r.reason),
      axisLine: { show: false },
      axisTick: { show: false },
      axisLabel: { fontSize: 11 },
    },
    series: [
      {
        type: 'bar',
        barMaxWidth: 14,
        data: rows.map((r) => ({
          value: r.count,
          itemStyle: { color: reasonColor(r.reason), borderRadius: [0, 4, 4, 0] as [number, number, number, number] },
        })),
        label: {
          show: true,
          position: 'right',
          fontSize: 10,
          formatter: (p: any) => {
            const it = rows[p.dataIndex]
            return it && it.pct > 0 ? `${it.pct}%` : ''
          },
        },
      },
    ],
  }
})

const trendOption = computed<EChartsOption>(() => {
  const runs = trendData.value?.runs || []
  return {
    tooltip: { trigger: 'axis' },
    legend: { data: ['存活率', 'P50 延迟'], top: 0, itemWidth: 14, textStyle: { fontSize: 11 } },
    grid: { left: 8, right: 8, top: 30, bottom: 4, containLabel: true },
    xAxis: {
      type: 'category',
      data: runs.map((r) =>
        new Date(r.completed_at).toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit' })
      ),
      axisLabel: { fontSize: 10 },
    },
    yAxis: [
      { type: 'value', max: 100, axisLabel: { formatter: '{value}%', fontSize: 10 }, splitLine: { lineStyle: { color: 'rgba(147,143,153,0.18)' } } },
      { type: 'value', axisLabel: { formatter: '{value}ms', fontSize: 10 }, splitLine: { show: false } },
    ],
    series: [
      { name: '存活率', type: 'line', smooth: true, symbolSize: 4, data: runs.map((r) => r.alive_pct), lineStyle: { color: OBS_COLORS.success }, itemStyle: { color: OBS_COLORS.success } },
      { name: 'P50 延迟', type: 'line', yAxisIndex: 1, smooth: true, symbolSize: 4, data: runs.map((r) => r.p50_latency_ms), lineStyle: { color: OBS_COLORS.primary }, itemStyle: { color: OBS_COLORS.primary } },
    ],
  }
})

// 通路验证覆盖率：回答「这个节点为什么没证据还在分发」。
const coverage = ref<PathCoverage | null>(null)
const coverageError = ref('')
async function fetchCoverage() {
  try {
    const res = await getPathCoverage()
    coverage.value = res.data
  } catch (e) {
    // 保留真实错误，便于定位（按项目约定 catch 里不能静默）
    coverageError.value = errMsg(e)
  }
}

onMounted(() => {
  fetchStats()
  fetchTraffic()
  fetchObservability()
  fetchCoverage()
  loadExtToken()
})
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
        :loading="loading"
        @click="fetchStats(); fetchTraffic()"
      />
    </div>

    <DashboardOverview
      :cards="overview"
      :loading="loading"
      :alive-ratio="aliveRatio"
      :ratio-color="ratioColor"
      :alive-nodes="stats.aliveNodes ?? 0"
      :total-nodes="stats.totalNodes ?? 0"
    />

    <DashboardTraffic
      :stats="stats"
      :alive-ratio="aliveRatio"
      :ratio-color="ratioColor"
      :traffic="traffic"
      :traffic-split="trafficSplit"
      :traffic-configured="trafficConfigured"
      :traffic-loading="trafficLoading"
      :traffic-error="trafficError"
      :traffic-range="trafficRange"
      :range-options="rangeOptions"
      :is-wide="isWide"
      :traffic-help-open="trafficHelpOpen"
      @update:range="(v: TrafficRange) => { trafficRange = v; onRangeChange(v) }"
      @update:traffic-help-open="(v: boolean) => { trafficHelpOpen = v }"
    />

    <DashboardSubscriptions
      :subscriptions="subscriptions"
      :mode="linkMode"
      :copied-key="copiedKey"
      @update:mode="(v: 'lan' | 'public') => { linkMode = v }"
      @copy="copyUrl"
    />

        <!-- 可观测性：覆盖率 / 失败原因 / 健康趋势。数据与图表配置仍在页面，组件只负责呈现。 -->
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

    <!-- 流量统计接入指引（宽屏用 dialog，避免把同 grid 行的卡片拉长） -->
    <v-dialog v-model="trafficHelpOpen" max-width="560" scrollable>
      <v-card rounded="xl">
        <v-card-title class="d-flex align-center">
          <v-icon icon="mdi-information-outline" size="20" class="mr-2" color="primary" />
          流量统计接入方法
          <v-spacer />
          <v-btn icon="mdi-close" variant="text" size="small" @click="trafficHelpOpen = false" />
        </v-card-title>
        <v-divider />
        <v-card-text>
          <TrafficSetupGuide :configured="trafficConfigured" />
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

/* 标题栏的 ⓘ：默认弱化，悬停才亮起来，避免抢标题的视觉重量 */
.guide-btn {
  opacity: 0.55;
  transition: opacity 0.15s ease;
}
.guide-btn:hover {
  opacity: 1;
}
/* 宽屏空状态里指向 ⓘ 的那行提示 */
.empty-wide-hint {
  margin-top: 10px;
  display: flex;
  align-items: center;
  justify-content: center;
  color: rgb(var(--v-theme-on-surface-variant));
  opacity: 0.75;
}
.setup-list {
  line-height: 1.7;
}
.setup-list p {
  margin: 0 0 8px;
}
.setup-list code {
  padding: 1px 5px;
  border-radius: 4px;
  background: rgb(var(--v-theme-surface-container-high));
  font-family: ui-monospace, Consolas, monospace;
  font-size: 0.9em;
}
.setup-code {
  margin: 4px 0 10px;
  padding: 10px 12px;
  border-radius: 8px;
  background: rgb(var(--v-theme-surface-container-high));
  font-family: ui-monospace, Consolas, monospace;
  font-size: 11px;
  line-height: 1.6;
  white-space: pre;
  overflow-x: auto;
  text-align: left;
}
.setup-note {
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px solid rgba(var(--v-theme-outline-variant), 0.5);
  color: rgb(var(--v-theme-on-surface-variant));
}
</style>
