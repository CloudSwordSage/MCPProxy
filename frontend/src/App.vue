<script setup lang="ts">
import { darkTheme, dateZhCN, zhCN, type GlobalThemeOverrides } from 'naive-ui'
import ShellApp from './ShellApp.vue'

const themeOverrides: GlobalThemeOverrides = {
  common: {
    primaryColor: '#4f8cff',
    primaryColorHover: '#6da0ff',
    primaryColorPressed: '#3b74e0',
    primaryColorSuppl: '#4f8cff',
    borderRadius: '8px',
    borderRadiusSmall: '6px',
    fontFamily: "'Inter', 'Segoe UI', 'Microsoft YaHei UI', 'PingFang SC', sans-serif",
    fontFamilyMono: "'Cascadia Code', 'JetBrains Mono', Consolas, monospace",
  },
  Card: { borderRadius: '12px' },
  DataTable: { borderRadius: '10px' },
}
</script>

<template>
  <n-config-provider :locale="zhCN" :date-locale="dateZhCN" :theme="darkTheme" :theme-overrides="themeOverrides" style="height: 100%">
    <n-message-provider>
      <n-dialog-provider>
        <n-notification-provider>
          <ShellApp />
        </n-notification-provider>
      </n-dialog-provider>
    </n-message-provider>
  </n-config-provider>
</template>
