/** changelog.test.mjs — unit tests for scripts/changelog.mjs entry & repository validation. */
import assert from 'node:assert/strict'
import test from 'node:test'
import { checkChangelog, checkEntry } from './changelog.mjs'

test('checkEntry accepts plain user-facing entries and rejects prose colons or ADR numbers', () => {
  checkEntry('新增多后端虚拟化支持，包含 `reims-vmm` 驱动。', 'sample zh')
  checkEntry('Add multi-backend virtualization support with `reims-vmm` driver.', 'sample en')
  assert.throws(() => checkEntry('新增功能（ADR D7）。', 'sample zh'), /ADR decision numbers/)
  assert.throws(() => checkEntry('Add feature (D7) for Windows.', 'sample en'), /ADR decision numbers/)
  assert.throws(() => checkEntry('标题: 带冒号描述', 'sample zh'), /prose colon/)
  assert.throws(() => checkEntry('- 列表项', 'sample zh'), /list marker/)
})

test('repository CHANGELOG.md and pending fragments pass checkChangelog', () => {
  const result = checkChangelog()
  assert.ok(result.versionsCount >= 1)
})
