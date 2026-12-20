<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useMessage } from 'naive-ui'
import { api } from '../api'
import { refreshSnapshot, setAuditEnabledLocal, state } from '../state/appState'
import { errorMessage } from '../utils/format'

const message = useMessage()
const autostart = ref(false)
const autostartLoading = ref(false)
const autostartBusy = ref(false)
const auditBusy = ref(false)

async function loadAutostart() {
  autostartLoading.value = true
  try {
    autostart.value = await api.getAutostart()
  } catch (error) {
    message.warning('读取开机自启状态失败：' + errorMessage(error))
  } finally {
    autostartLoading.value = false
  }
}

async function toggleAutostart(enabled: boolean) {
  if (autostartBusy.value) return
  autostartBusy.value = true
  try {
    await api.setAutostart(enabled)
    autostart.value = enabled
    message.success(enabled ? '已开启开机自启（隐藏启动到托盘）' : '已关闭开机自启')
  } catch (error) {
    message.error('设置开机自启失败：' + errorMessage(error))
  } finally {
    autostartBusy.value = false
  }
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

onMounted(() => {
  void loadAutostart()
})
</script>

<template>
  <div class="page">
    <div class="page-header">
      <div>
        <h2 class="page-title">设置</h2>
        <div class="muted" style="margin-top: 4px">应用行为与隐私相关选项</div>
      </div>
      <n-button size="small" :loading="state.refreshing" @click="refreshSnapshot()">刷新快照</n-button>
    </div>

    <div class="card" style="margin-bottom: 16px">
      <div class="setting-row">
        <div>
          <div style="font-weight: 600">开机自启</div>
          <div class="muted" style="margin-top: 4px">
            默认关闭。开启后通过系统原生登录启动项注册，并以 <span class="mono">--hidden</span> 隐藏启动到托盘；若使用自定义
            <span class="mono">--config</span> 路径会一并保留。
          </div>
        </div>
        <n-switch
          :value="autostart"
          :loading="autostartLoading || autostartBusy"
          @update:value="toggleAutostart"
        />
      </div>
    </div>

    <div class="card" style="margin-bottom: 16px">
      <div class="setting-row">
        <div>
          <div style="font-weight: 600">请求审计</div>
          <div class="muted" style="margin-top: 4px">
            默认开启。关闭后不再新增请求审计记录；日志与审计均只保存在内存中（每服务器最多 200 条），不落盘、不跨重启保留。
          </div>
        </div>
        <n-switch :value="state.auditEnabled" :loading="auditBusy" @update:value="toggleAudit" />
      </div>
    </div>

    <div class="card">
      <div style="font-weight: 600; margin-bottom: 10px">安全与数据说明</div>
      <ul class="info-list">
        <li>代理仅监听 <span class="mono">127.0.0.1:{{ state.snapshot?.listen?.port ?? 8765 }}</span>，不提供远程管理接口，不启用 TLS 与访问令牌认证。</li>
        <li>所有转发请求都会校验 <span class="mono">Host</span> 与 <span class="mono">Origin</span>，不返回 CORS 允许响应头，单个请求体上限 4 MiB。</li>
        <li>配置中的 <span class="mono">${VAR}</span> 环境变量模板在保存时保持原文；展开后的值仅存在于运行时内存，不写入配置、日志或审计。</li>
        <li>日志与审计中的敏感键（如 token、secret、password、authorization、cookie、api_key、credential）会递归替换为 <span class="mono">[REDACTED]</span>。</li>
        <li>关闭主窗口仅隐藏到系统托盘，代理与上游实例继续运行；请通过托盘菜单的“退出”完整停止并清理全部上游子进程。</li>
      </ul>
    </div>
  </div>
</template>

<style scoped>
.setting-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 24px;
}

.info-list {
  margin: 0;
  padding-left: 18px;
  line-height: 1.9;
  color: #c3cadb;
  font-size: 13px;
}
</style>
