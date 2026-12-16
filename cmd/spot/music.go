package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/jefflaplante/spot"
)

// Rooms, grouping, hand-off, whole playlists and albums, drafts and the
// agent's limits. A person at the command line is never limited.

// conduitCmd is spot as a plugin of a Conduit gateway: one JSON document
// in on stdin, one out on stdout.
func conduitCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "conduit <manifest|call|view> [name]",
		Short:  "Speak the Conduit plugin protocol (for the gateway, not for people)",
		Args:   cobra.RangeArgs(1, 2),
		Hidden: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			var stdin []byte
			if args[0] != "manifest" {
				if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice == 0 {
					b, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
					if err != nil {
						return err
					}
					stdin = b
				}
			}
			name := ""
			if len(args) > 1 {
				name = args[1]
			}
			return spot.RunPlugin(cmd.Context(), args[0], name, stdin, os.Stdout)
		},
	}
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func clock(ms int64) string {
	s := ms / 1000
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

func trackLine(t *spot.TrackView) string {
	if t == nil {
		return ""
	}
	if t.Artist != "" {
		return t.Artist + " — " + t.Title
	}
	return t.Title
}

// parsePosition reads "1:23", "83" (seconds) or "83s".
func parsePosition(s string) (int64, error) {
	if m, sec, ok := strings.Cut(s, ":"); ok {
		mm, err1 := strconv.Atoi(m)
		ss, err2 := strconv.Atoi(sec)
		if err1 != nil || err2 != nil || mm < 0 || ss < 0 || ss > 59 {
			return 0, fmt.Errorf("%q is not a position like 1:23", s)
		}
		return int64(mm*60+ss) * 1000, nil
	}
	n, err := strconv.Atoi(strings.TrimSuffix(s, "s"))
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%q is not a position like 1:23 or 83", s)
	}
	return int64(n) * 1000, nil
}

func onOff(args []string, at int, def bool) (bool, error) {
	if len(args) <= at {
		return def, nil
	}
	switch strings.ToLower(args[at]) {
	case "on", "true", "1":
		return true, nil
	case "off", "false", "0":
		return false, nil
	}
	return false, fmt.Errorf("expected on or off, got %q", args[at])
}

func addMusicCommands(root, playlistCmd *cobra.Command) {
	root.AddCommand(conduitCmd())
	// ---- rooms ----
	roomsCmd := &cobra.Command{
		Use:   "rooms",
		Short: "Show every room, what plays where, and the Spotify devices beside them",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			h, err := spot.LoadEverything(cmd.Context())
			if h == nil {
				return err
			}
			return emit(h, func() error {
				for _, g := range h.Groups {
					fmt.Printf("%s (%s, volume %d)\n", strings.Join(g.RoomNames(), " + "), g.State, g.Volume)
					if g.Track != nil {
						fmt.Printf("  %s  %s / %s\n", trackLine(g.Track), clock(g.PositionMS), clock(g.Track.DurationMS))
					}
					if len(g.Rooms) > 1 {
						for _, r := range g.Rooms {
							fmt.Printf("  %s: volume %d%s\n", r.Name, r.Volume, map[bool]string{true: ", muted"}[r.Muted])
						}
					} else if g.Rooms[0].Muted {
						fmt.Println("  muted")
					}
				}
				if err != nil {
					fmt.Fprintf(os.Stderr, "Spotify devices not listed: %v\n", err)
					return nil
				}
				fmt.Println("\nOther speakers (a phone or computer is listed only while its Spotify app was active recently):")
				if len(h.Connect) == 0 {
					fmt.Println("  none listed now")
				}
				for _, d := range h.Connect {
					state := "idle"
					if d.Playing {
						state = "playing " + trackLine(d.Track)
					}
					fmt.Printf("  %s (%s): %s\n", d.Name, d.Type, state)
				}
				return nil
			})
		},
	}
	var playIn, from, to string
	setCmd := &cobra.Command{
		Use:   "set --play-in <room,room>",
		Short: "Play the music in exactly these rooms: the others of the group are dropped",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := spot.SetRooms(cmd.Context(), splitList(playIn), from)
			if err != nil {
				return err
			}
			return emit(res, func() error { fmt.Println(res.Summary()); return nil })
		},
	}
	setCmd.Flags().StringVar(&playIn, "play-in", "", "rooms to play in, comma-separated")
	setCmd.Flags().StringVar(&from, "from", "", "a room of the group to change (default: the group that is playing)")
	_ = setCmd.MarkFlagRequired("play-in")
	moveCmd := &cobra.Command{
		Use:   "move --to <room,room | device>",
		Short: "Move the music to other rooms, or hand it to or from a phone or computer",
		Long: `Move what is playing somewhere else.

Between rooms the queue never stops. To or from a Spotify device (a phone,
a computer) it is a hand-off: the same track at the same place with the
rest of the queue, and the source stops only once the target is playing.
A phone or computer can be moved to only while Spotify lists it, which it
does while its Spotify app was active recently.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			res, err := spot.MoveMusic(cmd.Context(), splitList(to), from)
			if err != nil {
				return err
			}
			return emit(res, func() error { fmt.Println(res.Summary()); return nil })
		},
	}
	moveCmd.Flags().StringVar(&to, "to", "", "rooms (comma-separated) or one Spotify device")
	moveCmd.Flags().StringVar(&from, "from", "", "the room or device to move from (default: whatever is playing)")
	_ = moveCmd.MarkFlagRequired("to")
	roomsCmd.AddCommand(setCmd, moveCmd)
	root.AddCommand(roomsCmd)

	root.AddCommand(&cobra.Command{
		Use:   "gvol <room> <0-100>",
		Short: "Set the volume of the whole group a room is in, keeping the rooms' balance",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			level, err := strconv.Atoi(args[1])
			if err != nil {
				return fmt.Errorf("volume must be 0 to 100, got %q", args[1])
			}
			g, err := spot.SetGroupVolume(cmd.Context(), args[0], level)
			if err != nil {
				return err
			}
			return emit(g, func() error {
				fmt.Printf("%s: group volume %d\n", strings.Join(g.RoomNames(), " + "), g.Volume)
				return nil
			})
		},
	})
	root.AddCommand(&cobra.Command{
		Use:   "mute <room> [on|off]",
		Short: "Mute or unmute one room",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			on, err := onOff(args, 1, true)
			if err != nil {
				return err
			}
			r, err := spot.SetMute(cmd.Context(), args[0], on)
			if err != nil {
				return err
			}
			return emit(r, func() error {
				fmt.Printf("%s: %s\n", r.Name, map[bool]string{true: "muted", false: "unmuted"}[r.Muted])
				return nil
			})
		},
	})
	root.AddCommand(&cobra.Command{
		Use:     "previous <room>",
		Aliases: []string{"prev"},
		Short:   "Go back one track",
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := spot.Previous(cmd.Context(), args[0]); err != nil {
				return err
			}
			return emit(okResult{OK: true, Command: "previous", Zone: args[0]}, nil)
		},
	})
	root.AddCommand(&cobra.Command{
		Use:   "seek <room> <m:ss | seconds>",
		Short: "Move to a position in the current track",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ms, err := parsePosition(args[1])
			if err != nil {
				return err
			}
			if err := spot.Seek(cmd.Context(), args[0], ms); err != nil {
				return err
			}
			return emit(okResult{OK: true, Command: "seek", Zone: args[0]}, nil)
		},
	})

	// ---- a Spotify device ----
	root.AddCommand(&cobra.Command{
		Use:   "device <name> <pause|resume|next|previous|volume> [0-100]",
		Short: "Control a Spotify device that is not a Sonos room (a phone, a computer)",
		Args:  cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			var d *spot.ConnectDevice
			var err error
			if args[1] == "volume" {
				if len(args) != 3 {
					return fmt.Errorf("volume needs a level, 0 to 100")
				}
				level, perr := strconv.Atoi(args[2])
				if perr != nil {
					return fmt.Errorf("volume must be 0 to 100, got %q", args[2])
				}
				d, err = spot.ConnectVolume(cmd.Context(), args[0], level)
			} else {
				d, err = spot.ConnectTransport(cmd.Context(), args[0], args[1])
			}
			if err != nil {
				return err
			}
			return emit(d, func() error { fmt.Printf("%s: %s\n", d.Name, args[1]); return nil })
		},
	})

	// ---- whole playlists and albums ----
	playResult := func(res *spot.PlayResult, err error) error {
		if err != nil {
			return err
		}
		return emit(res, func() error { fmt.Println(res.Summary()); return nil })
	}
	playlistCmd.AddCommand(&cobra.Command{
		Use:   "play <playlist> <room>",
		Short: "Play one of your playlists in a room",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return playResult(spot.PlayPlaylist(cmd.Context(), args[1], args[0]))
		},
	})
	var yes bool
	deleteCmd := &cobra.Command{
		Use:   "delete <playlist>",
		Short: "Delete one of your playlists (asks for --yes)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				return fmt.Errorf("deleting a playlist cannot be undone here; pass --yes to delete %q", args[0])
			}
			name, err := spot.DeletePlaylist(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			return emit(map[string]any{"ok": true, "deleted": name}, func() error {
				fmt.Printf("deleted playlist: %s\n", name)
				return nil
			})
		},
	}
	deleteCmd.Flags().BoolVar(&yes, "yes", false, "really delete it")
	playlistCmd.AddCommand(deleteCmd)
	root.AddCommand(&cobra.Command{
		Use:   "album <album> <room>",
		Short: "Play an album in a room",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return playResult(spot.PlayAlbum(cmd.Context(), args[1], args[0]))
		},
	})

	// ---- drafts ----
	draftCmd := &cobra.Command{
		Use:   "draft",
		Short: "Playlists in the making: kept here, with a reason per track, until saved to Spotify",
	}
	showDraft := func(d *spot.Draft, err error) error {
		if err != nil {
			return err
		}
		return emit(d, func() error {
			state := "not saved"
			if d.Saved {
				state = "saved"
			} else if d.PlaylistID != "" {
				state = "changed since it was saved"
			}
			fmt.Printf("#%d %s: %d tracks, %s, %s\n", d.ID, d.Name, len(d.Tracks), clock(d.DurationMS()), state)
			if d.Why != "" {
				fmt.Printf("  %s\n", d.Why)
			}
			for i, t := range d.Tracks {
				fmt.Printf("  %2d. %s\n", i+1, trackLine(&t.TrackView))
				if t.Reason != "" {
					fmt.Printf("      %s\n", t.Reason)
				}
			}
			for _, u := range d.Unresolved {
				fmt.Printf("  not found: %s\n", u)
			}
			return nil
		})
	}
	var why, reason string
	inputs := func(queries []string) []spot.DraftInput {
		in := make([]spot.DraftInput, len(queries))
		for i, q := range queries {
			in[i] = spot.DraftInput{Query: q, Reason: reason}
		}
		return in
	}
	newCmd := &cobra.Command{
		Use:   "new <name> [track...]",
		Short: "Start a draft, with tracks if given",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return showDraft(spot.CreateDraft(cmd.Context(), args[0], why, inputs(args[1:])))
		},
	}
	newCmd.Flags().StringVar(&why, "why", "", "what the playlist is for")
	newCmd.Flags().StringVar(&reason, "reason", "", "why these tracks are in it")
	addCmd := &cobra.Command{
		Use:   "add <draft> <track...>",
		Short: "Add tracks to a draft",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return showDraft(spot.DraftAdd(cmd.Context(), args[0], inputs(args[1:])))
		},
	}
	addCmd.Flags().StringVar(&reason, "reason", "", "why these tracks are in it")
	draftCmd.AddCommand(newCmd, addCmd,
		&cobra.Command{
			Use: "list", Short: "List the drafts", Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error {
				ds, err := spot.ListDrafts(cmd.Context())
				if err != nil {
					return err
				}
				return emit(ds, func() error {
					tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
					for _, d := range ds {
						fmt.Fprintf(tw, "#%d\t%s\t%d tracks\t%s\n", d.ID, d.Name, len(d.Tracks),
							map[bool]string{true: "saved", false: "not saved"}[d.Saved])
					}
					return tw.Flush()
				})
			},
		},
		&cobra.Command{
			Use: "show <draft>", Short: "Show a draft and why each track is in it", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return showDraft(spot.GetDraft(cmd.Context(), args[0]))
			},
		},
		&cobra.Command{
			Use: "drop <draft> <track>", Short: "Take a track out of a draft", Args: cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				return showDraft(spot.DraftDrop(cmd.Context(), args[0], args[1]))
			},
		},
		&cobra.Command{
			Use: "save <draft>", Short: "Save a draft to Spotify as a private playlist (again: update it)", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				return showDraft(spot.SaveDraft(cmd.Context(), args[0]))
			},
		},
		&cobra.Command{
			Use: "play <draft> <room>", Short: "Play a draft in a room, saved or not", Args: cobra.ExactArgs(2),
			RunE: func(cmd *cobra.Command, args []string) error {
				return playResult(spot.PlayDraft(cmd.Context(), args[1], args[0]))
			},
		},
		&cobra.Command{
			Use: "delete <draft>", Short: "Delete a draft here (a playlist it was saved as stays in Spotify)", Args: cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				d, err := spot.DeleteDraft(cmd.Context(), args[0])
				if err != nil {
					return err
				}
				return emit(map[string]any{"ok": true, "deleted": d.Name}, func() error {
					fmt.Printf("deleted draft: %s\n", d.Name)
					return nil
				})
			},
		},
	)
	root.AddCommand(draftCmd)

	// ---- limits ----
	root.AddCommand(&cobra.Command{
		Use:   "limits",
		Short: "Show what the agent may do with the speakers, and what it did or was refused",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, cerr := spot.LoadConfig()
			log, _ := spot.RecentActions(cmd.Context(), 20)
			out := map[string]any{"agent": cfg.Agent, "quiet_now": cfg.Agent.Quiet(time.Now()), "log": log}
			if cerr != nil {
				out["config_error"] = cerr.Error()
			}
			return emit(out, func() error {
				if cerr != nil {
					fmt.Printf("The config file cannot be read, so the agent is allowed nothing the limits cover:\n  %v\n\n", cerr)
				}
				rooms := "every room"
				if len(cfg.Agent.Rooms) > 0 {
					rooms = strings.Join(cfg.Agent.Rooms, ", ")
				}
				quiet := cfg.Agent.QuietText()
				if quiet == "" {
					quiet = "none"
				}
				fmt.Printf("Loudest the agent may set: %d\nQuiet hours: %s\nRooms: %s\n", cfg.Agent.MaxVolume, quiet, rooms)
				fmt.Println("The agent starts music only when asked in a conversation. Your own taps and commands are never limited.")
				for _, a := range log {
					fmt.Printf("  %s  %-7s %s: %s\n", a.At.Local().Format("Jan 2 15:04"), a.Outcome, a.Tool, a.Detail)
				}
				return nil
			})
		},
	})
}
