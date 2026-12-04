package domain

import "errors"

var ErrUnverifiedAnalysis = errors.New("model output could not be verified")

// ChatBatch includes new messages to classify and older messages from the same topic.
type ChatBatch struct {
	Context []Message
	Pending []Message
}

type SourcedCandidate struct {
	Task             TaskCandidate
	SourceID         int64
	RelatedSourceIDs []int64
	DeadlineSourceID int64
	Quote            string
}
