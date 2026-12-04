// Package extraction identifies assignment candidates using deterministic rules.
package extraction

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode"

	"study-agent/internal/domain"
)

type LessonReader interface {
	FindLessons(context.Context, int64, time.Time, time.Time, int, int) ([]domain.Lesson, error)
}

type Rules struct {
	zone    *time.Location
	lessons LessonReader
}

func NewRules(zone *time.Location, lessons LessonReader) *Rules {
	if zone == nil {
		zone = time.UTC
	}
	return &Rules{zone: zone, lessons: lessons}
}

const verbs = `сдать|сдавать|сдайте|сда[её]м|сдавайте|скинуть|скиньте|прислать|присылайте|отправить|отправьте|отправляйте|подготовить|подготовьте|сделать|сделайте|решить|решите|выполнить|выполните|загрузить|загрузите|прочитать|прочитайте`
const textEdge = `[^\p{L}\p{N}]`

var (
	directive            = wordPattern(verbs)
	negativeDirective    = wordPattern(`не\s+(?:(?:надо|нужно|требуется)\s+(?:ничего\s+)?)?(?:` + verbs + `)|(?:` + verbs + `)\s+не\s+(?:надо|нужно|требуется)`)
	personalStatement    = regexp.MustCompile(`(?i)^(?:я|ты|кто|когда|куда|можно|смогу|успею|уже)(?:\s|,)`)
	taskDeadlineLabel    = wordPattern(`дедлайн|срок\s+сдачи`)
	statementBreak       = regexp.MustCompile(`[.!?]+[ \t]+|[\r\n;]+`)
	anotherDirective     = regexp.MustCompile(`(?i)(?:,\s*|\s+и\s+)(` + verbs + `)(?:$|` + textEdge + `)`)
	deadlineContinuation = regexp.MustCompile(`(?i)^(?:дедлайн(?:\s|:)|срок\s+сдачи|(?:до|к)\s+|в\s+\d{1,2}:\d{2})`)
	shortExercise        = regexp.MustCompile(`(?i)^(?:\d{1,4}\s*(?:упражнение|упр|exercise|ex)\.?|(?:упражнение|упр|exercise|ex)\.?\s*№?\s*\d{1,4})(?:$|[\s,:–—-]+)`)
	assessmentContext    = wordPattern(`(?:для|к|на)\s+(?:зач[её]т\p{L}*|экзамен\p{L}*|аттестац\p{L}*)`)
	requiredNotes        = wordPattern(`(?:нужн[ыо]|понадоб(?:ится|ятся)|потребу(?:ется|ются))(?:\s+(?:будет|будут))?\s+конспект\p{L}*`)
	notesCanceled        = wordPattern(`не\s+(?:нужн[ыо]|понадоб(?:ится|ятся)|потребу(?:ется|ются))|конспект\p{L}*\s+не`)
	subjectLabel         = regexp.MustCompile(`(?im)^[ \t]*(?:предмет|дисциплина)[ \t]*:[ \t]*([^\r\n;]+)`)
)

type namedPattern struct {
	name    string
	pattern *regexp.Regexp
}

var kinds = []namedPattern{
	{"lab", wordPattern(`лабораторн\p{L}*|лаб(?:а|у|ы|е|ой)?|лр`)},
	{"homework", wordPattern(`домашн\p{L}*\s+задани\p{L}*|дз|упражнени\p{L}*|параграф\p{L}*`)},
	{"report", wordPattern(`отч[её]т\p{L}*|реферат\p{L}*|доклад\p{L}*`)},
	{"project", wordPattern(`проект\p{L}*|курсов\p{L}*\s+работ\p{L}*|курсов(?:ая|ую)`)},
	{"test", wordPattern(`тест\p{L}*|контрольн\p{L}*`)},
	{"assignment", wordPattern(`задани\p{L}*|решени\p{L}*|работ\p{L}*|задач[ауеи]\p{L}*|номер\p{L}*|№\s*\d+`)},
}

var subjects = []namedPattern{
	{"Математика", wordPattern(`математик\p{L}*|матан\p{L}*`)},
	{"Физика", wordPattern(`физик\p{L}*`)},
	{"Базы данных", wordPattern(`баз(?:а|ы|е|у|ой|ам|ами|ах)\s+данных|бд`)},
	{"Программирование", wordPattern(`программировани\p{L}*`)},
	{"Информатика", wordPattern(`информатик\p{L}*`)},
	{"Английский язык", wordPattern(`английск\p{L}*(?:\s+язык\p{L}*)?`)},
	{"История", wordPattern(`истори\p{L}*`)},
}

func wordPattern(part string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|` + textEdge + `)(?:` + part + `)(?:$|` + textEdge + `)`)
}

func (r *Rules) Extract(ctx context.Context, input domain.ExtractionInput) ([]domain.TaskCandidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	messageSubject := subjectOf(input.Text)
	topicSubject := subjectOf(input.TopicTitle)
	if topicSubject == "" {
		topicSubject = strings.TrimSpace(input.TopicTitle)
	}
	var tasks []domain.TaskCandidate
	for _, statement := range statements(input.Text) {
		if strings.HasSuffix(statement, "?") || personalStatement.MatchString(statement) || negativeDirective.MatchString(statement) {
			continue
		}
		kind := assignmentKind(statement)
		if kind == "" {
			continue
		}

		subject := subjectOf(statement)
		if subject == "" {
			subject = messageSubject
		}
		fromTopic := subject == "" && topicSubject != ""
		if fromTopic {
			subject = topicSubject
		}
		task := domain.TaskCandidate{Title: statement, Kind: kind, Subject: subject, SubjectFromTopic: fromTopic, DeadlineStatus: domain.DeadlineMissing}
		if err := r.setDeadline(ctx, input, statement, &task); err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}

func assignmentKind(statement string) string {
	if kind := kindOf(statement); kind != "" && (directive.MatchString(statement) || taskDeadlineLabel.MatchString(statement)) {
		return kind
	}
	if end := shortExercise.FindStringIndex(statement); end != nil {
		tail := strings.TrimSpace(statement[end[1]:])
		if tail == "" || deadlineContinuation.MatchString(tail) {
			return "homework"
		}
	}
	if assessmentContext.MatchString(statement) && requiredNotes.MatchString(statement) && !notesCanceled.MatchString(statement) {
		return "assignment"
	}
	return ""
}

func statements(text string) []string {
	var statements []string
	appendStatement := func(part string) {
		part = strings.TrimFunc(part, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("•–—-.", r) })
		if part == "" {
			return
		}
		if len(statements) > 0 && !directive.MatchString(part) && !strings.HasSuffix(part, "?") && deadlineContinuation.MatchString(part) {
			last := len(statements) - 1
			statements[last] += " " + part
			return
		}
		statements = append(statements, part)
	}
	splitDirectives := func(part string) {
		from := 0
		for _, match := range anotherDirective.FindAllStringSubmatchIndex(part, -1) {
			if !directive.MatchString(part[from:match[0]]) {
				continue
			}
			appendStatement(part[from:match[0]])
			from = match[2]
		}
		appendStatement(part[from:])
	}
	from := 0
	for _, split := range statementBreak.FindAllStringIndex(text, -1) {
		boundary := strings.TrimSpace(text[split[0]:split[1]])
		if boundary == "." {
			words := strings.Fields(strings.ToLower(text[from:split[0]]))
			if len(words) > 0 {
				switch words[len(words)-1] {
				case "след", "упр", "ex":
					continue
				}
			}
		}
		splitDirectives(text[from:split[0]] + boundary)
		from = split[1]
	}
	splitDirectives(text[from:])
	return statements
}

func kindOf(text string) string {
	bestIndex := len(text)
	var kind string
	for _, rule := range kinds {
		if match := rule.pattern.FindStringIndex(text); match != nil && match[0] < bestIndex {
			bestIndex, kind = match[0], rule.name
		}
	}
	return kind
}

func subjectOf(text string) string {
	if match := subjectLabel.FindStringSubmatch(text); match != nil {
		text = strings.TrimSpace(match[1])
		if subject := knownSubject(text); subject != "" {
			return subject
		}
		return text
	}
	return knownSubject(text)
}

func knownSubject(text string) string {
	var subject string
	for _, rule := range subjects {
		if rule.pattern.MatchString(text) {
			if subject != "" {
				return ""
			}
			subject = rule.name
		}
	}
	return subject
}
