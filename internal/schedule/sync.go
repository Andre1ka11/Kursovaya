// Package schedule imports read-only timetable snapshots into the lesson store.
package schedule

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"time"

	"study-agent/internal/config"
	"study-agent/internal/domain"
)

const (
	maxFeedBytes = 4 << 20
	maxLessons   = 4000
)

type Repository interface {
	ReplaceLessons(context.Context, int64, string, time.Time, []domain.Lesson) error
}

type source struct {
	name    string
	load    func(context.Context, time.Time, time.Time) ([]domain.Lesson, error)
	ownerID int64
}

type Result struct {
	Source string
	Count  int
	Err    error
}

type Syncer struct {
	store   Repository
	sources []source
	zone    *time.Location
	owners  []int64
	logger  *slog.Logger
	gate    chan struct{}
}

func New(cfg config.Schedule, store Repository, zone *time.Location, owners []int64, logger *slog.Logger) *Syncer {
	s := &Syncer{store: store, zone: zone, owners: owners, logger: logger, gate: make(chan struct{}, 1)}
	if cfg.YAMLPath != "" {
		s.sources = append(s.sources, source{name: "yaml", load: func(ctx context.Context, from, before time.Time) ([]domain.Lesson, error) {
			file, err := os.Open(cfg.YAMLPath)
			if err != nil {
				return nil, errors.New("не удалось открыть файл расписания")
			}
			defer file.Close()
			data, err := readFeed(file)
			if err != nil {
				return nil, err
			}
			return parseYAML(data, zone, from, before)
		}})
	}
	if cfg.CalendarURL != "" && cfg.CalendarOwnerID > 0 {
		client := &http.Client{
			Timeout: 8 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if len(via) >= 5 || req.URL.Scheme != "https" || req.URL.Host != via[0].URL.Host {
					return errors.New("calendar redirect rejected")
				}
				return nil
			},
		}
		s.sources = append(s.sources, source{name: "ical", ownerID: cfg.CalendarOwnerID, load: func(ctx context.Context, from, before time.Time) ([]domain.Lesson, error) {
			return fetchICS(ctx, client, cfg.CalendarURL, zone, from, before)
		}})
	}
	return s
}

func readFeed(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxFeedBytes+1))
	if err != nil || len(data) > maxFeedBytes {
		return nil, errors.New("источник не удалось прочитать или он больше 4 МиБ")
	}
	return data, nil
}

func fetchICS(ctx context.Context, client *http.Client, link string, zone *time.Location, from, before time.Time) ([]domain.Lesson, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, errors.New("неверная ссылка iCal")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("не удалось загрузить календарь по HTTPS")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("календарь вернул HTTP %d", resp.StatusCode)
	}
	data, err := readFeed(resp.Body)
	if err != nil {
		return nil, err
	}
	return parseICS(ctx, data, zone, from, before)
}

func (s *Syncer) Sync(ctx context.Context, owner int64) []Result {
	return s.sync(ctx, []int64{owner})
}

func (s *Syncer) sync(ctx context.Context, owners []int64) []Result {
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return []Result{{Err: ctx.Err()}}
	}
	now := time.Now().In(s.zone)
	from := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, s.zone)
	before := from.AddDate(0, 0, 90)
	results := make([]Result, 0, len(s.sources))
	for _, src := range s.sources {
		recipients := owners
		if src.ownerID != 0 {
			if !slices.Contains(owners, src.ownerID) {
				continue
			}
			recipients = []int64{src.ownerID}
		}
		items, err := src.load(ctx, from, before)
		if err == nil && len(items) > maxLessons {
			err = errors.New("слишком много занятий в календаре")
		}
		result := Result{Source: src.name, Err: err}
		if err == nil {
			for _, owner := range recipients {
				if err := s.store.ReplaceLessons(ctx, owner, src.name, from, items); err != nil {
					result.Err = errors.New("не удалось сохранить занятия в БД")
				}
			}
			result.Count = len(items)
		}
		results = append(results, result)
	}
	return results
}

func (s *Syncer) Run(ctx context.Context) error {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			s.Refresh(ctx)
		}
	}
}

func (s *Syncer) Refresh(ctx context.Context) {
	refresh, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, result := range s.sync(refresh, s.owners) {
		if ctx.Err() != nil {
			break
		}
		if result.Err != nil {
			s.logger.Warn("schedule sync failed", "source", result.Source, "reason", result.Err)
		} else {
			s.logger.Info("schedule synced", "source", result.Source, "lessons", result.Count)
		}
	}
}
