package main

import (
	"os"
	"testing"
	"time"

	waLog "go.mau.fi/whatsmeow/util/log"
)

func TestAlerterOncePerOutage(t *testing.T) {
	dir := t.TempDir()
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	os.Chdir(dir)
	os.Mkdir("store", 0755)
	t.Setenv("TELERT_WEBHOOK_ID", "")

	a := NewAlerter(waLog.Noop)
	a.MarkDown()
	a.CheckLongDisconnect()
	if a.state.Alerted {
		t.Fatal("alerted before the threshold")
	}
	a.state.DownSince = time.Now().Add(-10 * time.Minute)
	a.CheckLongDisconnect()
	if !a.state.Alerted {
		t.Fatal("did not alert after the threshold")
	}

	// A restart during the same outage keeps the alerted state.
	b := NewAlerter(waLog.Noop)
	if !b.state.Alerted || b.state.Reason != "disconnected" {
		t.Fatalf("state not persisted: %+v", b.state)
	}

	b.MarkConnected()
	if _, err := os.Stat(alertStatePath); !os.IsNotExist(err) {
		t.Fatal("state file not cleared on connect")
	}
}
