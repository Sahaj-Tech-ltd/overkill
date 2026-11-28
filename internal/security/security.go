package security

type ThreatLevel int

const (
	ThreatNone ThreatLevel = iota
	ThreatLow
	ThreatMedium
	ThreatHigh
	ThreatCritical
)

func (l ThreatLevel) String() string {
	switch l {
	case ThreatNone:
		return "none"
	case ThreatLow:
		return "low"
	case ThreatMedium:
		return "medium"
	case ThreatHigh:
		return "high"
	case ThreatCritical:
		return "critical"
	default:
		return "unknown"
	}
}

type Finding struct {
	Type        string
	Level       ThreatLevel
	Description string
	Match       string
	Confidence  float64
}

type ScanResult struct {
	Findings  []Finding
	MaxLevel  ThreatLevel
	Blocked   bool
	Sanitized string
	// Grants lists the deny-pattern ids a PermissionManager grant can
	// override for this input. Set by the command scanner when every
	// blocking hazard is overridable (Overridable) or was overridden.
	Grants []string
	// Overridable is true when the input is blocked only by hazards a user
	// grant can lift; an escalation prompt may then ask the user.
	Overridable bool
	// Overridden is true when existing grants lifted the block.
	Overridden bool
}

type Scanner interface {
	Scan(input string) (*ScanResult, error)
	Name() string
}
