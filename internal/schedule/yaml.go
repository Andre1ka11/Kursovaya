package schedule

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
	"study-agent/internal/domain"
)

type timetable struct {
	FirstWeek string         `yaml:"first_week"`
	Timezone  string         `yaml:"timezone"`
	Lessons   []weeklyLesson `yaml:"lessons"`
}

type weeklyLesson struct {
	ID       string `yaml:"id"`
	Weekday  string `yaml:"weekday"`
	Week     string `yaml:"week"`
	Start    string `yaml:"start"`
	End      string `yaml:"end"`
	Title    string `yaml:"title"`
	Location string `yaml:"location"`
}

func parseYAML(data []byte, zone *time.Location, from, before time.Time) ([]domain.Lesson, error) {
	var sheet timetable
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	if err := decoder.Decode(&sheet); err != nil {
		return nil, errors.New("неверный формат YAML-расписания")
	}
	var extra any
	if !errors.Is(decoder.Decode(&extra), io.EOF) {
		return nil, errors.New("в расписании должен быть один YAML-документ")
	}
	if sheet.Timezone != "" {
		var err error
		if zone, err = time.LoadLocation(sheet.Timezone); err != nil {
			return nil, errors.New("неизвестный часовой пояс YAML-расписания")
		}
	}
	anchor, err := time.Parse(time.DateOnly, sheet.FirstWeek)
	if err != nil || anchor.Weekday() != time.Monday {
		return nil, errors.New("first_week должен быть датой понедельника первой нечётной недели")
	}
	local := from.In(zone)
	first := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
	localEnd := before.In(zone)
	last := time.Date(localEnd.Year(), localEnd.Month(), localEnd.Day(), 0, 0, 0, 0, time.UTC)
	seen := make(map[string]bool)
	var items []domain.Lesson
	for i, item := range sheet.Lessons {
		start, startErr := time.Parse("15:04", item.Start)
		end, endErr := time.Parse("15:04", item.End)
		weekday := -1
		for day := time.Sunday; day <= time.Saturday; day++ {
			if strings.EqualFold(day.String(), item.Weekday) {
				weekday = int(day)
			}
		}
		id := strings.TrimSpace(item.ID)
		title := strings.TrimSpace(item.Title)
		if id == "" || seen[id] || title == "" || weekday < 0 || (item.Week != "every" && item.Week != "odd" && item.Week != "even") ||
			startErr != nil || endErr != nil || !end.After(start) || start.Format("15:04") != item.Start || end.Format("15:04") != item.End {
			return nil, fmt.Errorf("некорректное занятие №%d в YAML-расписании", i+1)
		}
		seen[id] = true
		for date := first; !date.After(last); date = date.AddDate(0, 0, 1) {
			if date.Before(anchor) || int(date.Weekday()) != weekday {
				continue
			}
			days := (date.Unix() - anchor.Unix()) / 86400
			odd := (days/7)%2 == 0
			if (item.Week == "odd" && !odd) || (item.Week == "even" && odd) {
				continue
			}
			at := time.Date(date.Year(), date.Month(), date.Day(), start.Hour(), start.Minute(), 0, 0, zone)
			until := time.Date(date.Year(), date.Month(), date.Day(), end.Hour(), end.Minute(), 0, 0, zone)
			if at.Before(from) || !at.Before(before) {
				continue
			}
			if at.Format("15:04") != item.Start || until.Format("15:04") != item.End || !until.After(at) {
				return nil, fmt.Errorf("некорректное местное время занятия №%d", i+1)
			}
			items = append(items, domain.Lesson{SourceID: date.Format(time.DateOnly) + "/" + id, Title: title, Location: item.Location, StartsAt: at, EndsAt: until})
			if len(items) > maxLessons {
				return nil, errors.New("слишком много занятий в расписании")
			}
		}
	}
	return items, nil
}
