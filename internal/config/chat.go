package config

import (
	"errors"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Chat struct {
	Enabled         bool
	AnalysisEnabled bool
	AppID           int
	AppHash         string `json:"-" yaml:"-"`
	SessionFile     string
	OwnerID, ID     int64
	InitialHistory  time.Duration
	PollInterval    time.Duration
}

func (c Chat) ValidateLogin() error {
	if c.AppID == 0 || c.AppHash == "" {
		return errors.New("set AGENT_CHAT_API_ID and AGENT_CHAT_API_HASH to authorize the Telegram account")
	}
	return nil
}

func loadChat(value func(string) (string, bool), allowed []int64, botEnabled, databaseEnabled bool) (Chat, error) {
	cfg := Chat{SessionFile: ".telegram-user.session", InitialHistory: 5 * 24 * time.Hour, PollInterval: 30 * time.Second}
	if v, ok := value("AGENT_CHAT_ENABLED"); ok {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return Chat{}, errors.New("AGENT_CHAT_ENABLED must be true or false")
		}
		cfg.Enabled = enabled
	}
	if v, ok := value("AGENT_CHAT_ANALYSIS"); ok {
		switch v {
		case "off":
		case "ollama":
			cfg.AnalysisEnabled = true
		default:
			return Chat{}, errors.New("AGENT_CHAT_ANALYSIS must be off or ollama")
		}
	}
	if v, ok := value("AGENT_CHAT_API_ID"); ok && strings.TrimSpace(v) != "" {
		id, err := strconv.ParseInt(strings.TrimSpace(v), 10, 32)
		if err != nil || id <= 0 {
			return Chat{}, errors.New("AGENT_CHAT_API_ID must be a positive integer")
		}
		cfg.AppID = int(id)
	}
	if v, ok := value("AGENT_CHAT_API_HASH"); ok {
		cfg.AppHash = strings.TrimSpace(v)
	}
	if v, ok := value("AGENT_CHAT_SESSION_FILE"); ok {
		cfg.SessionFile = strings.TrimSpace(v)
		if filepath.Ext(cfg.SessionFile) != ".session" {
			return Chat{}, errors.New("AGENT_CHAT_SESSION_FILE must be a path ending in .session")
		}
	}
	if len(allowed) == 1 {
		cfg.OwnerID = allowed[0]
	}
	if v, ok := value("AGENT_CHAT_OWNER_ID"); ok {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id <= 0 {
			return Chat{}, errors.New("AGENT_CHAT_OWNER_ID must be a positive user ID")
		}
		cfg.OwnerID = id
	}
	if v, ok := value("AGENT_CHAT_ID"); ok {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil || id >= 0 || id == -1000000000000 {
			return Chat{}, errors.New("AGENT_CHAT_ID must be a negative group ID shown by -chat-login")
		}
		cfg.ID = id
	}
	if v, ok := value("AGENT_CHAT_HISTORY_DAYS"); ok {
		const day = 24 * time.Hour
		days, err := strconv.ParseInt(v, 10, 64)
		if err != nil || days < 1 || days > math.MaxInt64/int64(day) {
			return Chat{}, errors.New("AGENT_CHAT_HISTORY_DAYS must be a positive number of days that fits in a duration")
		}
		cfg.InitialHistory = time.Duration(days) * day
	}
	if v, ok := value("AGENT_CHAT_POLL_INTERVAL"); ok {
		interval, err := time.ParseDuration(v)
		if err != nil || interval < 15*time.Second || interval > time.Hour {
			return Chat{}, errors.New("AGENT_CHAT_POLL_INTERVAL must be between 15s and 1h")
		}
		cfg.PollInterval = interval
	}
	if cfg.AnalysisEnabled && !cfg.Enabled {
		return Chat{}, errors.New("AGENT_CHAT_ANALYSIS=ollama requires AGENT_CHAT_ENABLED=true")
	}
	if cfg.Enabled {
		if err := cfg.ValidateLogin(); err != nil {
			return Chat{}, err
		}
		if !databaseEnabled {
			return Chat{}, errors.New("Telegram chat import requires AGENT_DATABASE_ENABLED=true")
		}
		if cfg.OwnerID <= 0 || botEnabled && !slices.Contains(allowed, cfg.OwnerID) {
			return Chat{}, errors.New("set AGENT_CHAT_OWNER_ID to the authorized Telegram user ID")
		}
		if cfg.ID == 0 {
			return Chat{}, errors.New("set AGENT_CHAT_ID to one test group shown by -chat-login")
		}
	}
	return cfg, nil
}
