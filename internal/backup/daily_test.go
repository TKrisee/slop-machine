package backup

import (
	"cmp"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

// A backup is made when a folder is chosen, once each day after that, and when
// the operator asks. What fails is tried again each hour, and is in the chat
// only when there has been no complete backup for three days. Another folder ends
// the one that is being made.
func TestOneBackupIsMadeEachDay(t *testing.T) {
	file, folder := filepath.Join(t.TempDir(), "agentchat.sqlite3"), t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		db, err := store.Open(file, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		ctx, stop := context.WithCancel(t.Context())
		d := NewDaily(Source{Store: db}, nil)
		var tries atomic.Int32
		var left atomic.Pointer[[]string]
		var failed atomic.Pointer[error]
		var slow atomic.Bool
		d.save = func(ctx context.Context, _ store.Backup) ([]string, error) {
			tries.Add(1)
			if slow.Load() {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return *cmp.Or(left.Load(), &[]string{}), *cmp.Or(failed.Load(), new(error))
		}
		ended := make(chan struct{})
		go func() { defer close(ended); d.Run(ctx) }()
		after := func(wait time.Duration, want int32) store.Backup {
			t.Helper()
			time.Sleep(wait)
			synctest.Wait()
			settings, err := db.Settings(ctx)
			if tried := tries.Swap(0); err != nil || tried != want || settings.Backup.Running {
				t.Fatalf("%d tries instead of %d, %+v, %v", tried, want, settings.Backup, err)
			}
			return settings.Backup
		}
		said := func(want int) []store.Message {
			t.Helper()
			messages, err := db.FilterMessages(ctx, store.ShopID, "", false, 0, 100)
			if err != nil || len(messages) != want {
				t.Fatalf("said %+v, %v", messages, err)
			}
			return messages
		}

		choose := func(folder string) {
			t.Helper()
			if _, err := db.UpdateSettingsWithCatalog(ctx, store.SettingsPatch{BackupFolder: &folder}, nil); err != nil {
				t.Fatal(err)
			}
			d.Chosen()
		}

		after(48*time.Hour, 0) // no folder yet
		choose(folder)
		if b := after(time.Minute, 1); b.Made == "" || b.Since != b.Made || b.Problem != "" {
			t.Fatalf("after the first one: %+v", b)
		}
		whole := after(3*24*time.Hour, 3)

		missing, away := []string{"/disk: the folder can't be reached"}, errors.New("the network storage is away")
		left.Store(&missing)
		d.Now()
		if b := after(time.Minute, 1); b.Since != whole.Since || b.Made == whole.Made || !strings.Contains(b.Problem, missing[0]) {
			t.Fatalf("after one without a project: %+v", b)
		}
		failed.Store(&away)
		d.Now()
		after(3*time.Hour+time.Minute, 4)
		if b := after(0, 0); b.Since != whole.Since || !strings.Contains(b.Problem, away.Error()) {
			t.Fatalf("after one that failed: %+v", b)
		}
		time.Sleep(48 * time.Hour)
		said(0)
		time.Sleep(48 * time.Hour)
		if text := said(1)[0].Text; !strings.Contains(text, away.Error()) {
			t.Fatal(text)
		}
		tries.Store(0)
		after(24*time.Hour, 24)
		said(1)
		left.Store(nil)
		failed.Store(nil)
		if b := after(time.Hour, 1); b.Problem != "" || b.Since != b.Made {
			t.Fatalf("after it worked again: %+v", b)
		}

		slow.Store(true)
		d.Now()
		time.Sleep(time.Minute)
		choose("")
		if b := after(48*time.Hour, 1); b.Folder != "" || b.Problem != "" {
			t.Fatalf("after it was turned off: %+v", b)
		}
		stop()
		<-ended
	})
}
