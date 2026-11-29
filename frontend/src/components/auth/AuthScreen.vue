<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <div class="auth-screen">
    <div class="auth-lang"><LanguageSwitcher /></div>
    <div class="auth-card">
      <img src="../../assets/images/logo.svg" alt="Kubron" class="auth-logo" />

      <!-- Загрузка -->
      <p v-if="mode === 'loading'" class="auth-hint">{{ $t('auth.loading') }}</p>

      <!-- Критическая ошибка хранилища пользователей: входить нельзя -->
      <template v-else-if="mode === 'fatal'">
        <h1>{{ $t('auth.fatal.title') }}</h1>
        <p class="auth-error" role="alert">{{ auth.fatalError.value }}</p>
        <i18n-t keypath="auth.fatal.hint" tag="p" class="auth-hint">
          <template #file><code>~/.kubron/users.json</code></template>
        </i18n-t>
      </template>

      <!-- Первый запуск -->
      <template v-else-if="mode === 'setup'">
        <h1>{{ $t('auth.setup.title') }}</h1>
        <p class="auth-hint">{{ $t('auth.setup.hint') }}</p>
        <form class="auth-form" @submit.prevent="submitSetup" autocomplete="off">
          <label v-if="auth.setupTokenRequired.value" class="auth-field">
            <span>{{ $t('auth.setup.token') }}</span>
            <input v-model="setupToken" type="password" autocomplete="off" spellcheck="false" :disabled="busy" required />
            <small>{{ $t('auth.setup.tokenHint') }}</small>
          </label>
          <label class="auth-field">
            <span>{{ $t('auth.fields.username') }}</span>
            <input ref="firstInput" v-model="username" autocomplete="username" :disabled="busy" required />
            <small>{{ $t('auth.setup.usernameHint') }}</small>
          </label>
          <label class="auth-field">
            <span>{{ $t('auth.fields.password') }}</span>
            <input v-model="password" type="password" autocomplete="new-password" :disabled="busy" required />
            <small>{{ $t('auth.fields.minLength', { min: MIN_PASSWORD }) }}</small>
          </label>
          <label class="auth-field">
            <span>{{ $t('auth.fields.confirmPassword') }}</span>
            <input v-model="confirm" type="password" autocomplete="new-password" :disabled="busy" required />
          </label>
          <p v-if="error" class="auth-error" role="alert">{{ error }}</p>
          <div class="auth-actions">
            <button class="auth-submit" type="submit"
              :disabled="busy || !username || !password || !confirm || (auth.setupTokenRequired.value && !setupToken)">
              {{ busy ? $t('auth.setup.submitting') : $t('auth.setup.submit') }}
            </button>
          </div>
        </form>
      </template>

      <!-- Вход -->
      <template v-else-if="mode === 'login'">
        <h1>{{ $t('auth.login.title') }}</h1>
        <p v-if="auth.notice.value" class="auth-notice" role="status">{{ auth.notice.value }}</p>
        <p v-if="ssoErrorKey" class="auth-error" role="alert">{{ $t(ssoErrorKey) }}</p>
        <div v-if="auth.sso.value?.enabled" class="auth-sso">
          <button ref="ssoButton" class="auth-sso-button" type="button" :disabled="busy" @click="beginSSO">
            {{ busy ? $t('auth.login.ssoRedirecting') : (auth.sso.value.label || $t('auth.login.sso')) }}
          </button>
          <button
            v-if="busy && !auth.sso.value.loginUrl"
            class="auth-link"
            type="button"
            @click="cancelSSO"
          >{{ $t('auth.login.ssoCancel') }}</button>
          <div v-if="!auth.sso.value.localLoginDisabled" class="auth-sso-divider">
            <span>{{ $t('auth.login.or') }}</span>
          </div>
        </div>
        <form v-if="!auth.sso.value?.localLoginDisabled" class="auth-form" @submit.prevent="submitLogin">
          <label class="auth-field">
            <span>{{ $t('auth.fields.username') }}</span>
            <input ref="firstInput" v-model="username" autocomplete="username" :disabled="busy" required />
          </label>
          <label class="auth-field">
            <span>{{ $t('auth.fields.password') }}</span>
            <input v-model="password" type="password" autocomplete="current-password" :disabled="busy" required />
          </label>
          <p v-if="error" class="auth-error" role="alert">{{ error }}</p>
          <div class="auth-actions">
            <button class="auth-submit" type="submit" :disabled="busy || !username || !password">
              {{ busy ? $t('auth.login.submitting') : $t('auth.login.submit') }}
            </button>
          </div>
        </form>
      </template>

      <!-- Обязательная смена временного пароля -->
      <template v-else-if="mode === 'change-password'">
        <h1>{{ $t('auth.forced.title') }}</h1>
        <p class="auth-hint">{{ $t('auth.forced.hint') }}</p>
        <ChangePasswordForm>
          <template #secondary>
            <button class="auth-link" type="button" @click="auth.logout()">{{ $t('auth.menu.logout') }}</button>
          </template>
        </ChangePasswordForm>
      </template>
    </div>
  </div>
</template>

<script lang="ts" setup>
import { nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { errorText } from '../../composables/errorText'
import { ssoErrorMessageKey } from '../../composables/ssoLogin'
import { useAuth } from '../../composables/useAuth'
import LanguageSwitcher from '../LanguageSwitcher.vue'
import ChangePasswordForm from './ChangePasswordForm.vue'
import { MIN_PASSWORD } from './constants'

const props = defineProps<{ mode: 'loading' | 'fatal' | 'setup' | 'login' | 'change-password' }>()

const { t } = useI18n()
const auth = useAuth()
const username = ref('')
const password = ref('')
const confirm = ref('')
const setupToken = ref('')
const busy = ref(false)
const error = ref('')
const firstInput = ref<HTMLInputElement | null>(null)
const ssoButton = ref<HTMLButtonElement | null>(null)
const ssoErrorKey = ref('')

// Ошибки и поля не переходят между режимами; фокус — на первое поле
watch(
  () => props.mode,
  async () => {
    error.value = ''
    password.value = ''
    confirm.value = ''
    setupToken.value = ''
    await nextTick()
    if (props.mode === 'login') {
      consumeSSOError()
      if (auth.sso.value?.enabled) ssoButton.value?.focus()
      else firstInput.value?.focus()
    } else {
      firstInput.value?.focus()
    }
  },
  { immediate: true },
)

function consumeSSOError() {
  const url = new URL(window.location.href)
  const values = url.searchParams.getAll('sso_error')
  if (values.length > 0) {
    ssoErrorKey.value = values.length === 1 ? ssoErrorMessageKey(values[0]) : ''
    url.searchParams.delete('sso_error')
    window.history.replaceState(window.history.state, '', `${url.pathname}${url.search}${url.hash}`)
  }
}

let ssoCancelRequested = false

// Returning with "Back" from the identity provider restores this page from the back/forward cache with
// the redirect state frozen; without this the SSO button would stay disabled until a reload.
function onPageShow(event: PageTransitionEvent) {
  if (event.persisted) busy.value = false
}
onMounted(() => window.addEventListener('pageshow', onPageShow))
onBeforeUnmount(() => window.removeEventListener('pageshow', onPageShow))

async function beginSSO() {
  const sso = auth.sso.value
  if (!sso?.enabled || busy.value) return
  error.value = ''
  if (sso.loginUrl) {
    busy.value = true
    window.location.assign(sso.loginUrl)
    return
  }
  busy.value = true
  ssoCancelRequested = false
  try {
    await auth.loginSSO()
  } catch (e) {
    if (!ssoCancelRequested) error.value = errorText(e)
  } finally {
    busy.value = false
    ssoCancelRequested = false
  }
}

async function cancelSSO() {
  ssoCancelRequested = true
  try {
    await auth.cancelSSOLogin()
  } catch {
    // The active LoginSSO call reports its own result.
  }
}

async function submitSetup() {
  error.value = ''
  if (password.value.length < MIN_PASSWORD) {
    error.value = t('auth.errors.passwordTooShort', { min: MIN_PASSWORD })
    return
  }
  if (password.value !== confirm.value) {
    error.value = t('auth.errors.passwordMismatch')
    return
  }
  await run(() => auth.setup(username.value, password.value, setupToken.value))
}

async function submitLogin() {
  error.value = ''
  await run(() => auth.login(username.value, password.value))
}

async function run(fn: () => Promise<void>) {
  busy.value = true
  try {
    await fn()
  } catch (e) {
    error.value = errorText(e)
    password.value = ''
    confirm.value = ''
  } finally {
    busy.value = false
  }
}
</script>


<style scoped>
.auth-screen {
  position: fixed;
  inset: 0;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px;
  background:
    radial-gradient(900px 500px at 15% -10%, rgba(var(--accent-rgb), 0.14), transparent 60%),
    radial-gradient(700px 420px at 100% 110%, rgba(203, 166, 247, 0.10), transparent 60%),
    var(--bg-crust);
  overflow: auto;
}
.auth-card {
  width: 100%;
  max-width: 400px;
  padding: 32px 32px 28px;
  background: var(--bg-sunken);
  border: 1px solid var(--surface-0);
  border-radius: 16px;
  box-shadow: 0 24px 60px rgba(0, 0, 0, 0.45);
  text-align: center;
}
.auth-lang { position: absolute; top: 16px; right: 16px; }
.auth-logo {
  height: 23px; margin: 5px 0 25px;
  box-sizing: content-box;
  border-radius: 9px; background: var(--logo-plate);
}
:root[data-theme='light'] .auth-logo { padding: 4px 8px; margin: 1px 0 21px; }
h1 { margin: 0 0 8px; font-size: 20px; font-weight: 700; color: var(--text); }
.auth-hint { margin: 0 0 18px; font-size: 13px; line-height: 1.5; color: var(--text-muted); }
.auth-hint code { background: var(--bg-crust); padding: 1px 5px; border-radius: 4px; color: var(--text); }
.auth-card > .auth-error { text-align: left; margin-bottom: 14px; }
</style>
