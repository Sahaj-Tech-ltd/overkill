package api

import (
	"fmt"
	"sort"

	"github.com/Sahaj-Tech-ltd/overkill/internal/orchestration"
)

// openOrchestrations lists the orchestration services of open sessions. It
// runs with s.mu read-locked (exclusivesStatus holds it).
func (s *Server) openOrchestrations() []*orchestration.Service {
	ids := make([]string, 0, len(s.sessionRuntimes))
	for id, rt := range s.sessionRuntimes {
		if rt != nil && rt.Orchestration != nil {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	out := make([]*orchestration.Service, 0, len(ids))
	for _, id := range ids {
		out = append(out, s.sessionRuntimes[id].Orchestration)
	}
	return out
}

// orchestrationFallback reports the host's fact, or why nothing is known yet.
func (s *Server) orchestrationFallback(e *Exclusive) {
	if host, ok := s.hostFeature(e.ID); ok {
		setState(e, host.State, host.Reason)
		return
	}
	if s.sessionRuntimeFactory == nil {
		setState(e, exclusiveUnwired, "this server has no session runtime factory, so sessions get no orchestration service")
		return
	}
	setState(e, exclusiveUnwired, "no session is open yet and the host did not report this feature")
}

func checkLATS(s *Server, e *Exclusive) {
	services := s.openOrchestrations()
	if len(services) == 0 {
		s.orchestrationFallback(e)
		return
	}
	races, reason := 0, ""
	available := false
	for _, svc := range services {
		races += len(svc.Status().Races)
		avail := svc.LATSAvailability()
		if avail.Available {
			available = true
			reason = avail.Reason
		} else if reason == "" {
			reason = avail.Reason
		}
	}
	if !available {
		setState(e, exclusiveUnavailable, reason)
		return
	}
	setState(e, exclusiveOn, fmt.Sprintf("%s; the first branch that completes with a positive score cancels the rest (orchestration.lats.cancel_losers_on_win), the winner's commit is kept on its own branch and losers are cleaned up; %d race(s) in open sessions", reason, races))
}

func checkContracts(s *Server, e *Exclusive) {
	services := s.openOrchestrations()
	if len(services) == 0 {
		s.orchestrationFallback(e)
		return
	}
	contracts := 0
	for _, svc := range services {
		if avail := svc.ContractsAvailability(); !avail.Available {
			setState(e, exclusiveUnwired, avail.Reason)
			return
		}
		contracts += len(svc.Status().ContractItems)
	}
	setState(e, exclusiveOn, fmt.Sprintf("delegate_task {contract} and Run autonomously start a fresh child agent whose fs and patch writes are scope-enforced (a denied write ends the run as violated); expected outputs are checked after every turn and acceptance commands decide completion; %d contract(s) in open sessions", contracts))
}

func checkFileState(s *Server, e *Exclusive) {
	services := s.openOrchestrations()
	if len(services) == 0 {
		s.orchestrationFallback(e)
		return
	}
	var reads, writes int64
	conflicts := 0
	for _, svc := range services {
		fs := svc.FileState()
		reads += fs.Reads
		writes += fs.Writes
		conflicts += len(fs.Conflicts)
	}
	setState(e, exclusiveOn, fmt.Sprintf("every fs and patch read and write by the main agent and its sub-agents is recorded; a sub-agent overwriting a file the main agent read, or two sub-agents writing one file, raises a conflict (Agents panel, Alerts). Open sessions: %d reads, %d writes, %d conflict(s)", reads, writes, conflicts))
}
