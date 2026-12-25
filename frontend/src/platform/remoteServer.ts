// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

/**
 * Мост к Kubron Server (ADR-0075) — только Desktop. Типы повторяют internal/desktopremote;
 * доступ через window.go, чтобы типы не зависели от `wails generate module`.
 */
import { normalizeError } from './apiError'

export type ConnectionState = 'not_configured' | 'signed_out' | 'signing_in' | 'signed_in' | 'reauth_required'

export interface Connection {
  serverUrl: string
  issuer: string
  clientId: string
  audience: string
  audienceParameter: string
  scopes: string[]
}

export interface ServerStatus {
  state: ConnectionState
  persistence: '' | 'vault' | 'memory'
  verified: boolean
  connection: Connection
}

export type ServerResult =
  | 'ok' | 'sign_in_required' | 'rejected' | 'forbidden' | 'not_found' | 'invalid'
  | 'conflict' | 'rate_limited' | 'unavailable' | 'unknown' | 'unverified'

export interface SourceView {
  id: string
  keyId: string
  organizationId: string
  sourceType: string
  principalId: string
  state: 'enabled' | 'disabled' | 'revoked'
  revision: number
  updatedAt: string
  events: string[]
  actions: string[]
}

export interface SwitchScope {
  kind: 'global' | 'organization' | 'cluster' | 'action'
  organizationId: string
  clusterId: string
  actionId: string
  actionVersion: number
}

export interface SwitchView { active: boolean; revision: number; reasonCode: string; at: string }

export interface RolloutView {
  stage: 'observe_only' | 'canary' | 'controlled_expansion'
  revision: number
  reasonCode: string
  at: string
  actions: string[]
  targets: string[]
}

export interface RunView {
  owner: AutonomyOwnerView
  runId: string
  planId: string
  state: string
  version: number
  createdAt: string
  updatedAt: string
  startedAt?: string
  finishedAt?: string
  expiresAt: string
  succeeded: number
  failed: number
  blocked: number
  unknown: number
  totalSteps?: number
  lastErrorCode?: string
}

export interface AutonomyScopeView {
  kind: string
  organizationId: string
  teamId?: string
  clusterId?: string
  namespace?: string
  workload?: string
  workloadUid?: string
  objectUid?: string
  actionId?: string
  actionVersion?: number
  targetGroupId?: string
}

export interface AutonomyActionView { id: string; version: number }
export interface AutonomyOwnerView { kind: string; organizationId: string; teamId?: string }
export interface AutonomyBudgetWindowView { kind: string; duration: number; calendarUnit?: string; timeZone?: string }
export interface AutonomyLegacyBudgetView { maxExecutions: number; period: number; maxConcurrent: number }
export interface AutonomyLegacyTimeWindowView { startMinute: number; endMinute: number; days: number[] }
export interface AutonomyBudgetRuleView {
  schemaVersion: number
  id: string
  owner: AutonomyOwnerView
  scope: AutonomyScopeView
  dimension: string
  limit: number
  window: AutonomyBudgetWindowView
  revision: number
  policyRef?: string
  policyRevision?: number
  profileRef?: string
  profileRevision?: number
  impactActionId?: string
  impactActionVersion?: number
  impactContractRevision?: number
  impactContractDigest?: string
  impactUnit?: string
  lifecycle: string
}
export interface AutonomyTimeWindowRuleView {
  schemaVersion: number
  id: string
  revision: number
  timeZone: string
  days: number[]
  startMinute: number
  endMinute: number
  crossMidnight: string
}
export interface AutonomyConstraintsView {
  modeCeiling: string
  allowedActions: AutonomyActionView[] | null
  deniedActions: AutonomyActionView[]
  maxRisk: number
  requiredApprovals: string[]
  budgets: AutonomyLegacyBudgetView[]
  budgetRules: AutonomyBudgetRuleView[]
  allowedTimeWindows: AutonomyLegacyTimeWindowView[]
  timeWindowRules: AutonomyTimeWindowRuleView[]
  requireVerification: boolean
  requireRecovery: boolean
  requireAudit: boolean
}
export interface AutonomyPolicyView {
  id: string
  owner: AutonomyOwnerView
  scope: AutonomyScopeView
  constraints: AutonomyConstraintsView
  revision: number
  lifecycle: string
  createdAt: string
  updatedAt: string
}
export interface AutonomyProfileView {
  id: string
  owner: AutonomyOwnerView
  constraints: AutonomyConstraintsView
  revision: number
  lifecycle: string
  createdAt: string
  updatedAt: string
}
export interface AutonomyBindingView {
  id: string
  profileId: string
  owner: AutonomyOwnerView
  scope: AutonomyScopeView
  revision: number
  lifecycle: string
  createdAt: string
  updatedAt: string
}
export interface AutonomyMutationInput {
  operation: 'create' | 'update' | 'deactivate'
  resource: 'policy' | 'profile' | 'binding'
  id?: string
  expectedRevision?: number
  scope?: AutonomyScopeView
  constraints?: AutonomyConstraintsView
  profileId?: string
}
export interface AutonomyMutationReply { result: ServerResult; resource: string; id: string; revision: number }

export interface AutonomyConfigurationReply {
  result: ServerResult
  policies: AutonomyPolicyView[]
  profiles: AutonomyProfileView[]
  bindings: AutonomyBindingView[]
}

export interface StepView {
  stepId: string
  runId: string
  ordinal: number
  actionId: string
  actionVersion: number
  state: string
  version: number
  attempt: number
  createdAt: string
  updatedAt: string
  startedAt?: string
  finishedAt?: string
  resultCode?: string
  dispatchCommitted: boolean
}

export interface RunListReply { result: ServerResult; items: RunView[]; nextCursor: string }
export interface RunReply { result: ServerResult; run?: RunView }
export interface StepListReply { result: ServerResult; items: StepView[]; nextCursor: string }

export interface ParentView { parentId: string; owner: AutonomyOwnerView; state?: string }
export interface ChildView {
  slotId: string
  clusterId: string
  wave: number
  owner: AutonomyOwnerView
  state: string
  run?: RunView
}
export interface ParentEvidence {
  planId: string
  runId: string
  planAuditId: string
  approvals: { id: string; decision: string; auditId: string; occurredAt: string }[]
  stepAuditIds: string[]
  nextAuditCursor?: string
}
export interface ParentListReply { result: ServerResult; items: ParentView[]; nextCursor?: string }
export interface ChildListReply { result: ServerResult; items: ChildView[]; nextCursor?: string }
export interface ParentEvidenceReply { result: ServerResult; evidence?: ParentEvidence }

interface Methods {
  Status(): ServerStatus
  CanonicalOrigin(serverUrl: string): string
  SaveConnection(connection: Connection, confirmedOrigin: string): void
  SignIn(): void
  CancelSignIn(): void
  SignOut(): void
  ListTriggerSources(): { result: ServerResult; sources: SourceView[] }
  SetTriggerSourceState(keyId: string, state: string, revision: number): { result: ServerResult; source?: SourceView; observed: boolean }
  ResolveTriggerSourceState(keyId: string, state: string, revision: number): { result: ServerResult; source?: SourceView; observed: boolean }
  GetKillSwitch(scope: SwitchScope): { result: ServerResult; switch?: SwitchView; observed: boolean }
  SetKillSwitch(scope: SwitchScope, active: boolean, revision: number, reasonCode: string): { result: ServerResult; switch?: SwitchView; observed: boolean }
  ResolveKillSwitch(scope: SwitchScope, active: boolean, revision: number, reasonCode: string): { result: ServerResult; switch?: SwitchView; observed: boolean }
  GetRollout(organizationId: string, clusterId: string): { result: ServerResult; rollout?: RolloutView; observed: boolean }
  SetRolloutObserveOnly(organizationId: string, clusterId: string, revision: number, reasonCode: string): { result: ServerResult; rollout?: RolloutView; observed: boolean }
  ResolveRolloutObserveOnly(organizationId: string, clusterId: string, revision: number, reasonCode: string): { result: ServerResult; rollout?: RolloutView; observed: boolean }
  ListRuns(limit: number, cursor: string, state: string): RunListReply
  GetRun(runId: string): RunReply
  ListRunSteps(runId: string, limit: number, cursor: string): StepListReply
  ListParents(limit: number, cursor: string): ParentListReply
  ListParentChildren(parentId: string, limit: number, cursor: string): ChildListReply
  GetParentEvidence(parentId: string, slot: string, cursor: string): ParentEvidenceReply
  GetAutonomyConfiguration(includeDeactivated: boolean): AutonomyConfigurationReply
  MutateAutonomyConfiguration(input: AutonomyMutationInput): AutonomyMutationReply
}

export async function callServer<K extends keyof Methods>(method: K, ...args: Parameters<Methods[K]>): Promise<ReturnType<Methods[K]>> {
  const bridge = (window as unknown as { go?: { desktopremote?: { Bridge?: Record<string, (...a: unknown[]) => Promise<unknown>> } } })
    .go?.desktopremote?.Bridge
  if (!bridge?.[method]) throw new Error(`${method} is not available in the Go bindings`)
  try {
    return await bridge[method](...args) as ReturnType<Methods[K]>
  } catch (e) {
    throw normalizeError(e)
  }
}
