package domain

// ImportedTask connects a candidate to the saved message that produced it.
type ImportedTask struct {
	Task             Task
	ChatID           int64
	SourceID         int64
	Fingerprint      string
	RelatedSourceIDs []int64
	DeadlineSourceID int64
}

type TaskImportOutcome int

const (
	ImportCreated TaskImportOutcome = iota + 1
	ImportLinked
	ImportDeadlineUpdated
	ImportRepeated
	ImportDeleted
)
