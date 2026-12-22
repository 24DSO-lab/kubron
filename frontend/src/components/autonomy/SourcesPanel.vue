<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <section class="panel" aria-labelledby="server-sources">
    <h3 id="server-sources">{{ $t('remoteServer.sources.title') }}</h3>
    <div class="actions">
      <button class="btn btn-secondary" type="button" :disabled="busy" @click="load">{{ $t('remoteServer.read') }}</button>
      <button v-if="result === 'unknown'" class="btn btn-secondary" type="button" :disabled="busy" @click="resolvePending">{{ $t('remoteServer.resolveUnknown') }}</button>
    </div>
    <ResultNotice :result="result" :error="error" :stale="stale" :loaded-at="loadedAt" />
    <p v-if="data && !data.length" class="hint">{{ $t('remoteServer.sources.empty') }}</p>
    <ul v-if="data?.length" class="rows">
      <li v-for="s in data" :key="s.keyId">
        <strong>{{ s.id }}</strong> — {{ $t(`remoteServer.sources.state.${s.state}`) }}
        <dl>
          <dt>{{ $t('remoteServer.sources.type') }}</dt><dd>{{ s.sourceType }}</dd>
          <dt>{{ $t('remoteServer.sources.keyId') }}</dt><dd>{{ s.keyId }}</dd>
          <dt>{{ $t('remoteServer.sources.principal') }}</dt><dd>{{ s.principalId }}</dd>
          <dt>{{ $t('remoteServer.organizationId') }}</dt><dd>{{ s.organizationId }}</dd>
          <dt>{{ $t('remoteServer.sources.events') }}</dt><dd>{{ s.events.join(', ') }}</dd>
          <dt>{{ $t('remoteServer.sources.actions') }}</dt><dd>{{ s.actions.join(', ') }}</dd>
          <dt>{{ $t('remoteServer.revision') }}</dt><dd>{{ s.revision }}</dd>
        </dl>
        <div v-if="s.state !== 'revoked'" class="actions">
          <button class="btn btn-sm btn-secondary" type="button" :disabled="!canMutate"
            @click="change(s, s.state === 'enabled' ? 'disabled' : 'enabled')">
            {{ $t(s.state === 'enabled' ? 'remoteServer.sources.disable' : 'remoteServer.sources.enable') }}
          </button>
          <button class="btn btn-sm btn-danger" type="button" :disabled="!canMutate" @click="change(s, 'revoked')">
            {{ $t('remoteServer.sources.revoke') }}
          </button>
        </div>
      </li>
    </ul>
  </section>
</template>

<script lang="ts" setup>
import { useI18n } from 'vue-i18n'
import { callServer, type SourceView } from '../../platform/remoteServer'
import { askConfirm } from '../../resources/confirm'
import ResultNotice from './ResultNotice.vue'
import { useServerResource } from './useServerResource'

const emit = defineEmits<{ (e: 'changed'): void }>()
const { t } = useI18n()
const { data, result, error, busy, stale, loadedAt, canMutate, load, mutate, resolvePending } = useServerResource<SourceView[]>(
  async () => {
    const reply = await callServer('ListTriggerSources')
    return { result: reply.result, data: reply.sources }
  },
  () => emit('changed'),
)

async function change(source: SourceView, state: SourceView['state']) {
  if (!(await askConfirm(t(`remoteServer.sources.confirm.${state}`, { id: source.id })))) return
  await mutate(async () => {
    const reply = await callServer('SetTriggerSourceState', source.keyId, state, source.revision)
    const next = reply.source
    return { result: reply.result, data: next && data.value?.map(s => (s.keyId === next.keyId ? next : s)) }
  }, async () => {
    const reply = await callServer('ResolveTriggerSourceState', source.keyId, state, source.revision)
    const next = reply.source
    return { result: reply.result, data: next && data.value?.map(s => (s.keyId === next.keyId ? next : s)) }
  })
}
</script>

<style src="./autonomy.css" scoped></style>
