<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <section class="settings-card" aria-labelledby="desktop-sso-title">
    <div class="settings-card-header">
      <div class="settings-card-header-row">
        <div class="settings-card-header-left">
          <div class="settings-card-icon-wrap purple">
            <svg class="settings-card-icon purple" fill="none" stroke="currentColor" viewBox="0 0 24 24" aria-hidden="true">
              <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2"
                d="M12 15v2m-6 4h12a2 2 0 002-2v-3a2 2 0 00-2-2H6a2 2 0 00-2 2v3a2 2 0 002 2zm10-7V7a4 4 0 00-8 0v5h8z" />
            </svg>
          </div>
          <div>
            <h2 id="desktop-sso-title" class="settings-card-heading">{{ $t('settings.sso.title') }}</h2>
            <p class="settings-card-description">{{ $t('settings.sso.description') }}</p>
          </div>
        </div>
      </div>
    </div>

    <div class="settings-card-body">
      <p v-if="loading" class="settings-hint">{{ $t('settings.sso.loading') }}</p>
      <form v-else class="sso-settings-form" @submit.prevent="save">
        <label class="sso-field">
          <span class="settings-label">{{ $t('settings.sso.issuer') }}</span>
          <input v-model.trim="issuer" class="settings-input" type="url" autocomplete="url" spellcheck="false" />
        </label>
        <label class="sso-field">
          <span class="settings-label">{{ $t('settings.sso.clientId') }}</span>
          <input v-model.trim="clientId" class="settings-input" autocomplete="off" spellcheck="false" />
        </label>
        <div class="sso-fields-grid">
          <label class="sso-field">
            <span class="settings-label">{{ $t('settings.sso.usernameClaim') }}</span>
            <input v-model.trim="usernameClaim" class="settings-input" autocomplete="off" />
          </label>
          <label class="sso-field">
            <span class="settings-label">{{ $t('settings.sso.groupsClaim') }}</span>
            <input v-model.trim="groupsClaim" class="settings-input" autocomplete="off" />
          </label>
        </div>
        <div class="sso-fields-grid">
          <label class="sso-field">
            <span class="settings-label">{{ $t('settings.sso.adminGroups') }}</span>
            <textarea v-model="adminGroups" class="settings-input" rows="2" />
          </label>
          <label class="sso-field">
            <span class="settings-label">{{ $t('settings.sso.operatorGroups') }}</span>
            <textarea v-model="operatorGroups" class="settings-input" rows="2" />
          </label>
        </div>
        <div class="sso-fields-grid">
          <label class="sso-field">
            <span class="settings-label">{{ $t('settings.sso.defaultRole') }}</span>
            <select v-model="defaultRole" class="settings-input">
              <option value="user">{{ $t('settings.sso.roleUser') }}</option>
              <option value="operator">{{ $t('settings.sso.roleOperator') }}</option>
              <option value="admin">{{ $t('settings.sso.roleAdmin') }}</option>
            </select>
          </label>
          <label class="sso-field">
            <span class="settings-label">{{ $t('settings.sso.buttonLabel') }}</span>
            <input v-model.trim="buttonLabel" class="settings-input" maxlength="80" />
          </label>
        </div>

        <div class="sso-help">
          <strong>{{ $t('settings.sso.redirectTitle') }}</strong>
          <code>{{ $t('settings.sso.redirect') }}</code>
          <p>{{ $t('settings.sso.redirectHint') }}</p>
          <p>{{ $t('settings.sso.publicClient') }}</p>
          <p>{{ $t('settings.sso.disabled') }}</p>
        </div>

        <p v-if="error" class="settings-error-text" role="alert">{{ error }}</p>
        <p v-if="saved" class="settings-hint" role="status">{{ $t('settings.sso.saved') }}</p>
        <div class="sso-actions">
          <button type="submit" class="settings-save-btn" :disabled="saving || !canSave">
            {{ $t('settings.sso.save') }}
          </button>
        </div>
      </form>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { callApp } from '../../platform/api'
import { errorText } from '../../composables/errorText'
import { useAuth } from '../../composables/useAuth'

interface DesktopSSOSettings {
  issuer: string
  clientId: string
  usernameClaim: string
  groupsClaim: string
  adminGroups: string[]
  operatorGroups: string[]
  defaultRole: string
  buttonLabel: string
}

const auth = useAuth()
const loading = ref(true)
const saving = ref(false)
const saved = ref(false)
const error = ref('')
const issuer = ref('')
const clientId = ref('')
const usernameClaim = ref('preferred_username')
const groupsClaim = ref('groups')
const adminGroups = ref('')
const operatorGroups = ref('')
const defaultRole = ref('user')
const buttonLabel = ref('')

const canSave = computed(() => issuer.value ? !!clientId.value : !clientId.value)

function parseGroups(value: string): string[] {
  return [...new Set(value.split(/[;,\n]/).map(group => group.trim()).filter(Boolean))]
}

onMounted(async () => {
  try {
    const settings = await callApp('GetDesktopSSOSettings') as DesktopSSOSettings
    issuer.value = settings.issuer ?? ''
    clientId.value = settings.clientId ?? ''
    usernameClaim.value = settings.usernameClaim || 'preferred_username'
    groupsClaim.value = settings.groupsClaim || 'groups'
    adminGroups.value = (settings.adminGroups ?? []).join(', ')
    operatorGroups.value = (settings.operatorGroups ?? []).join(', ')
    defaultRole.value = settings.defaultRole || 'user'
    buttonLabel.value = settings.buttonLabel ?? ''
  } catch (e) {
    error.value = errorText(e)
  } finally {
    loading.value = false
  }
})

async function save() {
  if (saving.value || !canSave.value) return
  saving.value = true
  saved.value = false
  error.value = ''
  try {
    await callApp('SaveDesktopSSOSettings', {
      issuer: issuer.value,
      clientId: clientId.value,
      usernameClaim: usernameClaim.value,
      groupsClaim: groupsClaim.value,
      adminGroups: parseGroups(adminGroups.value),
      operatorGroups: parseGroups(operatorGroups.value),
      defaultRole: defaultRole.value,
      buttonLabel: buttonLabel.value,
    })
    await auth.refreshSSO()
    saved.value = true
  } catch (e) {
    error.value = errorText(e)
  } finally {
    saving.value = false
  }
}
</script>

<style scoped>
.sso-settings-form { display: grid; gap: 14px; }
.sso-field { display: grid; gap: 6px; min-width: 0; }
.sso-fields-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 14px; }
.sso-field textarea { resize: vertical; }
.sso-help { display: grid; gap: 6px; color: var(--text-soft); font-size: 12px; }
.sso-help code { width: fit-content; padding: 5px 8px; border-radius: 6px; background: var(--panel-deep); color: var(--text); }
.sso-help p { margin: 0; }
.sso-actions { display: flex; justify-content: flex-end; }
@media (max-width: 640px) { .sso-fields-grid { grid-template-columns: 1fr; } }
</style>
