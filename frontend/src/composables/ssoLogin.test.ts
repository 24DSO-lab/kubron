// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import { ssoErrorMessageKey } from './ssoLogin'

describe('ssoErrorMessageKey', () => {
  it('maps every public server code to a localized message key', () => {
    expect(ssoErrorMessageKey('denied')).toBe('auth.login.ssoErrors.denied')
    expect(ssoErrorMessageKey('expired')).toBe('auth.login.ssoErrors.expired')
    expect(ssoErrorMessageKey('not_provisioned')).toBe('auth.login.ssoErrors.notProvisioned')
    expect(ssoErrorMessageKey('disabled')).toBe('auth.login.ssoErrors.disabled')
    expect(ssoErrorMessageKey('unavailable')).toBe('auth.login.ssoErrors.unavailable')
  })

  it('does not expose unknown or empty values', () => {
    expect(ssoErrorMessageKey('')).toBe('')
    expect(ssoErrorMessageKey(null)).toBe('')
    expect(ssoErrorMessageKey('https://attacker.example')).toBe('')
    expect(ssoErrorMessageKey('__proto__')).toBe('')
  })
})
