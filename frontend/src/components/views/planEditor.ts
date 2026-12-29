// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { encodeTechnicalPrincipalSelector } from './autonomousPrincipalSelector'

export type PlanEditorErrorCode = 'required-fields' | 'action-count' | 'action-order' | 'invalid-json' | 'not-object' | 'invalid-principal'

export class PlanEditorError extends Error {
  constructor(readonly code: PlanEditorErrorCode, readonly actionID = '') {
    super(code)
    this.name = 'PlanEditorError'
  }
}

export interface PlanCatalogRef { id: string; version: number }
export interface PlanCatalogSchema {
  version: number; type: string; properties?: Record<string, PlanCatalogSchema>; required?: string[];
  items?: PlanCatalogSchema; enum?: string[]; default?: unknown; hasDefault?: boolean; minimum?: number;
}
export interface PlanCatalogOperation { id: string; version: number; actions: PlanCatalogRef[] }
export interface PlanActionInput { action: PlanCatalogRef; inputJSON: string }

export function schemaInputTemplate(schema: PlanCatalogSchema): unknown {
  if (schema.hasDefault) return schema.default
  if (schema.enum?.length) return schema.enum[0]
  switch (schema.type) {
    case 'object': {
      const result: Record<string, unknown> = {}
      const required = new Set(schema.required ?? [])
      for (const [key, child] of Object.entries(schema.properties ?? {})) {
        if (required.has(key) || child.hasDefault) result[key] = schemaInputTemplate(child)
      }
      return result
    }
    case 'array': return []
    case 'string': return ''
    case 'integer':
    case 'number': return schema.minimum ?? 0
    case 'boolean': return false
    default: return null
  }
}

export function buildPlanDraftPayload(input: {
  snapshotID: string; principalID: string; operation: PlanCatalogOperation; actions: PlanActionInput[]
}) {
  const snapshotID = input.snapshotID.trim(), principalID = input.principalID.trim()
  if (!snapshotID || !principalID) throw new PlanEditorError('required-fields')
  if (input.actions.length !== input.operation.actions.length) throw new PlanEditorError('action-count')
  const actions = input.actions.map((entry, index) => {
    const expected = input.operation.actions[index]
    if (entry.action.id !== expected.id || entry.action.version !== expected.version) throw new PlanEditorError('action-order', entry.action.id)
    let parsed: unknown
    try { parsed = JSON.parse(entry.inputJSON) } catch { throw new PlanEditorError('invalid-json', entry.action.id) }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new PlanEditorError('not-object', entry.action.id)
    return { action: { id: entry.action.id, version: entry.action.version }, canonical_inputs: Array.from(new TextEncoder().encode(JSON.stringify(parsed))) }
  })
  let principalRef: string
  try { principalRef = encodeTechnicalPrincipalSelector(principalID) } catch { throw new PlanEditorError('invalid-principal') }
  return {
    target: { snapshot_ref: snapshotID, snapshot_digest: '' },
    operation: { operation: { id: input.operation.id, version: input.operation.version }, actions },
    identities: [{ principal_ref: principalRef, cluster_id: '' }],
  }
}
