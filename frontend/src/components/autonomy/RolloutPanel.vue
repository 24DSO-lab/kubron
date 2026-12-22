<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <section class="panel" aria-labelledby="server-rollout">
    <h3 id="server-rollout">{{ $t('remoteServer.rollout.title') }}</h3>
    <div class="fields">
      <label>{{ $t('remoteServer.organizationId') }}<input v-model.trim="organizationId" class="form-input" /></label>
      <label>{{ $t('remoteServer.clusterId') }}<input v-model.trim="clusterId" class="form-input" /></label>
    </div>
    <div class="actions">
      <button class="btn btn-secondary" type="button" :disabled="busy || !organizationId || !clusterId" @click="load">
        {{ $t('remoteServer.read') }}
      </button>
      <button v-if="result === 'unknown'" class="btn btn-secondary" type="button" :disabled="busy" @click="resolvePending">
        {{ $t('remoteServer.resolveUnknown') }}
      </button>
    </div>
    <ResultNotice :result="result" :error="error" :stale="stale" :loaded-at="loadedAt" />
    <template v-if="data">
      <dl data-testid="rollout-state">
        <dt>{{ $t('remoteServer.state') }}</dt><dd>{{ $t(`remoteServer.rollout.stage.${data.stage}`) }}</dd>
        <dt>{{ $t('remoteServer.revision') }}</dt><dd>{{ data.revision }}</dd>
        <template v-if="data.revision">
          <dt>{{ $t('remoteServer.reasonCode') }}</dt><dd>{{ data.reasonCode }}</dd>
          <dt>{{ $t('remoteServer.changedAt') }}</dt><dd>{{ formatDateTime(data.at) }}</dd>
        </template>
        <template v-if="data.actions.length">
          <dt>{{ $t('remoteServer.rollout.actions') }}</dt><dd>{{ data.actions.join(', ') }}</dd>
        </template>
        <template v-if="data.targets.length">
          <dt>{{ $t('remoteServer.rollout.targets') }}</dt><dd>{{ data.targets.join(', ') }}</dd>
        </template>
      </dl>
      <p class="hint">{{ $t('remoteServer.rollout.limited') }}</p>
      <template v-if="data.stage !== 'observe_only'">
        <div class="fields">
          <label>{{ $t('remoteServer.reasonCode') }}<input v-model.trim="reason" class="form-input" /></label>
        </div>
        <div class="actions">
          <button class="btn" type="button" :disabled="!canMutate || !reason" @click="observeOnly">
            {{ $t('remoteServer.rollout.observeOnly') }}
          </button>
        </div>
      </template>
    </template>
  </section>
</template>

<script lang="ts" setup>
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatDateTime } from '../../i18n/format'
import { callServer, type RolloutView } from '../../platform/remoteServer'
import { askConfirm } from '../../resources/confirm'
import ResultNotice from './ResultNotice.vue'
import { useServerResource } from './useServerResource'

const emit = defineEmits<{ (e: 'changed'): void }>()
const { t } = useI18n()
const organizationId = ref('')
const clusterId = ref('')
const reason = ref('')

const { data, result, error, busy, stale, loadedAt, canMutate, load, mutate, resolvePending, reset } = useServerResource<RolloutView>(
  async () => {
    const reply = await callServer('GetRollout', organizationId.value, clusterId.value)
    return { result: reply.result, data: reply.rollout }
  },
  () => emit('changed'),
)
watch([organizationId, clusterId], reset)

async function observeOnly() {
  const current = data.value
  if (!current || !(await askConfirm(t('remoteServer.rollout.confirm'))) || data.value !== current) return
  await mutate(async () => {
    const reply = await callServer('SetRolloutObserveOnly', organizationId.value, clusterId.value, current.revision, reason.value)
    return { result: reply.result, data: reply.rollout }
  }, async () => {
    const reply = await callServer('ResolveRolloutObserveOnly', organizationId.value, clusterId.value, current.revision, reason.value)
    return { result: reply.result, data: reply.rollout }
  })
}
</script>

<style src="./autonomy.css" scoped></style>
