// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { describe, expect, it } from 'vitest'
import { escapeHtml, highlightMatches } from './logHighlight'

const decode = (s: string) =>
  s.replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, '&')

// Что увидит пользователь. Браузер раскрывает сущности в каждом текстовом узле отдельно, поэтому <mark> посреди
// сущности («&<mark>lt</mark>;») показывается буквально, а не как «<». Узлы получаем, разрезая HTML по тегам <mark>.
const textNodes = (html: string) => html.split(/<\/?mark[^>]*>/)
const visible = (html: string) => textNodes(html).map(decode).join('')

const LOG = `GET /a?x=1&y=2 -> <html lang="en"> it's 39 lt gt amp quot`

describe('highlightMatches', () => {
  it('без запроса — просто экранированный текст', () => {
    expect(highlightMatches(LOG, '')).toBe(escapeHtml(LOG))
  })

  it('подсвечивает совпадения без учёта регистра', () => {
    expect(highlightMatches('Error: error ERROR', 'error'))
      .toBe('<mark class="search-highlight">Error</mark>: <mark class="search-highlight">error</mark> <mark class="search-highlight">ERROR</mark>')
  })

  it('РЕГРЕССИЯ: запрос «amp», «lt», «gt», «quot», «39» не ломает сущности и не меняет видимый текст', () => {
    for (const term of ['amp', 'lt', 'gt', 'quot', '39', '#', ';', '&', '<', '>', '"', "'"]) {
      const html = highlightMatches(LOG, term)
      expect(visible(html), `term ${term}`).toBe(LOG)
      // Ни один текстовый узел не содержит «&», с которой не начинается целая сущность
      for (const node of textNodes(html)) expect(node, `term ${term}`).not.toMatch(/&(?!(amp|lt|gt|quot|#39);)/)
    }
  })

  it('запрос, совпадающий с самим символом, подсвечивает символ, а не его сущность', () => {
    expect(highlightMatches('a<b', '<')).toBe('a<mark class="search-highlight">&lt;</mark>b')
    expect(highlightMatches('a&b', '&')).toBe('a<mark class="search-highlight">&amp;</mark>b')
  })

  it('специальные символы регулярных выражений в запросе — обычный текст', () => {
    expect(highlightMatches('a.b a+b (x)', '.')).toContain('<mark class="search-highlight">.</mark>')
    expect(() => highlightMatches('x', '(')).not.toThrow()
    expect(() => highlightMatches('x', '[a-')).not.toThrow()
  })

  it('XSS: в выводе нет ни одного тега, кроме <mark>', () => {
    const evil = '<img src=x onerror=alert(1)> <script>alert(1)</script> "><svg onload=alert(1)>'
    for (const term of ['', 'img', 'script', 'onerror', '<', 'alert']) {
      const html = highlightMatches(evil, term)
      const tags = html.match(/<[^>]*>/g) ?? []
      expect(tags.every(t => t === '<mark class="search-highlight">' || t === '</mark>'), `term ${term}: ${tags}`).toBe(true)
      expect(visible(html)).toBe(evil)
    }
  })
})
