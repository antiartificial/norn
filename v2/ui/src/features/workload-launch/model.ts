import type { Finding, Intent, Scenario, Workload } from './types.ts'

export const requiredChecks = ['source', 'build', 'capacity', 'dependencies', 'admission']
export const compare = (a: string, b: string) => a < b ? -1 : a > b ? 1 : 0
export const orderedWorkloads = (items: Workload[]) => [...items].sort((a, b) => compare(a.name, b.name))
export const orderedFindings = (items: Finding[]) => [...items].sort((a, b) => {
  const rank = { block: 0, warn: 1, info: 2 }
  return rank[a.severity] - rank[b.severity] || compare(a.code, b.code) || compare(a.message, b.message)
})
export function intentProblem(intent: Intent): string | null {
  if (!intent.name.trim() || !intent.source.trim() || !intent.environment.trim()) return 'Enter a launch name, source and environment.'
  if (!/^[a-f0-9]{40}$/.test(intent.revision)) return 'Enter a full 40-character lowercase Git SHA.'
  return null
}
function validWorkloads(items: Workload[]) {
  return new Set(items.map(item => item.name)).size === items.length && items.every(item =>
    item.name.trim() && (item.kind === 'worker' || item.kind === 'endpoint'))
}
export function sameIntent(a: Intent, b: Intent): boolean {
  const serialize = (intent: Intent) => JSON.stringify([intent.name, intent.source, intent.revision, intent.environment,
    orderedWorkloads(intent.workloads).map(w => [w.name, w.kind, w.port, w.dockerfile])])
  return serialize(a) === serialize(b)
}
export function assertResponse(scenario: Scenario, intent: Intent, reviewing: boolean) {
  if (scenario.version !== 'norn.launch/v1' || !validWorkloads(scenario.discovery.workloads) ||
    !validWorkloads(scenario.plan.intent.workloads) ||
    !sameIntent({ ...scenario.plan.intent, workloads: [] }, { ...intent, workloads: [] }) ||
    (reviewing && !sameIntent(scenario.plan.intent, intent)) ||
    scenario.plan.intent.workloads.some(w => !scenario.discovery.workloads.some(d =>
      sameIntent({ ...intent, workloads: [w] }, { ...intent, workloads: [d] })))) {
    throw new Error('Response does not match the current launch. Retry with matching source and unique workloads.')
  }
}
export function readinessFindings(scenario: Scenario): Finding[] {
  const findings = [...scenario.discovery.findings, ...scenario.plan.findings, ...scenario.readiness.findings]
  const block = (code: string, message: string, action: string) => findings.push({ code, severity: 'block', message, action })
  if (!scenario.plan.specYaml.trim()) block('launch.plan.missing', 'The proposed specification is missing.', 'Generate a specification and review it before requesting approval.')
  if (!scenario.plan.intent.workloads.length) block('launch.workloads.empty', 'No workloads selected.', 'Select at least one workload and review again.')
  for (const check of requiredChecks) {
    if (scenario.checks.revision !== scenario.plan.intent.revision || scenario.checks.results[check] !== 'pass') {
      block(`launch.check.${check}`, `${check} evidence is missing, failed or for another revision.`, `Refresh the ${check} check for this Git SHA and review again.`)
    }
  }
  for (const key of [...new Set([...scenario.discovery.secretKeys, ...scenario.plan.secretKeys])].sort()) {
    if (!scenario.checks.availableKeys.includes(key)) block('launch.secret.missing', `Required key ${key} is unavailable.`, 'Make the key available through the existing secret workflow, then review again.')
  }
  if (scenario.readiness.status !== 'ready' && !findings.some(f => f.severity === 'block')) {
    block('launch.readiness.blocked', 'Readiness has not been established.', 'Refresh readiness evidence and review again.')
  }
  // Each stage may carry earlier findings forward.
  const unique = new Map(findings.map(f => [JSON.stringify([f.code, f.severity, f.message, f.action]), f]))
  return orderedFindings([...unique.values()])
}
export function verificationStatus(scenario: Scenario): 'verified' | 'failed' | 'unknown' {
  if (scenario.verification.status === 'failed') return 'failed'
  let missing = !scenario.plan.intent.workloads.length
  for (const workload of scenario.plan.intent.workloads) {
    const observations = scenario.observations.filter(o => o.name === workload.name &&
      o.revision === scenario.plan.intent.revision && o.signal === (workload.kind === 'endpoint' ? 'route' : 'canary') &&
      /Z$/.test(o.observedAt) && Number.isFinite(Date.parse(o.observedAt)))
    const latest = Math.max(...observations.map(o => Date.parse(o.observedAt)))
    const current = observations.filter(o => Date.parse(o.observedAt) === latest)
    if (current.some(o => o.result === 'fail')) return 'failed'
    if (!current.length || current.some(o => o.result !== 'pass')) missing = true
  }
  return !missing && scenario.verification.status === 'verified' &&
    !scenario.verification.findings.some(f => f.severity === 'block') ? 'verified' : 'unknown'
}
export function reviewInput(analysis: Scenario, intent: Intent): Scenario {
  return { ...analysis, plan: { intent, specYaml: '', secretKeys: analysis.discovery.secretKeys, findings: [] },
    checks: { revision: intent.revision, results: {}, availableKeys: [] }, observations: [],
    readiness: { status: 'blocked', findings: [] }, verification: { status: 'unknown', findings: [] } }
}
