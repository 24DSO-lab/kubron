<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <section class="panel" aria-labelledby="server-runs">
    <h3 id="server-runs">{{ $t('remoteServer.runs.title') }}</h3>
    <div class="actions">
      <button class="btn btn-secondary" type="button" :disabled="busy" @click="loadRuns">{{ $t('remoteServer.read') }}</button>
      <button v-if="nextRunsCursor" class="btn btn-secondary" type="button" :disabled="busy" @click="loadMoreRuns">{{ $t('remoteServer.runs.moreRuns') }}</button>
    </div>
    <ResultNotice :result="result" :error="error" :stale="stale" :loaded-at="loadedAt" />
    <p v-if="runs && !runs.length" class="hint">{{ $t('remoteServer.runs.empty') }}</p>
    <ul v-if="runs?.length" class="rows">
      <li v-for="run in runs" :key="run.runId">
        <div class="actions">
          <strong>{{ run.runId }}</strong>
          <span>{{ $t(`remoteServer.runs.state.${run.state}`) }}</span>
          <button class="btn btn-sm btn-secondary" type="button" :disabled="busy" @click="selectRun(run.runId)">{{ $t('remoteServer.runs.viewSteps') }}</button>
        </div>
        <dl>
          <dt>{{ $t('remoteServer.configuration.owner') }}</dt><dd>{{ ownerText(run.owner) }}</dd>
          <dt>{{ $t('remoteServer.runs.plan') }}</dt><dd>{{ run.planId }}</dd>
          <dt>{{ $t('remoteServer.runs.updated') }}</dt><dd>{{ formatTime(run.updatedAt) }}</dd>
          <dt>{{ $t('remoteServer.runs.outcome') }}</dt>
          <dd>{{ $t('remoteServer.runs.outcomeCounts', { succeeded: run.succeeded, failed: run.failed, blocked: run.blocked, unknown: run.unknown }) }}</dd>
        </dl>
      </li>
    </ul>
    <div v-if="selectedRun" class="run-steps">
      <h4>{{ $t('remoteServer.runs.stepsTitle', { id: selectedRun }) }}</h4>
      <p v-if="steps && !steps.length" class="hint">{{ $t('remoteServer.runs.noSteps') }}</p>
      <ul v-if="steps?.length" class="rows">
        <li v-for="step in steps" :key="step.stepId">
          <strong>#{{ step.ordinal }} {{ step.actionId }}@{{ step.actionVersion }}</strong>
          <span> — {{ $t(`remoteServer.runs.stepState.${step.state}`) }}</span>
          <dl>
            <dt>{{ $t('remoteServer.runs.attempt') }}</dt><dd>{{ step.attempt }}</dd>
            <dt>{{ $t('remoteServer.runs.updated') }}</dt><dd>{{ formatTime(step.updatedAt) }}</dd>
            <template v-if="step.resultCode"><dt>{{ $t('remoteServer.runs.resultCode') }}</dt><dd>{{ step.resultCode }}</dd></template>
          </dl>
        </li>
      </ul>
      <button v-if="nextStepsCursor" class="btn btn-secondary" type="button" :disabled="busy" @click="loadSteps">{{ $t('remoteServer.runs.moreSteps') }}</button>
    </div>
  </section>
</template>
<script lang="ts" setup>
import { onMounted, onBeforeUnmount, ref } from 'vue'
import { errorText } from '../../composables/errorText'
import { formatTime } from '../../i18n/format'
import { useI18n } from 'vue-i18n'
import { callServer, type RunView, type ServerResult, type StepView } from '../../platform/remoteServer'
import ResultNotice from './ResultNotice.vue'

const { t } = useI18n()
const runs = ref<RunView[]>()
const steps = ref<StepView[]>()
const result = ref<ServerResult>()
const error = ref('')
const busy = ref(false)
const stale = ref(false)
const loadedAt = ref(0)
const nextRunsCursor = ref('')
const nextStepsCursor = ref('')
const selectedRun = ref('')

function ownerText(owner: RunView['owner']): string {
  const kind = owner.kind || 'organization' // Legacy servers returned only Organization-owned Runs.
  return [t(`remoteServer.configuration.ownerKind.${kind}`), owner.organizationId, owner.teamId].filter(Boolean).join(' | ')
}

function refreshOnFocus() {
  if (document.visibilityState === 'visible') void loadRuns()
}
onMounted(() => {
  void loadRuns()
  window.addEventListener('focus', refreshOnFocus)
  document.addEventListener('visibilitychange', refreshOnFocus)
})
onBeforeUnmount(() => {
  window.removeEventListener('focus', refreshOnFocus)
  document.removeEventListener('visibilitychange', refreshOnFocus)
})

async function loadRuns() {
  if (busy.value) return
  busy.value = true
  error.value = ''
  stale.value = !!runs.value
  selectedRun.value = ''
  steps.value = undefined
  nextStepsCursor.value = ''
  try {
    const reply = await callServer('ListRuns', 50, '', '')
    result.value = reply.result
    if (reply.result === 'ok') {
      runs.value = reply.items
      nextRunsCursor.value = reply.nextCursor
      stale.value = false
      loadedAt.value = Date.now()
    }
  } catch (e) { error.value = errorText(e) }
  finally { busy.value = false }
}
async function loadMoreRuns() {
  const cursor = nextRunsCursor.value
  if (busy.value || !cursor) return
  busy.value = true
  error.value = ''
  try {
    const reply = await callServer('ListRuns', 50, cursor, '')
    result.value = reply.result
    if (reply.result === 'ok') {
      runs.value = [...(runs.value ?? []), ...reply.items]
      nextRunsCursor.value = reply.nextCursor
      stale.value = false
      loadedAt.value = Date.now()
    }
  } catch (e) { error.value = errorText(e) }
  finally { busy.value = false }
}
async function selectRun(runId: string) {
  selectedRun.value = runId
  steps.value = undefined
  nextStepsCursor.value = ''
  await loadSteps()
}
async function loadSteps() {
  if (!selectedRun.value) return
  const cursor = nextStepsCursor.value
  busy.value = true
  error.value = ''
  try {
    const reply = await callServer('ListRunSteps', selectedRun.value, 100, cursor)
    result.value = reply.result
    if (reply.result === 'ok') {
      steps.value = cursor ? [...(steps.value ?? []), ...reply.items] : reply.items
      nextStepsCursor.value = reply.nextCursor
      stale.value = false
      loadedAt.value = Date.now()
    }
  } catch (e) { error.value = errorText(e) }
  finally { busy.value = false }
}
</script>
<style src="./autonomy.css" scoped></style>
