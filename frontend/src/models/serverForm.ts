import type { RestartConfig, ServerConfig } from '../api'

export interface KVRow {
  key: string
  value: string
}

export interface RestartOverrideForm {
  initialDelayMs: number | null
  multiplier: number | null
  maxDelayMs: number | null
  stableResetMs: number | null
}

export interface ServerFormModel {
  name: string
  transport: 'stdio' | 'http'
  protocol: string
  disabled: boolean
  command: string
  args: string[]
  env: KVRow[]
  cwd: string
  url: string
  headers: KVRow[]
  startTimeoutMs: number | null
  handshakeTimeoutMs: number | null
  requestTimeoutMs: number | null
  restart: RestartOverrideForm
}

export const PROTOCOL_OPTIONS = [
  { label: '自动（auto，优先 Modern）', value: 'auto' },
  { label: '2026-07-28（Modern）', value: '2026-07-28' },
  { label: '2025-11-25（Legacy）', value: '2025-11-25' },
  { label: '2025-06-18（Legacy）', value: '2025-06-18' },
  { label: '2025-03-26（Legacy）', value: '2025-03-26' },
]

export function emptyServerForm(): ServerFormModel {
  return {
    name: '',
    transport: 'stdio',
    protocol: 'auto',
    disabled: false,
    command: '',
    args: [],
    env: [],
    cwd: '',
    url: '',
    headers: [],
    startTimeoutMs: null,
    handshakeTimeoutMs: null,
    requestTimeoutMs: null,
    restart: {
      initialDelayMs: null,
      multiplier: null,
      maxDelayMs: null,
      stableResetMs: null,
    },
  }
}

function mapToRows(input: Record<string, string | null | undefined> | null | undefined): KVRow[] {
  if (!input) return []
  return Object.entries(input)
    .filter(([key]) => key.length > 0)
    .map(([key, value]) => ({ key, value: value ?? '' }))
}

export function fromServerConfig(name: string, config: ServerConfig): ServerFormModel {
  const restart = config.restart
  const positiveOrNull = (value: number | null | undefined): number | null => {
    if (value === null || value === undefined) return null
    return value > 0 ? value : null
  }
  return {
    name,
    transport: config.transport === 'http' ? 'http' : 'stdio',
    protocol: config.protocol || 'auto',
    disabled: Boolean(config.disabled),
    command: config.command ?? '',
    args: Array.isArray(config.args) ? [...config.args] : [],
    env: mapToRows(config.env),
    cwd: config.cwd ?? '',
    url: config.url ?? '',
    headers: mapToRows(config.headers),
    startTimeoutMs: positiveOrNull(config.startTimeoutMs),
    handshakeTimeoutMs: positiveOrNull(config.handshakeTimeoutMs),
    requestTimeoutMs: config.requestTimeoutMs === null || config.requestTimeoutMs === undefined ? null : config.requestTimeoutMs,
    restart: {
      initialDelayMs: positiveOrNull(restart?.initialDelayMs),
      multiplier: restart?.multiplier && restart.multiplier > 0 ? restart.multiplier : null,
      maxDelayMs: positiveOrNull(restart?.maxDelayMs),
      stableResetMs: positiveOrNull(restart?.stableResetMs),
    },
  }
}

function rowsToMap(rows: KVRow[]): Record<string, string> | undefined {
  const out: Record<string, string> = {}
  let hasAny = false
  for (const row of rows) {
    const key = row.key.trim()
    if (!key) continue
    out[key] = row.value
    hasAny = true
  }
  return hasAny ? out : undefined
}

function buildRestart(restart: RestartOverrideForm): RestartConfig | undefined {
  const out: RestartConfig = { initialDelayMs: 0, multiplier: 0, maxDelayMs: 0, stableResetMs: 0 }
  let hasAny = false
  if (restart.initialDelayMs !== null && restart.initialDelayMs !== undefined) {
    out.initialDelayMs = restart.initialDelayMs
    hasAny = true
  }
  if (restart.multiplier !== null && restart.multiplier !== undefined) {
    out.multiplier = restart.multiplier
    hasAny = true
  }
  if (restart.maxDelayMs !== null && restart.maxDelayMs !== undefined) {
    out.maxDelayMs = restart.maxDelayMs
    hasAny = true
  }
  if (restart.stableResetMs !== null && restart.stableResetMs !== undefined) {
    out.stableResetMs = restart.stableResetMs
    hasAny = true
  }
  return hasAny ? out : undefined
}

export function toServerConfig(model: ServerFormModel): ServerConfig {
  const config: ServerConfig = {
    transport: model.transport,
    protocol: model.protocol || 'auto',
    disabled: model.disabled,
  }
  if (model.startTimeoutMs !== null && model.startTimeoutMs !== undefined) config.startTimeoutMs = model.startTimeoutMs
  if (model.handshakeTimeoutMs !== null && model.handshakeTimeoutMs !== undefined) config.handshakeTimeoutMs = model.handshakeTimeoutMs
  if (model.requestTimeoutMs !== null && model.requestTimeoutMs !== undefined) config.requestTimeoutMs = model.requestTimeoutMs
  const restart = buildRestart(model.restart)
  if (restart) config.restart = restart
  if (model.transport === 'stdio') {
    config.command = model.command
    config.args = model.args.filter((arg) => arg.length > 0)
    const env = rowsToMap(model.env)
    if (env) config.env = env
    if (model.cwd.trim()) config.cwd = model.cwd.trim()
  } else {
    config.url = model.url.trim()
    const headers = rowsToMap(model.headers)
    if (headers) config.headers = headers
  }
  return config
}
