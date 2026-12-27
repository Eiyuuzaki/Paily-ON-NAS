<script setup lang="ts">
import { ref, reactive, onMounted, nextTick } from 'vue'
import { getFetchLogs, getCheckLogs } from '../api/logs'
import StatusTag from '../components/StatusTag.vue'
import SourceDetailDrawer from '../components/SourceDetailDrawer.vue'
import NodeDetailDrawer from '../components/NodeDetailDrawer.vue'
import type { FetchLogEntry, CheckLogEntry } from '../types/api'
import { formatDate } from '../utils/format'

const activeTab = ref('fetch')
const pageOptions = [20, 50, 100]

// ── drawers ───────────────────────────────────────────────────────────
const sourceDrawerVisible = ref(false)
const selectedSourceId = ref<string | null>(null)
const nodeDrawerVisible = ref(false)
const selectedNodeId = ref<string | null>(null)

function openSource(id: string) {
  selectedSourceId.value = id
  // Re-toggle an already-open target so Vuetify raises its temporary drawer (E-3).
  if (sourceDrawerVisible.value) {
    sourceDrawerVisible.value = false
    nextTick(() => {
      sourceDrawerVisible.value = true
    })
  } else {
    sourceDrawerVisible.value = true
  }
}
function openNode(id: string) {
  selectedNodeId.value = id
  // Re-toggle an already-open target so Vuetify raises its temporary drawer (E-3).
  if (nodeDrawerVisible.value) {
    nodeDrawerVisible.value = false
    nextTick(() => {
      nodeDrawerVisible.value = true
    })
  } else {
    nodeDrawerVisible.value = true
  }
}

// ── Fetch logs ────────────────────────────────────────────────────────
const fetchLogs = ref<FetchLogEntry[]>([])
const fetchTotal = ref(0)
const fetchPage = ref(1)
const displayedFetchPage = ref(1)
const fetchPageSize = ref(20)
const displayedFetchPageSize = ref(20)
const fetchLoading = ref(false)
const fetchLoaded = ref(false)
const fetchFilter = reactive({ source_id: '' })

// Separate guards for the two tabs: fetch and check logs page independently, and
// a stale page arriving late would otherwise replace the rows for the page the
// pager currently shows.
let fetchLogsSeq = 0
let checkLogsSeq = 0

async function loadFetchLogs(p = fetchPage.value) {
  const mySeq = ++fetchLogsSeq
  fetchLoading.value = true
  fetchPage.value = p
  try {
    const params: Record<string, unknown> = { page: p, limit: fetchPageSize.value }
    if (fetchFilter.source_id) params.source_id = fetchFilter.source_id
    const res = await getFetchLogs(params)
    if (mySeq !== fetchLogsSeq) return
    const lastPage = Math.max(1, Math.ceil(res.data.pagination.total / fetchPageSize.value))
    if (res.data.data.length === 0 && p > lastPage) {
      return loadFetchLogs(lastPage)
    }
    fetchLogs.value = res.data.data
    fetchLoaded.value = true
    fetchTotal.value = res.data.pagination.total
    displayedFetchPage.value = p
    displayedFetchPageSize.value = fetchPageSize.value
  } catch (e) {
    if (mySeq === fetchLogsSeq) {
      fetchPage.value = displayedFetchPage.value
      // The page size is part of what is on screen: restore it too, or
      // the pager math runs on the new size over the old rows (R11).
      fetchPageSize.value = displayedFetchPageSize.value
    }
    // Global interceptor already notified; a superseded request must
    // not surface as an unhandled rejection after a newer success.
    console.warn('[Logs] load failed', e)
  } finally {
    if (mySeq === fetchLogsSeq) fetchLoading.value = false
  }
}

// ── Check logs ────────────────────────────────────────────────────────
const checkLogs = ref<CheckLogEntry[]>([])
const checkTotal = ref(0)
const checkPage = ref(1)
const displayedCheckPage = ref(1)
const checkPageSize = ref(20)
const displayedCheckPageSize = ref(20)
const checkLoading = ref(false)
const checkLoaded = ref(false)
const checkFilter = reactive({ node_id: '' })

async function loadCheckLogs(p = checkPage.value) {
  const mySeq = ++checkLogsSeq
  checkLoading.value = true
  checkPage.value = p
  try {
    const params: Record<string, unknown> = { page: p, limit: checkPageSize.value }
    if (checkFilter.node_id) params.node_id = checkFilter.node_id
    const res = await getCheckLogs(params)
    if (mySeq !== checkLogsSeq) return
    const lastPage = Math.max(1, Math.ceil(res.data.pagination.total / checkPageSize.value))
    if (res.data.data.length === 0 && p > lastPage) {
      return loadCheckLogs(lastPage)
    }
    checkLogs.value = res.data.data
    checkLoaded.value = true
    checkTotal.value = res.data.pagination.total
    displayedCheckPage.value = p
    displayedCheckPageSize.value = checkPageSize.value
  } catch (e) {
    if (mySeq === checkLogsSeq) {
      checkPage.value = displayedCheckPage.value
      checkPageSize.value = displayedCheckPageSize.value
    }
    // Global interceptor already notified; a superseded request must
    // not surface as an unhandled rejection after a newer success.
    console.warn('[Logs] load failed', e)
  } finally {
    if (mySeq === checkLogsSeq) checkLoading.value = false
  }
}

function onTabChange(tab: unknown) {
  if (tab === 'check' && !checkLoaded.value && !checkLoading.value) loadCheckLogs(1)
}

const fetchHeaders = [
  { title: 'ID', key: 'id', minWidth: 70, sortable: false },
  { title: '来源 ID', key: 'source_id', minWidth: 280, sortable: false },
  { title: '结果', key: 'success', minWidth: 90, sortable: false },
  { title: '节点数', key: 'node_count', minWidth: 90, sortable: false },
  { title: '抓取时间', key: 'fetched_at', minWidth: 170, sortable: false },
]
const checkHeaders = [
  { title: 'ID', key: 'id', minWidth: 70, sortable: false },
  { title: '节点 ID', key: 'node_id', minWidth: 280, sortable: false },
  { title: '延迟 (ms)', key: 'latency_ms', minWidth: 110, sortable: false },
  { title: '检测时间', key: 'checked_at', minWidth: 170, sortable: false },
]

onMounted(() => loadFetchLogs(1))
</script>

<template>
  <div>
    <div class="page-head">
      <h1 class="page-title">日志</h1>
    </div>

    <v-card flat rounded="xl" class="bg-surface-container-low">
      <v-tabs v-model="activeTab" color="primary" density="comfortable" @update:model-value="onTabChange">
        <v-tab value="fetch" prepend-icon="mdi-download-network">抓取日志</v-tab>
        <v-tab value="check" prepend-icon="mdi-heart-pulse">检测日志</v-tab>
      </v-tabs>

      <v-window v-model="activeTab" @update:model-value="onTabChange">
        <!-- 抓取日志 -->
        <v-window-item value="fetch">
          <v-card-text>
            <div class="d-flex align-center ga-2 mb-3 flex-wrap">
              <v-text-field
                v-model="fetchFilter.source_id"
                label="来源 ID（UUID）"
                density="compact"
                hide-details
                clearable
                class="mono filter-input"
                @keyup.enter="loadFetchLogs(1)"
              />
              <v-btn color="primary" prepend-icon="mdi-magnify" @click="loadFetchLogs(1)">查询</v-btn>
              <v-btn variant="text" @click="fetchFilter.source_id = ''; loadFetchLogs(1)">重置</v-btn>
            </div>

            <v-data-table
              :headers="fetchHeaders"
              :items="fetchLogs"
              :items-per-page="-1"
              :loading="fetchLoading"
              density="compact"
              hide-default-footer
            >
              <template #item.source_id="{ item }">
                <v-btn variant="text" size="small" class="mono px-1" color="primary" @click="openSource(item.source_id)">
                  {{ item.source_id }}
                </v-btn>
              </template>
              <template #item.success="{ item }">
                <StatusTag :status="item.success ? '成功' : '失败'" />
              </template>
              <template #item.fetched_at="{ item }">
                {{ formatDate(item.fetched_at) }}
              </template>
              <template #no-data>
                <div class="py-8 text-center text-disabled">暂无日志</div>
              </template>
            </v-data-table>

            <v-divider />
            <div class="d-flex align-center justify-end pa-3 ga-3 flex-wrap">
              <span class="text-caption text-disabled">共 {{ fetchTotal }} 条</span>
              <v-select
                v-model="fetchPageSize"
                :items="pageOptions"
                density="compact"
                hide-details
                style="max-width: 110px"
                @update:model-value="fetchPage = 1; loadFetchLogs(1)"
              />
              <v-pagination
                v-model="fetchPage"
                :length="Math.max(1, Math.ceil(fetchTotal / fetchPageSize))"
                :total-visible="5"
                density="compact"
                @update:model-value="loadFetchLogs"
              />
            </div>
          </v-card-text>
        </v-window-item>

        <!-- 检测日志 -->
        <v-window-item value="check">
          <v-card-text>
            <div class="d-flex align-center ga-2 mb-3 flex-wrap">
              <v-text-field
                v-model="checkFilter.node_id"
                label="节点 ID（UUID）"
                density="compact"
                hide-details
                clearable
                class="mono filter-input"
                @keyup.enter="loadCheckLogs(1)"
              />
              <v-btn color="primary" prepend-icon="mdi-magnify" @click="loadCheckLogs(1)">查询</v-btn>
              <v-btn variant="text" @click="checkFilter.node_id = ''; loadCheckLogs(1)">重置</v-btn>
            </div>

            <v-data-table
              :headers="checkHeaders"
              :items="checkLogs"
              :items-per-page="-1"
              :loading="checkLoading"
              density="compact"
              hide-default-footer
            >
              <template #item.node_id="{ item }">
                <v-btn variant="text" size="small" class="mono px-1" color="primary" @click="openNode(item.node_id)">
                  {{ item.node_id }}
                </v-btn>
              </template>
              <template #item.checked_at="{ item }">
                {{ formatDate(item.checked_at) }}
              </template>
              <template #no-data>
                <div class="py-8 text-center text-disabled">暂无日志</div>
              </template>
            </v-data-table>

            <v-divider />
            <div class="d-flex align-center justify-end pa-3 ga-3 flex-wrap">
              <span class="text-caption text-disabled">共 {{ checkTotal }} 条</span>
              <v-select
                v-model="checkPageSize"
                :items="pageOptions"
                density="compact"
                hide-details
                style="max-width: 110px"
                @update:model-value="checkPage = 1; loadCheckLogs(1)"
              />
              <v-pagination
                v-model="checkPage"
                :length="Math.max(1, Math.ceil(checkTotal / checkPageSize))"
                :total-visible="5"
                density="compact"
                @update:model-value="loadCheckLogs"
              />
            </div>
          </v-card-text>
        </v-window-item>
      </v-window>
    </v-card>

    <SourceDetailDrawer
      v-if="selectedSourceId"
      v-model="sourceDrawerVisible"
      :source-id="selectedSourceId"
      @open-node="openNode"
      @deleted="loadFetchLogs(); loadCheckLogs()"
    />
    <NodeDetailDrawer
      v-if="selectedNodeId"
      v-model="nodeDrawerVisible"
      :node-id="selectedNodeId"
      @open-source="openSource"
    />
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


.filter-input {
  max-width: 320px;
}
</style>
