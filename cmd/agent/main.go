package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"study-agent/internal/app"
	"study-agent/internal/config"
	"study-agent/internal/reminder"
	"study-agent/internal/schedule"
	"study-agent/internal/storage/postgres"
	"study-agent/internal/telegram"
	"study-agent/internal/telegram/chat"
	"study-agent/internal/telegram/dialog"
	"study-agent/internal/usecase"
)

func main() {
	os.Exit(run())
}

func run() (exitCode int) {
	configPath := flag.String("config", "configs/agent.yaml", "path to the YAML configuration")
	checkConfig := flag.Bool("check-config", false, "validate configuration and exit")
	checkDB := flag.Bool("check-db", false, "connect to PostgreSQL and exit without migrations")
	migrate := flag.Bool("migrate", false, "apply database migrations and exit")
	chatBackfill := flag.Bool("chat-backfill", false, "refresh saved history and forum topics for the configured chat")
	chatLogin := flag.Bool("chat-login", false, "authorize a Telegram user and list available groups")
	extract := flag.Bool("extract", false, "preview rule-based task candidates from the configured chat")
	applyExtracted := flag.Bool("apply-extracted", false, "save rule-based task candidates from the configured chat")
	extractText := flag.String("extract-text", "", "preview task candidates from a supplied message")
	extractMode := flag.String("extract-mode", "ollama", "extraction mode: ollama or rules")
	flag.Parse()
	var readText, modeSpecified bool
	flag.Visit(func(f *flag.Flag) {
		readText = readText || f.Name == "extract-text"
		modeSpecified = modeSpecified || f.Name == "extract-mode"
	})
	if modeSpecified && !readText && !*applyExtracted {
		fmt.Fprintln(os.Stderr, "-extract-mode requires -extract-text or -apply-extracted")
		return 1
	}
	if modeSpecified && *extractMode != "ollama" && *extractMode != "rules" {
		fmt.Fprintln(os.Stderr, "-extract-mode must be ollama or rules")
		return 1
	}
	modeCount := 0
	for _, selected := range []bool{*checkConfig, *checkDB, *migrate, *chatLogin, *extract, *chatBackfill || *applyExtracted, readText} {
		if selected {
			modeCount++
		}
	}
	if modeCount > 1 {
		fmt.Fprintln(os.Stderr, "choose one mode (only -chat-backfill and -apply-extracted can be combined)")
		return 1
	}
	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments:", flag.Args())
		return 1
	}

	cfg, err := config.Load(*configPath, ".env")
	if err != nil {
		fmt.Fprintln(os.Stderr, "configuration error:", err)
		return 1
	}

	options := &slog.HandlerOptions{Level: cfg.LogLevel}
	var handler slog.Handler
	if cfg.LogFormat == "json" {
		handler = slog.NewJSONHandler(os.Stderr, options)
	} else {
		handler = slog.NewTextHandler(os.Stderr, options)
	}
	logger := slog.New(handler).With("app", "study-agent")

	if *checkConfig {
		logger.Info("configuration valid", "config", *configPath, "timezone", cfg.Timezone.String(), "telegram_enabled", cfg.Telegram.Enabled, "database_enabled", cfg.Database.Enabled,
			"chat_enabled", cfg.Chat.Enabled, "chat_analysis_enabled", cfg.Chat.AnalysisEnabled, "reminders_enabled", cfg.Reminders.Enabled, "quiet_hours_enabled", cfg.Reminders.QuietStart != cfg.Reminders.QuietEnd)
		return 0
	}

	if *chatLogin {
		if err := chat.Login(context.Background(), cfg.Chat, os.Stdin, os.Stdout); err != nil {
			logger.Error("telegram chat login failed", "error", err)
			return 1
		}
		return 0
	}

	// This context requests shutdown. It is not the timeout for draining workers.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if readText {
		if err := previewText(ctx, cfg, *extractMode, *extractText, os.Stdout, logger); err != nil {
			logger.Error("text extraction preview failed", "error", err)
			return 1
		}
		return 0
	}
	if (*checkDB || *migrate || *chatBackfill || *extract || *applyExtracted) && !cfg.Database.Enabled {
		logger.Error("database is disabled; set AGENT_DATABASE_ENABLED=true")
		return 1
	}
	if *applyExtracted && (cfg.Chat.ID == 0 || cfg.Chat.OwnerID <= 0) {
		logger.Error("set AGENT_CHAT_ID and configure the chat owner for -apply-extracted")
		return 1
	}
	applyModel := *applyExtracted && modeSpecified && *extractMode == "ollama"
	if applyModel && !cfg.Chat.AnalysisEnabled {
		logger.Error("set AGENT_CHAT_ANALYSIS=ollama to enable model analysis for this chat")
		return 1
	}
	var store *postgres.Store
	if cfg.Database.Enabled {
		db, err := postgres.Open(ctx, cfg.Database)
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			logger.Error("cannot connect to database", "error", err)
			return 1
		}
		defer func() {
			closeCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
			defer cancel()
			if err := db.Close(closeCtx); err != nil {
				logger.Error("database close timed out")
				exitCode = 1
			} else {
				logger.Info("database closed")
			}
		}()
		logger.Info("database connected")
		store = db
		if *checkDB {
			return 0
		}
		if *extract {
			if err := previewExtraction(ctx, cfg, db, os.Stdout, logger); err != nil {
				logger.Error("extraction preview failed", "error", err)
				return 1
			}
			return 0
		}
		migrationCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = db.Migrate(migrationCtx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			logger.Error("database migration failed", "error", err)
			return 1
		}
		logger.Info("database migrations applied")
		if *migrate {
			return 0
		}
		if *chatBackfill {
			if err := backfillChat(ctx, cfg, db, logger); err != nil {
				logger.Error("chat history backfill failed", "error", err)
				return 1
			}
			if !*applyExtracted {
				return 0
			}
		}
		if *applyExtracted {
			apply := applyExtraction
			if applyModel {
				apply = applyModelExtraction
			}
			if err := apply(ctx, cfg, db, logger); err != nil {
				logger.Error("extracted task import failed", "error", err)
				return 1
			}
			return 0
		}
	}

	var workers []app.Worker
	if cfg.Telegram.Enabled {
		var tasks *usecase.Tasks
		var calendar dialog.CalendarSync
		if store != nil {
			tasks = usecase.NewTasks(store, store, store)
			sources := schedule.NewSources(cfg.Schedule, cfg.Timezone)
			if len(sources) > 0 {
				syncer := usecase.NewSchedule(store, sources, cfg.Timezone)
				calendar = syncer
				worker := schedule.NewWorker(syncer, cfg.Telegram.AllowedUserIDs, logger)
				worker.Refresh(ctx)
				workers = append(workers, worker)
			}
		}
		commands := dialog.NewCommands(tasks, calendar, cfg.Timezone)
		if ctx.Err() != nil {
			return 0
		}
		client, err := telegram.New(cfg.Telegram, commands, logger)
		if err != nil {
			logger.Error("cannot initialize Telegram bot", "error", err)
			return 1
		}
		workers = append(workers, client)
		if cfg.Reminders.Enabled && store != nil {
			options := reminder.Options{
				PollInterval: cfg.Reminders.PollInterval,
				QuietStart:   cfg.Reminders.QuietStart,
				QuietEnd:     cfg.Reminders.QuietEnd,
			}
			workers = append(workers, reminder.New(store, client, options, cfg.Timezone, cfg.Telegram.AllowedUserIDs, logger))
		}
	}
	if cfg.Chat.Enabled {
		workers = append(workers, newChatWorker(cfg.Chat, store, logger))
	}
	if cfg.Chat.AnalysisEnabled {
		worker, err := newChatAnalysisWorker(cfg, store, logger)
		if err != nil {
			logger.Error("cannot initialize Telegram chat analysis", "error", err)
			return 1
		}
		workers = append(workers, worker)
	}
	appOptions := app.Options{
		Timezone:          cfg.Timezone,
		HeartbeatInterval: cfg.HeartbeatInterval,
		ShutdownTimeout:   cfg.ShutdownTimeout,
	}
	if err := app.New(appOptions, logger, workers...).Run(ctx); err != nil {
		logger.Error("agent failed", "error", err)
		return 1
	}
	return 0
}
