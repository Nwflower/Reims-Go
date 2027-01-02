'use strict'
const assert = require('node:assert/strict')
const fs = require('node:fs')
const vm = require('node:vm')

const code = fs.readFileSync(process.argv[2], 'utf8')
const worker = code.match(/start_clip_counter\(\) \{[\s\S]*?JavaScript -e '([\s\S]*?)' </)
assert.ok(worker)
const source = worker[1] + '\nrun()'

function simulate(failure) {
    const bindings = {
        getchar: ['int', []],
        putchar: ['int', ['int']],
        fflush: ['int', ['void *']],
    }
    const bridge = {
        import(kind) { assert.ok(['Foundation', 'AppKit'].includes(kind)) },
        bindFunction(name, signature) {
            if (failure === 'denied' && name === 'fflush') throw new Error('not available')
            assert.equal(JSON.stringify(signature), JSON.stringify(bindings[name]))
            delete bindings[name]
        },
    }
    if (failure === 'missing') delete bridge.bindFunction

    const total = failure === 'long' ? 30000 : 4
    let input = 0, reads = 0, sent = 0, line = ''
    const value = i => i < 4 ? [0, 44, 44, 12345678901][i] : i % 4096
    const native = {
        NSPasteboard: { get generalPasteboard() {
            if (failure === 'read') throw new Error('no count')
            return { changeCount: value(reads++) }
        } },
        getchar() {
            if (failure === 'eof') return -1
            if (failure === 'invalid') return 33
            return input++ < total ? 63 : -1
        },
        putchar(c) {
            if (failure === 'output' && line.length === 2) return -1
            line += String.fromCharCode(c)
            return c
        },
        fflush(p) {
            assert.equal(p, null)
            if (failure === 'flush') return -1
            assert.equal(line, String(sent + 1) + ':' + value(sent) + '\n')
            sent++
            line = ''
            return 0
        },
    }
    const status = vm.runInNewContext(source, { $: native, ObjC: bridge }, { timeout: 8000 })
    if (['missing', 'denied', 'read'].includes(failure)) {
        assert.equal(status, 'unavailable')
        assert.equal(sent, 0)
        return
    }
    assert.equal(status, undefined)
    assert.deepEqual(bindings, {})
    if (['eof', 'invalid'].includes(failure)) {
        assert.equal(reads, 0)
        assert.equal(sent, 0)
    } else if (['output', 'flush'].includes(failure)) {
        assert.equal(reads, 1)
        assert.equal(sent, 0)
    } else {
        assert.equal(reads, total)
        assert.equal(sent, total)
    }
}

for (const mode of ['long', 'missing', 'denied', 'read', 'eof', 'invalid', 'output', 'flush']) {
    simulate(mode)
}
