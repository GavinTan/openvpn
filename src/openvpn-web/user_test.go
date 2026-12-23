package main

import (
	"os"
	"path"
	"testing"
)

func TestQueueClientIPIsScopedToUsername(t *testing.T) {
	dataDir := t.TempDir()

	if err := queueClientIP(dataDir, "tw-claude", "10.8.0.210"); err != nil {
		t.Fatalf("queue tw-claude IP: %v", err)
	}
	if err := queueClientIP(dataDir, "yuenan", "10.8.0.220"); err != nil {
		t.Fatalf("queue yuenan IP: %v", err)
	}

	for _, test := range []struct {
		username string
		want     string
	}{
		{username: "tw-claude", want: "10.8.0.210"},
		{username: "yuenan", want: "10.8.0.220"},
	} {
		data, err := os.ReadFile(queuedClientIPPath(dataDir, test.username))
		if err != nil {
			t.Fatalf("read %s queued IP: %v", test.username, err)
		}
		if got := string(data); got != test.want {
			t.Errorf("%s queued IP = %q, want %q", test.username, got, test.want)
		}
	}

	if _, err := os.Stat(path.Join(dataDir, ".ovip")); !os.IsNotExist(err) {
		t.Fatalf("legacy global queue should not be created, stat error = %v", err)
	}
}

func TestQueueClientIPClearsAddressForUser(t *testing.T) {
	dataDir := t.TempDir()
	username := "tw-claude"

	if err := queueClientIP(dataDir, username, "10.8.0.210"); err != nil {
		t.Fatalf("queue fixed IP: %v", err)
	}
	if err := queueClientIP(dataDir, username, ""); err != nil {
		t.Fatalf("clear fixed IP: %v", err)
	}
	if _, err := os.Stat(queuedClientIPPath(dataDir, username)); !os.IsNotExist(err) {
		t.Fatalf("user queued IP should be removed, stat error = %v", err)
	}
}
