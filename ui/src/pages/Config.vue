<script setup lang="ts">
import { ref, reactive, computed, onMounted } from 'vue'
import ExprEditor from '../components/ExprEditor.vue'
import { getConfig, getConfigDocs, updateConfig } from '../api/config'
import type { ConfigMap } from '../types/api'
import { errMsg } from '../utils/error'
import { notify } from '../utils/notify'

// Keys with friendly labels; all others rendered generically
const KEY_LABELS: Record<string, string> = {
  dist_max_nodes: '最大分发节点数',
  score_jitter_aggregate: '抖动聚合方式（median 或 mean）',
  fetch_dead_window_days: '来源拉取 dead 判断窗口（天）',
  node_dead_window_days: '节点全 dead 判断窗口（天）',
  fetch_history_window_days: '抓取历史保留天数',
  initial_check_history_days: '初筛历史保留天数（已弃用）',
  deep_check_history_days: '复筛历史保留天数（已弃用）',
  score_decay_alpha: 'EWMA 衰减因子',
  score_weight_latency: '评分权重·延迟',
  score_weight_stability: '评分权重·稳定性',
  grade_s_min: 'S 级最低分（评分 0~1）',
  grade_a_min: 'A 级最低分（评分 0~1）',
  grade_b_min: 'B 级最低分（评分 0~1）',
  grade_c_min: 'C 级最低分（评分 0~1）',
  grade_jitter_weight: '抖动权重（×抖动计入等效延迟）',
  grade_fail_cost_ms: '失败惩罚成本 (ms)',
  min_fetch_samples: 'fetch dead 触发最少记录数',
  min_check_samples: 'node dead 触发最少初筛数',
  cleanup_interval_minutes: '历史清理周期（分钟）',
  default_sponsor_text: '默认出口标识（无匹配时追加）',
  node_name_template: '节点命名模板（expr-lang；speed 标签里的 M 表示 MB/s，如 47M = 47 MB/s ≈ 376 Mbps）',
  fetch_interval_minutes: '抓取间隔（分钟）',
  filename_clash: 'Clash 配置文件名',
  filename_singbox: 'Sing-box 配置文件名',
  filename_base64: 'Base64 配置文件名',
  score_latency_curve_k: '延迟评分对数衰减曲线斜率 (k)',
  score_jitter_linear_threshold_ms: '抖动线性阈值 (ms)',
  score_max_latency_ms: '延迟归一化锚点 (ms)',
  score_max_jitter_ms: '抖动归一化锚点 (ms)',
  node_distribute_filter: '分发过滤器（expr-lang，返回 true 则不分发）',
  node_alive_check_window_minutes: '存活联合评价窗口（分钟，0=单次提交即决定）',
  node_alive_sparse_hours: '单票补样上限（小时，0=不补）',
  check_run_history_days: 'Checker 提交记录最大历史天数',
  check_rep_per_server: '每入口每轮探测代表数（至少 1）',
  check_rep_min_group: '小源全测阈值（活节点数≤此值不抽代表）',
  ingress_max_new_per_source: '免费源每轮新节点上限（0=不限）',
  ingress_backlog_soft: '积压限流·起始积压（未测节点数）',
  ingress_backlog_hard: '积压限流·重度积压阈值',
  ingress_backlog_soft_cap: '积压超起始值后每轮新节点上限',
  ingress_backlog_hard_cap: '积压超重度阈值后每轮新节点上限',
  node_dead_retention_days: '死透归档保留天数（0=不归档）',
  node_exhausted_archive_hours: '曾成功过、此后持续失败多少小时后归档',
  node_exhausted_min_checks: '归档前至少被测过的次数',
  cf_per_worker_max: '每地区·每个 CF Worker 最多入口数',
  dist_region_other_max: '每地区·非 CF 节点上限',
  dist_allow_paid_selfsigned: '允许付费/最高来源使用自签证书',
  dist_allow_plaintext: '允许明文 HTTP/SOCKS 代理（危险）',
  dist_selfsigned_fallback: '自签兜底策略',
  dist_per_path_max: '同一路径最多分发数',
  dist_require_ipv4: '只分发有 A 记录的入口（0=不限制）',
  cf_module: 'Cloudflare 号池模块（1=开 / 0=关）',
  ech_enabled: '启用 ECH 注入（1=开 / 0=关）',
  check_dead_probation_hours: '新节点全测窗口（小时，超龄后按轮转档位探测）',
  node_never_alive_min_checks: '从未存活节点归档阈值（已测次数，0=不按次数归档）',
  dist_cf_port_variants: '自建 Worker 端口冗余（逗号分隔，如 8443；空=关闭）',
  check_unverified_min_score_pct: '强制补测门槛（百分比，0=关闭）',
  ingress_max_per_endpoint: '入池·同一端点最大新节点数',
  ingress_zero_yield_quota: '入池·零产出协议配额',
  node_never_alive_retention_days: '从未存活节点保留天数（0=不归档）',
  dist_profile_update_interval: '订阅 profile 更新间隔（小时）',
  distribute_per_egress_max: '同一出口最多分发数（仍然生效：selector.go capByEgress 按出口聚合后截断）',
}

const loading = ref(false)
const saving = ref(false)
// The distribution panel renders before the config arrives; its
// controls stay disabled until then or edits land on empty defaults
// and are overwritten when the load lands (R11).
const configLoaded = ref(false)
const serverKeys = ref<string[]>([])
const configEtag = ref('')
const localConfig = reactive<ConfigMap>({})
const search = ref('')

const EXPR_KEYS = ['node_name_template', 'node_distribute_filter']
const DIST_KEYS = ['cf_per_worker_max', 'dist_region_other_max', 'dist_allow_paid_selfsigned', 'dist_allow_plaintext', 'dist_selfsigned_fallback', 'dist_require_ipv4']
// Inert keys stay separate from backend-owned machine state.
// grade_*_ms / priority_ratio / *_check_history_days are inert: the grade band is
// cut from the score (scoring/grade.go) so nothing reads the millisecond edges,
// priority_ratio is no longer read, and the two history keys were
// superseded by check_run_history_days. grade_*_min is the opposite case: it is
// what actually decides the band, so it must stay visible.
const HIDE_KEYS = [
  'dead_latency_ms', 'score_weight_speed', 'grade_s_ms', 'grade_a_ms', 'grade_b_ms', 'grade_c_ms',
  'priority_ratio', 'initial_check_history_days', 'deep_check_history_days',
]
// Astra-19：旧后端没有所有权响应头时，仍须隐藏全部当前系统维护键。
const FALLBACK_MACHINE_KEYS = [
  'check_urgent_ids', 'cf_exhausted_ids', 'cf_exhausted_day', 'cf_retest_ids',
  'cf_retest_generations', 'cf_exhausted_state',
  'cf_module', 'subscribe_token', 'extaccess_public_host',
  'cf_usage_*', 'cf_retest_claim_*',
]
const machinePatterns = ref<string[]>([...FALLBACK_MACHINE_KEYS])

function headerKeys(value: unknown): string[] {
  return typeof value === 'string' ? value.split(',').map((key) => key.trim()).filter(Boolean) : []
}

function refreshMachineKeys(value: unknown, fallbackOnMissing = false) {
  if (typeof value === 'string') {
    // 空清单只可能是后端异常：宁可退回内置清单，也不能把系统维护键全放出来。
    const keys = headerKeys(value)
    machinePatterns.value = keys.length ? keys : [...FALLBACK_MACHINE_KEYS]
  } else if (fallbackOnMissing) {
    machinePatterns.value = [...FALLBACK_MACHINE_KEYS]
  }
}

function isMachineKey(key: string): boolean {
  return machinePatterns.value.some((pattern) =>
    pattern.endsWith('*') ? key.startsWith(pattern.slice(0, -1)) : key === pattern,
  )
}

function isEditableKey(key: string): boolean {
  return !HIDE_KEYS.includes(key) && !isMachineKey(key)
}
const FALLBACK_OPTS = [
  { title: '不足即补（推荐）', value: 'short' },
  { title: '仅空白地区补', value: 'empty' },
  { title: '从不补（最严格）', value: 'none' },
]
const showPlainWarn = ref(false)
function setDistBool(k: string, v: boolean) {
  if (!configLoaded.value || loading.value) return
  if (k === 'dist_allow_plaintext' && v) { showPlainWarn.value = true; return }
  localConfig[k] = v ? '1' : '0'
}
function confirmPlaintext() {
  if (!configLoaded.value || loading.value) { showPlainWarn.value = false; return } localConfig['dist_allow_plaintext'] = '1'; showPlainWarn.value = false }

const DEFAULTS: Record<string, string> = {
  dist_max_nodes: '200',
  fetch_dead_window_days: '7',
  node_dead_window_days: '4',
  fetch_history_window_days: '7',
  score_decay_alpha: '0.7',
  score_weight_latency: '0.7',
  score_weight_stability: '0.3',
  score_latency_curve_k: '0.3',
  score_jitter_linear_threshold_ms: '200',
  grade_s_min: '0.85',
  grade_a_min: '0.78',
  grade_b_min: '0.60',
  grade_c_min: '0.35',
  grade_jitter_weight: '2.0',
  grade_fail_cost_ms: '3000',
  cleanup_interval_minutes: '30',
  default_sponsor_text: '',
  node_distribute_filter: '',
  filename_clash: 'Paily Connect.yaml',
  filename_singbox: 'Paily Connect.json',
  filename_base64: 'Paily Connect.txt',
  node_alive_check_window_minutes: '240',
  node_alive_sparse_hours: '24',
  check_run_history_days: '7',
  cf_per_worker_max: '4',
  dist_region_other_max: '16',
  dist_allow_paid_selfsigned: '1',
  dist_allow_plaintext: '0',
  dist_selfsigned_fallback: 'short',
  dist_require_ipv4: '0',
}

function replaceConfig(data: ConfigMap) {
  // Astra-19 / A-15：只保留服务端实际返回的值，不能把未保存的草稿留在表单中。
  for (const key of Object.keys(localConfig)) delete localConfig[key]
  serverKeys.value = Object.keys(data)
  Object.assign(localConfig, data)
  for (const [key, value] of Object.entries(DEFAULTS)) {
    if (!serverKeys.value.includes(key)) {
      serverKeys.value.push(key)
      localConfig[key] = value
    }
  }
}

async function loadConfig() {
  if (loading.value || saving.value) return
  loading.value = true
  try {
    // 说明与值并行加载：说明失败不应挡住配置页本身。
    const [res, docs] = await Promise.all([
      getConfig(),
      // 说明文档失败不挡配置页，但不能吞得毫无痕迹：真实错误进 console。
      getConfigDocs().catch((e) => {
        console.warn('[Config] config docs failed', e)
        return { data: {} }
      }),
    ])
    configDocs.value = docs.data ?? {}
    configEtag.value = res.headers.etag ?? ''
    refreshMachineKeys(res.headers['x-paily-machine-keys'], true)
    replaceConfig(res.data)
    configLoaded.value = true
  } catch (err) {
    console.warn('加载配置失败', err)
    notify('加载配置失败：' + errMsg(err), 'error')
  } finally {
    loading.value = false
  }
}

function validate(): boolean {
  const fh = Number(localConfig['fetch_history_window_days'])
  const fd = Number(localConfig['fetch_dead_window_days'])
  const ih = Number(localConfig['check_run_history_days'])
  const nd = Number(localConfig['node_dead_window_days'])

  if (fh > 0 && fh < fd) {
    notify('抓取历史保留天数必须 ≥ 来源死亡判定天数', 'error')
    return false
  }
  if (ih > 0 && ih < nd) {
    notify('Checker 提交历史保留天数必须 ≥ 节点死亡判定天数', 'error')
    return false
  }
  return true
}

async function saveConfig() {
  if (loading.value || saving.value || !serverKeys.value.length || !validate()) return
  saving.value = true
  try {
    // 后端 PUT /config 绑定 map[string]string：滑杆是 v-model.number，
    // 直接发送会得到 number，请求体在绑定阶段就会 400。统一转字符串。
    const payload: ConfigMap = {}
    for (const k of editableKeys.value) payload[k] = String(localConfig[k] ?? '')
    const response = await updateConfig(payload, configEtag.value)
    configEtag.value = response.headers.etag ?? configEtag.value
    refreshMachineKeys(response.headers['x-paily-machine-keys'])
    // Edits made while the request was in flight are newer than the
    // submitted snapshot: keep them instead of letting the refill
    // overwrite them (friend item 19 tail).
    const inFlightEdits: ConfigMap = {}
    for (const [key, sent] of Object.entries(payload)) {
      const current = String(localConfig[key] ?? '')
      if (current !== sent) inFlightEdits[key] = current
    }
    replaceConfig(response.data)
    const retained = Object.keys(inFlightEdits).filter((key) => isEditableKey(key))
    for (const key of retained) localConfig[key] = inFlightEdits[key]
    const discarded = Object.keys(inFlightEdits).filter((key) => !retained.includes(key))
    const ignored = headerKeys(response.headers['x-paily-ignored-keys'])
    const unrecognized = headerKeys(response.headers['x-paily-unrecognized-keys'])
    const warnings: string[] = []
    if (ignored.length) warnings.push(`系统维护键：${ignored.join('、')}`)
    if (unrecognized.length) warnings.push(`未识别键：${unrecognized.join('、')}`)
    const messages: string[] = []
    if (warnings.length) {
      messages.push(retained.length
        ? `以下键未保存：${warnings.join('；')}`
        : `以下键未保存（其余配置已保存）：${warnings.join('；')}`)
    }
    if (discarded.length) messages.push(`以下键保存期间变为系统维护键，本地修改未保留：${discarded.join('、')}`)
    if (retained.length) messages.push('已提交的配置已保存，仍有新的未保存修改')
    // 单一 snackbar 会覆盖前一条通知，因此合并消息而不是连续通知。
    notify(messages.length ? messages.join('；') : '配置已保存', warnings.length || discarded.length ? 'warning' : 'success')
  } catch (err) {
    console.warn('保存配置失败', err)
    notify('保存失败：' + errMsg(err), 'error')
  } finally {
    saving.value = false
  }
}

// 每个配置项的说明来自后端 configs.description（ConfigDocs 在启动时写入），
// 让页面能回答「这个数字为什么是这个值」，而不只是显示它。
const configDocs = ref<Record<string, string>>({})
function docOf(key: string): string {
  return configDocs.value[key] ?? ''
}

const editableKeys = computed(() => serverKeys.value.filter(isEditableKey))

const normalKeys = computed(() =>
  editableKeys.value.filter((k) => !EXPR_KEYS.includes(k) && !DIST_KEYS.includes(k) && (!search.value || k.includes(search.value) ||
    (KEY_LABELS[k] ?? '').includes(search.value))),
)

// 把 0~1 的键渲染成滑杆
const RATIO_KEYS = ['score_decay_alpha', 'score_weight_latency', 'score_weight_stability']

onMounted(loadConfig)
</script>

<template>
  <div>
    <div class="page-head">
      <div>
        <h1 class="page-title">运行时配置</h1>
        <p class="page-sub">配置写入后按类型异步刷新评分或缓存，刷新失败会记录日志</p>
      </div>
      <div class="d-flex ga-2">
        <v-btn variant="tonal" prepend-icon="mdi-refresh" :loading="loading" :disabled="saving" @click="loadConfig">重新加载</v-btn>
        <v-btn color="primary" prepend-icon="mdi-content-save" :loading="saving" :disabled="loading || !serverKeys.length" @click="saveConfig">保存全部</v-btn>
      </div>
    </div>

    <v-card flat rounded="xl" class="mb-4">
      <v-card-text class="pb-0">
        <v-text-field
          v-model="search"
          prepend-inner-icon="mdi-magnify"
          label="搜索配置项（仅下方列表，分发规则/表达式面板始终显示）"
          density="compact"
          hide-details
          clearable
          class="mb-3"
        />
      </v-card-text>
    </v-card>

    <v-sheet color="surface-container" rounded="lg" class="mb-4 pa-4">
      <div class="text-subtitle-1 mb-2">分发规则</div>
      <v-row density="compact">
        <v-col cols="12" sm="6">
          <v-text-field :disabled="!configLoaded || loading" v-model="localConfig['cf_per_worker_max']" type="number" variant="filled" hide-details :label="KEY_LABELS['cf_per_worker_max']" />
        </v-col>
        <v-col cols="12" sm="6">
          <v-text-field :disabled="!configLoaded || loading" v-model="localConfig['dist_region_other_max']" type="number" variant="filled" hide-details :label="KEY_LABELS['dist_region_other_max']" />
        </v-col>
      </v-row>
      <v-divider class="my-3" />
      <div class="d-flex align-center justify-space-between">
        <div class="text-body-2">{{ KEY_LABELS['dist_allow_paid_selfsigned'] }}</div>
        <v-switch :disabled="!configLoaded || loading" :model-value="localConfig['dist_allow_paid_selfsigned']==='1'" @update:model-value="(v:any)=>setDistBool('dist_allow_paid_selfsigned', v)" color="primary" hide-details density="compact" class="flex-grow-0 ml-4" />
      </div>
      <v-divider class="my-3" />
      <div class="d-flex align-center justify-space-between">
        <div class="text-body-2">{{ KEY_LABELS['dist_selfsigned_fallback'] }}</div>
        <v-select :disabled="!configLoaded || loading" :items="FALLBACK_OPTS" v-model="localConfig['dist_selfsigned_fallback']" variant="filled" density="compact" hide-details class="flex-grow-0" style="max-width: 200px" />
      </div>
      <v-divider class="my-3" />
      <div class="d-flex align-center justify-space-between">
        <div class="text-body-2">{{ KEY_LABELS['dist_require_ipv4'] }}</div>
        <v-switch :disabled="!configLoaded || loading" v-model="localConfig['dist_require_ipv4']" true-value="1" false-value="0" color="primary" hide-details density="compact" class="flex-grow-0 ml-4" />
      </div>
      <v-divider class="my-3" />
      <div class="d-flex align-center justify-space-between">
        <div>
          <div class="text-body-2">{{ KEY_LABELS['dist_allow_plaintext'] }}</div>
          <div class="text-caption text-medium-emphasis">不加密，可被窃听/篡改，默认关闭</div>
        </div>
        <v-switch :disabled="!configLoaded || loading" :model-value="localConfig['dist_allow_plaintext']==='1'" @update:model-value="(v:any)=>setDistBool('dist_allow_plaintext', v)" color="error" hide-details density="compact" class="flex-grow-0 ml-4" />
      </div>
    </v-sheet>

    <v-card flat rounded="xl" :loading="loading">
      <v-card-text>
        <v-row density="compact">
          <v-col v-for="key in normalKeys" :key="key" cols="12" md="6" lg="4">
            <v-text-field
              v-if="!RATIO_KEYS.includes(key)"
              v-model="localConfig[key]"
              :disabled="!configLoaded || loading"
              :label="KEY_LABELS[key] ?? key"
              :hint="docOf(key) || key"
              persistent-hint
              density="comfortable"
              class="mb-2"
            />
            <div v-else class="mb-2">
              <div class="text-caption mb-1">{{ KEY_LABELS[key] ?? key }}</div>
              <div class="d-flex align-center ga-3">
                <v-slider
                  v-model.number="localConfig[key]"
                  :disabled="!configLoaded || loading"
                  :min="0"
                  :max="1"
                  :step="0.05"
                  hide-details
                  color="primary"
                  class="flex-grow-1"
                />
                <v-text-field
                  v-model="localConfig[key]"
                  :disabled="!configLoaded || loading"
                  density="compact"
                  hide-details
                  style="max-width: 88px"
                />
              </div>
            </div>
          </v-col>
        </v-row>

        <v-divider class="my-4" />

        <div v-if="serverKeys.includes('node_name_template')" class="mb-4">
          <div class="text-subtitle-2 mb-2">节点命名模板（expr-lang）</div>
          <ExprEditor
            v-model="localConfig['node_name_template']"
            :disabled="!configLoaded || loading"
            target="node-name"
            placeholder="例：'[' + node.protocol + '] ' + node.region_flag + node.region + ' ' + node.seq"
          />
        </div>

        <div v-if="serverKeys.includes('node_distribute_filter')">
          <div class="text-subtitle-2 mb-2">分发过滤器（expr-lang，返回 true 则不分发）</div>
          <ExprEditor
            v-model="localConfig['node_distribute_filter']"
            :disabled="!configLoaded || loading"
            placeholder="例：Latency > 3000　返回 true 的节点将被排除"
          />
        </div>

        <div v-if="serverKeys.length === 0 && !loading" class="py-8 text-center text-disabled">
          暂无配置项
        </div>
      </v-card-text>
    </v-card>

    <v-dialog v-model="showPlainWarn" max-width="480">
      <v-card>
        <v-card-title>启用明文代理？</v-card-title>
        <v-card-text>
          明文 HTTP / SOCKS 代理不加密：链路上的任何人都能窃听、篡改你的流量，也能冒充节点做中间人。开启后这些节点会进入订阅。除非你完全清楚风险，否则请保持关闭。
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" @click="showPlainWarn = false">取消</v-btn>
          <v-btn color="error" variant="flat" @click="confirmPlaintext">我已知晓，仍要启用</v-btn>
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
