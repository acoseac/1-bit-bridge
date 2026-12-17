package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"strconv"

	"github.com/acoseac/1-bit-bridge/internal/manifest"
)

const identifiedBatchMaxEvents = 200

var (
	errIdentifiedTooLarge = errors.New("identified batch too large")
	errIdentifiedBadBody  = errors.New("identified batch bad body")
	lowercaseUUIDRe       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

type identifiedHistoryStore interface {
	InsertIdentifiedHistoryBatch(ctx context.Context, events []manifest.IdentifiedHistoryRow) ([]manifest.IdentifiedHistoryResult, error)
}
type identifiedDuration struct {
	val     float64
	invalid bool
}

func (d *identifiedDuration) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || (b[0] != '-' && (b[0] < '0' || b[0] > '9')) {
		return errIdentifiedBadBody
	}
	v, err := strconv.ParseFloat(string(b), 64)
	if errors.Is(err, strconv.ErrRange) {
		d.invalid = true
		return nil
	}
	d.val = v
	return err
}

type identifiedHistoryEventDTO struct {
	HistoryEventID    string             `json:"historyEventId"`
	SourceIncarnation string             `json:"sourceIncarnation"`
	ProducerBinding   string             `json:"producerBinding"`
	Path              string             `json:"path"`
	StartedAt         int64              `json:"startedAt"`
	DurationUsed      identifiedDuration `json:"durationUsed"`
	Codec             string             `json:"codec,omitempty"`
	VariantID         string             `json:"variantId,omitempty"`
	OutputTarget      *hardwareTargetDTO `json:"outputTarget,omitempty"`
}
type identifiedEventResultDTO struct {
	Index          int    `json:"index"`
	HistoryEventID string `json:"historyEventId,omitempty"`
	Outcome        string `json:"outcome"`
	Reason         string `json:"reason,omitempty"`
}
type identifiedBatchResponse struct {
	Accepted int                        `json:"accepted"`
	Dropped  int                        `json:"dropped"`
	Results  []identifiedEventResultDTO `json:"results"`
}
type identifiedHistoryReply struct {
	status          int
	errCode, errMsg string
	body            *identifiedBatchResponse
}
type cappedBodyReader struct {
	r        io.Reader
	read     int64
	exceeded bool
}

func (c *cappedBodyReader) Read(p []byte) (int, error) {
	if rem := historyMaxBodyBytes - c.read + 1; int64(len(p)) > rem {
		p = p[:rem]
	}
	n, err := c.r.Read(p)
	if c.read += int64(n); c.read > historyMaxBodyBytes {
		c.exceeded = true
		return n, errIdentifiedTooLarge
	}
	return n, err
}

func decodeIdentifiedBatch(r io.Reader) ([]identifiedHistoryEventDTO, error) {
	cr := &cappedBodyReader{r: r}
	dec := json.NewDecoder(cr)
	dec.UseNumber()
	var rawItems []json.RawMessage
	var seen, badShape, tooMany bool
	var syntaxErr error
	next := func() json.Token {
		if syntaxErr != nil {
			return nil
		}
		t, err := dec.Token()
		syntaxErr = err
		return t
	}
	skip := func(tok json.Token) {
		if d, ok := tok.(json.Delim); ok {
			if d != '{' && d != '[' {
				syntaxErr = errIdentifiedBadBody
				return
			}
			for depth := 1; depth > 0 && syntaxErr == nil; {
				if dd, ok := next().(json.Delim); ok {
					if dd == '{' || dd == '[' {
						depth++
					} else {
						depth--
					}
				}
			}
		}
	}
	if d, ok := next().(json.Delim); syntaxErr == nil && (!ok || d != '{') {
		badShape = true
	} else if syntaxErr == nil {
		for dec.More() && syntaxErr == nil {
			key, ok := next().(string)
			vt := next()
			if !ok {
				if syntaxErr == nil {
					syntaxErr = errIdentifiedBadBody
				}
				break
			}
			if vd, ok := vt.(json.Delim); key != "events" || seen || !ok || vd != '[' {
				seen, badShape = seen || key == "events", true
				skip(vt)
				continue
			}
			seen = true
			for dec.More() && syntaxErr == nil {
				if len(rawItems) < identifiedBatchMaxEvents {
					var raw json.RawMessage
					if syntaxErr = dec.Decode(&raw); syntaxErr == nil {
						rawItems = append(rawItems, raw)
					}
				} else {
					skip(next())
					tooMany = tooMany || syntaxErr == nil
				}
			}
			next()
		}
		next()
		if syntaxErr == nil {
			if _, err := dec.Token(); err != io.EOF {
				syntaxErr = errIdentifiedBadBody
			}
		}
	}
	_, _ = io.Copy(io.Discard, cr)
	if cr.exceeded || (syntaxErr == nil && tooMany) {
		return nil, errIdentifiedTooLarge
	}
	if syntaxErr != nil || !seen || badShape {
		return nil, errIdentifiedBadBody
	}
	out := make([]identifiedHistoryEventDTO, len(rawItems))
	for i, raw := range rawItems {
		tr := bytes.TrimSpace(raw)
		if len(tr) == 0 || tr[0] != '{' || json.Unmarshal(tr, &out[i]) != nil ||
			!lowercaseUUIDRe.MatchString(out[i].SourceIncarnation) || !lowercaseUUIDRe.MatchString(out[i].ProducerBinding) {
			return nil, errIdentifiedBadBody
		}
	}
	return out, nil
}

func (s *Server) handleIdentifiedHistoryBatch(ctx context.Context, store identifiedHistoryStore, body io.Reader) identifiedHistoryReply {
	fail := func(st int, code, msg string) identifiedHistoryReply {
		return identifiedHistoryReply{status: st, errCode: code, errMsg: msg}
	}
	dt := deviceTokenFromContext(ctx)
	if store == nil {
		return fail(http.StatusNotFound, "playback_history_not_supported", "this bridge does not record playback history")
	}
	if dt == "" {
		return fail(http.StatusBadRequest, "device_token_required", "playback history requires the X-Device-Token header")
	}
	events, err := decodeIdentifiedBatch(body)
	switch {
	case ctx.Err() != nil:
		return fail(http.StatusInternalServerError, "internal", "failed to record playback history")
	case errors.Is(err, errIdentifiedTooLarge):
		return fail(http.StatusRequestEntityTooLarge, "request_too_large", "an identified batch holds at most 200 events and 4 MiB")
	case err != nil:
		return fail(http.StatusBadRequest, "bad_request", "request body must be {events:[...]}")
	}
	results := make([]identifiedEventResultDTO, len(events))
	validRows, validIdx := make([]manifest.IdentifiedHistoryRow, 0, len(events)), make([]int, 0, len(events))
	for i, ev := range events {
		normPath := manifest.NormalizeHistoryPath(ev.Path)
		res := identifiedEventResultDTO{Index: i, HistoryEventID: ev.HistoryEventID}
		switch {
		case !lowercaseUUIDRe.MatchString(ev.HistoryEventID):
			res.HistoryEventID, res.Outcome = "", "invalid_id"
		case normPath == "":
			res.Outcome = "invalid_path"
		case ev.StartedAt <= 0:
			res.Outcome = "invalid_start"
		case ev.DurationUsed.invalid || math.IsNaN(ev.DurationUsed.val) || math.IsInf(ev.DurationUsed.val, 0) || ev.DurationUsed.val <= 0:
			res.Outcome = "invalid_duration"
		default:
			row := manifest.IdentifiedHistoryRow{
				SourceIncarnation: ev.SourceIncarnation, HistoryEventID: ev.HistoryEventID, ProducerBinding: ev.ProducerBinding,
				PlaybackHistoryRow: manifest.PlaybackHistoryRow{DeviceToken: dt, Path: normPath, StartedAt: ev.StartedAt, DurationUsed: ev.DurationUsed.val, Codec: ev.Codec, VariantID: ev.VariantID},
			}
			if t := ev.OutputTarget; t != nil {
				row.IfaceType, row.DeviceName, row.OutputRate, row.IsDoP = t.InterfaceType, t.DeviceName, t.OutputRate, t.IsDoP
			}
			validRows, validIdx = append(validRows, row), append(validIdx, i)
			continue
		}
		results[i] = res
	}
	storeRes, err := store.InsertIdentifiedHistoryBatch(ctx, validRows)
	if err != nil || len(storeRes) != len(validRows) {
		return fail(http.StatusInternalServerError, "internal", "failed to record playback history")
	}
	accepted := 0
	for j, idx := range validIdx {
		r := storeRes[j]
		results[idx] = identifiedEventResultDTO{Index: idx, HistoryEventID: validRows[j].HistoryEventID, Outcome: r.Outcome, Reason: r.Reason}
		if r.Outcome == manifest.IdentifiedOutcomeOrdinaryOnly {
			accepted++
		}
	}
	return identifiedHistoryReply{status: http.StatusAccepted, body: &identifiedBatchResponse{Accepted: accepted, Dropped: len(events) - accepted, Results: results}}
}
