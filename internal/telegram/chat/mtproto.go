// Package chat reads the history of one configured Telegram group over MTProto.
package chat

import (
	"context"
	"errors"
	"strings"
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
	forum bool
}

func dialogGroup(elem dialogs.Elem) (group, bool) {
	switch peer := elem.Peer.(type) {
	case *tg.InputPeerChat:
		if value, ok := elem.Entities.Chat(peer.ChatID); ok && !value.Left && !value.Deactivated {
			return group{id: -peer.ChatID, title: value.Title, peer: peer}, true
		}
	case *tg.InputPeerChannel:
		if value, ok := elem.Entities.Channel(peer.ChannelID); ok && value.Megagroup && !value.Left {
			return group{id: -supergroupOffset - peer.ChannelID, title: value.Title, peer: peer, forum: value.Forum}, true
		}
	}
	return group{}, false
}

func findGroup(ctx context.Context, api *tg.Client, id int64) (group, error) {
	list := dialogs.NewQueryBuilder(api).GetDialogs().Iter()
	for list.Next(ctx) {
		if group, ok := dialogGroup(list.Value()); ok && group.id == id {
			return group, nil
		}
	}
	if err := list.Err(); err != nil {
		return group{}, err
	}
	return group{}, errGroupUnavailable
}

type historyAPI interface {
	MessagesGetHistory(context.Context, *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error)
}

type forumTopicsAPI interface {
	MessagesGetForumTopicsByID(context.Context, *tg.MessagesGetForumTopicsByIDRequest) (*tg.MessagesForumTopics, error)
}

type history struct {
	api         historyAPI
	peer        tg.InputPeerClass
	topics      forumTopicsAPI
	topicTitles map[int]string
}

func authorizedHistory(ctx context.Context, client *telegram.Client, cfg config.Chat) (history, error) {
	status, err := client.Auth().Status(ctx)
	if err != nil {
		return history{}, err
	}
	if !status.Authorized {
		return history{}, errUnauthorized
	}
	if status.User == nil || status.User.Bot || status.User.ID != cfg.OwnerID {
		return history{}, errWrongAccount
	}
	selected, err := findGroup(ctx, client.API(), cfg.ID)
	if err != nil {
		return history{}, err
	}
	source := history{api: client.API(), peer: selected.peer}
	if selected.forum {
		source.topics = client.API()
		source.topicTitles = make(map[int]string)
	}
	return source, nil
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
			if h.topics != nil {
				message.TopicID = int64(messageTopicID(item))
			}
		case *tg.MessageService:
			date = item.Date
		}
		if date > 0 {
			message.SentAt = time.Unix(int64(date), 0).UTC()
		}
		page = append(page, message)
	}
	if h.topics != nil {
		if err := h.addTopicTitles(ctx, page); err != nil {
			return nil, err
		}
	}
	return page, nil
}

func messageTopicID(message *tg.Message) int {
	header, ok := message.ReplyTo.(*tg.MessageReplyHeader)
	if !ok || !header.ForumTopic {
		return 1
	}
	if header.ReplyToTopID > 0 {
		return header.ReplyToTopID
	}
	if header.ReplyToMsgID > 0 {
		return header.ReplyToMsgID
	}
	return 1
}

func (h history) addTopicTitles(ctx context.Context, messages []domain.Message) error {
	var ids []int
	requested := make(map[int]struct{})
	for _, message := range messages {
		id := int(message.TopicID)
		if id == 0 || strings.TrimSpace(message.Text) == "" {
			continue
		}
		_, cached := h.topicTitles[id]
		_, queued := requested[id]
		if !cached && !queued {
			ids = append(ids, id)
			requested[id] = struct{}{}
		}
	}
	if len(ids) != 0 {
		result, err := h.topics.MessagesGetForumTopicsByID(ctx, &tg.MessagesGetForumTopicsByIDRequest{Peer: h.peer, Topics: ids})
		if err != nil {
			return err
		}
		for _, id := range ids {
			h.topicTitles[id] = ""
		}
		for _, item := range result.Topics {
			if topic, ok := item.(*tg.ForumTopic); ok {
				h.topicTitles[topic.ID] = topic.Title
			}
		}
	}
	for i := range messages {
		messages[i].TopicTitle = h.topicTitles[int(messages[i].TopicID)]
	}
	return nil
}
