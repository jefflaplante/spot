package spot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
)

// Where spot keeps its files. There is one home, whoever starts spot (a
// shell, a Conduit gateway, a systemd unit), so the command line and the
// plugin share one sign-in, one history and one set of limits:
//
//	~/.config/spot/token.json     the Spotify sign-in (0600, directory 0700)
//	~/.config/spot/config.json    the agent's limits
//	~/.local/share/spot/spot.db   history, drafts and the plugin's state
//
// XDG_CONFIG_HOME and XDG_DATA_HOME move the two directories. Each file
// can be put somewhere else with SPOTIFY_TOKEN_PATH, SPOT_CONFIG or
// SPOT_DB_PATH.
//
// Older versions kept the files in the plugin data directory a gateway
// gave spot (CONDUIT_PLUGIN_DATA) or in the working directory. The first
// run that finds nothing at the new place copies them over; the old files
// are left where they are.
//
// A household member's own spot (house.go) keeps all three in the private
// directory of its instance and looks nowhere else.

// File says where one of spot's files is and why it is there.
type File struct {
	Path string `json:"path"`
	// Source is "env" (set by an environment variable), "migrated" (copied
	// from an older place) or "default".
	Source string `json:"source"`
	// Env is the variable that set the path, for source "env".
	Env string `json:"env,omitempty"`
	// From is where the file was copied from, for source "migrated".
	From string `json:"from,omitempty"`
}

// Files are the three files spot keeps.
type Files struct {
	Token  File `json:"token"`
	Config File `json:"config"`
	DB     File `json:"db"`
}

const (
	tokenFile  = "token.json"
	configFile = "config.json"
	dbFile     = "spot.db"
	// migratedFile records, in the config directory, what was copied
	// from where.
	migratedFile = "migrated.json"

	// The names older versions used.
	oldTokenFile     = ".spotify-cache"
	oldCLIConfigFile = "spot.json"
)

var (
	homeOnce  sync.Once
	homeFiles Files
)

func xdgDir(env string, fallback ...string) string {
	if d := os.Getenv(env); filepath.IsAbs(d) {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "."
	}
	return filepath.Join(append([]string{home}, fallback...)...)
}

// ConfigDir is the directory of the token and the config file.
func ConfigDir() string {
	if isMember() {
		return memberDir()
	}
	return filepath.Join(xdgDir("XDG_CONFIG_HOME", ".config"), "spot")
}

// DataDir is the directory of spot.db.
func DataDir() string {
	if isMember() {
		return memberDir()
	}
	return filepath.Join(xdgDir("XDG_DATA_HOME", ".local", "share"), "spot")
}

// memberDir is where a household member's own spot keeps everything: the
// private directory the gateway made for that member's instance, and
// nowhere else. Without one it names a place that cannot exist, so that a
// member's spot can never fall back on the owner's sign-in or history.
func memberDir() string {
	if d := os.Getenv(protocol.EnvDataDir); filepath.IsAbs(d) {
		return d
	}
	return filepath.Join(os.DevNull, "spot")
}

// Paths resolves where the three files are, copying files of an older
// version to the new place the first time nothing is there.
func Paths() Files {
	homeOnce.Do(func() { homeFiles = resolveFiles(os.Stderr, false) })
	return homeFiles
}

// PeekPaths says where the three files are without copying anything: a
// file that the next run would copy from an older place has source
// "pending" and From set.
func PeekPaths() Files { return resolveFiles(io.Discard, true) }

func tokenPath() string  { return Paths().Token.Path }
func configPath() string { return Paths().Config.Path }

// oldPlaces lists where an older version may have left a file, the most
// likely place first: the plugin data directory, then the working
// directory when it holds a token.
func oldPlaces() (token, config, db []string) {
	if d := os.Getenv("CONDUIT_PLUGIN_DATA"); d != "" {
		token = append(token, filepath.Join(d, oldTokenFile))
		config = append(config, filepath.Join(d, configFile))
		db = append(db, filepath.Join(d, dbFile))
	}
	if st, err := os.Stat(oldTokenFile); err == nil && st.Mode().IsRegular() {
		// spot.db and spot.json in a directory without a token are not
		// taken for spot's own.
		if wd, err := os.Getwd(); err == nil {
			token = append(token, filepath.Join(wd, oldTokenFile))
			config = append(config, filepath.Join(wd, oldCLIConfigFile))
			db = append(db, filepath.Join(wd, dbFile))
		}
	}
	return
}

func resolveFiles(say io.Writer, peek bool) Files {
	if isMember() {
		// No variable moves these and nothing is copied from anywhere.
		dir := memberDir()
		return Files{
			Token:  File{Path: filepath.Join(dir, tokenFile), Source: "default"},
			Config: File{Path: filepath.Join(dir, configFile), Source: "default"},
			DB:     File{Path: filepath.Join(dir, dbFile), Source: "default"},
		}
	}
	oldToken, oldConfig, oldDB := oldPlaces()
	moved := loadMigrated()
	changed := false
	one := func(key, env, def string, old []string, copyFn func(from, to string) error) File {
		if p := os.Getenv(env); p != "" {
			return File{Path: p, Source: "env", Env: env}
		}
		f := File{Path: def, Source: "default"}
		if _, err := os.Lstat(def); errors.Is(err, os.ErrNotExist) {
			for _, from := range old {
				if st, err := os.Stat(from); err != nil || !st.Mode().IsRegular() {
					continue
				}
				if peek {
					return File{Path: def, Source: "pending", From: from}
				}
				if err := copyFn(from, def); err != nil {
					if !errors.Is(err, os.ErrExist) {
						fmt.Fprintf(say, "spot: could not copy %s to %s: %v\n", from, def, err)
					}
					break
				}
				fmt.Fprintf(say, "spot: copied %s to %s (the old file is left in place)\n", from, def)
				moved[key] = from
				changed = true
				break
			}
		}
		if from := moved[key]; from != "" {
			if _, err := os.Stat(def); err == nil {
				f.Source, f.From = "migrated", from
			}
		}
		return f
	}
	files := Files{
		Token:  one("token", "SPOTIFY_TOKEN_PATH", filepath.Join(ConfigDir(), tokenFile), oldToken, copyFile),
		Config: one("config", "SPOT_CONFIG", filepath.Join(ConfigDir(), configFile), oldConfig, copyFile),
		DB:     one("db", "SPOT_DB_PATH", filepath.Join(DataDir(), dbFile), oldDB, copyDB),
	}
	if changed {
		saveMigrated(moved)
	}
	return files
}

func loadMigrated() map[string]string {
	out := map[string]string{}
	raw, err := os.ReadFile(filepath.Join(ConfigDir(), migratedFile))
	if err == nil {
		_ = json.Unmarshal(raw, &out)
	}
	return out
}

func saveMigrated(m map[string]string) {
	m["at"] = time.Now().UTC().Format(time.RFC3339)
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil || makePrivateDir(ConfigDir()) != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(ConfigDir(), migratedFile), append(raw, '\n'), 0o600)
}

// makePrivateDir makes a directory only its owner can read.
func makePrivateDir(dir string) error { return os.MkdirAll(dir, 0o700) }

// privateDirFor makes the directory one of spot's files is in. A directory
// spot chose is kept to its owner (0700) even when something else made it
// first; one named through an environment variable is the user's to
// arrange and is only created when missing.
func privateDirFor(f File) error {
	dir := filepath.Dir(f.Path)
	if err := makePrivateDir(dir); err != nil {
		return err
	}
	if f.Source == "env" {
		return nil
	}
	return os.Chmod(dir, 0o700)
}

// copyFile copies from to to with mode 0600. It never replaces a file:
// when to exists, by this process or another started at the same moment,
// it returns os.ErrExist and to is untouched.
func copyFile(from, to string) error {
	if err := makePrivateDir(filepath.Dir(to)); err != nil {
		return err
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(to), ".copy-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return placeNew(tmp.Name(), to)
}

// placeNew gives a finished temporary file its name, unless the name is
// taken.
func placeNew(tmp, to string) error {
	if err := os.Link(tmp, to); err != nil {
		if errors.Is(err, os.ErrExist) {
			return os.ErrExist
		}
		return err
	}
	return nil
}

// copyDB copies a database that may be open elsewhere: SQLite writes one
// consistent copy, with whatever still sits in the old file's journal.
func copyDB(from, to string) error {
	if err := makePrivateDir(filepath.Dir(to)); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(to), ".copy-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	tmp := filepath.Join(tmpDir, dbFile)
	db, err := sql.Open("sqlite", from+"?_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	_, err = db.ExecContext(context.Background(), "VACUUM INTO ?", tmp)
	_ = db.Close()
	if err != nil {
		return fmt.Errorf("read %s: %w", from, err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return placeNew(tmp, to)
}

// Describe says in a few words why a file is where it is.
func (f File) Describe() string {
	switch f.Source {
	case "env":
		return "set by " + f.Env
	case "migrated":
		return "copied from " + f.From
	case "pending":
		return "default; the next run copies it from " + f.From
	}
	return "default"
}

// tildePath shortens a path under the home directory for showing.
func tildePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" || home == "/" {
		return p
	}
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}
