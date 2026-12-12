import { ref } from 'vue'

/**
 * Guards list requests against out-of-order responses. Calling `begin()`
 * invalidates every earlier in-flight request; callers apply their result only
 * when `isCurrent(token)` still holds.
 */
export function useListRequest() {
  const loading = ref(false)
  let sequence = 0

  function begin() {
    loading.value = true
    return ++sequence
  }

  function isCurrent(token: number) {
    return token === sequence
  }

  function finish(token: number) {
    if (token === sequence) loading.value = false
  }

  return { loading, begin, isCurrent, finish }
}
