export type NotifyColor = 'success' | 'error' | 'warning' | 'info'

/**
 * Single sender for page-level toasts. AdminLayout owns the actual snackbar
 * and listens for `paily-notify`; pages must not keep their own snackbar state.
 *
 * A plain string is a success message, matching the layout's legacy handling.
 * Failure messages should pass color: 'error' explicitly.
 */
export function notify(text: string, color: NotifyColor = 'success') {
  window.dispatchEvent(
    new CustomEvent('paily-notify', {
      detail: color === 'success' ? text : { text, color },
    }),
  )
}
