package storetest

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

func init() {
	register("ConversationContext", runConversationContext)
}

func ctxItem(p, id, typ string, size int64, mod time.Time) store.ContextItem {
	name := p
	for i := len(p) - 1; i >= 0; i-- {
		if p[i] == '/' {
			name = p[i+1:]
			break
		}
	}
	return store.ContextItem{Path: p, FileID: id, Type: typ, Name: name, Size: size, ModTime: mod}
}

func addConvCtx(t *testing.T, st store.Store, user string, items ...store.ContextItem) store.Conversation {
	t.Helper()
	var c store.Conversation
	mustTx(t, st, func(tx store.Tx) error {
		var err error
		c, err = tx.InsertConversation(store.Conversation{UserID: user, Context: items})
		return err
	})
	return c
}

func sameItems(a, b []store.ContextItem) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.Path != y.Path || x.FileID != y.FileID || x.Type != y.Type || x.Name != y.Name || x.Size != y.Size || !x.ModTime.Equal(y.ModTime) {
			return false
		}
	}
	return true
}

func runConversationContext(t *testing.T, f Factory) {
	mod := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	t.Run("the context is stored in order and returned by insert, get and list", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		items := []store.ContextItem{
			ctxItem("/Downloads", "sp!dl", store.ItemFolder, 0, mod),
			ctxItem("/Docs/a b.md", "sp!ab", store.ItemFile, 1234, mod.Add(time.Hour)),
			ctxItem("/Docs/ünï.txt", "sp!un", store.ItemFile, 1, mod),
		}
		c := addConvCtx(t, st, "u1", items...)
		if !sameItems(c.Context, items) {
			t.Fatalf("inserted context = %+v", c.Context)
		}
		plain := addConv(t, st, "u1", "plain")
		if err := viewErr(st, func(tx store.Tx) error {
			got, err := tx.GetConversation("u1", c.ID)
			if err != nil {
				return err
			}
			if !sameItems(got.Context, items) {
				return fmt.Errorf("get context = %+v", got.Context)
			}
			if s := got.Selection(); s.Files != 2 || s.Folders != 1 {
				return fmt.Errorf("selection = %+v", s)
			}
			p, err := tx.GetConversation("u1", plain.ID)
			if err != nil || len(p.Context) != 0 {
				return fmt.Errorf("plain = %+v %v", p, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		for _, l := range listConvs(t, st, "u1", store.ConversationFilter{}) {
			switch l.ID {
			case c.ID:
				if !sameItems(l.Context, items) {
					t.Errorf("listed context = %+v", l.Context)
				}
			case plain.ID:
				if len(l.Context) != 0 {
					t.Errorf("plain listed with context %+v", l.Context)
				}
			}
		}
		// a rename leaves the context alone
		mustTx(t, st, func(tx store.Tx) error { return tx.RenameConversation("u1", c.ID, "renamed") })
		if err := viewErr(st, func(tx store.Tx) error {
			got, err := tx.GetConversation("u1", c.ID)
			if err == nil && !sameItems(got.Context, items) {
				err = fmt.Errorf("context after rename = %+v", got.Context)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("the head is the conversation without its context, scoped to the user", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		mustUser(t, st, "u2")
		c := addConvCtx(t, st, "u1", ctxItem("/x", "f1", store.ItemFolder, 0, mod))
		if err := viewErr(st, func(tx store.Tx) error {
			h, err := tx.GetConversationHead("u1", c.ID)
			if err != nil {
				return err
			}
			if h.ID != c.ID || h.UserID != "u1" || h.Title != c.Title || !h.CreatedAt.Equal(c.CreatedAt) || !h.UpdatedAt.Equal(c.UpdatedAt) || h.Context != nil {
				return fmt.Errorf("head = %+v", h)
			}
			if _, err := tx.GetConversationHead("u2", c.ID); !errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("foreign head: %v", err)
			}
			if _, err := tx.GetConversationHead("u1", "nope"); !errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("unknown head: %v", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("no modification time stays none and the epoch stays the epoch", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		epoch := time.Unix(0, 0).UTC()
		c := addConvCtx(t, st, "u1", ctxItem("/none", "f1", store.ItemFile, 1, time.Time{}), ctxItem("/epoch", "f2", store.ItemFile, 1, epoch))
		if err := viewErr(st, func(tx store.Tx) error {
			got, err := tx.GetConversation("u1", c.ID)
			if err != nil {
				return err
			}
			if !got.Context[0].ModTime.IsZero() || got.Context[1].ModTime.IsZero() || !got.Context[1].ModTime.Equal(epoch) {
				return fmt.Errorf("times = %v, %v", got.Context[0].ModTime, got.Context[1].ModTime)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("an invalid context is refused and stores nothing", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		var many []store.ContextItem
		for i := range store.MaxContextItems + 1 {
			many = append(many, ctxItem(fmt.Sprintf("/f%d", i), fmt.Sprintf("id%d", i), store.ItemFile, 0, mod))
		}
		for name, items := range map[string][]store.ContextItem{
			"too many":    many,
			"root":        {{Path: "/", FileID: "r", Type: store.ItemFolder}},
			"bad type":    {ctxItem("/a", "a", "link", 0, mod)},
			"no file id":  {ctxItem("/a", "", store.ItemFile, 0, mod)},
			"twice":       {ctxItem("/a", "a", store.ItemFile, 0, mod), ctxItem("/b", "a", store.ItemFile, 0, mod)},
			"folder size": {ctxItem("/a", "a", store.ItemFolder, 5, mod)},
		} {
			err := txErr(st, func(tx store.Tx) error {
				_, err := tx.InsertConversation(store.Conversation{UserID: "u1", Context: items})
				return err
			})
			if !errors.Is(err, store.ErrInvalid) {
				t.Errorf("%s: %v, want ErrInvalid", name, err)
			}
		}
		if err := viewErr(st, func(tx store.Tx) error {
			n, err := tx.CountConversations("u1")
			if err == nil && n != 0 {
				err = fmt.Errorf("count = %d", n)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		// exactly the maximum is fine
		addConvCtx(t, st, "u1", many[:store.MaxContextItems]...)
	})

	t.Run("list by file id: only the user's conversations holding it, keyset paged", func(t *testing.T) {
		st, clk := open(t, f)
		mustUser(t, st, "u1")
		mustUser(t, st, "u2")
		a := addConvCtx(t, st, "u1", ctxItem("/x", "f1", store.ItemFolder, 0, mod), ctxItem("/y", "f2", store.ItemFile, 0, mod))
		clk.Advance(time.Second)
		addConvCtx(t, st, "u1", ctxItem("/z", "f3", store.ItemFile, 0, mod))
		clk.Advance(time.Second)
		b := addConvCtx(t, st, "u1", ctxItem("/x", "f1", store.ItemFolder, 0, mod))
		clk.Advance(time.Second)
		addConv(t, st, "u1", "plain")
		other := addConvCtx(t, st, "u2", ctxItem("/x", "f1", store.ItemFolder, 0, mod))
		got := convIDs(listConvs(t, st, "u1", store.ConversationFilter{FileID: "f1"}))
		if !equal(got, []string{b.ID, a.ID}) {
			t.Fatalf("f1 = %v, want %v", got, []string{b.ID, a.ID})
		}
		first := listConvs(t, st, "u1", store.ConversationFilter{FileID: "f1", Limit: 1})
		if len(first) != 1 || first[0].ID != b.ID || !sameItems(first[0].Context, b.Context) {
			t.Fatalf("first page = %+v", first)
		}
		next := convIDs(listConvs(t, st, "u1", store.ConversationFilter{FileID: "f1", Limit: 1, Before: &store.PageKey{At: b.UpdatedAt, ID: b.ID}}))
		if !equal(next, []string{a.ID}) {
			t.Fatalf("second page = %v", next)
		}
		if got := listConvs(t, st, "u1", store.ConversationFilter{FileID: "f1", Before: &store.PageKey{At: a.UpdatedAt, ID: a.ID}}); len(got) != 0 {
			t.Fatalf("third page = %v", convIDs(got))
		}
		if got := convIDs(listConvs(t, st, "u1", store.ConversationFilter{FileID: "f2"})); !equal(got, []string{a.ID}) {
			t.Fatalf("f2 = %v", got)
		}
		if got := convIDs(listConvs(t, st, "u2", store.ConversationFilter{FileID: "f1"})); !equal(got, []string{other.ID}) {
			t.Fatalf("u2 f1 = %v", got)
		}
		if got := listConvs(t, st, "u2", store.ConversationFilter{FileID: "f2"}); len(got) != 0 {
			t.Fatalf("u2 sees another user's file id: %v", convIDs(got))
		}
		if got := listConvs(t, st, "u1", store.ConversationFilter{FileID: "nope"}); len(got) != 0 {
			t.Fatalf("unknown id = %v", convIDs(got))
		}
		if err := viewErr(st, func(tx store.Tx) error {
			_, err := tx.ListConversations("u1", store.ConversationFilter{FileID: "a b"})
			return err
		}); !errors.Is(err, store.ErrInvalid) {
			t.Fatalf("malformed file id: %v", err)
		}
	})

	t.Run("deleting a conversation or its user removes its context", func(t *testing.T) {
		st, _ := open(t, f)
		mustUser(t, st, "u1")
		mustUser(t, st, "u2")
		c := addConvCtx(t, st, "u1", ctxItem("/x", "f1", store.ItemFolder, 0, mod))
		mustTx(t, st, func(tx store.Tx) error { _, err := tx.DeleteConversation("u1", c.ID); return err })
		if got := listConvs(t, st, "u1", store.ConversationFilter{FileID: "f1"}); len(got) != 0 {
			t.Fatalf("after delete = %v", convIDs(got))
		}
		addConvCtx(t, st, "u2", ctxItem("/x", "f1", store.ItemFolder, 0, mod))
		mustTx(t, st, func(tx store.Tx) error { return tx.DeleteUser("u2") })
		mustUser(t, st, "u2")
		if got := listConvs(t, st, "u2", store.ConversationFilter{FileID: "f1"}); len(got) != 0 {
			t.Fatalf("after user delete = %v", convIDs(got))
		}
	})
}
