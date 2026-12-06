// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

/** Экранирование для вставки в HTML (v-html): вывод контейнера недоверенный, поэтому всегда экранируется. */
export function escapeHtml(text: string): string {
  return text
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

const escapeRegExp = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')

/**
 * HTML с подсветкой совпадений искомой строки (без учёта регистра). Совпадения ищутся в ИСХОДНОМ тексте, а каждый
 * кусок экранируется отдельно: если искать в уже экранированном HTML, запрос «lt», «amp», «quot» или «gt» попадал
 * бы внутрь сущностей (&lt;, &amp;, …) и ломал их, а в логе вместо «<» показывался бы литерал «&lt;».
 */
export function highlightMatches(text: string, term: string): string {
  if (!term) return escapeHtml(text)
  const re = new RegExp(escapeRegExp(term), 'gi')
  let out = ''
  let last = 0
  for (const m of text.matchAll(re)) {
    const at = m.index ?? 0
    out += escapeHtml(text.slice(last, at)) + '<mark class="search-highlight">' + escapeHtml(m[0]) + '</mark>'
    last = at + m[0].length
  }
  return out + escapeHtml(text.slice(last))
}
