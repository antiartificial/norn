import { afterEach, describe, expect, it, vi } from 'vitest'
import { clearLifecyclePending, lifecyclePending, markLifecyclePending } from './lifecyclePending.ts'

afterEach(() => { vi.restoreAllMocks(); localStorage.clear() })

describe('unconfirmed lifecycle requests', () => {
  it('isolates warnings by authority, operation and action', () => {
    expect(markLifecyclePending('https://a.example','op-1','execution')).toBe(true)
    expect(markLifecyclePending('https://a.example','op-1','execution')).toBe(false)
    expect(lifecyclePending('https://a.example','op-1','execution')).toBe('pending')
    expect(lifecyclePending('https://b.example','op-1','execution')).toBe('clear')
    expect(lifecyclePending('https://a.example','op-2','execution')).toBe('clear')
    expect(lifecyclePending('https://a.example','op-1','plan-launch')).toBe('clear')
    expect(clearLifecyclePending('https://a.example','op-1','execution')).toBe(true)
    expect(lifecyclePending('https://a.example','op-1','execution')).toBe('clear')
  })

  it('treats malformed or unavailable storage as unresolved', () => {
    expect(markLifecyclePending('authority','op','external-execution')).toBe(true)
    const key=localStorage.key(0)!
    localStorage.setItem(key,'unexpected')
    expect(lifecyclePending('authority','op','external-execution')).toBe('invalid')
    expect(markLifecyclePending('authority','op','external-execution')).toBe(false)
    vi.spyOn(Storage.prototype,'getItem').mockImplementation(()=>{throw new Error('denied')})
    expect(lifecyclePending('authority','op','external-execution')).toBe('unavailable')
    expect(markLifecyclePending('authority','op','external-execution')).toBe(false)
  })
})
