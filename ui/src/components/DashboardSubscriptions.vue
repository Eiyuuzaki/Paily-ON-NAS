<script setup lang="ts">
export interface SubscriptionLink {
  key: string
  label: string
  url: string
  desc: string
  icon: string
}

defineProps<{
  subscriptions: SubscriptionLink[]
  mode: 'lan' | 'public'
  copiedKey: string | null
  // False while the ext-access config (token/port) is loading or
  // failed: the links would be token-less 401s (audit A25).
  exportReady?: boolean
  publicMissing?: boolean
}>()

const emit = defineEmits<{
  (e: 'update:mode', value: 'lan' | 'public'): void
  (e: 'copy', key: string, url: string): void
}>()
</script>

<template>
  <v-card rounded="xl" flat class="bg-surface-container-low mt-4">
    <div class="card-head">
      <v-icon icon="mdi-link-variant" size="20" class="mr-2" style="color: rgb(var(--v-theme-on-surface-variant))" />
      <span class="md3-title-medium">订阅链接</span>
      <v-spacer />
      <v-btn-toggle
        :model-value="mode"
        mandatory
        density="compact"
        variant="outlined"
        color="primary"
        @update:model-value="(v: 'lan' | 'public') => v && emit('update:mode', v)"
      >
        <v-btn value="lan" size="small">局域网</v-btn>
        <v-btn value="public" size="small">公网</v-btn>
      </v-btn-toggle>
    </div>
    <div class="card-body">
      <v-alert v-if="publicMissing" type="warning" density="compact" variant="tonal" class="mb-3">
        未配置公网域名，公网订阅链接不可用；请先填写并保存公网域名，或切换到局域网。
      </v-alert>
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
              :disabled="exportReady === false || publicMissing"
              class="mt-3"
              @click="emit('copy', sub.key, sub.url)"
            >
              {{ copiedKey === sub.key ? '已复制' : '复制链接' }}
            </v-btn>
          </div>
        </v-card>
      </div>
    </div>
  </v-card>
</template>

<style scoped src="../styles/dashboard-card.css"></style>

<style scoped>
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
