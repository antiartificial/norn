export interface DurableIntent {
  key: string
  storageKey: string
  request: string
  persistence: 'local' | 'memory'
  actorBinding?: string
}

interface StoredIntent {
  request: string
  key: string
  actorBinding?: unknown
}

interface StoredIntentSet {
  version: 2
  intents: StoredIntent[]
}

const memoryIntents = new Map<string, Map<string, StoredIntent>>()
const storagePrefix = 'norn:durable-intent:v1:'

function parseStored(raw: string | null): StoredIntent[] {
  if (!raw) return []
  const parsed = JSON.parse(raw) as StoredIntent | StoredIntentSet | null
  if (!parsed || typeof parsed !== 'object') return []
  if ('version' in parsed && parsed.version === 2 && Array.isArray(parsed.intents)) {
    return parsed.intents.filter((intent): intent is StoredIntent => !!intent && typeof intent.request === 'string' && typeof intent.key === 'string' && intent.key.length > 0)
  }
  return 'request' in parsed && typeof parsed.request === 'string' && typeof parsed.key === 'string' && parsed.key.length > 0 ? [parsed] : []
}

function remember(storageKey: string, intents: StoredIntent[]) {
  const remembered = memoryIntents.get(storageKey) ?? new Map<string, StoredIntent>()
  for (const intent of intents) remembered.set(intent.request, intent)
  memoryIntents.set(storageKey, remembered)
}

/** Return locally retained requests for display; this never sends a mutation. */
export function retainedDurableIntents(scopePrefix: string): { scope: string; request: string; key: string }[] {
  const result: { scope: string; request: string; key: string }[] = []
  try {
    for (let index = 0; index < localStorage.length; index += 1) {
      const storageKey = localStorage.key(index)
      if (!storageKey?.startsWith(storagePrefix)) continue
      let scope: string
      try { scope = decodeURIComponent(storageKey.slice(storagePrefix.length)) } catch { continue }
      if (!scope.startsWith(scopePrefix)) continue
      let intents: StoredIntent[]
      try { intents = parseStored(localStorage.getItem(storageKey)) } catch { continue }
      for (const intent of intents) result.push({ scope, ...intent })
    }
  } catch { return [] }
  return result
}

/**
 * Persists a mutation key before the request leaves the browser. Distinct
 * payloads under one action scope retain distinct keys, so an uncertain A,
 * later B, and retry of A still converge independently.
 */
export function durableIntent(scope: string, request: unknown, actorBinding?: string): DurableIntent {
  // Retain the v1 storage namespace so pending keys survive a UI upgrade. The
  // value is migrated from one StoredIntent to the v2 multi-intent envelope.
  const storageKey = `${storagePrefix}${encodeURIComponent(scope)}`
  const serialized = JSON.stringify(request)
  if (actorBinding !== undefined && !/^[0-9a-f]{64}$/.test(actorBinding)) throw new Error('Invalid lifecycle request identity.')
  let stored: StoredIntent[] = []
  try {
    stored = parseStored(localStorage.getItem(storageKey))
    remember(storageKey, stored)
  } catch { /* fall back to the tab-local intent below */ }

  const checked = (intent: StoredIntent, persistence: 'local' | 'memory'): DurableIntent => {
    if (intent.actorBinding !== actorBinding) throw new Error('The retained request identity cannot be confirmed. Inspect the original authority before retrying.')
    return { request:intent.request, key:intent.key, storageKey, persistence, actorBinding }
  }
  const match = stored.find((intent) => intent.request === serialized && intent.key)
  if (match) return checked(match, 'local')

  const remembered = memoryIntents.get(storageKey)?.get(serialized)
  if (remembered?.key) return checked(remembered, 'memory')

  const created = { request: serialized, key: `norn-web-${crypto.randomUUID()}`, actorBinding }
  const all = memoryIntents.get(storageKey) ?? new Map<string, StoredIntent>()
  all.set(serialized, created)
  const next = [...all.values()]
  remember(storageKey, next)
  try {
    localStorage.setItem(storageKey, JSON.stringify({ version: 2, intents: next } satisfies StoredIntentSet))
    return { ...created, storageKey, persistence: 'local' }
  } catch {
    return { ...created, storageKey, persistence: 'memory' }
  }
}

export function clearDurableIntent(intent: DurableIntent): void {
  const memory = memoryIntents.get(intent.storageKey)
  if (memory?.get(intent.request)?.key === intent.key) memory.delete(intent.request)
  if (memory?.size === 0) memoryIntents.delete(intent.storageKey)

  try {
    const stored = parseStored(localStorage.getItem(intent.storageKey))
    const next = stored.filter((candidate) => candidate.request !== intent.request || candidate.key !== intent.key)
    if (next.length === stored.length) return
    if (next.length === 0) localStorage.removeItem(intent.storageKey)
    else localStorage.setItem(intent.storageKey, JSON.stringify({ version: 2, intents: next } satisfies StoredIntentSet))
  } catch { /* best effort */ }
}
