// @ts-expect-error The browser tsconfig omits Node types; the local test runner provides them.
import { env } from 'node:process'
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
    expect(evidence).toHaveTextContent('Workload readiness has not been checked; this observation does not release either fence.')
    expect(screen.getAllByText(operation)).not.toHaveLength(0)
    expect(screen.getAllByText(target)).not.toHaveLength(0)
    expect(screen.queryByRole('button',{name:'Request execution'})).not.toBeInTheDocument()
  })
})
