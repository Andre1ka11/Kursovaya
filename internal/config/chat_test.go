package config

import (
	"testing"
	"time"
)

func TestChatImportRequiresDatabaseAndTheConfiguredOwner(t *testing.T) {
	values := map[string]string{
		"AGENT_CHAT_ENABLED":  "true",
		"AGENT_CHAT_API_ID":   "123",
		"AGENT_CHAT_API_HASH": "test-app-hash",
		"AGENT_CHAT_ID":       "-1001234567890",
	}
	read := func(name string) (string, bool) {
		value, ok := values[name]
		return value, ok
	}
	if _, err := loadChat(read, []int64{42}, true, false); err == nil {
		t.Fatal("import enabled without a database")
	}
	got, err := loadChat(read, []int64{42}, true, true)
	if err != nil || got.OwnerID != 42 || got.InitialHistory != 5*24*time.Hour || !got.Enabled {
		t.Fatalf("unexpected settings: enabled=%v owner=%d initial history=%v err=%v", got.Enabled, got.OwnerID, got.InitialHistory, err)
	}
	values["AGENT_CHAT_HISTORY_DAYS"] = "7"
	got, err = loadChat(read, []int64{42}, true, true)
	if err != nil || got.InitialHistory != 7*24*time.Hour {
		t.Fatalf("custom initial history = %v, %v", got.InitialHistory, err)
	}
	values["AGENT_CHAT_OWNER_ID"] = "99"
	if _, err := loadChat(read, []int64{42}, true, true); err == nil {
		t.Fatal("owner outside the bot allowlist")
	}
}
