package project

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/store"
)

func TestOperatorImageStorageFailureKeepsRequestAndCleansWorkspace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "failed.sqlite3")
	db, err := store.Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	e := newEngine(Config{Config: bench.Config{Skills: noSkills(t), Store: db}})
	r := setImageTestRunner(t, e, false, false)
	msg, err := db.Send(ctx, store.SendInput{ClientID: "generate", ChannelID: store.ShopID, Text: "Draw a red tile."})
	if err != nil {
		t.Fatal(err)
	}
	control, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	if _, err := control.Exec(`CREATE TRIGGER reject_attachment BEFORE INSERT ON attachments
BEGIN SELECT RAISE(ABORT,'synthetic storage failure'); END`); err != nil {
		t.Fatal(err)
	}
	if err := e.operatorImage(ctx, msg, imageRequest{Prompt: msg.Text}); err == nil {
		t.Fatal("storage failure was silently treated as success")
	}
	if _, err := os.Stat(r.generatedRoot); !os.IsNotExist(err) {
		t.Fatalf("the image workspace was left behind: %v", err)
	}
	if pending, err := db.PendingProjectInputs(ctx); err != nil || len(pending) != 1 {
		t.Fatalf("failed delivery was consumed: %v %v", pending, err)
	}
}
