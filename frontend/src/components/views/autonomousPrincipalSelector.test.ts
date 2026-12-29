// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import { encodeTechnicalPrincipalSelector } from './autonomousPrincipalSelector'

describe('encodeTechnicalPrincipalSelector', () => {
  it('encodes an exact ServicePrincipal selector as unpadded base64url', () => {
    const encoded = encodeTechnicalPrincipalSelector('processor.web-01')
    const decoded = atob(encoded.replace(/-/g, '+').replace(/_/g, '/'))
    expect(decoded).toBe('service\u0000processor.web-01')
    expect(encoded).not.toContain('=')
    expect(encoded).toMatch(/^[A-Za-z0-9_-]+$/)
  })

  it('rejects empty or malformed principal IDs before sending an RPC', () => {
    expect(() => encodeTechnicalPrincipalSelector('')).toThrow('invalid technical principal ID')
    expect(() => encodeTechnicalPrincipalSelector('../other')).toThrow('invalid technical principal ID')
  })
})
