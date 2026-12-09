package main

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/gateway"
	emailbot "github.com/Sahaj-Tech-ltd/overkill/internal/gateway/email"
)

// emailStateFile records the last handled IMAP UID per account and folder.
const emailStateFile = "gateway-email-state.json"

// newEmailBot builds the email gateway from [gateways.email]. It validates
// the section (config.EmailConfig.Check) and does not connect; Run does.
func newEmailBot(cfg *config.Config, d *gateway.Dispatcher) (*emailbot.Bot, error) {
	e := cfg.Gateways.Email
	if err := e.Check(); err != nil {
		return nil, err
	}
	r := e.Resolved()
	home, err := config.ConfigDir()
	if err != nil {
		return nil, fmt.Errorf("email: overkill home: %w", err)
	}
	return emailbot.NewBot(emailbot.Config{
		IMAPHost:       r.IMAPHost,
		IMAPPort:       r.IMAPPort,
		IMAPTLS:        r.IMAPTLS,
		SMTPHost:       r.SMTPHost,
		SMTPPort:       r.SMTPPort,
		SMTPTLS:        r.SMTPTLS,
		Username:       r.Username,
		Password:       r.Password,
		FromAddress:    r.FromAddress,
		AllowedSenders: r.AllowedSenderList(),
		Folder:         r.Folder,
		PollInterval:   time.Duration(r.PollSeconds) * time.Second,
		RequireAuth:    r.RequireAuth,
		StatePath:      filepath.Join(home, emailStateFile),
		MaxTextLen:     cfg.Gateways.MaxTextLen,
		MaxImageBytes:  cfg.Gateways.MaxImageBytes,
	}, d)
}
