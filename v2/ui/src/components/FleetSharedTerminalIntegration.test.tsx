// @ts-expect-error The browser tsconfig omits Node types; the local test runner provides them.
import { env } from 'node:process'
// @ts-expect-error The browser tsconfig omits Node types; the local test runner provides them.
import { readFileSync } from 'node:fs'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { FleetLifecycleLookup } from './FleetLifecycleLookup.tsx'

const connection=vi.hoisted(()=>({origin:'',token:''}))
vi.mock('../lib/api.ts',()=>({
  apiAuthority:()=>connection.origin,
  apiSessionVersion:()=>0,
  apiFetch:async(path:string,init:RequestInit={})=>{
    if (init.method && init.method!=='GET') throw new Error(`Unexpected ${init.method} request`)
    const headers=new Headers(init.headers);headers.set('Authorization',`Bearer ${connection.token}`)
    if(appConfigured) headers.set('X-Norn-Fixture-Client','web')
    const response=await fetch(connection.origin+path,{...init,headers,redirect:'error'})
    if (!response.ok) throw new Error(`HTTP ${response.status}`)
    return response.json()
  },
}))

const configured=Boolean(env.NORN_TEST_SHARED_ORIGIN && env.NORN_TEST_SHARED_OPERATION && env.NORN_TEST_SHARED_TOKEN && env.NORN_TEST_SHARED_TARGET)

describe.skipIf(!configured)('shared lifecycle terminal',()=>{
  it('opens verified refresh evidence without offering the effect again',async()=>{
    connection.origin=env.NORN_TEST_SHARED_ORIGIN
    connection.token=env.NORN_TEST_SHARED_TOKEN
    const operation=env.NORN_TEST_SHARED_OPERATION
    const target=env.NORN_TEST_SHARED_TARGET
    render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canRequestExecution /></QueryClientProvider>)
    fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:operation}})
    fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
    if(env.NORN_TEST_SHARED_INTERRUPTION==='1'){
      const warning=await screen.findByText(/Start recorded; effect outcome unknown/)
      expect(warning.closest('[role="status"]')).toHaveTextContent('before any retry')
      expect(screen.getAllByText(operation)).not.toHaveLength(0)
      expect(screen.queryByRole('button',{name:'Request execution'})).not.toBeInTheDocument()
      return
    }
    const evidence=(await screen.findByText(/Reviewed state and provider scope verified at the terminal observation/)).closest('[role="status"]')
    expect(evidence).toHaveTextContent('Workload readiness has not been checked. This observation does not release either fence.')
    expect(screen.getAllByText(operation)).not.toHaveLength(0)
    expect(screen.getAllByText(target)).not.toHaveLength(0)
    expect(screen.queryByRole('button',{name:'Request execution'})).not.toBeInTheDocument()
  })
})

const appPort=env.NORN_TEST_APP_PORT ?? ''
const appConfigured=/^(?:[1-9]\d{0,3}|[1-5]\d{4}|6[0-4]\d{3}|65[0-4]\d{2}|655[0-2]\d|6553[0-5])$/.test(appPort) &&
  Boolean(env.NORN_TEST_APP_TOKEN_FILE && env.NORN_TEST_APP_OPERATION && env.NORN_TEST_APP_TARGET &&
    /^[a-f0-9]{64}$/.test(env.NORN_TEST_APP_RESPONSE ?? '') && env.NORN_TEST_APP_OBSERVED)

describe.skipIf(!appConfigured)('shared application observation',()=>{
  it('reads shared application observation',async()=>{
    connection.origin=`http://127.0.0.1:${appPort}`
    connection.token=readFileSync(env.NORN_TEST_APP_TOKEN_FILE!,'utf8')
    const operation=env.NORN_TEST_APP_OPERATION!
    const target=env.NORN_TEST_APP_TARGET!
    const expectedResponse=env.NORN_TEST_APP_RESPONSE!
    const observedAt=env.NORN_TEST_APP_OBSERVED!
    const originalFetch=globalThis.fetch
    const fetchSpy=vi.spyOn(globalThis,'fetch').mockImplementation(async(input,init)=>{
      const response=await originalFetch(input,init)
      const body=await response.clone().json()
      expect(body.workloadObservation).toMatchObject({operationId:operation,targetId:target,responseSha256:expectedResponse,observedAt,applicationRequestVerified:true,currentReadinessEstablished:false,authorizesApply:false,releasesFence:false})
      return response
    })
    try {
      render(<QueryClientProvider client={new QueryClient({defaultOptions:{queries:{retry:false},mutations:{retry:false}}})}><FleetLifecycleLookup canRequestExecution /></QueryClientProvider>)
      fireEvent.change(screen.getByLabelText('Operation ID'),{target:{value:operation}})
      fireEvent.click(screen.getByRole('button',{name:'Open operation'}))
      const evidence=(await screen.findByText(/Reviewed state and provider scope verified at the terminal observation/)).closest('[role="status"]')
      expect(evidence).toHaveTextContent(`The application answered a verified request at ${observedAt}.`)
      expect(evidence).toHaveTextContent('Current health is unknown. Both fences require separate release.')
      expect(screen.getAllByText(operation)).not.toHaveLength(0)
      expect(screen.getAllByText(target)).not.toHaveLength(0)
      expect(screen.queryByRole('button',{name:/retry/i})).not.toBeInTheDocument()
      expect(screen.queryByRole('button',{name:'Request execution'})).not.toBeInTheDocument()
      expect(screen.queryByRole('button',{name:/release/i})).not.toBeInTheDocument()
      expect(fetchSpy).toHaveBeenCalledTimes(1)
    } finally {
      fetchSpy.mockRestore()
      connection.token=''
    }
  })
})
