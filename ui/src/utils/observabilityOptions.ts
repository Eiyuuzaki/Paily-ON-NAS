import type { EChartsOption } from 'echarts'
import { REASON_LABELS, type FailReasonsResponse, type HealthTrendResponse } from '../api/observability'

// MD3 容器色对应的固定 hex（echarts 不识别 vuetify token）。集中在这里，避免
// 页面与组件各维护一份颜色后漂移。
export const OBS_COLORS = {
  primary: '#6750A4',
  error: '#B3261E',
  warn: '#F9AE3D',
  success: '#3E9F5B',
  outline: '#938F99',
} as const

function reasonColor(code: string): string {
  if (code === 'unknown') return OBS_COLORS.outline
  if (code.includes('tls') || code.includes('refused')) return OBS_COLORS.error
  if (code.includes('timeout')) return OBS_COLORS.warn
  return OBS_COLORS.primary
}

export function buildFailOption(data: FailReasonsResponse | null): EChartsOption {
  const rows = [...(data?.reasons || [])].reverse()
  return {
    tooltip: { trigger: 'axis', axisPointer: { type: 'shadow' } },
    // containLabel 在 ECharts 6 已弃用；官方等价写法见 GridOption.outerBoundsMode 注释
    grid: { left: 8, right: 44, top: 8, bottom: 4, outerBoundsMode: 'same', outerBoundsContain: 'axisLabel' },
    xAxis: { type: 'value', splitLine: { lineStyle: { color: 'rgba(147,143,153,0.18)' } }, axisLabel: { show: false } },
    yAxis: {
      type: 'category',
      data: rows.map((r) => REASON_LABELS[r.reason] || r.reason),
      axisLine: { show: false },
      axisTick: { show: false },
      axisLabel: { fontSize: 11 },
    },
    series: [
      {
        type: 'bar',
        barMaxWidth: 14,
        data: rows.map((r) => ({
          value: r.count,
          itemStyle: { color: reasonColor(r.reason), borderRadius: [0, 4, 4, 0] as [number, number, number, number] },
        })),
        label: {
          show: true,
          position: 'right',
          fontSize: 10,
          formatter: (p: any) => {
            const it = rows[p.dataIndex]
            return it && it.pct > 0 ? `${it.pct}%` : ''
          },
        },
      },
    ],
  }
}

export function buildTrendOption(data: HealthTrendResponse | null): EChartsOption {
  const runs = data?.runs || []
  return {
    tooltip: { trigger: 'axis' },
    legend: { data: ['存活率', 'P50 延迟'], top: 0, itemWidth: 14, textStyle: { fontSize: 11 } },
    grid: { left: 8, right: 8, top: 30, bottom: 4, outerBoundsMode: 'same', outerBoundsContain: 'axisLabel' },
    xAxis: {
      type: 'category',
      data: runs.map((r) =>
        new Date(r.completed_at).toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }),
      ),
      axisLabel: { fontSize: 10 },
    },
    yAxis: [
      { type: 'value', max: 100, axisLabel: { formatter: '{value}%', fontSize: 10 }, splitLine: { lineStyle: { color: 'rgba(147,143,153,0.18)' } } },
      { type: 'value', axisLabel: { formatter: '{value}ms', fontSize: 10 }, splitLine: { show: false } },
    ],
    series: [
      { name: '存活率', type: 'line', smooth: true, symbolSize: 4, data: runs.map((r) => r.alive_pct), lineStyle: { color: OBS_COLORS.success }, itemStyle: { color: OBS_COLORS.success } },
      { name: 'P50 延迟', type: 'line', yAxisIndex: 1, smooth: true, symbolSize: 4, data: runs.map((r) => r.p50_latency_ms), lineStyle: { color: OBS_COLORS.primary }, itemStyle: { color: OBS_COLORS.primary } },
    ],
  }
}
