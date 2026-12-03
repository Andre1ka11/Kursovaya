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
