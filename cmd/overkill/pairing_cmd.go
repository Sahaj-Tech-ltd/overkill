// Package main — pairing CLI commands for DM sender approval (§7.1.7).
package main

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/security"
)

var pairingCmd = &cobra.Command{
	Use:   "pairing",
	Short: "Manage DM pairing (sender identity verification)",
	Long: `DM pairing gates inbound messages behind one-time codes. Unknown
senders receive a pairing challenge; the owner approves with:

  overkill pairing approve <channel> <code>

  overkill pairing deny <channel> <sender-id>     block a sender (no more codes)
  overkill pairing remove <channel> <sender-id>   revoke an approval (new code next time)
  overkill pairing unblock <channel> <sender-id>  lift a block

Pairing is on by default for every DM-capable gateway; [gateways.pairing]
sets enabled, ttl_minutes (default 60), max_pending (default 3) and
per-channel "pairing" / "open" modes. The desktop app's Gateways panel
manages the same store.

Storage: JSON files in ~/.overkill/pairing/`,
}

var pairingApproveCmd = &cobra.Command{
	Use:   "approve <channel> <code>",
	Short: "Approve a pending pairing request",
	Args:  cobra.ExactArgs(2),
	RunE:  runPairingApprove,
}

var pairingListCmd = &cobra.Command{
	Use:   "list",
	Short: "List pending pairing requests and known senders",
	RunE:  runPairingList,
}

var pairingDenyCmd = &cobra.Command{
	Use:   "deny <channel> <sender-id>",
	Short: "Deny a sender: drop their code, revoke any approval and block them",
	Args:  cobra.ExactArgs(2),
	RunE:  runPairingDeny,
}

var pairingRemoveCmd = &cobra.Command{
	Use:   "remove <channel> <sender-id>",
	Short: "Revoke a sender's approval (they get a new code next time)",
	Args:  cobra.ExactArgs(2),
	RunE:  runPairingRemove,
}

var pairingUnblockCmd = &cobra.Command{
	Use:   "unblock <channel> <sender-id>",
	Short: "Lift a block placed with deny",
	Args:  cobra.ExactArgs(2),
	RunE:  runPairingUnblock,
}

func init() {
	pairingCmd.AddCommand(pairingApproveCmd)
	pairingCmd.AddCommand(pairingListCmd)
	pairingCmd.AddCommand(pairingDenyCmd)
	pairingCmd.AddCommand(pairingRemoveCmd)
	pairingCmd.AddCommand(pairingUnblockCmd)
	pairingListCmd.Flags().Bool("json", false, "Print pending requests and known senders as JSON")
	rootCmd.AddCommand(pairingCmd)
}

// pairingChannels names the DM-capable gateways that pair by default
// (gateway.DefaultPairingRequired); chat_gateways.go and more_gateways.go
// append theirs.
var pairingChannels = []string{"telegram", "discord", "whatsapp", "slack", "signal", "matrix", "mattermost", "email"}

func pairingDir() string {
	return filepath.Join(overkillHome(), "pairing")
}

func runPairingApprove(cmd *cobra.Command, args []string) error {
	channel, code := args[0], args[1]
	ps := security.NewPairingStore(pairingDir())
	sender, err := ps.ApproveCode(channel, code)
	if err != nil {
		return fmt.Errorf("pairing approve: %w", err)
	}
	fmt.Printf("✅ Approved sender %s on %s (added at %s)\n",
		sender.ID, sender.Channel, sender.AddedAt.Format("2006-01-02 15:04:05"))
	return nil
}

func runPairingList(cmd *cobra.Command, args []string) error {
	ps := security.NewPairingStore(pairingDir())

	pending, err := ps.ListPending()
	if err != nil {
		return fmt.Errorf("pairing list: %w", err)
	}
	known, err := ps.ListAllKnown()
	if err != nil {
		return fmt.Errorf("pairing list: %w", err)
	}
	blocked, err := ps.ListBlocked()
	if err != nil {
		return fmt.Errorf("pairing list: %w", err)
	}
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		type sender struct {
			Channel string `json:"channel"`
			ID      string `json:"id"`
			Code    string `json:"code,omitempty"`
			At      string `json:"at"`
			AddedBy string `json:"added_by,omitempty"`
		}
		out := struct {
			Pending []sender `json:"pending"`
			Known   []sender `json:"known"`
			Blocked []sender `json:"blocked"`
		}{Pending: []sender{}, Known: []sender{}, Blocked: []sender{}}
		for _, r := range pending {
			out.Pending = append(out.Pending, sender{Channel: r.Channel, ID: r.ID, Code: r.Code, At: r.CreatedAt.UTC().Format("2006-01-02T15:04:05Z")})
		}
		for _, s := range known {
			out.Known = append(out.Known, sender{Channel: s.Channel, ID: s.ID, At: s.AddedAt.UTC().Format("2006-01-02T15:04:05Z"), AddedBy: s.AddedBy})
		}
		for _, s := range blocked {
			out.Blocked = append(out.Blocked, sender{Channel: s.Channel, ID: s.ID, At: s.AddedAt.UTC().Format("2006-01-02T15:04:05Z"), AddedBy: s.AddedBy})
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
	}
	if len(pending) > 0 {
		fmt.Println("⏳ Pending pairing requests:")
		for _, r := range pending {
			fmt.Printf("  %s: code=%s sender=%s (created %s)\n",
				r.Channel, r.Code, r.ID, r.CreatedAt.Format("15:04:05"))
		}
	} else {
		fmt.Println("No pending pairing requests.")
	}

	if len(known) > 0 {
		fmt.Println("\n✅ Approved senders:")
		for _, s := range known {
			fmt.Printf("  %s: %s (added %s by %s)\n",
				s.Channel, s.ID, s.AddedAt.Format("2006-01-02 15:04"), s.AddedBy)
		}
	}
	if len(blocked) > 0 {
		fmt.Println("\n🚫 Blocked senders:")
		for _, s := range blocked {
			fmt.Printf("  %s: %s (blocked %s by %s)\n",
				s.Channel, s.ID, s.AddedAt.Format("2006-01-02 15:04"), s.AddedBy)
		}
	}
	return nil
}

func runPairingDeny(cmd *cobra.Command, args []string) error {
	channel, senderID := args[0], args[1]
	ps := security.NewPairingStore(pairingDir())
	if err := ps.DenySender(channel, senderID, "", "cli"); err != nil {
		return fmt.Errorf("pairing deny: %w", err)
	}
	fmt.Printf("🚫 Denied %s on %s: the bots ignore them until `overkill pairing unblock %s %s`\n", senderID, channel, channel, senderID)
	return nil
}

func runPairingRemove(cmd *cobra.Command, args []string) error {
	channel, senderID := args[0], args[1]
	ps := security.NewPairingStore(pairingDir())
	if err := ps.RemoveSender(channel, senderID, ""); err != nil {
		return fmt.Errorf("pairing remove: %w", err)
	}
	fmt.Printf("Removed %s from %s approved senders; they need a new pairing code\n", senderID, channel)
	return nil
}

func runPairingUnblock(cmd *cobra.Command, args []string) error {
	channel, senderID := args[0], args[1]
	ps := security.NewPairingStore(pairingDir())
	if err := ps.UnblockSender(channel, senderID, ""); err != nil {
		return fmt.Errorf("pairing unblock: %w", err)
	}
	fmt.Printf("Unblocked %s on %s; they get a pairing code next time they message\n", senderID, channel)
	return nil
}
