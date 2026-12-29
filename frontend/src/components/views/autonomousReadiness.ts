// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

export interface AutonomyReadinessBinding { id: string; profileID: string; lifecycle: string; profileState: string }
export interface AutonomyReadiness { activePolicies: number; activeProfiles: number; activeBindings: number; unresolvedBindings: number; bindings: AutonomyReadinessBinding[] }
type ConfigurationLike = { policies?: Array<Record<string, unknown>>; profiles?: Array<Record<string, unknown>>; bindings?: Array<Record<string, unknown>> } | null | undefined
function field(value: Record<string, unknown>, upper: string, lower: string): unknown { return value[upper] ?? value[lower] }
function lifecycle(value: Record<string, unknown>): string { return String(field(value, 'Lifecycle', 'lifecycle') ?? 'unknown') }
export function summarizeAutonomyConfiguration(configuration: ConfigurationLike): AutonomyReadiness {
  const policies = configuration?.policies ?? [], profiles = configuration?.profiles ?? [], bindings = configuration?.bindings ?? []
  const profileStates = new Map(profiles.map(profile => [String(field(profile, 'ID', 'id') ?? ''), lifecycle(profile)]))
  const rows = bindings.map(binding => {
    const profileID = String(field(binding, 'ProfileID', 'profileID') ?? '')
    return { id: String(field(binding, 'ID', 'id') ?? ''), profileID, lifecycle: lifecycle(binding), profileState: profileStates.get(profileID) ?? 'missing' }
  })
  return {
    activePolicies: policies.filter(item => lifecycle(item) === 'active').length,
    activeProfiles: profiles.filter(item => lifecycle(item) === 'active').length,
    activeBindings: rows.filter(item => item.lifecycle === 'active').length,
    unresolvedBindings: rows.filter(item => item.lifecycle === 'active' && item.profileState !== 'active').length,
    bindings: rows,
  }
}

export interface AuthorizationGrantDiagnostic {
  id: string
  principalID: string
  clusterID: string
  principalState: string
  state: string
  expiresAt: string
  status: 'unexpired' | 'expiring-soon' | 'expired' | 'revoked' | 'principal-inactive' | 'principal-stale' | 'unknown'
}
export interface AuthorizationGrantSummary {
  unexpired: number
  expiringSoon: number
  expired: number
  revoked: number
  unknown: number
  items: AuthorizationGrantDiagnostic[]
}
export function summarizeAuthorizationGrants(grants: Array<Record<string, unknown>>, nowMs: number): AuthorizationGrantSummary {
  const items = grants.map(grant => {
    const rawExpiry = String(field(grant, 'ExpiresAt', 'expiresAt') ?? '')
    const expiry = Date.parse(rawExpiry)
    const state = String(field(grant, 'State', 'state') ?? 'unknown')
    const principalState = String(grant.principalState ?? 'unknown')
    let status: AuthorizationGrantDiagnostic['status']
    if (state === 'revoked') status = 'revoked'
    else if (state !== 'active' || !Number.isFinite(expiry)) status = 'unknown'
    else if (principalState !== 'active') status = 'principal-inactive'
    else if (Number(field(grant, 'PrincipalRevision', 'principalRevision')) > 0 &&
      Number(field(grant, 'PrincipalRevision', 'principalRevision')) !== Number(grant.principalRevision)) status = 'principal-stale'
    else if (nowMs >= expiry) status = 'expired'
    else if (expiry - nowMs <= 7 * 24 * 60 * 60 * 1000) status = 'expiring-soon'
    else status = 'unexpired'
    return {
      id: String(field(grant, 'ID', 'id') ?? ''),
      principalID: String(grant.principalID ?? ''),
      clusterID: String(field(grant, 'ClusterID', 'clusterId') ?? ''),
      principalState,
      state,
      expiresAt: rawExpiry,
      status,
    }
  })
  return {
    unexpired: items.filter(item => item.status === 'unexpired').length,
    expiringSoon: items.filter(item => item.status === 'expiring-soon').length,
    expired: items.filter(item => item.status === 'expired').length,
    revoked: items.filter(item => item.status === 'revoked').length,
    unknown: items.filter(item => item.status === 'unknown' || item.status === 'principal-inactive' || item.status === 'principal-stale').length,
    items,
  }
}

export function summarizeLocalPermissionGrants(grants: Array<Record<string, unknown>>, nowMs: number): AuthorizationGrantSummary {
  const items = grants.map(grant => {
    const rawExpiry = String(grant.expiresAt ?? '')
    const expiry = Date.parse(rawExpiry)
    const state = String(grant.state ?? 'unknown')
    const principalState = String(grant.principalState ?? 'unknown')
    const originalRevision = Number(grant.principalRevision)
    const currentRevision = Number(grant.currentPrincipalRevision)
    const revisionsKnown = grant.principalRevision !== undefined && grant.principalRevision !== null &&
      grant.currentPrincipalRevision !== undefined && grant.currentPrincipalRevision !== null &&
      Number.isFinite(originalRevision) && originalRevision > 0 &&
      Number.isFinite(currentRevision) && currentRevision > 0
    let status: AuthorizationGrantDiagnostic['status']
    if (state === 'revoked') status = 'revoked'
    else if (state !== 'active' || !Number.isFinite(expiry)) status = 'unknown'
    else if (principalState !== 'active') status = 'principal-inactive'
    else if (!revisionsKnown) status = 'unknown'
    else if (originalRevision !== currentRevision) status = 'principal-stale'
    else if (nowMs >= expiry) status = 'expired'
    else if (expiry - nowMs <= 7 * 24 * 60 * 60 * 1000) status = 'expiring-soon'
    else status = 'unexpired'
    return {
      id: String(grant.id ?? ''),
      principalID: String(grant.principalID ?? ''),
      clusterID: String(grant.clusterId ?? ''),
      principalState,
      state,
      expiresAt: rawExpiry,
      status,
    }
  })
  return {
    unexpired: items.filter(item => item.status === 'unexpired').length,
    expiringSoon: items.filter(item => item.status === 'expiring-soon').length,
    expired: items.filter(item => item.status === 'expired').length,
    revoked: items.filter(item => item.status === 'revoked').length,
    unknown: items.filter(item => item.status === 'unknown' || item.status === 'principal-inactive' || item.status === 'principal-stale').length,
    items,
  }
}
