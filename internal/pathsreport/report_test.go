package pathsreport

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestStat(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.db"))
	if e := Stat("database", filepath.Join(dir, "a.db"), "default"); !e.Exists || e.Kind != "file" || e.Bytes != 1 || e.Mode != "0600" {
		t.Fatalf("file entry: %+v", e)
	}
	if e := Stat("data directory", dir, "default"); !e.Exists || e.Kind != "dir" {
		t.Fatalf("dir entry: %+v", e)
	}
	if e := Stat("database", filepath.Join(dir, "missing.db"), "default"); e.Exists || e.state() != "does not exist yet" {
		t.Fatalf("missing entry: %+v", e)
	}
}

func TestConduitCandidates(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CONDUIT_PLUGIN_DATA", "/given/by/gateway")
	t.Setenv("CONDUIT_DATA_DIR", "/srv/conduit")
	got := ConduitCandidates("demo")
	want := []string{"/given/by/gateway", "/srv/conduit/plugin-data/demo", filepath.Join(home, ".conduit", "plugin-data", "demo")}
	if len(got) != len(want) {
		t.Fatalf("candidates: %+v", got)
	}
	for i, c := range got {
		if c.Path != want[i] || !c.Conduit {
			t.Errorf("candidate %d: %+v, want %s", i, c, want[i])
		}
	}
}

func TestAddOthersFromTheCommandLine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CONDUIT_PLUGIN", "")
	t.Setenv("CONDUIT_PLUGIN_DATA", "")
	t.Setenv("CONDUIT_DATA_DIR", "")
	inUse := filepath.Join(home, ".local", "share", "demo")
	plugin := filepath.Join(home, ".conduit", "plugin-data", "demo")
	write(t, filepath.Join(inUse, "demo.db"))
	write(t, filepath.Join(plugin, "demo.db"))
	empty := filepath.Join(home, "empty")
	if err := os.MkdirAll(empty, 0o700); err != nil {
		t.Fatal(err)
	}

	r := New("demo", "1.0")
	cands := append([]Candidate{{Path: inUse, Why: "default location"}, {Path: empty, Why: "$DEMO_DIR"}}, ConduitCandidates("demo")...)
	r.AddOthers(inUse, cands, []string{"demo.db"}, func(p string) string { return "demo --dir " + p })

	if r.RunAs != "command line" {
		t.Fatalf("run as %q", r.RunAs)
	}
	if len(r.OtherStores) != 1 || r.OtherStores[0].Path != plugin {
		t.Fatalf("other stores: %+v", r.OtherStores)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "Conduit plugin store") || !strings.Contains(r.Warnings[0], "demo --dir "+plugin) {
		t.Fatalf("warnings: %q", r.Warnings)
	}
	text := r.Text()
	for _, want := range []string{"demo 1.0 paths", "run as: command line", "Other stores found", plugin, "WARNING:"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
}

func TestAddOthersAsThePlugin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	plugin := filepath.Join(home, ".conduit", "plugin-data", "demo")
	stray := filepath.Join(home, ".local", "share", "demo")
	t.Setenv("CONDUIT_PLUGIN", "demo")
	t.Setenv("CONDUIT_PLUGIN_DATA", plugin)
	t.Setenv("CONDUIT_DATA_DIR", "")
	write(t, filepath.Join(plugin, "demo.db"))
	write(t, filepath.Join(stray, "demo.db"))

	r := New("demo", "")
	cands := append([]Candidate{{Path: stray, Why: "default location"}}, ConduitCandidates("demo")...)
	r.AddOthers(plugin, cands, []string{"demo.db"}, nil)
	if r.RunAs != "conduit plugin" || r.Plugin != "demo" {
		t.Fatalf("run as %q plugin %q", r.RunAs, r.Plugin)
	}
	if len(r.OtherStores) != 1 || r.OtherStores[0].Path != stray {
		t.Fatalf("other stores: %+v", r.OtherStores)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "never reads the other") {
		t.Fatalf("warnings: %q", r.Warnings)
	}
}

func TestOneStoreThroughASymlinkIsNotASecond(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CONDUIT_PLUGIN", "")
	realDir := filepath.Join(home, "real")
	write(t, filepath.Join(realDir, "demo.db"))
	link := filepath.Join(home, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Skip("no symlinks here")
	}
	r := New("demo", "")
	r.AddOthers(realDir, []Candidate{{Path: link, Why: "default location"}}, []string{"demo.db"}, nil)
	if len(r.OtherStores) != 0 || len(r.Warnings) != 0 {
		t.Fatalf("a symlink to the store in use was reported: %+v", r.OtherStores)
	}
}

func TestSecretsStayOut(t *testing.T) {
	t.Setenv("DEMO_KEY", "s3cret-value")
	t.Setenv("DEMO_DIR", "/somewhere")
	r := New("demo", "")
	r.AddEnv("DEMO_DIR")
	r.AddSecretEnv("DEMO_KEY")
	text := r.Text()
	if strings.Contains(text, "s3cret-value") {
		t.Fatalf("the secret is in the report:\n%s", text)
	}
	if !strings.Contains(text, "set (value hidden)") || !strings.Contains(text, "/somewhere") {
		t.Fatalf("env section is wrong:\n%s", text)
	}
}
