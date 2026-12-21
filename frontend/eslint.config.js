// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import js from '@eslint/js'
import { defineConfig } from 'eslint/config'
import globals from 'globals'
import tseslint from 'typescript-eslint'
import pluginVue from 'eslint-plugin-vue'

export default defineConfig(
  // wailsjs генерируется Wails, dist собирает Vite
  { ignores: ['dist/**', 'wailsjs/**', 'node_modules/**', 'playwright-report/**', 'test-results/**'] },
  js.configs.recommended,
  tseslint.configs.recommended,
  pluginVue.configs['flat/essential'],
  {
    files: ['**/*.vue'],
    languageOptions: { parserOptions: { parser: tseslint.parser } },
  },
  {
    languageOptions: { globals: { ...globals.browser } },
    rules: {
      // any в коде много (динамические определения ресурсов, привязки Wails); новые видны как предупреждения
      '@typescript-eslint/no-explicit-any': 'warn',
      // Переменные и параметры с префиксом _ намеренно не используются
      '@typescript-eslint/no-unused-vars': ['error', { argsIgnorePattern: '^_', varsIgnorePattern: '^_', caughtErrors: 'none' }],
      // {} как значение по умолчанию параметра типа и в заглушке для .vue (vite-env.d.ts)
      '@typescript-eslint/no-empty-object-type': ['error', { allowObjectTypes: 'always' }],
      'vue/multi-word-component-names': ['error', { ignores: ['Sidebar', 'Sparkline'] }],
    },
  },
  {
    // Реестр ресурсов типизирован без any (см. resources/types.ts): новые any не допускаются
    files: ['src/resources/**/*.ts'],
    rules: { '@typescript-eslint/no-explicit-any': 'error' },
  },
  {
    // Состояние вкладки хранится в объекте tab, который приходит свойством (TabbedPanel); перенос состояния
    // в хранилище вне задач линтера
    files: ['src/components/utils/*.vue'],
    rules: { 'vue/no-mutating-props': ['warn', { shallowOnly: false }] },
  },
)
