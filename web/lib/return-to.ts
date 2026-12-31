// Remembers where a signed-out visitor was heading, so a deep link (a page an
// MCP client handed to the user, or the OAuth consent page) survives the
// Google sign-in round trip. sessionStorage is per tab and per origin, which
// is exactly the lifetime needed.

const RETURN_TO_KEY = 'return_to'

const isBrowser = typeof window !== 'undefined'

/**
 * Only same-origin paths are accepted. Anything that could leave the site
 * ("//host", "/\host", an absolute URL) is refused, so a crafted link cannot
 * turn sign-in into an open redirect.
 */
export function isSafeReturnPath(path: string | null | undefined): path is string {
  if (!path || !path.startsWith('/')) return false
  if (path.startsWith('//') || path.startsWith('/\\')) return false
  if (/[\u0000-\u001f]/.test(path)) return false
  return true
}

export function rememberReturnTo(path: string): void {
  if (!isBrowser || !isSafeReturnPath(path)) return
  // Never return to the sign-in pages themselves.
  if (path.startsWith('/login') || path.startsWith('/auth/')) return
  sessionStorage.setItem(RETURN_TO_KEY, path)
}

/** Returns the remembered path once, then forgets it. */
export function consumeReturnTo(): string | null {
  if (!isBrowser) return null
  const path = sessionStorage.getItem(RETURN_TO_KEY)
  sessionStorage.removeItem(RETURN_TO_KEY)
  return isSafeReturnPath(path) ? path : null
}

/** The current location as a path, for rememberReturnTo. */
export function currentPath(): string {
  if (!isBrowser) return '/'
  return window.location.pathname + window.location.search
}
