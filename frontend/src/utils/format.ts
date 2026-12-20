import type { InstanceState, LogEntry, AuditEntry } from '../api'

export function stateLabel(state: InstanceState | string | undefined): string {
  switch (state) {
    case 'disabled': return '已禁用'
    case 'stopped': return '已停止'
    case 'starting': return '启动中'
    case 'running': return '运行中'
    case 'restarting': return '重启中'
    case 'stopping': return '停止中'
    default: return state ? String(state) : '未知'
  }
}

export function stateBadgeType(state: InstanceState | string | undefined): 'default' | 'success' | 'warning' | 'error' | 'info' {
  switch (state) {
    case 'running': return 'success'
    case 'starting':
    case 'restarting':
    case 'stopping': return 'warning'
    case 'disabled': return 'default'
    case 'stopped': return 'info'
    default: return 'default'
  }
}

export function protocolConfigLabel(protocol: string | undefined): string {
  if (!protocol || protocol === 'auto') return '自动 (auto)'
  return protocol
}

export function eraLabel(era: string | undefined): string {
  if (era === 'legacy') return 'Legacy'
  if (era === 'modern') return 'Modern'
  return '—'
}

export function formatDuration(startedAt: string | null | undefined, nowMs: number): string {
  if (!startedAt) return '—'
  const start = new Date(startedAt).getTime()
  if (Number.isNaN(start)) return '—'
  const seconds = Math.max(0, Math.floor((nowMs - start) / 1000))
  const days = Math.floor(seconds / 86400)
  const hours = Math.floor((seconds % 86400) / 3600)
  const minutes = Math.floor((seconds % 3600) / 60)
  const secs = seconds % 60
  if (days > 0) return `${days} 天 ${hours} 小时`
  if (hours > 0) return `${hours} 小时 ${minutes} 分`
  if (minutes > 0) return `${minutes} 分 ${secs} 秒`
  return `${secs} 秒`
}

export function formatBytes(value: number | null | undefined): string {
  if (value === null || value === undefined) return 'N/A'
  if (value < 1024) return `${value} B`
  const kib = value / 1024
  if (kib < 1024) return `${kib.toFixed(1)} KiB`
  const mib = kib / 1024
  if (mib < 1024) return `${mib.toFixed(1)} MiB`
  return `${(mib / 1024).toFixed(2)} GiB`
}

export function formatCPU(value: number | null | undefined): string {
  if (value === null || value === undefined) return 'N/A'
  return `${value.toFixed(1)}%`
}

export function formatTime(timestamp: string | undefined): string {
  if (!timestamp) return '—'
  const date = new Date(timestamp)
  if (Number.isNaN(date.getTime())) return timestamp
  const pad = (n: number, len = 2) => String(n).padStart(len, '0')
  return `${pad(date.getHours())}:${pad(date.getMinutes())}:${pad(date.getSeconds())}.${pad(date.getMilliseconds(), 3)}`
}

export function outcomeLabel(outcome: string): string {
  switch (outcome) {
    case 'ok': return '成功'
    case 'error': return '错误'
    case 'cancelled': return '已取消'
    case 'rejected': return '已拒绝'
    default: return outcome || '—'
  }
}

export function outcomeBadgeType(outcome: string): 'success' | 'error' | 'warning' | 'info' | 'default' {
  switch (outcome) {
    case 'ok': return 'success'
    case 'error': return 'error'
    case 'cancelled': return 'warning'
    case 'rejected': return 'warning'
    default: return 'default'
  }
}

export function mergeEntries<T extends LogEntry | AuditEntry>(existing: T[], incoming: T[] | null | undefined): T[] {
  if (!incoming || incoming.length === 0) return existing
  const merged = [...existing, ...incoming]
  merged.sort((a, b) => new Date(a.timestamp).getTime() - new Date(b.timestamp).getTime())
  return merged.length > 200 ? merged.slice(merged.length - 200) : merged
}

export function errorMessage(error: unknown): string {
  if (error instanceof Error) return error.message
  if (typeof error === 'string') return error
  try {
    return JSON.stringify(error)
  } catch {
    return String(error)
  }
}
