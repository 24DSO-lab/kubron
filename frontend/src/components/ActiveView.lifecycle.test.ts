// @vitest-environment happy-dom
// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { defineComponent, h, nextTick, onMounted, onUnmounted, type Component } from 'vue'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'

// Реестр тянет определения ресурсов с monaco-editor, который не резолвится в тестовом окружении
vi.mock('monaco-editor', () => ({ editor: {} }))
vi.mock('monaco-editor/editor/editor.api', () => ({ editor: {}, KeyMod: {}, KeyCode: {} }))
vi.mock('monaco-editor/editor/editor.worker?worker', () => ({ default: class {} }))

const hoisted = vi.hoisted(() => ({
  /** Что вернёт resolveView для view (остальное — null) */
  views: new Map<string, unknown>(),
}))

// Вместо таблицы — заглушка, которая использует НАСТОЯЩИЙ useResourceList: таймер автообновления,
// watch по namespace и activeDef проверяются как есть, без копии их логики в тесте.
vi.mock('./resource/ResourceList.vue', async () => {
  const vue = await import('vue')
  const store = await import('../resources/store')
  return {
    default: vue.defineComponent({
      name: 'ResourceListProbe',
      props: { def: { type: Object, required: true } },
      setup(props) {
        const { items } = store.useResourceList(() => props.def as never)
        return () => vue.h('resource-list', { 'data-view': (props.def as { view: string }).view },
          items.value.map(it => vue.h('i', { 'data-item': (it as { name: string }).name })))
      },
    }),
  }
})

// Выбор view подменяем управляемым; остальной реестр остаётся настоящим
vi.mock('../resources/registry', async importOriginal => {
  const actual = await importOriginal<typeof import('../resources/registry')>()
  return { ...actual, resolveView: (view: string) => hoisted.views.get(view) ?? null }
})

import ActiveView from './ActiveView.vue'
import type { ResolvedView } from '../resources/registry'
import type { ResourceDefinition, ScreenDefinition } from '../resources/types'
import { clearResourceStore } from '../resources/store'
import { useK8s } from '../composables/useK8s'

/*
 * Жизненный цикл ActiveView проверяется на настоящем mount/unmount (Vue Test Utils + happy-dom). Файл отдельный от
 * ActiveView.test.ts только из-за окружения: тот работает в node через серверный рендер (без DOM, SFC компилируются
 * для SSR), а mount требует DOM и клиентской компиляции. Выбор компонента по view по-прежнему делает реестр
 * (resolveView), ActiveView только отображает.
 *
 * Что считается утечкой:
 *  - подписка шины и window-listener экрана, который уже размонтирован;
 *  - interval автообновления списка, который уже размонтирован;
 *  - watch списка, который срабатывает после размонтирования (лишний вызов api.list);
 *  - обработчик, замкнувший кластер, из которого уже ушли.
 */

// ─── Инструментарий ───────────────────────────────────────────────────────────

/** Журнал событий жизненного цикла: «mounted:имя:кластер», «unmounted:имя», «handled:имя:кластер» */
let log: string[] = []

/** Шина событий вроде EventsOn: подписка живёт от onMounted до onUnmounted экрана */
interface Sub { owner: string; cluster: string }
const subs = new Set<Sub>()
function subscribe(owner: string, cluster: string): () => void {
  const s: Sub = { owner, cluster }
  subs.add(s)
  return () => { subs.delete(s) }
}
/** Доставка события всем текущим подписчикам: каждый, кто жив, пишет в журнал, кого он обслуживает */
function emit() { for (const s of [...subs]) log.push(`handled:${s.owner}:${s.cluster}`) }
const owners = () => [...subs].map(s => `${s.owner}@${s.cluster}`).sort()

/** Экран-пробник: подписка на шину и window в onMounted, освобождение в onUnmounted */
function screenView(name: string, flags: Pick<ScreenDefinition, 'clusterScoped' | 'navigates'> = {}): ResolvedView {
  const component: Component = defineComponent({
    name,
    props: { clusterName: { type: String, default: undefined } },
    emits: ['navigate'],
    setup(props) {
      const onWindow = () => {}
      let off = () => {}
      onMounted(() => {
        const cluster = props.clusterName ?? '-'
        log.push(`mounted:${name}:${cluster}`)
        off = subscribe(name, cluster)
        window.addEventListener('kubron-test', onWindow)
      })
      onUnmounted(() => {
        log.push(`unmounted:${name}`)
        off()
        window.removeEventListener('kubron-test', onWindow)
      })
      return () => h('screen', { 'data-name': name, 'data-cluster': props.clusterName ?? 'none' })
    },
  })
  return { kind: 'screen', screen: { view: name, component, ...flags } }
}

/** Данные сервера: имя элемента зависит от активного кластера и view */
let serverCluster = 'c1'

function resourceView(view: string, list?: ResourceDefinition['api']['list'], autoRefresh = true) {
  const api = { list: vi.fn(list ?? (async () => [{ name: `${view}@${serverCluster}` }])) }
  const def = { id: view, kind: view, view, title: view, namespaced: true, columns: [], api, autoRefresh } as unknown as ResourceDefinition
  return { resolved: { kind: 'resource', def } as ResolvedView, list: api.list }
}

let wrapper: VueWrapper | null = null

function open(view: string, clusterName: string) {
  wrapper = mount(ActiveView, { props: { view, clusterName } })
  return wrapper
}
const w = () => wrapper!
const settle = async () => { await flushPromises(); await nextTick() }

async function goTo(view: string) {
  await w().setProps({ view })
  await settle()
}

/** Смена кластера как в App.vue: watch(activeClusterId) чистит кэш списков, затем приходит новый clusterName */
async function switchCluster(clusterName: string) {
  clearResourceStore()
  serverCluster = clusterName
  await w().setProps({ clusterName })
  await settle()
}

const k8s = useK8s()
const html = () => w().html()

/** Сальдо window-listener'ов экранов-пробников: добавлено минус снято */
let net = 0
const listenerNet = () => net

describe('ActiveView: жизненный цикл', () => {
  let addSpy: ReturnType<typeof vi.spyOn>
  let removeSpy: ReturnType<typeof vi.spyOn>
  let pods: ReturnType<typeof resourceView>
  let nodes: ReturnType<typeof resourceView>

  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] }) // таймеры считаем, остальное (Promise, setImmediate) живое
    log = []
    subs.clear()
    serverCluster = 'c1'
    clearResourceStore()
    k8s.selectNamespaces([])

    pods = resourceView('pods')
    nodes = resourceView('nodes')
    hoisted.views.clear()
    hoisted.views.set('pods', pods.resolved)
    hoisted.views.set('nodes', nodes.resolved)
    hoisted.views.set('overview', screenView('overview', { clusterScoped: true, navigates: true }))
    hoisted.views.set('settings', screenView('settings', { clusterScoped: true }))
    hoisted.views.set('users', screenView('users'))
    hoisted.views.set('audit', screenView('audit'))

    net = 0
    addSpy = vi.spyOn(window, 'addEventListener').mockImplementation(((...a: unknown[]) => {
      if (a[0] === 'kubron-test') net++
    }) as never)
    removeSpy = vi.spyOn(window, 'removeEventListener').mockImplementation(((...a: unknown[]) => {
      if (a[0] === 'kubron-test') net--
    }) as never)
  })

  afterEach(() => {
    wrapper?.unmount()
    wrapper = null
    addSpy.mockRestore()
    removeSpy.mockRestore()
    vi.clearAllTimers()
    vi.useRealTimers()
    k8s.selectNamespaces([])
    clearResourceStore()
  })

  // ─── Экраны ────────────────────────────────────────────────────────────────

  describe('экраны', () => {
    it('первоначальный mount: экран создан один раз с нужными props и подпиской', async () => {
      open('overview', 'prod')
      await settle()

      expect(log).toEqual(['mounted:overview:prod'])
      expect(owners()).toEqual(['overview@prod'])
      expect(listenerNet()).toBe(1)
      expect(html()).toContain('data-name="overview"')
      expect(html()).toContain('data-cluster="prod"')
    })

    it('переход на другой view: предыдущий размонтируется до монтирования нового', async () => {
      open('overview', 'c1')
      await settle()
      log.length = 0

      await goTo('users')

      expect(log).toEqual(['unmounted:overview', 'mounted:users:-'])
      expect(owners()).toEqual(['users@-'])
      expect(listenerNet()).toBe(1)
      expect(html()).not.toContain('data-name="overview"')
    })

    it('повторное открытие view не дублирует подписки', async () => {
      open('overview', 'c1')
      await settle()
      await goTo('users')
      await goTo('overview')

      expect(log.filter(e => e.startsWith('mounted:overview'))).toHaveLength(2)
      expect(log.filter(e => e === 'unmounted:overview')).toHaveLength(1)
      expect(owners()).toEqual(['overview@c1'])
      expect(listenerNet()).toBe(1)
    })

    it('unmount ActiveView освобождает подписки и listeners открытого экрана', async () => {
      open('overview', 'c1')
      await settle()
      expect(owners()).toHaveLength(1)

      w().unmount()
      wrapper = null

      expect(log).toContain('unmounted:overview')
      expect(owners()).toEqual([])
      expect(listenerNet()).toBe(0)
    })

    it('повторное открытие ранее закрытого экрана создаёт новый экземпляр с актуальными props', async () => {
      open('settings', 'c1')
      await settle()
      await goTo('users')
      await w().setProps({ clusterName: 'c2' }) // пока закрыт, кластер сменился
      await settle()
      await goTo('settings')

      expect(log.filter(e => e.startsWith('mounted:settings'))).toEqual(['mounted:settings:c1', 'mounted:settings:c2'])
      expect(html()).toContain('data-cluster="c2"')
      expect(owners()).toEqual(['settings@c2'])
    })

    it('переходы между разными view обновляют props: clusterName получают только clusterScoped-экраны', async () => {
      open('overview', 'prod')
      await settle()
      expect(html()).toContain('data-cluster="prod"')

      await goTo('users')
      expect(html()).toContain('data-name="users"')
      expect(html()).toContain('data-cluster="none"')

      await goTo('settings')
      expect(html()).toContain('data-name="settings"')
      expect(html()).toContain('data-cluster="prod"')

      await goTo('pods')
      expect(html()).toContain('<resource-list data-view="pods"')
      expect(html()).not.toContain('<screen')
    })

    it('переход ресурс ↔ экран размонтирует предыдущий вид', async () => {
      open('pods', 'c1')
      await settle()
      expect(vi.getTimerCount()).toBe(1)

      await goTo('overview')
      expect(vi.getTimerCount()).toBe(0) // список закрыт: interval снят
      expect(html()).toContain('data-name="overview"')

      await goTo('nodes')
      expect(vi.getTimerCount()).toBe(1)
      expect(owners()).toEqual([]) // экран закрыт: подписки нет
    })

    it('смена кластера пересоздаёт clusterScoped-экран: старая подписка снята, новая с новым кластером', async () => {
      open('settings', 'c1')
      await settle()
      log.length = 0

      await switchCluster('c2')

      expect(log).toEqual(['unmounted:settings', 'mounted:settings:c2'])
      expect(owners()).toEqual(['settings@c2'])
      expect(listenerNet()).toBe(1)
      expect(html()).toContain('data-cluster="c2"')
    })

    it('смена кластера не пересоздаёт экран без clusterScoped', async () => {
      open('users', 'c1')
      await settle()
      log.length = 0

      await switchCluster('c2')

      expect(log).toEqual([])
      expect(owners()).toEqual(['users@-'])
    })

    it('обработчики прежнего кластера не живут после смены кластера', async () => {
      open('overview', 'c1')
      await settle()
      await switchCluster('c2')
      await switchCluster('c3')
      log.length = 0

      emit()

      expect(log).toEqual(['handled:overview:c3'])
    })

    it('неизвестный view ничего не рисует, размонтирует предыдущий и не ломает возврат', async () => {
      const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
      try {
        open('overview', 'c1')
        await settle()
        log.length = 0

        await goTo('ghost')
        expect(log).toEqual(['unmounted:overview'])
        expect(owners()).toEqual([])
        expect(listenerNet()).toBe(0)
        expect(html()).not.toContain('<screen')
        expect(html()).not.toContain('<resource-list')
        expect(warn).toHaveBeenCalledTimes(1)

        await switchCluster('c2') // смена кластера на пустом месте ничего не поднимает
        expect(owners()).toEqual([])

        await goTo('overview')
        expect(owners()).toEqual(['overview@c2'])
        expect(html()).toContain('data-cluster="c2"')
      } finally {
        warn.mockRestore()
      }
    })

    it('первый же неизвестный view: ничего не создано и ничего не течёт', async () => {
      const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
      try {
        open('ghost', 'c1')
        await settle()
        expect(log).toEqual([])
        expect(vi.getTimerCount()).toBe(0)
        w().unmount()
        wrapper = null
        expect(listenerNet()).toBe(0)
      } finally {
        warn.mockRestore()
      }
    })
  })

  // ─── Списки ресурсов: настоящий useResourceList ───────────────────────────

  describe('списки ресурсов', () => {
    it('mount: один запрос данных и один interval автообновления', async () => {
      open('pods', 'c1')
      await settle()

      expect(pods.list).toHaveBeenCalledTimes(1)
      expect(vi.getTimerCount()).toBe(1)
      expect(html()).toContain('data-item="pods@c1"')
    })

    it('список без autoRefresh не заводит interval', async () => {
      const quiet = resourceView('quiet', undefined, false)
      hoisted.views.set('quiet', quiet.resolved)
      open('quiet', 'c1')
      await settle()

      expect(quiet.list).toHaveBeenCalledTimes(1)
      expect(vi.getTimerCount()).toBe(0)
    })

    it('после ухода со списка interval снят, а смена namespace не вызывает его api.list', async () => {
      open('pods', 'c1')
      await settle()
      await goTo('users')
      pods.list.mockClear()

      expect(vi.getTimerCount()).toBe(0)
      k8s.selectNamespaces(['team-a'])
      await settle()
      vi.advanceTimersByTime(60_000)
      await settle()

      expect(pods.list).not.toHaveBeenCalled()
    })

    it('повторное открытие списка: один запрос на открытие, без дублей watch и interval', async () => {
      open('pods', 'c1')
      await settle()
      for (let i = 0; i < 3; i++) {
        await goTo('users')
        await goTo('pods')
      }
      expect(vi.getTimerCount()).toBe(1)
      pods.list.mockClear()

      k8s.selectNamespaces(['team-a']) // watch по namespace
      await settle()
      expect(pods.list).toHaveBeenCalledTimes(1)

      pods.list.mockClear()
      vi.advanceTimersByTime(10_000) // интервал по умолчанию
      await settle()
      expect(pods.list).toHaveBeenCalledTimes(1)
    })

    it('смена кластера: список пересоздан, старый interval и watch сняты', async () => {
      open('pods', 'c1')
      await settle()
      pods.list.mockClear()

      await switchCluster('c2')

      expect(pods.list).toHaveBeenCalledTimes(1) // запрос нового экземпляра
      expect(vi.getTimerCount()).toBe(1)
      expect(html()).toContain('data-item="pods@c2"')
      expect(html()).not.toContain('pods@c1')

      pods.list.mockClear()
      k8s.selectNamespaces(['team-a'])
      await settle()
      expect(pods.list).toHaveBeenCalledTimes(1)
    })

    it('данные прежнего кластера не показываются после смены, пока новые не загружены', async () => {
      const waiting: Array<(v: object[]) => void> = []
      const slow = resourceView('slow', () => new Promise<object[]>(res => { waiting.push(res) }))
      hoisted.views.set('slow', slow.resolved)

      open('slow', 'c1')
      await settle()
      waiting[0]([{ name: 'slow@c1' }])
      await settle()
      expect(html()).toContain('data-item="slow@c1"')

      await switchCluster('c2')

      expect(html()).not.toContain('slow@c1') // кэш очищен, новый список ждёт ответа
      expect(html()).not.toContain('data-item')
    })

    it('запоздавший ответ прежнего кластера не затирает данные нового', async () => {
      const waiting: Array<(v: object[]) => void> = []
      const slow = resourceView('slow', () => new Promise<object[]>(res => { waiting.push(res) }))
      hoisted.views.set('slow', slow.resolved)

      open('slow', 'c1') // запрос №0 — кластер c1
      await settle()
      await switchCluster('c2') // запрос №1 — кластер c2
      expect(waiting).toHaveLength(2)

      waiting[1]([{ name: 'slow@c2' }])
      await settle()
      waiting[0]([{ name: 'slow@c1' }]) // ответ c1 приходит последним
      await settle()

      expect(html()).toContain('data-item="slow@c2"')
      expect(html()).not.toContain('slow@c1')
    })
  })

  // ─── Многократная навигация ────────────────────────────────────────────────

  describe('многократная навигация и смена контекста', () => {
    it('после десятков переходов остаётся ровно один владелец ресурсов', async () => {
      open('overview', 'c1')
      await settle()
      const route = ['pods', 'users', 'nodes', 'settings', 'audit', 'ghost', 'overview', 'pods']
      const warn = vi.spyOn(console, 'warn').mockImplementation(() => {})
      try {
        for (let i = 0; i < 6; i++) {
          for (const v of route) await goTo(v)
          await switchCluster(`c${i + 2}`)
        }
        await goTo('overview')
      } finally {
        warn.mockRestore()
      }

      expect(owners()).toEqual(['overview@c7'])
      expect(listenerNet()).toBe(1)
      expect(vi.getTimerCount()).toBe(0) // открыт экран, а не список

      // монтирований столько же, сколько размонтирований, плюс один живой экземпляр
      for (const name of ['overview', 'settings', 'users', 'audit']) {
        const mounted = log.filter(e => e.startsWith(`mounted:${name}:`)).length
        const unmounted = log.filter(e => e === `unmounted:${name}`).length
        expect(mounted - unmounted, name).toBe(name === 'overview' ? 1 : 0)
      }

      // подписчик один: событие обслуживается один раз и для актуального кластера
      log.length = 0
      emit()
      expect(log).toEqual(['handled:overview:c7'])

      await goTo('pods')
      pods.list.mockClear()
      k8s.selectNamespaces(['x'])
      await settle()
      expect(pods.list).toHaveBeenCalledTimes(1) // watch один
      expect(vi.getTimerCount()).toBe(1)

      w().unmount()
      wrapper = null
      expect(owners()).toEqual([])
      expect(listenerNet()).toBe(0)
      expect(vi.getTimerCount()).toBe(0)
    })
  })
})
