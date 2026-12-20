<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useMessage } from 'naive-ui'
import { api } from '../api'
import type { AuditEntry, LogEntry } from '../api'
import {
  configuredServerNames,
  markAuditsCleared,
  markLogsCleared,
  setAuditEnabledLocal,
  state,
} from '../state/appState'
import { errorMessage, formatTime, outcomeBadgeType, outcomeLabel } from '../utils/format'

interface LogRow extends LogEntry {
  key: string
}

interface AuditRow extends AuditEntry {
  key: string
}

const message = useMessage()
const activeTab = ref<'logs' | 'audit'>('logs')
const selectedServer = ref('')
const selectedAuditKey = ref('')
const auditBusy = ref(false)
const clearing = ref(false)

const serverOptions = computed(() => [
  { label: '全部服务器', value: '' },
  ...configuredServerNames.value.map((name) => ({ label: name, value: name })),
])

function allServerNames(): string[] {
  return [...configuredServerNames.value].sort((a, b) => a.localeCompare(b))
}

function targetServers(): string[] {
  if (selectedServer.value) return [selectedServer.value]
  return allServerNames()
}

const logRows = computed<LogRow[]>(() => {
  const rows: LogRow[] = []
  for (const server of targetServers()) {
    const entries = state.logs[server] ?? []
    entries.forEach((entry, index) => {
      rows.push({ ...entry, server: entry.server || server, key: `${server}-${entry.timestamp}-${index}-${entry.text.slice(0, 16)}` })
    })
  }
  rows.sort((a, b) => new Date(b.timestamp).getTime() - new Date(a.timestamp).getTime())
  return rows
})

const auditRows = computed<AuditRow[]>(() => {
  const rows: AuditRow[] = []
  for (const server of targetServers()) {
    const entries = state.audits[server] ?? []
    entries.forEach((entry, index) => {
      rows.push({ ...entry, server: entry.server || server, key: `${server}-${entry.timestamp}-${index}-${entry.method}-${entry.session}` })
    })
  }
  rows.sort((a, b) => new Date(b.timestamp).getTime() - new Date(a.timestamp).getTime())
  return rows
})

const selectedAudit = computed<AuditRow | null>(() => {
  if (!selectedAuditKey.value) return null
  return auditRows.value.find((row) => row.key === selectedAuditKey.value) ?? null
})

watch(selectedServer, () => {
  selectedAuditKey.value = ''
})

function levelTagType(level: string): 'default' | 'info' | 'warning' | 'error' {
  switch (level) {
    case 'error': return 'error'
    case 'warn':
    case 'warning': return 'warning'
    case 'info': return 'info'
    default: return 'default'
  }
}

function levelLabel(level: string): string {
  switch (level) {
    case 'warn': return 'WARN'
    case 'warning': return 'WARNING'
    case 'error': return 'ERROR'
    case 'info': return 'INFO'
    case 'debug': return 'DEBUG'
    default: return (level || '—').toUpperCase()
  }
}

function sourceLabel(source: string): string {
  if (source === 'stderr') return '上游 stderr'
  if (source === 'proxy') return '代理'
  return source || '—'
}

async function toggleAudit(enabled: boolean) {
  if (auditBusy.value) return
  auditBusy.value = true
  try {
    await api.setAuditEnabled(enabled)
    setAuditEnabledLocal(enabled)
    message.success(enabled ? '已开启请求审计' : '已关闭请求审计')
  } catch (error) {
    message.error('切换审计开关失败：' + errorMessage(error))
  } finally {
    auditBusy.value = false
  }
}

async function clearLogs() {
  if (clearing.value) return
  clearing.value = true
  try {
    await api.clearLogs(selectedServer.value)
    markLogsCleared(selectedServer.value)
    message.success(selectedServer.value ? `已清除服务器 ${selectedServer.value} 的日志` : '已清除全部日志')
  } catch (error) {
    message.error('清除日志失败：' + errorMessage(error))
  } finally {
    clearing.value = false
  }
}

async function clearAudits() {
  if (clearing.value) return
  clearing.value = true
  try {
    await api.clearAudit(selectedServer.value)
    markAuditsCleared(selectedServer.value)
    selectedAuditKey.value = ''
    message.success(selectedServer.value ? `已清除服务器 ${selectedServer.value} 的请求审计` : '已清除全部请求审计')
  } catch (error) {
    message.error('清除审计失败：' + errorMessage(error))
  } finally {
    clearing.value = false
  }
}
</script>

<template>
  <div class="page">
    <div class="page-header">
      <div>
        <h2 class="page-title">日志与请求审计</h2>
        <div class="muted" style="margin-top: 4px">所有日志与审计仅保存在内存中，每台服务器最多保留 200 条，不落盘、不跨重启保留。</div>
      </div>
      <div class="cell-row">
        <span class="muted">服务器筛选</span>
        <n-select v-model:value="selectedServer" :options="serverOptions" style="width: 200px" size="small" />
        <span class="muted" style="margin-left: 8px">请求审计</span>
        <n-switch :value="state.auditEnabled" :loading="auditBusy" @update:value="toggleAudit" />
      </div>
    </div>

    <n-alert v-if="!state.auditEnabled" type="warning" :bordered="false" style="margin-bottom: 14px">
      请求审计当前已关闭，不再新增审计记录。可在右上角开关或“设置”页重新开启。
    </n-alert>

    <div class="card" style="padding: 8px 16px 16px">
      <n-tabs v-model:value="activeTab" type="line" animated>
        <n-tab-pane name="logs" :tab="`日志（${logRows.length}）`">
          <div class="cell-row" style="justify-content: space-between; margin-bottom: 10px">
            <div class="muted">来源包含上游 stderr 与代理事件；单行截断至 2048 字节，敏感键值会脱敏。</div>
            <n-button size="small" :loading="clearing" :disabled="logRows.length === 0" @click="clearLogs">
              {{ selectedServer ? `清除 ${selectedServer} 的日志` : '清除全部日志' }}
            </n-button>
          </div>
          <n-empty v-if="logRows.length === 0" description="暂无日志记录" style="padding: 36px 0" />
          <div v-else class="table-wrap scroll-y">
            <table class="data-table">
              <thead>
                <tr>
                  <th style="width: 118px">时间</th>
                  <th style="width: 96px">服务器</th>
                  <th style="width: 86px">级别</th>
                  <th style="width: 108px">来源</th>
                  <th>内容</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="row in logRows" :key="row.key">
                  <td class="mono muted" style="white-space: nowrap">{{ formatTime(row.timestamp) }}</td>
                  <td>{{ row.server }}</td>
                  <td><n-tag size="small" :type="levelTagType(row.level)">{{ levelLabel(row.level) }}</n-tag></td>
                  <td class="muted">{{ sourceLabel(row.source) }}</td>
                  <td><span class="mono log-text">{{ row.text }}</span></td>
                </tr>
              </tbody>
            </table>
          </div>
        </n-tab-pane>

        <n-tab-pane name="audit" :tab="`请求审计（${auditRows.length}）`">
          <div class="cell-row" style="justify-content: space-between; margin-bottom: 10px">
            <div class="muted">点击任意审计记录可查看错误详情与脱敏后的参数摘要。</div>
            <n-button size="small" :loading="clearing" :disabled="auditRows.length === 0" @click="clearAudits">
              {{ selectedServer ? `清除 ${selectedServer} 的请求审计` : '清除全部请求审计' }}
            </n-button>
          </div>
          <n-empty v-if="auditRows.length === 0" description="暂无请求审计记录" style="padding: 36px 0" />
          <div v-else class="table-wrap scroll-y">
            <table class="data-table">
              <thead>
                <tr>
                  <th style="width: 118px">时间</th>
                  <th style="width: 96px">服务器</th>
                  <th style="width: 70px">会话</th>
                  <th>方法</th>
                  <th style="width: 78px">耗时</th>
                  <th style="width: 96px">结果</th>
                  <th style="width: 86px">错误码</th>
                  <th>参数摘要</th>
                </tr>
              </thead>
              <tbody>
                <tr
                  v-for="row in auditRows"
                  :key="row.key"
                  class="audit-row"
                  :class="{ selected: selectedAuditKey === row.key }"
                  @click="selectedAuditKey = row.key"
                >
                  <td class="mono muted" style="white-space: nowrap">{{ formatTime(row.timestamp) }}</td>
                  <td>{{ row.server }}</td>
                  <td class="mono muted">{{ row.session }}</td>
                  <td class="mono">{{ row.method }}</td>
                  <td class="mono" style="white-space: nowrap">{{ row.durationMs }} ms</td>
                  <td><n-tag size="small" :type="outcomeBadgeType(row.outcome)">{{ outcomeLabel(row.outcome) }}</n-tag></td>
                  <td class="mono">{{ row.errorCode ?? '—' }}</td>
                  <td><span class="mono summary-text">{{ row.paramsSummary || '—' }}</span></td>
                </tr>
              </tbody>
            </table>
          </div>

          <div v-if="selectedAudit" class="detail-panel">
            <div class="cell-row" style="justify-content: space-between; margin-bottom: 10px">
              <div class="cell-row">
                <span style="font-weight: 600">审计详情</span>
                <n-tag size="small" :type="outcomeBadgeType(selectedAudit.outcome)">{{ outcomeLabel(selectedAudit.outcome) }}</n-tag>
                <span class="mono">{{ selectedAudit.method }}</span>
              </div>
              <n-button size="tiny" quaternary @click="selectedAuditKey = ''">关闭详情</n-button>
            </div>
            <div class="detail-grid">
              <div><span class="muted">时间：</span><span class="mono">{{ selectedAudit.timestamp }}</span></div>
              <div><span class="muted">服务器：</span>{{ selectedAudit.server }}</div>
              <div><span class="muted">会话：</span><span class="mono">{{ selectedAudit.session }}</span></div>
              <div><span class="muted">耗时：</span><span class="mono">{{ selectedAudit.durationMs }} ms</span></div>
              <div><span class="muted">结果状态：</span>{{ outcomeLabel(selectedAudit.outcome) }}（{{ selectedAudit.outcome }}）</div>
              <div><span class="muted">错误码：</span><span class="mono">{{ selectedAudit.errorCode ?? '无' }}</span></div>
            </div>
            <div class="muted" style="margin: 10px 0 4px">参数摘要（已脱敏并截断至 512 字符）</div>
            <pre class="code-block">{{ selectedAudit.paramsSummary || '（无参数）' }}</pre>
          </div>
        </n-tab-pane>
      </n-tabs>
    </div>
  </div>
</template>

<style scoped>
.log-text {
  white-space: pre-wrap;
  word-break: break-word;
  font-size: 12px;
  line-height: 1.55;
}

.summary-text {
  font-size: 12px;
  word-break: break-all;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
}

.audit-row {
  cursor: pointer;
}

.audit-row.selected td {
  background: rgba(79, 140, 255, 0.12) !important;
}

.detail-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 6px 16px;
  font-size: 13px;
}
</style>
