// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it, vi } from 'vitest'

// registry тянет все определения, включая секции с monaco-editor, который
// не резолвится в node-окружении тестов. Мокаем — на уровне модуля он не вызывается.
vi.mock('monaco-editor', () => ({ editor: {} }))
vi.mock('monaco-editor/editor/editor.api', () => ({ editor: {}, KeyMod: {}, KeyCode: {} }))
vi.mock('monaco-editor/editor/editor.worker?worker', () => ({ default: class {} }))

import { afterEach } from 'vitest'
import { getResourceById, getResourceByView, resolveView, resources, screenProps, screens } from './registry'
import { clearDynamicResources, registerDynamicResource } from './dynamicRegistry'
import { defineResource } from './types'

describe('registry: уникальность идентификаторов', () => {
  it('id всех ресурсов уникальны (дубликат молча перекрывает определение в byId)', () => {
    const ids = resources.map(r => r.id)
    const dupes = ids.filter((v, i) => ids.indexOf(v) !== i)
    expect(new Set(ids).size, `дубликаты id: ${[...new Set(dupes)].join(', ')}`).toBe(ids.length)
  })

  it('view всех ресурсов уникальны (дубликат молча перекрывает определение в byView)', () => {
    const views = resources.map(r => r.view)
    const dupes = views.filter((v, i) => views.indexOf(v) !== i)
    expect(new Set(views).size, `дубликаты view: ${[...new Set(dupes)].join(', ')}`).toBe(views.length)
  })
})

describe('registry: резолвция application', () => {
  // Регрессия: Lens-«Applications» (059e8b3) с id 'application' перекрыл Argo CD Application
  // в byId и спрятал вкладку Graph (b83c122) при открытии детали.
  it("id 'application' резолвится в Argo CD Application с вкладкой Graph", () => {
    const def = getResourceById('application')
    expect(def?.view).toBe('argo-applications')
    expect(def?.kind).toBe('Application')
    expect(def?.tabs?.some(t => t.id === 'argoGraph')).toBe(true)
  })

  it('Lens-«Applications» доступен по своему id и view', () => {
    expect(getResourceById('app-instance')?.kind).toBe('ApplicationInstance')
    expect(getResourceByView('applications')?.id).toBe('app-instance')
  })
})

describe('registry: раздел Argo CD и отбор по namespace', () => {
  // Объекты Argo CD живут в namespace контроллера: глобальный отбор по namespace
  // делал списки раздела пустыми, поэтому они отбору не подчиняются (см. store.ts).
  // Новый ресурс, добавленный в группы argocd/argocd-settings, тоже попадёт под проверку.
  it('все списки раздела Argo CD игнорируют отбор по namespace', () => {
    const argoDefs = resources.filter(r => r.nav?.group === 'argocd' || r.nav?.group === 'argocd-settings')
    expect(argoDefs.map(r => r.view)).toEqual([
      'argo-applications',
      'argo-applicationsets',
      'argo-projects',
      'argo-repositories',
      'argo-clusters',
    ])
    for (const def of argoDefs) {
      expect(def.ignoreNamespaceFilter, def.view).toBe(true)
      // namespace остаётся: колонка в списке, шапка деталей, ссылки в графе и ресурсах
      expect(def.namespaced, def.view).toBe(true)
    }
  })
})

// view, которые до миграции были в composables/useViewRegistry.ts (viewRegistry): потерять экран при переносе нельзя
const LEGACY_SCREEN_VIEWS = [
  'overview', 'argo-dashboard', 'flux-dashboard', 'readiness', 'helm-repos', 'helm-catalog',
  'helm-ops', 'baseline', 'settings', 'users', 'teams', 'incidents', 'server', 'audit', 'technical-identities', 'autonomous',
]

describe('registry: экраны', () => {
  it('все экраны старого viewRegistry зарегистрированы', () => {
    for (const view of LEGACY_SCREEN_VIEWS) {
      expect(resolveView(view)?.kind, view).toBe('screen')
    }
    expect(screens.map(s => s.view).sort()).toEqual([...LEGACY_SCREEN_VIEWS].sort())
  })

  it('у каждого экрана есть компонент', () => {
    for (const s of screens) expect(s.component, s.view).toBeTruthy()
  })

  it('view экранов уникальны и не пересекаются с view ресурсов', () => {
    const views = screens.map(s => s.view)
    expect(new Set(views).size).toBe(views.length)
    for (const v of views) expect(getResourceByView(v), v).toBeUndefined()
  })

  it('имя кластера получают ровно те экраны, что получали его раньше', () => {
    expect(screens.filter(s => s.clusterScoped).map(s => s.view).sort())
      .toEqual(['argo-dashboard', 'flux-dashboard', 'overview', 'settings'])
  })

  it('событие navigate слушают ровно дашборды (overview, Argo CD, Flux)', () => {
    expect(screens.filter(s => s.navigates).map(s => s.view).sort())
      .toEqual(['argo-dashboard', 'autonomous', 'flux-dashboard', 'overview'])
  })
})

describe('registry: resolveView', () => {
  afterEach(() => clearDynamicResources())

  it('ресурс каркаса возвращает его определение', () => {
    const r = resolveView('pods')
    expect(r?.kind).toBe('resource')
    if (r?.kind === 'resource') expect(r.def.id).toBe('pod')
  })

  it('экран возвращает определение экрана', () => {
    const r = resolveView('settings')
    expect(r?.kind).toBe('screen')
    if (r?.kind === 'screen') expect(r.screen.view).toBe('settings')
  })

  it('неизвестный и пустой view не резолвятся', () => {
    expect(resolveView('no-such-view')).toBeNull()
    expect(resolveView('')).toBeNull()
  })

  it('id ресурса не является view: резолвится только по view', () => {
    // id 'pod' — тип ресурса, view — 'pods'
    expect(resolveView('pod')).toBeNull()
  })

  it('ресурс, созданный на лету, резолвится, а после сброса кластера — нет', () => {
    const def = defineResource<{ name: string }>({
      id: 'widget.example.com', kind: 'Widget', view: 'cr-widget.example.com', title: 'Widgets',
      namespaced: true, columns: [], api: { list: async () => [] },
    })
    registerDynamicResource(def)
    const r = resolveView('cr-widget.example.com')
    expect(r?.kind === 'resource' && r.def).toBe(def)
    clearDynamicResources()
    expect(resolveView('cr-widget.example.com')).toBeNull()
  })

  it('каждый пункт бокового меню (ресурсы и экраны групп) резолвится', () => {
    for (const r of resources.filter(x => x.nav)) expect(resolveView(r.view)?.kind, r.view).toBe('resource')
    for (const s of screens.filter(x => x.nav)) expect(resolveView(s.view)?.kind, s.view).toBe('screen')
  })
})

describe('registry: screenProps', () => {
  it('clusterScoped-экран получает clusterName, остальные — пустые props', () => {
    const overview = screens.find(s => s.view === 'overview')!
    const users = screens.find(s => s.view === 'users')!
    expect(screenProps(overview, 'prod-1')).toEqual({ clusterName: 'prod-1' })
    expect(screenProps(users, 'prod-1')).toEqual({})
  })
})
