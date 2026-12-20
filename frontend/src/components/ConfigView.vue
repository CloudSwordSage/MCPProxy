<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { Clipboard } from '@wailsio/runtime'
import { useDialog, useMessage } from 'naive-ui'
import { api } from '../api'
import type { Config, FieldError, ServerConfig } from '../api'
import ServerForm from './ServerForm.vue'
import { emptyServerForm, fromServerConfig, toServerConfig, type ServerFormModel } from '../models/serverForm'
import { endpointFor, refreshSnapshot, state } from '../state/appState'
import { errorMessage, protocolConfigLabel, stateBadgeType, stateLabel } from '../utils/format'

const emit = defineEmits<{
  (event: 'dirty-change', dirty: boolean): void
}>()
const message = useMessage()
const dialog = useDialog()

const mode = ref<'list' | 'edit'>('list')
const isNew = ref(false)
const originalName = ref('')
const form = ref<ServerFormModel>(emptyServerForm())
const initialFormJson = ref(JSON.stringify(form.value))
const fieldErrors = ref<Record<string, string>>({})
const topErrors = ref<FieldError[]>([])
const saving = ref(false)

const savedPort = computed(() => state.snapshot?.listen?.port || state.snapshot?.config?.listen?.port || 8765)
const portInput = ref<number | null>(savedPort.value)
const portError = ref('')
const portTopErrors = ref<FieldError[]>([])
const savingPort = ref(false)

const serverDirty = computed(() => mode.value === 'edit' && JSON.stringify(form.value) !== initialFormJson.value)
const portDirty = computed(() => mode.value === 'list' && portInput.value !== null && portInput.value !== savedPort.value)
const dirty = computed(() => serverDirty.value || portDirty.value)

watch(dirty, (value) => emit('dirty-change', value), { immediate: true })
watch(savedPort, (port) => {
  if (!portDirty.value) portInput.value = port
}, { immediate: true })

const configuredServers = computed(() => {
  const servers = state.snapshot?.config?.servers ?? {}
  const instances = state.snapshot?.instances ?? []
  return Object.keys(servers)
    .sort((a, b) => a.localeCompare(b))
    .filter((name) => Boolean(servers[name]))
    .map((name) => ({
      name,
      config: servers[name] as ServerConfig,
      instance: instances.find((item) => item.name === name),
      endpoint: endpointFor(name),
    }))
})

const portChangePreview = computed(() => {
  if (!portDirty.value || portInput.value === null) return null
  const oldPort = savedPort.value
  const newPort = portInput.value
  const names = Object.keys(state.snapshot?.config?.servers ?? {}).sort()
  return {
    oldPort,
    newPort,
    endpoints: names.map((name) => ({
      name,
      oldUrl: endpointFor(name, oldPort),
      newUrl: endpointFor(name, newPort),
    })),
  }
})

function cloneConfig(): Config {
  const base = state.snapshot?.config
  if (!base) throw new Error('配置尚未加载')
  return JSON.parse(JSON.stringify(base)) as Config
}

function clearFormErrors() {
  fieldErrors.value = {}
  topErrors.value = []
}

function leaveEdit() {
  mode.value = 'list'
  form.value = emptyServerForm()
  initialFormJson.value = JSON.stringify(form.value)
  isNew.value = false
  originalName.value = ''
  clearFormErrors()
}

async function copyText(text: string, label: string) {
  try {
    await Clipboard.SetText(text)
    message.success(`已复制${label}`)
  } catch {
    message.error('复制失败，请手动选择复制')
  }
}

function confirmDiscardPort(): Promise<boolean> {
  if (!portDirty.value) return Promise.resolve(true)
  return new Promise((resolve) => {
    let settled = false
    const finish = (value: boolean) => {
      if (settled) return
      settled = true
      resolve(value)
    }
    dialog.warning({
      title: '放弃未保存的端口修改？',
      content: '监听端口有未保存的修改，继续操作将放弃该修改。',
      positiveText: '放弃修改',
      negativeText: '继续编辑',
      onPositiveClick: () => finish(true),
      onNegativeClick: () => finish(false),
      onClose: () => finish(false),
      onMaskClick: () => finish(false),
    })
  })
}

function resetPortDraft() {
  portInput.value = savedPort.value
  portError.value = ''
  portTopErrors.value = []
}

async function beginAdd() {
  if (!(await confirmDiscardPort())) return
  resetPortDraft()
  clearFormErrors()
  form.value = emptyServerForm()
  initialFormJson.value = JSON.stringify(form.value)
  isNew.value = true
  originalName.value = ''
  mode.value = 'edit'
}

async function beginEdit(name: string) {
  const config = state.snapshot?.config?.servers?.[name]
  if (!config) return
  if (!(await confirmDiscardPort())) return
  resetPortDraft()
  clearFormErrors()
  form.value = fromServerConfig(name, config)
  initialFormJson.value = JSON.stringify(form.value)
  isNew.value = false
  originalName.value = name
  mode.value = 'edit'
}

function cancelEdit() {
  if (!serverDirty.value) {
    leaveEdit()
    return
  }
  dialog.warning({
    title: '放弃未保存的修改？',
    content: '当前服务器表单有未保存的修改，放弃后将丢失。',
    positiveText: '放弃修改',
    negativeText: '继续编辑',
    onPositiveClick: () => leaveEdit(),
  })
}

function mapServerErrors(errors: FieldError[] | null | undefined, name: string): Record<string, string> {
  const mapped: Record<string, string> = {}
  for (const error of errors ?? []) {
    const prefix = `servers.${name}.`
    if (error.path === `servers.${name}`) {
      mapped.name = mapped.name || error.message
      continue
    }
    if (!error.path.startsWith(prefix)) continue
    const rest = error.path.slice(prefix.length)
    const key = rest.split(/[.[\]]/)[0]
    if (!mapped[key]) mapped[key] = error.message
  }
  return mapped
}

async function handleSaveServer() {
  if (saving.value) return
  const name = form.value.name.trim()
  const namePattern = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/
  if (!namePattern.test(name)) {
    const err: FieldError = { path: 'servers.<name>', code: 'invalid_name', message: '名称需以字母或数字开头，只能包含字母、数字、点、下划线和连字符，最长 64 位' }
    fieldErrors.value = { name: err.message }
    topErrors.value = [err]
    message.error('保存失败，请检查校验错误')
    return
  }
  const candidate = cloneConfig()
  if (!candidate.servers) candidate.servers = {}
  if (isNew.value && candidate.servers[name]) {
    const err: FieldError = { path: `servers.${name}`, code: 'duplicate_name', message: '已存在同名服务器' }
    fieldErrors.value = { name: err.message }
    topErrors.value = [err]
    message.error('保存失败，请检查校验错误')
    return
  }
  if (!isNew.value && originalName.value && originalName.value !== name) {
    delete candidate.servers[originalName.value]
  }
  candidate.servers[name] = toServerConfig(form.value)
  saving.value = true
  try {
    const result = await api.saveConfig(candidate)
    if (!result.ok) {
      fieldErrors.value = mapServerErrors(result.errors, name)
      topErrors.value = result.errors ?? [{ path: '', code: 'save_failed', message: result.message || '保存失败' }]
      message.error('保存失败，请检查校验错误')
      return
    }
    message.success('配置已保存并生效')
    initialFormJson.value = JSON.stringify(form.value)
    leaveEdit()
    await refreshSnapshot(true)
  } catch (error) {
    topErrors.value = [{ path: '', code: 'request_failed', message: errorMessage(error) }]
    message.error('保存失败：' + errorMessage(error))
  } finally {
    saving.value = false
  }
}

async function savePort() {
  if (savingPort.value) return
  portError.value = ''
  portTopErrors.value = []
  const port = portInput.value
  if (port === null || port === undefined || !Number.isInteger(port) || port < 1 || port > 65535) {
    portError.value = '端口必须是 1 到 65535 之间的整数'
    return
  }
  const candidate = cloneConfig()
  candidate.listen.port = port
  savingPort.value = true
  try {
    const result = await api.saveConfig(candidate)
    if (!result.ok) {
      const mapped = mapListenErrors(result.errors)
      portError.value = mapped.port
      portTopErrors.value = result.errors ?? [{ path: '', code: 'save_failed', message: result.message || '保存失败' }]
      message.error('端口保存失败，请检查校验错误')
      return
    }
    message.success(`监听端口已更新为 ${port}`)
    await refreshSnapshot(true)
    portInput.value = savedPort.value
  } catch (error) {
    portTopErrors.value = [{ path: '', code: 'request_failed', message: errorMessage(error) }]
    message.error('保存失败：' + errorMessage(error))
  } finally {
    savingPort.value = false
  }
}

function mapListenErrors(errors: FieldError[] | null | undefined): { port: string } {
  let port = ''
  for (const error of errors ?? []) {
    if (error.path === 'listen.port' && !port) port = error.message
  }
  return { port }
}

function deleteServer(name: string) {
  dialog.warning({
    title: `删除服务器「${name}」？`,
    content: '删除后立即停止该实例并从路由移除，既有下游会话将失效，此操作不可撤销。',
    positiveText: '确认删除',
    negativeText: '取消',
    onPositiveClick: async () => {
      if (portDirty.value) resetPortDraft()
      const candidate = cloneConfig()
      if (candidate.servers) delete candidate.servers[name]
      try {
        const result = await api.saveConfig(candidate)
        if (!result.ok) {
          message.error(result.message || '删除失败')
          return
        }
        message.success('服务器已删除')
        await refreshSnapshot(true)
      } catch (error) {
        message.error('删除失败：' + errorMessage(error))
      }
    },
  })
}

function discardChanges() {
  if (mode.value === 'edit') {
    leaveEdit()
  }
  resetPortDraft()
}

defineExpose({ discardChanges })
</script>

<template>
  <div class="page">
    <div v-if="state.snapshot?.configError" style="margin-bottom: 14px">
      <n-alert type="error" title="配置文件加载失败" :bordered="false">
        <div class="mono" style="white-space: pre-wrap; word-break: break-word">{{ state.snapshot?.configError }}</div>
        <div class="muted" style="margin-top: 8px">可修正配置或新增服务器并保存，保存成功后将重新加载并恢复代理服务。</div>
      </n-alert>
    </div>

    <ServerForm
      v-if="mode === 'edit'"
      v-model="form"
      :is-new="isNew"
      :current-port="savedPort"
      :field-errors="fieldErrors"
      :top-errors="topErrors"
      :saving="saving"
      @save="handleSaveServer"
      @cancel="cancelEdit"
    />

    <template v-else>
      <div class="page-header">
        <div>
          <h2 class="page-title">配置管理</h2>
          <div class="muted" style="margin-top: 4px">配置保存前会完成后端全量校验与环境变量展开校验，保存失败不会改动现有配置与运行状态。</div>
        </div>
        <n-button type="primary" @click="beginAdd">新增服务器</n-button>
      </div>

      <div class="card" style="margin-bottom: 16px">
        <div class="cell-row" style="justify-content: space-between; margin-bottom: 10px">
          <div>
            <div style="font-weight: 600">监听端口</div>
            <div class="muted">仅监听 127.0.0.1，端口修改成功后旧连接与全部下游会话会关闭，上游实例保持运行。</div>
          </div>
          <div class="mono muted">当前基础地址：http://127.0.0.1:{{ savedPort }}</div>
        </div>
        <div class="cell-row">
          <n-input-number
            v-model:value="portInput"
            :min="1"
            :max="65535"
            :show-button="false"
            placeholder="1 - 65535"
            style="width: 180px"
            :status="portError ? 'error' : undefined"
            @update:value="portError = ''"
          />
          <n-button type="primary" :loading="savingPort" :disabled="!portDirty" @click="savePort">保存端口</n-button>
          <n-button v-if="portDirty" @click="resetPortDraft">重置</n-button>
        </div>
        <div v-if="portError" class="error-text" style="margin-top: 6px">{{ portError }}</div>
        <n-alert v-if="portTopErrors.length" type="error" :bordered="false" style="margin-top: 10px" title="端口保存失败">
          <ul class="error-list">
            <li v-for="(item, index) in portTopErrors" :key="index">
              <span class="mono">{{ item.path || '配置' }}</span>：{{ item.message }}
            </li>
          </ul>
        </n-alert>
        <n-alert v-if="portChangePreview" type="warning" :bordered="false" style="margin-top: 10px" title="保存前确认：受影响的端点 URL">
          <div>端口将从 {{ portChangePreview.oldPort }} 变为 {{ portChangePreview.newPort }}：</div>
          <div v-if="portChangePreview.endpoints.length === 0" class="mono" style="margin-top: 4px">
            http://127.0.0.1:{{ portChangePreview.oldPort }} → http://127.0.0.1:{{ portChangePreview.newPort }}
          </div>
          <div v-for="item in portChangePreview.endpoints" :key="item.name" class="mono" style="margin-top: 4px; word-break: break-all">
            {{ item.oldUrl }} → {{ item.newUrl }}
          </div>
        </n-alert>
      </div>

      <div class="card">
        <div class="cell-row" style="justify-content: space-between; margin-bottom: 12px">
          <div style="font-weight: 600">服务器（{{ configuredServers.length }}）</div>
          <div class="muted">敏感值以模板原文保存；展开后的密钥仅存在于运行时内存。</div>
        </div>
        <n-empty v-if="configuredServers.length === 0" description="还没有配置任何服务器">
          <template #extra>
            <n-button type="primary" @click="beginAdd">新增第一个服务器</n-button>
          </template>
        </n-empty>
        <div v-else class="table-wrap">
          <table class="data-table">
            <thead>
              <tr>
                <th>名称 / 端点</th>
                <th>传输</th>
                <th>协议配置</th>
                <th>状态</th>
                <th>操作</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="item in configuredServers" :key="item.name">
                <td>
                  <div style="font-weight: 600; margin-bottom: 4px">{{ item.name }}</div>
                  <div class="endpoint-cell">
                    <span class="mono endpoint-url" :title="item.endpoint">{{ item.endpoint }}</span>
                    <n-button size="tiny" quaternary @click="copyText(item.endpoint, '端点地址')">复制</n-button>
                  </div>
                </td>
                <td>{{ item.config.transport }}</td>
                <td>{{ protocolConfigLabel(item.config.protocol) }}</td>
                <td>
                  <n-tag size="small" :type="stateBadgeType(item.instance?.state ?? (item.config.disabled ? 'disabled' : 'stopped'))">
                    {{ stateLabel(item.instance?.state ?? (item.config.disabled ? 'disabled' : 'stopped')) }}
                  </n-tag>
                </td>
                <td>
                  <div class="cell-row">
                    <n-button size="small" @click="beginEdit(item.name)">编辑</n-button>
                    <n-button size="small" type="error" secondary @click="deleteServer(item.name)">删除</n-button>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.error-list {
  margin: 0;
  padding-left: 18px;
  line-height: 1.7;
}
</style>
