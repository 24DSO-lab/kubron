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
