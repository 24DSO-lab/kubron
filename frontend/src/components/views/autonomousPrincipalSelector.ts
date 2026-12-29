// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// The Plan service accepts an opaque selector, never a raw principal ID.
// This wire encoding is shared with plan.validTechnicalPrincipalSelector.
export function encodeTechnicalPrincipalSelector(id: string): string {
  if (!/^[A-Za-z0-9][A-Za-z0-9._:@+=-]{0,127}$/.test(id)) {
    throw new Error('invalid technical principal ID')
  }
  const bytes = new TextEncoder().encode('service\u0000' + id)
  const binary = Array.from(bytes, value => String.fromCharCode(value)).join('')
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}
