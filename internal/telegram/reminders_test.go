package telegram

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"study-agent/internal/domain"
)

func TestReminderNotificationHasActionsAndHonorsAllowlist(t *testing.T) {
	api := &fakeAPI{}
	c := testClient(t, api, &testCommands{}, io.Discard)
	close(c.ready)
	taskID := int64(123)
	target := time.Date(2026, 11, 20, 18, 0, 0, 0, time.UTC)
	d := domain.ReminderDelivery{Reminder: domain.Reminder{ID: 9, OwnerID: 42, TaskID: &taskID}, Title: "Лабораторная", TargetAt: &target}
	if err := c.SendReminder(context.Background(), d, time.UTC); err != nil {
		t.Fatal(err)
	}
	m := <-api.sent
	if m.chatID != 42 || !strings.Contains(m.text, "Лабораторная") || len(m.keyboard.InlineKeyboard) != 2 || m.keyboard.InlineKeyboard[1][0].CallbackData != "snooze:9" || m.keyboard.InlineKeyboard[0][0].CallbackData != "done:123:tasks:todo:0" {
		t.Fatalf("invalid notification: %+v", m)
	}
	d.Reminder.OwnerID = 99
	var failure *domain.DeliveryError
	if err := c.SendReminder(context.Background(), d, time.UTC); !errors.As(err, &failure) || !failure.Permanent {
		t.Fatalf("unauthorized recipient accepted: %v", err)
	}
	if len(api.sent) != 0 {
		t.Fatal("notification sent to an unauthorized recipient")
	}
}

func TestReminderErrorsAreSafeAndKeepRetryAfter(t *testing.T) {
	for _, tc := range []struct {
		code      int
		category  string
		permanent bool
	}{{429, "rate_limit", false}, {403, "forbidden", true}, {400, "bad_request", true}, {500, "request_error", false}} {
		t.Run(tc.category, func(t *testing.T) {
			api := &fakeAPI{failMethod: "sendMessage", failCode: tc.code, retryAfter: 120}
			var logs bytes.Buffer
			c := testClient(t, api, &testCommands{}, &logs)
			close(c.ready)
			err := c.SendReminder(context.Background(), domain.ReminderDelivery{Reminder: domain.Reminder{OwnerID: 42}, Title: "PRIVATE_TITLE"}, time.UTC)
			var failure *domain.DeliveryError
			if !errors.As(err, &failure) || failure.Code != tc.category || failure.Permanent != tc.permanent {
				t.Fatalf("incorrect error classification: %v", err)
			}
			if tc.code == 429 && failure.RetryAfter != 2*time.Minute {
				t.Fatal("RetryAfter was lost")
			}
			if strings.Contains(err.Error()+logs.String(), fakeToken) || strings.Contains(logs.String(), "PRIVATE_TITLE") {
				t.Fatal("private data leaked")
			}
		})
	}
}
