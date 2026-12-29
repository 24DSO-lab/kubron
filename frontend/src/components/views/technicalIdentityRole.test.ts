// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import { isDesktopProcessorIdentity, isDesktopSourceIdentity, technicalIdentityRole } from './technicalIdentityRole'
const processorIDs = new Set(['processor-1'])
const identity = (overrides: Partial<{ id: string; kind: 'service' | 'team'; orgId: string; teamId?: string }> = {}) => ({
  id: 'source-1', kind: 'service' as const, orgId: 'local', ...overrides,
})
describe('technical identity role', () => {
  it('recognizes the reserved Processor by authoritative provisioning ID', () => {
    const processor = identity({ id: 'processor-1' })
    expect(isDesktopProcessorIdentity(processor, processorIDs)).toBe(true)
    expect(isDesktopSourceIdentity(processor, processorIDs)).toBe(false)
    expect(technicalIdentityRole(processor, processorIDs)).toBe('processor')
  })
  it('recognizes only local organization service principals as Source-capable', () => {
    expect(isDesktopSourceIdentity(identity(), processorIDs)).toBe(true)
    expect(isDesktopSourceIdentity(identity({ orgId: 'other' }), processorIDs)).toBe(false)
    expect(isDesktopSourceIdentity(identity({ teamId: 'team-1' }), processorIDs)).toBe(false)
    expect(isDesktopSourceIdentity(identity({ kind: 'team' }), processorIDs)).toBe(false)
  })
  it('keeps ordinary service and team principals distinct', () => {
    expect(technicalIdentityRole(identity({ orgId: 'other' }), processorIDs)).toBe('service')
    expect(technicalIdentityRole(identity({ kind: 'team' }), processorIDs)).toBe('team')
  })
})
