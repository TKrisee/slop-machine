package store

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A copy of the database belongs to no computer until it is relocated, and then
// names the folders where they are now, and no folder in what people wrote.
func TestACopiedDatabaseNamesTheFoldersWhereTheyAreNow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir()) // as Git names the projects' folders
	if err != nil {
		t.Fatal(err)
	}
	was, now := filepath.Join(root, "old", "data"), filepath.Join(root, "new", "data")
	shop, core := filepath.Join(root, "old", "shop"), filepath.Join(root, "old", "shop-core")
	if err := os.MkdirAll(was, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := Open(filepath.Join(was, "agentchat.sqlite3"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	message, err := db.Send(ctx, SendInput{ClientID: "one", ChannelID: ShopID, Text: "Look at " + shop + " please"})
	if err != nil {
		t.Fatal(err)
	}
	state := func() string {
		data, _ := json.Marshal(map[string]any{"Folder": shop, "On": map[string]string{filepath.Join(core, ".git"): "x"}, "Number": 12345678901234567,
			"Request": shop + "/a.go looks wrong [attached: " + filepath.Join(was, "context", "a.txt") + "]", "Tree": filepath.Join(was, "worktrees", "w1")})
		return string(data)
	}()
	project, _, err := db.CreateProject(ctx, message.ID, ProjectInput{Name: "Shop", Folder: shop, CommonDir: filepath.Join(shop, ".git")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveProjectState(ctx, project.ID, nil, []byte(state), nil); err != nil {
		t.Fatal(err)
	}
	other, err := db.Send(ctx, SendInput{ClientID: "two", ChannelID: ShopID, Text: "Another one"})
	if err != nil {
		t.Fatal(err)
	}
	placed := filepath.Join(root, "projects")
	there := filepath.Join(placed, "shop") // where the first one goes
	second, _, err := db.CreateProject(ctx, other.ID, ProjectInput{Name: "Other", Folder: there, CommonDir: filepath.Join(there, ".git")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, "UPDATE operator_settings SET data=json_set(CAST(data AS TEXT),'$.computers',json('[{\"id\":\"another\"}]'))"); err != nil {
		t.Fatal(err)
	}

	backups := filepath.Join(root, "backups")
	if err := errors.Join(os.Mkdir(backups, 0o700), os.MkdirAll(filepath.Join(shop, "Finished"), 0o700)); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{filepath.Join(shop, "Finished"), was, filepath.Join(root, "nowhere"), "backups"} {
		if _, err := db.UpdateSettingsWithCatalog(ctx, SettingsPatch{BackupFolder: &folder}, nil); !errors.Is(err, ErrBackupFolder) {
			t.Errorf("backups could be in %s: %v", folder, err)
		}
	}
	chosen, err := db.UpdateSettingsWithCatalog(ctx, SettingsPatch{BackupFolder: &backups}, nil)
	if err != nil || chosen.Backup.Folder != backups || chosen.Backup.ID == "" {
		t.Fatalf("%+v, %v", chosen.Backup, err)
	}

	file := filepath.Join(root, "copy.sqlite3")
	if err := db.CopyTo(ctx, file); err != nil {
		t.Fatal(err)
	}
	if err := Relocate(ctx, file, was, now, placed, map[string]string{was: now, shop: there, there: there + " 2", core: filepath.Join(placed, "core")}); err != nil {
		t.Fatal(err)
	}
	moved, err := Open(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer moved.Close()
	settings, err := moved.Settings(ctx)
	if made, timeErr := time.Parse(time.RFC3339, settings.FromBackup); err != nil || timeErr != nil || time.Since(made) > time.Minute {
		t.Errorf("it isn't marked as a backup of now: %q, %v, %v", settings.FromBackup, err, timeErr)
	}
	if settings.Backup != (Backup{}) {
		t.Errorf("the copy would go on with the backups: %+v", settings.Backup)
	}
	if len(settings.Computers) != 0 || settings.ProjectsDir != placed {
		t.Errorf("the settings are still those of the other computer: %+v, %s", settings.Computers, settings.ProjectsDir)
	}
	states, err := moved.ProjectStates(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Folder, Request, Tree string
		On                    map[string]string
		Number                json.Number
	}
	if err := json.Unmarshal(states[project.ID], &got); err != nil {
		t.Fatal(err)
	}
	if got.Folder != filepath.Join(placed, "shop") || got.On[filepath.Join(placed, "core", ".git")] != "x" || got.Tree != filepath.Join(now, "worktrees", "w1") || got.Number != "12345678901234567" {
		t.Errorf("the folders are still the old ones: %+v", got)
	}
	if got.Request != there+"/a.go looks wrong [attached: "+filepath.Join(now, "context", "a.txt")+"]" {
		t.Errorf("the request says %q", got.Request)
	}
	if folders, err := moved.ProjectFolders(ctx, second.ID); err != nil || len(folders) != 1 || folders[0].Path != there+" 2" {
		t.Errorf("the other project is in %+v, %v", folders, err)
	}
	if again, err := moved.Message(ctx, message.ID); err != nil || !strings.Contains(again.Text, shop) {
		t.Errorf("what the customer wrote changed: %q, %v", again.Text, err)
	}
}
