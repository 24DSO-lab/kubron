// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// @vitest-environment happy-dom
import { afterEach, describe, expect, it, vi } from 'vitest'
import { mount, type VueWrapper } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import CredentialProvisioningPanel from './CredentialProvisioningPanel.vue'
import technicalIdentities from '../../i18n/locales/en/technicalIdentities.json'
import { setLocale } from '../../i18n'

const { callApp, notifySuccess } = vi.hoisted(() => ({
  callApp: vi.fn(),
  notifySuccess: vi.fn(),
}))
vi.mock('../../platform/api', () => ({ callApp }))
vi.mock('../../composables/useNotifications', () => ({ useNotifications: () => ({ notifySuccess }) }))
vi.mock('../../composables/useClusters', () => ({ useClusters: () => ({ clusters: { value: [{ id: 'cluster-a', displayName: 'Cluster A' }] } }) }))
vi.mock('./ChallengeDialog.vue', () => ({ default: { props: ['challenge', 'busy', 'error', 'attempt', 'remainingSec', 'expired'], template: '<div data-testid="challenge-dialog"></div>' } }))

const principal = { Kind: 'service', ID: 'source-1', OrgID: 'local', TeamID: '' }
const binding = { id: 'binding-1', clusterId: 'cluster-a', state: 'pending' as const, revision: 1 }
let wrapper: VueWrapper | undefined

function render() {
  wrapper = mount(CredentialProvisioningPanel, {
    props: { principal, bindings: [binding] },
    global: { plugins: [createI18n({ legacy: false, locale: 'en', messages: { en: { technicalIdentities } } })] },
  })
  return wrapper
}

afterEach(() => {
  callApp.mockResolvedValue(undefined)
  wrapper?.unmount()
  wrapper = undefined
  callApp.mockReset()
  callApp.mockResolvedValue(undefined)
  notifySuccess.mockReset()
})

describe('CredentialProvisioningPanel', () => {
  it('shows loading and prevents duplicate Begin calls while the request is pending', async () => {
    let resolve!: (value: unknown) => void
    callApp.mockReturnValueOnce(new Promise((done) => { resolve = done }))
    const view = render()
    const button = view.get('button')
    await button.trigger('click')
    expect(button.attributes('disabled')).toBeDefined()
    expect(button.text()).toContain('Starting…')
    await button.trigger('click')
    expect(callApp).toHaveBeenCalledTimes(1)
    resolve({ session: {}, challenge: { id: 'challenge-1', kind: 'device-code', expiresAt: new Date(Date.now() + 60_000).toISOString(), poll: false }, complete: false })
    await vi.waitFor(() => expect(view.find('[data-testid="challenge-dialog"]').exists()).toBe(true))
  })

  it('shows Begin errors in the panel and allows a successful retry', async () => {
    callApp.mockRejectedValueOnce(new Error('credential provider unavailable')).mockResolvedValueOnce({
      session: { sessionId: 's', eventId: 'e', principalId: 'source-1', principalRevision: 1, clusterId: 'cluster-a', bindingId: 'binding-1', bindingRevision: 1 },
      challenge: { id: 'challenge-1', kind: 'device-code', expiresAt: new Date(Date.now() + 60_000).toISOString(), poll: false },
      complete: false,
    })
    const view = render()
    await view.get('button').trigger('click')
    await vi.waitFor(() => expect(view.get('[role="alert"]').text()).toContain('credential provider unavailable'))
    expect(view.find('[data-testid="challenge-dialog"]').exists()).toBe(false)
    expect(view.get('button').attributes('disabled')).toBeUndefined()
    await view.get('button').trigger('click')
    await vi.waitFor(() => expect(view.find('[data-testid="challenge-dialog"]').exists()).toBe(true))
    expect(callApp).toHaveBeenCalledTimes(2)
  })

  it('shows the specific backend reason for unsupported static Source credentials', async () => {
    await setLocale('en', { persist: false })
    callApp.mockRejectedValueOnce(new Error('static kubeconfig authentication (bearer tokens, username/password and client certificates) cannot be provisioned as Source credentials; supported methods are OIDC, AWS EKS, Google GKE, Azure AKS and supported Kubernetes exec plugins (non-interactive and without client-certificate output)'))
    const view = render()
    await view.get('button').trigger('click')
    await vi.waitFor(() => expect(view.get('[role="alert"]').text()).toContain('static kubeconfig authentication'))
    expect(view.get('[role="alert"]').text()).toContain('client certificates')
    expect(view.get('[role="alert"]').text()).toContain('OIDC')
    expect(view.get('[role="alert"]').text()).toContain('exec plugins')
  })
})
