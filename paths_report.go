package spot

import (
	"os"
	"path/filepath"

	"github.com/jefflaplante/aegis-plugin-sdk/pathsreport"
)

// PathsReport says which files a run uses and what chose them: the token,
// the config and the database, the two directories, the variables
// consulted, and any older place that still holds spot's files. It copies
// and creates nothing: a file the next run would copy over from an older
// place is named as such.
func PathsReport(version string) *pathsreport.Report {
	r := pathsreport.New("spot", version)
	files := PeekPaths()

	dirSource := func(env string) string {
		if filepath.IsAbs(os.Getenv(env)) {
			return "$" + env
		}
		return "default (no $" + env + ")"
	}
	r.Add("config directory", ConfigDir(), dirSource("XDG_CONFIG_HOME"))
	r.Add("data directory", DataDir(), dirSource("XDG_DATA_HOME"))

	source := func(f File) string {
		switch f.Source {
		case "env":
			return "$" + f.Env
		case "migrated":
			return "default; copied earlier from " + f.From
		case "pending":
			return "default"
		}
		return "default"
	}
	add := func(name string, f File) {
		e := r.Add(name, f.Path, source(f))
		if f.Source == "pending" {
			e.Note = "the next spot command copies it from " + f.From
		}
	}
	add("token", files.Token)
	add("config file", files.Config)
	add("database", files.DB)
	if e := pathsreport.Stat("", filepath.Join(ConfigDir(), migratedFile), ""); e.Exists {
		r.Add("migration record", filepath.Join(ConfigDir(), migratedFile), "")
	}

	r.AddEnv("XDG_CONFIG_HOME", "XDG_DATA_HOME", "SPOTIFY_TOKEN_PATH", "SPOT_CONFIG", "SPOT_DB_PATH", "CONDUIT_PLUGIN_DATA", "CONDUIT_DATA_DIR")
	r.AddSecretEnv("SPOTIFY_ID", "SPOTIFY_SECRET")
	r.Note("spot has one home whoever starts it: $CONDUIT_PLUGIN_DATA no longer decides where anything is. The plugin and the command line use the same files when they run as the same user with the same XDG and SPOT variables; `conduit plugins call spot paths` shows the plugin's own answer.")

	// Places older versions used. They hold a second copy at most; spot
	// reads none of them once the files are at the new place.
	old := r.FindOthers(filepath.Dir(files.DB.Path), pathsreport.ConduitCandidates("spot"), []string{oldTokenFile, tokenFile, configFile, dbFile})
	if wd, err := os.Getwd(); err == nil {
		// spot.db and spot.json in a directory without a token are not
		// taken for spot's own.
		old = append(old, r.FindOthers(filepath.Dir(files.Token.Path),
			[]pathsreport.Candidate{{Path: wd, Why: "working directory, where older versions kept their files"}}, []string{oldTokenFile})...)
	}
	told := map[string]bool{}
	for _, st := range old {
		if told[st.Path] {
			continue
		}
		told[st.Path] = true
		if files.Token.Source == "pending" || files.DB.Source == "pending" || files.Config.Source == "pending" {
			r.Warn("Files of an older spot are at %s and nothing is at the new place yet: the next spot command run this way copies them over (the old files stay).", st.Path)
			continue
		}
		r.Warn("Files of an older spot are still at %s. This run does not read them: it uses %s and %s. If a sign-in or a limit seems to be missing, it may be in the old files; otherwise they can be deleted.",
			st.Path, files.Token.Path, files.DB.Path)
	}
	return r
}
