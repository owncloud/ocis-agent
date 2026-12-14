package sqlite

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/owncloud/ocis-agent/backend/internal/store"
)

// A folder has no size and an item without a modification time has none:
// both are NULL, never an in-band 0.
func TestContextItemsStoreNullForNoSizeAndNoTime(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var c store.Conversation
	if err := s.InTx(t.Context(), func(tx store.Tx) error {
		if err := tx.PutUser(store.User{ID: "u1", Name: "n", PersonalDriveID: "d"}); err != nil {
			return err
		}
		var err error
		c, err = tx.InsertConversation(store.Conversation{UserID: "u1", Context: []store.ContextItem{
			{Path: "/d", FileID: "f1", Type: store.ItemFolder, Name: "d", ModTime: time.Unix(0, 0)},
			{Path: "/f", FileID: "f2", Type: store.ItemFile, Name: "f", Size: 0},
		}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.w.Query(`SELECT size, mtime FROM conversation_items WHERE conversation_id = ? ORDER BY pos`, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got [][2]sql.NullInt64
	for rows.Next() {
		var size, mtime sql.NullInt64
		if err := rows.Scan(&size, &mtime); err != nil {
			t.Fatal(err)
		}
		got = append(got, [2]sql.NullInt64{size, mtime})
	}
	want := [][2]sql.NullInt64{{{}, {Int64: 0, Valid: true}}, {{Int64: 0, Valid: true}, {}}}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("size, mtime = %+v, want %+v", got, want)
	}
}
