import assert from 'node:assert/strict'
import test from 'node:test'
import { loadTestModule } from './load-test-module.mjs'

const { cachedRestoreImage, matchesRestoreImage, restoreImageChoiceKey, restoreImageChoices, restoreImagePathMissing } = await loadTestModule(`export * from './lib/restoreImages'`)
const { detectLocalInstaller } = await loadTestModule(`export * from './macos/macosRelease'`)

const latest = { version: '26.6.2', build: '25G83', title: 'macOS Tahoe' }
const olderBuild = { kind: 'ipsw', version: latest.version, build: '25G82', title: 'macOS Tahoe', path: '/saved/old.ipsw' }
const partial = { ...olderBuild, build: latest.build, path: '/saved/new.ipsw.part', partial: true }
const otherKind = { ...olderBuild, build: latest.build, kind: 'offline' }

test('a previous IPSW build stays selectable without masking the latest one', () => {
  const cache = [olderBuild, partial, otherKind]
  assert.deepEqual(restoreImageChoices(latest, cache).map((choice) => choice.key), [
    restoreImageChoiceKey(latest.version, latest.build), restoreImageChoiceKey(olderBuild.version, olderBuild.build),
  ])
  assert.equal(cachedRestoreImage(cache, latest.version, latest.build), undefined)
  assert.equal(cachedRestoreImage(cache, olderBuild.version, olderBuild.build), olderBuild)
  assert.equal(matchesRestoreImage(olderBuild, latest.version, latest.build), false)
  assert.equal(matchesRestoreImage(partial, latest.version, latest.build), true)
})

test('a downloaded latest build is not repeated and is used by its exact matching row', () => {
  const complete = { ...partial, partial: false, path: '/saved/new.ipsw' }
  const cache = [otherKind, olderBuild, partial, complete]
  assert.equal(restoreImageChoices(latest, cache).length, 2)
  assert.equal(cachedRestoreImage(cache, latest.version, latest.build), complete)
  assert.equal(restoreImageChoices(undefined, [otherKind, olderBuild, partial]).length, 1)
})

test('a completed IPSW missing a cache path is distinct from an absent or partial download', () => {
  const missing = { ...partial, partial: false, path: '' }
  assert.equal(restoreImagePathMissing([missing], latest.version, latest.build), true)
  assert.equal(restoreImagePathMissing([olderBuild, otherKind, { ...partial, path: '' }], latest.version, latest.build), false)
  assert.equal(restoreImagePathMissing([missing], latest.version, olderBuild.build), false)
})

test('detectLocalInstaller validates extensions and parses versions without matching dates', () => {
  const ipsw = detectLocalInstaller('C:\\Images\\UniversalMac_27.2.1_26B131_Restore.ipsw')
  assert.equal(ipsw?.kind, 'ipsw')
  assert.equal(ipsw?.version, '27.2.1')
  assert.equal(ipsw?.build, '26B131')

  const dated = detectLocalInstaller('/tmp/2026.12_Install_macOS_27.2.1_26B131.ipsw')
  assert.equal(dated?.version, '27.2.1')
  assert.equal(dated?.build, '26B131')

  const dmg = detectLocalInstaller('D:\\Installers\\macOS_Tahoe_26.7.3.dmg')
  assert.equal(dmg?.kind, 'online')
  assert.equal(dmg?.version, '26.7.3')

  assert.equal(detectLocalInstaller('/tmp/InstallAssistant.pkg'), null)
  assert.equal(detectLocalInstaller('/tmp/Install macOS.app'), null)
  assert.equal(detectLocalInstaller('/tmp/notes.txt'), null)
})
