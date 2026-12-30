// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it, vi } from 'vitest'

vi.mock('monaco-editor', () => ({ editor: {} }))
vi.mock('monaco-editor/editor/editor.api', () => ({ editor: {}, KeyMod: {}, KeyCode: {} }))
vi.mock('monaco-editor/editor/editor.worker?worker', () => ({ default: class {} }))

import { buildNav, type NavEntry, type NavGroup } from './navigation'
import { resolveView, screens } from './registry'

function flatten(entries: NavEntry[]): { view: string; label: string }[] {
  const out: { view: string; label: string }[] = []
  const walk = (group: NavGroup) => {
    out.push(...group.items)
    group.children.forEach(walk)
  }
  for (const e of entries) {
    if (e.type === 'item') out.push({ view: e.view, label: e.label })
    else walk(e)
  }
  return out
}

function group(entries: NavEntry[], id: string): NavGroup {
  const found = entries.find((e): e is NavGroup => e.type === 'group' && e.id === id)
  if (!found) throw new Error(`группа ${id} не найдена`)
  return found
}

describe('navigation: пункты меню и реестр', () => {
  it('каждый пункт меню резолвится через реестр', () => {
    for (const item of flatten(buildNav())) {
      expect(resolveView(item.view), item.view).not.toBeNull()
    }
  })

  it('пункты меню уникальны', () => {
    const views = flatten(buildNav()).map(i => i.view)
    expect(new Set(views).size).toBe(views.length)
  })

  it('все экраны с nav попали в меню', () => {
    const inMenu = new Set(flatten(buildNav()).map(i => i.view))
    for (const s of screens.filter(x => x.nav)) expect(inMenu.has(s.view), s.view).toBe(true)
  })

  // Порядок пунктов — часть интерфейса: экраны стоят в группе перед пунктами ресурсов
  it('экраны стоят в группах перед ресурсами в порядке реестра', () => {
    const nav = buildNav()
    expect(group(nav, 'audit-compliance').items.map(i => i.view)).toEqual(['readiness', 'baseline'])
    expect(group(nav, 'helm').items.map(i => i.view).slice(0, 3)).toEqual(['helm-repos', 'helm-catalog', 'helm-ops'])
    expect(group(nav, 'argocd').items[0]?.view).toBe('argo-dashboard')
    expect(group(nav, 'flux').items[0]?.view).toBe('flux-dashboard')
  })

  // Постоянные пункты Sidebar берутся из реестра: порядок и условия показа — часть интерфейса
  it('постоянные пункты бокового меню: порядок и условия показа', () => {
    const at = (slot: 'top' | 'bottom') => screens.filter(s => s.sidebar?.slot === slot)
    expect(at('top').map(s => s.view)).toEqual(['overview'])
    expect(at('bottom').map(s => [s.view, s.sidebar?.requires ?? null])).toEqual([
      ['autonomous', null],
      ['settings', null],
      ['teams', 'teams'],
      ['incidents', null],
      ['server', null],
      ['users', 'users.manage'],
      ['technical-identities', 'identity.admin'],
      ['audit', 'audit.read'],
    ])
    expect(screens.find(s => s.view === 'incidents')?.sidebar?.testid).toBe('nav-incidents')
    for (const s of screens.filter(x => x.sidebar)) expect(resolveView(s.view)?.kind, s.view).toBe('screen')
  })
})
