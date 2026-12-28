import { useState } from 'react'
import { LocalDeployment } from '../src/features/workload-launch/LocalDeployment.tsx'
import './guest-walkthrough.css'

// The disposable controller supplies public review identities. Credentials stay
// in the local proxy. Keep both choices bound to their existing approvals.
export function GuestWalkthrough({ reviews, recheckEvidence }) {
  const [choice, setChoice] = useState('candidate')
  return <main className="guest-walkthrough">
    <header>
      <h1>Orders</h1>
      <div role="group" aria-label="Release">
        {['combined', 'candidate'].map(key =>
          <button type="button" key={key} aria-pressed={choice === key} onClick={() => setChoice(key)}>
            {key === 'combined' ? 'Baseline' : 'Canary / retry'}
          </button>)}
      </div>
    </header>
    <LocalDeployment key={choice} reviewId={reviews[choice]} revision={reviews[choice + 'Revision']}
      digest={reviews[choice + 'Digest']} recheckEvidence={recheckEvidence} />
  </main>
}
