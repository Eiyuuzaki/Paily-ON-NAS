<script setup lang="ts">
import { ref, watch } from 'vue'
import { getNode, getInitialChecks, getDeepChecks } from '../api/nodes'
import { getCheckers } from '../api/checkers'
import StatusTag from './StatusTag.vue'
import type { NodeDetail, InitialCheckRecord, DeepCheckRecord } from '../types/api'
import { formatDate } from '../utils/format'
import { errMsg } from '../utils/error'
import { notify } from '../utils/notify'

const props = defineProps<{ nodeId: string; modelValue: boolean }>()
const emit = defineEmits<{
  (e: 'update:modelValue', v: boolean): void
  (e: 'open-source', id: string): void
}>()

const detail = ref<NodeDetail | null>(null)

function regionSourceLabel(source?: string): string {
  switch (source) {
    case 'native_egress': return '出口实测'
    case 'legacy_egress': return '旧式出口探测'
    case 'inbound_mmdb': return '入口地址推测'
    case 'checker_unspecified': return '旧版 Checker'
    default: return '来源未知'
  }
}
const loadingDetail = ref(false)
const activeTab = ref('info')

const initialChecks = ref<InitialCheckRecord[]>([])
const initialTotal = ref(0)
const initialPage = ref(1)
const displayedInitialPage = ref(1)
// The tag whose records are actually on screen; a failed tag switch
// rolls the filter back to it, not just the page (UI-2).
const displayedInitialTag = ref('')
const loadingInitial = ref(false)
const initialTagFilter = ref('')

const deepChecks = ref<DeepCheckRecord[]>([])
const deepTotal = ref(0)
const deepPage = ref(1)
const displayedDeepPage = ref(1)
const displayedDeepTag = ref('')
const loadingDeep = ref(false)
const deepTagFilter = ref('')

const checkerTags = ref<string[]>([])
let requestVersion = 0
let loadInitialChecksSeq = 0
let loadDeepChecksSeq = 0

async function loadDetail() {
  const version = requestVersion
  const nodeId = props.nodeId
  loadingDetail.value = true
  try {
    const res = await getNode(nodeId)
    if (version === requestVersion && nodeId === props.nodeId) detail.value = res.data
  } catch (e) {
    if (version === requestVersion && nodeId === props.nodeId) {
      console.warn('[NodeDetailDrawer] detail failed', e)
      notify('加载节点详情失败：' + errMsg(e), 'error')
    }
  } finally {
    if (version === requestVersion && nodeId === props.nodeId) loadingDetail.value = false
  }
}

async function loadInitialChecks(p = 1) {
  const seq = ++loadInitialChecksSeq
  const version = requestVersion
  const nodeId = props.nodeId
  loadingInitial.value = true
  const requestedTag = initialTagFilter.value
  try {
    const params: Record<string, unknown> = { page: p, limit: 20 }
    if (requestedTag) params.tag = requestedTag
    const res = await getInitialChecks(nodeId, params)
    if (seq === loadInitialChecksSeq && version === requestVersion && nodeId === props.nodeId) {
      initialChecks.value = res.data.data
      initialTotal.value = res.data.pagination.total
      initialPage.value = p
      displayedInitialPage.value = p
      displayedInitialTag.value = requestedTag
    }
  } catch (e) {
    if (seq === loadInitialChecksSeq && version === requestVersion && nodeId === props.nodeId) {
      initialPage.value = displayedInitialPage.value
      initialTagFilter.value = displayedInitialTag.value
      console.warn('[NodeDetailDrawer] initial checks failed', e)
      notify('加载初筛记录失败：' + errMsg(e), 'error')
    }
  } finally {
    if (seq === loadInitialChecksSeq && version === requestVersion && nodeId === props.nodeId) {
      loadingInitial.value = false
    }
  }
}

async function loadDeepChecks(p = 1) {
  const seq = ++loadDeepChecksSeq
  const version = requestVersion
  const nodeId = props.nodeId
  loadingDeep.value = true
  const requestedTag = deepTagFilter.value
  try {
    const params: Record<string, unknown> = { page: p, limit: 20 }
    if (requestedTag) params.tag = requestedTag
    const res = await getDeepChecks(nodeId, params)
    if (seq === loadDeepChecksSeq && version === requestVersion && nodeId === props.nodeId) {
      deepChecks.value = res.data.data
      deepTotal.value = res.data.pagination.total
      deepPage.value = p
      displayedDeepPage.value = p
      displayedDeepTag.value = requestedTag
    }
  } catch (e) {
    if (seq === loadDeepChecksSeq && version === requestVersion && nodeId === props.nodeId) {
      deepPage.value = displayedDeepPage.value
      deepTagFilter.value = displayedDeepTag.value
      console.warn('[NodeDetailDrawer] deep checks failed', e)
      notify('加载复筛记录失败：' + errMsg(e), 'error')
    }
  } finally {
    if (seq === loadDeepChecksSeq && version === requestVersion && nodeId === props.nodeId) {
      loadingDeep.value = false
    }
  }
}

watch(
  () => [props.modelValue, props.nodeId] as const,
  ([open]) => {
    const version = ++requestVersion
    if (open) {
      activeTab.value = 'info'
      detail.value = null
      initialChecks.value = []
      deepChecks.value = []
      initialTagFilter.value = ''
      deepTagFilter.value = ''
      // Pagination belongs to the previous node until the new loads
      // land; carrying it over showed the old node's page/total, and a
      // failed fetch rolled this node's page back to the old node's
      // displayed page (R12). Loading flags likewise: a superseded
      // load's finally guard no longer matches to clear them.
      initialTotal.value = 0
      deepTotal.value = 0
      initialPage.value = 1
      deepPage.value = 1
      displayedInitialPage.value = 1
      displayedDeepPage.value = 1
      displayedInitialTag.value = ''
      displayedDeepTag.value = ''
      loadingInitial.value = false
      loadingDeep.value = false
      loadDetail()
      // Logged, not swallowed: this list drives both table filters below, so a
      // failure left two dropdowns permanently empty with nothing to explain why.
      // Kept as a warning rather than new UI state - the dropdowns already show an
      // empty list, and the console is enough to answer "why is it empty".
      getCheckers()
        .then((r) => {
          if (version !== requestVersion) return
          checkerTags.value = r.data.checkers
        })
        .catch((e: unknown) => {
          if (version !== requestVersion) return
          console.warn('[NodeDetailDrawer] getCheckers failed', e)
        })
    }
  },
  { immediate: true },
)

function onTabChange(tab: unknown) {
  if (tab === 'initial' && initialChecks.value.length === 0) loadInitialChecks()
  if (tab === 'deep' && deepChecks.value.length === 0) loadDeepChecks()
}

function parseStreaming(raw: unknown): Record<string, boolean> {
  if (!raw) return {}
  if (typeof raw === 'string') {
    try {
      return JSON.parse(raw)
    } catch {
      return {}
    }
  }
  return raw as Record<string, boolean>
}

function close() {
  emit('update:modelValue', false)
}

const initialHeaders = [
  { title: 'ID', key: 'id', minWidth: 64, sortable: false },
  { title: 'Checker', key: 'checker_tag', minWidth: 120, sortable: false },
  { title: '延迟 (ms)', key: 'latency_ms', minWidth: 110, sortable: false },
  { title: '检测时间', key: 'checked_at', minWidth: 160, sortable: false },
]
const deepHeaders = [
  { title: 'ID', key: 'id', minWidth: 64, sortable: false },
  { title: 'Checker', key: 'checker_tag', minWidth: 110, sortable: false },
  { title: '平均延迟', key: 'avg_latency_ms', minWidth: 95, sortable: false },
  { title: '抖动', key: 'jitter_ms', minWidth: 80, sortable: false },
  { title: '速度', key: 'speed_kbps', minWidth: 100, sortable: false },
  { title: '流媒体', key: 'streaming', minWidth: 150, sortable: false },
  { title: '检测时间', key: 'checked_at', minWidth: 160, sortable: false },
]
</script>

<template>
  <v-navigation-drawer
    :model-value="modelValue"
    location="right"
    temporary
    width="700"
    @update:model-value="(v: boolean) => emit('update:modelValue', v)"
  >
    <div class="drawer-head">
      <div>
        <div class="text-subtitle-1 font-weight-bold">节点详情</div>
        <div v-if="detail" class="text-caption text-disabled mono">{{ detail.server }}</div>
      </div>
      <v-spacer />
      <v-btn icon="mdi-close" variant="text" size="small" @click="close" />
    </div>
    <v-divider />

    <v-tabs v-model="activeTab" color="primary" density="comfortable" @update:model-value="onTabChange">
      <v-tab value="info">基本信息</v-tab>
      <v-tab value="initial">初步检测</v-tab>
      <v-tab value="deep">深度检测</v-tab>
    </v-tabs>

    <v-window v-model="activeTab" @update:model-value="onTabChange">
      <!-- 基本信息 -->
      <v-window-item value="info">
        <v-card-text :loading="loadingDetail" style="min-height: 200px">
          <template v-if="detail">
            <v-row dense>
              <v-col cols="6">
                <div class="text-caption text-disabled">协议</div>
                <v-chip size="small" variant="tonal" color="primary">{{ detail.protocol }}</v-chip>
              </v-col>
              <v-col cols="6">
                <div class="text-caption text-disabled">区域</div>
                <div>{{ detail.region || '—' }}</div>
                <div class="text-caption text-disabled">{{ regionSourceLabel(detail.region_source) }}</div>
              </v-col>
              <v-col cols="12" class="mt-2">
                <div class="text-caption text-disabled">服务器</div>
                <div class="mono">{{ detail.server }}</div>
              </v-col>
              <v-col cols="12" class="mt-2">
                <div class="text-caption text-disabled">ID</div>
                <div class="mono text-caption">{{ detail.id }}</div>
              </v-col>
              <v-col cols="12" class="mt-2">
                <div class="text-caption text-disabled">Hash</div>
                <div class="mono text-caption">{{ detail.hash }}</div>
              </v-col>
              <v-col cols="6" class="mt-2">
                <div class="text-caption text-disabled">存活</div>
                <StatusTag :status="detail.alive ? 'alive' : 'dead'" />
              </v-col>
              <v-col cols="12" class="mt-2">
                <div class="text-caption text-disabled mb-1">分数（全局均分） {{ detail.score.toFixed(3) }}</div>
                <v-progress-linear
                  :model-value="Math.round(detail.score * 100)"
                  :color="detail.score >= 0.6 ? 'success' : detail.score >= 0.3 ? 'warning' : 'error'"
                  height="10"
                  rounded
                />
                <!-- 分数构成：解释这个分数是怎么来的，而不是只给一个数字。
                     分数 = quality（延迟+稳定性）× speed_multiplier（速度倍率）。
                     低速节点被压分时，这里能直接看出是速度拉下来的。 -->
                <div v-if="detail.score_breakdown" class="mt-2">
                  <v-sheet class="pa-2 rounded" color="surface-variant">
                    <!-- The breakdown explains ONE checker tag (the latest
                         direct re-check); the headline score is the mean
                         across tags, so the two need not match (A22). -->
                    <div class="text-caption text-disabled mb-1">
                      单标签分解（标签 {{ detail.score_breakdown.checker_tag || '未知' }}）· 该标签得分
                      {{ detail.score_breakdown.score === undefined ? '—' : (detail.score_breakdown.score ?? 0).toFixed(3) }}
                    </div>
                    <div class="d-flex flex-wrap ga-4 text-caption">
                      <div>
                        <span class="text-disabled">质量</span>
                        <span class="ml-1">{{ (detail.score_breakdown.quality ?? 0).toFixed(3) }}</span>
                      </div>
                      <div>
                        <span class="text-disabled">× 速度倍率</span>
                        <span
                          class="ml-1"
                          :class="(detail.score_breakdown.speed_multiplier ?? 1) < 1 ? 'text-error' : 'text-success'"
                        >{{ (detail.score_breakdown.speed_multiplier ?? 1).toFixed(3) }}</span>
                      </div>
                      <div>
                        <span class="text-disabled">实测速度</span>
                        <span class="ml-1">{{
                          detail.score_breakdown.speed_kbps
                            ? (detail.score_breakdown.speed_kbps / 8000).toFixed(1) + ' MB/s'
                            : '未测速（按中位值计）'
                        }}</span>
                      </div>
                      <div v-if="detail.score_breakdown.cap_applied">
                        <span class="text-disabled">未测速封顶</span>
                        <span class="ml-1 text-warning">{{ (detail.score_breakdown.score_cap ?? 0).toFixed(3) }}</span>
                      </div>
                      <div v-if="detail.score_breakdown.stale">
                        <span class="text-warning">评分参数已变更，分解等待刷新</span>
                      </div>
                    </div>
                    <div class="d-flex flex-wrap ga-4 text-caption mt-1">
                      <div>
                        <span class="text-disabled">延迟分</span>
                        <span class="ml-1">{{ (detail.score_breakdown.latency_score ?? 0).toFixed(3) }}</span>
                      </div>
                      <div>
                        <span class="text-disabled">稳定性</span>
                        <span class="ml-1">{{ (detail.score_breakdown.stability_score ?? 0).toFixed(3) }}</span>
                      </div>
                      <div>
                        <span class="text-disabled">加权延迟</span>
                        <span class="ml-1">{{ (detail.score_breakdown.weighted_latency_ms ?? 0).toFixed(0) }} ms</span>
                      </div>
                    </div>
                  </v-sheet>
                </div>
              </v-col>
              <v-col cols="6" class="mt-2">
                <div class="text-caption text-disabled">创建时间</div>
                <div class="text-caption">{{ formatDate(detail.created_at) }}</div>
              </v-col>
              <v-col cols="6" class="mt-2">
                <div class="text-caption text-disabled">更新时间</div>
                <div class="text-caption">{{ formatDate(detail.updated_at) }}</div>
              </v-col>
            </v-row>

            <!-- 复筛结果 -->
            <div class="mt-4">
              <div class="text-subtitle-2 mb-2">复筛检测结果（按 Checker）</div>
              <template v-if="detail.latest_deep_check_by_tag && Object.keys(detail.latest_deep_check_by_tag).length">
                <v-expansion-panels variant="accordion">
                  <v-expansion-panel v-for="(dc, tag) in detail.latest_deep_check_by_tag" :key="tag">
                    <v-expansion-panel-title>
                      <span class="font-weight-medium">{{ tag }}</span>
                      <span class="text-caption text-disabled ml-4">
                        {{ dc.avg_latency_ms }} ms · 抖动 {{ dc.jitter_ms }} ms · {{ dc.speed_kbps }} kbps
                      </span>
                    </v-expansion-panel-title>
                    <v-expansion-panel-text>
                      <div class="d-flex flex-wrap ga-1 mb-2">
                        <v-chip
                          v-for="(val, key) in parseStreaming(dc.streaming_result)"
                          :key="key"
                          size="x-small"
                          :color="val ? 'success' : 'default'"
                          variant="tonal"
                        >
                          {{ key }}: {{ val ? '✓' : '✗' }}
                        </v-chip>
                        <span v-if="!Object.keys(parseStreaming(dc.streaming_result)).length" class="text-caption text-disabled">
                          无流媒体数据
                        </span>
                      </div>
                      <div class="text-caption text-disabled">检测时间: {{ formatDate(dc.checked_at) }}</div>
                    </v-expansion-panel-text>
                  </v-expansion-panel>
                </v-expansion-panels>
              </template>
              <template v-else-if="detail.latest_deep_check">
                <div class="d-flex flex-wrap ga-1">
                  <v-chip
                    v-for="(val, key) in parseStreaming(detail.latest_deep_check.streaming_result)"
                    :key="key"
                    size="x-small"
                    :color="val ? 'success' : 'default'"
                    variant="tonal"
                  >
                    {{ key }}: {{ val ? '✓' : '✗' }}
                  </v-chip>
                </div>
              </template>
              <span v-else class="text-caption text-disabled">暂无复筛检测数据</span>
            </div>

            <!-- 关联来源 -->
            <div v-if="detail.sources && detail.sources.length" class="mt-4">
              <div class="text-subtitle-2 mb-2">关联来源（{{ detail.sources.length }}）</div>
              <div class="d-flex flex-wrap ga-1">
                <v-chip
                  v-for="src in detail.sources"
                  :key="src.id"
                  size="small"
                  variant="tonal"
                  color="info"
                  @click="emit('open-source', src.id)"
                >
                  {{ src.info || src.identifier || src.id }}
                </v-chip>
              </div>
            </div>

            <!-- raw -->
            <div v-if="detail.raw" class="mt-4">
              <div class="text-subtitle-2 mb-2">节点配置</div>
              <v-sheet rounded="lg" class="pa-3 code-box mono">
                <pre>{{ JSON.stringify(detail.raw, null, 2) }}</pre>
              </v-sheet>
            </div>
          </template>
        </v-card-text>
      </v-window-item>

      <!-- 初步检测 -->
      <v-window-item value="initial">
        <v-card-text>
          <div class="d-flex align-center ga-2 mb-3">
            <span class="text-caption text-disabled">Checker</span>
            <v-select
              v-model="initialTagFilter"
              :items="checkerTags"
              density="compact"
              hide-details
              clearable
              placeholder="全部"
              style="max-width: 160px"
              @update:model-value="loadInitialChecks(1)"
            />
          </div>
          <v-data-table :headers="initialHeaders" :items="initialChecks" :loading="loadingInitial" density="compact" hide-default-footer :items-per-page="-1">
            <template #item.checked_at="{ item }">{{ formatDate(item.checked_at) }}</template>
            <template #no-data><div class="py-6 text-center text-disabled text-caption">暂无记录</div></template>
          </v-data-table>
          <div class="d-flex justify-end mt-2">
            <v-pagination v-model="initialPage" :length="Math.max(1, Math.ceil(initialTotal / 20))" density="compact" :total-visible="5" @update:model-value="loadInitialChecks" />
          </div>
        </v-card-text>
      </v-window-item>

      <!-- 深度检测 -->
      <v-window-item value="deep">
        <v-card-text>
          <div class="d-flex align-center ga-2 mb-3">
            <span class="text-caption text-disabled">Checker</span>
            <v-select
              v-model="deepTagFilter"
              :items="checkerTags"
              density="compact"
              hide-details
              clearable
              placeholder="全部"
              style="max-width: 160px"
              @update:model-value="loadDeepChecks(1)"
            />
          </div>
          <v-data-table :headers="deepHeaders" :items="deepChecks" :loading="loadingDeep" density="compact" hide-default-footer :items-per-page="-1">
            <template #item.streaming="{ item }">
              <span v-for="(val, key) in parseStreaming(item.streaming_result)" :key="key" class="text-caption mr-2">
                {{ key }}:{{ val ? '✓' : '✗' }}
              </span>
            </template>
            <template #item.checked_at="{ item }">{{ formatDate(item.checked_at) }}</template>
            <template #no-data><div class="py-6 text-center text-disabled text-caption">暂无记录</div></template>
          </v-data-table>
          <div class="d-flex justify-end mt-2">
            <v-pagination v-model="deepPage" :length="Math.max(1, Math.ceil(deepTotal / 20))" density="compact" :total-visible="5" @update:model-value="loadDeepChecks" />
          </div>
        </v-card-text>
      </v-window-item>
    </v-window>
  </v-navigation-drawer>
</template>

<style scoped>
.drawer-head {
  display: flex;
  align-items: center;
  gap: 4px;
  padding: 12px 16px;
}
.code-box {
  max-height: 320px;
  overflow: auto;
  background: rgba(var(--v-border-color), 0.08);
  font-size: 11px;
}
.code-box pre {
  margin: 0;
  white-space: pre;
}
</style>
