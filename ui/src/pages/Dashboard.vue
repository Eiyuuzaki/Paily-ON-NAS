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
import {
  getFailReasons,
  getHealthTrend,
  REASON_LABELS,
  type FailReasonsResponse,
  type HealthTrendResponse,
} from '../api/observability'
import type { EChartsOption } from 'echarts'
import { errMsg } from '../utils/error'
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

// The layout owns the snackbar; pages raise events into it (same contract the
// other pages use). Needed here because three loads used to fail silently.
function notify(text: string, color: 'error' | 'success' = 'success') {
  window.dispatchEvent(new CustomEvent('paily-notify', { detail: { text, color } }))
}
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

    <!-- 概览：MD3 容器色块 -->
    <div class="overview-grid">
      <v-card
        v-for="c in overview"
        :key="c.title"
        class="overview-card"
        :class="`bg-${c.container}`"
        flat
        rounded="xl"
      >
        <div class="overview-inner">
          <!-- 用内联 CSS 变量着色，避免 v-icon 的 color prop 走不到 on-* token -->
          <v-icon
            :icon="c.icon"
            size="28"
            class="overview-icon"
            :style="{ color: `rgb(var(--v-theme-${c.onContainer}))` }"
          />
          <div>
            <div
              class="overview-label md3-label-medium"
              :style="{ color: `rgb(var(--v-theme-${c.onContainer}))` }"
            >
              {{ c.title }}
            </div>
            <div
              class="overview-value md3-headline-large"
              :style="{ color: `rgb(var(--v-theme-${c.onContainer}))` }"
            >
              {{ loading ? '—' : (c.value ?? '—') }}
            </div>
          </div>
        </div>

      </v-card>
    </div>

    <!-- 健康度 + 流量 -->
    <div class="detail-grid">
      <v-card rounded="xl" flat class="bg-surface-container-low">
        <div class="card-head">
          <v-icon icon="mdi-chart-donut" size="20" class="mr-2" style="color: rgb(var(--v-theme-on-surface-variant))" />
          <span class="md3-title-medium">节点存活率</span>
</div>
        <div class="ring-wrap">
          <v-progress-circular
            :model-value="aliveRatio"
            :size="140"
            :width="16"
            :color="ratioColor"
            bg-color="surface-container-high"
          >
            <div class="ring-num md3-headline-medium">{{ aliveRatio }}%</div>
          </v-progress-circular>
          <div class="ring-caption md3-body-small">
            {{ stats.aliveNodes ?? 0 }} / {{ stats.totalNodes ?? 0 }} 个节点存活
          </div>
        </div>
      </v-card>

      <v-card rounded="xl" flat class="bg-surface-container-low">
        <div class="card-head">
          <v-icon icon="mdi-swap-vertical-bold" size="20" class="mr-2" style="color: rgb(var(--v-theme-on-surface-variant))" />
          <span class="md3-title-medium">实际流量统计</span>
          <!--
            宽屏：用图标按钮把接入指引收进 dialog，避免展开面板把卡片撑高、
            进而把同一 grid 行的"节点存活率"卡一起拉长。
            窄屏本来就是单列，用下方 accordion 更直接。
          -->
          <v-tooltip v-if="isWide" text="为什么没有数据？" location="top">
            <template #activator="{ props }">
              <v-btn
                v-bind="props"
                icon="mdi-information-outline"
                variant="text"
                size="x-small"
                density="comfortable"
                class="guide-btn ml-1"
                @click="trafficHelpOpen = true"
              />
            </template>
          </v-tooltip>
          <v-spacer />
          <!-- 时间范围切换：今天 / 近 7 天 / 近 30 天 / 全部 -->
          <v-btn-toggle
            :model-value="trafficRange"
            mandatory
            density="compact"
            variant="text"
            divided
            class="range-toggle md3-label-small"
            @update:model-value="(v: any) => {
              if (!v) return
              trafficRange = v
              onRangeChange(v)
            }"
          >
            <v-btn
              v-for="opt in rangeOptions"
              :key="opt.value"
              :value="opt.value"
              size="x-small"
            >
              {{ opt.title }}
            </v-btn>
          </v-btn-toggle>
        </div>

        <div class="card-body">
          <v-alert v-if="trafficError" type="error" variant="tonal" density="compact" class="mb-2">
            流量统计加载失败：{{ trafficError }}
          </v-alert>
          <template v-if="trafficLoading">
            <v-skeleton-loader type="list-item-two-line" />
          </template>

          <template v-else-if="trafficSplit.hasData">
            <!-- MD3 分段条 -->
            <div class="split-bar">
              <div class="split-seg split-airport" :style="{ width: trafficSplit.airportPct + '%' }" />
              <div class="split-seg split-free" :style="{ width: trafficSplit.freePct + '%' }" />
            </div>

            <div class="split-legend">
              <div class="legend-item">
                <span class="dot dot-airport" />
                <div>
                  <div class="md3-label-medium legend-name">机场节点</div>
                  <div class="md3-title-large legend-val">{{ formatBytes(trafficSplit.airport) }}</div>
                  <div class="md3-body-small legend-pct">{{ trafficSplit.airportPct }}%</div>
                </div>
              </div>
              <div class="legend-item">
                <span class="dot dot-free" />
                <div>
                  <div class="md3-label-medium legend-name">公益节点</div>
                  <div class="md3-title-large legend-val">{{ formatBytes(trafficSplit.free) }}</div>
                  <div class="md3-body-small legend-pct">{{ trafficSplit.freePct }}%</div>
                </div>
              </div>
            </div>

            <v-divider class="my-3" />
            <div class="total-row md3-body-medium">
              <span class="total-label">合计</span>
              <span class="total-val">
                上传 {{ formatBytes(traffic?.total_upload ?? 0) }} · 下载 {{ formatBytes(traffic?.total_download ?? 0) }}
              </span>
            </div>

            <div class="hint md3-body-small">
              仅统计经过 NAS mihomo 的流量。若手机等设备直连节点（订阅模式），这部分流量不计入。
            </div>
          </template>

          <!--
            无数据时的空状态。
            宽屏：只保留一行原因说明，详细步骤收进标题栏 ⓘ 打开的 dialog，
                  卡片高度固定，不会把同行的"节点存活率"卡拉长。
            窄屏：卡片本来就是单列，用 accordion 就地展开更省事。
          -->
          <div v-else-if="!trafficLoading" class="empty-state">
            <v-icon icon="mdi-chart-timeline-variant-shimmer" size="40" class="mb-2" style="color: rgb(var(--v-theme-on-surface-variant))" />
            <div class="md3-body-medium empty-text">暂无流量数据</div>
            <div class="md3-body-small empty-sub">
              {{ trafficConfigured
                ? 'traffic reporter 已在运行，但目前没有流量经过 NAS mihomo。'
                : '未配置 mihomo 接口，traffic reporter 没有启动。' }}
            </div>

            <!-- 窄屏：就地展开 -->
            <v-expansion-panels v-if="!isWide" variant="accordion" class="mt-3 text-left">
              <v-expansion-panel
                :title="trafficConfigured ? '怎么让流量被统计？' : '如何开启流量统计？'"
                elevation="0"
              >
                <v-expansion-panel-text>
                  <TrafficSetupGuide :configured="trafficConfigured" />
                </v-expansion-panel-text>
              </v-expansion-panel>
            </v-expansion-panels>

            <!-- 宽屏：指向标题栏那个 ⓘ -->
            <div v-else class="empty-wide-hint md3-body-small">
              点击标题旁的 <v-icon icon="mdi-information-outline" size="14" class="mx-1" /> 查看接入方法
            </div>
          </div>
        </div>
      </v-card>

      <CFQuotaCard />
    </div>

    <!-- 订阅链接 -->
    <v-card rounded="xl" flat class="bg-surface-container-low mt-4">
      <div class="card-head">
        <v-icon icon="mdi-link-variant" size="20" class="mr-2" style="color: rgb(var(--v-theme-on-surface-variant))" />
        <span class="md3-title-medium">订阅链接</span>
        <v-spacer />
        <v-btn-toggle v-model="linkMode" mandatory density="compact" variant="outlined" color="primary">
          <v-btn value="lan" size="small">局域网</v-btn>
          <v-btn value="public" size="small">公网</v-btn>
        </v-btn-toggle>
      </div>
      <div class="card-body">
        <div class="sub-grid">
          <v-card
            v-for="sub in subscriptions"
            :key="sub.key"
            variant="flat"
            rounded="lg"
            class="sub-card bg-surface-container-lowest"
          >
            <div class="sub-inner">
              <div class="sub-top">
                <v-icon :icon="sub.icon" size="20" color="primary" />
                <span class="md3-title-small sub-name">{{ sub.label }}</span>
              </div>
              <div class="md3-body-small sub-desc">{{ sub.desc }}</div>
              <div class="mono sub-url url-hidden">{{ sub.url }}</div>
              <v-btn
                block
                variant="flat"
                color="primary"
                size="small"
                :prepend-icon="copiedKey === sub.key ? 'mdi-check' : 'mdi-content-copy'"
                class="mt-3"
                @click="copyUrl(sub.key, sub.url)"
              >
                {{ copiedKey === sub.key ? '已复制' : '复制链接' }}
              </v-btn>
            </div>
          </v-card>
        </div>
      </div>
    </v-card>
        <!-- 可观测性：失败原因分布 + 池子健康趋势（数据来自 checker 每轮结果） -->
    <div class="obs-grid">
      <v-card rounded="xl" flat class="bg-surface-container-low">
        <div class="card-head">
          <span class="md3-title-medium">通路验证覆盖率</span>
        </div>
        <div class="card-body">
          <v-alert v-if="coverageError" type="error" variant="tonal" density="compact" class="mb-2">
            覆盖率加载失败：{{ coverageError }}
          </v-alert>
          <template v-if="coverage">
            <div class="d-flex flex-wrap ga-6">
              <div>
                <div class="text-caption text-disabled">已验证</div>
                <div class="md3-headline-small">{{ coverage.verified }}</div>
                <div class="text-caption text-disabled">共 {{ coverage.alive }} 存活</div>
              </div>
              <div>
                <div class="text-caption text-disabled">未验证</div>
                <div class="md3-headline-small" :class="coverage.unverified > 0 ? 'text-warning' : ''">
                  {{ coverage.unverified }}
                </div>
                <div class="text-caption text-disabled">无证据仍在分发</div>
              </div>
              <div>
                <div class="text-caption text-disabled">通路失败</div>
                <div class="md3-headline-small" :class="coverage.failed > 0 ? 'text-error' : ''">
                  {{ coverage.failed }}
                </div>
                <div class="text-caption text-disabled">已从订阅剔除</div>
              </div>
              <div>
                <div class="text-caption text-disabled">强制补测门槛</div>
                <div class="md3-headline-small">{{ coverage.unverified_min_score_pct }}%</div>
                <div class="text-caption text-disabled">未验证且分数高于此值会被塞进下一轮</div>
              </div>
            </div>
            <v-progress-linear
              class="mt-4"
              :model-value="coverage.alive ? Math.round(coverage.verified / coverage.alive * 100) : 0"
              height="8"
              rounded
              color="primary"
            />
            <div class="text-caption text-disabled mt-1">
              覆盖率 {{ coverage.alive ? Math.round(coverage.verified / coverage.alive * 100) : 0 }}%
              · 24 小时内测过 {{ coverage.checked_last_24h }} 个
            </div>
          </template>
          <div v-else class="obs-empty">加载中…</div>
        </div>
      </v-card>
      <v-card rounded="xl" flat class="bg-surface-container-low">
        <div class="card-head">
          <span class="md3-title-medium">失败原因分布</span>
          <v-spacer />
          <span v-if="failData" class="md3-label-small text-disabled mr-2">
            {{ failData.total_failures }} 次判死
          </span>
          <v-btn-toggle
            :model-value="obsHours"
            mandatory
            density="compact"
            variant="text"
            divided
            class="range-toggle md3-label-small"
            @update:model-value="(v: any) => { obsHours = Number(v); fetchObservability() }"
          >
            <v-btn v-for="opt in obsRanges" :key="opt.value" :value="opt.value" size="x-small">
              {{ opt.title }}
            </v-btn>
          </v-btn-toggle>
        </div>
        <div class="card-body">
          <v-alert v-if="obsError" type="error" variant="tonal" density="compact" class="mb-2">
            失败原因分布加载失败：{{ obsError }}
          </v-alert>
          <template v-if="obsLoading">
            <v-skeleton-loader type="image" height="240" />
          </template>
          <template v-else-if="failData && failData.reasons.length">
            <ObservabilityChart :option="failOption" />
          </template>
          <div v-else class="obs-empty">暂无失败记录，测活轮次跑完自动出现</div>
        </div>
      </v-card>
      <v-card rounded="xl" flat class="bg-surface-container-low">
        <div class="card-head">
          <span class="md3-title-medium">池子健康趋势</span>
</div>
        <div class="card-body">
          <v-alert v-if="obsError" type="error" variant="tonal" density="compact" class="mb-2">
            池子健康趋势加载失败：{{ obsError }}
          </v-alert>
          <template v-if="obsLoading">
            <v-skeleton-loader type="image" height="240" />
          </template>
          <template v-else-if="trendData && trendData.runs.length">
            <ObservabilityChart :option="trendOption" />
          </template>
          <div v-else class="obs-empty">还没有 check 轮次记录</div>
        </div>
      </v-card>
    </div>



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


/* ── 概览卡片 ── */
.overview-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
  gap: 16px;
}
.overview-card {
  transition: transform 0.15s ease;
}
.overview-card:hover {
  transform: translateY(-2px);
}
.overview-inner {
  display: flex;
  align-items: center;
  gap: 16px;
  padding: 20px;
}
.overview-icon {
  opacity: 0.9;
  flex-shrink: 0;
}
.overview-label {
  margin-bottom: 2px;
}
.overview-value {
  font-weight: 500;
  line-height: 1.1;
}

/* ── 详情两列 ── */
.detail-grid {
  display: grid;
  grid-template-columns: 1fr 1.4fr 1fr;
  gap: 16px;
  margin-top: 16px;
}
@media (max-width: 1200px) {
  .detail-grid {
    grid-template-columns: 1fr 1.4fr;
  }
  .detail-grid > :nth-child(3) {
    grid-column: 1 / -1;
  }
}
@media (max-width: 960px) {
  .detail-grid {
    grid-template-columns: 1fr;
  }
}
.card-head {
  display: flex;
  align-items: center;
  padding: 20px 20px 0;
  color: rgb(var(--v-theme-on-surface));
}
.card-body {
  padding: 16px 20px 20px;
}

/* ── 存活率环 ── */
.ring-wrap {
  display: flex;
  flex-direction: column;
  align-items: center;
  padding: 20px 20px 28px;
}
.ring-num {
  font-weight: 500;
  color: rgb(var(--v-theme-on-surface));
}
.ring-caption {
  margin-top: 14px;
  color: rgb(var(--v-theme-on-surface-variant));
}

/* ── 流量分段条 ── */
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
.hint {
  margin-top: 12px;
  padding: 10px 12px;
  border-radius: 8px;
  background: rgb(var(--v-theme-surface-container));
  color: rgb(var(--v-theme-on-surface-variant));
  line-height: 1.5;
}

/* 时间范围切换：紧凑一点，不要抢标题的视觉重量 */
.range-toggle {
  border: 1px solid rgba(var(--v-theme-outline-variant), 0.8);
  border-radius: 8px;
  overflow: hidden;
}
.range-toggle :deep(.v-btn) {
  border-radius: 0 !important;
  text-transform: none;
  letter-spacing: 0;
  min-width: 0;
  padding-inline: 10px;
}

/* ── 空状态 ── */
.empty-state {
  display: flex;
  flex-direction: column;
  align-items: center;
  padding: 28px 12px;
  text-align: center;
}
.empty-text {
  color: rgb(var(--v-theme-on-surface));
  font-weight: 500;
}
.empty-sub {
  margin-top: 4px;
  color: rgb(var(--v-theme-on-surface-variant));
}

/* ── 可观测性卡片 ── */
.obs-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(360px, 1fr));
  gap: 16px;
  margin-top: 16px;
}
.obs-empty {
  height: 240px;
  display: flex;
  align-items: center;
  justify-content: center;
  color: rgb(var(--v-theme-on-surface-variant));
  font-size: 13px;
}

/* ── 流量统计配置指引 ── */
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

/* ── 订阅卡 ── */
.sub-url.url-hidden {
  filter: blur(5px);
  transition: filter 0.15s ease;
}
.sub-card:hover .sub-url.url-hidden {
  filter: none;
}

.sub-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(240px, 1fr));
  gap: 12px;
}
.sub-card {
  border: 1px solid rgb(var(--v-theme-outline-variant));
}
.sub-inner {
  padding: 16px;
}
.sub-top {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 4px;
}
.sub-name {
  color: rgb(var(--v-theme-on-surface));
}
.sub-desc {
  color: rgb(var(--v-theme-on-surface-variant));
  margin-bottom: 8px;
}
.sub-url {
  color: rgb(var(--v-theme-primary));
  word-break: break-all;
  line-height: 1.5;
  font-size: 12px;
}
</style>
