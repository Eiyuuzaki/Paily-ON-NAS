<script setup lang="ts">
import { computed } from 'vue'

const props = defineProps<{ status: string }>()

const LABELS: Record<string, string> = {
  alive: '存活', active: '启用', dead: '已死', ok: '正常',
  exhausted: '配额耗尽', unknown: '未知', disabled: '停用',
  pending: '待处理', running: '运行中', success: '成功', failed: '失败',
}
const label = computed(() => LABELS[props.status] ?? props.status)
const color = computed(() => {
  const s = props.status
  if (['alive', 'active', 'ok', 'success', '成功'].includes(s)) return 'success'
  if (['dead', 'failed', 'exhausted', '失败'].includes(s)) return 'error'
  if (['unknown', 'pending', 'running'].includes(s)) return 'warning'
  return 'default'
})
</script>

<template>
  <v-chip :color="color" size="small" variant="tonal" label>
    {{ label }}
  </v-chip>
</template>
