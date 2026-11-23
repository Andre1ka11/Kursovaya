package schedule

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"study-agent/internal/domain"
)

func TestYAMLWeekParityAcrossYearAndTimezone(t *testing.T) {
	input := `first_week: '2026-12-28'
timezone: Europe/Moscow
lessons:
  - id: odd
    title: Odd
    weekday: monday
    week: odd
    start: '18:00'
    end: '21:00'
  - id: even
    title: Even
    weekday: monday
    week: even
    start: '18:00'
    end: '21:00'
`
	from := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	items, err := parseYAML([]byte(input), time.UTC, from, from.AddDate(0, 0, 16))
	if err != nil || len(items) != 3 {
		t.Fatalf("schedule: %v %v", items, err)
	}
	want := map[string][]int{"Odd": {28, 11}, "Even": {4}}
	for _, l := range items {
		days := want[l.Title]
		if len(days) == 0 || l.StartsAt.Day() != days[0] || l.StartsAt.UTC().Hour() != 15 {
			t.Fatalf("unexpected lesson: %+v", l)
		}
		want[l.Title] = days[1:]
	}
	if _, err := parseYAML([]byte(strings.Replace(input, "2026-12-28", "2026-12-29", 1)), time.UTC, from, from.AddDate(0, 0, 16)); err == nil {
		t.Fatal("non-Monday anchor accepted")
	}
}

func TestICSFetchExpandsAndOverridesOccurrences(t *testing.T) {
	feed := `BEGIN:VCALENDAR
VERSION:2.0
BEGIN:VEVENT
UID:weekly
DTSTART;TZID=Europe/Moscow:20261123T180000
DTEND;TZID=Europe/Moscow:20261123T193000
RRULE:FREQ=WEEKLY;COUNT=5
EXDATE;TZID=Europe/Moscow:20261130T180000
RDATE;TZID=Europe/Moscow:20261228T180000
SUMMARY:Class\, A
LOCATION:Room 1
END:VEVENT
BEGIN:VEVENT
UID:weekly
RECURRENCE-ID;TZID=Europe/Moscow:20261207T180000
DTSTART;TZID=Europe/Moscow:20261208T200000
SUMMARY:Moved
END:VEVENT
BEGIN:VEVENT
UID:weekly
RECURRENCE-ID:20261214T150000Z
STATUS:CANCELLED
END:VEVENT
BEGIN:VEVENT
UID:one
DTSTART:20261124T150000Z
DURATION:PT45M
SUMMARY:One
END:VEVENT
BEGIN:VEVENT
UID:all-day
DTSTART;VALUE=DATE:20261124
SUMMARY:All day
END:VEVENT
END:VCALENDAR`
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s", r.Method)
		}
		fmt.Fprintln(w, strings.ReplaceAll(feed, "\n", "\r\n"))
	}))
	defer server.Close()
	from := time.Date(2026, 11, 23, 0, 0, 0, 0, time.UTC)
	items, err := fetchICS(context.Background(), server.Client(), server.URL, time.UTC, from, from.AddDate(0, 0, 90))
	if err != nil || len(items) != 5 {
		t.Fatalf("calendar: %+v %v", items, err)
	}
	byID := make(map[string]domain.Lesson)
	for _, l := range items {
		byID[l.SourceID] = l
	}
	moved := byID["repeat/weekly/2026-12-07T15:00:00Z"]
	if moved.Title != "Moved" || moved.StartsAt.UTC().Format(time.RFC3339) != "2026-12-08T17:00:00Z" ||
		moved.EndsAt.Sub(moved.StartsAt) != 90*time.Minute || moved.Location != "Room 1" {
		t.Fatalf("invalid override: %+v", moved)
	}
	if extra := byID["repeat/weekly/2026-12-28T15:00:00Z"]; extra.Title != "Class, A" {
		t.Fatalf("RDATE missing or title escaped incorrectly: %+v", extra)
	}
	if single := byID["single/one"]; single.EndsAt.Sub(single.StartsAt) != 45*time.Minute {
		t.Fatalf("single appointment lost: %+v", single)
	}
	for _, id := range []string{"repeat/weekly/2026-11-30T15:00:00Z", "repeat/weekly/2026-12-14T15:00:00Z"} {
		if _, ok := byID[id]; ok {
			t.Fatalf("canceled occurrence imported: %s", id)
		}
	}
}

func TestPrivateCalendarIsNotReadForOtherUsers(t *testing.T) {
	repo := &snapshotSpy{}
	s := &Syncer{store: repo, zone: time.UTC, gate: make(chan struct{}, 1),
		sources: []source{{name: "ical", ownerID: 42, load: func(context.Context, time.Time, time.Time) ([]domain.Lesson, error) { return nil, nil }}}}
	if len(s.Sync(context.Background(), 99)) != 0 || len(repo.sources) != 0 {
		t.Fatal("another user accessed the private calendar")
	}
	if len(s.Sync(context.Background(), 42)) != 1 || len(repo.sources) != 1 {
		t.Fatal("calendar owner could not refresh the calendar")
	}
}

type snapshotSpy struct{ sources []string }

func (r *snapshotSpy) ReplaceLessons(_ context.Context, _ int64, source string, _ time.Time, _ []domain.Lesson) error {
	r.sources = append(r.sources, source)
	return nil
}

func TestSyncPreservesFailedSourceAndUpdatesOtherSource(t *testing.T) {
	repo := &snapshotSpy{}
	s := &Syncer{store: repo, zone: time.UTC, gate: make(chan struct{}, 1), logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		sources: []source{
			{name: "ical", load: func(ctx context.Context, from, before time.Time) ([]domain.Lesson, error) {
				return parseICS(ctx, []byte("BEGIN:VCALENDAR\nBEGIN:VEVENT\n"), time.UTC, from, before)
			}},
			{name: "yaml", load: func(context.Context, time.Time, time.Time) ([]domain.Lesson, error) { return nil, nil }},
		}}
	results := s.Sync(context.Background(), 42)
	if len(results) != 2 || results[0].Err == nil || results[1].Err != nil || strings.Join(repo.sources, ",") != "yaml" {
		t.Fatalf("failed import overwrote saved calendar or blocked other source: %+v %+v", results, repo.sources)
	}
}
