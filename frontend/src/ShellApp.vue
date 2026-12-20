<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { Clipboard } from '@wailsio/runtime'
import { useDialog, useMessage } from 'naive-ui'
import OverviewView from './components/OverviewView.vue'
import ConfigView from './components/ConfigView.vue'
import LogAuditView from './components/LogAuditView.vue'
import SettingsView from './components/SettingsView.vue'
import { state, startEventStream, stopEventStream, refreshSnapshot } from './state/appState'

type PageKey = 'overview' | 'config' | 'logs' | 'settings'

const pages: Array<{ key: PageKey; label: string; hint: string }> = [
  { key: 'overview', label: '运行概览', hint: '实例状态与指标' },
  { key: 'config', label: '配置管理', hint: '服务器与监听端口' },
  { key: 'logs', label: '日志与审计', hint: '内存缓冲与请求记录' },
  { key: 'settings', label: '设置', hint: '自启、审计与说明' },
]

const page = ref<PageKey>('overview')
const configDirty = ref(false)
const configRef = ref<InstanceType<typeof ConfigView> | null>(null)
const dialog = useDialog()
const message = useMessage()

const listenBaseURL = computed(() => {
  const port = state.snapshot?.listen?.port || state.snapshot?.config?.listen?.port || 8765
  return `http://127.0.0.1:${port}`
})

const globalAppError = computed(() => {
  const last = state.lastAppError
  if (!last) return ''
  if (last === state.snapshot?.configError || last === state.snapshot?.listen?.error) return ''
  return last
})

async function copyBaseURL() {
  try {
    await Clipboard.SetText(listenBaseURL.value)
    message.success('已复制基础地址')
  } catch {
    message.error('复制失败，请手动选择复制')
  }
}

function requestPage(next: PageKey) {
  if (next === page.value) return
  if (configDirty.value && page.value === 'config') {
    dialog.warning({
      title: '有未保存的配置修改',
      content: '离开配置管理将丢弃当前未保存的修改，是否继续？',
      positiveText: '丢弃并离开',
      negativeText: '继续编辑',
      onPositiveClick: () => {
        configRef.value?.discardChanges()
        configDirty.value = false
        page.value = next
      },
    })
    return
  }
  page.value = next
}

function handleBeforeUnload(event: BeforeUnloadEvent) {
  if (!configDirty.value) return
  event.preventDefault()
  event.returnValue = ''
}

onMounted(() => {
  startEventStream()
  window.addEventListener('beforeunload', handleBeforeUnload)
})

onBeforeUnmount(() => {
  window.removeEventListener('beforeunload', handleBeforeUnload)
  stopEventStream()
})
</script>

<template>
  <div class="shell">
    <header class="topbar">
      <div class="brand">
        <div class="brand-mark">M</div>
        <div>
          <div class="brand-title">MCPProxy</div>
          <div class="brand-subtitle">本机 MCP 代理与上游进程共享</div>
        </div>
      </div>
      <div class="topbar-right">
        <div class="listen-pill">
          <n-tag size="small" :type="state.snapshot?.listen?.listening ? 'success' : 'error'">
            {{ state.snapshot?.listen?.listening ? '监听中' : '未监听' }}
          </n-tag>
          <span class="mono listen-url">{{ listenBaseURL }}</span>
          <n-button size="tiny" quaternary @click="copyBaseURL">复制</n-button>
        </div>
        <n-button size="small" quaternary :loading="state.refreshing" @click="refreshSnapshot()">刷新</n-button>
      </div>
    </header>

    <nav class="navbar">
      <button
        v-for="item in pages"
        :key="item.key"
        type="button"
        class="nav-item"
        :class="{ active: page === item.key }"
        :title="item.hint"
        @click="requestPage(item.key)"
      >
        <span class="nav-label">{{ item.label }}</span>
        <span v-if="item.key === 'config' && configDirty" class="dirty-dot" title="有未保存的修改"></span>
      </button>
    </nav>

    <main class="content">
      <div v-if="globalAppError" class="global-alert">
        <n-alert type="error" :bordered="false" closable title="应用错误" @close="state.lastAppError = ''">
          <span class="mono" style="white-space: pre-wrap; word-break: break-word">{{ globalAppError }}</span>
        </n-alert>
      </div>

      <div v-if="state.loading && !state.snapshot" class="center-state">
        <n-spin size="large" />
        <div class="muted" style="margin-top: 12px">正在加载 MCPProxy 状态…</div>
      </div>
      <div v-else-if="state.error && !state.snapshot" class="center-state">
        <n-result status="error" title="无法连接到桌面服务" :description="state.error">
          <template #footer>
            <n-button type="primary" @click="refreshSnapshot()">重试</n-button>
          </template>
        </n-result>
      </div>
      <template v-else-if="state.snapshot">
        <OverviewView v-if="page === 'overview'" @navigate="requestPage" />
        <ConfigView
          v-else-if="page === 'config'"
          ref="configRef"
          @dirty-change="configDirty = $event"
        />
        <LogAuditView v-else-if="page === 'logs'" />
        <SettingsView v-else-if="page === 'settings'" />
      </template>
    </main>
  </div>
</template>

<style scoped>
.shell {
  display: flex;
  flex-direction: column;
  height: 100%;
  background: #101218;
}

.topbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 12px 24px;
  background: #141721;
  border-bottom: 1px solid #222736;
  flex-shrink: 0;
}

.brand {
  display: flex;
  align-items: center;
  gap: 12px;
}

.brand-mark {
  width: 34px;
  height: 34px;
  border-radius: 10px;
  background: linear-gradient(135deg, #4f8cff, #7c5cff);
  color: #fff;
  font-weight: 700;
  font-size: 18px;
  display: flex;
  align-items: center;
  justify-content: center;
}

.brand-title {
  font-size: 16px;
  font-weight: 650;
  letter-spacing: 0.2px;
}

.brand-subtitle {
  font-size: 12px;
  color: #8b93a7;
  margin-top: 1px;
}

.topbar-right {
  display: flex;
  align-items: center;
  gap: 10px;
}

.listen-pill {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 4px 10px;
  background: #0f1219;
  border: 1px solid #252a37;
  border-radius: 999px;
}

.listen-url {
  font-size: 12px;
  color: #9fc0ff;
}

.navbar {
  display: flex;
  align-items: center;
  gap: 4px;
  padding: 0 24px;
  background: #12151d;
  border-bottom: 1px solid #222736;
  flex-shrink: 0;
}

.nav-item {
  position: relative;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 12px 16px;
  background: transparent;
  border: none;
  border-bottom: 2px solid transparent;
  color: #9aa3b8;
  font-size: 13px;
  font-family: inherit;
  cursor: pointer;
  transition: color 0.15s ease, border-color 0.15s ease;
}

.nav-item:hover {
  color: #e6e9f2;
}

.nav-item.active {
  color: #8fb5ff;
  border-bottom-color: #4f8cff;
  font-weight: 600;
}

.nav-item:focus-visible {
  outline: 2px solid #4f8cff;
  outline-offset: -2px;
  border-radius: 4px;
}

.dirty-dot {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: #f2c97d;
}

.content {
  flex: 1;
  min-height: 0;
  overflow-y: auto;
}

.global-alert {
  padding: 12px 24px 0;
  max-width: 1480px;
  margin: 0 auto;
}

.center-state {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  padding: 80px 24px;
}

.page :deep(.card) {
  box-shadow: 0 1px 0 rgba(255, 255, 255, 0.02) inset;
}
</style>
