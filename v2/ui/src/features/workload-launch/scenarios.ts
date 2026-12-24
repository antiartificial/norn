import type { Scenario } from './types.ts'

/** Synthetic offline fixture. These values are not runtime evidence. */
export function syntheticScenario(): Scenario {
  const revision = 'a'.repeat(40)
  const workloads = [{ name: 'api', kind: 'endpoint', port: 8080 }, { name: 'jobs', kind: 'worker' }] satisfies Scenario['discovery']['workloads']
  return {
    version: 'norn.launch/v1',
    discovery: { workloads, secretKeys: ['DATABASE_URL'], evidence: ['Synthetic Dockerfile inspection'], findings: [] },
    plan: { intent: { name: 'example', source: 'example/repository', revision, environment: 'test', workloads },
      specYaml: '# Synthetic preview only\nname: example\n', secretKeys: ['DATABASE_URL'], findings: [] },
    checks: { revision, results: { source: 'pass', build: 'pass', capacity: 'pass', dependencies: 'pass', admission: 'pass' }, availableKeys: ['DATABASE_URL'] },
    observations: [], readiness: { status: 'ready', findings: [] }, verification: { status: 'unknown', findings: [] },
  }
}
