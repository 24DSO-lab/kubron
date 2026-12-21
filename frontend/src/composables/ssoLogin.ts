// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

/** Only known server error codes are mapped to user-facing translations. */
const SSO_ERROR_KEYS: Record<string, string> = {
  denied: 'auth.login.ssoErrors.denied',
  expired: 'auth.login.ssoErrors.expired',
  not_provisioned: 'auth.login.ssoErrors.notProvisioned',
  disabled: 'auth.login.ssoErrors.disabled',
  unavailable: 'auth.login.ssoErrors.unavailable',
}

export function ssoErrorMessageKey(code: string | null): string {
  return code && Object.prototype.hasOwnProperty.call(SSO_ERROR_KEYS, code)
    ? SSO_ERROR_KEYS[code]
    : ''
}
