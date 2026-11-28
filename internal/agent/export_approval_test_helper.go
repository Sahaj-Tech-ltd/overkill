package agent

// CheckToolApprovalForTest exposes the tool approval gate to other packages'
// tests (the API wires the approval callback and needs to drive it).
func (a *Agent) CheckToolApprovalForTest(toolName, args string) bool {
	return a.checkToolApproval(toolName, args)
}

// PreToolScanForTest exposes the pre-execution scan (scanners plus the
// escalation prompt) to other packages' tests.
func (a *Agent) PreToolScanForTest(toolName, args string) (bool, string) {
	return a.preToolScan(toolName, args)
}
