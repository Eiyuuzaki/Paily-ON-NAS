<script setup lang="ts">
import { ref, watch } from 'vue'
import TrafficSetupGuide from './TrafficSetupGuide.vue'
import CFQuotaCard from './CFQuotaCard.vue'
import { formatBytes } from '../utils/format'
import type { TrafficRange, TrafficStatsResponse } from '../api/traffic'

export interface TrafficSplit {
  unknown: number
  unknownPct: number
  unknownShare: number
  airport: number
  free: number
  airportPct: number
  freePct: number
  airportShare: number
  freeShare: number
  hasData: boolean
}

function formatTrafficShare(share: number, intPct: number): string { return share === 0 ? '0%' : share < 1 ? '<1%' : `${intPct}%` }

const props = defineProps<{
  stats: { aliveNodes: number | null; totalNodes: number | null }
  aliveRatio: number | null
  ratioColor: string
  traffic: TrafficStatsResponse | null
  trafficSplit: TrafficSplit
  trafficLoading: boolean
  trafficError: string
  trafficRange: TrafficRange
  rangeOptions: { title: string; value: TrafficRange }[]
  isWide: boolean
  refreshKey?: number
}>()

const emit = defineEmits<{
  (e: 'update:range', value: TrafficRange): void
  (e: 'update:traffic-help-open', value: boolean): void
  (e: 'quota-loading', value: boolean): void
}>()

const quotaCard = ref<InstanceType<typeof CFQuotaCard> | null>(null)

watch(() => props.refreshKey, (key, previousKey) => {
  if (key !== previousKey) quotaCard.value?.reload()
})

watch(
  () => quotaCard.value?.loading,
  (value) => emit('quota-loading', Boolean(value)),
  { immediate: true },
)
</script>

<template>
  <div class="detail-grid">
    <v-card rounded="xl" flat class="bg-surface-container-low">
      <div class="card-head">
        <v-icon icon="mdi-chart-donut" size="20" class="mr-2" style="color: rgb(var(--v-theme-on-surface-variant))" />
        <span class="md3-title-medium">节点存活率</span>
      </div>
      <div class="ring-wrap">
        <v-progress-circular
          :model-value="aliveRatio ?? 0"
          :size="140"
          :width="16"
          :color="ratioColor"
          bg-color="surface-container-high"
        >
          <div class="ring-num md3-headline-medium">{{ aliveRatio == null ? '—' : aliveRatio + '%' }}</div>
        </v-progress-circular>
        <div class="ring-caption md3-body-small">
          {{ stats.aliveNodes ?? '—' }} / {{ stats.totalNodes ?? '—' }} 个节点存活
        </div>
      </div>
    </v-card>

    <v-card rounded="xl" flat class="bg-surface-container-low">
      <div class="card-head">
        <v-icon icon="mdi-swap-vertical-bold" size="20" class="mr-2" style="color: rgb(var(--v-theme-on-surface-variant))" />
        <span class="md3-title-medium">订阅用量增量</span>
        <!--
          宽屏：用图标按钮把接入指引收进 dialog，避免展开面板把卡片撑高。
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
              @click="emit('update:traffic-help-open', true)"
            />
          </template>
        </v-tooltip>
        <v-spacer />
        <v-btn-toggle
          :model-value="trafficRange"
          mandatory
          density="compact"
          variant="text"
          divided
          class="range-toggle md3-label-small"
          @update:model-value="(v: TrafficRange | null) => { if (v) emit('update:range', v) }"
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
          用量统计加载失败：{{ trafficError }}
        </v-alert>
        <template v-else-if="trafficLoading">
          <v-skeleton-loader type="list-item-two-line" />
        </template>

        <template v-else-if="trafficSplit.hasData">
          <div class="split-bar">
            <div class="split-seg split-airport" :style="{ width: trafficSplit.airportShare + '%' }" />
            <div class="split-seg split-free" :style="{ width: trafficSplit.freeShare + '%' }" />
            <div class="split-seg unknown" :style="{ width: trafficSplit.unknownShare + '%' }" />
          </div>

          <div class="split-legend">
            <div class="legend-item">
              <span class="dot dot-airport" />
              <div>
                <div class="md3-label-medium legend-name">优先级 ≥ 1</div>
                <div class="md3-title-large legend-val">{{ formatBytes(trafficSplit.airport) }}</div>
                <div class="md3-body-small legend-pct">{{ formatTrafficShare(trafficSplit.airportShare, trafficSplit.airportPct) }}</div>
              </div>
            </div>
            <div class="legend-item">
              <span class="dot dot-free" />
              <div>
                <div class="md3-label-medium legend-name">优先级 0</div>
                <div class="md3-title-large legend-val">{{ formatBytes(trafficSplit.free) }}</div>
                <div class="md3-body-small legend-pct">{{ formatTrafficShare(trafficSplit.freeShare, trafficSplit.freePct) }}</div>
              </div>
            </div>
            <div v-if="trafficSplit.unknown" class="legend-item">
              <span class="dot unknown" />
              <div>
                <div class="md3-label-medium legend-name">来源已删除或未知</div>
                <div class="md3-title-large legend-val">{{ formatBytes(trafficSplit.unknown) }}</div>
                <div class="md3-body-small legend-pct">{{ formatTrafficShare(trafficSplit.unknownShare, trafficSplit.unknownPct) }}</div>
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
            按抓取日累计订阅源上报的用量增量，可能包含设备直连。按当前来源优先级分组。
          </div>
        </template>

        <div v-else-if="!trafficLoading" class="empty-state">
          <v-icon icon="mdi-chart-timeline-variant-shimmer" size="40" class="mb-2" style="color: rgb(var(--v-theme-on-surface-variant))" />
          <div class="md3-body-medium empty-text">本期暂无订阅用量增量</div>
          <div class="md3-body-small empty-sub">
            请确认来源上报了累计用量，且建立基线后有新增用量。
          </div>

          <v-expansion-panels v-if="!isWide" variant="accordion" class="mt-3 text-left">
            <v-expansion-panel
              title="如何统计用量？"
              elevation="0"
            >
              <v-expansion-panel-text>
                <TrafficSetupGuide />
              </v-expansion-panel-text>
            </v-expansion-panel>
          </v-expansion-panels>

          <div v-else class="empty-wide-hint md3-body-small">
            点击标题旁的 <v-icon icon="mdi-information-outline" size="14" class="mx-1" /> 查看统计说明
          </div>
        </div>
      </div>
    </v-card>

    <CFQuotaCard ref="quotaCard" />
  </div>
</template>

<style scoped src="../styles/dashboard-card.css"></style>

<style scoped>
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
.unknown { background: rgb(var(--v-theme-outline)); }
.split-legend {
  flex-wrap: wrap;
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
.guide-btn {
  opacity: 0.55;
  transition: opacity 0.15s ease;
}
.guide-btn:hover {
  opacity: 1;
}
.empty-wide-hint {
  margin-top: 10px;
  display: flex;
  align-items: center;
  justify-content: center;
  color: rgb(var(--v-theme-on-surface-variant));
  opacity: 0.75;
}
</style>
