// What each OAuth scope lets an application do, in plain words. Shown on the
// consent page and in the connected-apps list.
const SCOPE_LABELS: Record<string, string> = {
  'career:read': 'Read your jobs, applications, evaluation reports, CV and profile',
  'career:write': 'Add and change jobs, applications and your profile',
}

/** An unknown scope is shown as-is rather than hidden: the user must see everything they grant. */
export function describeScope(scope: string): string {
  return SCOPE_LABELS[scope] ?? scope
}
