// @ts-expect-error Node test dependencies are outside the browser tsconfig.
import { readFileSync } from 'node:fs'
// @ts-expect-error Vitest runs with Node WebCrypto.
import { webcrypto } from 'node:crypto'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { apiAuthority, clearMemoryAccessToken, hasMemoryAccessToken } from '../lib/api.ts'
import { App } from '../App.tsx'
import { ToastProvider } from './ui/Toast.tsx'
const env = (globalThis as typeof globalThis & { process: {env: Record<string,string|undefined>} }).process.env
it.skipIf(!env.NORN_TEST_HANDOFF_PORT)('opens an installed request from the directory and verifies the current handoff', async () => {
  const port = Number(env.NORN_TEST_HANDOFF_PORT)
  const id = env.NORN_TEST_HANDOFF_OPERATION!
  const phase = env.NORN_TEST_HANDOFF_PHASE!
  const origin = 'http://127.0.0.1:' + port
  expect(apiAuthority()).toEqual(origin)
  expect(Number.isInteger(port) && port > 0 && port <= 65535).toBe(true)
  const original = globalThis.fetch
  const calls: string[] = []
  const token = readFileSync(env.NORN_TEST_HANDOFF_TOKEN_FILE!, 'utf8').trim()
  const headers: string[] = []
  vi.stubGlobal('crypto',webcrypto)
  vi.stubGlobal('fetch', async (input:string, init:RequestInit) => {
    const url = new URL(input)
    calls.push(url.pathname)
    const value = new Headers(init.headers).get('Authorization')
    headers.push(value === null ? 'anonymous' : value === 'Bearer ' + token ? 'operator' : value === 'Bearer invalid-fixture' ? 'invalid' : 'unknown')
    if (url.origin !== origin || !url.pathname.startsWith('/api/v1/') ||
        (init.method ?? 'GET') !== 'GET' || init.redirect !== 'error') throw new Error('Expected only authenticated loopback reads')
    return original(input,init)
  })
  const cache = new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})
  try {
    clearMemoryAccessToken()
    window.history.replaceState({}, '', '/fleet')
    render(<QueryClientProvider client={cache}><ToastProvider><App /></ToastProvider></QueryClientProvider>)
    const field = await screen.findByLabelText('Local review token')
    fireEvent.change(field,{target:{value:'invalid-fixture'}})
    fireEvent.click(screen.getByRole('button',{name:'Open review'}))
    await screen.findByRole('alert')
    expect(hasMemoryAccessToken()).toBe(false)
    fireEvent.change(field,{target:{value:token}})
    fireEvent.click(screen.getByRole('button',{name:'Open review'}))
    expect(await screen.findByRole('heading',{name:'Local lifecycle review'}, {timeout:4000})).toBeVisible()
    fireEvent.click(await screen.findByRole('button',{name:new RegExp(id)}))
    expect(calls.some(path=>path.endsWith('/bot-request'))).toBe(false)
    if (phase === 'pending') {
      fireEvent.click(await screen.findByRole('button',{name:'Refresh bot request status'}))
      expect(await screen.findByText(/waiting for an independent human decision/)).toBeInTheDocument()
      expect(calls.filter(path=>path.endsWith('/bot-request'))).toHaveLength(1)
    } else {
      expect(['approve','deny']).toContain(phase)
      expect(await screen.findByText(phase === 'approve' ? /independently verified at/ : /Denied at/)).toBeInTheDocument()
      expect(screen.queryByRole('button',{name:'Refresh bot request status'})).toBeNull()
    }
    expect(calls.filter(path => path !== '/api/v1/capabilities' && !path.startsWith('/api/v1/fleet/lifecycle/'))).toEqual([])
    expect(screen.queryByLabelText(/decision run ID/i)).toBeNull()
    fireEvent.click(screen.getByRole('button',{name:'Clear local session'}))
    await screen.findByLabelText('Local review token')
    expect(hasMemoryAccessToken()).toBe(false)
    expect(screen.queryByRole('button',{name:new RegExp(id)})).toBeNull()
    expect(headers.slice(0,2)).toEqual(['anonymous','invalid'])
    expect(headers.slice(2,-1).every(role => role === 'operator')).toBe(true)
    expect(headers.at(-1)).toBe('anonymous')
  } finally {
    cache.clear()
    clearMemoryAccessToken()
    vi.unstubAllGlobals()
  }
})
