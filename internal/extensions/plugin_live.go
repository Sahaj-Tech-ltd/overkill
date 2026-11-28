package extensions

import (
	"strconv"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/plugin"
)

// LivePluginsBackend reports plugins as the running plugin host sees them
// (running, starting, failed, crashed, disabled, with their tools, commands
// and last error) and turns them on or off in that host.
type LivePluginsBackend struct {
	root   string
	status func() []plugin.Status
	toggle func(name string, enabled bool) error
}

// NewLivePluginsBackend wraps a plugin host. toggle applies the change now
// and persists plugins.disabled.
func NewLivePluginsBackend(root string, status func() []plugin.Status, toggle func(string, bool) error) *LivePluginsBackend {
	return &LivePluginsBackend{root: root, status: status, toggle: toggle}
}

func (*LivePluginsBackend) Kind() Kind { return KindPlugin }

func (b *LivePluginsBackend) List() ([]Extension, error) {
	var statuses []plugin.Status
	if b.status != nil {
		statuses = b.status()
	}
	out := make([]Extension, 0, len(statuses))
	for _, s := range statuses {
		desc := s.Description
		if desc == "" {
			desc = "Plugin"
		}
		detail := []string{s.State}
		if s.Tools > 0 {
			detail = append(detail, strconv.Itoa(s.Tools)+" tools")
		}
		if s.Commands > 0 {
			detail = append(detail, strconv.Itoa(s.Commands)+" commands")
		}
		if s.LastError != "" {
			detail = append(detail, "error: "+s.LastError)
		}
		meta := map[string]string{
			"runtime_state":      s.State,
			"configured_enabled": strconv.FormatBool(!s.Disabled),
			"version":            s.Version,
			"tools_count":        strconv.Itoa(s.Tools),
			"commands_count":     strconv.Itoa(s.Commands),
			"restarts":           strconv.Itoa(s.Restarts),
			"tools":              strings.Join(s.ToolNames, ","),
			"commands":           strings.Join(s.CommandIDs, ","),
			"events":             strings.Join(s.Events, ","),
		}
		if s.LastError != "" {
			meta["last_error"] = s.LastError
		}
		out = append(out, Extension{Kind: KindPlugin, ID: s.Name, Name: s.Name, Description: desc + " · " + strings.Join(detail, " · "), Source: b.root, Enabled: !s.Disabled, CanToggle: b.toggle != nil, ToggleScope: "application", Metadata: meta})
	}
	return out, nil
}

func (b *LivePluginsBackend) Get(id string) (*Extension, error) { return findExtension(b, id) }

func (b *LivePluginsBackend) Enable(id string) error { return b.set(id, true) }

func (b *LivePluginsBackend) Disable(id string) error { return b.set(id, false) }

func (b *LivePluginsBackend) set(id string, enabled bool) error {
	if _, err := b.Get(id); err != nil {
		return err
	}
	if b.toggle == nil {
		return ErrUnsupported
	}
	return b.toggle(id, enabled)
}
