<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <div class="server-view">
    <h2>{{ $t('remoteServer.title') }}</h2>
    <p class="hint">{{ $t('remoteServer.subtitle') }}</p>
    <p v-if="error" class="notice notice-bad" role="alert">{{ error }}</p>

    <section v-if="status" class="panel" aria-labelledby="server-connection">
      <h3 id="server-connection">{{ $t('remoteServer.connection.title') }}</h3>
      <p class="notice" :class="status.state === 'signed_in' ? 'notice-ok' : 'notice-pending'" data-testid="server-state">
        {{ $t(`remoteServer.connection.state.${status.state}`) }}
        <template v-if="status.persistence === 'memory'"> {{ $t('remoteServer.connection.memoryOnly') }}</template>
      </p>
      <form @submit.prevent="save">
        <fieldset class="fields" :disabled="busy">
          <label>{{ $t('remoteServer.connection.serverUrl') }}
            <input v-model="form.serverUrl" class="form-input" type="url" required placeholder="https://" />
          </label>
          <label>{{ $t('remoteServer.connection.issuer') }}<input v-model="form.issuer" class="form-input" type="url" required /></label>
          <label>{{ $t('remoteServer.connection.clientId') }}<input v-model="form.clientId" class="form-input" required /></label>
          <label>{{ $t('remoteServer.connection.audience') }}<input v-model="form.audience" class="form-input" required /></label>
          <label>{{ $t('remoteServer.connection.audienceParameter') }}
            <select v-model="form.audienceParameter" class="form-input">
              <option value="scope">scope</option>
              <option value="audience">audience</option>
              <option value="resource">resource</option>
            </select>
          </label>
          <label>{{ $t('remoteServer.connection.scopes') }}<input v-model="scopes" class="form-input" /></label>
        </fieldset>
        <label v-if="origin" class="check">
          <input v-model="confirmed" type="checkbox" />
          <span>{{ $t('remoteServer.connection.confirm', { origin }) }}</span>
        </label>
        <div class="actions">
          <button class="btn" type="submit" :disabled="busy || !confirmed">{{ $t('remoteServer.connection.save') }}</button>
          <button v-if="status.state === 'signed_out' || status.state === 'reauth_required'" class="btn btn-secondary"
            type="button" :disabled="busy" @click="signIn">{{ $t('remoteServer.connection.signIn') }}</button>
          <button v-if="signingIn" class="btn btn-secondary" type="button" @click="cancel">
            {{ $t('remoteServer.connection.cancel') }}
          </button>
          <button v-if="status.state === 'signed_in' || status.state === 'reauth_required'" class="btn btn-secondary"
            type="button" :disabled="busy" @click="signOut">{{ $t('remoteServer.connection.signOut') }}</button>
        </div>
      </form>
    </section>

    <template v-if="status?.state === 'signed_in'">
      <p v-if="!status.verified" class="notice notice-pending">{{ $t('remoteServer.unverified') }}</p>
      <!-- ключ: смена сервера или входа сбрасывает всё прочитанное -->
      <div :key="session">
        <SourcesPanel @changed="refresh" />
        <ConfigurationPanel />
        <KillSwitchPanel @changed="refresh" />
        <RolloutPanel @changed="refresh" />
        <RunsPanel />
        <ParentObservationPanel />
      </div>
    </template>

    <section class="panel" aria-labelledby="server-missing">
      <h3 id="server-missing">{{ $t('remoteServer.missing.title') }}</h3>
      <ul class="rows">
        <li v-for="item in MISSING" :key="item">{{ $t(`remoteServer.missing.${item}`) }}</li>
      </ul>
    </section>
  </div>
</template>

<script lang="ts" setup>
import { onMounted, reactive, ref, watch } from 'vue'
import KillSwitchPanel from '../autonomy/KillSwitchPanel.vue'
import RolloutPanel from '../autonomy/RolloutPanel.vue'
import RunsPanel from '../autonomy/RunsPanel.vue'
import ParentObservationPanel from '../autonomy/ParentObservationPanel.vue'
import ConfigurationPanel from '../autonomy/ConfigurationPanel.vue'
import SourcesPanel from '../autonomy/SourcesPanel.vue'
import { errorText } from '../../composables/errorText'
import { callServer, type Connection, type ServerStatus } from '../../platform/remoteServer'

/** Нет server API (Lane D/E): показывается явно, формы-заглушки не создаются */
const MISSING = ['configurationWrites'] as const

const status = ref<ServerStatus>()
const form = reactive<Connection>({ serverUrl: '', issuer: '', clientId: '', audience: '', audienceParameter: 'scope', scopes: [] })
const scopes = ref('openid offline_access')
const origin = ref('')
const confirmed = ref(false)
const busy = ref(false)
const signingIn = ref(false)
const error = ref('')
const session = ref(0)

watch(() => form.serverUrl, async url => {
  confirmed.value = false
  origin.value = ''
  try {
    const canonical = await callServer('CanonicalOrigin', url)
    if (url === form.serverUrl) origin.value = canonical
  } catch { /* неполный или недопустимый адрес: подтверждать нечего */ }
})

async function refresh() {
  try {
    status.value = await callServer('Status')
  } catch (e) {
    status.value = undefined
    error.value = errorText(e)
  }
}

async function act(task: () => Promise<unknown>) {
  busy.value = true
  error.value = ''
  try {
    await task()
    session.value++
  } catch (e) {
    error.value = errorText(e)
  } finally {
    busy.value = false
    await refresh()
  }
}

const save = () => act(async () => {
  await callServer('SaveConnection', { ...form, scopes: scopes.value.split(/\s+/).filter(Boolean) }, origin.value)
})

const signIn = () => act(async () => {
  signingIn.value = true
  try {
    await callServer('SignIn')
  } finally {
    signingIn.value = false
  }
})

const cancel = () => callServer('CancelSignIn').catch(e => { error.value = errorText(e) })
const signOut = () => act(() => callServer('SignOut'))

onMounted(async () => {
  await refresh()
  const saved = status.value?.connection
  if (saved?.serverUrl) {
    Object.assign(form, saved)
    scopes.value = (saved.scopes ?? []).join(' ')
  }
})
</script>

<style src="../autonomy/autonomy.css" scoped></style>
