package main

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/jefflaplante/spot"
)

// accountsCmd shows whose Spotify account is which in Sonos, for a
// household where members have a spot of their own.
func accountsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "accounts",
		Short: "Whose Spotify account is which in Sonos (needs SPOT_HOUSE_DIR)",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			list, err := spot.SpeakerAccounts()
			if err != nil {
				return err
			}
			return emit(list, func() error {
				if len(list) == 0 {
					fmt.Println("No account numbers are written down.")
				}
				for _, l := range list {
					fmt.Println(l)
				}
				return nil
			})
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "forget <member>",
		Short: "Remove a member's account number",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if err := spot.ForgetSpeakerAccount(args[0]); err != nil {
				return err
			}
			fmt.Println("Removed.")
			return nil
		},
	})
	return cmd
}
