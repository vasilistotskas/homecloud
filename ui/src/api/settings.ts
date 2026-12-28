import type { Settings } from "../gen/homecloud/agent/v3/agent_pb";

/** Whether iPhone backups are checked: only when a folder they are in is named ([iphone_backup]). */
export function checksIPhoneBackups(s: Settings): boolean {
  return s.iphoneBackupDirs.length > 0 || s.iphoneBackupIncoming !== "";
}
