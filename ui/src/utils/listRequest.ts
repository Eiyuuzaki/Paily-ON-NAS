import { ref, type Ref } from 'vue'

export function useListRequest() {
  const loading = ref(false)
  let sequence = 0
  let pageRef: Ref<number> | undefined
  let displayedPage = 1
  let requestedPage = 1
  let pageSizeRef: Ref<number> | undefined
  let displayedPageSize = 0
  let requestedPageSize = 0

  function bindPage(ref: Ref<number>, sizeRef?: Ref<number>) {
    pageRef = ref
    displayedPage = ref.value
    requestedPage = ref.value
    if (sizeRef) {
      pageSizeRef = sizeRef
      displayedPageSize = sizeRef.value
      requestedPageSize = sizeRef.value
    }
  }

  function begin(page = pageRef?.value) {
    loading.value = true
    requestedPage = page ?? 1
    if (pageRef) pageRef.value = requestedPage
    if (pageSizeRef) requestedPageSize = pageSizeRef.value
    return ++sequence
  }

  function invalidate() {
    sequence++
    loading.value = false
    if (pageRef) pageRef.value = displayedPage
    if (pageSizeRef && displayedPageSize > 0) pageSizeRef.value = displayedPageSize
    requestedPage = displayedPage
    requestedPageSize = displayedPageSize
  }

  function isCurrent(token: number) {
    return token === sequence
  }

  function commit(token: number) {
    if (token === sequence) {
      displayedPage = requestedPage
      if (pageSizeRef) displayedPageSize = requestedPageSize
    }
  }

  function fail(token: number) {
    if (token !== sequence) return
    if (pageRef) pageRef.value = displayedPage
    if (pageSizeRef && displayedPageSize > 0) pageSizeRef.value = displayedPageSize
  }

  function finish(token: number) {
    if (token === sequence) loading.value = false
  }

  return { loading, bindPage, begin, invalidate, isCurrent, commit, fail, finish }
}
