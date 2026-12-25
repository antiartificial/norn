export type LifecyclePendingKind = 'plan-launch' | 'execution' | 'external-execution'
export type LifecyclePendingState = 'clear' | 'pending' | 'unavailable' | 'invalid'

function key(authority: string, operation: string, kind: LifecyclePendingKind): string {
  return `norn:lifecycle-unconfirmed:v1:${encodeURIComponent(authority)}:${encodeURIComponent(operation)}:${kind}`
}

export function lifecyclePending(authority: string, operation: string, kind: LifecyclePendingKind): LifecyclePendingState {
  try {
    const value = localStorage.getItem(key(authority, operation, kind))
    return value === null ? 'clear' : value === 'pending-v1' ? 'pending' : 'invalid'
  } catch { return 'unavailable' }
}

// Record the uncertainty before sending. A storage failure must not silently
// allow a request whose warning would disappear on reload.
export function markLifecyclePending(authority: string, operation: string, kind: LifecyclePendingKind): boolean {
  if (lifecyclePending(authority, operation, kind) !== 'clear') return false
  try {
    localStorage.setItem(key(authority, operation, kind), 'pending-v1')
    return lifecyclePending(authority, operation, kind) === 'pending'
  } catch { return false }
}

export function clearLifecyclePending(authority: string, operation: string, kind: LifecyclePendingKind): boolean {
  try {
    localStorage.removeItem(key(authority, operation, kind))
    return lifecyclePending(authority, operation, kind) === 'clear'
  } catch { return false }
}
