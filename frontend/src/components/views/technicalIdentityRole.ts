// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

export interface TechnicalIdentityRoleInput {
  id: string
  kind: 'service' | 'team'
  orgId: string
  teamId?: string
}
export type TechnicalIdentityRole = 'processor' | 'source' | 'service' | 'team'
export function isDesktopProcessorIdentity(identity: Pick<TechnicalIdentityRoleInput, 'id'>, processorIdentityIDs: ReadonlySet<string>): boolean {
  return processorIdentityIDs.has(identity.id)
}
export function isDesktopSourceIdentity(identity: TechnicalIdentityRoleInput, processorIdentityIDs: ReadonlySet<string>): boolean {
  return identity.kind === 'service' && identity.orgId === 'local' && !identity.teamId && !isDesktopProcessorIdentity(identity, processorIdentityIDs)
}
export function technicalIdentityRole(identity: TechnicalIdentityRoleInput, processorIdentityIDs: ReadonlySet<string>): TechnicalIdentityRole {
  if (isDesktopProcessorIdentity(identity, processorIdentityIDs)) return 'processor'
  if (isDesktopSourceIdentity(identity, processorIdentityIDs)) return 'source'
  return identity.kind === 'team' ? 'team' : 'service'
}
