interface ErrorResponse {
  response?: { data?: { error?: string; message?: string } }
}

/**
 * The API always reports failures as {"error": "..."} (see response.BadRequest
 * and friends). Reading `message` alone yields "Request failed with status code
 * 400" and throws away the reason the server actually gave.
 *
 * This used to be copied into nine components; the copies drifted in wording
 * while needing to stay identical in behaviour.
 */
export function errMsg(e: unknown): string {
  const anyE = e as ErrorResponse
  return anyE?.response?.data?.error || anyE?.response?.data?.message || String(e)
}
