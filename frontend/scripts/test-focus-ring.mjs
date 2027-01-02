// Guards the keyboard focus ring against component styles that clear box-shadow.
import test from 'node:test'
import assert from 'node:assert/strict'
import path from 'node:path'
import { readStyleSources } from './read-style-sources.mjs'

const stylesDir = path.resolve(import.meta.dirname, '..', 'src', 'styles')

function blocks(css) {
  return [...css.matchAll(/([^{}]+)\{([^{}]+)\}/g)].map((match, index) => ({
    index,
    selectors: match[1].split(',').map((selector) => selector.trim()),
    body: match[2],
  }))
}

test('a selected sidebar nav item keeps the focus ring when focused by keyboard', () => {
  const css = readStyleSources(stylesDir).combined.replace(/\/\*[\s\S]*?\*\//g, '')
  const all = blocks(css)
  const state = '(?:aria-selected="true"|aria-current="page")'

  const ring = all.find(
    (block) =>
      block.selectors.some((selector) => new RegExp(`^\\.sidebar \\.nav-item\\[${state}\\]:focus-visible$`).test(selector)) &&
      /box-shadow\s*:\s*var\(--focus-ring\)/.test(block.body),
  )
  assert.ok(ring, 'no :focus-visible rule restores the focus ring on a selected sidebar nav item')

  const clears = all.filter(
    (block) =>
      block.selectors.some((selector) => new RegExp(`^\\.sidebar \\.nav-item\\[${state}\\]$`).test(selector)) &&
      /box-shadow\s*:\s*none/.test(block.body),
  )
  assert.ok(clears.length > 0, 'expected a selected-state rule that clears box-shadow')
  assert.ok(clears.every((block) => block.index < ring.index), 'a later rule clears the focus ring again')
})
