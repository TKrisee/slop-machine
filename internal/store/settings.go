package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// AbsoluteFolder reads a folder the operator typed: an absolute path or one
// under ~/, never the filesystem root.
func AbsoluteFolder(path string) (string, error) {
	path = strings.TrimSpace(path)
	if rest, ok := strings.CutPrefix(path, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, rest)
	}
	if !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n") || filepath.Dir(path) == filepath.Clean(path) {
		return "", ErrInvalid
	}
	return filepath.Clean(path), nil
}

// ProfileNames are the cost profiles, cheapest first.
var ProfileNames = []string{"budget", "balanced", "all_in"}

func validProfileName(name string) bool {
	return slices.Contains(ProfileNames, name)
}

// ErrWorkerLimits is a change after which the projects' own worker limits would
// add up to more than the limit for all of them.
var ErrWorkerLimits = fmt.Errorf("%w: the projects' own worker limits add up to more than the limit for all", ErrInvalid)

type SettingsPatch struct {
	AllowPush            *bool                      `json:"allowPush"`
	Chatter              *string                    `json:"chatter"`
	Port                 *int                       `json:"port"`
	FreeFloorGB          json.RawMessage            `json:"freeFloorGB"` // null means automatic
	Profile              *string                    `json:"profile"`
	Profiles             map[string]json.RawMessage `json:"profiles"` // costprofile.Merge
	ProjectsDir          *string                    `json:"projectsDir"`
	SwitchWorkersOnLimit *bool                      `json:"switchWorkersOnLimit"`
	ReservePct           map[string]int             `json:"reservePct"`
	WorkerLimit          *int                       `json:"workerLimit"`
	ProjectWorkers       map[string]int             `json:"projectWorkers"` // 0 takes a project's own limit away
	Role                 *string                    `json:"role"`
	WorkAccess           *Access                    `json:"workAccess"`
	ProjectComputers     map[string]string          `json:"projectComputers"` // "" lets the app choose
	ConnectedProjects    *[][2]string               `json:"connectedProjects"`
	Notifications        *string                    `json:"notifications"`
	StartOnLogin         *bool                      `json:"startOnLogin"`
	KeepAwake            *bool                      `json:"keepAwake"`
	DebugLogs            *bool                      `json:"debugLogs"`
	CheckUpdates         *bool                      `json:"checkUpdates"`
	BackupFolder         *string                    `json:"backupFolder"` // "" ends the daily backups
	Limits               *Limits                    `json:"-"`            // with the computers, so that they count at once
	GoOn                 bool                       `json:"goOn"`         // here, and not where the backup was made
}

func readSettings(ctx context.Context, q querier) (Settings, error) {
	settings := defaultSettings()
	err := q.QueryRowContext(ctx, "SELECT data FROM operator_settings").Scan(asJSON{&settings})
	if errors.Is(err, sql.ErrNoRows) {
		return settings, nil
	}
	return settings, err
}

func setPreference[T any](dst *T, src *T) {
	if src != nil {
		*dst = *src
	}
}

// UpdateSettingsWithCatalog applies a settings change. costs applies its
// changes to the cost profiles against the provider catalog
// (costprofile.Merge); a change without any may pass nil.
func (s *Store) UpdateSettingsWithCatalog(ctx context.Context, patch SettingsPatch, costs func(*Settings) error) (Settings, error) {
	if patch.BackupFolder != nil {
		folder, err := s.backupFolder(ctx, strings.TrimSpace(*patch.BackupFolder))
		if err != nil {
			return Settings{}, err
		}
		patch.BackupFolder = &folder
	}
	settings, err := writeValue(ctx, s, func(tx *sql.Tx) (Settings, error) {
		settings, err := readSettings(ctx, tx)
		if err != nil {
			return Settings{}, err
		}
		setPreference(&settings.Profile, patch.Profile)
		if len(patch.Profiles) != 0 {
			if err := costs(&settings); err != nil {
				return Settings{}, err
			}
		}
		setPreference(&settings.Chatter, patch.Chatter)
		setPreference(&settings.Port, patch.Port)
		if len(patch.FreeFloorGB) != 0 {
			var floor *int
			if err := json.Unmarshal(patch.FreeFloorGB, &floor); err != nil || (floor != nil && *floor != 10 && *floor != 20 && *floor != 50) {
				return Settings{}, ErrInvalid
			}
			settings.FreeFloorGB = floor
		}
		setPreference(&settings.SwitchWorkersOnLimit, patch.SwitchWorkersOnLimit)
		for provider, reserve := range patch.ReservePct {
			if reserve < 0 || reserve > 100 {
				return Settings{}, ErrInvalid
			}
			settings.ReservePct[provider] = reserve
		}
		setPreference(&settings.WorkerLimit, patch.WorkerLimit)
		if err := setProjectWorkers(ctx, tx, &settings, patch.ProjectWorkers); err != nil {
			return Settings{}, err
		}
		if patch.Role != nil {
			if err := setRole(ctx, tx, &settings, *patch.Role); err != nil {
				return Settings{}, err
			}
		}
		setPreference(&settings.WorkAccess, patch.WorkAccess)
		setPreference(&settings.Limits, patch.Limits)
		if err := setProjectComputers(ctx, tx, &settings, patch.ProjectComputers); err != nil {
			return Settings{}, err
		}
		if patch.ConnectedProjects != nil {
			if err := setConnected(ctx, tx, &settings, *patch.ConnectedProjects); err != nil {
				return Settings{}, err
			}
		}
		if patch.ProjectsDir != nil {
			path, err := AbsoluteFolder(*patch.ProjectsDir)
			if err != nil {
				return Settings{}, ErrInvalid
			}
			settings.ProjectsDir = path
		}
		setPreference(&settings.Notifications, patch.Notifications)
		setPreference(&settings.StartOnLogin, patch.StartOnLogin)
		setPreference(&settings.KeepAwake, patch.KeepAwake)
		setPreference(&settings.DebugLogs, patch.DebugLogs)
		pushChanged := patch.AllowPush != nil && settings.AllowPush != *patch.AllowPush
		setPreference(&settings.AllowPush, patch.AllowPush)
		setPreference(&settings.CheckUpdates, patch.CheckUpdates)
		if patch.GoOn {
			settings.FromBackup = ""
		}
		if folder := patch.BackupFolder; folder != nil {
			if *folder != settings.Backup.Folder {
				settings.Backup = Backup{ID: cmp.Or(settings.Backup.ID, rand.Text()), Folder: *folder, Since: time.Now().UTC().Format(time.RFC3339)}
			}
			settings.Backup.New = true
		}
		if !validProfileName(settings.Profile) || settings.WorkerLimit < 1 || settings.WorkerLimit > 64 ||
			settings.Port < 1024 || settings.Port > 65535 || settings.Limits.Cores < 0 || settings.Limits.MemoryGB < 0 || settings.Limits.MemoryGB > 1<<20 || !slices.Contains([]string{"chatty", "brief"}, settings.Chatter) ||
			(settings.Notifications != "mentions_deliveries" && settings.Notifications != "off") {
			return Settings{}, ErrInvalid
		}
		if err := writeSettings(ctx, tx, settings); err != nil {
			return Settings{}, err
		}
		if err := addEvent(ctx, tx, ShopID, "settings.updated", settings); err != nil {
			return Settings{}, err
		}
		if pushChanged {
			if err := publishInheritedPushPreferences(ctx, tx); err != nil {
				return Settings{}, err
			}
		}
		return settings, nil
	})
	if err == nil && (patch.WorkerLimit != nil || len(patch.ProjectWorkers) != 0 || len(patch.ProjectComputers) != 0 || patch.ConnectedProjects != nil) {
		s.wakeForAccess()
	}
	return settings, err
}

func writeSettings(ctx context.Context, tx *sql.Tx, settings Settings) error {
	_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO operator_settings(id,data) VALUES(1,?)", asJSON{settings})
	return err
}

// setProjectWorkers changes the projects' own worker limits. Together they are
// never more than the limit for all projects.
func setProjectWorkers(ctx context.Context, tx *sql.Tx, settings *Settings, change map[string]int) error {
	for id, own := range change {
		if _, _, err := lookupProjectChannel(ctx, tx, id); err != nil {
			return err
		}
		if settings.ProjectWorkers[id] = own; own == 0 {
			delete(settings.ProjectWorkers, id)
		}
	}
	all := 0
	for _, own := range settings.ProjectWorkers {
		if own < 0 {
			return ErrInvalid
		}
		all += own
	}
	if all > settings.WorkerLimit {
		return ErrWorkerLimits
	}
	return nil
}

// ProjectAccessChanges wakes the scheduler after a manual settings change or a
// sign-in.
// The durable settings are authoritative, so one pending wake is sufficient.
func (s *Store) ProjectAccessChanges() <-chan struct{} { return s.projectAccessChanges }

func (s *Store) UpdateProjectSettings(ctx context.Context, projectID string, profile *string, mcp map[string]MCPRoles, access *Access, push *string) (Project, error) {
	if profile == nil && mcp == nil && access == nil && push == nil {
		return Project{}, ErrInvalid
	}
	if push != nil && !validPushPolicy(*push) {
		return Project{}, ErrInvalid
	}
	if profile != nil && *profile != "" && !validProfileName(*profile) {
		return Project{}, ErrInvalid
	}

	accessChanged := mcp != nil || access != nil || push != nil
	project, err := writeValue(ctx, s, func(tx *sql.Tx) (Project, error) {
		before, _, err := lookupProjectChannel(ctx, tx, projectID)
		if err != nil {
			return Project{}, err
		}
		var outside, home any // nil keeps them
		if access != nil {
			outside, home = access.columns()
		}
		if _, err := tx.ExecContext(ctx, `
UPDATE projects SET cost_profile=coalesce(?,cost_profile), use_home_folder=coalesce(?,use_home_folder),
 checks_outside_sandbox=coalesce(?,checks_outside_sandbox), push=coalesce(?,push) WHERE id=?`,
			profile, home, outside, push, projectID); err != nil {
			return Project{}, err
		}
		if mcp != nil {
			if err := writeProjectMCP(ctx, tx, projectID, mcp); err != nil {
				return Project{}, err
			}
		}
		project, channel, err := publishProject(ctx, tx, projectID)
		if err != nil {
			return Project{}, err
		}
		if accessChanged {
			if err := closeEnabledGrants(ctx, tx, channel.ID, project); err != nil {
				return Project{}, err
			}
			if err := announceMCP(ctx, tx, project, channel.ID, before.MCPServers); err != nil {
				return Project{}, err
			}
		}
		return project, nil
	})
	if err != nil {
		return Project{}, err
	}
	if accessChanged {
		s.wakeForAccess()
	}
	return project, nil
}

func (s *Store) wakeForAccess() {
	select {
	case s.projectAccessChanges <- struct{}{}:
	default:
	}
}

func (s *Store) Settings(ctx context.Context) (Settings, error) {
	return readSettings(ctx, s.db)
}

func defaultProjectsDirectory() string {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	return filepath.Join(home, "Slop Machine Projects")
}

func (s *Store) ProjectProfile(ctx context.Context, projectID string) (string, error) {
	settings, err := s.Settings(ctx)
	if err != nil || projectID == "" {
		return settings.Profile, err
	}
	project, _, err := lookupProjectChannel(ctx, s.db, projectID)
	if err != nil {
		return "", err
	}
	if project.Profile != "" {
		return project.Profile, nil
	}
	return settings.Profile, nil
}
