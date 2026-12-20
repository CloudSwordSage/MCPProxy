<script setup lang="ts">
import { computed } from 'vue'
import { Clipboard } from '@wailsio/runtime'
import { useMessage } from 'naive-ui'
import type { FieldError } from '../api'
import { PROTOCOL_OPTIONS, type KVRow, type ServerFormModel } from '../models/serverForm'

const model = defineModel<ServerFormModel>({ required: true })
const props = defineProps<{
  isNew: boolean
  currentPort: number
  fieldErrors: Record<string, string>
  topErrors: FieldError[]
  saving: boolean
}>()
const emit = defineEmits<{
  (event: 'save'): void
  (event: 'cancel'): void
}>()
const message = useMessage()

const endpointPreview = computed(() => {
  const name = (model.value.name || '<服务器名称>').trim()
  return `http://127.0.0.1:${props.currentPort}/${name}/mcp`
})

async function copyEndpoint() {
  try {
    await Clipboard.SetText(endpointPreview.value)
    message.success('已复制端点地址')
  } catch {
    message.error('复制失败，请手动选择复制')
  }
}

function addArg() {
  model.value.args.push('')
}

function removeArg(index: number) {
  model.value.args.splice(index, 1)
}

function addKV(list: KVRow[]) {
  list.push({ key: '', value: '' })
}

function removeKV(list: KVRow[], index: number) {
  list.splice(index, 1)
}

function validationStatus(key: string): 'error' | undefined {
  return props.fieldErrors[key] ? 'error' : undefined
}

function feedback(key: string): string | undefined {
  return props.fieldErrors[key]
}
</script>

<template>
  <div class="card">
    <div class="page-header" style="margin-bottom: 12px">
      <div>
        <h2 class="page-title">{{ props.isNew ? '新增服务器' : `编辑服务器：${model.name}` }}</h2>
        <div class="muted" style="margin-top: 4px">配置保存后立即校验并热应用，敏感值支持使用 <span class="mono">${VAR}</span> 引用环境变量。</div>
      </div>
      <div class="cell-row">
        <n-button @click="emit('cancel')">取消</n-button>
        <n-button type="primary" :loading="props.saving" @click="emit('save')">保存配置</n-button>
      </div>
    </div>

    <n-alert v-if="props.topErrors.length" type="error" title="配置校验失败" :bordered="false" style="margin-bottom: 14px">
      <ul class="error-list">
        <li v-for="(item, index) in props.topErrors" :key="index">
          <span class="mono">{{ item.path || '配置' }}</span>：{{ item.message }}
        </li>
      </ul>
    </n-alert>

    <n-form label-placement="top" size="small" :show-require-mark="false">
      <div class="endpoint-card">
        <div>
          <div class="muted">端点预览（保存后生效）</div>
          <div class="mono endpoint-preview">{{ endpointPreview }}</div>
        </div>
        <n-button size="small" @click="copyEndpoint">复制</n-button>
      </div>

      <n-divider title-placement="left">基础设置</n-divider>
      <div class="form-grid">
        <n-form-item label="服务器名称" :validation-status="validationStatus('name')" :feedback="feedback('name')">
          <n-input
            v-model:value="model.name"
            :disabled="!props.isNew"
            placeholder="字母或数字开头，可含 . _ -，最长 64 个字符"
            maxlength="64"
          />
        </n-form-item>
        <n-form-item label="传输类型" :validation-status="validationStatus('transport')" :feedback="feedback('transport')">
          <n-radio-group v-model:value="model.transport" name="transport">
            <n-radio-button value="stdio">stdio</n-radio-button>
            <n-radio-button value="http">HTTP（Streamable HTTP）</n-radio-button>
          </n-radio-group>
        </n-form-item>
        <n-form-item label="协议版本" :validation-status="validationStatus('protocol')" :feedback="feedback('protocol')">
          <n-select v-model:value="model.protocol" :options="PROTOCOL_OPTIONS" />
        </n-form-item>
        <n-form-item label="禁用服务器">
          <div class="cell-row">
            <n-switch v-model:value="model.disabled" />
            <span class="muted">禁用后不启动、不暴露路由，既有实例与会话会停止</span>
          </div>
        </n-form-item>
      </div>

      <template v-if="model.transport === 'stdio'">
        <n-divider title-placement="left">stdio 启动参数</n-divider>
        <div class="form-grid">
          <n-form-item label="命令（不通过 shell 解释）" :validation-status="validationStatus('command')" :feedback="feedback('command')">
            <n-input v-model:value="model.command" placeholder="例如 npx 或可执行文件绝对路径" />
          </n-form-item>
          <n-form-item label="工作目录（可选）" :validation-status="validationStatus('cwd')" :feedback="feedback('cwd')">
            <n-input v-model:value="model.cwd" placeholder="留空继承当前工作目录；配置时必须为已存在的目录" />
          </n-form-item>
        </div>

        <n-form-item label="启动参数（逐项传递，不拆分、不通配展开）" :validation-status="validationStatus('args')" :feedback="feedback('args')">
          <div style="width: 100%">
            <div v-for="(_, index) in model.args" :key="index" class="arg-row">
              <span class="muted mono">#{{ index + 1 }}</span>
              <n-input v-model:value="model.args[index]" placeholder="参数值，支持 ${VAR}" />
              <n-button quaternary type="error" @click="removeArg(index)">移除</n-button>
            </div>
            <n-button size="small" dashed @click="addArg">添加参数</n-button>
          </div>
        </n-form-item>

        <n-form-item label="环境变量（值与父进程环境合并，同名覆盖）" :validation-status="validationStatus('env')" :feedback="feedback('env')">
          <div style="width: 100%">
            <div v-for="(row, index) in model.env" :key="index" class="kv-row">
              <n-input v-model:value="row.key" placeholder="变量名，例如 API_TOKEN" />
              <n-input
                v-model:value="row.value"
                type="password"
                show-password-on="click"
                placeholder="变量值，支持 ${VAR}；默认掩码显示"
              />
              <n-button quaternary type="error" @click="removeKV(model.env, index)">移除</n-button>
            </div>
            <n-button size="small" dashed @click="addKV(model.env)">添加环境变量</n-button>
          </div>
        </n-form-item>
      </template>

      <template v-else>
        <n-divider title-placement="left">HTTP 上游设置</n-divider>
        <n-form-item label="上游 URL（仅 http / https）" :validation-status="validationStatus('url')" :feedback="feedback('url')">
          <n-input v-model:value="model.url" placeholder="https://mcp.example.com/mcp（支持 ${VAR}）" />
        </n-form-item>
        <n-form-item label="自定义请求头（协议保留头会被拒绝）" :validation-status="validationStatus('headers')" :feedback="feedback('headers')">
          <div style="width: 100%">
            <div v-for="(row, index) in model.headers" :key="index" class="kv-row">
              <n-input v-model:value="row.key" placeholder="请求头名称，例如 Authorization" />
              <n-input
                v-model:value="row.value"
                type="password"
                show-password-on="click"
                placeholder="请求头值，支持 ${VAR}；默认掩码显示"
              />
              <n-button quaternary type="error" @click="removeKV(model.headers, index)">移除</n-button>
            </div>
            <n-button size="small" dashed @click="addKV(model.headers)">添加请求头</n-button>
          </div>
        </n-form-item>
      </template>

      <n-divider title-placement="left">超时与重启退避覆写（留空继承默认值）</n-divider>
      <div class="form-grid form-grid-3">
        <n-form-item label="启动超时（毫秒）" :validation-status="validationStatus('startTimeoutMs')" :feedback="feedback('startTimeoutMs')">
          <n-input-number v-model:value="model.startTimeoutMs" :min="1" :show-button="false" placeholder="继承默认" style="width: 100%" clearable />
        </n-form-item>
        <n-form-item label="握手超时（毫秒）" :validation-status="validationStatus('handshakeTimeoutMs')" :feedback="feedback('handshakeTimeoutMs')">
          <n-input-number v-model:value="model.handshakeTimeoutMs" :min="1" :show-button="false" placeholder="继承默认" style="width: 100%" clearable />
        </n-form-item>
        <n-form-item label="请求超时（毫秒，0 表示不限制）" :validation-status="validationStatus('requestTimeoutMs')" :feedback="feedback('requestTimeoutMs')">
          <n-input-number v-model:value="model.requestTimeoutMs" :min="0" :show-button="false" placeholder="继承默认" style="width: 100%" clearable />
        </n-form-item>
      </div>
      <div class="form-grid">
        <n-form-item label="首次重启延迟（毫秒）" :validation-status="validationStatus('restart')" :feedback="feedback('restart')">
          <n-input-number v-model:value="model.restart.initialDelayMs" :min="1" :show-button="false" placeholder="继承默认" style="width: 100%" clearable />
        </n-form-item>
        <n-form-item label="退避倍率">
          <n-input-number v-model:value="model.restart.multiplier" :min="1" :step="0.5" :show-button="false" placeholder="继承默认" style="width: 100%" clearable />
        </n-form-item>
        <n-form-item label="退避上限（毫秒）">
          <n-input-number v-model:value="model.restart.maxDelayMs" :min="1" :show-button="false" placeholder="继承默认" style="width: 100%" clearable />
        </n-form-item>
        <n-form-item label="稳定运行重置时长（毫秒）">
          <n-input-number v-model:value="model.restart.stableResetMs" :min="1" :show-button="false" placeholder="继承默认" style="width: 100%" clearable />
        </n-form-item>
      </div>

      <div class="cell-row" style="justify-content: flex-end; margin-top: 8px">
        <n-button @click="emit('cancel')">取消</n-button>
        <n-button type="primary" :loading="props.saving" @click="emit('save')">保存配置</n-button>
      </div>
    </n-form>
  </div>
</template>

<style scoped>
.endpoint-card {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 10px 12px;
  background: #11141c;
  border: 1px solid #252a37;
  border-radius: 10px;
  margin-bottom: 8px;
}

.endpoint-preview {
  color: #9fc0ff;
  font-size: 13px;
  margin-top: 3px;
  word-break: break-all;
}

.form-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 0 16px;
}

.form-grid-3 {
  grid-template-columns: repeat(3, minmax(0, 1fr));
}

.error-list {
  margin: 0;
  padding-left: 18px;
  line-height: 1.7;
}
</style>
