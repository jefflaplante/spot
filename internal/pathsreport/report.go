// Package pathsreport builds the answer to "which files will this run use,
// and why those": the `paths` command and the `paths` plugin tool.
//
// The same file is kept in bujo, vesta, vitals, reps, fuel and spot, so all
// six print one shape. It reads the file system and the environment and
// writes nothing.
package pathsreport

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"
)

// Entry is one directory or file the run uses.
type Entry struct {
	// Name says what it is: "data directory", "database", "config file".
	Name string `json:"name"`
	// Path is empty for something the tool does not keep (see Note).
	Path string `json:"path,omitempty"`
	// Source says what chose the path: "--dir", "$REPS_DIR", "default".
	Source   string `json:"source,omitempty"`
	Exists   bool   `json:"exists"`
	Kind     string `json:"kind,omitempty"` // "dir" or "file"
	Bytes    int64  `json:"bytes,omitempty"`
	Modified string `json:"modified,omitempty"` // RFC 3339
	Mode     string `json:"mode,omitempty"`
	Note     string `json:"note,omitempty"`
}

// EnvVar is one environment variable the tool consults.
type EnvVar struct {
	Name string `json:"name"`
	Set  bool   `json:"set"`
	// Value is left out for a variable that holds a secret.
	Value string `json:"value,omitempty"`
}

// Store is a place that holds this tool's files but is not the one in use.
type Store struct {
	Path string `json:"path"`
	Why  string `json:"why"`
	// Conduit marks a Conduit plugin data directory.
	Conduit bool    `json:"conduit_plugin_data,omitempty"`
	Files   []Entry `json:"files"`
}

// Candidate is a place a store could be.
type Candidate struct {
	Path string
	Why  string
	// Conduit marks a Conduit plugin data directory.
	Conduit bool
}

// Report is everything `paths` prints.
type Report struct {
	Tool    string `json:"tool"`
	Version string `json:"version,omitempty"`
	// RunAs is "conduit plugin" when a gateway started the process, else
	// "command line".
	RunAs string `json:"run_as"`
	// Plugin is the plugin name the gateway gave ($CONDUIT_PLUGIN).
	Plugin      string   `json:"plugin,omitempty"`
	User        string   `json:"user,omitempty"`
	Home        string   `json:"home,omitempty"`
	Paths       []Entry  `json:"paths"`
	Env         []EnvVar `json:"env"`
	OtherStores []Store  `json:"other_stores"`
	Warnings    []string `json:"warnings"`
	// Notes are things worth knowing that are not a fault.
	Notes []string `json:"notes"`
}

// New starts a report for a tool: who runs it and as what.
func New(tool, version string) *Report {
	r := &Report{Tool: tool, Version: version, RunAs: "command line",
		Paths: []Entry{}, Env: []EnvVar{}, OtherStores: []Store{}, Warnings: []string{}, Notes: []string{}}
	if p := os.Getenv("CONDUIT_PLUGIN"); p != "" {
		r.RunAs, r.Plugin = "conduit plugin", p
	}
	if u, err := user.Current(); err == nil {
		r.User = u.Username
	}
	if home, err := os.UserHomeDir(); err == nil {
		r.Home = home
	}
	return r
}

// Stat describes one path as it is on disk now.
func Stat(name, path, source string) Entry {
	e := Entry{Name: name, Path: path, Source: source}
	if path == "" {
		return e
	}
	info, err := os.Stat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			e.Note = "cannot be read: " + reason(err)
		}
		return e
	}
	e.Exists = true
	e.Mode = fmt.Sprintf("%04o", info.Mode().Perm())
	e.Modified = info.ModTime().Format(time.RFC3339)
	if info.IsDir() {
		e.Kind = "dir"
	} else {
		e.Kind = "file"
		e.Bytes = info.Size()
	}
	return e
}

func reason(err error) string {
	if pe, ok := err.(*os.PathError); ok {
		return pe.Err.Error()
	}
	return err.Error()
}

// Add appends a path the run uses.
func (r *Report) Add(name, path, source string) *Entry {
	r.Paths = append(r.Paths, Stat(name, path, source))
	return &r.Paths[len(r.Paths)-1]
}

// None records something the tool does not keep as a file.
func (r *Report) None(name, note string) {
	r.Paths = append(r.Paths, Entry{Name: name, Note: note})
}

// AddEnv records the variables the tool reads paths from, with their values.
func (r *Report) AddEnv(names ...string) {
	for _, n := range names {
		v, ok := os.LookupEnv(n)
		r.Env = append(r.Env, EnvVar{Name: n, Set: ok && v != "", Value: v})
	}
}

// AddSecretEnv records variables that hold a secret: set or not, never the
// value.
func (r *Report) AddSecretEnv(names ...string) {
	for _, n := range names {
		r.Env = append(r.Env, EnvVar{Name: n, Set: os.Getenv(n) != ""})
	}
}

// Warn appends a warning.
func (r *Report) Warn(format string, args ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

// Note appends a note.
func (r *Report) Note(format string, args ...any) {
	r.Notes = append(r.Notes, fmt.Sprintf(format, args...))
}

// ConduitCandidates lists where a Conduit gateway run by this user would
// keep the plugin's private data: the directory it handed this process, the
// one under $CONDUIT_DATA_DIR and the one under ~/.conduit. A gateway whose
// config sets data_dir to somewhere else is not found from here.
func ConduitCandidates(plugin string) []Candidate {
	var out []Candidate
	if d := os.Getenv("CONDUIT_PLUGIN_DATA"); d != "" {
		out = append(out, Candidate{d, "Conduit plugin data, $CONDUIT_PLUGIN_DATA", true})
	}
	if d := os.Getenv("CONDUIT_DATA_DIR"); d != "" {
		out = append(out, Candidate{filepath.Join(d, "plugin-data", plugin), "Conduit plugin data under $CONDUIT_DATA_DIR", true})
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		out = append(out, Candidate{filepath.Join(home, ".conduit", "plugin-data", plugin), "Conduit plugin data under ~/.conduit", true})
	}
	return out
}

// same reports whether two paths name one place, through symlinks too.
func same(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return resolved(a) == resolved(b)
}

func resolved(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// FindOthers looks in each candidate directory other than inUse for the
// marker files, and records every directory that holds one as a second
// store. It returns the ones it added.
func (r *Report) FindOthers(inUse string, cands []Candidate, markers []string) []Store {
	seen := []string{}
	var found []Store
next:
	for _, c := range cands {
		if c.Path == "" || same(c.Path, inUse) {
			continue
		}
		for _, s := range seen {
			if same(s, c.Path) {
				continue next
			}
		}
		seen = append(seen, c.Path)
		var files []Entry
		for _, m := range markers {
			if e := Stat(m, filepath.Join(c.Path, m), ""); e.Exists {
				files = append(files, e)
			}
		}
		if len(files) == 0 {
			continue
		}
		st := Store{Path: c.Path, Why: c.Why, Conduit: c.Conduit, Files: files}
		r.OtherStores = append(r.OtherStores, st)
		found = append(found, st)
	}
	return found
}

// AddOthers is FindOthers with a warning for each second store. useIt says
// how to point this tool at a path (for the hint under a warning); it may
// be nil.
func (r *Report) AddOthers(inUse string, cands []Candidate, markers []string, useIt func(path string) string) {
	for _, c := range r.FindOthers(inUse, cands, markers) {
		var msg string
		switch {
		case c.Conduit && r.RunAs != "conduit plugin":
			msg = fmt.Sprintf("A Conduit plugin store for %s exists at %s, and this run uses %s. If the gateway's plugin uses that one, what you read and write here is not what the plugin sees.",
				r.Tool, c.Path, inUse)
			if useIt != nil {
				msg += " To work on the plugin's store: " + useIt(c.Path) + "."
			}
		case r.RunAs == "conduit plugin":
			msg = fmt.Sprintf("A second %s store exists at %s (%s). The plugin uses %s and never reads the other; something run by hand without pointing at the plugin's store probably wrote it.",
				r.Tool, c.Path, c.Why, inUse)
		default:
			msg = fmt.Sprintf("A second %s store exists at %s (%s). This run uses %s.", r.Tool, c.Path, c.Why, inUse)
		}
		r.Warnings = append(r.Warnings, msg)
	}
}

func size(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func when(rfc string) string {
	t, err := time.Parse(time.RFC3339, rfc)
	if err != nil {
		return rfc
	}
	return t.Format("2006-01-02 15:04 MST")
}

func (e Entry) state() string {
	if e.Path == "" {
		return ""
	}
	if !e.Exists {
		switch {
		case strings.HasPrefix(e.Note, "cannot be read"):
			return e.Note
		case e.Note != "":
			return "does not exist yet, " + e.Note
		}
		return "does not exist yet"
	}
	parts := []string{"exists"}
	if e.Kind == "file" {
		parts = append(parts, size(e.Bytes))
	}
	parts = append(parts, "mode "+e.Mode, "modified "+when(e.Modified))
	if e.Note != "" {
		parts = append(parts, e.Note)
	}
	return strings.Join(parts, ", ")
}

// Text is the report for a person at a terminal.
func (r *Report) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s", r.Tool)
	if r.Version != "" {
		fmt.Fprintf(&b, " %s", r.Version)
	}
	fmt.Fprintf(&b, " paths\n")
	fmt.Fprintf(&b, "run as: %s", r.RunAs)
	if r.Plugin != "" {
		fmt.Fprintf(&b, " (CONDUIT_PLUGIN=%s)", r.Plugin)
	}
	if r.User != "" {
		fmt.Fprintf(&b, ", user %s", r.User)
	}
	if r.Home != "" {
		fmt.Fprintf(&b, ", home %s", r.Home)
	}
	b.WriteString("\n\n")

	width := 0
	for _, e := range r.Paths {
		if len(e.Name) > width {
			width = len(e.Name)
		}
	}
	pad := strings.Repeat(" ", width+4)
	for _, e := range r.Paths {
		if e.Path == "" {
			fmt.Fprintf(&b, "  %-*s  %s\n", width, e.Name, e.Note)
			continue
		}
		fmt.Fprintf(&b, "  %-*s  %s\n", width, e.Name, e.Path)
		if e.Source != "" {
			fmt.Fprintf(&b, "%schosen by: %s\n", pad, e.Source)
		}
		fmt.Fprintf(&b, "%s%s\n", pad, e.state())
	}

	if len(r.Env) > 0 {
		b.WriteString("\nEnvironment\n")
		w := 0
		for _, v := range r.Env {
			if len(v.Name) > w {
				w = len(v.Name)
			}
		}
		for _, v := range r.Env {
			val := "not set"
			switch {
			case v.Set && v.Value != "":
				val = v.Value
			case v.Set:
				val = "set (value hidden)"
			}
			fmt.Fprintf(&b, "  %-*s  %s\n", w, v.Name, val)
		}
	}

	b.WriteString("\nOther stores found\n")
	if len(r.OtherStores) == 0 {
		b.WriteString("  none\n")
	}
	for _, s := range r.OtherStores {
		fmt.Fprintf(&b, "  %s  (%s)\n", s.Path, s.Why)
		for _, f := range s.Files {
			fmt.Fprintf(&b, "      %s: %s\n", f.Name, f.state())
		}
	}

	for _, n := range r.Notes {
		fmt.Fprintf(&b, "\nNote: %s\n", n)
	}
	for _, w := range r.Warnings {
		fmt.Fprintf(&b, "\nWARNING: %s\n", w)
	}
	return b.String()
}
