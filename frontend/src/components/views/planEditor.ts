// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { encodeTechnicalPrincipalSelector } from './autonomousPrincipalSelector'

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
  if (!snapshotID || !principalID) throw new Error('target snapshot and source principal are required')
  if (input.actions.length !== input.operation.actions.length) throw new Error('every Operation Action must be configured')
  const actions = input.actions.map((entry, index) => {
    const expected = input.operation.actions[index]
    if (entry.action.id !== expected.id || entry.action.version !== expected.version) throw new Error('Action inputs must follow the trusted Operation order')
    let parsed: unknown
    try { parsed = JSON.parse(entry.inputJSON) } catch { throw new Error('Action input must be valid JSON') }
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) throw new Error('Action input must be a JSON object')
    return { action: { id: entry.action.id, version: entry.action.version }, canonical_inputs: Array.from(new TextEncoder().encode(JSON.stringify(parsed))) }
  })
  return {
    target: { snapshot_ref: snapshotID, snapshot_digest: '' },
    operation: { operation: { id: input.operation.id, version: input.operation.version }, actions },
    identities: [{ principal_ref: encodeTechnicalPrincipalSelector(principalID), cluster_id: '' }],
  }
}
