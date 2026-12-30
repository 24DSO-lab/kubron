<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <section class="credential-provisioning">
    <h3>{{ t('technicalIdentities.credentialSetup.title') }}</h3>
    <p class="identity-sub">{{ t('technicalIdentities.credentialSetup.hint') }}</p>
    <div v-for="binding in bindings" :key="binding.id" class="credential-binding-row">
      <div><strong>{{ clusterName(binding.clusterId) }}</strong><small>{{ bindingState(binding.state) }} · r{{ binding.revision }}</small></div>
      <button class="btn" type="button" :disabled="busy" @click="begin(binding)">{{ busy && binding.id === pendingBindingId ? t('technicalIdentities.credentialSetup.loading') : binding.state === 'active' ? t('technicalIdentities.credentialSetup.rotate') : t('technicalIdentities.credentialSetup.setup') }}</button>
    </div>
    <p v-if="error && !challenge" class="provisioning-error" role="alert">{{ error }}</p>
    <ChallengeDialog v-if="challenge" :challenge="challenge" :busy="busy" :error="error" :attempt="attempt"
      :remaining-sec="remainingSec" :expired="expired" @submit="answer" @cancel="cancel" @restart="restart" @open-url="openURL" />
  </section>
</template>
<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { callApp } from '../../platform/api'
import { errorText } from '../../composables/errorText'
import { useNotifications } from '../../composables/useNotifications'
import { useClusters } from '../../composables/useClusters'
import ChallengeDialog from './ChallengeDialog.vue'
import type { Challenge, ChallengeValues } from '../../types/credential'

interface PrincipalRef { Kind: string; ID: string; OrgID: string; TeamID: string }
interface Binding { id: string; clusterId: string; state: 'pending' | 'active' | 'revoked'; revision: number }
interface Session { sessionId: string; eventId: string; principalId: string; principalRevision: number; clusterId: string; bindingId: string; bindingRevision: number }
interface ProvisioningResult { session: Session; challenge?: Challenge; complete: boolean }
const props = defineProps<{ principal: PrincipalRef; bindings: Binding[] }>()
const emit = defineEmits<{ (e: 'changed'): void }>()
const { t } = useI18n()
const notifications = useNotifications()
const { clusters } = useClusters()
const session = ref<Session | null>(null)
const binding = ref<Binding | null>(null)
const challenge = ref<Challenge | null>(null)
const busy = ref(false)
const pendingBindingId = ref('')
const error = ref('')
const attempt = ref(0)
const now = ref(Date.now())
let pollTimer: number | undefined
let clockTimer: number | undefined
const remainingSec = computed(() => challenge.value ? Math.max(0, Math.ceil((Date.parse(challenge.value.expiresAt) - now.value) / 1000)) : 0)
const expired = computed(() => !!challenge.value && remainingSec.value <= 0)
function clusterName(id: string) { return clusters.value.find(c => c.id === id)?.displayName ?? id }
function bindingState(state: Binding['state']) {
  if (state === 'active') return t('technicalIdentities.bindingActive')
  if (state === 'revoked') return t('technicalIdentities.bindingRevoked')
  return t('technicalIdentities.bindingPending')
}
function clearTimers() {
  if (pollTimer !== undefined) window.clearInterval(pollTimer)
  if (clockTimer !== undefined) window.clearInterval(clockTimer)
  pollTimer = undefined; clockTimer = undefined
}
function showChallenge(next: Challenge | undefined) {
  clearTimers()
  challenge.value = next ?? null
  if (!next) return
  clockTimer = window.setInterval(() => { now.value = Date.now() }, 1000)
  if (next.poll) pollTimer = window.setInterval(() => { void poll() }, Math.max(1, next.intervalSec || 5) * 1000)
}
async function handleResult(result: ProvisioningResult) {
  session.value = result.session
  if (result.complete || !result.challenge) {
    showChallenge(undefined)
    session.value = null
    notifications.notifySuccess(t('technicalIdentities.credentialSetup.complete'))
    emit('changed')
    return
  }
  showChallenge(result.challenge)
}
async function begin(item: Binding) {
  if (busy.value || session.value || challenge.value) return
  binding.value = item; pendingBindingId.value = item.id; busy.value = true; error.value = ''; attempt.value = 0
  try {
    const result = await callApp('BeginDesktopPrincipalCredentialProvisioning', props.principal.ID, item.clusterId) as unknown as ProvisioningResult
    await handleResult(result)
  } catch (e) { error.value = errorText(e) } finally { busy.value = false; pendingBindingId.value = '' }
}
async function answer(values: ChallengeValues) {
  if (busy.value || !session.value || !challenge.value) return
  busy.value = true; error.value = ''
  try {
    const result = await callApp('AnswerDesktopPrincipalCredentialProvisioning', session.value.sessionId, session.value.eventId, session.value.principalId, session.value.principalRevision, session.value.clusterId, session.value.bindingId, session.value.bindingRevision, challenge.value.id, values) as unknown as ProvisioningResult
    attempt.value++
    await handleResult(result)
  } catch (e) { attempt.value++; error.value = errorText(e) } finally { busy.value = false }
}
async function poll() {
  if (!session.value || !challenge.value || busy.value || expired.value) return
  busy.value = true
  try {
    const result = await callApp('PollDesktopPrincipalCredentialProvisioning', session.value.sessionId, session.value.eventId, session.value.principalId, session.value.principalRevision, session.value.clusterId, session.value.bindingId, session.value.bindingRevision, challenge.value.id) as unknown as ProvisioningResult
    await handleResult(result)
  } catch (e) { error.value = errorText(e) } finally { busy.value = false }
}
async function cancel() {
  if (busy.value) return
  if (session.value && challenge.value) {
    busy.value = true
    error.value = ''
    try { await callApp('CancelDesktopPrincipalCredentialProvisioning', session.value.sessionId, session.value.eventId, session.value.principalId, session.value.principalRevision, session.value.clusterId, session.value.bindingId, session.value.bindingRevision, challenge.value.id) }
    catch (e) { error.value = errorText(e); busy.value = false; return }
    busy.value = false
  }
  clearTimers(); challenge.value = null; session.value = null
}
async function restart() {
  const current = binding.value
  await cancel()
  if (current) await begin(current)
}
async function openURL(url: string) {
  try { await callApp('OpenBrowserURL', url) } catch (e) { error.value = errorText(e) }
}
onBeforeUnmount(() => {
  if (session.value && challenge.value) {
    void callApp('CancelDesktopPrincipalCredentialProvisioning', session.value.sessionId, session.value.eventId, session.value.principalId, session.value.principalRevision, session.value.clusterId, session.value.bindingId, session.value.bindingRevision, challenge.value.id).catch(() => undefined)
  }
  clearTimers(); challenge.value = null; session.value = null
})
</script>
<style scoped>
.credential-provisioning{margin-top:22px;padding-top:18px;border-top:1px dashed var(--border)}.credential-provisioning h3{margin:0 0 6px;font-size:14px}.credential-binding-row{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:10px 0;border-bottom:1px solid var(--border)}.credential-binding-row>div{display:flex;flex-direction:column;gap:4px}.credential-binding-row small{color:var(--text-muted)}.provisioning-error{color:var(--danger,#c33);margin:10px 0}@media(max-width:600px){.credential-binding-row{align-items:flex-start;flex-direction:column}}
</style>
