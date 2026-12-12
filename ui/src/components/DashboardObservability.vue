<script setup lang="ts">
import { defineAsyncComponent } from 'vue'
import type { EChartsOption } from 'echarts'
import type { PathCoverage, FailReasonsResponse, HealthTrendResponse } from '../api/observability'

// 图表按需加载，和页面原先的做法一致：首屏不需要 echarts。
const ObservabilityChart = defineAsyncComponent(() => import('./ObservabilityChart.vue'))

defineProps<{
  coverage: PathCoverage | null
  coverageError: string
  failData: FailReasonsResponse | null
  trendData: HealthTrendResponse | null
  obsError: string
  obsLoading: boolean
  obsHours: number
  obsRanges: { title: string; value: number }[]
  failOption: EChartsOption
  trendOption: EChartsOption
}>()

const emit = defineEmits<{ (e: 'update:hours', value: number): void }>()
</script>

<template>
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
          @update:model-value="(v: any) => emit('update:hours', Number(v))"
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
</template>

<style scoped>
.card-head {
  display: flex;
  align-items: center;
  padding: 16px 20px 0;
}
.card-body {
  padding: 16px 20px 20px;
}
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
</style>
