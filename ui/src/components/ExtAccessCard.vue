<script setup lang="ts">
import { ref, computed, onMounted, watch } from 'vue'
import {
  getExtAccess,
  setExtToken,
  rotateExtToken,
  setExtHost,
  testExtAccess,
  type ExtAccessInfo,
  type ExtTestResult,
} from '../api/extaccess'
import { copyText } from '../utils/clipboard'
import { formatPublicHostForUrl } from '../utils/share'
import { errMsg } from '../utils/error'
import { useOneShot } from '../utils/oneShot'
import { linkBase } from '../utils/apiBase'

const oneShot = useOneShot()

// The parent page builds its own subscription links from the token;
// without this sync a rotation here left the page copying the old,
// now-401 token (audit A25). null = config not ready.
const emit = defineEmits<{
  (event: 'updated', info: ExtAccessInfo | null): void
}>()

const info = ref<ExtAccessInfo | null>(null)
const showToken = ref(false)
const tokenDraft = ref('')
const hostDraft = ref('')
// 域名保存失败的提示。之前 catch 里只有 console.warn，
// 后端返回 400 用户完全看不到，随便填什么都像保存成功了。
const hostError = ref('')
const saving = ref(false)
// R16 E-3: inputs disable while load() runs so typing during the
// first GET is not overwritten when it lands.
const loading = ref(false)
const testing = ref(false)
const testResult = ref<ExtTestResult | null>(null)
// The reachability verdict belongs to the config it tested; a config
// change or a newer test must not leave the old verdict standing (A27).
const testResultConfigKey = ref<string | null>(null)
let testSequence = 0
const copiedKey = ref('')
const mode = ref<'public' | 'lan'>('public')
// loadError and testError exist because the previous catch blocks only called
// console.warn: the card then rendered empty inputs, which reads as "never
// configured", and a failed test left the button spinning back to idle with no
// verdict at all - the operator could not tell "not tested" from "test failed".
const loadError = ref('')
// Switching public/LAN changes every row URL; a lingering 已复制 would
// describe the previous mode's link.
watch(mode, () => { copiedKey.value = '' })
const testError = ref('')


// Do not hardcode the NAS address here: this file is committed, and a LAN IP in a
// public source tree is an internal detail that does not belong in it. In a
// browser window.location.hostname is always set, so the fallback only covers
// non-browser contexts.
const lanBase = computed(() => linkBase(info.value?.lan_port ?? 21380, info.value?.lan_via_ui, info.value?.lan_bind ?? ''))

// R15 E-2: public mode without a public host must not silently fall
// back to LAN links under a 公网 label.
const publicMissing = computed(() =>
  mode.value === 'public' && !!info.value && !loadError.value && !(info.value.public_host || '').trim(),
)

// Empty token has two opposite meanings and require_token is the only
// thing that tells them apart: disabled (401 dead links — do not hand
// them out) vs deliberately open (links work, but unauthenticated).
const subscriptionDisabled = computed(() =>
  !!info.value && !loadError.value && !info.value.token && info.value.require_token,
)
const subscriptionOpen = computed(() =>
  !!info.value && !loadError.value && !info.value.token && !info.value.require_token,
)

const linkRows = computed(() => {
  if (!info.value || loadError.value || publicMissing.value || subscriptionDisabled.value) return []
  const tok = info.value?.token ?? ''
  const q = tok ? `?token=${encodeURIComponent(tok)}` : ''
  // || not ??: an emptied public_host is '', which ?? passes through and turns
  // into https:///clash - a URL with no host.
  // 不再回退到写死的域名：那一个被封后会拼出死链，而这里本该反映用户的配置。
  const host = (info.value?.public_host || '').trim()
  const base = mode.value === 'lan' || !host ? lanBase.value : `https://${formatPublicHostForUrl(host)}`
  return [
    { key: 'clash', label: 'Clash', url: `${base}/clash${q}` },
    { key: 'singbox', label: 'Sing-box', url: `${base}/singbox${q}` },
    { key: 'base64', label: 'Base64', url: `${base}/base64${q}` },
  ]
})

function configKey(config: ExtAccessInfo | null = info.value) {
  return JSON.stringify([config?.public_host ?? '', config?.token ?? ''])
}

function clearTestResult() {
  testSequence++
  // The superseded test's finally will not reset this (its sequence
  // no longer matches), so clear it here or the button spins forever.
  testing.value = false
  testResult.value = null
  testResultConfigKey.value = null
  testError.value = ''
}

let loadSequence = 0

// A reload resyncs the drafts from the server, but a draft the user has
// edited and not saved yet is not the reload's to discard: saving the
// host used to wipe an unsaved token draft (and a failed token save
// wiped the very draft that failed) (R12). Dirty drafts survive the
// reload unless the caller says that field was just written (or, for
// rotation, deliberately replaced) and must resync.
async function load(resync: { token?: boolean; host?: boolean } = {}) {
  const sequence = ++loadSequence
  loading.value = true
  const keptTokenDraft =
    !resync.token && info.value && tokenDraft.value !== info.value.token ? tokenDraft.value : null
  const keptHostDraft =
    !resync.host && info.value && hostDraft.value !== (info.value.public_host ?? '')
      ? hostDraft.value
      : null
  // Invalidate the parent's links until the fresh config lands, so a
  // rotation never leaves the old token copyable in between (A25).
  info.value = null
  tokenDraft.value = ''
  hostDraft.value = ''
  // A reload resyncs the drafts; a host error from before it is stale (R11).
  hostError.value = ''
  emit('updated', null)
  try {
    const data = (await getExtAccess()).data
    // A superseded load must not overwrite the newer config.
    if (sequence !== loadSequence) return
    info.value = data
    if (testResultConfigKey.value !== null && testResultConfigKey.value !== configKey()) {
      clearTestResult()
    }
    tokenDraft.value = keptTokenDraft ?? info.value?.token ?? ''
    hostDraft.value = keptHostDraft ?? info.value?.public_host ?? ''
    loadError.value = ''
    emit('updated', info.value)
  } catch (e) {
    if (sequence !== loadSequence) return
    // Without this the card rendered empty inputs, which reads as "never
    // configured" rather than "the read failed".
    // R16 E-3: dirty drafts survive a failed reload too.
    tokenDraft.value = keptTokenDraft ?? ''
    hostDraft.value = keptHostDraft ?? ''
    clearTestResult()
    loadError.value = errMsg(e)
    console.warn('[ExtAccessCard] load failed')
  } finally {
    if (sequence === loadSequence) loading.value = false
  }
}

async function saveToken() {
  // Before the first load lands the drafts are empty defaults; saving
  // them would overwrite the real config (R11).
  if (saving.value || !info.value) return
  const tok = tokenDraft.value.trim()
  if (tok.length < 16) {
    window.dispatchEvent(new CustomEvent('paily-notify', { detail: { text: '令牌至少需要 16 位', color: 'error' } }))
    return
  }
  saving.value = true
  try {
    await setExtToken(tok)
    clearTestResult()
    await load({ token: true })
  } catch (e) {
    const keptHostError = hostError.value
    await load()
    if (keptHostError) hostError.value = keptHostError
    // Saving used to fail silently: the input kept the old value and nothing
    // said why, which reads as "saved but not applied".
    console.warn('[ExtAccessCard] saveToken failed')
    window.dispatchEvent(new CustomEvent('paily-notify', { detail: { text: '保存令牌失败：' + errMsg(e), color: 'error' } }))
  } finally {
    saving.value = false
  }
}

async function doRotate() {
  if (saving.value || !info.value) return
  saving.value = true
  try {
    await rotateExtToken()
    clearTestResult()
    await load({ token: true })
    tokenDraft.value = info.value?.token ?? ''
  } catch (e) {
    await load({ token: true })
    console.warn('[ExtAccessCard] rotate failed')
    window.dispatchEvent(new CustomEvent('paily-notify', { detail: { text: '生成令牌失败：' + errMsg(e), color: 'error' } }))
  } finally {
    saving.value = false
  }
}

async function saveHost() {
  if (saving.value || !info.value) return
  saving.value = true
  hostError.value = ''
  try {
    await setExtHost(hostDraft.value.trim())
    clearTestResult()
    await load({ host: true })
  } catch (e: any) {
    // 后端会说明到底哪里不对（缺少点号、带了端口、是 IP 等），
    // 把它显示出来，否则用户只会觉得点了没反应。
    hostError.value =
      e?.response?.data?.error || e?.response?.data?.message || e?.message || '保存失败'
    console.warn('[ExtAccessCard] saveHost', e)
  } finally {
    saving.value = false
  }
}

async function runTest() {
  const sequence = ++testSequence
  const snapshotKey = configKey()
  testResult.value = null
  testResultConfigKey.value = null
  testing.value = true
  testError.value = ''
  try {
    const result = (await testExtAccess()).data
    if (sequence === testSequence && snapshotKey === configKey()) {
      testResult.value = result
      testResultConfigKey.value = snapshotKey
    }
  } catch (e) {
    if (sequence === testSequence && snapshotKey === configKey()) {
      testError.value = errMsg(e)
    }
    console.warn('[ExtAccessCard] test failed')
  } finally {
    if (sequence === testSequence) testing.value = false
  }
}

async function copy(url: string, key: string) {
  // Awaited, like Dashboard.vue and FormatConfigs.vue do it. Without the await the
  // checkmark appeared before copyText resolved, so a failed copy (execCommand on
  // an insecure origin) still told the user it had worked.
  const ok = await copyText(url)
  if (!ok) {
    // Same global channel Nodes.vue uses; AdminLayout listens and shows the
    // snackbar, so this card needs no notification plumbing of its own.
    window.dispatchEvent(new CustomEvent('paily-notify', { detail: { text: '复制失败，请手动复制', color: 'error' } }))
    return
  }
  copiedKey.value = key
  oneShot(() => (copiedKey.value = ''), 1500)
}

onMounted(load)
</script>

<template>
  <v-card flat rounded="xl" class="bg-surface-container-low">
    <v-card-title class="d-flex align-center">
      <span>外网访问</span>
      <v-spacer />
      <v-chip
        v-if="testResult"
        size="small"
        :color="testResult.ok ? 'success' : 'error'"
        variant="tonal"
        class="mr-2"
      >
        {{ testResult.ok ? `公网可达 · ${testResult.latency_ms}ms` : `不可达 · ${testResult.http_code}` }}
      </v-chip>
      <v-btn variant="text" size="small" :loading="testing" :disabled="!info || !!loadError" @click="runTest">测试</v-btn>
    </v-card-title>
    <v-card-text>
      <v-alert v-if="loadError" type="error" variant="tonal" density="compact" class="mb-3">
        读取配置失败：{{ loadError }}
        <v-btn variant="text" size="x-small" class="ml-2" @click="load()">重试</v-btn>
      </v-alert>
      <v-alert v-if="testError" type="warning" variant="tonal" density="compact" class="mb-3">
        测试请求失败：{{ testError }}
      </v-alert>
      <v-row density="compact">
        <v-col cols="12" md="6">
          <v-text-field
            v-model="tokenDraft"
            label="订阅 Token"
            :disabled="loading || saving"
            :type="showToken ? 'text' : 'password'"
            density="comfortable"
            hide-details
          >
            <template #append-inner>
              <v-icon
                :icon="showToken ? 'mdi-eye-off' : 'mdi-eye'"
                size="small"
                class="mr-2"
                @click="showToken = !showToken"
              />
              <v-icon icon="mdi-refresh" size="small" :disabled="saving || !info" @click="doRotate" />
            </template>
          </v-text-field>
        </v-col>
        <v-col cols="12" md="6">
          <v-text-field
            v-model="hostDraft"
            label="公网域名"
            :disabled="loading || saving"
            density="comfortable"
            :error-messages="hostError"
            :hint="'只填域名，例如 sub.example.com；不要带 https://、路径或端口'"
            persistent-hint
          />
        </v-col>
      </v-row>
      <div class="d-flex justify-end mt-2">
        <v-btn variant="text" size="small" :loading="saving" :disabled="!info || saving" @click="saveHost">保存域名</v-btn>
        <v-btn variant="text" size="small" :loading="saving" :disabled="!info || saving" @click="saveToken">保存令牌</v-btn>
      </div>

      <v-divider class="my-3" />

      <div class="d-flex align-center mb-2">
        <v-btn-toggle v-model="mode" mandatory density="compact" variant="outlined" color="primary">
          <v-btn value="public" size="small">公网</v-btn>
          <v-btn value="lan" size="small">局域网</v-btn>
        </v-btn-toggle>
      </div>
      <div class="text-caption text-disabled mb-1">订阅链接</div>
      <v-alert v-if="subscriptionDisabled" type="error" density="compact" variant="tonal" class="mb-2">未设置订阅 Token 且已开启强制鉴权（auth.subscribe_require_token）：订阅已禁用，链接会返回 401。请先在上方保存或生成令牌。</v-alert>
      <v-alert v-else-if="subscriptionOpen" type="warning" density="compact" variant="tonal" class="mb-2">未设置订阅 Token 且未开启强制鉴权：下面的订阅链接无鉴权，任何拿到链接的人都能下载节点凭据。建议保存或生成令牌。</v-alert>
      <v-alert v-if="publicMissing && !subscriptionDisabled" type="warning" density="compact" variant="tonal" class="mb-2">未配置公网域名，公网订阅链接不可用；请先填写并保存公网域名，或切换到局域网。</v-alert>
      <div
        v-for="row in linkRows"
        :key="row.key"
        class="d-flex align-center ga-3 py-1 url-row"
      >
        <v-icon icon="mdi-link-variant" size="small" color="primary" />
        <span class="text-caption">{{ row.label }}</span>
        <span class="mono text-caption url-text url-hidden text-medium-emphasis">{{ row.url }}</span>
        <v-spacer />
        <v-btn
          size="x-small"
          variant="tonal"
          :prepend-icon="copiedKey === row.key ? 'mdi-check' : 'mdi-content-copy'"
          @click="copy(row.url, row.key)"
        >
          {{ copiedKey === row.key ? '已复制' : '复制' }}
        </v-btn>
      </div>
    </v-card-text>
  </v-card>
</template>

<style scoped>
.url-text.url-hidden {
  filter: blur(5px);
  transition: filter 0.15s ease;
}
.url-row:hover .url-text.url-hidden {
  filter: none;
}
.url-text {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
  flex: 1;
}
.mono {
  font-family: monospace;
}
</style>
