/** Local JSON mirror of v2/api/internal/launchcontract/contract.go. */
export type Result = 'pass' | 'fail' | 'unknown'
export interface Workload { name: string; kind: 'endpoint' | 'worker'; port?: number; dockerfile?: string }
export interface Finding { code: string; severity: 'block' | 'warn' | 'info'; message: string; action: string }
export interface Discovery { workloads: Workload[]; secretKeys: string[]; evidence: string[]; findings: Finding[] }
export interface Intent { name: string; source: string; revision: string; environment: string; workloads: Workload[] }
export interface Plan { intent: Intent; specYaml: string; secretKeys: string[]; findings: Finding[] }
export interface Checks { revision: string; results: Record<string, Result>; availableKeys: string[] }
export interface Observation { name: string; revision: string; observedAt: string; signal: 'route' | 'canary'; result: Result }
export interface Report { status: string; findings: Finding[] }
export interface Scenario {
  version: 'norn.launch/v1'
  discovery: Discovery
  plan: Plan
  checks: Checks
  observations: Observation[]
  readiness: Report & { status: 'ready' | 'blocked' }
  verification: Report & { status: 'verified' | 'failed' | 'unknown' }
}
export interface WorkloadLaunchProps {
  initialIntent?: Intent
  onAnalyze: (intent: Intent) => Promise<Scenario>
  onReview: (scenario: Scenario) => Promise<Scenario>
  /** Resolving acknowledges a request only; it does not approve or deploy. */
  onRequestApproval: (scenario: Scenario) => Promise<void>
}
