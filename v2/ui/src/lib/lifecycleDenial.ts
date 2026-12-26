// The API verifies the signature against the installation or archived key.
// Clients check scope and request binding before displaying its decision.
export function validDenialAttestation(
  operationId: string,
  target: { provider: string; providerAccount: string; stateBackend: string },
  denial: { containedAttestation?: string; evidence: { requestRunId: number; reviewRunId: number } },
): boolean {
  const { provider, providerAccount, stateBackend } = target
  if (typeof provider !== 'string' || !provider || typeof stateBackend !== 'string') return false
  const present = Object.prototype.hasOwnProperty.call(denial, 'containedAttestation')
  if (provider !== 'none' && !stateBackend.startsWith('contained:')) return !present
  if (provider !== 'none' || providerAccount !== 'isolated-loopback' ||
      !/^contained:\/\/qualification\/[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/.test(stateBackend) ||
      stateBackend === 'contained://qualification/' + operationId) return false
  const proof = denial.containedAttestation
  if (!present || typeof proof !== 'string' || proof.length > 220) return false
  const { requestRunId, reviewRunId } = denial.evidence
  const match = /^v[12]\.([1-9][0-9]*)\.([a-f0-9]{64})\.[a-f0-9]{128}$/.exec(proof)
  return !!match && match[2] !== '0'.repeat(64) && Number.isSafeInteger(requestRunId) &&
    match[1] === String(requestRunId) && requestRunId !== reviewRunId
}
