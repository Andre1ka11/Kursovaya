// Package chat reads the history of one configured Telegram group over MTProto.
package chat

import (
	"context"
	"errors"
	"time"

	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/query/dialogs"
	"github.com/gotd/td/tg"

	"study-agent/internal/config"
	"study-agent/internal/domain"
)

const supergroupOffset int64 = 1000000000000

var (
	errUnauthorized     = errors.New("Telegram chat session is unauthorized; run the agent with -chat-login")
	errWrongAccount     = errors.New("Telegram chat session belongs to a different account; check AGENT_CHAT_OWNER_ID")
	errGroupUnavailable = errors.New("Telegram group not found in this account; check AGENT_CHAT_ID with -chat-login")
)

func newClient(cfg config.Chat) *telegram.Client {
	return telegram.NewClient(cfg.AppID, cfg.AppHash, telegram.Options{
		NoUpdates:      true,
		SessionStorage: &session.FileStorage{Path: cfg.SessionFile},
		Device:         telegram.DeviceConfig{DeviceModel: "Study Agent", AppVersion: "1.0"},
	})
}

type group struct {
	id    int64
	title string
	peer  tg.InputPeerClass
}

func dialogGroup(elem dialogs.Elem) (group, bool) {
	switch peer := elem.Peer.(type) {
	case *tg.InputPeerChat:
		if value, ok := elem.Entities.Chat(peer.ChatID); ok && !value.Left && !value.Deactivated {
			return group{id: -peer.ChatID, title: value.Title, peer: peer}, true
		}
	case *tg.InputPeerChannel:
		if value, ok := elem.Entities.Channel(peer.ChannelID); ok && value.Megagroup && !value.Left {
			return group{id: -supergroupOffset - peer.ChannelID, title: value.Title, peer: peer}, true
		}
	}
	return group{}, false
}

func findGroup(ctx context.Context, api *tg.Client, id int64) (tg.InputPeerClass, error) {
	list := dialogs.NewQueryBuilder(api).GetDialogs().Iter()
	for list.Next(ctx) {
		if group, ok := dialogGroup(list.Value()); ok && group.id == id {
			return group.peer, nil
		}
	}
	if err := list.Err(); err != nil {
		return nil, err
	}
	return nil, errGroupUnavailable
}

type historyAPI interface {
	MessagesGetHistory(context.Context, *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error)
}

type history struct {
	api  historyAPI
	peer tg.InputPeerClass
}

func (h history) History(ctx context.Context, after, before int64, limit int) ([]domain.Message, error) {
	result, err := h.api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
		Peer: h.peer, OffsetID: int(before), MinID: int(after), MaxID: int(before), Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	resultSet, ok := result.AsModified()
	if !ok {
		return nil, errors.New("unexpected Telegram chat history response")
	}
	messages := resultSet.GetMessages()
	page := make([]domain.Message, 0, len(messages))
	for _, item := range messages {
		message := domain.Message{MessageID: int64(item.GetID())}
		var date int
		switch item := item.(type) {
		case *tg.Message:
			message.Text, date = item.Message, item.Date
		case *tg.MessageService:
			date = item.Date
		}
		if date > 0 {
			message.SentAt = time.Unix(int64(date), 0).UTC()
		}
		page = append(page, message)
	}
	return page, nil
}
