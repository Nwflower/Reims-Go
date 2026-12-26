/** commands.test.mjs — tests for scripts/docs/commands.mjs. */
import assert from 'node:assert/strict'
import test from 'node:test'
import { checkCommandsDoc, renderCommandsDoc } from './commands.mjs'

test('renderCommandsDoc replaces content strictly between markers', () => {
  const doc = '# Title\n\n<!-- commands:start -->\nold\n<!-- commands:end -->\n\nFooter\n'
  const out = renderCommandsDoc(doc, 'new-table')
  assert.equal(out, '# Title\n\n<!-- commands:start -->\nnew-table\n<!-- commands:end -->\n\nFooter\n')
  assert.throws(() => renderCommandsDoc('# Missing markers\n', 'x'), /missing commands:start/)
})

test('repository docs/COMMANDS.md is up to date and covers maintained commands', () => {
  const { problems, count } = checkCommandsDoc()
  assert.ok(count >= 10, `expected >=10 commands, got ${count}`)
  assert.deepEqual(problems, [])
})
