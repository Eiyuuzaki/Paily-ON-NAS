<script setup lang="ts">
import { ref, reactive, onMounted, computed } from 'vue'
import { getCFStatus, activateCF, deactivateCF, getCFAccounts, createCFAccount, updateCFAccount, deleteCFAccount, checkCFAccount, getCFSummary, setCFToken, getAccountUsage, type CFAccount, type CFSummary } from '../api/cf'
import { getExtAccess } from '../api/extaccess'
import { errMsg } from '../utils/error'
import { notify } from '../utils/notify'
import { linkBase } from '../utils/apiBase'

// ── activation ───────────────────────────────────────────────────────
const activated = ref<boolean | null>(null) // null = loading
const repoUrl = ref("")
const repoInput = ref("")
const activating = ref(false)
let bootstrapSeq = 0

async function loadStatus(isCurrent: () => boolean = () => true) {
  if (!isCurrent()) return
  const res = await getCFStatus()
  if (!isCurrent()) return
  activated.value = res.data.activated
  repoUrl.value = res.data.repo_url || ""
}

async function activate() {
  if (!repoInput.value.trim()) return notify("请输入 GitHub 项目地址", "warning")
  // An in-flight bootstrap must not overwrite the activation result (R11).
  bootstrapSeq++
  activating.value = true
  try {
    const res = await activateCF(repoInput.value.trim())
    activated.value = true
    repoUrl.value = res.data.repo_url
    notify("CF 模块已激活")
    await reloadAll()
  } catch (e: unknown) {
    notify("激活失败：" + errMsg(e), "error")
  } finally { activating.value = false }
}

const deactivating = ref(false)
async function deactivate() {
  if (deactivating.value) return
  deactivating.value = true
  bootstrapSeq++
  // Invalidate every in-flight load: a reloadAll that started before
  // deactivation must not refill account/usage state afterwards
  // (reaudit5 deploy L10). The seq counters are declared below; by the
  // time this runs the setup has finished, so they are initialized.
  reloadSeq++
  accountsSeq++
  summarySeq++
  usagesSeq++
  extAccessSeq++
  try {
    await deactivateCF()
    activated.value = false
    accounts.value = []
    summary.value = null
    usageMap.value = {}
    notify("已停用 CF 模块")
  } catch (e: unknown) {
    // A rejected promise here was left unhandled: nothing on screen changed.
    notify("停用失败：" + errMsg(e), "error")
  } finally {
    deactivating.value = false
  }
}


// ── accounts ─────────────────────────────────────────────────────────
const accounts = ref<CFAccount[]>([])
// R15 E-4/E-6: loadError lives here so a later successful account load
// can clear the bootstrap banner; each refresh collects its own loader
// reasons so overlapping refreshes cannot mix their warnings.
const loadError = ref("")
let reloadSeq = 0
function noteLoadFailure(message: string, sink?: string[]) {
  if (sink) sink.push(message)
  notify(message, 'error')
}
const accountsLoaded = ref(false)
const accountsError = ref("")
const loading = ref(false)
const dialogVisible = ref(false)
const isEditing = ref(false)
const editingId = ref("")
const form = reactive({ name: "", role: "backup", worker_url: "", worker_name: "", subdomain: "", node_hosts: "", uuid: "", note: "" })

const healthColor = (h: string) =>
  h === "ok" ? "success" : h === "degraded" ? "warning" : h === "exhausted" ? "info" : h === "down" ? "error" : "grey"
const healthText = (h: string) =>
  ({ ok: "正常", degraded: "入口偏少", down: "宕机", exhausted: "配额耗尽", unknown: "未知" }[h] || h)
const roleText = (r: string) => ({ main: "主力", backup: "备用", asset: "资产" }[r] || r)

let accountsSeq = 0
const accountHealthVersions = new Map<string, number>()

// Returns true when this call's snapshot landed, false when it failed
// (accountsError carries the reason), null when superseded — callers
// that must warn about a failed refresh cannot use try/catch, since
// the failure is swallowed here into state (R12).
async function loadAccounts(isCurrent: () => boolean = () => true, sink?: string[]): Promise<boolean | null> {
  if (!isCurrent()) return null
  const seq = ++accountsSeq
  const healthVersions = new Map(accountHealthVersions)
  accountsLoaded.value = false
  loading.value = true
  try {
    const res = await getCFAccounts()
    if (seq !== accountsSeq) return null
    // A check that landed while this list was in flight is newer than
    // the snapshot: keep its health fields (R9-08).
    accounts.value = res.data.data.map((account) => {
      if ((accountHealthVersions.get(account.id) ?? 0) === (healthVersions.get(account.id) ?? 0)) {
        return account
      }
      const current = accounts.value.find((item) => item.id === account.id)
      return current
        ? { ...account, health: current.health, last_check_at: current.last_check_at }
        : account
    })
    accountsLoaded.value = true
    accountsError.value = ""
    loadError.value = ""
    return true
  } catch (e) {
    if (seq !== accountsSeq) return null
    accountsLoaded.value = false
    accountsError.value = errMsg(e)
    noteLoadFailure('加载账号失败：' + errMsg(e), sink)
    return false
  } finally {
    if (seq === accountsSeq) loading.value = false
  }
}

// 账号的完整字段（uuid / worker_name / subdomain / note）只在 /cf/accounts 里，
// /cf/summary 的 accounts 是带统计的精简投影。表格必须用完整记录，
// 统计字段从 summary 按 id 合并进来，避免编辑对话框读到 undefined 后把原值清空。
async function reloadAll() {
  const failures: string[] = []
  const gen = ++reloadSeq
  const isCurrent = () => gen === reloadSeq
  const results = await Promise.all([
    loadAccounts(isCurrent, failures),
    loadSummary(isCurrent, failures),
    loadExtToken(isCurrent, failures),
  ])
  results.push(await loadUsages(isCurrent, true, failures))
  if (gen !== reloadSeq) return { ok: true, failures: [] }
  // Null means a newer loader owns the state; only an actual failure fails this refresh (E-5).
  return { ok: !results.some((result) => result === false), failures }
}

// R15 E-5: manual refresh must not discard the result; a single
// failure (incl. usage-only) already notified its specific reason,
// multiple failures merge into one final warning (E-4).
async function handleReload() {
  const { ok, failures } = await reloadAll()
  if (!ok && failures.length > 1) {
    notify('部分数据刷新失败：' + failures.join('；'), 'warning')
  }
}

const saving = ref(false)
let dialogSession = 0

function openCreate() {
  // A new dialog session must not inherit the previous session's
  // in-flight save state (cross-review: saving stuck true forever).
  saving.value = false
  dialogSession++
  isEditing.value = false
  Object.assign(form, { name: "", role: "backup", worker_url: "", worker_name: "", subdomain: "", node_hosts: "", uuid: "", note: "" })
  dialogVisible.value = true
}

function openEdit(a: CFAccount) {
  saving.value = false
  // A24: resolve against the account list so the form never starts
  // from a summary-stale copy.
  const fresh = accounts.value.find((x) => x.id === a.id) ?? a
  a = fresh
  dialogSession++
  isEditing.value = true
  editingId.value = a.id
  Object.assign(form, { name: a.name, role: a.role, worker_url: a.worker_url, worker_name: a.worker_name, subdomain: a.subdomain, node_hosts: a.node_hosts ?? "", uuid: a.uuid, note: a.note })
  dialogVisible.value = true
}

async function save() {
  if (saving.value) return
  if (!form.name.trim()) return notify("名称必填", "warning")
  // A6: capture the dialog session and target up front. A late
  // response may only close/notify for its own session — cancelling
  // and opening another account must not lose that dialog to this one.
  const session = dialogSession
  const editing = isEditing.value
  const targetId = editingId.value
  const payload = { ...form }
  saving.value = true
  try {
    if (editing) await updateCFAccount(targetId, payload)
    else await createCFAccount(payload)
    if (session === dialogSession) {
      dialogVisible.value = false
      notify(editing ? "已更新" : "已添加")
    }
  } catch (e: unknown) {
    if (session === dialogSession) notify("保存失败：" + errMsg(e), "error")
    return
  } finally {
    if (session === dialogSession) saving.value = false
  }
  // Refresh outside the save's try: a refresh failure must not read
  // as a save failure and invite a duplicate create on retry.
  const { ok: refreshed, failures } = await reloadAll()
  if (!refreshed && session === dialogSession) {
    // reloadAll also covers summary/ext-token/usages, not just the list.
    notify(`已保存，但部分数据刷新失败：${failures.join('；') || '未知原因'}`, "warning")
  }
}

const removing = ref<Set<string>>(new Set())
async function remove(a: CFAccount) {
  if (removing.value.has(a.id)) return
  if (!confirm(`删除账号 ${a.name}？`)) return
  removing.value = new Set(removing.value).add(a.id)
  try {
    await deleteCFAccount(a.id)
    notify("已删除")
  } catch (e: unknown) {
    notify("删除失败：" + errMsg(e), "error")
    return
  } finally {
    const next = new Set(removing.value)
    next.delete(a.id)
    removing.value = next
  }
  // Keep a successful delete distinct from a failed follow-up refresh (E-5).
  const { ok: refreshed, failures } = await reloadAll()
  if (!refreshed) {
    notify(`已删除，但部分数据刷新失败：${failures.join('；') || '未知原因'}`, "warning")
  }
}

const checking = ref<Set<string>>(new Set())
const checkSequences = new Map<string, number>()
async function check(a: CFAccount, refreshSummary = true) {
  // The verdict describes the worker_url it probed; if the account was
  // edited mid-flight the result must not land on the new URL (R11).
  const probedUrl = a.worker_url
  const probedHosts = a.node_hosts
  const sequence = (checkSequences.get(a.id) ?? 0) + 1
  checkSequences.set(a.id, sequence)
  checking.value = new Set(checking.value).add(a.id)
  try {
    const res = await checkCFAccount(a.id)
    if (checkSequences.get(a.id) !== sequence) return
    // 表格渲染的是 mergedAccounts 里 computed 生成的普通对象副本，行内按钮传进来的
    // 就是那份副本：改它既不会写回 accounts，也不会触发重渲染（它不是响应式代理）。
    // 所以必须按 id 找回 accounts 里的原对象再改。"全部探活"看起来有效只是因为它在
    // 循环结束后调了 loadSummary()，让 summary 换了新值、computed 重算了一遍。
    const t = accounts.value.find((x) => x.id === a.id)
    if (res.data.discarded || !t || t.worker_url !== probedUrl || t.node_hosts !== probedHosts) {
      notify(`${a.name}: 账号已变更或删除，探活结果已丢弃`, "warning")
      return
    }
    t.health = res.data.health
    t.last_check_at = res.data.checked_at
    accountHealthVersions.set(a.id, (accountHealthVersions.get(a.id) ?? 0) + 1)
    notify(`${a.name}: ${healthText(res.data.health)}`, res.data.health === "ok" ? "success" : "warning")
    // The header aggregates (cf_alive / probes / remaining quota) are
    // summary-derived; checkAll refreshed them after its loop but a
    // single check left them contradicting the row (R12). checkAll
    // passes false and refreshes once at the end instead.
    if (refreshSummary) await loadSummary()
  } catch (e: unknown) {
    if (checkSequences.get(a.id) === sequence) notify("探活失败：" + errMsg(e), "error")
  } finally {
    if (checkSequences.get(a.id) === sequence) {
      const next = new Set(checking.value)
      next.delete(a.id)
      checking.value = next
    }
  }
}

// ── summary ──────────────────────────────────────────────────────────
const summary = ref<CFSummary | null>(null)
const summaryLoaded = ref(false)
const summaryStale = ref(false)

let summarySeq = 0

async function loadSummary(isCurrent: () => boolean = () => true, sink?: string[]): Promise<boolean | null> {
  if (!isCurrent()) return null
  const seq = ++summarySeq
  summaryLoaded.value = false
  try {
    const res = await getCFSummary()
    if (seq !== summarySeq) return null
    summary.value = res.data
    summaryLoaded.value = true
    summaryStale.value = false
    return true
  } catch (e) {
    if (seq !== summarySeq) return null
    summaryLoaded.value = false
    summaryStale.value = summary.value !== null
    // The previous numbers stay on screen; say that they are no longer fresh.
    console.warn('[CFPanel] summary failed', e)
    noteLoadFailure('加载 CF 统计失败：' + errMsg(e), sink)
    return false
  }
}

// 表格用完整账号记录，统计字段（node_alive / node_total）按 id 从 summary 合并。
// summary.accounts 是精简投影，不能直接当 CFAccount 用。
const mergedAccounts = computed(() => {
  const byId = new Map((summary.value?.accounts ?? []).map((a) => [a.id, a]))
  // A24: summary is a stale-able projection; only its node counts may
  // merge. Name, health and timestamps stay with the account list and
  // live check results, or an old summary overwrites fresh values and
  // the edit form writes the old name back.
  return accounts.value.map((a) => {
    const s = byId.get(a.id)
    return { ...a, node_alive: s?.node_alive ?? 0, node_total: s?.node_total ?? 0 }
  })
})

// 每号配额取自接口，而不是写死 100k。两个数字目前相同，所以写死时看不出问题；
// 一旦后端调配额，比例与轴标会一起错，而且不会有任何报错。
const quotaDaily = computed(() => {
  const daily = summary.value?.quota_daily
  return typeof daily === 'number' ? daily : 100000
})
const enabledAccounts = computed(() => accounts.value.filter((a) => a.enabled))
// Astra-18 / D-18：初筛和复筛都计入启用账号池。服务端明确返回的 0 不能回退；
// 只有老后端缺少 quota_total 时，才按启用账号数推算同口径的额度。
const quotaTotal = computed(() => {
  const total = summary.value?.quota_total
  return typeof total === 'number' ? total : enabledAccounts.value.length * quotaDaily.value
})
// 零额度态必须等账号与汇总都成功落定：老后端缺少 quota_total 时依赖账号数，
// 任一输入还未就绪时算出的 0 不是「无启用账号」，不能误导用户。
const zeroQuota = computed(() => accountsLoaded.value && summaryLoaded.value && summary.value !== null && quotaTotal.value === 0)
const quotaTotalK = computed(() => quotaTotal.value === 0 ? 0 : quotaTotal.value / 1000)

// 全池真实用量 = Σ 每号 analytics 用量（只计启用且读到的号）。
//
// 探针也是经过 Worker 的请求，本来就会被配额计数——它是用量的子集，不是
// 第二个独立指标。所以两者画在同一根条上：底色段是全池用量，斜纹叠加段是
// 其中属于我们自己的探针部分。并排两根条会让人误以为可以相加。
const poolUsage = computed(() => {
  let sum = 0
  let known = 0
  let enabled = 0
  for (const a of accounts.value) {
    if (!a.enabled) continue
    enabled++
    const v = usageMap.value[a.id]
    if (v !== undefined && v >= 0) {
      sum += v
      known++
    }
  }
  return { sum, known, enabled, partial: known < enabled }
})
const haveUsage = computed(() => poolUsage.value.known > 0)
const poolUsagePct = computed(() =>
  quotaTotal.value === 0 ? 0 : Math.min(100, (poolUsage.value.sum / quotaTotal.value) * 100),
)
const probeSharePct = computed(() =>
  quotaTotal.value === 0 ? 0 : Math.min(100, ((summary.value?.probes_today ?? 0) / quotaTotal.value) * 100),
)
// 探针段永远不超过用量段：analytics 有延迟（或某个号没读到）时会短暂出现
// 探针多于已统计用量，夹住即可，不额外解释。
const probeOnBarPct = computed(() => Math.min(poolUsagePct.value, probeSharePct.value))
// 没有任何 analytics 数据时退回「探针 / 全池额度」，条上只画一段。
const barUsagePct = computed(() => (haveUsage.value ? poolUsagePct.value : probeSharePct.value))
const barProbePct = computed(() => (haveUsage.value ? probeOnBarPct.value : 0))
const barTone = computed(() => {
  const p = barUsagePct.value
  return p >= 90 ? 'error' : p >= 70 ? 'warning' : 'success'
})
const resetText = computed(() => {
  if (!summary.value) return ''
  const h = summary.value.quota_reset_hours
  const totalMins = Math.round(h * 60)
  return totalMins >= 60
    ? `${Math.floor(totalMins / 60)} 小时 ${totalMins % 60} 分`
    : `${totalMins} 分钟`
})


// ── 订阅二维码 ──
const qrDialog = ref(false)
const qrDataUrl = ref('')
// The subscription endpoints are token-gated whenever one is configured, so a
// URL without it just returns 401. The other three places that print a
// subscription link (Dashboard, FormatConfigs, ExtAccessCard) append it; this
// one did not, which made the QR code a dead link.
const extToken = ref('')
const extRequireToken = ref(false)
const extAccessReady = ref(false)
let qrSession = 0
// The core reports the port it listens on. A literal here was wrong as soon
// as a deployment moved the port.
const lanPort = ref(21380)
const lanViaUI = ref<boolean>()
const lanBind = ref('')
function safeHref(value: string): string {
  try {
    const url = new URL(value)
    return url.protocol === 'http:' || url.protocol === 'https:' ? url.href : ''
  } catch {
    return ''
  }
}

const subUrl = computed(() => {
  // A required but missing token would make the QR link return 401.
  if (!extAccessReady.value || (!extToken.value && extRequireToken.value)) return ''
  const base = linkBase(lanPort.value, lanViaUI.value, lanBind.value)
  const q = extToken.value ? `?token=${encodeURIComponent(extToken.value)}` : ''
  return `${base}/clash${q}`
})

let extAccessSeq = 0

async function loadExtToken(isCurrent: () => boolean = () => true, sink?: string[]): Promise<boolean | null> {
  if (!isCurrent()) return null
  const seq = ++extAccessSeq
  extAccessReady.value = false
  qrSession++
  qrDataUrl.value = ''
  qrDialog.value = false
  try {
    const info = (await getExtAccess({ suppressGlobalError: true })).data
    if (seq !== extAccessSeq) return null
    extToken.value = info.token ?? ''
    extRequireToken.value = info.require_token ?? false
    lanPort.value = info.lan_port ?? lanPort.value
    lanViaUI.value = info.lan_via_ui
    lanBind.value = info.lan_bind ?? ''
    extAccessReady.value = true
    return true
  } catch (e) {
    if (seq !== extAccessSeq) return null
    console.warn('[CFPanel] extaccess token failed')
    noteLoadFailure('外部访问配置加载失败，订阅链接暂不可用', sink)
    return false
  }
}

async function openQr() {
  if (!extAccessReady.value) return
  // A QR rendered for a superseded link must never land after a newer
  // one (audit A25): capture the session and the URL it encodes.
  const session = ++qrSession
  const url = subUrl.value
  if (!url) return
  qrDialog.value = true
  qrDataUrl.value = ''
  try {
    const QR = (await import('qrcode')).default
    const dataUrl = await QR.toDataURL(url, { width: 260, margin: 2 })
    if (session === qrSession && url === subUrl.value) {
      qrDataUrl.value = dataUrl
    } else if (qrDialog.value) {
      notify('链接已更新，请重新打开二维码', 'warning')
    }
  } catch (e) {
    if (session !== qrSession || url !== subUrl.value) {
      if (qrDialog.value) notify('链接已更新，请重新打开二维码', 'warning')
      return
    }
    if (session === qrSession) {
      qrDataUrl.value = ''
      // A client-side failure the global interceptor never sees.
      console.warn('[CFPanel] qr failed')
      notify('二维码生成失败，请改用下方链接', 'error')
    }
  }
}

// ── 每号用量 ──
const usageMap = ref<Record<string, number>>({})

let usagesSeq = 0

async function loadUsages(isCurrent: () => boolean = () => true, notifyFailure = true, sink?: string[]): Promise<boolean | null> {
  if (!isCurrent()) return null
  const seq = ++usagesSeq
  const listSeq = accountsSeq
  const accountSnapshot = accounts.value
  const ids = enabledAccounts.value.map((a) => a.id)
  // A newer refresh or account list must not receive usage from an older list.
  const stillCurrent = () =>
    isCurrent() &&
    seq === usagesSeq && listSeq === accountsSeq && accounts.value === accountSnapshot &&
    ids.length === enabledAccounts.value.length &&
    ids.every((id, i) => id === enabledAccounts.value[i]?.id)
  let failed = false
  let firstError: unknown

  // 停用账号不拉用量，但用量列要落到「—」而不是永远停在加载中的「…」。
  for (const a of accounts.value) {
    if (!a.enabled) usageMap.value[a.id] = -1
  }
  for (const id of ids) {
    if (!stillCurrent()) return null
    try {
      const res = await getAccountUsage(id)
      if (!stillCurrent()) return null
      const value = (res.data as { total_today?: unknown } | null | undefined)?.total_today
      usageMap.value[id] = typeof value === 'number' && Number.isFinite(value) ? value : -1
    } catch (e) {
      if (!stillCurrent()) return null
      usageMap.value[id] = -1
      if (!failed) firstError = e
      failed = true
      console.warn('[CFPanel] usage failed', id, e)
    }
  }
  // R15 E-5: usage-only failure was silent (console.warn only).
  if (failed) {
    const m = '加载账号用量失败：' + errMsg(firstError)
    if (sink) sink.push(m)
    if (notifyFailure) notify(m, 'error')
  }
  return failed ? false : true
}

// ── Analytics Token（按账号）──
const tokenDialog = ref(false)
const tokenAccount = ref<CFAccount | null>(null)
const tokenAccountName = computed(() => tokenAccount.value?.name ?? '')
const tokenInput = ref('')
const tokenSaving = ref(false)
const showToken = ref(false)

let tokenSession = 0

function openTokenDialog(acc: CFAccount) {
  tokenSaving.value = false
  tokenSession++
  tokenAccount.value = acc
  tokenInput.value = ''
  showToken.value = false
  tokenDialog.value = true
}

async function saveToken() {
  if (tokenSaving.value) return
  if (!tokenAccount.value || !tokenInput.value.trim()) return
  // A6: same session discipline as the account dialog — a late
  // response must not clear another account's token input.
  const session = tokenSession
  const accountId = tokenAccount.value.id
  const accountName = tokenAccount.value.name
  const token = tokenInput.value.trim()
  tokenSaving.value = true
  try {
    await setCFToken(accountId, token)
    if (session === tokenSession) {
      tokenInput.value = ''
      tokenDialog.value = false
      notify(accountName + ' 号 Analytics Token 已保存', 'success')
    }
  } catch (e: unknown) {
    // errMsg, like every other handler here: e.message is axios's
    // "Request failed with status code 400", which swallows the
    // server's actual reason (R12).
    if (session === tokenSession) notify('Token 保存失败：' + errMsg(e), 'error')
    return
  } finally {
    if (session === tokenSession) tokenSaving.value = false
  }
  // R15 E-4: merge list/usage refresh failures into one warning so
  // neither overwrites the other in the single snackbar.
  const refreshWarnings: string[] = []
  try {
    // loadAccounts swallows its failure into state, so the old
    // try/catch warning could never fire (R12).
    const refreshed = await loadAccounts()
    if (refreshed === false) refreshWarnings.push('列表刷新失败：' + accountsError.value)
  } finally {
    // loadAccounts invalidated any in-flight usage loop; restart it
    // even when the refresh failed, or unqueried accounts spin
    // forever (R9-09). Suppress its own notify; the specific reason
    // lands in refreshWarnings via the sink and is merged below.
    const before = refreshWarnings.length
    const usageOk = await loadUsages(undefined, false, refreshWarnings)
    if (usageOk === false && refreshWarnings.length === before) refreshWarnings.push('用量刷新失败')
  }
  // R15 cross-review: report refresh failures even if the token dialog was reopened.
  if (refreshWarnings.length) {
    notify('Token 已保存，但' + refreshWarnings.join('；'), 'warning')
  }
}
const remainingQuota = computed(() => {
  if (!(accountsLoaded.value && summaryLoaded.value)) return null
  if (zeroQuota.value) return 0
  // Any enabled account without a real usage reading (all missing or
  // only some) makes the exact remainder unknown: probe counts are a
  // subset of real usage, so subtracting them overstates the remainder
  // (UI-5). The probe total stays visible in the quota row below.
  if (!summary.value || poolUsage.value.partial) return null
  return Math.max(0, quotaTotal.value - poolUsage.value.sum)
})

const checkingAll = ref(false)
async function checkAll() {
  if (checkingAll.value) return
  checkingAll.value = true
  try {
    for (const a of accounts.value) {
      await check(a, false)
    }
    await loadSummary()
  } finally {
    checkingAll.value = false
  }
}

// 加载失败时 activated 停在 null，而模板里激活向导 v-if="activated === false"、
// 主体 v-if="activated === true" —— 两支都不成立，整页只剩页头，没有一个字说明发生了什么。
// 这里显式记录失败并给出重试入口，而不是把 activated 置成 false（那会显示激活向导，
// 诱导用户重新激活并覆盖掉已有的 repo_url）。
async function bootstrap() {
  const seq = ++bootstrapSeq
  const isCurrent = () => seq === bootstrapSeq
  loadError.value = ""
  try {
    const extResult = await loadExtToken(isCurrent)
    if (!isCurrent()) return
    if (extResult === false) loadError.value = '外部访问配置加载失败，订阅链接暂不可用'
    await loadStatus(isCurrent)
    if (!isCurrent()) return
    if (activated.value) {
      const accountsResult = await loadAccounts(isCurrent)
      if (!isCurrent()) return
      // Only a landed failure may create the banner; superseded loads are
      // owned by the newer bootstrap (E-4).
      if (accountsResult === false) {
        loadError.value = accountsError.value || '账号列表加载失败'
      }
      await loadSummary(isCurrent)
      if (!isCurrent()) return
      if (accountsResult !== false && accountsLoaded.value) loadUsages(isCurrent)
    }
  } catch (e: unknown) {
    if (!isCurrent()) return
    loadError.value = errMsg(e)
    notify("加载 CF 状态失败：" + errMsg(e), "error")
  }
}

onMounted(bootstrap)
</script>



<template>
  <div>
    <v-alert v-if="loadError" type="error" variant="tonal" class="mb-4">
      加载 CF 模块状态失败：{{ loadError }}
      <template #append>
        <v-btn size="small" variant="text" @click="bootstrap">重试</v-btn>
      </template>
    </v-alert>
    <!-- 页头：标题 | 状态标签 + 辅助链接 + 次要操作 -->
    <div class="page-head">
      <div>
        <h1 class="page-title">CF 模块</h1>
        <p class="page-sub">
          Cloudflare 号池与 Worker 运行观测
          <template v-if="activated === true">
            · <a v-if="safeHref(repoUrl)" :href="safeHref(repoUrl)" target="_blank" rel="noopener noreferrer" class="cf-link">{{ repoUrl }}</a>
            <span v-else-if="repoUrl">{{ repoUrl }}</span>
          </template>
        </p>
      </div>
      <div class="d-flex ga-2 align-center flex-wrap">
        <v-tooltip text="订阅二维码" location="bottom">
          <template #activator="{ props }">
            <v-btn v-bind="props" size="small" variant="text" icon="mdi-qrcode" aria-label="订阅二维码" :disabled="!extAccessReady" @click="openQr"></v-btn>
          </template>
        </v-tooltip>
        <v-chip v-if="activated === true" size="small" color="success" variant="tonal" prepend-icon="mdi-check-circle-outline">已启用</v-chip>
        <!-- summary null = not loaded / load failed: unknown, not "off" (R12). -->
        <v-chip v-if="activated === true" size="small" :color="!summary ? 'grey' : summary.ech_enabled ? 'success' : 'warning'" variant="tonal">
          ECH {{ !summary ? "—" : summary.ech_enabled ? "已开启" : "已关闭" }}
        </v-chip>
        <v-chip v-else-if="activated === false" size="small" color="grey" variant="tonal">未激活</v-chip>
        <v-btn
          v-if="activated === true"
          variant="text"
          size="small"
          color="on-surface-variant"
          :disabled="deactivating"
          @click="deactivate"
        >停用模块</v-btn>
      </div>
    </div>

    <!-- 激活向导（未激活时唯一内容）-->
    <v-card v-if="activated === false" color="surface-container" elevation="0" class="pa-6">
      <div class="text-title-medium font-weight-medium mb-2">激活 CF 模块</div>
      <p class="text-body-2 text-medium-emphasis mb-4" style="max-width: 560px">
        输入托管 Worker 源码的 GitHub 项目地址以激活本模块。
        激活后可在此管理 CF 号池：账号、Worker 健康度与配额观测。凭据只保存在本机 NAS。
      </p>
      <v-text-field
        v-model="repoInput"
        label="GitHub 项目地址"
        placeholder="https://github.com/user/repo"
        variant="outlined"
        density="comfortable"
        hide-details="auto"
        style="max-width: 480px"
        class="mb-4"
      />
      <v-btn color="primary" :loading="activating" @click="activate">激活</v-btn>
    </v-card>

    <template v-if="activated === true">
      <!-- 统计指标行：3 个等高指标 + ECH 降为辅助 chip -->
      <v-card color="surface-container" rounded="lg" elevation="0" class="pa-5 mb-4">
        <div v-if="summaryStale" class="text-caption text-warning mb-2">统计刷新失败，以下为上次数据（可能已过期）</div>
        <div class="stats-row">
          <div class="stat-cell">
            <div class="text-caption text-medium-emphasis">存活</div>
            <div class="text-subtitle-1 font-weight-bold">{{ summary?.cf_alive ?? "—" }} <span class="text-body-2 text-medium-emphasis">/ {{ summary?.cf_total ?? "—" }}</span></div>
          </div>
          <v-divider vertical inset />
          <div class="stat-cell">
            <div class="text-caption text-medium-emphasis">探测</div>
            <div class="text-subtitle-1 font-weight-bold">{{ summary?.probes_today?.toLocaleString() ?? "—" }}</div>
          </div>
          <v-divider vertical inset />
          <div class="stat-cell">
            <div class="text-caption text-medium-emphasis">剩余</div>
            <div class="text-subtitle-1 font-weight-bold">{{ remainingQuota?.toLocaleString() ?? "—" }}</div>
            <div class="text-caption text-medium-emphasis">{{ resetText }}</div>
          </div>
        </div>
        <div v-if="(summary?.egress_regions ?? []).length" class="mt-4">
          <div class="text-caption text-medium-emphasis mb-1">出口分布</div>
          <div class="d-flex ga-3 flex-wrap">
            <span v-for="r in summary?.egress_regions" :key="r.region" class="text-body-2">
              <b>{{ r.region }}</b> × {{ r.cnt }}
            </span>
          </div>
        </div>
      </v-card><!-- 配额水位（inline，非卡片）-->
      <div class="mb-6">
        <div class="d-flex align-center mb-2 quota-title-row">
          <span class="text-subtitle-2 font-weight-medium">配额</span>
          <v-spacer />
          <span class="text-body-2 text-medium-emphasis">
            <template v-if="zeroQuota">
              <b>全池</b> 0（无可用额度）
            </template>
            <template v-else-if="summary && summaryLoaded && haveUsage">
              <b>全池</b> {{ poolUsage.sum.toLocaleString() }}{{ poolUsage.partial ? '+' : '' }} / {{ quotaTotalK }}k（{{ poolUsagePct.toFixed(1) }}%）
              · 其中探针 {{ summary?.probes_today?.toLocaleString() ?? 0 }}（斜纹段 {{ barProbePct.toFixed(1) }}%）
            </template>
            <template v-else-if="summary && summaryLoaded">
              <b>全池探针</b> {{ summary?.probes_today?.toLocaleString() ?? 0 }} / {{ quotaTotalK }}k（{{ probeSharePct.toFixed(1) }}%）
            </template>
            <template v-else>
              <b>全池</b> —
            </template>
            <template v-if="summary && summaryLoaded"> · {{ resetText }}后重置</template>
          </span>
        </div>
        <!-- 一根条两个量：底色段=全池真实用量，斜纹叠加段=其中属于我们的探针。
             探针本身也经过 Worker、会被配额计数，所以是子集而非并列指标。 -->
        <div
          v-if="summary && summaryLoaded"
          class="quota-track"
          role="img"
          :aria-label="zeroQuota ? '全池无可用额度' : `全池额度 ${quotaTotalK}k，已用 ${barUsagePct.toFixed(1)}%，其中探针 ${barProbePct.toFixed(1)}%`"
        >
          <div class="quota-seg quota-seg--usage" :class="`tone-${barTone}`" :style="{ width: barUsagePct + '%' }" />
          <div v-if="barProbePct > 0" class="quota-seg quota-seg--probe" :style="{ width: barProbePct + '%' }" />
        </div>
      </div>

      <!-- 号池（核心操作区）-->
      <div class="mb-4">
        <div class="d-flex align-center ga-2 flex-wrap mb-2">
          <span class="text-subtitle-1 font-weight-medium">号池</span>
          <span class="text-caption text-medium-emphasis">{{ mergedAccounts.length }} 个账号</span>
          <v-spacer />
          <v-tooltip text="依次检测所有账号的 Worker 可用性" location="bottom">
            <template #activator="{ props }">
              <v-btn v-bind="props" size="small" variant="tonal" prepend-icon="mdi-pulse" :loading="checking.size > 0" :disabled="checkingAll" @click="checkAll">全部探活</v-btn>
            </template>
          </v-tooltip>
          <v-tooltip text="重新加载账号列表、统计与用量" location="bottom">
            <template #activator="{ props }">
              <v-btn v-bind="props" size="small" variant="text" icon="mdi-refresh" :loading="loading" @click="handleReload" />
            </template>
          </v-tooltip>
          <v-btn color="primary" prepend-icon="mdi-plus" @click="openCreate">添加账号</v-btn>
        </div>

        <v-card elevation="0" variant="outlined" rounded="lg">
          <v-data-table
            :headers="[
              { title: '名称', key: 'name', minWidth: 80 },
              { title: '角色', key: 'role', minWidth: 80 },
              { title: 'Worker', key: 'worker_url', minWidth: 170 },
              { title: '节点（活/总）', key: 'nodes', minWidth: 95 },
              { title: '健康', key: 'health', minWidth: 90 },
              { title: '最近探活', key: 'last_check_at', minWidth: 130 },
              { title: '今日用量', key: 'usage', minWidth: 90 },
              { title: '操作', key: 'actions', sortable: false, minWidth: 130 },
            ]"
            :items="mergedAccounts"
            :loading="loading"
            hover
            class="cf-table"
            no-data-text="暂无账号 — 点击「添加账号」录入第一个 CF 号"
          >
            <template #item.role="{ item }">
              <v-chip size="small" :color="item.role === 'main' ? 'primary' : 'default'" variant="tonal">{{ roleText(item.role) }}</v-chip>
            </template>
            <template #item.worker_url="{ item }">
              <a v-if="safeHref(item.worker_url)" :href="safeHref(item.worker_url)" target="_blank" rel="noopener noreferrer" class="cf-link">{{ item.worker_url }}</a>
              <span v-else class="text-medium-emphasis">{{ item.worker_url || "—" }}</span>
            </template>
            <template #item.nodes="{ item }">
              <span class="text-body-2">{{ item.node_alive ?? 0 }} / {{ item.node_total ?? 0 }}</span>
            </template>
            <template #item.health="{ item }">
              <v-chip size="small" variant="tonal" :color="healthColor(item.health)" :prepend-icon="item.health === 'ok' ? 'mdi-check-circle-outline' : item.health === 'down' ? 'mdi-alert-circle-outline' : undefined">{{ healthText(item.health) }}</v-chip>
            </template>
            <template #item.usage="{ item }">
              <span class="text-body-2">{{ usageMap[item.id] !== undefined ? (usageMap[item.id] >= 0 ? usageMap[item.id].toLocaleString() : "—") : "…" }}</span>
            </template>
            <template #item.last_check_at="{ item }">
              <span class="text-body-2">{{ item.last_check_at ? new Date(item.last_check_at).toLocaleString() : "—" }}</span>
            </template>
            <template #item.actions="{ item }">
              <div class="d-flex ga-1">
                <v-tooltip text="探活：立即检测该 Worker 可用性" location="top">
                  <template #activator="{ props }">
                    <v-btn v-bind="props" icon="mdi-pulse" size="small" variant="text" color="primary" :loading="checking.has(item.id)" @click="check(item)" />
                  </template>
                </v-tooltip>
                <v-tooltip text="编辑账号信息" location="top">
                  <template #activator="{ props }">
                    <v-btn v-bind="props" icon="mdi-pencil" size="small" variant="text" @click="openEdit(item)" />
                  </template>
                </v-tooltip>
                <v-tooltip text="配置 Analytics Token（每号独立）" location="top">
                  <template #activator="{ props }">
                    <v-btn v-bind="props" icon="mdi-key-outline" size="small" variant="text" color="primary" @click="openTokenDialog(item)" />
                  </template>
                </v-tooltip>
                <v-tooltip text="删除账号（节点保留，仅移除登记）" location="top">
                  <template #activator="{ props }">
                    <v-btn v-bind="props" icon="mdi-delete-outline" size="small" variant="text" color="error" :loading="removing.has(item.id)" :disabled="removing.has(item.id)" @click="remove(item)" />
                  </template>
                </v-tooltip>
              </div>
            </template>
          </v-data-table>
        </v-card>
      </div>

      <!-- 运维参考：v-expansion-panel 原生折叠（键盘/触屏/悬停全支持）-->
                  <v-expansion-panels variant="accordion" rounded="lg" class="ops-panels">
        <v-expansion-panel title="运维参考" text="429+1027 = 配额满（UTC 0 恢复）· 忽通忽断 = 线路抖动 · 换号 = 改 NS（见 CF-域名故障切换SOP.md）" />
      </v-expansion-panels>
    </template>

    <!-- 编辑对话框 -->
    <v-dialog v-model="dialogVisible" max-width="560">
      <v-card>
        <v-card-title>{{ isEditing ? "编辑账号" : "添加账号" }}</v-card-title>
        <v-card-text>
          <v-text-field v-model="form.name" label="名称（如 C / D）" variant="outlined" class="mb-2" :disabled="saving" />
          <v-select v-model="form.role" :items="[{title: '主力', value: 'main'}, {title: '备用', value: 'backup'}, {title: '资产', value: 'asset'}]" label="角色" variant="outlined" class="mb-2" :disabled="saving" />
          <v-text-field v-model="form.worker_url" label="Worker URL" placeholder="https://dcf1.example.workers.dev" variant="outlined" class="mb-2" :disabled="saving" />
          <v-text-field v-model="form.worker_name" label="Worker 名称" variant="outlined" class="mb-2" :disabled="saving" />
          <v-text-field v-model="form.subdomain" label="workers.dev 子域" variant="outlined" class="mb-2" :disabled="saving" />
          <v-text-field v-model="form.node_hosts" label="节点主机（逗号分隔）" placeholder="dcf1-example.pages.dev,dcf1.example.workers.dev"
            hint="本账号 Worker 的入口域名；绑了自定义域名也必须填在这里，否则该 Worker 的节点不会被当作自有入口计算配额"
            persistent-hint variant="outlined" class="mb-2" :disabled="saving" />
          <v-text-field v-model="form.uuid" label="VLESS UUID" variant="outlined" class="mb-2" :disabled="saving" />
          <v-text-field v-model="form.note" label="备注" variant="outlined" :disabled="saving" />
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" :disabled="saving" @click="dialogVisible = false">取消</v-btn>
          <v-btn color="primary" :loading="saving" :disabled="saving" @click="save">保存</v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>
    <!-- Analytics Token 输入对话框 -->
    <v-dialog v-model="tokenDialog" max-width="480">
      <v-card>
        <v-card-title>为 {{ tokenAccountName }} 配置 Analytics Token</v-card-title>
        <v-card-text>
          <p class="text-body-2 text-medium-emphasis mb-3">
            请登录 {{ tokenAccountName }} 号对应的 Cloudflare 账户，在
            My Profile → API Tokens 创建；权限只需
            Account → Workers Observability → Read，并限定到该账户。
            Token 只保存在本机 NAS（chmod 600），绝不外传。
          </p>
          <v-text-field
            v-model="tokenInput"
            label="Analytics API Token"
            variant="outlined"
            :type="showToken ? 'text' : 'password'"
            :append-inner-icon="showToken ? 'mdi-eye-off' : 'mdi-eye'"
            :disabled="tokenSaving"
            @click:append-inner="showToken = !showToken"
            hide-details="auto"
          />
        </v-card-text>
        <v-card-actions>
          <v-spacer />
          <v-btn variant="text" :disabled="tokenSaving" @click="tokenDialog = false">取消</v-btn>
          <v-btn color="primary" :loading="tokenSaving" :disabled="tokenSaving" @click="saveToken">保存</v-btn>
        </v-card-actions>
      </v-card>
    </v-dialog>

      <!-- 订阅二维码 -->
      <v-dialog v-model="qrDialog" max-width="340">
        <v-card class="pa-5 text-center">
          <div class="text-subtitle-1 font-weight-medium mb-3">Clash 订阅</div>
          <img v-if="qrDataUrl" :src="qrDataUrl" alt="QR" style="width: 260px; height: 260px" />
          <div class="text-caption text-medium-emphasis mt-3" style="word-break: break-all">{{ subUrl }}</div>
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
  margin: 4px 0 0;
  color: rgb(var(--v-theme-on-surface-variant));
}
.cf-link {
  color: rgb(var(--v-theme-primary));
  text-decoration: none;
}
.cf-link:hover {
  text-decoration: underline;
}
.stats-row {
  display: flex;
  align-items: stretch;
  gap: 0;
  flex-wrap: wrap;
}
@media (max-width: 750px) {
  .stats-row { flex-direction: column; gap: 16px; }
  .stats-row .v-divider { display: none; }
  .stat-cell { padding: 0 !important; min-width: 0 !important; }
  .quota-title-row { flex-direction: column; align-items: flex-start !important; gap: 4px; }
}
.stat-cell {
  padding: 0 24px;
  min-width: 160px;
}
.stat-cell:first-child { padding-left: 0; }
/* 额度条：底色段是全池真实用量，斜纹叠加段是其中属于我们自己的探针。
   两段同一起点、同一分母，所以「探针是用量的子集」在视觉上就是叠加关系。 */
.quota-track {
  position: relative;
  height: 8px;
  border-radius: 4px;
  overflow: hidden;
  background: rgba(var(--v-theme-on-surface), 0.12);
}
.quota-seg {
  position: absolute;
  inset-block: 0;
  inset-inline-start: 0;
  border-radius: 4px;
  transition: width 0.3s ease;
}
.quota-seg--usage.tone-success { background: rgb(var(--v-theme-success)); }
.quota-seg--usage.tone-warning { background: rgb(var(--v-theme-warning)); }
.quota-seg--usage.tone-error { background: rgb(var(--v-theme-error)); }
/* 探针段用斜纹而不是实心深色：用量很低时，实心深色会让整段变成「深色块」，
   看起来像没用量；斜纹能透出底下的用量颜色，读作「其中一部分」。 */
.quota-seg--probe {
  background-image: repeating-linear-gradient(
    135deg,
    rgba(var(--v-theme-on-surface), 0.6) 0 2px,
    transparent 2px 5px
  );
}
.cf-table :deep(th) {
  font-weight: 500;
  color: rgb(var(--v-theme-on-surface-variant));
}
.cf-table :deep(td) {
  border-bottom: 1px solid rgb(var(--v-theme-outline-variant)) !important;
}
.cf-table :deep(tr:hover td) {
  background: rgb(var(--v-theme-surface-container-low));
}
</style>
