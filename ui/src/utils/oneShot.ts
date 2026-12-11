import { onUnmounted } from 'vue'

/**
 * One-shot timer bound to the component's lifetime.
 *
 * Every page hand-rolled `setTimeout(() => state.value = null, n)`. Two quick
 * clicks left the first timer clearing the second message, and nothing cancelled
 * the timer on unmount. This keeps one pending timer per component: setting a new
 * one cancels the previous, and unmount cancels whatever is left.
 */
export function useOneShot() {
  let timer: ReturnType<typeof setTimeout> | undefined
  onUnmounted(() => {
    if (timer !== undefined) clearTimeout(timer)
  })
  return (fn: () => void, ms: number) => {
    if (timer !== undefined) clearTimeout(timer)
    timer = setTimeout(fn, ms)
  }
}
