// @ts-expect-error The browser tsconfig omits Node types; the test runner provides them.
import { env } from 'node:process'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { FleetLifecycleLookup } from './FleetLifecycleLookup.tsx'

const connection = vi.hoisted(() => ({ origin: '', token: '', operationReads: 0 }))
vi.mock('../lib/api.ts', () => ({
  apiAuthority: () => connection.origin,
  apiSessionVersion: () => 0,
  apiFetch: async (path: string, init: RequestInit = {}) => {
    if ((init.method ?? 'GET') === 'GET' && path.startsWith('/api/v1/fleet/lifecycle/operations/')) connection.operationReads++
    const headers = new Headers(init.headers)
    headers.set('Authorization', `Bearer ${connection.token}`)
    const response = await fetch(connection.origin + path, {...init, headers, redirect:'error'})
    if (!response.ok) throw new Error(`HTTP ${response.status}`)
    return response.json()
  },
}))

describe.skipIf(!env.NORN_TEST_WEB_ACTOR_ORIGIN)('loopback lifecycle actor binding', () => {
  it('retains an accepted request across an error, refuses another actor, and reopens with the original', async () => {
    connection.origin = env.NORN_TEST_WEB_ACTOR_ORIGIN
    connection.token = env.NORN_TEST_WEB_ACTOR_PRIMARY
    connection.operationReads = 0
    const target = env.NORN_TEST_WEB_ACTOR_TARGET
    const commit = 'e'.repeat(40)
    localStorage.clear()
    const mount = () => render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canRequest canBindRequestActor /></QueryClientProvider>)
    const first = mount()
    fireEvent.change(screen.getByLabelText('Registered target ID'), {target:{value:target}})
    fireEvent.change(screen.getByLabelText('Source commit'), {target:{value:commit}})
    fireEvent.click(screen.getByRole('button', {name:'Record request'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('request could not be confirmed')
    expect(screen.getByText('Unconfirmed setup requests on this browser')).toBeInTheDocument()
    first.unmount()

    connection.token = env.NORN_TEST_WEB_ACTOR_OTHER
    const second = mount()
    fireEvent.click(screen.getByRole('button', {name:'Restore request details'}))
    fireEvent.click(screen.getByRole('button', {name:'Record request'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('retained request identity cannot be confirmed')
    second.unmount()

    connection.token = env.NORN_TEST_WEB_ACTOR_PRIMARY
    mount()
    // The first response was lost, so locate the accepted request through the
    // authority and open it before replaying the retained idempotency key.
    const headers = {Authorization: `Bearer ${connection.token}`}
    const directoryResponse = await fetch(connection.origin + '/api/v1/fleet/lifecycle/operations', {headers})
    expect(directoryResponse.ok).toBe(true)
    const directory = await directoryResponse.json() as {items:{id:string;targetId:string;action:string}[]}
    let acceptedID = ''
    for (const item of directory.items.filter(item => item.targetId === target && item.action === 'refresh')) {
      const response = await fetch(connection.origin + '/api/v1/fleet/lifecycle/operations/' + item.id, {headers})
      const operation = await response.json() as {sourceCommit:string}
      if (operation.sourceCommit === commit) acceptedID = item.id
    }
    expect(acceptedID).not.toBe('')
    fireEvent.change(screen.getByLabelText('Operation ID'), {target:{value:acceptedID}})
    fireEvent.click(screen.getByRole('button', {name:'Open operation'}))
    expect(await screen.findByText(/Request record phase:/)).toHaveTextContent('requested')
    const readsBeforeReplay = connection.operationReads
    fireEvent.click(screen.getByRole('button', {name:'Restore request details'}))
    fireEvent.click(screen.getByRole('button', {name:'Record request'}))
    await waitFor(() => expect(screen.queryByText('Unconfirmed setup requests on this browser')).not.toBeInTheDocument())
    expect(await screen.findByText(/Request record phase:/)).toHaveTextContent('requested')
    await waitFor(() => expect(connection.operationReads).toBeGreaterThan(readsBeforeReplay))
    await waitFor(() => expect(screen.queryByText(/Refreshing operation evidence/)).not.toBeInTheDocument())
    await waitFor(() => expect(screen.getByText(/At this authority read:/).parentElement).toHaveTextContent('A plan has not yet been verified'))
  })
})

describe.skipIf(!env.NORN_TEST_WEB_TARGET_ACTOR_ORIGIN)('loopback target registration actor binding', () => {
  it('restores an accepted registration and refuses a different actor before retrying', async () => {
    connection.origin = env.NORN_TEST_WEB_TARGET_ACTOR_ORIGIN
    connection.token = env.NORN_TEST_WEB_TARGET_ACTOR_PRIMARY
    localStorage.clear()
    const mount = () => render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canRegisterTarget canBindTargetActor /></QueryClientProvider>)
    const first = mount()
    fireEvent.click(screen.getByText('Register an environment target'))
    fireEvent.change(screen.getByLabelText('Provider account'),{target:{value:'web-actor-fixture'}})
    fireEvent.change(screen.getByLabelText('State backend URI'),{target:{value:'s3://web-actor-fixture/state'}})
    fireEvent.change(screen.getByLabelText('Target alias'),{target:{value:'environment:web-actor-fixture'}})
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('Registration or its readback could not be confirmed')
    first.unmount()

    connection.token = env.NORN_TEST_WEB_TARGET_ACTOR_OTHER
    const second = mount()
    fireEvent.click(screen.getByRole('button',{name:'Restore target details'}))
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('retained request identity cannot be confirmed')
    second.unmount()

    connection.token = env.NORN_TEST_WEB_TARGET_ACTOR_PRIMARY
    mount()
    fireEvent.click(screen.getByRole('button',{name:'Restore target details'}))
    fireEvent.click(screen.getByRole('button',{name:'Register target'}))
    expect(await screen.findByText(/Target registered and identity confirmed/)).toHaveTextContent('tgt_')
    await waitFor(() => expect(screen.queryByText('Unconfirmed setup requests on this browser')).not.toBeInTheDocument())
  })
})
