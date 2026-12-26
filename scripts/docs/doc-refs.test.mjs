/** doc-refs.test.mjs — self-tests and repository check for scripts/docs/doc-refs.mjs. */
import assert from 'node:assert/strict'
import test from 'node:test'
import { checkDocRefs } from './doc-refs.mjs'

test('repository durable docs and source comments have valid path and ADR references', () => {
  const { problems, metrics } = checkDocRefs()
  assert.ok(metrics.prosePathsChecked > 0, `expected >0 prose paths checked, got ${metrics.prosePathsChecked}`)
  assert.ok(metrics.adrRefsChecked > 0, `expected >0 ADR refs checked, got ${metrics.adrRefsChecked}`)
  assert.deepEqual(problems, [])
})
