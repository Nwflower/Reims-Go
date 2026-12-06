import { LogEntry } from '../types'

type LogLevel = 'info' | 'warn' | 'error'

export interface LogLine extends LogEntry {
  id: number
  level: LogLevel
}

const MAX_LOG_LINES = 2000

// Progress no longer reaches the log: the backend turns it into tasks
// (tasks.go, "reims:task"). Levels are still guessed from the text until the
// backend tags them explicitly.
const ERROR_RE = /\b(error|failed|fatal|panic)\b/i
const WARN_RE = /\bwarn(ing)?\b/i
// Successful vGPU precision notes include the Metal selector's error: argument.
const PRECISION_NOTE_PREFIX = /^(?:\[QEMU\] )?reims-vgpu: [\w:]+: metal2vulkan-runtime made it with a precision note \(metal2vulkan-degrade-[a-z0-9-]+\): /

let nextId = 1

export function createLogLine(entry: LogEntry): LogLine {
  const ts = typeof entry?.ts === 'string' ? entry.ts : ''
  const source = typeof entry?.source === 'string' ? entry.source : ''
  const line = typeof entry?.line === 'string' ? entry.line : String(entry?.line ?? '')
  const message = line.replace(PRECISION_NOTE_PREFIX, '')
  const level: LogLevel = ERROR_RE.test(message) ? 'error' : WARN_RE.test(message) ? 'warn' : 'info'
  return { ts, source, line, id: nextId++, level }
}

export const LARGE_LOG_LINE_THRESHOLD = 20
export const LARGE_LOG_CHAR_THRESHOLD = 2000

interface FormattableLogRow {
  ts: string
  source: string
  line: string
}

function flattenLogMessage(line: string): string {
  return line.replace(/^[\r\n]+|[\r\n]+$/g, '').replace(/[\r\n]+/g, ' ')
}

export function formatLogLine(line: FormattableLogRow): string {
  return `${line.ts} [${line.source}] ${flattenLogMessage(line.line)}`
}

export function formatLogLines(lines: readonly FormattableLogRow[]): string {
  return lines.map(formatLogLine).join('\n')
}

export function countLogLines(text: string): number {
  if (!text) return 0
  const normalized = text.replace(/\r\n?/g, '\n')
  const trimmed = normalized.endsWith('\n') ? normalized.slice(0, -1) : normalized
  if (!trimmed) return 0
  return trimmed.split('\n').length
}

export function isLargeLogPayload(text: string): boolean {
  if (!text) return false
  return countLogLines(text) >= LARGE_LOG_LINE_THRESHOLD || text.length >= LARGE_LOG_CHAR_THRESHOLD
}

export function formatSelectedLogRows(rows: ReadonlyArray<{ ts: string; source: string; line: string }>): string {
  return formatLogLines(
    rows.map((row) => ({
      ts: row.ts.trim(),
      source: row.source.trim(),
      line: row.line,
    })),
  )
}

export function appendLog(prev: LogLine[], line: LogLine): LogLine[] {
  const next = [...prev, line]
  return next.length > MAX_LOG_LINES ? next.slice(next.length - MAX_LOG_LINES) : next
}
