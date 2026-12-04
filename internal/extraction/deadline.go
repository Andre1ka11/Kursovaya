package extraction

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"study-agent/internal/domain"
)

const numericDate = `\d{4}-\d{2}-\d{2}|\d{1,2}[./]\d{1,2}(?:[./](?:\d{4}|\d{2}))?`
const monthName = `января|февраля|марта|апреля|мая|июня|июля|августа|сентября|октября|ноября|декабря`
const weekdayName = `понедельник[ау]?|вторник[ау]?|сред[ауые]|четверг[ау]?|пятниц[ауые]|суббот[ауые]|воскресень[еяю]`
const nextWeekday = `(?:следующ(?:ий|его|ей|ую|ее)|след\.?)\s+`
const nextLesson = `следующ(?:ей|ую)\s+пар[еуы]`
const vague = `(?:на\s+(?:этой|следующей)\s+неделе|в\s+ближайшие\s+дни|в\s+течение\s+недели)`

var deadlinePattern = regexp.MustCompile(
	`(?i)(?:^|` + textEdge + `)((?:(дедлайн|срок\s+сдачи|до|к|в|во|на)(?:\s*[:–—]\s*|\s+))?(` +
		numericDate + `|\d{1,2}\s+(?:` + monthName + `)(?:\s+\d{4})?|` +
		`послезавтра|завтра|сегодня|через\s+(?:\d{1,3}\s+(?:день|дня|дней)|неделю)|` +
		vague + `|` + nextLesson + `|(?:` + nextWeekday + `)?(?:` + weekdayName + `)` +
		`)(?:\s+(?:(?:в|к|до)\s+)?(\d{1,2}:\d{2}))?)(?:$|` + textEdge + `)`)
var nextWeekdayPrefix = regexp.MustCompile(`^` + nextWeekday)
var shortNumericDate = regexp.MustCompile(`^\d{1,2}[./]\d{1,2}$`)
var fullDayMonth = regexp.MustCompile(`^\d{2}[./]\d{2}$`)
var alternativeDate = regexp.MustCompile(`(?i)^\s*(?:или|либо|/)\s*$`)

var months = []string{
	"января", "февраля", "марта", "апреля", "мая", "июня",
	"июля", "августа", "сентября", "октября", "ноября", "декабря",
}

var weekdays = map[string]time.Weekday{
	"понедельник": time.Monday, "понедельника": time.Monday, "понедельнику": time.Monday,
	"вторник": time.Tuesday, "вторника": time.Tuesday, "вторнику": time.Tuesday,
	"среда": time.Wednesday, "среду": time.Wednesday, "среды": time.Wednesday, "среде": time.Wednesday,
	"четверг": time.Thursday, "четверга": time.Thursday, "четвергу": time.Thursday,
	"пятница": time.Friday, "пятницу": time.Friday, "пятницы": time.Friday, "пятнице": time.Friday,
	"суббота": time.Saturday, "субботу": time.Saturday, "субботы": time.Saturday, "субботе": time.Saturday,
	"воскресенье": time.Sunday, "воскресенья": time.Sunday, "воскресенью": time.Sunday,
}

type dateHint struct {
	start, end       int
	raw, date, clock string
}

func deadlineHints(text string) []dateHint {
	var hints []dateHint
	for _, m := range deadlinePattern.FindAllStringSubmatchIndex(text, -1) {
		date := strings.ToLower(strings.Join(strings.Fields(text[m[6]:m[7]]), " "))
		if m[4] < 0 && shortNumericDate.MatchString(date) {
			numbered := strings.HasSuffix(strings.TrimSpace(text[:m[2]]), "№")
			alternative := len(hints) > 0 && alternativeDate.MatchString(text[hints[len(hints)-1].end:m[2]])
			if numbered || !fullDayMonth.MatchString(date) && !alternative {
				continue
			}
		}
		hint := dateHint{start: m[2], end: m[3], raw: text[m[2]:m[3]], date: date}
		if m[8] >= 0 {
			hint.clock = text[m[8]:m[9]]
		}
		hints = append(hints, hint)
	}
	return hints
}

func (r *Rules) setDeadline(ctx context.Context, input domain.ExtractionInput, statement string, task *domain.TaskCandidate) error {
	hints := deadlineHints(statement)
	if len(hints) == 0 {
		return nil
	}
	if err := r.resolveHints(ctx, input, task, hints); err != nil {
		return err
	}
	if task.DeadlineStatus == domain.DeadlineResolved {
		if title := titleWithoutHints(statement, hints); title != "" {
			task.Title = title
		}
	}
	return nil
}

// NormalizeDeadline uses the same calendar rules for a phrase quoted by another extractor.
func (r *Rules) NormalizeDeadline(ctx context.Context, input domain.ExtractionInput, task *domain.TaskCandidate) error {
	task.DueAt = nil
	phrase := strings.TrimSpace(task.DeadlineText)
	task.DeadlineText = phrase
	if phrase == "" {
		task.DeadlineStatus = domain.DeadlineMissing
		return nil
	}
	hints := deadlineHints(phrase)
	if len(hints) == 0 {
		task.DeadlineStatus = domain.DeadlineAmbiguous
		return nil
	}
	if err := r.resolveHints(ctx, input, task, hints); err != nil {
		return err
	}
	task.DeadlineText = phrase
	return nil
}

func (r *Rules) resolveHints(ctx context.Context, input domain.ExtractionInput, task *domain.TaskCandidate, hints []dateHint) error {
	var due time.Time
	texts := make([]string, 0, len(hints))
	ambiguous := false
	for _, hint := range hints {
		texts = append(texts, hint.raw)
		value, err := r.resolveDeadline(ctx, input, task.Subject, hint)
		if err != nil {
			return err
		}
		if value.IsZero() || !due.IsZero() && !due.Equal(value) {
			ambiguous = true
		}
		due = value
	}
	task.DeadlineText = strings.Join(texts, " / ")
	if ambiguous {
		task.DeadlineStatus = domain.DeadlineAmbiguous
		return nil
	}
	task.DueAt = &due
	task.DeadlineStatus = domain.DeadlineResolved
	return nil
}

func titleWithoutHints(text string, hints []dateHint) string {
	var parts []string
	from := 0
	for _, hint := range hints {
		parts = append(parts, text[from:hint.start])
		from = hint.end
	}
	parts = append(parts, text[from:])
	title := strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
	return strings.TrimFunc(title, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(",.:–—-", r) })
}

func (r *Rules) resolveDeadline(ctx context.Context, input domain.ExtractionInput, subject string, hint dateHint) (time.Time, error) {
	if input.SentAt.IsZero() {
		return time.Time{}, nil
	}
	reference := input.SentAt.In(r.zone)
	if strings.HasPrefix(hint.date, "следующей пар") || strings.HasPrefix(hint.date, "следующую пар") {
		if hint.clock != "" {
			return time.Time{}, nil
		}
		return r.nextClass(ctx, input.OwnerID, subject, reference)
	}
	date := calendarDate(reference, hint.date)
	if date.IsZero() {
		return time.Time{}, nil
	}
	hour, minute := 23, 59
	if hint.clock != "" {
		parts := strings.Split(hint.clock, ":")
		hour, _ = strconv.Atoi(parts[0])
		minute, _ = strconv.Atoi(parts[1])
		if hour > 23 || minute > 59 {
			return time.Time{}, nil
		}
	}
	due := time.Date(date.Year(), date.Month(), date.Day(), hour, minute, 0, 0, r.zone)
	if due.Hour() != hour || due.Minute() != minute {
		return time.Time{}, nil
	}
	return due, nil
}

func calendarDate(reference time.Time, hint string) time.Time {
	today := time.Date(reference.Year(), reference.Month(), reference.Day(), 0, 0, 0, 0, reference.Location())
	switch hint {
	case "сегодня":
		return today
	case "завтра":
		return today.AddDate(0, 0, 1)
	case "послезавтра":
		return today.AddDate(0, 0, 2)
	case "через неделю":
		return today.AddDate(0, 0, 7)
	}
	if strings.HasPrefix(hint, "через ") {
		days, err := strconv.Atoi(strings.Fields(hint)[1])
		if err == nil && days > 0 {
			return today.AddDate(0, 0, days)
		}
		return time.Time{}
	}
	word := nextWeekdayPrefix.ReplaceAllString(hint, "")
	if day, ok := weekdays[word]; ok {
		days := (int(day) - int(today.Weekday()) + 7) % 7
		if word != hint {
			days = 7 - mondayIndex(today.Weekday()) + mondayIndex(day)
		}
		return today.AddDate(0, 0, days)
	}
	return absoluteDate(today, strings.FieldsFunc(hint, func(r rune) bool { return strings.ContainsRune(" ./-", r) }))
}

func mondayIndex(day time.Weekday) int {
	return (int(day) + 6) % 7
}

func absoluteDate(today time.Time, fields []string) time.Time {
	if len(fields) < 2 || len(fields) > 3 {
		return time.Time{}
	}
	day, _ := strconv.Atoi(fields[0])
	month, _ := strconv.Atoi(fields[1])
	for i, name := range months {
		if fields[1] == name {
			month = i + 1
			break
		}
	}
	year := today.Year()
	if len(fields) == 3 {
		year, _ = strconv.Atoi(fields[2])
		if len(fields[0]) == 4 {
			day, year = year, day
		} else if len(fields[2]) == 2 {
			year += 2000
		}
	}
	parsed := time.Date(year, time.Month(month), day, 0, 0, 0, 0, today.Location())
	if year < 1 || parsed.Year() != year || int(parsed.Month()) != month || parsed.Day() != day {
		return time.Time{}
	}
	if len(fields) == 2 && parsed.Before(today) {
		parsed = parsed.AddDate(1, 0, 0)
		if parsed.Day() != day {
			return time.Time{}
		}
	}
	return parsed
}

func (r *Rules) nextClass(ctx context.Context, owner int64, subject string, after time.Time) (time.Time, error) {
	if r.lessons == nil || subject == "" || owner <= 0 {
		return time.Time{}, nil
	}
	const pageSize = 100
	before := after.AddDate(0, 0, 90)
	for offset := 0; ; offset += pageSize {
		lessons, err := r.lessons.FindLessons(ctx, owner, after, before, pageSize, offset)
		if errors.Is(err, domain.ErrNotFound) {
			return time.Time{}, nil
		}
		if err != nil {
			return time.Time{}, err
		}
		for _, lesson := range lessons {
			if lesson.StartsAt.After(after) && (strings.EqualFold(lesson.Title, subject) || knownSubject(lesson.Title) == subject) {
				return lesson.StartsAt.In(r.zone), nil
			}
		}
		if len(lessons) < pageSize {
			return time.Time{}, nil
		}
	}
}
