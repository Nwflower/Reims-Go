import test from 'node:test'
import assert from 'node:assert/strict'
import { loadTestModule } from './load-test-module.mjs'

const mod = await loadTestModule(`
  export * from './lib/githubMirror'
`)

test('normalizeGitHubMirrorURL canonicalizes presets, suffixes, and templates', () => {
  assert.equal(mod.normalizeGitHubMirrorURL(''), mod.DEFAULT_GITHUB_MIRROR_URL)
  assert.equal(mod.normalizeGitHubMirrorURL('  HTTPS://GH-PROXY.ORG/  '), 'https://gh-proxy.org')
  assert.equal(mod.normalizeGitHubMirrorURL('https://gh-proxy.org:443/'), 'https://gh-proxy.org')
  assert.equal(mod.normalizeGitHubMirrorURL('https://gh-proxy.org/https://github.com/'), 'https://gh-proxy.org')
  assert.equal(mod.normalizeGitHubMirrorURL('https://proxy.example.com/gh/https://github.com'), 'https://proxy.example.com/gh')
  assert.equal(mod.normalizeGitHubMirrorURL('https://mirror.example.com/{path}/'), 'https://mirror.example.com/{path}')
  assert.equal(mod.normalizeGitHubMirrorURL('https://proxy.example.com:8443/{url}'), 'https://proxy.example.com:8443/{url}')
})

test('isValidGitHubMirrorURL rejects insecure, malformed, or direct GitHub URLs', () => {
  for (const good of [
    'https://gh-proxy.org',
    'https://edgeone.gh-proxy.org',
    'https://ghfast.top/https://github.com',
    'https://mirror.example.com/{path}',
    'https://proxy.example.com/{url}',
  ]) {
    assert.equal(mod.isValidGitHubMirrorURL(good), true, `expected valid: ${good}`)
  }
  for (const bad of [
    '',
    'http://gh-proxy.org',
    'https://github.com',
    'https://api.github.com',
    'https://raw.githubusercontent.com',
    'https://user:pass@gh-proxy.org',
    'https://gh-proxy.org?foo=1',
    'https://gh-proxy.org#hash',
    'https://gh-proxy.org/a b',
    'https://mirror.example.com/{unknown}',
    'https://mirror.example.com/{url}/{path}',
  ]) {
    assert.equal(mod.isValidGitHubMirrorURL(bad), false, `expected invalid: ${bad}`)
  }
})

test('isPresetGitHubMirrorURL recognizes canonical presets and excludes custom hosts', () => {
  for (const preset of mod.GITHUB_MIRROR_PRESETS) {
    assert.equal(mod.isPresetGitHubMirrorURL(preset.url), true)
    assert.equal(mod.isPresetGitHubMirrorURL(`${preset.url}/https://github.com/`), true)
  }
  assert.equal(mod.isPresetGitHubMirrorURL('https://custom.example.com'), false)
  assert.equal(mod.CUSTOM_GITHUB_MIRROR_VALUE, '__custom__')
})
