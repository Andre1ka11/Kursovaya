// Package schedule adapts YAML files and iCalendar feeds to the schedule use case.
package schedule

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"study-agent/internal/config"
	"study-agent/internal/domain"
	"study-agent/internal/usecase"
)

const (
	maxFeedBytes = 4 << 20
	maxLessons   = usecase.MaxScheduleLessons
)

func NewSources(cfg config.Schedule, zone *time.Location) []usecase.ScheduleSource {
	var sources []usecase.ScheduleSource
	if cfg.YAMLPath != "" {
		sources = append(sources, usecase.ScheduleSource{Name: "yaml", Load: func(ctx context.Context, from, before time.Time) ([]domain.Lesson, error) {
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
		sources = append(sources, usecase.ScheduleSource{Name: "ical", OwnerID: cfg.CalendarOwnerID, Load: func(ctx context.Context, from, before time.Time) ([]domain.Lesson, error) {
			return fetchICS(ctx, client, cfg.CalendarURL, zone, from, before)
		}})
	}
	return sources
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
