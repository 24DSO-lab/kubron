// @vitest-environment happy-dom
// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'

const { callServer } = vi.hoisted(() => ({ callServer: vi.fn() }))
vi.mock('../../platform/remoteServer', () => ({ callServer }))
vi.mock('./ResultNotice.vue', () => ({ default: { template: '<div />' } }))

import RunsPanel from './RunsPanel.vue'

const run = (runId: string) => ({
  owner: { kind: 'team', organizationId: 'org-1', teamId: 'team-a' },
  runId, planId: 'plan', state: 'succeeded', version: 1, createdAt: '', updatedAt: '',
  expiresAt: '', succeeded: 1, failed: 0, blocked: 0, unknown: 0,
})
const step = (stepId: string, runId: string) => ({
  stepId, runId, ordinal: 1, actionId: stepId, actionVersion: 1, state: 'succeeded',
  version: 1, attempt: 1, createdAt: '', updatedAt: '', dispatchCommitted: true,
})
const list = (items: ReturnType<typeof run>[], nextCursor = '') => ({ result: 'ok', items, nextCursor })

let wrapper: VueWrapper | undefined
const settle = async () => { await flushPromises() }
const button = (key: string) => wrapper!.findAll('button').find(candidate => candidate.text() === key)!

describe('RunsPanel pagination', () => {
  beforeEach(() => {
    callServer.mockReset()
    callServer.mockResolvedValue(list([run('run-1')], 'runs-page-2'))
    wrapper = mount(RunsPanel, { global: { plugins: [createI18n({ legacy: false, locale: 'en', messages: { en: {} } })], mocks: { $t: (key: string) => key } } })
  })
  afterEach(() => { wrapper?.unmount() })

  it('loads the first page initially and replaces it on refresh', async () => {
    await settle()
    expect(callServer).toHaveBeenNthCalledWith(1, 'ListRuns', 50, '', '')
    expect(wrapper!.text()).toContain('run-1')
    expect(wrapper!.text()).toContain('remoteServer.configuration.ownerKind.team')

    callServer.mockResolvedValueOnce(list([run('run-new')]))
    await button('remoteServer.read').trigger('click')
    await settle()
    expect(wrapper!.text()).toContain('run-new')
    expect(wrapper!.text()).not.toContain('run-1')
  })

  it('appends a next page once and retains the cursor and loaded items after failure', async () => {
    await settle()
    callServer.mockResolvedValueOnce(list([run('run-2')], 'runs-page-3'))
    await button('remoteServer.runs.moreRuns').trigger('click')
    await settle()
    expect(callServer).toHaveBeenNthCalledWith(2, 'ListRuns', 50, 'runs-page-2', '')
    expect(wrapper!.text()).toContain('run-1')
    expect(wrapper!.text()).toContain('run-2')

    callServer.mockRejectedValueOnce(new Error('temporary failure'))
    await button('remoteServer.runs.moreRuns').trigger('click')
    await settle()
    expect(wrapper!.text()).toContain('run-1')
    expect(wrapper!.text()).toContain('run-2')

    callServer.mockResolvedValueOnce(list([run('run-3')]))
    await button('remoteServer.runs.moreRuns').trigger('click')
    await settle()
    expect(callServer).toHaveBeenLastCalledWith('ListRuns', 50, 'runs-page-3', '')
    expect(wrapper!.text()).toContain('run-3')
  })

  it('ignores a repeated next-page click while the request is pending', async () => {
    await settle()
    let finish!: (value: ReturnType<typeof list>) => void
    callServer.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const more = button('remoteServer.runs.moreRuns')
    await more.trigger('click')
    await more.trigger('click')
    expect(callServer).toHaveBeenCalledTimes(2)
    finish(list([run('run-2')]))
    await settle()
    expect(wrapper!.findAll('ul.rows')[0].findAll('li')).toHaveLength(2)
  })

  it('clears selected Steps and their cursor when the Run changes', async () => {
    await settle()
    callServer.mockResolvedValueOnce(list([run('run-1'), run('run-2')], 'runs-page-2'))
    await button('remoteServer.read').trigger('click')
    await settle()
    callServer.mockResolvedValueOnce({ result: 'ok', items: [step('step-1', 'run-1')], nextCursor: 'steps-page-2' })
    await wrapper!.findAll('button').find(candidate => candidate.text() === 'remoteServer.runs.viewSteps')!.trigger('click')
    await settle()
    expect(wrapper!.text()).toContain('step-1')

    callServer.mockResolvedValueOnce({ result: 'ok', items: [step('step-extra', 'run-1')], nextCursor: '' })
    await button('remoteServer.runs.moreSteps').trigger('click')
    await settle()
    expect(callServer).toHaveBeenLastCalledWith('ListRunSteps', 'run-1', 100, 'steps-page-2')

    callServer.mockResolvedValueOnce({ result: 'ok', items: [step('step-2', 'run-2')], nextCursor: '' })
    await wrapper!.findAll('button').filter(candidate => candidate.text() === 'remoteServer.runs.viewSteps')[1].trigger('click')
    await settle()
    expect(callServer).toHaveBeenLastCalledWith('ListRunSteps', 'run-2', 100, '')
    expect(wrapper!.text()).not.toContain('step-1')
    expect(wrapper!.text()).not.toContain('step-extra')
    expect(wrapper!.text()).toContain('step-2')
  })
})
