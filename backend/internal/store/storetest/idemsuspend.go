package storetest

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

func init() { register("IdempotencySuspend", runIdempotencySuspend) }

func runIdempotencySuspend(t *testing.T, f Factory) {
	suspend := func(st store.Store, user, key, result string) error {
		return st.InTx(bg(), func(tx store.Tx) error { return tx.SuspendIdempotent(user, key, json.RawMessage(result)) })
	}
	resume := func(st store.Store, user, key string) error {
		return st.InTx(bg(), func(tx store.Tx) error { return tx.ResumeIdempotent(user, key) })
	}
	t.Run("a started record is suspended with its partial result and resumed", func(t *testing.T) {
		st, clk := open(t, f)
		mustUser(t, st, "u1")
		if _, err := beginKey(st, "u1", "k1"); err != nil {
			t.Fatal(err)
		}
		if err := suspend(st, "u1", "k1", `{"items":[1]}`); err != nil {
			t.Fatal(err)
		}
		existing, err := beginKey(st, "u1", "k1")
		if err != nil || existing == nil || existing.State != store.IdemStarted || !existing.Suspended || string(existing.Result) != `{"items":[1]}` {
			t.Fatalf("suspended = %+v %v", existing, err)
		}
		clk.Advance(time.Hour)
		if err := resume(st, "u1", "k1"); err != nil {
			t.Fatal(err)
		}
		r := getKey(t, st, "u1", "k1")
		// the resumed attempt starts now; the partial result stays
		if r.Suspended || r.State != store.IdemStarted || !r.StartedAt.Equal(clk.Now()) || string(r.Result) != `{"items":[1]}` {
			t.Fatalf("resumed = %+v", r)
		}
		if err := resume(st, "u1", "k1"); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("resuming a record that is not suspended: %v", err)
		}
		if err := finishKey(st, "u1", "k1", store.IdemDone, `{"items":[2]}`); err != nil {
			t.Fatal(err)
		}
		if err := suspend(st, "u1", "k1", `{}`); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("suspending a finished record: %v", err)
		}
	})
	t.Run("a started record keeps a partial result without being suspended", func(t *testing.T) {
		st, clk := open(t, f)
		mustUser(t, st, "u1")
		if _, err := beginKey(st, "u1", "k1"); err != nil {
			t.Fatal(err)
		}
		started := getKey(t, st, "u1", "k1").StartedAt
		clk.Advance(time.Minute)
		note := func(key, result string) error {
			return st.InTx(bg(), func(tx store.Tx) error { return tx.NoteIdempotent("u1", key, json.RawMessage(result)) })
		}
		if err := note("k1", `{"items":[2]}`); err != nil {
			t.Fatal(err)
		}
		r := getKey(t, st, "u1", "k1")
		if r.Suspended || r.State != store.IdemStarted || !r.StartedAt.Equal(started) || string(r.Result) != `{"items":[2]}` {
			t.Fatalf("noted = %+v", r)
		}
		if err := note("k1", `{`); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("malformed = %v", err)
		}
		if err := note("nope", `{}`); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("missing = %v", err)
		}
		// another user's record is not found
		mustUser(t, st, "u2")
		if err := st.InTx(bg(), func(tx store.Tx) error { return tx.NoteIdempotent("u2", "k1", json.RawMessage(`{}`)) }); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("other user = %v", err)
		}
		// a hold and a suspension mark stay as they are
		until := clk.Now().Add(time.Minute)
		if err := st.InTx(bg(), func(tx store.Tx) error { return tx.DeferIdempotent("u1", "k1", until) }); err != nil {
			t.Fatal(err)
		}
		if err := note("k1", `{"items":[3]}`); err != nil {
			t.Fatal(err)
		}
		if r := getKey(t, st, "u1", "k1"); !r.SettleUntil.Equal(until) || r.Suspended || string(r.Result) != `{"items":[3]}` {
			t.Fatalf("noted with a hold = %+v", r)
		}
		if err := suspend(st, "u1", "k1", `{"items":[4]}`); err != nil {
			t.Fatal(err)
		}
		if err := note("k1", `{"items":[5]}`); err != nil {
			t.Fatal(err)
		}
		if r := getKey(t, st, "u1", "k1"); !r.Suspended || string(r.Result) != `{"items":[5]}` {
			t.Fatalf("noted while suspended = %+v", r)
		}
		if err := finishKey(st, "u1", "k1", store.IdemDone, ""); err != nil {
			t.Fatal(err)
		}
		if err := note("k1", `{}`); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("finished = %v", err)
		}
	})

	t.Run("finishing a suspended record clears the mark", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		if _, err := beginKey(st, "u1", "k1"); err != nil {
			t.Fatal(err)
		}
		if err := suspend(st, "u1", "k1", `{"items":[1]}`); err != nil {
			t.Fatal(err)
		}
		if err := finishKey(st, "u1", "k1", store.IdemDone, `{"outcome":"done"}`); err != nil {
			t.Fatal(err)
		}
		if r := getKey(t, st, "u1", "k1"); r.Suspended || r.State != store.IdemDone {
			t.Fatalf("finished = %+v", r)
		}
	})
	t.Run("a started record can be held back until a time", func(t *testing.T) {
		st, clk := open(t, f)
		mustUser(t, st, "u1")
		deferKey := func(until time.Time) error {
			return st.InTx(bg(), func(tx store.Tx) error { return tx.DeferIdempotent("u1", "k1", until) })
		}
		if err := deferKey(clk.Now()); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("unknown record: %v", err)
		}
		if _, err := beginKey(st, "u1", "k1"); err != nil {
			t.Fatal(err)
		}
		if r := getKey(t, st, "u1", "k1"); !r.SettleUntil.IsZero() {
			t.Fatalf("a new record is held back: %+v", r)
		}
		until := clk.Now().Add(time.Minute)
		if err := deferKey(until); err != nil {
			t.Fatal(err)
		}
		if r := getKey(t, st, "u1", "k1"); !r.SettleUntil.Equal(until) {
			t.Fatalf("held back = %+v", r)
		}
		// a suspension and its resume start a new attempt: the hold ends
		if err := suspend(st, "u1", "k1", `{}`); err != nil {
			t.Fatal(err)
		}
		if err := resume(st, "u1", "k1"); err != nil {
			t.Fatal(err)
		}
		if r := getKey(t, st, "u1", "k1"); !r.SettleUntil.IsZero() {
			t.Fatalf("resumed = %+v", r)
		}
		if err := deferKey(until); err != nil {
			t.Fatal(err)
		}
		if err := deferKey(time.Time{}); err != nil {
			t.Fatal(err)
		}
		if r := getKey(t, st, "u1", "k1"); !r.SettleUntil.IsZero() {
			t.Fatalf("cleared = %+v", r)
		}
		if err := finishKey(st, "u1", "k1", store.IdemFailed, ""); err != nil {
			t.Fatal(err)
		}
		if err := deferKey(until); !errors.Is(err, store.ErrConflict) {
			t.Fatalf("a finished record: %v", err)
		}
	})
	t.Run("suspend checks its input and the record", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		mustUser(t, st, "u2")
		if _, err := beginKey(st, "u1", "k1"); err != nil {
			t.Fatal(err)
		}
		if err := suspend(st, "u1", "k1", `{`); !errors.Is(err, store.ErrInvalid) {
			t.Errorf("malformed result: %v", err)
		}
		if err := suspend(st, "u2", "k1", `{}`); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("another user's record: %v", err)
		}
		if err := resume(st, "u1", "nope"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("unknown record: %v", err)
		}
		if r := getKey(t, st, "u1", "k1"); r.Suspended {
			t.Fatal("a refused suspend changed the record")
		}
	})
}
