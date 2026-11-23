package schedule

import (
	"bytes"
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	ics "github.com/arran4/golang-ical"
	"github.com/teambition/rrule-go"

	"study-agent/internal/domain"
)

var errCalendar = errors.New("не удалось разобрать события iCalendar")

type eventSeries struct {
	base       *ics.VEvent
	exceptions []*ics.VEvent
}

func parseICS(ctx context.Context, data []byte, zone *time.Location, from, before time.Time) ([]domain.Lesson, error) {
	trimmed := bytes.TrimSpace(data)
	if !bytes.HasPrefix(trimmed, []byte("BEGIN:VCALENDAR")) || !bytes.HasSuffix(trimmed, []byte("END:VCALENDAR")) {
		return nil, errCalendar
	}
	cal, err := ics.ParseCalendar(bytes.NewReader(trimmed))
	if err != nil {
		return nil, errCalendar
	}
	for _, p := range cal.CalendarProperties {
		switch p.IANAToken {
		case "METHOD":
			if !strings.EqualFold(p.Value, "PUBLISH") {
				return nil, errors.New("ожидается полный календарь iCal")
			}
		case "X-WR-TIMEZONE":
			if zone, err = time.LoadLocation(p.Value); err != nil {
				return nil, errors.New("неизвестный часовой пояс iCalendar")
			}
		}
	}
	series := make(map[string]*eventSeries)
	for _, e := range cal.Events() {
		uid := prop(e, "UID")
		if uid == "" {
			return nil, errCalendar
		}
		group := series[uid]
		if group == nil {
			group = &eventSeries{}
			series[uid] = group
		}
		if e.GetProperty("RECURRENCE-ID") != nil {
			group.exceptions = append(group.exceptions, e)
		} else if group.base == nil {
			group.base = e
		} else {
			return nil, errCalendar
		}
	}
	var lessons []domain.Lesson
	budget := 50000
	for uid, group := range series {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		items, err := group.expand(ctx, uid, zone, from, before, &budget)
		if err != nil {
			return nil, err
		}
		if len(lessons)+len(items) > maxLessons {
			return nil, errors.New("слишком много событий в календаре")
		}
		lessons = append(lessons, items...)
	}
	return lessons, nil
}

func (g *eventSeries) expand(ctx context.Context, uid string, zone *time.Location, from, before time.Time, budget *int) ([]domain.Lesson, error) {
	base := g.base
	if base != nil && (canceled(base) || allDay(base.GetProperty("DTSTART"))) {
		return nil, nil
	}
	var start time.Time
	if base != nil {
		var err error
		start, err = readDate(base.GetProperty("DTSTART"), zone)
		if err != nil {
			return nil, err
		}
		zone = start.Location()
	}
	overrides := make(map[time.Time]bool)
	var lessons []domain.Lesson
	add := func(e *ics.VEvent, key string, at time.Time, duration time.Duration) error {
		if at.Before(from) || !at.Before(before) {
			return nil
		}
		if len(lessons) >= maxLessons {
			return errors.New("слишком много повторов события")
		}
		title := strings.TrimSpace(ics.FromText(prop(e, "SUMMARY")))
		if title == "" && base != nil {
			title = strings.TrimSpace(ics.FromText(prop(base, "SUMMARY")))
		}
		if title == "" {
			title = "Событие календаря"
		}
		location := e.GetProperty("LOCATION")
		if location == nil && base != nil {
			location = base.GetProperty("LOCATION")
		}
		l := domain.Lesson{SourceID: key, Title: title, StartsAt: at, EndsAt: at.Add(duration)}
		if location != nil {
			l.Location = ics.FromText(location.Value)
		}
		lessons = append(lessons, l)
		return nil
	}
	instanceKey := func(at time.Time) string { return "repeat/" + uid + "/" + at.UTC().Format(time.RFC3339) }
	var duration time.Duration
	if base != nil {
		var err error
		duration, err = eventDuration(base, start, time.Minute)
		if err != nil {
			return nil, err
		}
	}
	for _, e := range g.exceptions {
		id := e.GetProperty("RECURRENCE-ID")
		if allDay(id) {
			continue
		}
		if len(id.ICalParameters["RANGE"]) != 0 {
			return nil, errors.New("iCalendar RANGE у переноса серии не поддерживается")
		}
		original, err := readDate(id, zone)
		if err != nil || overrides[original.UTC()] {
			return nil, errCalendar
		}
		overrides[original.UTC()] = true
		if canceled(e) || allDay(e.GetProperty("DTSTART")) {
			continue
		}
		at, err := readDate(e.GetProperty("DTSTART"), zone)
		if err != nil {
			return nil, err
		}
		length, err := eventDuration(e, at, max(duration, time.Minute))
		if err != nil {
			return nil, err
		}
		if err := add(e, instanceKey(original), at, length); err != nil {
			return nil, err
		}
	}
	if base == nil {
		return lessons, nil
	}
	rule := base.GetProperty("RRULE")
	rdates := base.GetProperties("RDATE")
	if rule == nil && len(rdates) == 0 && len(g.exceptions) == 0 {
		err := add(base, "single/"+uid, start, duration)
		return lessons, err
	}
	if err := eachDate(base.GetProperties("EXDATE"), zone, func(at time.Time) error {
		overrides[at.UTC()] = true
		return nil
	}); err != nil {
		return nil, err
	}
	appendOccurrence := func(at time.Time) error {
		if overrides[at.UTC()] || at.Before(from) || !at.Before(before) {
			return nil
		}
		overrides[at.UTC()] = true
		return add(base, instanceKey(at), at, duration)
	}
	if err := appendOccurrence(start); err != nil {
		return nil, err
	}
	if err := eachDate(rdates, zone, appendOccurrence); err != nil {
		return nil, err
	}
	if rule != nil {
		opt, err := rrule.StrToROptionInLocation(rule.Value, zone)
		if err != nil || opt.Freq > rrule.DAILY {
			return nil, errors.New("неподдерживаемое правило повторов iCalendar")
		}
		opt.Dtstart = start
		r, err := rrule.NewRRule(*opt)
		if err != nil {
			return nil, errCalendar
		}
		next := r.Iterator()
		for at, ok := next(); ok && at.Before(before); at, ok = next() {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			*budget = *budget - 1
			if *budget < 0 {
				return nil, errors.New("слишком много повторов в календаре")
			}
			if err := appendOccurrence(at); err != nil {
				return nil, err
			}
		}
	}
	return lessons, nil
}

func prop(e *ics.VEvent, name ics.ComponentProperty) string {
	if p := e.GetProperty(name); p != nil {
		return p.Value
	}
	return ""
}

func canceled(e *ics.VEvent) bool { return strings.EqualFold(prop(e, "STATUS"), "CANCELLED") }

func allDay(p *ics.IANAProperty) bool {
	if p == nil || len(p.Value) != 8 {
		return false
	}
	_, err := time.Parse("20060102", p.Value)
	return err == nil
}

func readDate(p *ics.IANAProperty, zone *time.Location) (time.Time, error) {
	if p == nil {
		return time.Time{}, errCalendar
	}
	if strings.HasSuffix(p.Value, "Z") {
		t, err := time.Parse("20060102T150405Z", p.Value)
		if err == nil {
			return t, nil
		}
		return time.Time{}, errCalendar
	}
	if tz := p.ICalParameters["TZID"]; len(tz) > 0 {
		var err error
		if zone, err = time.LoadLocation(tz[0]); err != nil {
			return time.Time{}, errors.New("неизвестный часовой пояс iCalendar")
		}
	}
	t, err := time.ParseInLocation("20060102T150405", p.Value, zone)
	if err != nil || t.Format("20060102T150405") != p.Value {
		return time.Time{}, errCalendar
	}
	return t, nil
}

func eachDate(properties []*ics.IANAProperty, zone *time.Location, fn func(time.Time) error) error {
	for _, p := range properties {
		for _, value := range strings.Split(p.Value, ",") {
			entry := *p
			entry.Value = value
			at, err := readDate(&entry, zone)
			if err != nil {
				return err
			}
			if err := fn(at); err != nil {
				return err
			}
		}
	}
	return nil
}

var durationPattern = regexp.MustCompile(`^\+?P(?:(\d{1,4})W|(?:(\d{1,4})D)?(?:T(?:(\d{1,4})H)?(?:(\d{1,4})M)?(?:(\d{1,4})S)?)?)$`)

func eventDuration(e *ics.VEvent, start time.Time, fallback time.Duration) (time.Duration, error) {
	if end := e.GetProperty("DTEND"); end != nil {
		at, err := readDate(end, start.Location())
		if err != nil || at.Before(start) {
			return 0, errCalendar
		}
		if at.Equal(start) {
			return time.Minute, nil
		}
		return at.Sub(start), nil
	}
	raw := prop(e, "DURATION")
	if raw == "" {
		return fallback, nil
	}
	parts := durationPattern.FindStringSubmatch(raw)
	if parts == nil {
		return 0, errCalendar
	}
	amount := func(i int) int { n, _ := strconv.Atoi(parts[i]); return n }
	end := start.AddDate(0, 0, 7*amount(1)+amount(2))
	delta := time.Duration(amount(3))*time.Hour + time.Duration(amount(4))*time.Minute + time.Duration(amount(5))*time.Second
	if length := end.Add(delta).Sub(start); length > 0 {
		return length, nil
	}
	return 0, errCalendar
}
