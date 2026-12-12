<script setup lang="ts">
export interface OverviewCard {
  title: string
  value: number | null
  icon: string
  container: string
  onContainer: string
}

defineProps<{
  cards: OverviewCard[]
  loading: boolean
  aliveRatio: number
  ratioColor: 'success' | 'warning' | 'error'
  aliveNodes: number
  totalNodes: number
}>()
</script>

<template>
  <div class="overview-grid">
    <v-card
      v-for="c in cards"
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
</template>

<style scoped>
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
</style>
