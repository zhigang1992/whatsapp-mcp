package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
)

// Outage alerting via telert (https://telert.reily.app).
//
// The webhook id is read from TELERT_WEBHOOK_ID, or from the gitignored file
// .telert-webhook-id in the working directory. With neither set, alerts are
// only logged.
//
// One alert is sent per outage, and one when the connection recovers. The
// outage state is kept in store/alert_state.json so that a restart (by pm2
// or by hand) during the same outage does not send the alert again.

const (
	// Exit codes for failures that a restart cannot fix. pm2 is configured
	// with stop_exit_codes for these (see ecosystem.config.js), so it stops
	// the process instead of restarting it in a loop.
	exitClientOutdated = 2
	exitLoggedOut      = 3
	exitTempBanned     = 4
	exitStreamReplaced = 5

	disconnectAlertAfter = 5 * time.Minute
	watchdogInterval     = 30 * time.Second
	alertStatePath       = "store/alert_state.json"
	telertBaseURL        = "https://telert.reily.app/t/"
)

type alertState struct {
	DownSince time.Time `json:"down_since"`
	Reason    string    `json:"reason,omitempty"`
	Alerted   bool      `json:"alerted"`
}

type Alerter struct {
	mu        sync.Mutex
	webhookID string
	logger    waLog.Logger
	state     alertState
}

func NewAlerter(logger waLog.Logger) *Alerter {
	a := &Alerter{logger: logger, webhookID: strings.TrimSpace(os.Getenv("TELERT_WEBHOOK_ID"))}
	if a.webhookID == "" {
		if b, err := os.ReadFile(".telert-webhook-id"); err == nil {
			a.webhookID = strings.TrimSpace(string(b))
		}
	}
	if a.webhookID == "" {
		logger.Warnf("No telert webhook configured (TELERT_WEBHOOK_ID or .telert-webhook-id); outage alerts will only be logged")
	}
	if b, err := os.ReadFile(alertStatePath); err == nil {
		_ = json.Unmarshal(b, &a.state)
	}
	return a
}

func (a *Alerter) saveLocked() {
	if a.state.DownSince.IsZero() && !a.state.Alerted {
		_ = os.Remove(alertStatePath)
		return
	}
	b, _ := json.Marshal(a.state)
	_ = os.WriteFile(alertStatePath, b, 0600)
}

// Send posts a plain message to telert. It blocks for at most 10 seconds.
func (a *Alerter) Send(title, text string) {
	a.logger.Warnf("ALERT: %s: %s", title, text)
	if a.webhookID == "" {
		return
	}
	body, _ := json.Marshal(map[string]any{"event": title, "text": text, "plain": true})
	httpClient := &http.Client{Timeout: 10 * time.Second}
	resp, err := httpClient.Post(telertBaseURL+a.webhookID, "application/json", bytes.NewReader(body))
	if err != nil {
		a.logger.Errorf("Failed to send telert alert: %v", err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		a.logger.Errorf("telert alert returned HTTP %d", resp.StatusCode)
	}
}

// MarkDown records that the connection is down, if not already recorded.
func (a *Alerter) MarkDown() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.state.DownSince.IsZero() {
		a.state.DownSince = time.Now()
		a.saveLocked()
	}
}

// MarkConnected clears the outage and sends a recovery message if an alert
// was sent for it.
func (a *Alerter) MarkConnected() {
	a.mu.Lock()
	alerted, since := a.state.Alerted, a.state.DownSince
	a.state = alertState{}
	a.saveLocked()
	a.mu.Unlock()
	if alerted {
		msg := "Connected again."
		if !since.IsZero() {
			msg = fmt.Sprintf("Connected again after %s down.", time.Since(since).Round(time.Minute))
		}
		go a.Send("WhatsApp bridge recovered", msg)
	}
}

// CheckLongDisconnect alerts once if the connection has been down longer than
// disconnectAlertAfter.
func (a *Alerter) CheckLongDisconnect() {
	a.mu.Lock()
	since := a.state.DownSince
	if since.IsZero() || a.state.Alerted || time.Since(since) < disconnectAlertAfter {
		a.mu.Unlock()
		return
	}
	a.state.Alerted = true
	a.state.Reason = "disconnected"
	a.saveLocked()
	a.mu.Unlock()
	a.Send("WhatsApp bridge disconnected",
		fmt.Sprintf("Not connected for %s and not recovering. Check the network and pm2 logs whatsapp-bridge.",
			time.Since(since).Round(time.Minute)))
}

// Fatal alerts (once per outage and reason) and exits with code.
func (a *Alerter) Fatal(reason, title, text string, code int) {
	a.mu.Lock()
	if a.state.DownSince.IsZero() {
		a.state.DownSince = time.Now()
	}
	already := a.state.Alerted && a.state.Reason == reason
	a.state.Alerted = true
	a.state.Reason = reason
	a.saveLocked()
	a.mu.Unlock()
	if already {
		a.logger.Errorf("%s: %s (already alerted for this outage)", title, text)
	} else {
		a.Send(title, text)
	}
	os.Exit(code)
}

// HandleEvent reacts to whatsmeow connection events. Fatal ones exit.
func (a *Alerter) HandleEvent(evt interface{}) {
	switch v := evt.(type) {
	case *events.Connected:
		a.MarkConnected()
	case *events.Disconnected, *events.KeepAliveTimeout:
		a.MarkDown()
	case *events.ConnectFailure:
		a.MarkDown()
	case *events.ClientOutdated:
		a.Fatal("client_outdated", "WhatsApp bridge: client outdated (405)",
			"WhatsApp rejected the client version. Bump go.mau.fi/whatsmeow, rebuild, then pm2 restart whatsapp-bridge.",
			exitClientOutdated)
	case *events.LoggedOut:
		a.Fatal("logged_out", "WhatsApp bridge: logged out",
			"The linked device was logged out. Re-pair: run the bridge in a terminal and scan the QR code.",
			exitLoggedOut)
	case *events.TemporaryBan:
		a.Fatal("temp_ban", "WhatsApp bridge: temporarily banned",
			fmt.Sprintf("WhatsApp temporarily banned this account (%s, expires in %s). Wait, then pm2 restart whatsapp-bridge.", v.Code, v.Expire),
			exitTempBanned)
	case *events.StreamReplaced:
		a.Fatal("stream_replaced", "WhatsApp bridge: replaced by another session",
			"Another client connected with the same session. Stop the other copy, then pm2 restart whatsapp-bridge.",
			exitStreamReplaced)
	}
}

// Watch polls the client and alerts on long disconnects that whatsmeow's
// auto-reconnect does not fix.
func (a *Alerter) Watch(client *whatsmeow.Client) {
	for range time.Tick(watchdogInterval) {
		if client.IsConnected() && client.IsLoggedIn() {
			continue
		}
		a.MarkDown()
		a.CheckLongDisconnect()
	}
}
