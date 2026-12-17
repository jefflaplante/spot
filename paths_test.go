package spot

import (
	"bytes"
	"context"
	"database/sql"
	"github.com/jefflaplante/aegis-plugin-sdk/protocol"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// freshHome gives a test an empty home for spot's files with nothing set
// through the environment, and returns the config and data directories.
func freshHome(t *testing.T) (cfgDir, dataDir string) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "data"))
	t.Setenv("SPOTIFY_TOKEN_PATH", "")
	t.Setenv("SPOT_CONFIG", "")
	t.Setenv("SPOT_DB_PATH", "")
	t.Setenv("CONDUIT_PLUGIN_DATA", "")
	t.Setenv("CONDUIT_DATA_DIR", "")
	t.Setenv("HOME", root)
	t.Chdir(t.TempDir())
	resetForTest()
	t.Cleanup(resetForTest)
	return filepath.Join(root, "config", "spot"), filepath.Join(root, "data", "spot")
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// makeDB writes a small database holding one marker row.
func makeDB(t *testing.T, path, marker string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE marker (v TEXT); INSERT INTO marker VALUES (?)`, marker); err != nil {
		t.Fatal(err)
	}
}

func dbMarker(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v string
	if err := db.QueryRow(`SELECT v FROM marker`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestFilesHaveOneHomeByDefault(t *testing.T) {
	cfgDir, dataDir := freshHome(t)
	var said bytes.Buffer
	f := resolveFiles(&said, false)
	eq(t, "token", f.Token, File{Path: filepath.Join(cfgDir, "token.json"), Source: "default"})
	eq(t, "config", f.Config, File{Path: filepath.Join(cfgDir, "config.json"), Source: "default"})
	eq(t, "db", f.DB, File{Path: filepath.Join(dataDir, "spot.db"), Source: "default"})
	eq(t, "said", said.String(), "")
	eq(t, "describe", f.Token.Describe(), "default")
}

func TestThePluginDataDirectoryNoLongerMovesAnything(t *testing.T) {
	cfgDir, dataDir := freshHome(t)
	t.Setenv("CONDUIT_PLUGIN_DATA", t.TempDir()) // empty: nothing to copy
	f := resolveFiles(&bytes.Buffer{}, false)
	eq(t, "token", f.Token.Path, filepath.Join(cfgDir, "token.json"))
	eq(t, "config", f.Config.Path, filepath.Join(cfgDir, "config.json"))
	eq(t, "db", f.DB.Path, filepath.Join(dataDir, "spot.db"))
}

func TestEnvironmentVariablesWin(t *testing.T) {
	freshHome(t)
	old := t.TempDir()
	writeFile(t, filepath.Join(old, ".spotify-cache"), "old token")
	t.Setenv("CONDUIT_PLUGIN_DATA", old)
	t.Setenv("SPOTIFY_TOKEN_PATH", "/somewhere/token")
	t.Setenv("SPOT_CONFIG", "/somewhere/config")
	t.Setenv("SPOT_DB_PATH", "/somewhere/db")
	var said bytes.Buffer
	f := resolveFiles(&said, false)
	eq(t, "token", f.Token, File{Path: "/somewhere/token", Source: "env", Env: "SPOTIFY_TOKEN_PATH"})
	eq(t, "config", f.Config, File{Path: "/somewhere/config", Source: "env", Env: "SPOT_CONFIG"})
	eq(t, "db", f.DB, File{Path: "/somewhere/db", Source: "env", Env: "SPOT_DB_PATH"})
	eq(t, "nothing copied, nothing said", said.String(), "")
	eq(t, "describe", f.DB.Describe(), "set by SPOT_DB_PATH")
}

func TestFirstRunCopiesFromThePluginDataDirectory(t *testing.T) {
	cfgDir, dataDir := freshHome(t)
	old := t.TempDir()
	writeFile(t, filepath.Join(old, ".spotify-cache"), "plugin token")
	writeFile(t, filepath.Join(old, "config.json"), `{"agent_name":"plugin"}`)
	makeDB(t, filepath.Join(old, "spot.db"), "plugin db")
	t.Setenv("CONDUIT_PLUGIN_DATA", old)
	// The working directory holds an older set too; the plugin's wins.
	writeFile(t, ".spotify-cache", "cwd token")
	writeFile(t, "spot.json", `{"agent_name":"cwd"}`)

	var said bytes.Buffer
	f := resolveFiles(&said, false)
	eq(t, "token copied", readFile(t, filepath.Join(cfgDir, "token.json")), "plugin token")
	eq(t, "config copied", readFile(t, filepath.Join(cfgDir, "config.json")), `{"agent_name":"plugin"}`)
	eq(t, "db copied", dbMarker(t, filepath.Join(dataDir, "spot.db")), "plugin db")
	eq(t, "token source", f.Token, File{Path: filepath.Join(cfgDir, "token.json"), Source: "migrated", From: filepath.Join(old, ".spotify-cache")})
	eq(t, "db source", f.DB.Source, "migrated")
	eq(t, "describe", f.Config.Describe(), "copied from "+filepath.Join(old, "config.json"))

	// Private where they land.
	eq(t, "token mode", mode(t, filepath.Join(cfgDir, "token.json")), os.FileMode(0o600))
	eq(t, "config dir mode", mode(t, cfgDir), os.FileMode(0o700))
	eq(t, "db mode", mode(t, filepath.Join(dataDir, "spot.db")), os.FileMode(0o600))
	eq(t, "data dir mode", mode(t, dataDir), os.FileMode(0o700))

	// The old files are left in place.
	eq(t, "old token", readFile(t, filepath.Join(old, ".spotify-cache")), "plugin token")
	eq(t, "old db", dbMarker(t, filepath.Join(old, "spot.db")), "plugin db")

	// Said once, a line per file.
	lines := strings.Split(strings.TrimSpace(said.String()), "\n")
	eq(t, "lines said", len(lines), 3)
	for _, l := range lines {
		if !strings.HasPrefix(l, "spot: copied "+old) || !strings.Contains(l, "left in place") {
			t.Fatalf("unexpected line %q", l)
		}
	}
	// A second run copies nothing and says nothing, and still knows
	// where the files came from.
	said.Reset()
	again := resolveFiles(&said, false)
	eq(t, "second run said", said.String(), "")
	eq(t, "second run", again, f)
}

func TestFirstRunCopiesFromTheWorkingDirectory(t *testing.T) {
	cfgDir, dataDir := freshHome(t)
	writeFile(t, ".spotify-cache", "cwd token")
	writeFile(t, "spot.json", `{"agent_name":"cwd"}`)
	makeDB(t, "spot.db", "cwd db")
	wd, _ := os.Getwd()

	var said bytes.Buffer
	f := resolveFiles(&said, false)
	eq(t, "token", readFile(t, filepath.Join(cfgDir, "token.json")), "cwd token")
	eq(t, "config", readFile(t, filepath.Join(cfgDir, "config.json")), `{"agent_name":"cwd"}`)
	eq(t, "db", dbMarker(t, filepath.Join(dataDir, "spot.db")), "cwd db")
	eq(t, "config from", f.Config.From, filepath.Join(wd, "spot.json"))
	eq(t, "old token stays", readFile(t, ".spotify-cache"), "cwd token")
	eq(t, "lines said", strings.Count(said.String(), "\n"), 3)
}

func TestADatabaseWithoutATokenBesideItIsNotTaken(t *testing.T) {
	_, dataDir := freshHome(t)
	makeDB(t, "spot.db", "someone else's")
	writeFile(t, "spot.json", `{}`)
	var said bytes.Buffer
	f := resolveFiles(&said, false)
	eq(t, "source", f.DB.Source, "default")
	eq(t, "said", said.String(), "")
	if exists(filepath.Join(dataDir, "spot.db")) {
		t.Fatal("a spot.db with no token beside it was copied")
	}
}

func TestMigrationNeverOverwrites(t *testing.T) {
	cfgDir, dataDir := freshHome(t)
	old := t.TempDir()
	writeFile(t, filepath.Join(old, ".spotify-cache"), "old token")
	writeFile(t, filepath.Join(old, "config.json"), "old config")
	makeDB(t, filepath.Join(old, "spot.db"), "old db")
	t.Setenv("CONDUIT_PLUGIN_DATA", old)
	writeFile(t, filepath.Join(cfgDir, "token.json"), "new token")
	makeDB(t, filepath.Join(dataDir, "spot.db"), "new db")

	var said bytes.Buffer
	f := resolveFiles(&said, false)
	eq(t, "token kept", readFile(t, filepath.Join(cfgDir, "token.json")), "new token")
	eq(t, "db kept", dbMarker(t, filepath.Join(dataDir, "spot.db")), "new db")
	eq(t, "token source", f.Token.Source, "default")
	// Only the config, which was missing, came over.
	eq(t, "config", readFile(t, filepath.Join(cfgDir, "config.json")), "old config")
	eq(t, "lines said", strings.Count(said.String(), "\n"), 1)

	// copyFile itself refuses a name that is taken.
	if err := copyFile(filepath.Join(old, ".spotify-cache"), filepath.Join(cfgDir, "token.json")); err != os.ErrExist {
		t.Fatalf("copyFile over a file: %v", err)
	}
	if err := copyDB(filepath.Join(old, "spot.db"), filepath.Join(dataDir, "spot.db")); err != os.ErrExist {
		t.Fatalf("copyDB over a file: %v", err)
	}
	eq(t, "token still kept", readFile(t, filepath.Join(cfgDir, "token.json")), "new token")
}

func TestTheDatabaseAndTokenLandInPrivateDirectories(t *testing.T) {
	cfgDir, dataDir := freshHome(t)
	// Something else made the directories first, open to all.
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := getDB(context.Background()); err != nil {
		t.Fatal(err)
	}
	eq(t, "data dir", mode(t, dataDir), os.FileMode(0o700))
	eq(t, "db", mode(t, filepath.Join(dataDir, "spot.db")), os.FileMode(0o600))
	eq(t, "tilde", tildePath(filepath.Join(mustHome(t), ".config", "spot")), "~/.config/spot")
}

func mustHome(t *testing.T) string {
	t.Helper()
	h, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	return h
}

// The paths report copies nothing: with an older store waiting it names
// the copy the next command would make, and leaves the new place empty.
func TestPathsReportCopiesNothing(t *testing.T) {
	cfgDir, dataDir := freshHome(t)
	old := t.TempDir()
	writeFile(t, filepath.Join(old, ".spotify-cache"), "plugin token")
	makeDB(t, filepath.Join(old, "spot.db"), "plugin db")
	t.Setenv("CONDUIT_PLUGIN", "spot")
	t.Setenv("CONDUIT_PLUGIN_DATA", old)
	t.Setenv("SPOTIFY_SECRET", "s3cret-value")

	res, err := NewPlugin(context.Background()).Call("paths", nil, protocol.CallContext{})
	if err != nil {
		t.Fatal(err)
	}
	if !res.OK {
		t.Fatalf("paths: %s", res.Error)
	}
	for _, want := range []string{"run as: conduit plugin", filepath.Join(cfgDir, "token.json"), filepath.Join(dataDir, "spot.db"),
		"the next spot command copies it from " + filepath.Join(old, ".spotify-cache"), "WARNING: Files of an older spot are at " + old, "set (value hidden)"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("the report lacks %q:\n%s", want, res.Content)
		}
	}
	if strings.Contains(res.Content, "s3cret-value") {
		t.Errorf("the report shows a secret:\n%s", res.Content)
	}
	for _, p := range []string{filepath.Join(cfgDir, "token.json"), filepath.Join(dataDir, "spot.db"), filepath.Join(cfgDir, "migrated.json")} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("the report created %s", p)
		}
	}

	// After a real run has copied them, the old files are leftovers.
	resolveFiles(&bytes.Buffer{}, false)
	text := PathsReport("test").Text()
	for _, want := range []string{"default; copied earlier from " + filepath.Join(old, ".spotify-cache"), "Files of an older spot are still at " + old} {
		if !strings.Contains(text, want) {
			t.Errorf("after the copy the report lacks %q:\n%s", want, text)
		}
	}
}

// Variables that name a file are reported as what chose it.
func TestPathsReportNamesTheVariable(t *testing.T) {
	freshHome(t)
	t.Setenv("CONDUIT_PLUGIN", "")
	t.Setenv("SPOT_DB_PATH", "/somewhere/db")
	text := PathsReport("test").Text()
	for _, want := range []string{"run as: command line", "/somewhere/db", "chosen by: $SPOT_DB_PATH", "Other stores found\n  none"} {
		if !strings.Contains(text, want) {
			t.Errorf("the report lacks %q:\n%s", want, text)
		}
	}
}
