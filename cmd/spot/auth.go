package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jefflaplante/spot"
	"github.com/spf13/cobra"
)

// authCmd is `spot auth` (sign in) and `spot auth status`.
func authCmd() *cobra.Command {
	var paste, listen bool
	cmd := &cobra.Command{
		Use:   "auth",
		Short: "Sign in to Spotify once and save the token",
		Long: fmt.Sprintf(`Sign in to Spotify once. spot saves the token and renews it by itself.

Spotify sends the browser back to the redirect address
  %[1]s
(SPOTIFY_REDIRECT_URI; it must be registered on your Spotify app). There
are two ways to catch that:

  --listen  spot listens on that address on this machine. Use it when the
            browser runs on this machine.
  --paste   Nothing listens. Open the printed address in any browser, sign
            in, and the browser ends on a page that cannot be loaded. Copy
            that page's whole address and paste it back to spot.

With neither flag spot chooses: paste over SSH or where there is no
display, listen otherwise.

A server with no browser, the tunnel way: on the computer that has a
browser, run
  %[2]s
and leave it open. On the server run
  spot auth --listen
and open the address it prints in the browser on your computer. The
tunnel carries the browser's last step to spot on the server.

The token goes to ~/.config/spot/token.json unless SPOTIFY_TOKEN_PATH
names another file. spot auth status shows where it is and whether it
works.`,
			spot.RedirectURI(), spot.TunnelCommand("<server>")),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := spot.AuthenticateWith(cmd.Context(), spot.AuthOptions{Paste: paste, Listen: listen,
				In: cmd.InOrStdin(), Out: cmd.ErrOrStderr()}); err != nil {
				return err
			}
			return emit(okResult{OK: true, Command: "auth"}, nil)
		},
	}
	cmd.Flags().BoolVar(&paste, "paste", false, "paste the address the browser ends on, instead of listening for it")
	cmd.Flags().BoolVar(&listen, "listen", false, "listen for the browser on the redirect address's port, also over SSH")
	cmd.MarkFlagsMutuallyExclusive("paste", "listen")

	cmd.AddCommand(&cobra.Command{
		Use:   "status",
		Short: "Show where spot keeps its files and whether the sign-in works",
		Long: `Print the three files spot keeps (token, config, database) with why each
is where it is, whether the token is there and when it runs out, and
whether Spotify renews it: spot asks for a new access token now and saves
it. Exits with an error when the sign-in does not work.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), 20*time.Second)
			defer cancel()
			rep := spot.CheckAuth(ctx)
			if err := emit(rep, func() error { return printAuthReport(rep) }); err != nil {
				return err
			}
			if !rep.RefreshOK {
				return errors.New("the Spotify sign-in does not work: " + rep.Refresh)
			}
			return nil
		},
	})
	return cmd
}

func printAuthReport(rep spot.AuthReport) error {
	there := func(ok bool) string {
		if ok {
			return "there"
		}
		return "not there"
	}
	row := func(name string, f spot.File, ok bool) {
		fmt.Printf("%-8s %s\n         %s; %s\n", name, f.Path, f.Describe(), there(ok))
	}
	row("token", rep.Files.Token, rep.TokenExists)
	row("config", rep.Files.Config, rep.ConfigExists)
	row("database", rep.Files.DB, rep.DBExists)
	fmt.Println()
	if rep.TokenError != "" {
		fmt.Println("token:    ", rep.TokenError)
	}
	switch {
	case rep.Expiry == nil:
		fmt.Println("expires:   unknown")
	case time.Until(*rep.Expiry) > 0:
		fmt.Printf("expires:   %s (in %s)\n", rep.Expiry.Local().Format("2006-01-02 15:04 MST"), time.Until(*rep.Expiry).Round(time.Minute))
	default:
		fmt.Printf("expires:   %s (run out; a refresh renews it)\n", rep.Expiry.Local().Format("2006-01-02 15:04 MST"))
	}
	fmt.Println("refresh:  ", rep.Refresh)
	return nil
}
