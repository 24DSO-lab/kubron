<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <div class="ov" @dragstart="onCardDragStart" @dragover="onCardDragOver" @drop="onCardDrop">
    <header class="ov-header">
      <h1>{{ $t('overview.title') }}</h1>
      <div class="ov-header-right">
        <ClusterHealthChip v-if="data" :health="data.health" />
        <span v-if="data && error" class="ov-stale" :title="error">{{ $t('overview.staleData') }}</span>
        <span v-else-if="updatedAt" class="ov-updated">{{ $t('overview.updated', { time: formatTime(updatedAt) }) }}</span>
        <button type="button" class="ov-btn" :disabled="refreshing" @click="refresh">
          {{ refreshing ? $t('overview.refreshing') : $t('common.refresh') }}
        </button>
      </div>
    </header>

    <p v-if="loading && !data" class="ov-state">{{ $t('overview.loading') }}</p>

    <div v-else-if="!data" class="ov-state ov-state-error">
      <p>{{ $t('overview.loadFailed') }}</p>
      <p class="ov-state-detail">{{ error }}</p>
      <button type="button" class="ov-btn ov-btn-primary" @click="refresh">{{ $t('common.retry') }}</button>
    </div>

    <template v-else>
      <div class="ov-stats">
        <StatCard
          v-for="s in stats"
          :key="s.title"
          :title="s.title"
          :value="s.value"
          :sub="s.sub"
          :tone="s.tone"
          @select="emit('navigate', s.view)"
        />
      </div>

      <div class="ov-row ov-row-3">
        <div class="ov-draggable" data-overview-group="top" data-overview-card="resource-usage" draggable="true" tabindex="0" :style="{ order: cardOrder('top', 'resource-usage') }" @keydown="onCardKeydown($event, 'top', 'resource-usage')">
          <ResourceUsageCard :cluster-name="clusterName" :requests="data.requests" @open-settings="emit('navigate', 'settings')" />
        </div>
        <div class="ov-draggable" data-overview-group="top" data-overview-card="top-pods" draggable="true" tabindex="0" :style="{ order: cardOrder('top', 'top-pods') }" @keydown="onCardKeydown($event, 'top', 'top-pods')">
          <TopPodsCard :data="hot" :state="hotState" @open="openHotPod" />
        </div>
        <div class="ov-draggable" data-overview-group="top" data-overview-card="storage" draggable="true" tabindex="0" :style="{ order: cardOrder('top', 'storage') }" @keydown="onCardKeydown($event, 'top', 'storage')">
          <StorageCard :data="hot" :state="hotState" />
        </div>
      </div>

      <div class="ov-row ov-row-main">
        <div class="ov-draggable" data-overview-group="main" data-overview-card="workloads" draggable="true" tabindex="0" :style="{ order: cardOrder('main', 'workloads') }" @keydown="onCardKeydown($event, 'main', 'workloads')">
          <WorkloadsCard :workloads="data.workloads" @open="openWorkload" />
        </div>
        <div class="side ov-draggable" data-overview-group="main" data-overview-card="side" draggable="true" tabindex="0" :style="{ order: cardOrder('main', 'side') }" @keydown="onCardKeydown($event, 'main', 'side')">
          <div class="ov-draggable" data-overview-group="side" data-overview-card="problem-pods" draggable="true" tabindex="0" :style="{ order: cardOrder('side', 'problem-pods') }" @keydown="onCardKeydown($event, 'side', 'problem-pods')">
            <ProblemPodsCard
              :pods="data.problemPods ?? []"
              :total="data.problemPodsTotal"
              @open="openPod"
              @view-all="emit('navigate', 'pods')"
            />
          </div>
          <div class="ov-draggable" data-overview-group="side" data-overview-card="warnings" draggable="true" tabindex="0" :style="{ order: cardOrder('side', 'warnings') }" @keydown="onCardKeydown($event, 'side', 'warnings')">
            <WarningsCard :reasons="data.warningReasons ?? []" @view-all="emit('navigate', 'events')" />
          </div>
        </div>
      </div>

      <div class="ov-row ov-row-auto">
        <div class="ov-draggable" data-overview-group="bottom" data-overview-card="recent-changes" draggable="true" tabindex="0" :style="{ order: cardOrder('bottom', 'recent-changes') }" @keydown="onCardKeydown($event, 'bottom', 'recent-changes')">
          <RecentChangesCard
            :changes="changes"
            :window-minutes="windowMinutes"
            @update:window-minutes="windowMinutes = $event"
            @open="openChange"
          />
        </div>
        <div class="ov-draggable" data-overview-group="bottom" data-overview-card="capacity" draggable="true" tabindex="0" :style="{ order: cardOrder('bottom', 'capacity') }" @keydown="onCardKeydown($event, 'bottom', 'capacity')">
          <CapacityCard :nodes="risks?.nodes ?? null" />
        </div>
        <div class="ov-draggable" data-overview-group="bottom" data-overview-card="blockers" draggable="true" tabindex="0" :style="{ order: cardOrder('bottom', 'blockers') }" @keydown="onCardKeydown($event, 'bottom', 'blockers')">
          <BlockersCard :risks="risks" />
        </div>
        <div v-if="can(Perm.SecretsRead)" class="ov-draggable" data-overview-group="bottom" data-overview-card="expiring-certs" draggable="true" tabindex="0" :style="{ order: cardOrder('bottom', 'expiring-certs') }" @keydown="onCardKeydown($event, 'bottom', 'expiring-certs')">
          <ExpiringCertsCard :scan="certs" />
        </div>
        <div class="ov-draggable" data-overview-group="bottom" data-overview-card="helm" draggable="true" tabindex="0" :style="{ order: cardOrder('bottom', 'helm') }" @keydown="onCardKeydown($event, 'bottom', 'helm')">
          <HelmCard @navigate="emit('navigate', $event)" />
        </div>
      </div>
    </template>
  </div>
</template>

<script lang="ts" setup>
import { computed, onMounted, ref, toRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatTime } from '../../i18n/format'
import StatCard from '../overview/StatCard.vue'
import ResourceUsageCard from '../overview/ResourceUsageCard.vue'
import TopPodsCard from '../overview/TopPodsCard.vue'
import StorageCard from '../overview/StorageCard.vue'
import WarningsCard from '../overview/WarningsCard.vue'
import WorkloadsCard from '../overview/WorkloadsCard.vue'
import ProblemPodsCard from '../overview/ProblemPodsCard.vue'
import ClusterHealthChip from '../overview/ClusterHealthChip.vue'
import RecentChangesCard from '../overview/RecentChangesCard.vue'
import CapacityCard from '../overview/CapacityCard.vue'
import BlockersCard from '../overview/BlockersCard.vue'
import ExpiringCertsCard from '../overview/ExpiringCertsCard.vue'
import HelmCard from '../overview/HelmCard.vue'
import { useOverview } from '../../composables/useOverview'
import { useHotspots } from '../../composables/useHotspots'
import { useInsights } from '../../composables/useInsights'
import { useViewHotkeys } from '../../composables/useViewHotkeys'
import { can } from '../../composables/useAuth'
import { Perm } from '../../types/auth'
import { resourceActions } from '../../resources/actions'
import type { ProblemPod, WorkloadSummary } from '../../types/overview'
import type { HotPod } from '../../types/hotspots'
import type { ChangeEvent } from '../../types/insights'
import { moveOverviewCard, normalizeOverviewCardOrders, readOverviewCardOrders, writeOverviewCardOrders, type OverviewCardGroup, type OverviewCardOrders } from '../../composables/overviewCardOrder'
import '../overview/overview.css'

const props = withDefaults(defineProps<{ clusterName?: string }>(), { clusterName: '' })
const emit = defineEmits<{ (e: 'navigate', view: string): void }>()

const { t } = useI18n()
const clusterRef = toRef(props, 'clusterName')
const { data, loading, refreshing, error, updatedAt, refresh } = useOverview(clusterRef)
const { data: hot, state: hotState } = useHotspots(clusterRef)
const { risks, changes, certs, windowMinutes } = useInsights(clusterRef)

// Alt+P / D / N / E / S: раньше их регистрировала карточка Shortcuts
useViewHotkeys(view => emit('navigate', view))

const cardOrders = ref<OverviewCardOrders>(normalizeOverviewCardOrders(null))
onMounted(() => { cardOrders.value = readOverviewCardOrders() })
watch(cardOrders, value => writeOverviewCardOrders(value), { deep: true })

function cardOrder(group: OverviewCardGroup, id: string): number {
  return cardOrders.value[group].indexOf(id)
}

function reorderCard(group: OverviewCardGroup, from: string, to: string) {
  const next = { ...cardOrders.value }
  next[group] = moveOverviewCard(next[group], from, to)
  cardOrders.value = next
}

function onCardDragStart(event: DragEvent) {
  const element = (event.target as HTMLElement | null)?.closest<HTMLElement>('[data-overview-card]')
  if (!element || !event.dataTransfer) return
  const group = element.dataset.overviewGroup as OverviewCardGroup | undefined
  const id = element.dataset.overviewCard
  if (!group || !id || !cardOrders.value[group]?.includes(id)) return
  event.dataTransfer.effectAllowed = 'move'
  event.dataTransfer.setData('text/plain', JSON.stringify({ group, id }))
}

function onCardDragOver(event: DragEvent) {
  const element = (event.target as HTMLElement | null)?.closest<HTMLElement>('[data-overview-card]')
  if (element) event.preventDefault()
}

function onCardDrop(event: DragEvent) {
  const element = (event.target as HTMLElement | null)?.closest<HTMLElement>('[data-overview-card]')
  if (!element || !event.dataTransfer) return
  event.preventDefault()
  try {
    const source = JSON.parse(event.dataTransfer.getData('text/plain')) as { group?: OverviewCardGroup; id?: string }
    const group = element.dataset.overviewGroup as OverviewCardGroup | undefined
    const target = element.dataset.overviewCard
    if (source.group && source.id && group === source.group && target && cardOrders.value[group]?.includes(source.id) && cardOrders.value[group]?.includes(target)) reorderCard(group, source.id, target)
  } catch {
    // Ignore malformed drag payloads; they never alter the saved layout.
  }
}

function onCardKeydown(event: KeyboardEvent, group: OverviewCardGroup, id: string) {
  if (event.target !== event.currentTarget) return
  const order = cardOrders.value[group]
  const delta = event.key === 'ArrowLeft' || event.key === 'ArrowUp' ? -1 : event.key === 'ArrowRight' || event.key === 'ArrowDown' ? 1 : 0
  if (!delta) return
  const index = order.indexOf(id)
  const target = order[index + delta]
  if (!target) return
  event.preventDefault()
  reorderCard(group, id, target)
}

type Tone = 'ok' | 'warn' | 'danger'

const stats = computed(() => {
  const o = data.value
  if (!o) return []

  const nodesTone: Tone = o.totalNodes > 0 && o.readyNodes === 0 ? 'danger' : o.readyNodes < o.totalNodes ? 'warn' : 'ok'
  const podsTone: Tone = o.failedPods > 0 ? 'danger' : o.problemPodsTotal > 0 ? 'warn' : 'ok'
  const podsSub = o.problemPodsTotal > 0 ? t('overview.stats.podsProblems', { problems: o.problemPodsTotal, running: o.runningPods }) : t('overview.stats.podsRunning', { n: o.runningPods })
  const restartsTone: Tone = o.oomKilledLast24h > 0 ? 'danger' : o.restartsLast24h > 0 ? 'warn' : 'ok'
  const topReason = o.warningReasons?.[0]

  return [
    { title: t('overview.stats.nodes'), value: o.totalNodes, sub: t('overview.stats.nodesReady', { n: o.readyNodes }), tone: nodesTone, view: 'nodes' },
    { title: t('overview.stats.pods'), value: o.totalPods, sub: podsSub, tone: podsTone, view: 'pods' },
    {
      title: t('overview.stats.restarts'),
      value: o.restartsLast24h,
      sub: o.oomKilledLast24h > 0
        ? t('overview.stats.oomKilled', { n: o.oomKilledLast24h })
        : o.restartsLast24h > 0 ? t('overview.stats.containersRestarted') : t('overview.stats.noRestarts'),
      tone: restartsTone,
      view: 'pods',
    },
    {
      title: t('overview.stats.warnings'),
      value: o.warningsLastHour,
      sub: topReason ? `${topReason.reason} ×${topReason.count}` : t('overview.stats.noWarnings'),
      tone: (o.warningsLastHour > 0 ? 'warn' : 'ok') as Tone,
      view: 'events',
    },
  ]
})

function openWorkload(w: WorkloadSummary) {
  resourceActions.open(w.kind.toLowerCase(), w.namespace, w.name)
}
function openPod(p: ProblemPod) {
  resourceActions.open('pod', p.namespace, p.name)
}
const openHotPod = (p: HotPod) => resourceActions.open('pod', p.namespace, p.name)
function openChange(c: ChangeEvent) {
  if (c.target) resourceActions.open(c.target, c.namespace, c.name)
}
</script>

<style scoped>
.ov-header { display: flex; align-items: center; justify-content: space-between; gap: 16px; margin-bottom: 18px; }
.ov-header h1 { font-size: 20px; font-weight: 600; margin: 0; }
.ov-header-right { display: flex; align-items: center; gap: 12px; }
.ov-updated { font-size: 12px; color: var(--ov-muted); }
.ov-stale { font-size: 12px; color: var(--ov-warn); }

.ov-state { padding: 60px 0; text-align: center; font-size: 14px; color: var(--ov-muted); }
.ov-state-error { color: var(--ov-text); }
.ov-state-error p { margin-bottom: 8px; }
.ov-state-detail { font-size: 12px; color: var(--ov-muted); }
.ov-state-error .ov-btn { margin-top: 8px; }

.ov-stats { display: grid; grid-template-columns: repeat(auto-fit, minmax(160px, 1fr)); gap: 14px; margin-bottom: 14px; }
.ov-row { display: grid; gap: 14px; margin-bottom: 14px; }
.ov-row-3 { grid-template-columns: repeat(3, minmax(0, 1fr)); }
.ov-row-main { grid-template-columns: repeat(2, minmax(0, 1fr)); align-items: start; }
.ov-row-auto { grid-template-columns: repeat(auto-fit, minmax(300px, 1fr)); margin-bottom: 0; }
.ov-draggable { min-width: 0; cursor: grab; }
.ov-draggable:active { cursor: grabbing; }
.ov-draggable:focus-visible { outline: 2px solid var(--ov-accent); outline-offset: 3px; border-radius: 12px; }
.side { display: flex; flex-direction: column; gap: 14px; min-width: 0; }

@container (max-width: 900px) {
  .ov-row-3 { grid-template-columns: repeat(2, minmax(0, 1fr)); }
}
@container (max-width: 700px) {
  .ov-row-3, .ov-row-main { grid-template-columns: minmax(0, 1fr); }
}
</style>
