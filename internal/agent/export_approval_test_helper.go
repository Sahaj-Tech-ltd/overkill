package agent

// CheckToolApprovalForTest exposes the tool approval gate to other packages'
// tests (the API wires the approval callback and needs to drive it).
func (a *Agent) CheckToolApprovalForTest(toolName, args string) bool {
	return a.checkToolApproval(toolName, args)
}
