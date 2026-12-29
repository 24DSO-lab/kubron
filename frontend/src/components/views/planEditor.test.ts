// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import { buildPlanDraftPayload, PlanEditorError, schemaInputTemplate, type PlanCatalogOperation } from './planEditor'

describe('schemaInputTemplate', () => {
  it('creates required editable values and applies catalog defaults', () => {
    expect(schemaInputTemplate({
      version: 1, type: 'object', required: ['name', 'replicas', 'enabled'],
      properties: {
        name: { version: 1, type: 'string' }, replicas: { version: 1, type: 'integer', minimum: 1 },
        enabled: { version: 1, type: 'boolean' }, namespace: { version: 1, type: 'string', hasDefault: true, default: 'default' },
        optional: { version: 1, type: 'string' },
      },
    })).toEqual({ name: '', replicas: 1, enabled: false, namespace: 'default' })
  })
  it('uses the first enum member as a valid starting value', () => {
    expect(schemaInputTemplate({ version: 1, type: 'string', enum: ['Pod', 'Deployment'] })).toBe('Pod')
  })
})

describe('buildPlanDraftPayload', () => {
  const operation: PlanCatalogOperation = { id: 'workload.inspect', version: 1, actions: [{ id: 'incident.inspect', version: 1 }] }
  it('uses exact catalog refs, opaque identity selector and UTF-8 bytes', () => {
    const payload = buildPlanDraftPayload({
      snapshotID: 'snapshot-01', principalID: 'processor.web-01', operation,
      actions: [{ action: operation.actions[0], inputJSON: '{"name":"проверка"}' }],
    })
    expect(payload.target).toEqual({ snapshot_ref: 'snapshot-01', snapshot_digest: '' })
    expect(payload.operation.operation).toEqual({ id: 'workload.inspect', version: 1 })
    expect(payload.operation.actions[0].action).toEqual({ id: 'incident.inspect', version: 1 })
    expect(new TextDecoder().decode(new Uint8Array(payload.operation.actions[0].canonical_inputs))).toBe('{"name":"проверка"}')
    expect(payload.identities[0].principal_ref).toMatch(/^[A-Za-z0-9_-]+$/)
  })
  it('rejects missing Action inputs and malformed JSON before RPC', () => {
    expect(() => buildPlanDraftPayload({ snapshotID: 's', principalID: 'p', operation, actions: [] })).toThrow()
    expect(() => buildPlanDraftPayload({ snapshotID: 's', principalID: 'p', operation, actions: [{ action: operation.actions[0], inputJSON: '{' }] })).toThrow(new PlanEditorError('invalid-json', 'incident.inspect'))
  })
})
