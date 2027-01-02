package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/pairing"
)

// streamWait bounds each wait for a stream in this file. A healthy one is
// over in milliseconds.
const streamWait = 30 * time.Second

// heldStream is an event stream a case holds open while a goroutine of its
// own reads it.
type heldStream struct {
	path  string
	ended chan struct{} // closed once the body has ended

	mu   sync.Mutex
	read []byte
	err  error // what broke the body off; nil where it ended by itself
}

// holdStream opens the stream at path and reads it until it ends, or until
// the case does. Only the answer's headers have a limit in time.
func holdStream(t *testing.T, hs *httptest.Server, path, bearer string) *heldStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	connect := time.AfterFunc(streamWait, cancel)
	resp, err := openEventStream(ctx, hs.Client(), hs.URL+path, bearer)
	connect.Stop()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		t.Fatalf("GET %s = %d %s, want a stream", path, resp.StatusCode, body)
	}
	s := &heldStream{path: path, ended: make(chan struct{})}
	go func() {
		defer close(s.ended)
		defer resp.Body.Close()
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			s.mu.Lock()
			s.read = append(s.read, buf[:n]...)
			if err != nil && !errors.Is(err, io.EOF) {
				s.err = err
			}
			s.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return s
}

// sent is what the stream has sent so far, without the keep-alives, which
// come by the clock.
func (s *heldStream) sent() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.ReplaceAll(string(s.read), "event: heartbeat\ndata: {}\n\n", "")
}

// requireSent waits until the stream has sent exactly want.
func (s *heldStream) requireSent(t *testing.T, want string) {
	t.Helper()
	for deadline := time.Now().Add(streamWait); ; time.Sleep(time.Millisecond) {
		got := s.sent()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s sent\n%q, want\n%q", s.path, got, want)
		}
	}
}

// requireEnded waits until the stream has ended, and requires that it ended
// as a finished answer does and that want is all it ever sent.
func (s *heldStream) requireEnded(t *testing.T, want string) {
	t.Helper()
	select {
	case <-s.ended:
	case <-time.After(streamWait):
		t.Fatalf("GET %s is still open", s.path)
	}
	s.mu.Lock()
	err := s.err
	s.mu.Unlock()
	if err != nil {
		t.Fatalf("GET %s broke off: %v", s.path, err)
	}
	s.requireSent(t, want)
}

// requireOpen fails the case if the stream has ended. It is asked once an
// event published after whatever could have ended the stream has arrived.
func (s *heldStream) requireOpen(t *testing.T) {
	t.Helper()
	select {
	case <-s.ended:
		t.Fatalf("GET %s has ended", s.path)
	default:
	}
}

// sseEvent is one event as a stream sends it.
func sseEvent(id int, topic, data string) string {
	return fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", id, topic, data)
}

// streamedRequest is a pairing request that a case opens streams on.
type streamedRequest struct {
	f                pairingEventsFixture
	id, secret, code string
}

// pend makes a request of the fixture's bridge.
func (f pairingEventsFixture) pend(t *testing.T, label string) streamedRequest {
	t.Helper()
	id, secret := createPendingRequest(t, f.hs, label)
	for _, req := range f.requests.List() {
		if req.ID == id {
			return streamedRequest{f: f, id: id, secret: secret, code: req.VerificationCode}
		}
	}
	t.Fatalf("the store does not hold the request %s it was just given", id)
	return streamedRequest{}
}

func (r streamedRequest) topic() string { return "pairing." + r.id }

// stream opens the request's own event stream, as its phone does.
func (r streamedRequest) stream(t *testing.T) *heldStream {
	t.Helper()
	return holdStream(t, r.f.hs, "/v1/pairing/"+r.id+"/events", r.secret)
}

// event is the nth event of the broker about this request, with the state and
// the seconds left it names, and more for the members only some states have.
func (r streamedRequest) event(n int, state string, left int, more string) string {
	return sseEvent(n, r.topic(), fmt.Sprintf(
		`{"status":%q,"ttlSecondsRemaining":%d,"bridgeStartedAt":%d,"verificationCode":%q%s}`,
		state, left, r.f.srv.StartedAt().UnixMilli(), r.code, more))
}

// requireDelete deletes the request with the secret given and requires the
// status.
func (r streamedRequest) requireDelete(t *testing.T, secret string, status int) {
	t.Helper()
	resp := deletePairing(t, r.f.hs, r.id, secret)
	defer resp.Body.Close()
	if resp.StatusCode != status {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("DELETE = %d %s, want %d", resp.StatusCode, body, status)
	}
}

// TestEachPairingDecisionReachesAnOpenStreamAsBefore holds what a stream says
// of a decision to the bytes it has always sent: the state it opens with, then
// the decision, and then whatever comes, since a decision ends no stream. One
// opened after the decision begins with it.
func TestEachPairingDecisionReachesAnOpenStreamAsBefore(t *testing.T) {
	mint := func(string) (string, string, error) { return "raw-token", "tok-1", nil }
	for _, tc := range []struct {
		state  string
		more   string
		decide func(f pairingEventsFixture, clock *pairingClock, id string) error
	}{
		{"approved", `,"token":"raw-token","tokenId":"tok-1"`, func(f pairingEventsFixture, _ *pairingClock, id string) error {
			_, err := f.requests.Approve(id, "AB:CD:EF:01:02:03:FF", mint)
			return err
		}},
		{"declined", "", func(f pairingEventsFixture, _ *pairingClock, id string) error {
			_, err := f.requests.Decline(id)
			return err
		}},
		// The store tells of an expiry from its timer or, here, from a
		// decision that comes too late.
		{"expired", "", func(f pairingEventsFixture, clock *pairingClock, id string) error {
			clock.move(pairingTestTTL)
			if _, err := f.requests.Decline(id); !errors.Is(err, pairing.ErrAlreadyDecided) {
				return fmt.Errorf("Decline past the request's time = %v, want %v", err, pairing.ErrAlreadyDecided)
			}
			return nil
		}},
	} {
		t.Run(tc.state, func(t *testing.T) {
			clock := &pairingClock{}
			f := newPairingEventsFixture(t, pairing.Options{
				TTL: pairingTestTTL, Grace: pairingTestTTL, MaxPending: 4, Now: clock.now,
			})
			defer f.stopBroker()
			r := f.pend(t, tc.state)
			open := r.stream(t)
			sent := r.event(0, "pending", 3600, "")
			open.requireSent(t, sent)

			if err := tc.decide(f, clock, r.id); err != nil {
				t.Fatal(err)
			}
			sent += r.event(1, tc.state, 0, tc.more)
			open.requireSent(t, sent)

			late := r.stream(t)
			late.requireSent(t, r.event(0, tc.state, 0, tc.more))

			f.srv.EventPublisher().Publish(r.topic(), map[string]string{"after": "the decision"})
			after := sseEvent(2, r.topic(), `{"after":"the decision"}`)
			open.requireSent(t, sent+after)
			open.requireOpen(t)
			late.requireSent(t, r.event(0, tc.state, 0, tc.more)+after)
			late.requireOpen(t)
		})
	}
}

// TestDeletingAPairingRequestEndsItsOwnStreamsAlone: a delete that removed a
// request ends the streams opened on it, as a stream ends once its time is
// over, and no other: not another request's, and not a stream of /v1/events
// that asked for the request's topic, alone or beside another.
func TestDeletingAPairingRequestEndsItsOwnStreamsAlone(t *testing.T) {
	clock := &pairingClock{}
	f := newPairingEventsFixture(t, pairing.Options{
		TTL: pairingTestTTL, Grace: pairingTestTTL, MaxPending: 4, Now: clock.now,
	})
	defer f.stopBroker()
	token, _, err := f.tokens.Mint("a paired device")
	if err != nil {
		t.Fatal(err)
	}
	gone, stays := f.pend(t, "gone"), f.pend(t, "stays")
	first := gone.event(0, "pending", 3600, "")
	// The request's own streams come before the shared ones, which its cap
	// counts too.
	var own []*heldStream
	for range maxPairingSubscribersPerRequest {
		own = append(own, gone.stream(t))
	}
	for _, s := range own {
		s.requireSent(t, first)
	}
	others := stays.stream(t)
	sent := stays.event(0, "pending", 3600, "")
	others.requireSent(t, sent)
	alone := holdStream(t, f.hs, "/v1/events?topics="+gone.topic(), token)
	beside := holdStream(t, f.hs, "/v1/events?topics="+gone.topic()+",upscale", token)

	gone.requireDelete(t, gone.secret, http.StatusNoContent)
	if left := brokerSubscribers(f.srv.eventBroker); left != 3 {
		t.Errorf("once the delete has answered the broker holds %d streams, want the other 3", left)
	}
	for _, s := range own {
		s.requireEnded(t, first)
	}

	// Each of the three others still gets what is published for it.
	if _, err := f.requests.Decline(stays.id); err != nil {
		t.Fatal(err)
	}
	f.srv.EventPublisher().Publish(gone.topic(), map[string]string{"after": "the delete"})
	f.srv.EventPublisher().Publish("upscale.stats", map[string]string{"after": "the delete"})
	others.requireSent(t, sent+stays.event(1, "declined", 0, ""))
	others.requireOpen(t)
	onTopic := sseEvent(2, gone.topic(), `{"after":"the delete"}`)
	alone.requireSent(t, onTopic)
	alone.requireOpen(t)
	beside.requireSent(t, onTopic+sseEvent(3, "upscale.stats", `{"after":"the delete"}`))
	beside.requireOpen(t)
}

// TestADeleteThatRemovesNothingEndsNoPairingStream: a delete the store refused
// leaves the request's stream as it was, whatever the client is told.
func TestADeleteThatRemovesNothingEndsNoPairingStream(t *testing.T) {
	requireStillFed := func(t *testing.T, f pairingEventsFixture, r streamedRequest, s *heldStream, sent string, n int) {
		t.Helper()
		f.srv.EventPublisher().Publish(r.topic(), map[string]string{"after": "the delete"})
		s.requireSent(t, sent+sseEvent(n, r.topic(), `{"after":"the delete"}`))
		s.requireOpen(t)
	}

	t.Run("with another request's secret", func(t *testing.T) {
		clock := &pairingClock{}
		f := newPairingEventsFixture(t, pairing.Options{
			TTL: pairingTestTTL, Grace: pairingTestTTL, MaxPending: 4, Now: clock.now,
		})
		defer f.stopBroker()
		r, another := f.pend(t, "one"), f.pend(t, "another")
		s := r.stream(t)
		sent := r.event(0, "pending", 3600, "")
		s.requireSent(t, sent)
		r.requireDelete(t, another.secret, http.StatusUnauthorized)
		requireStillFed(t, f, r, s, sent, 1)
	})

	// An approved request whose token nobody fetched: once its time and its
	// grace are over the store takes the token back, and keeps the request
	// until it has. The client is told 204, and there is a request still.
	t.Run("while its token is being taken back", func(t *testing.T) {
		clock := &pairingClock{}
		taking, letGo := make(chan struct{}), make(chan struct{})
		f := newPairingEventsFixture(t, pairing.Options{
			TTL: pairingTestTTL, Grace: time.Millisecond, MaxPending: 4, Now: clock.now,
			RevokeToken: func(string) error {
				close(taking)
				<-letGo
				return nil
			},
		})
		defer f.stopBroker()
		defer close(letGo)
		r := f.pend(t, "approved")
		s := r.stream(t)
		sent := r.event(0, "pending", 3600, "")
		s.requireSent(t, sent)

		// Approved at the last moment of its time, the request has the
		// shortest wait the store gives one, a second.
		clock.move(pairingTestTTL - 1)
		if _, err := f.requests.Approve(r.id, "AB:CD:EF:01:02:03:FF",
			func(string) (string, string, error) { return "raw-token", "tok-1", nil }); err != nil {
			t.Fatal(err)
		}
		sent += r.event(1, "approved", 0, `,"token":"raw-token","tokenId":"tok-1"`)
		s.requireSent(t, sent)
		select {
		case <-taking:
		case <-time.After(streamWait):
			t.Fatal("the store never took the token back")
		}

		r.requireDelete(t, r.secret, http.StatusNoContent)
		held := f.requests.List()
		if len(held) != 1 || held[0].ID != r.id || held[0].State != pairing.StateExpired || held[0].TokenID != "tok-1" {
			t.Fatalf("the store holds %+v, want the one request with its token", held)
		}
		requireStillFed(t, f, r, s, sent, 2)
	})
}

// openRefused asks for the request's stream where it is to be refused, and
// returns the answer.
func (r streamedRequest) openRefused(t *testing.T) pairingAnswer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), streamWait)
	defer cancel()
	resp, err := openEventStream(ctx, r.f.hs.Client(), r.f.hs.URL+"/v1/pairing/"+r.id+"/events", r.secret)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("the request is gone and was given a stream")
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return wholePairingAnswer(resp, string(body))
}

// deleteHere deletes the request from a goroutine that cannot end the case,
// and returns what came of it.
func (r streamedRequest) deleteHere() string {
	ctx, cancel := context.WithTimeout(context.Background(), streamWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, r.f.hs.URL+"/v1/pairing/"+r.id, nil)
	if err != nil {
		return err.Error()
	}
	req.Header.Set("Authorization", "Bearer "+r.secret)
	resp, err := r.f.hs.Client().Do(req)
	if err != nil {
		return err.Error()
	}
	_ = resp.Body.Close()
	return resp.Status
}

// TestAPairingStreamOpenedBesideTheDeleteIsAnswered404 holds a stream that is
// being opened at each place where a delete can come between its looks at the
// request: before its subscription, and after that and before its second look.
// The whole delete happens there. The stream is then answered as one opened
// afterwards is, headers and all, and the broker keeps nothing of it.
func TestAPairingStreamOpenedBesideTheDeleteIsAnswered404(t *testing.T) {
	for _, step := range []string{"subscription", "second look"} {
		t.Run("before its "+step, func(t *testing.T) {
			f := newPairingEventsFixture(t, pairing.Options{
				TTL: pairingTestTTL, Grace: pairingTestTTL, MaxPending: 4,
			})
			defer f.stopBroker()
			r := f.pend(t, "gone")
			deleted := make(chan string, 1)
			f.at(step, func() {
				select {
				case deleted <- r.deleteHere():
				default: // the case asks for what the first one did
				}
			})

			beside := r.openRefused(t)
			beside.requireSays(t, http.StatusNotFound, "unknown_request",
				"no such pairing request (may have expired or been cleaned up)")
			select {
			case answered := <-deleted:
				if answered != "204 No Content" {
					t.Fatalf("the delete = %s, want 204", answered)
				}
			default:
				t.Fatalf("the stream was answered without coming to its %s", step)
			}
			if after := r.openRefused(t); !reflect.DeepEqual(beside, after) {
				t.Errorf("beside the delete = %+v, want what comes after it, %+v", beside, after)
			}
			// The handler leaves the broker once it has answered.
			awaitTrue(t, streamWait, "the broker holds no stream", func() bool {
				return brokerSubscribers(f.srv.eventBroker) == 0
			})
		})
	}
}

// at has do run wherever a stream that is being opened comes to the step.
func (f pairingEventsFixture) at(step string, do func()) {
	hook := func(at string) {
		if at == step {
			do()
		}
	}
	f.srv.pairingStreamStep.Store(&hook)
}

// TestAPairingStreamBeginsWithAnApprovalThatCameBesideItsOpening approves a
// request at each place where that can come between the looks of a stream that
// is being opened at it. The stream begins with the approval and its token.
// Before its subscription nobody tells the stream of it, so its second look
// alone can know; after that the broker tells it as well.
func TestAPairingStreamBeginsWithAnApprovalThatCameBesideItsOpening(t *testing.T) {
	const more = `,"token":"raw-token","tokenId":"tok-1"`
	for _, tc := range []struct {
		step string
		told bool
	}{
		{"subscription", false},
		{"second look", true},
	} {
		t.Run("before its "+tc.step, func(t *testing.T) {
			f := newPairingEventsFixture(t, pairing.Options{
				TTL: pairingTestTTL, Grace: pairingTestTTL, MaxPending: 4,
			})
			defer f.stopBroker()
			r := f.pend(t, "approved")
			// The broker tells of a decision from a goroutine of its own, to
			// all who are subscribed at that moment.
			told, _, err := f.srv.eventBroker.subscribe([]string{r.topic()}, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			defer f.srv.eventBroker.unsubscribe(told)
			approved := make(chan error, 1)
			f.at(tc.step, func() {
				_, err := f.requests.Approve(r.id, "AB:CD:EF:01:02:03:FF",
					func(string) (string, string, error) { return "raw-token", "tok-1", nil })
				for late := time.After(streamWait); err == nil; {
					select {
					case env := <-told.ch:
						if env.Topic == r.topic() { // and not a heartbeat
							approved <- nil
							return
						}
					case <-late:
						err = errors.New("the broker told nobody of the approval")
					}
				}
				approved <- err
			})

			stream := r.stream(t)
			sent := r.event(0, "approved", 0, more)
			if tc.told {
				sent += r.event(1, "approved", 0, more)
			}
			stream.requireSent(t, sent)
			if err := <-approved; err != nil {
				t.Fatal(err)
			}

			f.srv.EventPublisher().Publish(r.topic(), map[string]string{"after": "the decision"})
			stream.requireSent(t, sent+sseEvent(2, r.topic(), `{"after":"the decision"}`))
			stream.requireOpen(t)
		})
	}
}

// TestAPairingStreamsEndAndItsHandlersLeaveComeInEitherOrder: the delete may
// end a stream just as its handler leaves by itself. Whichever comes first,
// and however often, the stream is out of the broker, its channel is closed
// only where the delete found it there, and what is published afterwards
// reaches the stream beside it that asked for the same topic.
func TestAPairingStreamsEndAndItsHandlersLeaveComeInEitherOrder(t *testing.T) {
	const id = "0a1b2c3d4e5f"
	for _, tc := range []struct {
		name   string
		steps  []string
		closed bool
	}{
		{"the delete first", []string{"end", "leave"}, true},
		{"the handler first", []string{"leave", "end"}, false},
		{"each of them twice", []string{"end", "end", "leave", "leave"}, true},
		{"the end of no request", []string{"end none", "leave"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newEventBroker()
			defer b.Start()()
			shared, _, err := b.subscribe([]string{pairingTopic(id)}, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			own, err := b.subscribePairing(id)
			if err != nil {
				t.Fatal(err)
			}
			for _, step := range tc.steps {
				switch step {
				case "end":
					b.endPairing(id)
				case "end none":
					b.endPairing("")
				case "leave":
					b.unsubscribe(own)
				}
			}
			b.Publish(pairingTopic(id), "afterwards")
			select {
			case env, open := <-shared.ch:
				if !open || string(env.Data) != `"afterwards"` {
					t.Errorf("the other stream got %s (open=%v), want what was published", env.Data, open)
				}
			case <-time.After(streamWait):
				t.Error("the other stream got nothing")
			}
			if left := brokerSubscribers(b); left != 1 {
				t.Errorf("the broker holds %d streams, want the other one alone", left)
			}
			select {
			case env, open := <-own.ch:
				if open {
					t.Errorf("the ended stream got %s", env.Data)
				} else if !tc.closed {
					t.Error("the channel was closed with no delete that found its stream")
				}
			default:
				if tc.closed {
					t.Error("the delete left the channel open")
				}
			}
		})
	}
}
