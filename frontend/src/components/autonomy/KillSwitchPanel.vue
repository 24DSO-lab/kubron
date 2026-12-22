<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <section class="panel" aria-labelledby="server-kill">
    <h3 id="server-kill">{{ $t('remoteServer.kill.title') }}</h3>
    <div class="fields">
      <label>{{ $t('remoteServer.kill.scope') }}
        <select v-model="scope.kind" class="form-input">
          <option v-for="k in KINDS" :key="k" :value="k">{{ $t(`remoteServer.kill.kinds.${k}`) }}</option>
        </select>
      </label>
      <label v-if="scope.kind !== 'global'">{{ $t('remoteServer.organizationId') }}
        <input v-model.trim="scope.organizationId" class="form-input" />
      </label>
      <label v-if="scope.kind === 'cluster'">{{ $t('remoteServer.clusterId') }}
        <input v-model.trim="scope.clusterId" class="form-input" />
      </label>
      <template v-if="scope.kind === 'action'">
        <label>{{ $t('remoteServer.kill.actionId') }}<input v-model.trim="scope.actionId" class="form-input" /></label>
        <label>{{ $t('remoteServer.kill.actionVersion') }}
          <input v-model.number="scope.actionVersion" class="form-input" type="number" min="1" />
        </label>
      </template>
    </div>
    <div class="actions">
      <button class="btn btn-secondary" type="button" :disabled="busy" @click="load">{{ $t('remoteServer.read') }}</button>
      <button v-if="result === 'unknown'" class="btn btn-secondary" type="button" :disabled="busy" @click="resolvePending">{{ $t('remoteServer.resolveUnknown') }}</button>
    </div>
    <ResultNotice :result="result" :error="error" :stale="stale" :loaded-at="loadedAt" />
    <template v-if="data">
      <dl data-testid="kill-switch-state">
        <dt>{{ $t('remoteServer.state') }}</dt>
        <dd>{{ $t(data.active ? 'remoteServer.kill.active' : 'remoteServer.kill.inactive') }}</dd>
        <dt>{{ $t('remoteServer.revision') }}</dt><dd>{{ data.revision }}</dd>
        <template v-if="data.revision">
          <dt>{{ $t('remoteServer.reasonCode') }}</dt><dd>{{ data.reasonCode }}</dd>
          <dt>{{ $t('remoteServer.changedAt') }}</dt><dd>{{ formatDateTime(data.at) }}</dd>
        </template>
      </dl>
      <div class="fields">
        <label>{{ $t('remoteServer.reasonCode') }}<input v-model.trim="reason" class="form-input" /></label>
      </div>
      <div class="actions">
        <button class="btn" :class="{ 'btn-danger': !data.active }" type="button" :disabled="!canMutate || !reason" @click="toggle">
          {{ $t(data.active ? 'remoteServer.kill.deactivate' : 'remoteServer.kill.activate') }}
        </button>
      </div>
    </template>
  </section>
</template>

<script lang="ts" setup>
import { reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { formatDateTime } from '../../i18n/format'
import { callServer, type SwitchScope, type SwitchView } from '../../platform/remoteServer'
import { askConfirm } from '../../resources/confirm'
import ResultNotice from './ResultNotice.vue'
import { useServerResource } from './useServerResource'

const KINDS = ['organization', 'cluster', 'action', 'global'] as const

const emit = defineEmits<{ (e: 'changed'): void }>()
const { t } = useI18n()
const scope = reactive<SwitchScope>({ kind: 'organization', organizationId: '', clusterId: '', actionId: '', actionVersion: 1 })
const reason = ref('')

/** Поля, не относящиеся к выбранному виду, не отправляются */
function selected(): SwitchScope {
  const { kind } = scope
  return {
    kind,
    organizationId: kind === 'global' ? '' : scope.organizationId,
    clusterId: kind === 'cluster' ? scope.clusterId : '',
    actionId: kind === 'action' ? scope.actionId : '',
    actionVersion: kind === 'action' ? Number(scope.actionVersion) || 0 : 0,
  }
}

const { data, result, error, busy, stale, loadedAt, canMutate, load, mutate, resolvePending, reset } = useServerResource<SwitchView>(
  async () => {
    const reply = await callServer('GetKillSwitch', selected())
    return { result: reply.result, data: reply.switch }
  },
  () => emit('changed'),
)
watch(scope, reset)

async function toggle() {
  const current = data.value
  if (!current) return
  const target = selected()
  const active = !current.active
  if (!(await askConfirm(t(active ? 'remoteServer.kill.confirmOn' : 'remoteServer.kill.confirmOff')))) return
  // пока открыт диалог, выбор мог измениться
  if (data.value !== current) return
  await mutate(async () => {
    const reply = await callServer('SetKillSwitch', target, active, current.revision, reason.value)
    return { result: reply.result, data: reply.switch }
  }, async () => {
    const reply = await callServer('ResolveKillSwitch', target, active, current.revision, reason.value)
    return { result: reply.result, data: reply.switch }
  })
}
</script>

<style src="./autonomy.css" scoped></style>
