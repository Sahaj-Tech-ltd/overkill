package config

import "errors"

// SandboxUnavailableReason describes host execution when the sandbox is off.
// Workspace path checks and command deny patterns are not isolation.
const SandboxUnavailableReason = "execution sandbox off: tools run on the host"

// ErrSandboxUnsupported is returned (wrapped with the cause) when
// security.sandbox_enabled is true but the Docker sandbox cannot run here:
// no Docker CLI, the Docker engine is not running, or the image is missing
// with pull = "never". The request is never silently dropped.
var ErrSandboxUnsupported = errors.New("security.sandbox_enabled=true needs a running Docker engine")

// ValidateSupported checks the security values the runtime enforces. It does
// not contact Docker: whether the sandbox can actually run is checked when a
// session's tools are built (internal/sandbox), which refuses with
// ErrSandboxUnsupported instead of running tools on the host.
func (s SecurityConfig) ValidateSupported() error {
	return s.Sandbox.Validate()
}
