import { computed, reactive } from 'vue'
import { Events } from '@wailsio/runtime'
import { api } from '../api'
import type { AppSnapshot, AuditEntry, InstanceSnapshot, LogEntry } from '../api'
import { errorMessage, mergeEntries } from '../utils/format'

export const state = reactive({
  snapshot: null as AppSnapshot | null,
  logs: {} as Record<string, LogEntry[]>,
  audits: {} as Record<string, AuditEntry[]>,
  loading: true,
  refreshing: false,
  error: '',
  auditEnabled: true,
  lastAppError: '',
})

let started = false
let unsubscribers: Array<() => void> = []
let focusHandler: (() => void) | null = null
let visibilityHandler: (() => void) | null = null
let refreshPromise: Promise<void> | null = null

function normalizeMap<T>(input: Record<string, T[] | null | undefined> | null | undefined): Record<string, T[]> {
  const out: Record<string, T[]> = {}
  if (!input) return out
  for (const [server, entries] of Object.entries(input)) {
    out[server] = Array.isArray(entries) ? [...entries] : []
  }
  return out
}

function applySnapshot(snapshot: AppSnapshot): void {
  state.snapshot = snapshot
  state.logs = normalizeMap(snapshot.logs)
  state.audits = normalizeMap(snapshot.audit)
  state.auditEnabled = snapshot.settings?.auditEnabled ?? true
  state.loading = false
  if (snapshot.configError) {
    state.lastAppError = snapshot.configError
  }
}

export function refreshSnapshot(silent = false): Promise<void> {
  if (refreshPromise) return refreshPromise
  if (!silent && state.snapshot === null) state.loading = true
  state.refreshing = true
  refreshPromise = api.getSnapshot()
    .then((snapshot) => {
      applySnapshot(snapshot)
      state.error = ''
    })
    .catch((error) => {
      state.error = errorMessage(error)
      if (state.snapshot === null) state.loading = false
    })
    .finally(() => {
      state.refreshing = false
      refreshPromise = null
    })
  return refreshPromise
}

function upsertInstance(snapshot: InstanceSnapshot): void {
  if (!state.snapshot) return
  const instances = state.snapshot.instances ?? []
  const index = instances.findIndex((item) => item.name === snapshot.name)
  if (index >= 0) {
    instances[index] = snapshot
  } else {
    instances.push(snapshot)
  }
  state.snapshot.instances = instances
}

function replaceInstances(instances: InstanceSnapshot[] | null | undefined): void {
  if (!state.snapshot) return
  state.snapshot.instances = instances ?? []
}

export function appendLogs(server: string, entries: LogEntry[] | null | undefined): void {
  state.logs = { ...state.logs, [server]: mergeEntries(state.logs[server] ?? [], entries) }
}

export function appendAudits(server: string, entries: AuditEntry[] | null | undefined): void {
  state.audits = { ...state.audits, [server]: mergeEntries(state.audits[server] ?? [], entries) }
}

export function setAuditEnabledLocal(enabled: boolean): void {
  state.auditEnabled = enabled
  if (state.snapshot) state.snapshot.settings = { ...state.snapshot.settings, auditEnabled: enabled }
}

export function markLogsCleared(server: string): void {
  if (!server) {
    state.logs = {}
    return
  }
  state.logs = { ...state.logs, [server]: [] }
}

export function markAuditsCleared(server: string): void {
  if (!server) {
    state.audits = {}
    return
  }
  state.audits = { ...state.audits, [server]: [] }
}

export function startEventStream(): void {
  if (started) return
  started = true
  unsubscribers.push(Events.On('instance:state', (event) => {
    upsertInstance(event.data as InstanceSnapshot)
  }))
  unsubscribers.push(Events.On('metrics:tick', (event) => {
    replaceInstances(event.data as InstanceSnapshot[])
  }))
  unsubscribers.push(Events.On('logs:append', (event) => {
    const payload = event.data as { server: string; entries: LogEntry[] }
    if (payload?.server) appendLogs(payload.server, payload.entries)
  }))
  unsubscribers.push(Events.On('audit:append', (event) => {
    const payload = event.data as { server: string; entries: AuditEntry[] }
    if (payload?.server) appendAudits(payload.server, payload.entries)
  }))
  unsubscribers.push(Events.On('config:applied', () => {
    void refreshSnapshot(true)
  }))
  unsubscribers.push(Events.On('app:error', (event) => {
    const payload = event.data as { message?: string; code?: string }
    if (payload?.message) state.lastAppError = payload.message
    void refreshSnapshot(true)
  }))
  focusHandler = () => { void refreshSnapshot(true) }
  visibilityHandler = () => {
    if (document.visibilityState === 'visible') void refreshSnapshot(true)
  }
  window.addEventListener('focus', focusHandler)
  document.addEventListener('visibilitychange', visibilityHandler)
  void refreshSnapshot()
}

export function stopEventStream(): void {
  if (!started) return
  started = false
  for (const unsubscribe of unsubscribers) {
    try {
      unsubscribe()
    } catch {
      // Ignore cleanup errors during teardown.
    }
  }
  unsubscribers = []
  if (focusHandler) window.removeEventListener('focus', focusHandler)
  if (visibilityHandler) document.removeEventListener('visibilitychange', visibilityHandler)
  focusHandler = null
  visibilityHandler = null
}

export const instances = computed<InstanceSnapshot[]>(() => state.snapshot?.instances ?? [])

export const configuredServerNames = computed<string[]>(() => {
  const names = new Set<string>(Object.keys(state.snapshot?.config?.servers ?? {}))
  for (const instance of instances.value) names.add(instance.name)
  return [...names].sort((a, b) => a.localeCompare(b))
})

export function currentPort(): number {
  return state.snapshot?.listen?.port || state.snapshot?.config?.listen?.port || 8765
}

export function endpointFor(name: string, port?: number): string {
  const usePort = port && port > 0 ? port : currentPort()
  return `http://127.0.0.1:${usePort}/${name}/mcp`
}
