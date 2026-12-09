package config

import (
	"strings"
	"testing"
)

func TestMaintenanceNotify(t *testing.T) {
	cfg, err := Parse([]byte(twoTargets + `
alerts:
  - format: discord
    url: https://discord.test/hook
maintenance:
  - title: Backup
    start: 2026-12-13T02:00:00Z
    end: 2026-12-13T03:00:00Z
    repeat: weekly
    notify: true
  - title: Quiet
    start: 2026-12-14T02:00:00Z
    end: 2026-12-14T03:00:00Z
`))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Maintenance[0].Notify || cfg.Maintenance[1].Notify {
		t.Errorf("notify %v %v", cfg.Maintenance[0].Notify, cfg.Maintenance[1].Notify)
	}
}

func TestMaintenanceNotifyNeedsAnAlert(t *testing.T) {
	_, err := Parse([]byte(twoTargets + `
maintenance:
  - title: Backup
    start: 2026-12-13T02:00:00Z
    end: 2026-12-13T03:00:00Z
    notify: true
`))
	if err == nil || !strings.Contains(err.Error(), `maintenance "Backup": notify needs an alert`) {
		t.Errorf("err = %v", err)
	}
}
