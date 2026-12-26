// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import type { Component } from 'vue'
import type { Permission } from '../types/auth'

/**
 * Wails генерирует классы с методами (convertValues), а по сети приходят обычные JSON-объекты.
 * Item<T> оставляет только данные, поэтому `{ ...pod, cpu }` остаётся совместимым с типом.
 * Ресурсам без Wails-модели (Role, ClusterRole ...) типы дают локальные интерфейсы из k8sObjects.ts.
 */
export type Item<T> = { [K in keyof T as T[K] extends (...a: never[]) => unknown ? never : K]: T[K] }

/** Ссылка на владельца из metadata.ownerReferences */
export interface OwnerRef {
  kind: string
  name: string
  controller?: boolean
}

/** Метаданные k8s-объекта: то, что приложение читает у ресурсов в k8s-формате */
export interface K8sMeta {
  name?: string
  namespace?: string
  labels?: Record<string, string> | null
  annotations?: Record<string, string> | null
  ownerReferences?: OwnerRef[]
  creationTimestamp?: string
}

/**
 * Поля, общие для элементов списка обоих форматов: плоского (name, namespace) и k8s-подобного (metadata.*).
 * Все необязательные: общие колонки, свойства и хелперы (common.ts, utils.ts) читают только их,
 * поэтому подходит любой элемент, у которого эти поля совместимы по типу.
 * Расширенные поля (created, containers, data, roleRef и т.п.) заполняются для детальных ресурсов
 * (результат api.get) и могут отсутствовать у элементов списка.
 */
export interface ItemLike {
  name?: string
  namespace?: string
  age?: string
  labels?: Record<string, string> | null
  annotations?: Record<string, string> | null
  controlledBy?: string
  managedBy?: string
  ownerReferences?: OwnerRef[]
  metadata?: K8sMeta
  /** Дата создания из api.get (duplicating metadata.creationTimestamp для удобства) */
  created?: string
  createdTime?: string
  /** Внутренняя метка вида ресурса, подставляется в панели деталей */
  _kind?: string
  /** Контейнеры пода (для attach/shell/logs) */
  containers?: { name: string; isInit?: boolean }[]
  /** Данные ConfigMap/Secret */
  data?: Record<string, string> | null
  /** roleRef для RoleBinding/ClusterRoleBinding */
  roleRef?: { kind: string; name: string } | null
  /** subjects для RoleBinding/ClusterRoleBinding */
  subjects?: { kind: string; name: string; namespace?: string }[] | null
  /** условия ресурса (Deployments, StatefulSet, CRD и т.п.) */
  conditions?: { type: string; status: string; reason?: string; message?: string }[] | null
}

/** Элемент списка, который вызывает диалог масштабирования (Deployment, StatefulSet, ReplicaSet) */
export interface ScaleItem {
  name: string
  namespace: string
  replicas?: number
  desired?: number
  kind?: string
}

/** Цель диалога масштабирования: элемент плюс вид ресурса, который подставил requestScale */
export type ScaleTarget = ScaleItem & { _kind?: string }

/**
 * Элемент в панели деталей: поля элемента списка (T) плюс то, что добавляет api.get (D).
 * Из контекстного меню действие получает элемент списка, поэтому поля D необязательные.
 */
export type PanelItem<T, D> = Item<T> & Partial<Item<D>>

/*
 * Колбэки ColumnDef / PropertyDef / ActionDef / ResourceDefinition объявлены методами, а не свойствами-функциями:
 * параметры методов сравниваются двусторонне, поэтому ResourceDefinition<k8s.PodInfo> присваивается к ResourceDefinition
 * (реестр, стор и таблица работают с ресурсами разных типов, не прибегая к any). Внутри самого определения
 * типы элементов по-прежнему выводятся из defineResource<T, D>.
 */

/** Колонка списка */
export interface ColumnDef<T = object> {
  key: string // dotted-path: 'metadata.name'; он же стабильный идентификатор колонки (настройки, сортировка)
  /** Ключ i18n (defs.*); рисуется через tl(), готовый текст (CRD) проходит как есть. Не идентификатор: для этого есть key */
  label: string
  className?: string
  component?: Component // кастомная ячейка (props: item, col)
  formatter?(item: T): string // вычисляемое значение
  colorFn?(item: T): string // цвет значения
  /** Ссылка на другой ресурс (как в PropertyDef) */
  link?(item: T): { id: string; ns: string; name: string } | null | undefined
  /** Текст ссылки (если отличается от formatter/value) */
  linkLabel?(item: T): string | null | undefined
  /** Значение меняется «барабаном» (для метрик) */
  animated?: boolean
  /** Начальная ширина в px (иначе замеряется по содержимому) */
  width?: number
  /** false — колонку нельзя сортировать (по умолчанию можно; колонки с `component` — только если задан sortValue) */
  sortable?: boolean
  /**
   * Значение для сортировки. По умолчанию formatter(item) или значение по key.
   * Нужен, когда показываемый текст не сортируется как есть: «1.5 GiB», возраст «3h5m», полоски-компоненты.
   * null/undefined — «нет данных», такие строки всегда внизу.
   */
  sortValue?(item: T): string | number | null | undefined
}

/** Группы бокового меню; заголовки и порядок — в resources/navigation.ts */
export type NavGroupId = 'workloads' | 'config' | 'audit-compliance' | 'network' | 'storage' | 'helm' | 'access' | 'argocd' | 'argocd-settings'
  | 'flux' | 'flux-sources' | 'flux-notifications' | 'flux-images'

/** Пункт бокового меню. Без `nav` ресурс в меню не показывается */
export interface ResourceNav {
  /** Без group пункт стоит на верхнем уровне */
  group?: NavGroupId
  /** Ключ i18n (nav.* / defs.*); рисуется через tl() */
  label: string
}

/**
 * Самостоятельный экран: дашборд, настройки, управление. Не вписывается в каркас ресурсов
 * (список + панель деталей), поэтому у него нет api/columns, но view живёт в том же реестре
 * и в том же пространстве имён, что и ResourceDefinition.view (см. resolveView в registry.ts).
 */
export interface ScreenDefinition {
  /** id во view / в Sidebar: 'overview', 'helm-repos' */
  view: string
  /** Компонент экрана; тяжёлые и редкие загружаются лениво */
  component: Component
  /** true — экрану передаётся имя активного кластера в проп clusterName */
  clusterScoped?: boolean
  /** true — экран шлёт событие navigate(view): карточки дашборда ведут в списки ресурсов */
  navigates?: boolean
  /** Пункт в группе бокового меню (перед пунктами ресурсов). Без nav Sidebar рисует пункт сам */
  nav?: { group: NavGroupId; label: string }
  /**
   * Постоянный пункт бокового меню (вне групп): 'top' — над деревом ресурсов, 'bottom' — под ним.
   * Порядок внутри — порядок в screens.ts; requires скрывает пункт без права или возможности.
   */
  sidebar?: {
    slot: 'top' | 'bottom'
    /** Ключ i18n (nav.*) */
    label: string
    icon?: string
    testid?: string
    requires?: 'teams' | 'users.manage' | 'audit.read' | 'identity.admin'
  }
}

export interface MenuItemDef {
  /** Уже готовый текст (ResourceList переводит через tl()) */
  label: string
  action: string
  danger?: boolean
  /** Подменю (например, контейнеры пода); выбранный arg попадёт в ActionDef.run третьим аргументом */
  submenu?: { label: string; arg: string }[]
}

/** Единая точка действий. Реализация: resources/actions.ts */
export interface ActionContext {
  open(id: string, ns: string, name: string, item?: object): void
  /** Закрыть открытую панель деталей */
  closeDetail(): void
  edit(id: string, ns: string, name: string): Promise<void>
  requestDelete(id: string, ns: string, name: string): void
  openLogs(ns: string, pod: string, containers?: { name: string }[], container?: string): void
  /** Логи workload-ресурса (deployment, daemonset): поды выбирает TabbedPanel */
  openResourceLogs(kind: string, ns: string, name: string): void
  openShell(ns: string, pod: string, container: string): Promise<void>
  openAttach(ns: string, pod: string, container: string): Promise<void>
  /** Открыть диалог отладочного (ephemeral) контейнера; target — контейнер пода, чьи пространства имён он разделит */
  requestDebug(ns: string, pod: string, containers: string[], target?: string): void
  /** Открыть диалог масштабирования (Deployment / StatefulSet) */
  requestScale(item: ScaleItem, kind?: string): void
  /** Диалог подтверждения (рисует ResourceHost). Резолвится true по «Подтвердить», false по отмене */
  confirm(message: string): Promise<boolean>
  /** try/catch + тосты + обновление списка. Бросать исключение внутри fn безопасно */
  perform(fn: () => Promise<unknown>, successMessage?: string): Promise<void>
  reload(): Promise<void>
  notifySuccess(msg: string): void
  notifyError(msg: string): void

}

export interface PropertyDef<T = object> {
  /** Ключ i18n (defs.*); рисуется через tl(), готовый текст (CRD) проходит как есть */
  label: string
  /** Значение многострочное (переводы строк \n сохраняются): например, Addresses узла */
  multiline?: boolean
  value(item: T): string | number | null | undefined
  /** Показать значение бейджем: функция возвращает css-класс (см. resources/status.ts) */
  badge?(item: T): string
  /** Ссылка на другой ресурс: 'pod', 'namespace', 'node' ... */
  link?(item: T): { id: string; ns: string; name: string } | null | undefined
  /** Текст ссылки (если отличается от value). value рендерится как обычный текст, linkLabel — как ссылка */
  linkLabel?(item: T): string | null | undefined
  /** Несколько ссылок списком (например, поды PVC). value при этом можно возвращать null */
  links?(item: T): { id: string; ns: string; name: string; label?: string }[]
  /** Не показывать строку, если значение пустое (Controlled By, Managed by) */
  hideEmpty?: boolean
}

export interface ActionDef<T = object> {
  id: string // 'logs' | 'shell' | 'scale' ...
  /** Ключ i18n (defs.menu.*); рисуется через tl() */
  label: string
  /** URL svg-иконки для кнопки в шапке панели; без иконки рисуется текст */
  icon?: string
  danger?: boolean
  /**
   * Право, необходимое для действия (скрывает кнопку и пункт меню). По умолчанию — Perm.Write,
   * поэтому действие, у которого забыли указать право, остаётся недоступным «только читающим».
   * Настоящую проверку всё равно делает Go-бэкенд.
   */
  permission?: Permission
  /** Видимость кнопки в шапке панели деталей */
  when?(item: T): boolean
  /**
   * Действие над контейнером пода (attach/shell/logs): если у ресурса больше одного контейнера,
   * панель показывает выпадающий список и передаёт выбранный контейнер третьим аргументом run.
   * Контейнеры берутся из item.containers.
   */
  perContainer?: boolean
  run(item: T, ctx: ActionContext, container?: string): void | Promise<void>
}

export interface TabDef {
  id: string
  /** Ключ i18n (defs.tabs.*); рисуется через tl() */
  label: string
  /** Получает prop `resource`; событие `open` ({ id, ns, name, item? }) открывает другой ресурс */
  component: Component
}

/**
 * T — элемент списка (api.list), D — что добавляет api.get (панель деталей).
 * Типы берём из wailsjs: defineResource<k8s.PodInfo, k8s.PodDetail>(...).
 * Без параметров — определение «с неизвестным элементом»: так реестр хранит ресурсы разных типов.
 */
export interface ResourceDefinition<T = object, D = {}> {
  /** lowercase-тип; он же `kind` для GetResourceYAML: 'role', 'pod' ... */
  id: string
  /** Отображаемое имя типа: 'Role' */
  kind: string
  /** id во view / в Sidebar: 'roles' */
  view: string
  /** Заголовок списка: ключ i18n (defs.*) или готовый текст (CRD); рисуется через tl(). Не идентификатор: для настроек есть view */
  title: string
  icon?: string
  namespaced: boolean
  /**
   * true — список не подчиняется глобальному отбору по namespace (Sidebar).
   * Раздел Argo CD: объекты живут в namespace контроллера, отбор пользовательских
   * namespace делал списки раздела пустыми. Не отменяет namespaced: колонка namespace,
   * детали и ссылки продолжают работать.
   */
  ignoreNamespaceFilter?: boolean
  /** Пункт в Sidebar; порядок внутри группы — порядок в resources/registry.ts */
  nav?: ResourceNav

  columns: ColumnDef<Item<T>>[]
  /**
   * Панель деталей, вкладка Properties. Порядок:
   * headSections -> Labels -> Annotations -> properties -> sections
   */
  headSections?: Component[]
  properties?: PropertyDef<PanelItem<T, D>>[]
  sections?: Component[]
  /** Дополнительные вкладки панели (кроме Properties и Events) */
  tabs?: TabDef[]
  /** Специфичные действия; Edit YAML и Delete добавляются автоматически */
  actions?: ActionDef<PanelItem<T, D>>[]

  /**
   * Есть ли у ресурса YAML в кластере (Edit YAML).
   * false — для сущностей вне k8s API: helm-релизы, port forward сессии.
   */
  editable?: boolean

  /**
   * false — не давать выбирать строки и удалять их пачкой (кнопка «−»): для опасных типов вроде Node.
   * Удаление по одному через меню строки остаётся.
   */
  bulkDelete?: boolean

  /**
   * Реактивный источник, при изменении которого открытый список перезагружается
   * (данные меняются не только из списка: например, port forward запускают из панели pod/service).
   * Функция читает ref'ы: `refreshOn: () => k8s.portForwards.value`.
   */
  refreshOn?(): unknown
  
  /**
   * true — при срабатывании `refreshOn` открытая панель деталей перечитывается через `api.get`
   * (иначе панель показывает данные на момент открытия).
   */
  liveDetail?: boolean
  
  /**
   * Авто-обновление списка: если true и в настройках включён интервал,
   * список будет периодически перезагружаться.
   */
  autoRefresh?: boolean

  /** Значение меняется «барабаном» (для метрик) */
  animated?: boolean
  
  /** Начальная ширина в px (иначе замеряется по содержимому) */
  width?: number

  /**
   * Вызывается после успешной загрузки списка (например, для метрик pod).
   * Если вернуть массив, он заменит список в сторе: данные не мутируем на месте,
   * иначе shallowRef не заметит изменений и таблица не перерисуется.
   */
  onLoaded?(items: Item<T>[]): void | Item<T>[] | Promise<void | Item<T>[]>

  api: {
    list: (ns: string[]) => Promise<T[]>
    /** Свежие данные при открытии панели (богаче, чем элемент списка) */
    get?: (ns: string, name: string) => Promise<D>
    remove?: (ns: string, name: string) => Promise<void>
  }
}

export const defineResource = <T = object, D = {}>(d: ResourceDefinition<T, D>) => d
