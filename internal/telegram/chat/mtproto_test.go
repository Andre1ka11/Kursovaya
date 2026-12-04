package chat

import (
	"context"
	"testing"

	"github.com/gotd/td/tg"
)

type historyAPIStub struct {
	request *tg.MessagesGetHistoryRequest
}

func (s *historyAPIStub) MessagesGetHistory(_ context.Context, request *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error) {
	s.request = request
	return &tg.MessagesMessages{Messages: []tg.MessageClass{
		&tg.Message{ID: 19, Date: 12345, Message: "Сдать лабораторную"},
		&tg.MessageService{ID: 18, Date: 12344},
	}}, nil
}

func TestHistoryPinsThePeerAndPreservesServiceMessageIDs(t *testing.T) {
	api := &historyAPIStub{}
	peer := &tg.InputPeerChat{ChatID: 42}
	page, err := (history{api: api, peer: peer}).History(t.Context(), 10, 20, 5)
	if err != nil {
		t.Fatal(err)
	}
	req := api.request
	if req.Peer != peer || req.MinID != 10 || req.OffsetID != 20 || req.MaxID != 20 || req.Limit != 5 {
		t.Fatalf("unexpected request: %+v", req)
	}
	if len(page) != 2 || page[0].Text != "Сдать лабораторную" || page[0].SentAt.Unix() != 12345 ||
		page[1].MessageID != 18 || page[1].Text != "" || page[1].SentAt.Unix() != 12344 {
		t.Fatalf("unexpected mapped messages: %+v", page)
	}
}

type forumHistoryStub struct {
	request *tg.MessagesGetForumTopicsByIDRequest
}

func (s *forumHistoryStub) MessagesGetHistory(context.Context, *tg.MessagesGetHistoryRequest) (tg.MessagesMessagesClass, error) {
	return &tg.MessagesMessages{Messages: []tg.MessageClass{
		&tg.Message{ID: 42, Date: 12345, Message: "26 упр", ReplyTo: &tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 23}},
		&tg.Message{ID: 41, Date: 12344, Message: "Ответ", ReplyTo: &tg.MessageReplyHeader{ForumTopic: true, ReplyToMsgID: 40, ReplyToTopID: 23}},
		&tg.Message{ID: 40, Date: 12343, Message: "Общее", ReplyTo: &tg.MessageReplyHeader{ReplyToMsgID: 39}},
	}}, nil
}

func (s *forumHistoryStub) MessagesGetForumTopicsByID(_ context.Context, request *tg.MessagesGetForumTopicsByIDRequest) (*tg.MessagesForumTopics, error) {
	s.request = request
	return &tg.MessagesForumTopics{Topics: []tg.ForumTopicClass{
		&tg.ForumTopic{ID: 23, Title: "Английский"},
		&tg.ForumTopic{ID: 1, Title: "Общее"},
	}}, nil
}

func TestForumHistoryUsesThreadRootAsTheTopic(t *testing.T) {
	api := &forumHistoryStub{}
	peer := &tg.InputPeerChannel{ChannelID: 42}
	source := history{api: api, peer: peer, topics: api, topicTitles: make(map[int]string)}
	page, err := source.History(t.Context(), 0, 0, 100)
	if err != nil || len(page) != 3 {
		t.Fatalf("history: %v, %v", page, err)
	}
	if api.request == nil || api.request.Peer != peer || len(api.request.Topics) != 2 {
		t.Fatalf("unexpected topic lookup: %+v", api.request)
	}
	if page[0].TopicID != 23 || page[1].TopicID != 23 || page[0].TopicTitle != "Английский" || page[2].TopicID != 1 || page[2].TopicTitle != "Общее" {
		t.Fatalf("forum topics did not survive the history adapter: %+v", page)
	}
}
