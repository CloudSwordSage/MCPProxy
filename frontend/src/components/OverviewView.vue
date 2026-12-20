<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Clipboard } from '@wailsio/runtime'
import { useMessage } from 'naive-ui'
import { api } from '../api'
import { endpointFor, instances, refreshSnapshot, state } from '../state/appState'
import {
  eraLabel,
  errorMessage,
  formatBytes,
  formatCPU,
  formatDuration,
  protocolConfigLabel,
  stateBadgeType,
  stateLabel,
} from '../utils/format'

const emit = defineEmits<{
  (event: 'navigate', page: 'config'): void
}>()
const message = useMessage()
const nowMs = ref(Date.now())
const busyKey = ref('')
let ticker: number | undefined

onMounted(() => {
  ticker = window.setInterval(() => {
    nowMs.value = Date.now()
  }, 1000)
})
onBeforeUnmount(() => {
  if (ticker) window.clearInterval(ticker)
})

const summary = computed(() => {
  const list = instances.value
  return {
    total: list.length,
    running: list.filter((item) => item.state === 'running').length,
    sessions: list.reduce((sum, item) => sum + (item.activeSessions || 0), 0),
    inFlight: list.reduce((sum, item) => sum + (item.inFlight || 0), 0),
  }
})

const listenBaseURL = computed(() => {
  const port = state.snapshot?.listen?.port || state.snapshot?.config?.listen?.port || 8765
  return `http://127.0.0.1:${port}`
})

const listenError = computed(() => state.snapshot?.listen?.error || '')

async function copyText(text: string, label: string) {
  try {
    await Clipboard.SetText(text)
    message.success(`已复制${label}`)
  } catch {
    message.error('复制失败，请手动选择复制')
  }
}

function isBusy(name: string, action: string): boolean {
  return busyKey.value === `${action}:${name}`
}

async function runAction(name: string, action: 'start' | 'stop' | 'restart') {
  const label = action === 'start' ? '启动' : action === 'stop' ? '停止' : '重启'
  if (busyKey.value) return
  busyKey.value = `${action}:${name}`
  try {
    if (action === 'start') await api.startServer(name)
    else if (action === 'stop') await api.stopServer(name)
    else await api.restartServer(name)
    message.success(`${label}成功：${name}`)
  } catch (error) {
    message.error(`${label}失败：${errorMessage(error)}`)
  } finally {
    busyKey.value = ''
    void refreshSnapshot(true)
  }
}

function startDisabled(stateValue: string | undefined): boolean {
  return stateValue === 'disabled' || stateValue === 'running' || stateValue === 'starting' || Boolean(busyKey.value)
}

function stopDisabled(stateValue: string | undefined): boolean {
  return stateValue === 'disabled' || stateValue === 'stopped' || stateValue === 'stopping' || Boolean(busyKey.value)
}

function restartDisabled(stateValue: string | undefined): boolean {
  return stateValue === 'disabled' || Boolean(busyKey.value)
}
</script>

<template>
  <div class="page">
    <div class="page-header">
      <div>
        <h2 class="page-title">运行概览</h2>
        <div class="muted" style="margin-top: 4px">实时查看全部已配置服务器的状态、共享会话与资源占用</div>
      </div>
      <n-button size="small" :loading="state.refreshing" @click="refreshSnapshot()">刷新快照</n-button>
    </div>

    <n-alert v-if="state.snapshot?.configError" type="error" title="配置加载失败，代理未启动" :bordered="false" style="margin-bottom: 14px">
      <div class="mono" style="white-space: pre-wrap; word-break: break-word">{{ state.snapshot?.configError }}</div>
      <div style="margin-top: 10px">
        <n-button size="small" type="primary" @click="emit('navigate', 'config')">前往配置管理修复</n-button>
      </div>
    </n-alert>
    <n-alert v-else-if="listenError" type="error" title="监听端口不可用" :bordered="false" style="margin-bottom: 14px">
      <div class="mono" style="white-space: pre-wrap; word-break: break-word">{{ listenError }}</div>
      <div style="margin-top: 10px">
        <n-button size="small" type="primary" @click="emit('navigate', 'config')">修改监听端口</n-button>
      </div>
    </n-alert>
    <n-alert v-if="state.error" type="warning" title="无法获取最新快照" :bordered="false" style="margin-bottom: 14px">
      {{ state.error }}
    </n-alert>

    <div class="summary-grid">
      <div class="card summary-card">
        <div class="muted">监听状态</div>
        <div class="cell-row" style="margin: 8px 0">
          <n-tag size="small" :type="state.snapshot?.listen?.listening ? 'success' : 'error'">
            {{ state.snapshot?.listen?.listening ? '监听中' : '未监听' }}
          </n-tag>
          <span class="mono">{{ listenBaseURL }}</span>
          <n-button size="tiny" quaternary @click="copyText(listenBaseURL, '基础地址')">复制</n-button>
        </div>
        <div class="muted">仅绑定 127.0.0.1，不接受外部网络访问</div>
      </div>
      <div class="card summary-card">
        <div class="muted">服务器</div>
        <div class="summary-value">{{ summary.running }} / {{ summary.total }}</div>
        <div class="muted">运行中 / 已配置</div>
      </div>
      <div class="card summary-card">
        <div class="muted">活动 Legacy 会话</div>
        <div class="summary-value">{{ summary.sessions }}</div>
        <div class="muted">共享同一上游实例</div>
      </div>
      <div class="card summary-card">
        <div class="muted">在飞请求</div>
        <div class="summary-value">{{ summary.inFlight }}</div>
        <div class="muted">当前正在执行的转发请求</div>
      </div>
    </div>

    <div v-if="state.loading && !state.snapshot" class="card" style="text-align: center; padding: 48px">
      <n-spin size="large" />
      <div class="muted" style="margin-top: 12px">正在加载运行状态…</div>
    </div>
    <div v-else-if="state.error && !state.snapshot" class="card" style="padding: 36px">
      <n-result status="error" title="加载失败" :description="state.error">
        <template #footer>
          <n-button type="primary" @click="refreshSnapshot()">重试</n-button>
        </template>
      </n-result>
    </div>
    <div v-else-if="instances.length === 0" class="card" style="padding: 32px">
      <n-empty description="尚未配置任何服务器">
        <template #extra>
          <n-button type="primary" @click="emit('navigate', 'config')">前往配置管理添加服务器</n-button>
        </template>
      </n-empty>
    </div>
    <div v-else class="card" style="padding: 0">
      <div class="table-wrap">
        <table class="data-table">
          <thead>
            <tr>
              <th>服务器 / 端点</th>
              <th>传输与协议</th>
              <th>运行状态</th>
              <th>会话 / 在飞</th>
              <th>请求 / 错误</th>
              <th>资源占用</th>
              <th>最近错误</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="item in instances" :key="item.name">
              <td>
                <div class="cell-stack">
                  <div style="font-weight: 600">{{ item.name }}</div>
                  <div class="endpoint-cell">
                    <span class="mono endpoint-url" :title="endpointFor(item.name)">{{ endpointFor(item.name) }}</span>
                    <n-button size="tiny" quaternary @click="copyText(endpointFor(item.name), '端点 URL')">复制</n-button>
                  </div>
                </div>
              </td>
              <td>
                <div class="cell-stack">
                  <div class="cell-row">
                    <n-tag size="small" :type="item.transport === 'http' ? 'info' : 'default'">{{ item.transport }}</n-tag>
                    <span class="muted">配置：{{ protocolConfigLabel(item.protocolConfig) }}</span>
                  </div>
                  <div class="muted">
                    实际：
                    <template v-if="item.negotiatedVersion">
                      {{ eraLabel(item.era) }} / {{ item.negotiatedVersion }}
                    </template>
                    <template v-else>—</template>
                  </div>
                </div>
              </td>
              <td>
                <div class="cell-stack">
                  <div class="cell-row">
                    <n-tag size="small" :type="stateBadgeType(item.state)">{{ stateLabel(item.state) }}</n-tag>
                    <n-tag v-if="item.manualStop && item.state === 'stopped'" size="small" type="warning">手动停止</n-tag>
                  </div>
                  <div v-if="item.transport === 'stdio'" class="muted">
                    PID {{ item.pid ?? '—' }}
                    <template v-if="item.startedAt"> · 运行 {{ formatDuration(item.startedAt, nowMs) }}</template>
                    <template v-if="item.restarts > 0"> · 重启 {{ item.restarts }} 次</template>
                  </div>
                  <div v-else class="muted">远端 HTTP 上游 · 重启 {{ item.restarts }} 次</div>
                </div>
              </td>
              <td>
                <div class="cell-stack">
                  <div>会话 {{ item.activeSessions }}</div>
                  <div class="muted">在飞 {{ item.inFlight }}</div>
                </div>
              </td>
              <td>
                <div class="cell-stack">
                  <div>请求 {{ item.totalRequests }}</div>
                  <div :class="item.totalErrors > 0 ? 'error-text' : 'muted'">错误 {{ item.totalErrors }}</div>
                </div>
              </td>
              <td>
                <div v-if="item.transport === 'http'" class="cell-stack">
                  <div class="muted">CPU：N/A</div>
                  <div class="muted">内存：N/A</div>
                </div>
                <div v-else class="cell-stack">
                  <div>CPU {{ formatCPU(item.cpuPercent) }}</div>
                  <div class="muted">内存 {{ formatBytes(item.memoryBytes) }}</div>
                </div>
              </td>
              <td>
                <n-tooltip v-if="item.lastError" trigger="hover" :disabled="item.lastError.length < 30">
                  <template #trigger>
                    <span class="error-text clamp-2">{{ item.lastError }}</span>
                  </template>
                  {{ item.lastError }}
                </n-tooltip>
                <span v-else class="muted">—</span>
              </td>
              <td>
                <div class="cell-row">
                  <n-button
                    size="small"
                    type="primary"
                    secondary
                    :loading="isBusy(item.name, 'start')"
                    :disabled="startDisabled(item.state)"
                    @click="runAction(item.name, 'start')"
                  >启动</n-button>
                  <n-button
                    size="small"
                    type="warning"
                    secondary
                    :loading="isBusy(item.name, 'stop')"
                    :disabled="stopDisabled(item.state)"
                    @click="runAction(item.name, 'stop')"
                  >停止</n-button>
                  <n-button
                    size="small"
                    secondary
                    :loading="isBusy(item.name, 'restart')"
                    :disabled="restartDisabled(item.state)"
                    @click="runAction(item.name, 'restart')"
                  >重启</n-button>
                </div>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>
  </div>
</template>

<style scoped>
.summary-grid {
  display: grid;
  grid-template-columns: 1.6fr repeat(3, minmax(0, 1fr));
  gap: 12px;
  margin-bottom: 16px;
}

.summary-card {
  padding: 14px 16px;
}

.summary-value {
  font-size: 26px;
  font-weight: 600;
  margin: 6px 0 2px;
  font-variant-numeric: tabular-nums;
}

@media (max-width: 1100px) {
  .summary-grid {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}
</style>
