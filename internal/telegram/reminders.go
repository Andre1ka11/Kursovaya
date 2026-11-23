package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	tgbot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
	"study-agent/internal/domain"
)

func (c *Client) SendReminder(ctx context.Context, d domain.ReminderDelivery, zone *time.Location) error {
	if !c.allowed[d.Reminder.OwnerID] {
		return &domain.DeliveryError{Code: "not_allowed", Permanent: true}
	}
	select {
	case <-c.ready:
	case <-ctx.Done():
		return ctx.Err()
	}
	title := []rune(d.Title)
	if len(title) > 200 {
		title = append(title[:199], '…')
	}
	text := "Напоминание о задаче\n" + string(title)
	if d.Reminder.LessonID != nil {
		text = "Скоро занятие\n" + string(title)
	}
	if d.TargetAt != nil {
		label := "Срок"
		if d.Reminder.LessonID != nil {
			label = "Начало"
		}
		text += "\n" + label + ": " + d.TargetAt.In(zone).Format("02.01.2006 15:04") + " (" + zone.String() + ")"
	}
	keyboard := models.InlineKeyboardMarkup{InlineKeyboard: [][]models.InlineKeyboardButton{}}
	if d.Reminder.TaskID != nil {
		id := strconv.FormatInt(*d.Reminder.TaskID, 10)
		keyboard.InlineKeyboard = append(keyboard.InlineKeyboard, []models.InlineKeyboardButton{
			{Text: "✅ Выполнено", CallbackData: "done:" + id + ":tasks:todo:0"},
			{Text: "Открыть задачу", CallbackData: "task:" + id + ":tasks:todo:0"},
		})
	}
	keyboard.InlineKeyboard = append(keyboard.InlineKeyboard, []models.InlineKeyboardButton{{Text: "Напомнить через час", CallbackData: fmt.Sprintf("snooze:%d", d.Reminder.ID)}})
	_, err := c.bot.SendMessage(ctx, &tgbot.SendMessageParams{ChatID: d.Reminder.OwnerID, Text: text, ReplyMarkup: keyboard})
	if err == nil {
		return nil
	}
	c.handleAPIError("sendReminder", err)
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	failure := &domain.DeliveryError{Code: errorCategory(err), Permanent: errors.Is(err, tgbot.ErrorForbidden) || errors.Is(err, tgbot.ErrorUnauthorized) || errors.Is(err, tgbot.ErrorBadRequest)}
	var rate *tgbot.TooManyRequestsError
	if errors.As(err, &rate) {
		failure.RetryAfter = time.Duration(rate.RetryAfter) * time.Second
	}
	return failure
}
