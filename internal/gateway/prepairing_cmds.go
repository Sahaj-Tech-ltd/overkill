package gateway

import "fmt"

// isPrePairingCommand returns true for slash commands that are safe to
// execute before pairing approval. Only /help qualifies: it returns static
// text. Routing commands (/new, /attach, /follow, /unfollow, /end) change
// which session a chat is bound to, so in a shared group chat an unknown
// member could re-point the owner's conversation; they wait for approval.
func (d *Dispatcher) isPrePairingCommand(cmd string) bool {
	return cmd == "/help"
}

// PairingChallengeText is the reply an unknown sender gets with their code.
func PairingChallengeText(channel, code string) string {
	return fmt.Sprintf(
		"🔐 New sender — approval required.\n\nYour pairing code: **%s**\n\n"+
			"Ask the bot owner to approve it in the Overkill desktop app (Gateways → Pairing) or run: `overkill pairing approve %s %s`",
		code, channel, code,
	)
}
