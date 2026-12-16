package statewire

// OutputTarget is the hardware an event played on, as the ordinary upload
// sends it: every member optional, its zero value none.
type OutputTarget struct {
	InterfaceType string `json:"interfaceType,omitempty"`
	DeviceName    string `json:"deviceName,omitempty"`
	OutputRate    int    `json:"outputRate,omitempty"`
	IsDoP         bool   `json:"isDoP,omitempty"`
}

// IdentifiedEvent is an event of POST /v1/history/identified-batch: the
// ordinary upload's event with the ID its app gave it, the incarnation of
// its source and the producer binding that recorded it.
type IdentifiedEvent struct {
	HistoryEventID    string        `json:"historyEventId"`
	SourceIncarnation string        `json:"sourceIncarnation"`
	ProducerBinding   string        `json:"producerBinding"`
	Path              string        `json:"path"`
	StartedAt         int64         `json:"startedAt"`
	DurationUsed      float64       `json:"durationUsed"`
	Codec             string        `json:"codec,omitempty"`
	VariantID         string        `json:"variantId,omitempty"`
	OutputTarget      *OutputTarget `json:"outputTarget,omitempty"`
}

// IdentifiedBatch is the identified upload's body: past
// IdentifiedBatchMaxEvents events or IdentifiedBatchMaxBytes bytes the
// whole request is 413 request_too_large, and one that is not this object
// 400 bad_request.
type IdentifiedBatch struct {
	Events []IdentifiedEvent `json:"events"`
}

// EventResult is one event's outcome, indexed from zero in its batch's
// order: its ID but where the ID is what was refused, and a reason beside
// ordinary_only alone.
type EventResult struct {
	Index          int    `json:"index"`
	HistoryEventID string `json:"historyEventId,omitempty"`
	Outcome        string `json:"outcome"`
	Reason         string `json:"reason,omitempty"`
}

// BatchAnswer answers a history batch, identified or the hosted state's:
// the events queued or kept ordinary, the rest, and a result for each.
type BatchAnswer struct {
	Accepted int           `json:"accepted"`
	Dropped  int           `json:"dropped"`
	Results  []EventResult `json:"results"`
}

// The outcomes of a batch's event, each individual, the first that applies:
// an ID that is not a lowercase UUID, a path empty once read as the
// ordinary upload reads one, a start not after the Unix epoch, or a
// duration not above zero once decoded, a rounded zero among them; else
// queued for sharing, ordinary_only with its reason, or id_conflict, an ID
// resent with an event that differs once normalised (an identical resend
// keeps its outcome).
const (
	OutcomeQueued          = "queued"
	OutcomeOrdinaryOnly    = "ordinary_only"
	OutcomeInvalidID       = "invalid_id"
	OutcomeInvalidPath     = "invalid_path"
	OutcomeInvalidStart    = "invalid_start"
	OutcomeInvalidDuration = "invalid_duration"
	OutcomeIDConflict      = "id_conflict"
)

// The reasons an event or its disposition is ordinary_only: its category
// is not shared, or the generation it was shared under is not the link's.
const (
	ReasonNotShared                 = "not_shared"
	ReasonSharingGenerationMismatch = "sharing_generation_mismatch"
)

// SharedEvent is an event of linked history, which names a recording and
// never a path: with its sequence in a page, without one in a batch.
type SharedEvent struct {
	Sequence       *int64  `json:"sequence,omitempty"`
	HistoryEventID string  `json:"historyEventId"`
	RecordingKey   string  `json:"recordingKey"`
	StartedAt      int64   `json:"startedAt"`
	DurationUsed   float64 `json:"durationUsed"`
}

// StateHistoryBatch is POST /v1/state/history/batch's body, the hosted
// state's alone, made at the epoch and the link's, category's and
// history's generations it names.
type StateHistoryBatch struct {
	Epoch              string        `json:"epoch"`
	LinkGeneration     int64         `json:"linkGeneration"`
	CategoryGeneration int64         `json:"categoryGeneration"`
	HistoryGeneration  int64         `json:"historyGeneration"`
	Events             []SharedEvent `json:"events"`
}

// HistoryPage is a page of linked history, newest sequence first and none
// past its high-water mark, naming the cursor that reads on until it is
// exhausted.
type HistoryPage struct {
	Events     []SharedEvent `json:"events"`
	HighWater  int64         `json:"highWater"`
	NextCursor string        `json:"nextCursor,omitempty"`
	Exhausted  bool          `json:"exhausted"`
}
