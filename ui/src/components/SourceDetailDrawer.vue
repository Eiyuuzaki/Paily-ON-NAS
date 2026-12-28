<script setup lang="ts">
import { ref, watch, computed } from 'vue'
import { getFetchLogs } from '../api/logs'
import { getSource, getSourceNodes, updateSource, deleteSource, ignoreDeadSource } from '../api/sources'
import StatusTag from './StatusTag.vue'
import type { FetchLogEntry, NodeSummary, SourceDetail, SourceUpdateRequest } from '../types/api'
import { formatBytes, formatUnixDate, formatDate } from '../utils/format'
import { notify } from '../utils/notify'
import { errMsg } from '../utils/error'
import { useOneShot } from '../utils/oneShot'

const oneShot = useOneShot()

const props = defineProps<{ sourceId: string; modelValue: boolean }>()
const emit = defineEmits<{
  (e: 'update:modelValue', v: boolean): void
  (e: 'open-node', id: string): void
  (e: 'deleted', id: string): void
  (e: 'updated', id: string): void
}>()

const activeTab = ref('info')

const detail = ref<SourceDetail | null>(null)
const loadingDetail = ref(false)
const detailSessionSourceId = ref<string | null>(null)
const fetchLogs = ref<FetchLogEntry[]>([])
const loadingLogs = ref(false)
const sourceNodes = ref<NodeSummary[]>([])
const nodesTotal = ref(0)
const loadingNodes = ref(false)

// edit
// Editing opens only once this drawer's session has loaded the detail
// for the current source; before that the form would be seeded with
// defaults that a submit would write over the real values (audit A19).
const editReady = computed(() =>
  props.modelValue &&
  detailSessionSourceId.value === props.sourceId &&
  detail.value?.id === props.sourceId,
)
const editDialogVisible = ref(false)
const editLoading = ref(false)
const editForm = ref({ identifier: '', info: '', content: '', priority: 0 })

const priorityItems = [
  { title: '公益（0）', value: 0 },
  { title: '机场 / 付费（1）', value: 1 },
  { title: '最高（2）', value: 2 },
]

const priorityLabel = computed(() => {
  const p = detail.value?.priority ?? 0
  return p >= 2 ? '最高' : p === 1 ? '机场' : '公益'
})
const priorityColor = computed(() => {
  const p = detail.value?.priority ?? 0
  return p >= 2 ? 'deep-purple' : p === 1 ? 'primary' : 'default'
})

const quotaUsed = computed(() => (detail.value?.upload || 0) + (detail.value?.download || 0))
const quotaPct = computed(() => {
  const t = detail.value?.total || 0
  return t > 0 ? Math.min(100, Math.round((quotaUsed.value / t) * 100)) : 0
})
const hasQuota = computed(() => (detail.value?.total || 0) > 0)

// Priority saves serialise per source; a late failure rolls back to
// the last successfully saved value, never over a newer success (A19).
const priorityQueues = new Map<string, Promise<void>>()
// Reactive mirror of "a priority write for this source is unsettled",
// so the edit button can disable itself; the queue map is not reactive.
const priorityPendingSources = ref<Set<string>>(new Set())
const prioritySequences = new Map<string, number>()
const ignoreDeadSequences = new Map<string, number>()
const ignoreDeadQueues = new Map<string, Promise<void>>()
const lastSavedPriorities = new Map<string, number>()
const lastSavedIgnoreDead = new Map<string, boolean>()
let requestVersion = 0
// A detail GET that started before a write must not land after it: the
// stale response would overwrite the saved display (and skip the
// 'updated' emit via the identity guard). Writes bump detailChangeVersion;
// a load that observes a change mid-flight discards its response and
// reloads once the writes settle (R5).
let detailLoadSequence = 0
let detailChangeVersion = 0
let detailWritesInFlight = 0
let detailWritesCompleted = 0
let detailReloadNeeded = false

function beginDetailWrite() {
  detailChangeVersion++
  detailWritesInFlight++
}

function finishDetailWrite() {
  detailWritesInFlight--
  detailWritesCompleted++
  if (detailWritesInFlight === 0 && detailReloadNeeded && props.modelValue) {
    detailReloadNeeded = false
    void loadDetail().catch(() => {})
  }
}

function enqueuePriorityOperation(sourceId: string, run: () => Promise<void>): Promise<void> {
  const previous = priorityQueues.get(sourceId)
  let operation: Promise<void>
  if (previous) {
    operation = previous.catch(() => {}).then(run)
  } else {
    try {
      // Start the first request in the current call stack. Queuing an empty
      // Promise.resolve().then(run) leaves callers with no in-flight request
      // until the next microtask.
      operation = Promise.resolve(run())
    } catch (e: unknown) {
      operation = Promise.reject(e)
    }
  }
  priorityQueues.set(sourceId, operation)
  void operation.then(
    () => {
      if (priorityQueues.get(sourceId) === operation) {
        priorityQueues.delete(sourceId)
        prioritySequences.delete(sourceId)
      }
    },
    () => {
      if (priorityQueues.get(sourceId) === operation) {
        priorityQueues.delete(sourceId)
        prioritySequences.delete(sourceId)
      }
    },
  )
  return operation
}

function enqueueIgnoreDeadOperation(sourceId: string, run: () => Promise<void>): Promise<void> {
  const previous = ignoreDeadQueues.get(sourceId)
  let operation: Promise<void>
  if (previous) {
    operation = previous.catch(() => {}).then(run)
  } else {
    try {
      operation = Promise.resolve(run())
    } catch (e: unknown) {
      operation = Promise.reject(e)
    }
  }
  ignoreDeadQueues.set(sourceId, operation)
  void operation.then(
    () => {
      if (ignoreDeadQueues.get(sourceId) === operation) {
        ignoreDeadQueues.delete(sourceId)
        ignoreDeadSequences.delete(sourceId)
      }
    },
    () => {
      if (ignoreDeadQueues.get(sourceId) === operation) {
        ignoreDeadQueues.delete(sourceId)
        ignoreDeadSequences.delete(sourceId)
      }
    },
  )
  return operation
}

async function loadDetail() {
  const version = requestVersion
  const sequence = ++detailLoadSequence
  const changeVersion = detailChangeVersion
  const writesCompleted = detailWritesCompleted
  const sourceId = props.sourceId
  loadingDetail.value = true
  try {
    const res = await getSource(sourceId)
    if (version !== requestVersion || sequence !== detailLoadSequence || sourceId !== props.sourceId) return
    // A write that completed while this GET was in flight may postdate
    // the GET's snapshot (close/reopen during a priority save): discard
    // and reload rather than paint the pre-write values (R10).
    if (changeVersion !== detailChangeVersion || writesCompleted !== detailWritesCompleted) {
      detailReloadNeeded = true
      if (detailWritesInFlight === 0 && props.modelValue) {
        detailReloadNeeded = false
        void loadDetail().catch(() => {})
      }
      return
    }
    detail.value = res.data
    lastSavedPriorities.set(sourceId, res.data.priority ?? 0)
    lastSavedIgnoreDead.set(sourceId, res.data.ignore_dead ?? false)
  } catch (e: unknown) {
    if (version === requestVersion && sequence === detailLoadSequence && sourceId === props.sourceId) {
      notify('加载详情失败：' + errMsg(e), 'error')
    }
    throw e
  } finally {
    if (sequence === detailLoadSequence && sourceId === props.sourceId) loadingDetail.value = false
  }
}

// Per-request sequences, not just the drawer version: switching away
// and back while a tab load is in flight used to start a second
// request whose fresher snapshot the first could then overwrite, and
// the first request's finally cleared the second's loading flag (R12).
let fetchLogsSequence = 0
let sourceNodesSequence = 0

async function loadFetchLogs() {
  const version = requestVersion
  const sequence = ++fetchLogsSequence
  const sourceId = props.sourceId
  loadingLogs.value = true
  try {
    const res = await getFetchLogs({ source_id: sourceId, limit: 20 })
    if (sequence === fetchLogsSequence && version === requestVersion && sourceId === props.sourceId) {
      fetchLogs.value = res.data.data
    }
  } catch (e: unknown) {
    if (sequence === fetchLogsSequence && version === requestVersion && sourceId === props.sourceId) {
      notify('加载抓取日志失败：' + errMsg(e), 'error')
    }
  } finally {
    if (sequence === fetchLogsSequence && version === requestVersion && sourceId === props.sourceId) {
      loadingLogs.value = false
    }
  }
}

async function loadSourceNodes() {
  const version = requestVersion
  const sequence = ++sourceNodesSequence
  const sourceId = props.sourceId
  loadingNodes.value = true
  try {
    const res = await getSourceNodes(sourceId, { limit: 50 })
    if (sequence === sourceNodesSequence && version === requestVersion && sourceId === props.sourceId) {
      sourceNodes.value = res.data.data
      nodesTotal.value = res.data.pagination.total
    }
  } catch (e: unknown) {
    if (sequence === sourceNodesSequence && version === requestVersion && sourceId === props.sourceId) {
      notify('加载节点失败：' + errMsg(e), 'error')
    }
  } finally {
    if (sequence === sourceNodesSequence && version === requestVersion && sourceId === props.sourceId) {
      loadingNodes.value = false
    }
  }
}

watch(
  () => [props.modelValue, props.sourceId] as const,
  ([open]) => {
    requestVersion++
    if (open) {
      activeTab.value = 'info'
      detailSessionSourceId.value = props.sourceId
      detail.value = null
      editDialogVisible.value = false
      fetchLogs.value = []
      sourceNodes.value = []
      nodesTotal.value = 0
      // Invalidate tab loads from the previous session and clear their
      // flags: their finally guards no longer match, so nothing else
      // would ever clear a stuck loading state (R12).
      fetchLogsSequence++
      sourceNodesSequence++
      loadingLogs.value = false
      loadingNodes.value = false
      void loadDetail().catch(() => {})
    } else {
      detailSessionSourceId.value = null
    }
  },
  { immediate: true },
)

function onTabChange(tab: unknown) {
  if (tab === 'logs' && fetchLogs.value.length === 0 && !loadingLogs.value) loadFetchLogs()
  if (tab === 'nodes' && sourceNodes.value.length === 0 && !loadingNodes.value) loadSourceNodes()
}

function openEdit() {
  // While a save (or its post-save reload) is still running, detail may
  // still hold pre-save values; seeding the form from them would let a
  // second save silently revert the first (R10).
  if (!editReady.value || !detail.value || editLoading.value) return
  // A post-write refresh may replace the detail after the priority queue settles (R16 E-4).
  if (loadingDetail.value) {
    notify('详情刷新中，请稍后再编辑', 'warning')
    return
  }
  // detail.priority is optimistic while its PUT is unsettled. Seeding
  // the form from it, then the PUT failing and rolling detail back,
  // made the next unrelated edit save silently retry the failed
  // priority (form value != detail value) (R12).
  if (priorityQueues.has(props.sourceId)) {
    notify('优先级保存中，请稍后再编辑', 'warning')
    return
  }
  editForm.value = {
    identifier: detail.value?.identifier ?? '',
    info: detail.value?.info ?? '',
    content: detail.value?.content ?? '',
    priority: detail.value?.priority ?? 0,
  }
  editDialogVisible.value = true
}

async function submitEdit() {
  if (!editReady.value || !detail.value || editLoading.value) return
  const sourceId = props.sourceId
  const version = requestVersion
  const sourceDetail = detail.value
  // Send only changed fields: a full payload seeded from an unloaded
  // detail used to overwrite identifier/priority with defaults (A19).
  const payload: SourceUpdateRequest = {}
  const identifier = editForm.value.identifier ?? ''
  const info = editForm.value.info ?? ''
  const content = editForm.value.content ?? ''
  if (identifier !== (sourceDetail.identifier ?? '')) payload.identifier = identifier
  if (info !== (sourceDetail.info ?? '')) payload.info = info
  if (editForm.value.priority !== (sourceDetail.priority ?? 0)) payload.priority = editForm.value.priority
  if (sourceDetail.type === 'subscribe' && content !== (sourceDetail.content ?? '')) {
    payload.content = content
  }
  if (Object.keys(payload).length === 0) {
    editDialogVisible.value = false
    return
  }
  editLoading.value = true
  beginDetailWrite()
  try {
    const operation = enqueuePriorityOperation(sourceId, async () => {
      await updateSource(sourceId, payload)
      if (payload.priority !== undefined) {
        lastSavedPriorities.set(sourceId, payload.priority)
      }
    })
    await operation
    notify('已保存')
    emit('updated', sourceId)
    if (version === requestVersion && sourceId === props.sourceId && editReady.value) {
      editDialogVisible.value = false
      // Merge the saved payload into detail before reloading: reopening
      // the editor during (or after a failed) reload must seed the saved
      // values, not the pre-save ones (R10).
      if (detail.value?.id === sourceId) detail.value = { ...detail.value, ...payload }
      try {
        await loadDetail()
      } catch (e: unknown) {
        // The update already landed; a failed refresh must not be
        // reported as a failed save (R10).
        notify('已保存，但刷新详情失败：' + errMsg(e), 'warning')
      }
    } else if (props.modelValue && sourceId === props.sourceId) {
      // Drawer was closed/reopened while saving: the visible detail may
      // predate the write and nothing else refreshes it.
      void loadDetail().catch(() => {})
    }
  } catch (e: unknown) {
    notify('保存失败：' + errMsg(e), 'error')
  } finally {
    editLoading.value = false
    finishDetailWrite()
  }
}

async function handleDelete() {
  if (!confirm('确定删除该来源？此操作不可恢复。')) return
  const sourceId = props.sourceId
  // Let queued priority/ignore-dead writes settle first; deleting under
  // them makes their PUTs land on a gone row and report false failures.
  const pending = [priorityQueues.get(sourceId), ignoreDeadQueues.get(sourceId)].filter(Boolean)
  if (pending.length) await Promise.allSettled(pending)
  // Closing the drawer and emitting 'deleted' only on success: otherwise the
  // parent reloads a list that still contains the row and the user believes the
  // delete worked because the dialog went away.
  try {
    await deleteSource(sourceId)
    notify('已删除')
    emit('deleted', sourceId)
    if (sourceId === props.sourceId) emit('update:modelValue', false)
  } catch (e: unknown) {
    notify('删除失败：' + errMsg(e), 'error')
  }
}

async function handleIgnoreDead(val: boolean) {
  if (!detail.value) return
  const sourceId = props.sourceId
  const version = requestVersion
  const currentDetail = detail.value
  beginDetailWrite()
  // Sequence guard (mirrors changePriority): rapid toggles must settle
  // on the last request's result, not whichever response lands last.
  const sequence = (ignoreDeadSequences.get(sourceId) ?? 0) + 1
  ignoreDeadSequences.set(sourceId, sequence)
  // Optimistic: reflect the toggle immediately so rapid clicks compute
  // the next target from the new value, not the stale one.
  currentDetail.ignore_dead = val
  const operation = enqueueIgnoreDeadOperation(sourceId, async () => {
    try {
      await ignoreDeadSource(sourceId, val)
      lastSavedIgnoreDead.set(sourceId, val)
      // Every landed write notifies the parent, mirroring
      // changePriority: emitting only for the latest sequence left the
      // parent list stale when a queued first toggle landed and the
      // second failed back to the first's value (R12).
      emit('updated', sourceId)
      if (
        ignoreDeadSequences.get(sourceId) === sequence &&
        version === requestVersion &&
        sourceId === props.sourceId &&
        detail.value === currentDetail
      ) {
        currentDetail.ignore_dead = val
      } else if (props.modelValue && sourceId === props.sourceId && detail.value !== currentDetail) {
        // Closed/reopened (or reloaded) while the write was in flight:
        // the visible detail can hold the pre-write value (R11, mirrors
        // changePriority).
        void loadDetail().catch(() => {})
      }
    } catch (e: unknown) {
      if (ignoreDeadSequences.get(sourceId) === sequence) {
        // Settle on the last successful toggle, not the pre-queue
        // display value (R9-10).
        if (
          version === requestVersion &&
          sourceId === props.sourceId &&
          detail.value === currentDetail
        ) {
          currentDetail.ignore_dead = lastSavedIgnoreDead.get(sourceId) ?? false
        }
        notify('保存失败：' + errMsg(e), 'error')
      }
    }
  }).finally(() => finishDetailWrite())
  await operation
}

async function changePriority(val: number) {
  if (!editReady.value || !detail.value) return
  const sourceId = props.sourceId
  const version = requestVersion
  const currentDetail = detail.value
  beginDetailWrite()
  if (!lastSavedPriorities.has(sourceId)) {
    lastSavedPriorities.set(sourceId, currentDetail.priority ?? 0)
  }
  const sequence = (prioritySequences.get(sourceId) ?? 0) + 1
  prioritySequences.set(sourceId, sequence)
  priorityPendingSources.value = new Set(priorityPendingSources.value).add(sourceId)
  currentDetail.priority = val
  const operation = enqueuePriorityOperation(sourceId, async () => {
    try {
      await updateSource(sourceId, { priority: val })
      lastSavedPriorities.set(sourceId, val)
      notify(`优先级改为 ${val}`)
      emit('updated', sourceId)
      if (props.modelValue && sourceId === props.sourceId && detail.value !== currentDetail) {
        // Closed/reopened (or reloaded) while the PUT was in flight: the
        // visible detail can hold the pre-write priority (R10).
        void loadDetail().catch(() => {})
      }
    } catch (e: unknown) {
      // Only the latest queued change may roll the display back, and
      // only to the last value the server actually accepted.
      if (
        prioritySequences.get(sourceId) === sequence &&
        version === requestVersion &&
        sourceId === props.sourceId &&
        detail.value === currentDetail
      ) {
        currentDetail.priority = lastSavedPriorities.get(sourceId) ?? 0
      }
      if (prioritySequences.get(sourceId) === sequence) {
        notify('保存失败：' + errMsg(e), 'error')
      }
    }
  }).finally(() => finishDetailWrite())
  try {
    await operation
  } finally {
    // A queued follow-up write keeps the source pending; only the last
    // settler clears it.
    if (!priorityQueues.has(sourceId)) {
      const next = new Set(priorityPendingSources.value)
      next.delete(sourceId)
      priorityPendingSources.value = next
    }
  }
}

function close() {
  emit('update:modelValue', false)
}

const nodeHeaders = [
  { title: '协议', key: 'protocol', minWidth: 84, sortable: false },
  { title: '服务器', key: 'server', minWidth: 150, sortable: false },
  { title: '区域', key: 'region', minWidth: 70, sortable: false },
  { title: '存活', key: 'alive', minWidth: 80, sortable: false },
  { title: '分数', key: 'score', minWidth: 110, sortable: false },
  { title: '', key: 'actions', minWidth: 64, sortable: false, align: 'end' as const },
]
const logHeaders = [
  { title: 'ID', key: 'id', minWidth: 64, sortable: false },
  { title: '结果', key: 'success', minWidth: 90, sortable: false },
  { title: '节点数', key: 'node_count', minWidth: 90, sortable: false },
  { title: '抓取时间', key: 'fetched_at', minWidth: 160, sortable: false },
]
</script>

<template>
  <v-navigation-drawer
    :model-value="modelValue"
    location="right"
    temporary
    width="680"
    @update:model-value="(v: boolean) => emit('update:modelValue', v)"
  >
    <div class="drawer-head">
      <div>
        <div class="text-subtitle-1 font-weight-bold">来源详情</div>
        <div v-if="detail" class="text-caption text-disabled mono">{{ detail.id.slice(0, 8) }}…</div>
      </div>
      <v-spacer />
      <v-btn icon="mdi-pencil-outline" variant="text" size="small" title="编辑" :disabled="!editReady || editLoading || loadingDetail || priorityPendingSources.has(sourceId)" @click="openEdit" />
      <v-btn icon="mdi-delete-outline" variant="text" size="small" color="error" title="删除" @click="handleDelete" />
      <v-btn icon="mdi-close" variant="text" size="small" @click="close" />
    </div>

    <v-divider />

    <v-tabs v-model="activeTab" color="primary" density="comfortable" @update:model-value="onTabChange">
      <v-tab value="info">基本信息</v-tab>
      <v-tab value="quota">额度</v-tab>
      <v-tab value="logs">抓取日志</v-tab>
      <v-tab value="nodes">节点列表</v-tab>
    </v-tabs>

    <v-window v-model="activeTab" @update:model-value="onTabChange">
      <!-- 基本信息 -->
      <v-window-item value="info">
        <v-card-text :loading="loadingDetail" style="min-height: 200px">
          <template v-if="detail">
            <v-list density="compact" lines="two">
              <v-list-item title="类型" :subtitle="detail.type === 'subscribe' ? '订阅（subscribe）' : '节点（node）'" />
              <v-list-item title="状态">
                <template #subtitle><StatusTag :status="detail.status" /></template>
              </v-list-item>
              <v-list-item title="标识符" :subtitle="detail.identifier || '—'" />
              <v-list-item title="描述" :subtitle="detail.info || '—'" />
              <v-list-item title="优先级">
                <template #subtitle>
                  <v-chip :color="priorityColor" size="small" variant="flat" class="mt-1">{{ priorityLabel }}</v-chip>
                </template>
              </v-list-item>
              <v-list-item title="忽略死亡">
                <template #subtitle>
                  <v-switch
                    :model-value="detail.ignore_dead ?? false"
                    density="compact"
                    hide-details
                    color="primary"
                    class="mt-1"
                    @update:model-value="(v: any) => handleIgnoreDead(!!v)"
                  />
                </template>
              </v-list-item>
              <v-list-item title="创建时间" :subtitle="formatDate(detail.created_at)" />
              <v-list-item title="更新时间" :subtitle="formatDate(detail.updated_at)" />
            </v-list>

            <!-- 节点存活概览 -->
            <v-row v-if="detail.alive_node_count != null || detail.latest_fetch_node_count != null" density="compact" class="mt-1">
              <v-col cols="6">
                <div class="text-caption text-disabled">最近抓取节点</div>
                <div class="text-h6">{{ detail.latest_fetch_node_count ?? '—' }}</div>
              </v-col>
              <v-col cols="6">
                <div class="text-caption text-disabled">存活 / 当前关联</div>
                <div class="text-h6" :class="(detail.alive_node_count ?? 0) > 0 ? 'text-success' : 'text-error'">
                  {{ detail.alive_node_count ?? '—' }} / {{ detail.current_node_count ?? '—' }}
                </div>
              </v-col>
              <v-col v-if="detail.current_node_count != null && detail.alive_node_count != null" cols="12">
                <v-progress-linear
                  :model-value="detail.current_node_count > 0
                    ? Math.round(((detail.alive_node_count ?? 0) / detail.current_node_count) * 100)
                    : 0"
                  :color="(detail.alive_node_count ?? 0) > 0 ? 'success' : 'error'"
                  height="8"
                  rounded
                />
              </v-col>
            </v-row>

            <div v-if="detail.content" class="mt-2">
              <div class="text-subtitle-2 mb-2">内容</div>
              <v-sheet rounded="lg" class="pa-3 mono content-box">
                {{ detail.content }}
              </v-sheet>
            </div>
          </template>
        </v-card-text>
      </v-window-item>

      <!-- 额度 -->
      <v-window-item value="quota">
        <v-card-text>
          <div v-if="hasQuota">
            <div class="d-flex align-center justify-space-between mb-2">
              <span class="text-subtitle-2">流量额度</span>
              <v-chip size="small" variant="tonal" :color="quotaPct >= 90 ? 'error' : quotaPct >= 70 ? 'warning' : 'success'">
                已用 {{ quotaPct }}%
              </v-chip>
            </div>
            <v-progress-linear
              :model-value="quotaPct"
              :color="quotaPct >= 90 ? 'error' : quotaPct >= 70 ? 'warning' : 'success'"
              height="14"
              rounded
              class="mb-3"
            />
            <v-row density="compact">
              <v-col cols="6">
                <div class="text-caption text-disabled">已用</div>
                <div class="text-h6">{{ formatBytes(quotaUsed) }}</div>
              </v-col>
              <v-col cols="6">
                <div class="text-caption text-disabled">总额</div>
                <div class="text-h6">{{ formatBytes(detail?.total) }}</div>
              </v-col>
              <v-col cols="6" class="mt-3">
                <div class="text-caption text-disabled">上传</div>
                <div>{{ formatBytes(detail?.upload) }}</div>
              </v-col>
              <v-col cols="6" class="mt-3">
                <div class="text-caption text-disabled">下载</div>
                <div>{{ formatBytes(detail?.download) }}</div>
              </v-col>
              <v-col cols="12" class="mt-3">
                <div class="text-caption text-disabled">到期</div>
                <div>{{ formatUnixDate(detail?.expire) }}</div>
              </v-col>
            </v-row>
            <v-alert type="info" variant="tonal" density="compact" class="text-caption mt-4">
              额度来自订阅响应的 subscription-userinfo 头，随每次抓取更新。
            </v-alert>
          </div>

          <div v-else>
            <v-alert type="warning" variant="tonal" density="compact" class="text-caption">
              该来源没有额度信息。只有机场订阅的响应头才会携带 subscription-userinfo。
            </v-alert>
            <div class="mt-4">
              <div class="text-subtitle-2 mb-2">手动设置优先级</div>
              <v-btn-toggle
                :model-value="detail?.priority ?? 0"
                mandatory
                color="primary"
                rounded="lg"
                @update:model-value="(v: any) => changePriority(Number(v))"
              >
                <v-btn v-for="p in priorityItems" :key="p.value" :value="p.value" size="small">{{ p.title }}</v-btn>
              </v-btn-toggle>
            </div>
          </div>
        </v-card-text>
      </v-window-item>

      <!-- 抓取日志 -->
      <v-window-item value="logs">
        <v-card-text>
          <v-data-table :headers="logHeaders" :items="fetchLogs" :loading="loadingLogs" density="compact" hide-default-footer :items-per-page="-1">
            <template #item.success="{ item }">
              <StatusTag :status="item.success ? '成功' : '失败'" />
            </template>
            <template #item.fetched_at="{ item }">{{ formatDate(item.fetched_at) }}</template>
            <template #no-data><div class="py-6 text-center text-disabled text-caption">暂无日志</div></template>
          </v-data-table>
        </v-card-text>
      </v-window-item>

      <!-- 节点列表 -->
      <v-window-item value="nodes">
        <v-card-text>
          <div class="text-caption text-disabled mb-2">
            共 {{ nodesTotal }} 个节点（最多展示 50 条），其中存活 {{ detail?.alive_node_count ?? 0 }} 个
          </div>
          <v-data-table :headers="nodeHeaders" :items="sourceNodes" :loading="loadingNodes" density="compact" hide-default-footer :items-per-page="-1">
            <template #item.alive="{ item }">
              <StatusTag :status="item.alive ? 'alive' : 'dead'" />
            </template>
            <template #item.score="{ item }">
              <v-progress-linear :model-value="Math.round(item.score * 100)" height="8" rounded color="primary" />
            </template>
            <template #item.actions="{ item }">
              <v-btn icon="mdi-arrow-top-right" size="x-small" variant="text" color="primary" @click="emit('open-node', item.id)" />
            </template>
            <template #no-data><div class="py-6 text-center text-disabled text-caption">暂无节点</div></template>
          </v-data-table>
        </v-card-text>
      </v-window-item>
    </v-window>

    <!-- 编辑对话框 -->
    <v-dialog v-model="editDialogVisible" max-width="600" scrollable>
      <v-card rounded="lg">
        <v-card-title>编辑来源</v-card-title>
        <v-card-text>
          <v-text-field v-model="editForm.identifier" label="标识符" class="mb-2" :disabled="editLoading" />
          <v-text-field v-model="editForm.info" label="描述" class="mb-2" :disabled="editLoading" />
          <v-select v-model="editForm.priority" :items="priorityItems" label="优先级" class="mb-2" :disabled="editLoading" />
          <template v-if="detail?.type === 'subscribe'">
            <v-textarea v-model="editForm.content" label="内容（每行一个条目）" rows="6" class="mono" :disabled="editLoading" />
            <v-alert type="info" variant="tonal" density="compact" class="text-caption mt-2">
              支持 https:// / expr: / exprdate: / extract: 四种格式
            </v-alert>
          </template>
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" @click="editDialogVisible = false">取消</v-btn>
          <v-btn color="primary" :loading="editLoading" :disabled="!editReady" @click="submitEdit">保存</v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>
  </v-navigation-drawer>
</template>

<style scoped>
.drawer-head {
  display: flex;
  align-items: center;
  gap: 4px;
  padding: 12px 16px;
}
.content-box {
  max-height: 240px;
  overflow: auto;
  white-space: pre-wrap;
  word-break: break-all;
  font-size: 11px;
  background: rgba(var(--v-border-color), 0.08);
}
</style>
