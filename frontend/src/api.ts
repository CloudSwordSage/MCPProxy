import { AppService } from '../bindings/mcpproxy/internal/shell'

export type { AppSnapshot, ListenStatus, SaveResult } from '../bindings/mcpproxy/internal/app'
export type {
  Config,
  DefaultsConfig,
  FieldError,
  ListenConfig,
  RestartConfig,
  ServerConfig,
} from '../bindings/mcpproxy/internal/config'
export { InstanceState } from '../bindings/mcpproxy/internal/telemetry'
export type {
  AuditEntry,
  InstanceSnapshot,
  LogEntry,
  Settings,
} from '../bindings/mcpproxy/internal/telemetry'

export const api = {
  getSnapshot: AppService.GetSnapshot,
  saveConfig: AppService.SaveConfig,
  startServer: AppService.StartServer,
  stopServer: AppService.StopServer,
  restartServer: AppService.RestartServer,
  clearLogs: AppService.ClearLogs,
  clearAudit: AppService.ClearAudit,
  setAuditEnabled: AppService.SetAuditEnabled,
  getAutostart: AppService.GetAutostart,
  setAutostart: AppService.SetAutostart,
}
