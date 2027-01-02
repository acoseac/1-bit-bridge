package cloudcopy_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acoseac/1-bit-bridge/internal/admin"
	"github.com/acoseac/1-bit-bridge/internal/atomicwrite"
	"github.com/acoseac/1-bit-bridge/internal/auth"
	"github.com/acoseac/1-bit-bridge/internal/cloudcopy"
	"github.com/acoseac/1-bit-bridge/internal/config"
	"github.com/acoseac/1-bit-bridge/internal/pairing"
)

const (
	unpaired   = "unpaired"            // why a sign-in is over whose phone is not paired any more
	unreadable = "pairings-unreadable" // why one waits while nobody can read which phones are
)

// elsewhere is what another process has of the paired devices of r, as a command of the
// bridge's has beside a bridge that runs.
func elsewhere(t *testing.T, r *cloudcopy.Rig) *auth.Store {
	t.Helper()
	store, err := auth.OpenStore(r.Paired)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// deviceRoutes is the console of r's bridge, for its routes about the paired devices.
func deviceRoutes(t *testing.T, r *cloudcopy.Rig) *console {
	t.Helper()
	return newConsole(t, r.Job, func(_ *config.Config, deps *admin.Deps) { deps.Auth = r.Phones })
}

// expires has the pairing called id expire at at, never where that is zero.
func expires(t *testing.T, store *auth.Store, id string, at time.Time) {
	t.Helper()
	when := &at
	if at.IsZero() {
		when = nil
	}
	if _, err := store.SetExpiry(id, when); err != nil {
		t.Fatal(err)
	}
}

// expired has the pairing called id expire by itself, and comes back once it has.
func expired(t *testing.T, r *cloudcopy.Rig, id string) {
	t.Helper()
	at := time.Now().Add(20 * time.Millisecond) // on the wall clock, which is what an expiry goes by
	expires(t, elsewhere(t, r), id, at)
	for !time.Now().After(at) {
		time.Sleep(time.Until(at) + time.Millisecond)
	}
}

// unpairings are the ways in which a pairing ends, each as far as the bridge hears of it.
var unpairings = []struct {
	name string
	do   func(t *testing.T, r *cloudcopy.Rig, id string)
}{
	{"removed on the console", func(t *testing.T, r *cloudcopy.Rig, id string) {
		if status, _, body := deviceRoutes(t, r).send(http.MethodDelete, "/api/tokens/"+id, "", ""); status != http.StatusNoContent {
			t.Fatalf("the removal is answered %d %s", status, body)
		}
	}},
	{"removed by another process", func(t *testing.T, r *cloudcopy.Rig, id string) {
		if err := elsewhere(t, r).Revoke(id); err != nil {
			t.Fatal(err)
		}
		r.Look()
	}},
	{"removed by the pairing flow", func(t *testing.T, r *cloudcopy.Rig, id string) {
		// The phone never says that its token arrived, and the flow takes it back by itself.
		flow := pairing.NewStore(pairing.Options{TTL: time.Second, Grace: time.Millisecond, RevokeToken: r.Phones.Revoke})
		t.Cleanup(flow.Close)
		secret := sha256.Sum256([]byte("the poll's secret"))
		asked, err := flow.CreateRequest(phoneA, "2.3.0", hex.EncodeToString(secret[:]), "192.0.2.7", "AB:CD", "")
		if err == nil {
			_, err = flow.Approve(asked.ID, "AB:CD", func(string) (string, string, error) { return "raw", id, nil })
		}
		if err != nil {
			t.Fatal(err)
		}
	}},
	{"expired on the console", func(t *testing.T, r *cloudcopy.Rig, id string) {
		now := `{"expiresAt":"` + time.Now().Add(-time.Second).UTC().Format(time.RFC3339Nano) + `"}`
		if status, _, body := deviceRoutes(t, r).send(http.MethodPatch, "/api/tokens/"+id, "application/json", now); status != http.StatusOK {
			t.Fatalf("the expiry is answered %d %s", status, body)
		}
	}},
	{"expired by itself", func(t *testing.T, r *cloudcopy.Rig, id string) {
		expired(t, r, id)
		r.Look()
	}},
}

// frees waits until the place is free, however often the bridge rested before that.
func frees(t *testing.T, r *cloudcopy.Rig) {
	t.Helper()
	comes(t, "the end of the sign-in", func() bool { return r.As(cloudcopy.Console()).Status().State == cloudcopy.StateSignedOut })
}

// over requires that the sign-in of a has ended with its pairing, and that the place is free
// for the next phone that is paired.
func over(t *testing.T, r *cloudcopy.Rig, here cloudcopy.Here, a cloudcopy.Caller) {
	t.Helper()
	if st := r.As(cloudcopy.Console()).Status(); st.Message != "The phone that set this up is no longer paired with this bridge." {
		t.Errorf("the console reads %q", st.Message)
	}
	if file := r.File(); file != nil {
		t.Errorf("the file is %v", file)
	}
	next, _ := r.Pair("the next phone")
	isFree(t, r, here, unpaired, a, next)
}

// ends requires that the sign-in of a, whose phone is not paired any more, goes through its
// ending, where the account service is told once (told is its answer) and b sees no more than
// before, and that it is over then.
func ends(t *testing.T, r *cloudcopy.Rig, here cloudcopy.Here, told *cloudcopy.Held, a, b cloudcopy.Caller) {
	t.Helper()
	cloudcopy.Within(t, told.Here, "the word to the account service")
	if st := r.As(cloudcopy.Console()).Status(); st.State != cloudcopy.StateEnding || st.Reason != unpaired {
		t.Errorf("while it ends the console reads %+v", st)
	}
	refused(t, "while it ends", r.As(b), here)
	close(told.Go)
	frees(t, r)
	r.Asks("revoke")
	over(t, r, here, a)
}

// TestPairingEndsTheSignIn: a sign-in ends with the pairing of the phone that made it, however
// that ends and whatever the sign-in is at. A visitor whose phone is unpaired keeps no bridge
// signed in to a library of their own.
func TestPairingEndsTheSignIn(t *testing.T) {
	t.Run("a disk that refuses the ending", func(t *testing.T) { aDiskThatRefusesTheEnding(t, false) })
	t.Run("a disk that refuses the ending, and a restart", func(t *testing.T) { aDiskThatRefusesTheEnding(t, true) })
	redeeming := signInSteps[1]
	redeeming.name, redeeming.comes = "redeeming", func(t *testing.T, r *cloudcopy.Rig) {
		r.ToWaiting()
		holds(t, r, cloudcopy.PathRedeem, func() { r.Pass(five) })
	}
	for _, way := range unpairings {
		for _, step := range append(slices.Clone(signInSteps[:4]), redeeming) {
			t.Run(way.name+"/"+step.name, func(t *testing.T) {
				t.Parallel()
				r, here := cloudcopy.NewRig(t), emptyHere(t)
				a, id := r.Pair(phoneA)
				b, _ := r.Pair(phoneB)
				r.By = a
				step.comes(t, r)
				r.Script.Forget()
				told := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
				way.do(t, r, id)
				if step.state != cloudcopy.StateAsking {
					ends(t, r, here, told, a, b)
					return
				}
				frees(t, r) // the service has given nothing that could be taken back
				r.Asks()
				over(t, r, here, a)
			})
		}
	}
	for _, step := range signInSteps[1:] {
		t.Run("removed while the bridge was down/"+step.name, func(t *testing.T) {
			t.Parallel()
			r, here := cloudcopy.NewRig(t), emptyHere(t)
			a, id := r.Pair(phoneA)
			b, _ := r.Pair(phoneB)
			r.By = a
			step.comes(t, r)
			r.Stop()
			if err := elsewhere(t, r).Revoke(id); err != nil {
				t.Fatal(err)
			}
			r.Script.Forget()
			if step.state == cloudcopy.StateEnding { // which goes on, and is no other one for it
				r.Script.Answer("revoke, again")
				r.Start()
				frees(t, r)
				r.Asks("revoke")
				isFree(t, r, here, "signed-out", a, b)
				return
			}
			told := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
			r.Start()
			ends(t, r, here, told, a, b)
		})
	}
	t.Run("while it ends already", func(t *testing.T) {
		t.Parallel()
		r, here := cloudcopy.NewRig(t), emptyHere(t)
		a, id := r.Pair(phoneA)
		b, _ := r.Pair(phoneB)
		r.By = a
		r.ToActive()
		told := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
		if _, err := r.As(a).SignOut(t.Context(), false); err != nil {
			t.Fatal(err)
		}
		cloudcopy.Within(t, told.Here, "the end of the permission")
		if err := r.Phones.Revoke(id); err != nil {
			t.Fatal(err)
		}
		close(told.Go)
		frees(t, r)
		r.Asks("revoke")
		isFree(t, r, here, "signed-out", a, b)
	})
	t.Run("before the first look is over", beforeTheFirstLook)
	t.Run("in the middle of a song", inTheMiddleOfASong)
	t.Run("before a copy goes on", beforeACopyGoesOn)
	t.Run("an expiry that is extended", anExpiryThatIsExtended)
	t.Run("nobody has looked since", nobodyHasLookedSince)
	t.Run("what ends nothing", whatEndsNothing)
}

// sameFolder answers whether two paths name one folder. On macOS the temporary folder has two
// names, and the file that is being written carries the other one.
func sameFolder(a, b string) bool {
	one, err := os.Stat(a)
	other, otherErr := os.Stat(b)
	return err == nil && otherErr == nil && os.SameFile(one, other)
}

// aDiskThatRefusesTheEnding: the sign-in is over for this bridge all the same, and the account
// service hears of it. A bridge that stops before the disk has it finds the sign-in whole, and
// its pairing gone.
func aDiskThatRefusesTheEnding(t *testing.T, again bool) {
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, id := r.Pair(phoneA)
	b, _ := r.Pair(phoneB)
	var broken atomic.Bool
	t.Cleanup(atomicwrite.SetSyncFileForTest(func(f *os.File) error {
		if broken.Load() && sameFolder(filepath.Dir(f.Name()), r.Dir) {
			return errors.New("the test's disk is full")
		}
		return nil
	}))
	r.By = a
	r.ToActive()
	broken.Store(true)
	told := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
	if err := r.Phones.Revoke(id); err != nil {
		t.Fatal(err)
	}
	cloudcopy.Within(t, told.Here, "the word to the account service")
	if st := r.As(cloudcopy.Console()).Status(); st.State != cloudcopy.StateEnding || !st.NotSaved || r.Step() != "active" {
		t.Errorf("the disk refuses, the file says %q and the console %+v", r.Step(), st)
	}
	refused(t, "while it ends", r.As(b), here)
	if again {
		r.Stop()
		r.Script.Forget()
		r.Script.Answer("revoke, again")
		r.Start()
	} else {
		close(told.Go)
	}
	frees(t, r)
	r.Asks("revoke")
	broken.Store(false)
	over(t, r, here, a)
}

// copying is a bridge whose phone phoneA copies, with the first part of a song on its way to
// the library and held, and the copy's name.
func copying(t *testing.T) (s *scene, part *cloudcopy.Held, of cloudcopy.CopyName) {
	t.Helper()
	s = pairOf(t, phoneA)
	part = s.holds("chunk")
	s.home.Begin()
	cloudcopy.Within(t, part.Here, "the first part of a song")
	s.was()
	return s, part, s.home.Name()
}

// gone requires that nothing of the copy of is left, and that the library was asked nothing
// since the last look at that.
func gone(t *testing.T, s *scene, of cloudcopy.CopyName) {
	t.Helper()
	h := s.home
	if asked := s.was(); len(asked) > 0 {
		t.Errorf("the library was asked %q", asked)
	}
	comes(t, "the end of the database", func() bool { return len(places(t, h)) == 0 })
	nothing(t, h.As(h.By), h.Here(), of, cloudcopy.ErrNotSignedIn)
}

// beforeTheFirstLook: a bridge that starts asks nothing for a phone, and goes on with no copy
// of its, before it has seen that the phone is paired.
func beforeTheFirstLook(t *testing.T) {
	t.Parallel()
	s, _, of := copying(t)
	h := s.home
	h.Stop()
	s.was()
	if err := os.Remove(h.Paired); err != nil {
		t.Fatal(err)
	}
	looks, found := make(chan struct{}, 1), make(chan struct{})
	h.Missing(func(ctx context.Context) error {
		select {
		case looks <- struct{}{}:
		default:
		}
		select {
		case <-found:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	told := h.Script.Hold(cloudcopy.PathRevoke, h.Script.Recorded("revoke"))
	h.Start()
	h.Job.Ready(h.Here())
	cloudcopy.Within(t, looks, "the first look at the pairings")
	calm()
	h.Asks()
	if st := h.Copy(); st.State == cloudcopy.CopyNone || st.PlanID != of.Plan {
		t.Errorf("before the look was over the copy is %s", brief(st))
	}
	close(found)
	cloudcopy.Within(t, told.Here, "the word to the account service")
	h.Hands.Free(nil)
	close(told.Go)
	frees(t, h.Rig)
	h.Asks("revoke")
	gone(t, s, of)
	over(t, h.Rig, h.Here(), h.By)
}

// inTheMiddleOfASong the copy ends with its sign-in: the part that is under way is given up,
// no other follows, and nothing at home is touched.
func inTheMiddleOfASong(t *testing.T) {
	t.Parallel()
	s, _, of := copying(t)
	h := s.home
	a := h.By
	b, _ := h.Pair(phoneB)
	home := under(t, h.Music)
	told := h.Script.Hold(cloudcopy.PathRevoke, h.Script.Recorded("revoke"))
	if err := h.Phones.Revoke(a.ID()); err != nil {
		t.Fatal(err)
	}
	cloudcopy.Within(t, told.Here, "the word to the account service")
	refused(t, "while it ends", h.As(b), h.Here(), of)
	h.Hands.Free(nil)
	close(told.Go)
	frees(t, h.Rig)
	h.Asks("revoke")
	gone(t, s, of)
	over(t, h.Rig, h.Here(), a)
	if now := under(t, h.Music); !slices.Equal(now, home) {
		t.Errorf("the music at home is %q, was %q", now, home)
	}
}

// beforeACopyGoesOn, after a restart in which the phone was unpaired, it is over.
func beforeACopyGoesOn(t *testing.T) {
	t.Parallel()
	s, _, of := copying(t)
	h := s.home
	h.Stop()
	s.was()
	if err := elsewhere(t, h.Rig).Revoke(h.By.ID()); err != nil {
		t.Fatal(err)
	}
	h.Hands.Free(nil)
	h.Script.Answer("revoke")
	h.Start()
	h.Job.Ready(h.Here())
	frees(t, h.Rig)
	h.Asks("revoke")
	gone(t, s, of)
	over(t, h.Rig, h.Here(), h.By)
}

// anExpiryThatIsExtended before the bridge has seen that the time has passed ends nothing, and
// after that it brings nothing back.
func anExpiryThatIsExtended(t *testing.T) {
	t.Parallel()
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, id := r.Pair(phoneA)
	b, _ := r.Pair(phoneB)
	r.By = a
	r.ToActive()
	expired(t, r, id)
	expires(t, r.Phones, id, time.Now().Add(time.Hour))
	r.Sure()
	r.Look()
	r.Is(cloudcopy.StateSignedIn, "")
	r.Asks()
	r.Script.Answer("revoke")
	expired(t, r, id)
	r.Look()
	frees(t, r)
	expires(t, r.Phones, id, time.Time{})
	r.Look() // which finds nobody to look for, and is the last one
	r.LooksNever()
	r.Start()
	r.Rests()
	r.Asks("revoke")
	vacant(t, r, here, "", a, b) // why it ended went with the restart, and it does not come back
}

// whatEndsNothing: a new token for the same phone, and the end of another phone's pairing. And
// no pairing is behind a sign-in that was begun on the console.
func whatEndsNothing(t *testing.T) {
	t.Parallel()
	r := cloudcopy.NewRig(t)
	a, id := r.Pair(phoneA)
	_, second := r.Pair(phoneB)
	_, third := r.Pair(phoneC)
	r.By = a
	r.ToActive()
	file := wire(t, r.File())
	stands := func(after string) {
		t.Helper()
		r.Sure()
		r.Look()
		r.Is(cloudcopy.StateSignedIn, "")
		r.Asks()
		if now := wire(t, r.File()); now != file {
			t.Errorf("after %s the file is %s, was %s", after, now, file)
		}
	}
	if status, _, body := deviceRoutes(t, r).send(http.MethodPost, "/api/tokens/"+id+"/rotate", "application/json", "{}"); status != http.StatusOK {
		t.Fatalf("a new token is answered %d %s", status, body)
	}
	stands("a new token")
	if _, _, err := elsewhere(t, r).Rotate(id); err != nil {
		t.Fatal(err)
	}
	stands("a new token by another process")
	if err := r.Phones.Revoke(second); err != nil {
		t.Fatal(err)
	}
	stands("the end of another pairing")
	expired(t, r, third)
	stands("the end of a third one, by itself")
	expires(t, r.Phones, id, time.Now().Add(time.Hour))
	stands("an expiry that is to come")
	r.Start()
	r.Rests()
	stands("a restart")

	mine := cloudcopy.NewRig(t)
	_, id = mine.Pair(phoneA)
	mine.ToActive()
	if err := mine.Phones.Revoke(id); err != nil {
		t.Fatal(err)
	}
	mine.LooksNever()
	mine.Is(cloudcopy.StateSignedIn, "")
	mine.Asks()
}

// listed is the rows of data, the paired devices' file.
func listed(t *testing.T, data []byte) (rows []map[string]any) {
	t.Helper()
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// beside is data, the paired devices' file, with the row of one more phone in it.
func beside(t *testing.T, data []byte, id, hash string) []byte {
	t.Helper()
	return []byte(wire(t, append(listed(t, data), map[string]any{"id": id, "name": phoneC, "hash": hash, "createdAt": "2027-01-02T03:04:05Z"})))
}

// row is data, the paired devices' file, once change has seen the row of the pairing called
// id, and without that row where change is nil.
func row(t *testing.T, data []byte, id string, change func(row map[string]any)) []byte {
	t.Helper()
	rows := listed(t, data)
	at := slices.IndexFunc(rows, func(row map[string]any) bool { return row["id"] == id })
	if at < 0 {
		t.Fatalf("no pairing %s is in %s", id, data)
	}
	if change == nil {
		rows = slices.Delete(rows, at, at+1)
	} else {
		change(rows[at])
	}
	return []byte(wire(t, rows))
}

func puts(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// damage gives the paired devices' file, which was was, a form that says nothing of any phone.
type damage func(t *testing.T, path string, was []byte, id string)

var damages = []struct {
	name   string
	starts bool // whether a bridge starts beside it
	does   damage
}{
	{"zero bytes", true, func(t *testing.T, path string, _ []byte, _ string) { puts(t, path, nil) }},
	{"null", true, func(t *testing.T, path string, _ []byte, _ string) { puts(t, path, []byte("null")) }},
	{"half a document", false, func(t *testing.T, path string, was []byte, _ string) { puts(t, path, was[:len(was)/2]) }},
	{"a row without an id", true, func(t *testing.T, path string, was []byte, id string) {
		puts(t, path, row(t, was, id, func(row map[string]any) { delete(row, "id") }))
	}},
	{"a row without a hash", true, func(t *testing.T, path string, was []byte, id string) {
		puts(t, path, row(t, was, id, func(row map[string]any) { delete(row, "hash") }))
	}},
	{"a read that is refused", false, func(t *testing.T, path string, _ []byte, _ string) {
		if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil { // refused to root too, unlike a mode
			t.Fatal(err)
		}
	}},
	{"an id cut short", true, func(t *testing.T, path string, was []byte, id string) {
		puts(t, path, row(t, was, id, func(row map[string]any) { row["id"] = id[:7] }))
	}},
	{"a hash cut short", true, func(t *testing.T, path string, was []byte, id string) {
		puts(t, path, row(t, was, id, func(row map[string]any) { row["hash"] = fmt.Sprint(row["hash"])[:40] }))
	}},
	{"another's id cut short", true, func(t *testing.T, path string, was []byte, _ string) {
		puts(t, path, beside(t, was, "fedcba9", strings.Repeat("ab", 32)))
	}},
	{"another's hash cut short", true, func(t *testing.T, path string, was []byte, _ string) {
		puts(t, path, beside(t, was, "fedcba987654", strings.Repeat("ab", 20)))
	}},
}

// damaged has d done to the file of r's paired devices, and mend puts it back.
func damaged(t *testing.T, r *cloudcopy.Rig, d damage) (mend func()) {
	t.Helper()
	was, err := os.ReadFile(r.Paired)
	if err != nil {
		t.Fatal(err)
	}
	d(t, r.Paired, was, r.By.ID())
	return func() {
		t.Helper()
		if err := os.RemoveAll(r.Paired); err != nil {
			t.Fatal(err)
		}
		puts(t, r.Paired, was)
	}
}

// suspended requires that the sign-in stands while nobody can read whether its phone is
// paired, and that it says so to whoever may read it.
func suspended(t *testing.T, r *cloudcopy.Rig) {
	t.Helper()
	if _, there := r.Job.Library(); !there {
		t.Error("the bridge has no library any more")
	}
	for _, by := range []cloudcopy.Caller{r.By, cloudcopy.Console()} {
		if st := r.As(by).Status(); st.State != cloudcopy.StateSignedIn || st.Reason != unreadable || st.Message == "" || st.Next == "" {
			t.Errorf("while the file cannot be read the sign-in is %+v", st)
		}
	}
}

// TestPairingStoreReplaced: the file of the paired devices is read itself, whatever its size
// and its date say. What is no whole document proves nothing: nobody's sign-in ends by it,
// nothing is asked or sent for that phone meanwhile, and once the file is whole again the
// same work goes on by itself, with nothing of it dropped.
func TestPairingStoreReplaced(t *testing.T) {
	for _, c := range []struct {
		name string
		does func(t *testing.T, r *cloudcopy.Rig, was []byte, id string)
	}{
		{"by one of the same size and date", func(t *testing.T, r *cloudcopy.Rig, was []byte, id string) {
			r.Phones.List() // so that the store's own copy is of the file as it is now
			st, err := os.Stat(r.Paired)
			if err != nil {
				t.Fatal(err)
			}
			now := row(t, was, id, nil)
			puts(t, r.Paired, append(now, bytes.Repeat([]byte(" "), len(was)-len(now))...))
			if err := os.Chtimes(r.Paired, st.ModTime(), st.ModTime()); err != nil {
				t.Fatal(err)
			}
			if got, err := os.Stat(r.Paired); err != nil || got.Size() != st.Size() || !got.ModTime().Equal(st.ModTime()) {
				t.Fatalf("the file shows that it was replaced: %v, %v", got, err)
			}
			if !slices.ContainsFunc(r.Phones.List(), func(tok auth.Token) bool { return tok.ID == id }) {
				t.Fatal("the store's own copy noticed it, and this case shows nothing")
			}
		}},
		{"by an empty list", func(t *testing.T, r *cloudcopy.Rig, _ []byte, _ string) { puts(t, r.Paired, []byte("[]")) }},
		{"by nothing, twice", func(t *testing.T, r *cloudcopy.Rig, _ []byte, _ string) {
			r.Missing(func(context.Context) error { return nil })
			if err := os.Remove(r.Paired); err != nil {
				t.Fatal(err)
			}
		}},
		{"by a null, and then by a list that lacks it", func(t *testing.T, r *cloudcopy.Rig, _ []byte, _ string) {
			puts(t, r.Paired, []byte("null\n")) // as the store itself leaves it where it stops and found no file
			r.Look()
			suspended(t, r)
			if _, _, err := r.Phones.Mint("a phone that is paired since"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, here := cloudcopy.NewRig(t), emptyHere(t)
			a, id := r.Pair(phoneA)
			b, _ := r.Pair(phoneB)
			r.By = a
			r.ToActive()
			was, err := os.ReadFile(r.Paired)
			if err != nil {
				t.Fatal(err)
			}
			c.does(t, r, was, id)
			told := r.Script.Hold(cloudcopy.PathRevoke, r.Script.Recorded("revoke"))
			r.Look()
			ends(t, r, here, told, a, b)
		})
	}
	t.Run("by nothing, once", func(t *testing.T) {
		t.Parallel()
		r := cloudcopy.NewRig(t)
		r.By, _ = r.Pair(phoneA)
		r.ToActive()
		was, err := os.ReadFile(r.Paired)
		if err != nil {
			t.Fatal(err)
		}
		looked := false
		r.Missing(func(context.Context) error { looked = true; return os.WriteFile(r.Paired, was, 0o600) })
		if err := os.Remove(r.Paired); err != nil {
			t.Fatal(err)
		}
		r.Look()
		r.Is(cloudcopy.StateSignedIn, "")
		r.Asks()
		if !looked {
			t.Error("nobody looked while the file was not there, and this case shows nothing")
		}
	})
	for _, d := range damages {
		t.Run("by "+d.name, func(t *testing.T) { t.Parallel(); nothingEndsByIt(t, d.does) })
		t.Run("by "+d.name+", in the middle of a song", func(t *testing.T) { t.Parallel(); aSongWaits(t, d.does) })
		if d.starts {
			t.Run("by "+d.name+", at the start", func(t *testing.T) { t.Parallel(); aStartWaits(t, d.does) })
		}
	}
	t.Run("for longer than a day", aDayStandsStill)
	t.Run("before a sign-in", aSignInWaits)
	t.Run("while a plan is made", aPlanWaits)
	t.Run("while a library folder goes", aFolderGoesMeanwhile)
	t.Run("before the last word about a copy", aLastWordWaits)
	t.Run("before what an earlier sign-in left is dropped", aDropWaits)
	t.Run("before a plan that is over is tidied away", tidyingWaits)
}

// nothingEndsByIt: a sign-in that waits for its phone's approval asks nothing meanwhile, one
// that is good stays so, and is not asked about either, and one that ends goes on with that.
func nothingEndsByIt(t *testing.T, d damage) {
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, _ := r.Pair(phoneA)
	b, _ := r.Pair(phoneB)
	r.By = a
	r.ToWaiting()
	mend := damaged(t, r, d)
	r.Look()
	r.Pass(five) // and it is time for the next question, to which no answer is planned yet
	calm()
	r.Is(cloudcopy.StateWaiting, unreadable)
	r.Asks()
	r.Script.Answer("redeem, approved", "ack")
	mend()
	r.Look()
	r.Rests()
	r.Asks("redeem", "ack")
	r.Is(cloudcopy.StateSignedIn, "")

	file := wire(t, r.File())
	mend = damaged(t, r, d)
	for range 2 {
		r.Look()
		suspended(t, r)
	}
	refused(t, "while nobody can read the pairings", r.As(b), here)
	soon, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if _, err := r.As(a).Stands(soon); err != nil {
		t.Errorf("the question whether the permission stands is answered %v", err)
	}
	r.Asks()
	if now := wire(t, r.File()); now != file {
		t.Errorf("the sign-in's file is %s, was %s", now, file)
	}
	r.Script.Answer("ack, again")
	mend()
	r.Look()
	r.Rests()
	r.Asks("ack") // the question, now that it can be asked

	mend = damaged(t, r, d)
	r.Look()
	signsOut(t, r, r.As(a))
	r.Asks("revoke")
	mend()
	isFree(t, r, here, "signed-out", a, b)
}

// waiting waits until the copy of h says that it waits for the pairings.
func waiting(t *testing.T, h *cloudcopy.Home) {
	t.Helper()
	comes(t, "the copy's wait for the pairings", func() bool { st := h.Copy(); return st.State == cloudcopy.CopyWaiting && st.Reason == unreadable })
}

// goesOn requires that the copy of s comes to its end with no press, and that each byte of it
// has gone out once since the last look at that.
func goesOn(t *testing.T, s *scene) {
	t.Helper()
	h := s.home
	h.Finishes(s.want)
	want := map[string]int64{}
	for name, body := range s.sent {
		want[name] = int64(len(body))
	}
	if got := s.cloud.sent(); !maps.Equal(got, want) {
		t.Errorf("the library got %v bytes, want %v", got, want)
	}
	h.Is(cloudcopy.StateSignedIn, "")
	h.Asks()
}

// aSongWaits between two of its parts, and goes on with the next one.
func aSongWaits(t *testing.T, d damage) {
	s := pairOf(t, phoneA)
	h := s.home
	part := s.holds("chunk")
	h.Begin()
	cloudcopy.Within(t, part.Here, "the first part of a song")
	mend := damaged(t, h.Rig, d)
	h.Rig.Look()
	close(part.Go)
	waiting(t, h)
	suspended(t, h.Rig)
	h.Rig.Look()
	waiting(t, h)
	parts := 0
	for _, sent := range s.chunks() {
		parts += len(sent)
	}
	if parts != 1 {
		t.Errorf("while nobody can read the pairings %d parts of songs went out, want the one that was under way", parts)
	}
	h.Asks()
	mend()
	h.Rig.Look()
	goesOn(t, s)
}

// aStartWaits, and drops nothing of the plan and the copy that it finds: the copy goes on
// once the file can be read, with no press and no other Ready.
func aStartWaits(t *testing.T, d damage) {
	s, _, _ := copying(t)
	h := s.home
	h.Stop()
	s.was()
	was, err := h.Kept()
	if err != nil {
		t.Fatal(err)
	}
	mend := damaged(t, h.Rig, d)
	h.Again()
	waiting(t, h)
	h.Rig.Look()
	suspended(t, h.Rig)
	if asked := s.was(); len(asked) > 0 {
		t.Errorf("while nobody can read the pairings the library was asked %q", asked)
	}
	h.Asks()
	if now, err := h.Kept(); err != nil || wire(t, now) != wire(t, was) {
		t.Errorf("the disk has of the copy %s, %v, was %s", wire(t, now), err, wire(t, was))
	}
	mend()
	h.Rig.Look()
	goesOn(t, s)
}

// aSignInWaits with its first question, and is taken all the same.
func aSignInWaits(t *testing.T) {
	t.Parallel()
	r, here := cloudcopy.NewRig(t), emptyHere(t)
	a, _ := r.Pair(phoneA)
	b, _ := r.Pair(phoneB)
	r.By = a
	r.Start()
	r.Rests()
	mend := damaged(t, r, damages[0].does)
	r.SignIn()
	comes(t, "the sign-in's wait for the pairings", func() bool { return r.As(a).Status().Reason == unreadable })
	calm()
	refused(t, "while nobody can read the pairings", r.As(b), here)
	r.Asks()
	mend()
	r.Script.Answer("ask")
	r.Look()
	r.Waits(five)
	r.Asks("upload-grants")
	r.Is(cloudcopy.StateWaiting, "")
}
