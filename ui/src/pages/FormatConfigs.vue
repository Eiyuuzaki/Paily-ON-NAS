<script setup lang="ts">
import { ref, reactive, onMounted, computed } from 'vue'
import { getFormatConfig, updateFormatConfig } from '../api/formatConfigs'
import type { FormatName } from '../api/formatConfigs'
import { getExtAccess } from '../api/extaccess'
import ExtAccessCard from '../components/ExtAccessCard.vue'
import { copyText } from '../utils/clipboard'
import { errMsg } from '../utils/error'
import { notify } from '../utils/notify'
import { useOneShot } from '../utils/oneShot'
import { linkBase } from '../utils/apiBase'

const oneShot = useOneShot()

// 未注入 VITE_API_BASE 时按当前访问地址推导，显示完整链接而不是相对路径
// The port comes from the core, which reports the one it actually listens on.
const lanPort = ref(21380)
const lanViaUI = ref<boolean>()
const lanBind = ref('')
const BASE = computed(() => linkBase(lanPort.value, lanViaUI.value, lanBind.value))

const formats: FormatName[] = ['clash', 'singbox', 'base64']
const extToken = ref('')
const extRequireToken = ref(false)
const extAccessReady = ref(false)

const subUrls = computed<Record<FormatName, string>>(() => {
  // With an empty token and require_token enabled, links would be 401 dead links; the
  // ExtAccessCard below explains and owns the fix.
  if (!extAccessReady.value || (!extToken.value && extRequireToken.value)) return { clash: '', singbox: '', base64: '' }
  const q = extToken.value ? `?token=${encodeURIComponent(extToken.value)}` : ''
  return {
    clash: `${BASE.value}/clash${q}`,
    singbox: `${BASE.value}/singbox${q}`,
    base64: `${BASE.value}/base64${q}`,
  }
})

let extAccessSeq = 0

async function loadExtToken() {
  const seq = ++extAccessSeq
  extAccessReady.value = false
  try {
    const info = (await getExtAccess({ suppressGlobalError: true })).data
    if (seq !== extAccessSeq) return
    extToken.value = info.token ?? ''
    extRequireToken.value = info.require_token ?? false
    lanPort.value = info.lan_port ?? lanPort.value
    lanViaUI.value = info.lan_via_ui
    lanBind.value = info.lan_bind ?? ''
    extAccessReady.value = true
  } catch (e) {
    if (seq !== extAccessSeq) return
    console.warn('[FormatConfigs] extaccess token failed')
    notify('外部访问配置加载失败，订阅链接暂不可用', 'error')
  }
}

// The card below owns token rotation; keep this page's links on the
// confirmed config it emits instead of the mount-time snapshot (A25).
function updateExtAccess(info: { token?: string; lan_port?: number; lan_bind?: string; lan_via_ui?: boolean; require_token?: boolean } | null) {
  ++extAccessSeq
  extAccessReady.value = !!info
  extToken.value = info?.token ?? ''
  extRequireToken.value = info?.require_token ?? false
  if (info?.lan_port) lanPort.value = info.lan_port
  lanViaUI.value = info?.lan_via_ui
  lanBind.value = info?.lan_bind ?? ''
}
const formatLabels: Record<FormatName, string> = {
  clash: 'Clash',
  singbox: 'Sing-box',
  base64: 'Base64',
}
const formatIcons: Record<FormatName, string> = {
  clash: 'mdi-shield-half-full',
  singbox: 'mdi-cube-outline',
  base64: 'mdi-code-braces',
}

interface TabState {
  config: Record<string, unknown>
  loading: boolean
  saving: boolean
  loaded: boolean
  loadError: string
  savedSnapshot: string
  // ETag of the config generation this tab loaded/last saved; sent as
  // If-Match so a concurrent save elsewhere surfaces as 409 (L7).
  etag: string
}

const activeTab = ref<FormatName>('clash')
const copied = ref<string | null>(null)
const tabs = reactive<Record<FormatName, TabState>>({
  clash: { config: {}, loading: false, saving: false, loaded: false, loadError: '', savedSnapshot: '', etag: '' },
  singbox: { config: {}, loading: false, saving: false, loaded: false, loadError: '', savedSnapshot: '', etag: '' },
  base64: { config: {}, loading: false, saving: false, loaded: false, loadError: '', savedSnapshot: '', etag: '' },
})

async function loadTab(fmt: FormatName) {
  const t = tabs[fmt]
  if (t.loaded || t.loading || t.saving) return
  t.loading = true
  try {
    const res = await getFormatConfig(fmt)
    t.etag = String(res?.headers?.etag ?? '')
    for (const k of Object.keys(t.config)) delete (t.config as Record<string, unknown>)[k]
    Object.assign(t.config, res.data.config)
    if ((fmt === 'clash' || fmt === 'singbox') && !('template' in t.config)) t.config['template'] = ''
    t.loaded = true
    t.loadError = ''
    t.savedSnapshot = JSON.stringify(t.config)
  } catch (error) {
    console.warn('[FormatConfigs] load failed', error)
    t.loadError = errMsg(error)
    notify('格式配置加载失败，请重新加载：' + errMsg(error), 'error')
  } finally {
    t.loading = false
  }
}

async function reloadTab(fmt: FormatName) {
  if (tabs[fmt].loading || tabs[fmt].saving) return
  const t = tabs[fmt]
  if (t.loaded && JSON.stringify(t.config) !== t.savedSnapshot) {
    if (!confirm('有未保存修改，重新加载将丢弃，确定继续？')) return
  }
  t.loaded = false
  await Promise.all([loadTab(fmt), loadExtToken()])
}

async function saveTab(fmt: FormatName) {
  const t = tabs[fmt]
  if (!t.loaded || t.loading || t.saving) return
  t.saving = true
  // Snapshot what is actually sent: the inputs stay enabled while the
  // PUT is in flight, and edits made during it are not in the request.
  // Claiming "已保存" for them lost them on page leave (R12, mirrors
  // Config.vue's retained-edit warning).
  const snapshot = JSON.parse(JSON.stringify(t.config)) as Record<string, unknown>
  try {
    const res = await updateFormatConfig(fmt, { config: snapshot }, t.etag || undefined)
    t.etag = String(res?.headers?.etag ?? t.etag)
    t.savedSnapshot = JSON.stringify(snapshot)
    if (JSON.stringify(t.config) !== JSON.stringify(snapshot)) {
      notify(`${formatLabels[fmt]} 配置已保存，但保存期间有新的未保存修改`, 'warning')
    } else {
      notify(`${formatLabels[fmt]} 配置已保存`)
    }
  } catch (error) {
    console.warn('[FormatConfigs] save failed', error)
    const status = (error as { response?: { status?: number } })?.response?.status
    if (status === 409) {
      notify('格式配置已被其他页面修改，请重新加载后再保存（本次修改未写入）', 'error')
    } else {
      notify('格式配置保存失败：' + errMsg(error), 'error')
    }
  } finally {
    t.saving = false
  }
}

async function copyUrl(fmt: FormatName, url: string) {
  if (!url) return
  const ok = await copyText(url)
  if (ok) {
    copied.value = fmt
    oneShot(() => (copied.value = null), 1600)
  } else {
    notify('复制失败', 'error')
  }
}

function onTabChange(fmt: unknown) {
  loadTab(fmt as FormatName)
}

function fieldType(fmt: FormatName, key: string): 'template' | 'base64default' | 'generic' {
  if ((fmt === 'clash' || fmt === 'singbox') && key === 'template') return 'template'
  if (fmt === 'base64' && key === 'default') return 'base64default'
  return 'generic'
}

function strVal(v: unknown): string {
  return v == null ? '' : String(v)
}

onMounted(() => { loadTab('clash'); loadExtToken() })
</script>

<template>
  <div>
    <div class="page-head">
      <div>
        <h1 class="page-title">格式配置</h1>
        <p class="page-sub">各订阅格式的模板与交付参数</p>
      </div>
    </div>

    <v-card flat rounded="xl" class="bg-surface-container-low">
      <v-tabs v-model="activeTab" color="primary" density="comfortable" @update:model-value="onTabChange">
        <v-tab v-for="fmt in formats" :key="fmt" :value="fmt" :prepend-icon="formatIcons[fmt]">
          {{ formatLabels[fmt] }}
        </v-tab>
      </v-tabs>

      <v-window v-model="activeTab" @update:model-value="onTabChange">
        <v-window-item v-for="fmt in formats" :key="fmt" :value="fmt">
          <v-card-text :loading="tabs[fmt].loading" style="min-height: 240px">
            <v-row density="compact">
              <v-col
                v-for="key in Object.keys(tabs[fmt].config)"
                :key="key"
                :cols="12"
                :md="fieldType(fmt, key) === 'template' ? 12 : 6"
              >
                <!-- template 大文本框 -->
                <template v-if="fieldType(fmt, key) === 'template'">
                  <div class="text-subtitle-2 mb-2">{{ key }}</div>
                  <v-textarea
                    :model-value="strVal(tabs[fmt].config[key])"
                    :placeholder="key"
                    rows="18"
                    class="mono"
                    :disabled="tabs[fmt].loading"
                    @update:model-value="(v: string) => (tabs[fmt].config[key] = v)"
                  />
                </template>

                <!-- base64 default 枚举 -->
                <v-select
                  v-else-if="fieldType(fmt, key) === 'base64default'"
                  :model-value="strVal(tabs[fmt].config[key])"
                  :items="[{ title: 'v2rayn', value: 'v2rayn' }, { title: 'subconverter', value: 'subconverter' }]"
                  label="default"
                  :disabled="tabs[fmt].loading"
                  @update:model-value="(v: string) => (tabs[fmt].config[key] = v)"
                />

                <!-- 通用 -->
                <v-text-field
                  v-else
                  :model-value="strVal(tabs[fmt].config[key])"
                  :label="key"
                  :placeholder="key"
                  :disabled="tabs[fmt].loading"
                  @update:model-value="(v: string) => (tabs[fmt].config[key] = v)"
                />
              </v-col>
            </v-row>

            <v-alert v-if="tabs[fmt].loadError" type="error" variant="tonal" density="compact" class="mb-3">
              加载失败：{{ tabs[fmt].loadError }}
              <v-btn variant="text" size="x-small" class="ml-2" @click="reloadTab(fmt)">重试</v-btn>
            </v-alert>
            <div v-else-if="Object.keys(tabs[fmt].config).length === 0 && !tabs[fmt].loading" class="text-disabled py-6 text-center">
              暂无字段
            </div>

            <v-divider class="my-4" />

            <div class="d-flex align-center ga-3 flex-wrap">
              <v-icon icon="mdi-link-variant" color="primary" />
              <span class="text-caption text-disabled">订阅链接</span>
              <span class="mono text-caption url-hidden">{{ subUrls[fmt] }}</span>
              <v-btn
                size="small"
                variant="tonal"
                :prepend-icon="copied === fmt ? 'mdi-check' : 'mdi-content-copy'"
                :disabled="!extAccessReady || !subUrls[fmt]"
                @click="copyUrl(fmt, subUrls[fmt])"
              >
                {{ copied === fmt ? '已复制' : '复制' }}
              </v-btn>
              <v-spacer />
              <v-btn variant="text" prepend-icon="mdi-refresh" :loading="tabs[fmt].loading" :disabled="tabs[fmt].saving" @click="reloadTab(fmt)">重新加载</v-btn>
              <v-btn color="primary" prepend-icon="mdi-content-save" :loading="tabs[fmt].saving" :disabled="!tabs[fmt].loaded" @click="saveTab(fmt)">
                保存
              </v-btn>
            </div>
          </v-card-text>
        </v-window-item>
      </v-window>
    </v-card>

<ExtAccessCard class="mt-4" @updated="updateExtAccess" />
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


.mono :deep(textarea) {
  font-family: ui-monospace, Consolas, monospace;
  font-size: 12px;
}
.url-hidden {
  filter: blur(5px);
  transition: filter 0.15s ease;
}
.url-hidden:hover {
  filter: none;
}
</style>
