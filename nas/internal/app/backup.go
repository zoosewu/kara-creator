package app

import "github.com/zoosewu/kara-creator/nas/internal/backup"

// BackupView 是資料備份的同步狀態（標題列的同步圖示）。
type BackupView struct {
	backup.Status
	Pending bool `json:"pending" doc:"有變動還沒同步（安靜一段時間、或佇列清空後同步）"`
	Running bool `json:"running" doc:"正在同步"`
}

// BackupStatus 回傳資料備份的同步狀態。
func (a *App) BackupStatus() BackupView {
	v := BackupView{Status: a.Backup.Status()}
	a.mu.Lock()
	v.Pending, v.Running = a.backupPending, a.backupRunning > 0
	a.mu.Unlock()
	return v
}

// SyncBackup 馬上同步資料備份（不等安靜一段時間）。
func (a *App) SyncBackup() BackupView {
	a.mu.Lock()
	if a.wrapup != nil {
		a.wrapup.Stop()
	}
	a.mu.Unlock()
	a.runWrapup("手動")
	return a.BackupStatus()
}

func (a *App) publishBackup() { a.Events.Publish("backup", a.BackupStatus()) }
