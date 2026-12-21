// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createSSRApp, defineComponent, h, type Component } from 'vue'
import { renderToString } from 'vue/server-renderer'

// Реестр тянет определения ресурсов с monaco-editor, который не резолвится в node-окружении тестов
vi.mock('monaco-editor', () => ({ editor: {} }))
vi.mock('monaco-editor/editor/editor.api', () => ({ editor: {}, KeyMod: {}, KeyCode: {} }))
vi.mock('monaco-editor/editor/editor.worker?worker', () => ({ default: class {} }))

const hoisted = vi.hoisted(() => ({
  /** Что вернёт resolveView для view (остальное — null) */
  views: new Map<string, unknown>(),
}))

vi.mock('./resource/ResourceList.vue', async () => {
  const vue = await import('vue')
  return {
    default: vue.defineComponent({
      name: 'ResourceListStub',
      props: { def: { type: Object, required: true } },
      setup(props) {
        const view = (props.def as { view: string }).view
        return () => vue.h('resource-list', { 'data-view': view })
      },
    }),
  }
})

// Выбор view подменяем управляемым; screenProps остаётся настоящим
vi.mock('../resources/registry', async importOriginal => {
  const actual = await importOriginal<typeof import('../resources/registry')>()
  return { ...actual, resolveView: (view: string) => hoisted.views.get(view) ?? null }
})

import ActiveView from './ActiveView.vue'
import type { ResolvedView } from '../resources/registry'
import type { ResourceDefinition, ScreenDefinition } from '../resources/types'

/*
 * В node-окружении SFC компилируются в SSR-режиме, а DOM-окружения (jsdom) в проекте нет,
 * поэтому проверяем результат выбора и привязки (что рисуется, какие props, проброс navigate)
 * через серверный рендер. Фактический mount/unmount, подписки и cleanup проверяет ActiveView.lifecycle.test.ts (DOM-окружение).
 */

function resourceView(view: string): ResolvedView {
  const def = { id: view, kind: view, view, title: view, namespaced: true, columns: [], api: { list: async () => [] } }
  return { kind: 'resource', def: def as ResourceDefinition }
}

/** Экран-заглушка: показывает полученный clusterName и по желанию сразу шлёт navigate('pods') */
function screenView(name: string, flags: Pick<ScreenDefinition, 'clusterScoped' | 'navigates'> = {}): ResolvedView {
  const component: Component = defineComponent({
    name,
    props: { clusterName: { type: String, default: undefined } },
    emits: ['navigate'],
    setup(props, { emit }) {
      emit('navigate', 'pods')
      return () => h('screen', { 'data-name': name, 'data-cluster': props.clusterName ?? 'none' })
    },
  })
  return { kind: 'screen', screen: { view: name, component, ...flags } }
}

async function render(view: string, clusterName: string) {
  const navigated: string[] = []
  const app = createSSRApp({
    render: () => h(ActiveView, { view, clusterName, onNavigate: (v: string) => navigated.push(v) }),
  })
  const html = await renderToString(app)
  return { html, navigated }
}

describe('ActiveView', () => {
  let warn: ReturnType<typeof vi.spyOn>

  beforeEach(() => {
    hoisted.views.clear()
    hoisted.views.set('pods', resourceView('pods'))
    hoisted.views.set('nodes', resourceView('nodes'))
    hoisted.views.set('overview', screenView('overview', { clusterScoped: true, navigates: true }))
    hoisted.views.set('users', screenView('users'))
    warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
  })

  afterEach(() => warn.mockRestore())

  it('ресурс рисуется списком ResourceList с его определением', async () => {
    const { html } = await render('pods', 'c1')
    expect(html).toContain('<resource-list data-view="pods"')
    expect(html).not.toContain('<screen')
  })

  it('разные ресурсы дают разные списки', async () => {
    expect((await render('nodes', 'c1')).html).toContain('data-view="nodes"')
  })

  it('экран с clusterScoped получает clusterName', async () => {
    const { html } = await render('overview', 'prod')
    expect(html).toContain('data-name="overview"')
    expect(html).toContain('data-cluster="prod"')
    expect(html).not.toContain('<resource-list')
  })

  it('экран без clusterScoped не получает clusterName', async () => {
    expect((await render('users', 'prod')).html).toContain('data-cluster="none"')
  })

  it('раздел управления без кластера: экран рисуется с пустым clusterName', async () => {
    const { html } = await render('users', '')
    expect(html).toContain('data-name="users"')
    expect(html).toContain('data-cluster="none"')
  })

  it('navigate экрана с navigates пробрасывается наверх', async () => {
    expect((await render('overview', 'c1')).navigated).toEqual(['pods'])
  })

  it('navigate экрана без navigates наверх не уходит', async () => {
    expect((await render('users', 'c1')).navigated).toEqual([])
  })

  it('неизвестный view ничего не рисует и предупреждает в dev', async () => {
    const { html, navigated } = await render('ghost', 'c1')
    expect(html).not.toContain('<resource-list')
    expect(html).not.toContain('<screen')
    expect(navigated).toEqual([])
    expect(warn).toHaveBeenCalledTimes(1)
  })

  it('известный view не вызывает предупреждения', async () => {
    await render('pods', 'c1')
    expect(warn).not.toHaveBeenCalled()
  })
})
