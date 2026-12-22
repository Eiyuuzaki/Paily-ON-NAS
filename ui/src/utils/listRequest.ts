import { ref, type Ref } from 'vue'

/**
 * Guards list requests against out-of-order responses. Calling `begin()`
 * invalidates every earlier in-flight request; callers apply their result only
 * when `isCurrent(token)` still holds.
 */
export function useListRequest() {
  const loading = ref(false)
  let sequence = 0
  // The page whose rows are on screen. Pagination writes the page ref
  // before the request resolves, so a failed page turn used to leave
  // the new page number over the old rows (audit A7).
  let pageRef: Ref<number> | undefined
  let displayedPage = 1
  let requestedPage = 1

  function bindPage(ref: Ref<number>) {
    pageRef = ref
    displayedPage = ref.value
    requestedPage = ref.value
  }

  function begin(page = pageRef?.value) {
    loading.value = true
    requestedPage = page ?? 1
    return ++sequence
  }

  // A local optimistic write invalidates any in-flight list response:
  // applying it would paint pre-write rows over the write (R5).
  function invalidate() {
    sequence++
    loading.value = false
    // The discarded response may have been a page turn: pagination already
    // wrote the new page into pageRef while the old rows stay on screen,
    // so restore the displayed page like fail() does (R10).
    if (pageRef) pageRef.value = displayedPage
    requestedPage = displayedPage
  }

  function isCurrent(token: number) {
    return token === sequence
  }

  function commit(token: number) {
    if (token === sequence) displayedPage = requestedPage
  }

  function fail(token: number) {
    if (token === sequence && pageRef) pageRef.value = displayedPage
  }

  function finish(token: number) {
    if (token === sequence) loading.value = false
  }

  return { loading, bindPage, begin, invalidate, isCurrent, commit, fail, finish }
}
