<!-- Copyright 2026 The Kubron Authors -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
<template>
  <fieldset class="schema-editor">
    <legend>{{ label }}</legend>

    <template v-if="schema.type === 'object'">
      <div v-for="(child, key) in schema.properties ?? {}" :key="key" class="schema-property">
        <label v-if="!required.has(key)" class="schema-optional">
          <input type="checkbox" :checked="hasValue(key)" @change="toggleOptional(key, checked($event))" />
          <span>{{ t('autonomous.plans.includeOptional', { field: key }) }}</span>
        </label>
        <SchemaInputEditor
          v-if="required.has(key) || hasValue(key)"
          :schema="child"
          :model-value="objectValue[key]"
          :label="key"
          @update:model-value="updateObjectField(key, $event)"
        />
      </div>
    </template>

    <template v-else-if="schema.type === 'array' && schema.items">
      <div v-for="(item, index) in arrayValue" :key="index" class="schema-array-item">
        <SchemaInputEditor
          :schema="schema.items"
          :model-value="item"
          :label="`${label} [${index + 1}]`"
          @update:model-value="updateArrayItem(index, $event)"
        />
        <button class="btn btn-sm btn-secondary" type="button"
          :disabled="arrayValue.length <= (schema.minItems ?? 0)"
          @click="removeArrayItem(index)">{{ t('autonomous.plans.removeItem') }}</button>
      </div>
      <button class="btn btn-sm btn-secondary" type="button"
        :disabled="schema.maxItems !== undefined && arrayValue.length >= schema.maxItems"
        @click="addArrayItem">{{ t('autonomous.plans.addItem') }}</button>
    </template>

    <label v-else-if="schema.enum?.length" class="schema-field">
      <span>{{ label }}</span>
      <select class="form-input" :value="String(modelValue ?? schema.enum?.[0] ?? '')" @change="updateString($event)">
        <option v-for="choice in schema.enum" :key="choice" :value="choice">{{ choice }}</option>
      </select>
    </label>

    <label v-else-if="schema.type === 'boolean'" class="schema-check">
      <input type="checkbox" :checked="Boolean(modelValue)" @change="emit('update:modelValue', checked($event))" />
      <span>{{ label }}</span>
    </label>

    <label v-else-if="schema.type === 'integer' || schema.type === 'number'" class="schema-field">
      <span>{{ label }}</span>
      <input class="form-input" type="number" :step="schema.type === 'integer' ? 1 : 'any'"
        :min="schema.minimum" :max="schema.maximum"
        :value="Number(modelValue ?? schema.minimum ?? 0)" @input="updateNumber($event)" />
    </label>

    <label v-else class="schema-field">
      <span>{{ label }}</span>
      <input class="form-input" type="text" :minlength="schema.minLength" :maxlength="schema.maxLength"
        :value="String(modelValue ?? '')" @input="updateString($event)" />
    </label>
  </fieldset>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { schemaInputTemplate } from './planEditor'

defineOptions({ name: 'SchemaInputEditor' })

interface InputSchema {
  type: string
  properties?: Record<string, InputSchema>
  required?: string[]
  items?: InputSchema
  enum?: string[]
  minimum?: number
  maximum?: number
  minLength?: number
  maxLength?: number
  minItems?: number
  maxItems?: number
  hasDefault?: boolean
  default?: unknown
  version: number
}

const props = defineProps<{ schema: InputSchema; modelValue: unknown; label: string }>()
const emit = defineEmits<{ (event: 'update:modelValue', value: unknown): void }>()
const { t } = useI18n()
const required = computed(() => new Set(props.schema.required ?? []))
const objectValue = computed(() => props.modelValue && typeof props.modelValue === 'object' && !Array.isArray(props.modelValue)
  ? props.modelValue as Record<string, unknown> : {})
const arrayValue = computed(() => Array.isArray(props.modelValue) ? props.modelValue : [])

function hasValue(key: string) { return Object.prototype.hasOwnProperty.call(objectValue.value, key) }
function checked(event: Event) { return (event.target as HTMLInputElement).checked }
function updateString(event: Event) { emit('update:modelValue', (event.target as HTMLInputElement).value) }
function updateNumber(event: Event) {
  const raw = (event.target as HTMLInputElement).value
  if (raw === '') return
  const value = Number(raw)
  if (Number.isFinite(value)) emit('update:modelValue', props.schema.type === 'integer' ? Math.trunc(value) : value)
}
function updateObjectField(key: string, value: unknown) {
  emit('update:modelValue', { ...objectValue.value, [key]: value })
}
function toggleOptional(key: string, include: boolean) {
  const next = { ...objectValue.value }
  if (include) next[key] = schemaInputTemplate(props.schema.properties![key])
  else delete next[key]
  emit('update:modelValue', next)
}
function updateArrayItem(index: number, value: unknown) {
  const next = [...arrayValue.value]
  next[index] = value
  emit('update:modelValue', next)
}
function removeArrayItem(index: number) {
  emit('update:modelValue', arrayValue.value.filter((_, itemIndex) => itemIndex !== index))
}
function addArrayItem() {
  if (!props.schema.items || (props.schema.maxItems !== undefined && arrayValue.value.length >= props.schema.maxItems)) return
  emit('update:modelValue', [...arrayValue.value, schemaInputTemplate(props.schema.items)])
}
</script>

<style scoped>
.schema-editor { min-width: 0; margin: .45rem 0; padding: .65rem; border: 1px solid var(--border-color); border-radius: .4rem; }
.schema-editor legend { padding: 0 .25rem; font-weight: 600; overflow-wrap: anywhere; }
.schema-property { margin: .35rem 0; }
.schema-field { display: grid; gap: .3rem; margin: .45rem 0; }
.schema-check, .schema-optional { display: flex; align-items: center; gap: .5rem; margin: .45rem 0; }
.schema-optional { color: var(--text-muted); font-size: .9rem; }
.schema-array-item { display: flex; align-items: flex-start; gap: .5rem; margin: .5rem 0; }
.schema-array-item > .schema-editor { flex: 1; }
</style>
