package notify

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/Gallileee/pulsewatch/internal/config"
)

var backupStart = time.Date(2026, 12, 13, 2, 0, 0, 0, time.UTC)

func maintenanceAlert(kind string) Alert {
	return Alert{Kind: kind, Maintenance: &Window{
		Title: "Weekly backup", Start: backupStart, End: backupStart.Add(time.Hour),
		Targets: []string{"Website", "Search API"}, Note: "Search may be slow.",
	}}
}

func TestMaintenanceText(t *testing.T) {
	a := maintenanceAlert(KindMaintenanceStarted)
	if got := a.Text(); got != "🔧 Maintenance started: Weekly backup (13 Dec 02:00–03:00 UTC, Website, Search API). Failures won't alert until it ends." {
		t.Errorf("started: %q", got)
	}
	a = maintenanceAlert(KindMaintenanceEnded)
	a.Maintenance.Targets = nil
	a.Maintenance.End = backupStart.Add(26 * time.Hour)
	a.StatusPage = "https://status.example.com"
	if got := a.Text(); got != "✅ Maintenance over: Weekly backup (13 Dec 02:00 – 14 Dec 04:00 UTC, all targets). Failures alert again. https://status.example.com" {
		t.Errorf("ended: %q", got)
	}
}

func TestMaintenanceWebhookHasNoEmptyIncident(t *testing.T) {
	srv, got, _ := server(t)
	w := &Webhook{URL: srv.URL, Format: config.FormatWebhook}
	if err := w.Notify(context.Background(), maintenanceAlert(KindMaintenanceStarted)); err != nil {
		t.Fatal(err)
	}
	full := got.bodies[0]
	window, _ := full["maintenance"].(map[string]any)
	if full["kind"] != "maintenance_started" || window["title"] != "Weekly backup" || window["start"] != "2026-12-13T02:00:00Z" {
		t.Errorf("webhook %v", full)
	}
	if _, ok := full["incident"]; ok {
		t.Errorf("an empty incident in %v", full)
	}
	// And an incident alert has no maintenance.
	data, _ := json.Marshal(downAlert())
	if strings.Contains(string(data), "maintenance") {
		t.Errorf("down alert JSON %s", data)
	}
}

func TestMaintenanceEmails(t *testing.T) {
	from := &mail.Address{Address: "alerts@example.com"}
	to := []*mail.Address{{Address: "ops@example.com"}}
	read := func(a Alert) (*mail.Message, string, string) {
		t.Helper()
		msg, err := mail.ReadMessage(strings.NewReader(string(Message(a, from, to, backupStart))))
		if err != nil {
			t.Fatal(err)
		}
		subject, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
		body, _ := io.ReadAll(quotedprintable.NewReader(msg.Body))
		return msg, subject, string(body)
	}
	startMsg, subject, body := read(maintenanceAlert(KindMaintenanceStarted))
	if subject != "🔧 Maintenance started: Weekly backup" {
		t.Errorf("subject %q", subject)
	}
	for _, want := range []string{"Window:  13 Dec 2026 02:00 to 13 Dec 2026 03:00 UTC", "Targets: Website, Search API",
		"Note:    Search may be slow.", "won't alert until it ends", "maintenance window with notify"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in %q", want, body)
		}
	}
	if strings.Contains(body, "incident opens") {
		t.Errorf("incident footer in %q", body)
	}

	endMsg, subject, body := read(maintenanceAlert(KindMaintenanceEnded))
	if subject != "✅ Maintenance over: Weekly backup" || !strings.Contains(body, "Failures alert again") {
		t.Errorf("ended: %q %q", subject, body)
	}
	id := startMsg.Header.Get("Message-Id")
	if !strings.HasPrefix(id, "<pulsewatch.maintenance.Weekly-backup.") || endMsg.Header.Get("In-Reply-To") != id || endMsg.Header.Get("Message-Id") == id {
		t.Errorf("threading %q %v", id, endMsg.Header)
	}
}
