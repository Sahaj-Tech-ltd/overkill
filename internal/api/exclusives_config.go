package api

import (
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"

	"github.com/Sahaj-Tech-ltd/overkill/internal/personality"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls/deployhours"
)

// Config keys that switch exclusives (config.get / config.update):
//
//	personality.level        off|subtle|witty|full ("none" = off); live
//	personality.language     language tag such as "en" or "pt-BR"
//	rewriter.enabled         bool; sessions created afterwards
//	ouroboros.enabled        bool; needs ouroboros.provider and a key; next start
//	compaction.strategy      auto|seahorse|lcm|legacy; next start
//	compaction.prompt_compress, reflexion.enabled, harness_digest.enabled,
//	standing_orders.inject, introspection.inject
//	                         bool; context engines (docs/context-engines.md);
//	                         chats created afterwards
//	deploy_hours.enabled     bool; sessions created afterwards
//	loop_detection.enabled   bool; sessions created afterwards
//	security.sandbox_enabled bool; checked against Docker in handleConfigUpdate;
//	                         sessions created afterwards
//	drift.intent_enabled     bool; live, running sessions included
//	features.<flag>          bool; any registered feature flag; live,
//	                         persisted to features.toml like features.set

var configLanguageTag = regexp.MustCompile(`^[A-Za-z]{2,3}(?:-[A-Za-z0-9]{2,8})*$`)

type exclusivesConfigPatch struct {
	level     *string
	language  *string
	rewriter  *bool
	ouroboros *bool
	strategy  *string
	deploy    *bool
	loops     *bool
	intent    *bool
	flags     map[string]bool
	engines   map[string]bool // context-engine switches, "section.key" → value
}

// contextEngineSwitches are the boolean context-engine keys config.update
// accepts. Session agents read them when they are created.
var contextEngineSwitches = map[string][2]string{
	"compaction.prompt_compress": {"compaction", "prompt_compress"},
	"reflexion.enabled":          {"reflexion", "enabled"},
	"harness_digest.enabled":     {"harness_digest", "enabled"},
	"standing_orders.inject":     {"standing_orders", "inject"},
	"introspection.inject":       {"introspection", "inject"},
}

func (s *Server) setContextEngineSwitch(key string, value bool) {
	switch key {
	case "compaction.prompt_compress":
		s.cfg.Compaction.PromptCompress = value
	case "reflexion.enabled":
		s.cfg.Reflexion.Enabled = value
	case "harness_digest.enabled":
		s.cfg.HarnessDigest.Enabled = value
	case "standing_orders.inject":
		s.cfg.StandingOrders.Inject = value
	case "introspection.inject":
		s.cfg.Introspection.Inject = value
	}
}

// applyExclusivesConfigPatch validates every exclusive key in patch, then
// applies them. Nothing is changed when any value is invalid. The caller
// holds s.mu for writing.
func (s *Server) applyExclusivesConfigPatch(patch map[string]interface{}) *RPCError {
	p, rpcErr := s.validateExclusivesConfigPatch(patch)
	if rpcErr != nil {
		return rpcErr
	}
	if p.level != nil {
		s.cfg.Personality.Level = *p.level
		s.funRT().setLevel(personality.ParseLevel(*p.level))
	}
	if p.language != nil {
		s.cfg.Personality.Language = *p.language
	}
	if p.rewriter != nil {
		s.cfg.Rewriter.Enabled = *p.rewriter
	}
	if p.ouroboros != nil {
		s.cfg.Ouroboros.Enabled = *p.ouroboros
	}
	if p.strategy != nil {
		s.cfg.Compaction.Strategy = *p.strategy
	}
	for key, value := range p.engines {
		s.setContextEngineSwitch(key, value)
	}
	if p.deploy != nil {
		s.cfg.DeployHours.Enabled = *p.deploy
	}
	if p.loops != nil {
		s.cfg.LoopDetection.Enabled = *p.loops
	}
	if p.intent != nil {
		s.cfg.Drift.IntentEnabled = *p.intent
		s.funRT().intent.setEnabled(*p.intent)
	}
	if len(p.flags) > 0 {
		for name, enabled := range p.flags {
			s.featureMgr.SetDefault(name, enabled)
		}
		if s.featuresPath != "" {
			if err := s.featureMgr.SaveToTOML(s.featuresPath); err != nil {
				log.Printf("api: config.update: save feature flags: %v", err)
			}
		}
	}
	return nil
}

func (s *Server) validateExclusivesConfigPatch(patch map[string]interface{}) (exclusivesConfigPatch, *RPCError) {
	var out exclusivesConfigPatch
	invalid := func(format string, args ...interface{}) (exclusivesConfigPatch, *RPCError) {
		return exclusivesConfigPatch{}, &RPCError{Code: InvalidParams, Message: fmt.Sprintf(format, args...)}
	}
	section := func(name string) (map[string]interface{}, bool, *RPCError) {
		raw, exists := patch[name]
		if !exists || raw == nil {
			return nil, false, nil
		}
		m, ok := raw.(map[string]interface{})
		if !ok {
			return nil, false, &RPCError{Code: InvalidParams, Message: name + " must be an object"}
		}
		return m, true, nil
	}

	if m, ok, err := section("personality"); err != nil {
		return exclusivesConfigPatch{}, err
	} else if ok {
		if v, exists := m["level"]; exists {
			str, isStr := v.(string)
			str = strings.ToLower(strings.TrimSpace(str))
			switch str {
			case "off", "none", "subtle", "witty", "full":
			default:
				isStr = false
			}
			if !isStr {
				return invalid("personality.level must be off, subtle, witty or full, got %v", v)
			}
			out.level = &str
		}
		if v, exists := m["language"]; exists {
			str, isStr := v.(string)
			str = strings.TrimSpace(str)
			if !isStr || (str != "" && !configLanguageTag.MatchString(str)) {
				return invalid("personality.language must be a language tag such as \"en\", got %v", v)
			}
			out.language = &str
		}
	}

	if m, ok, err := section("rewriter"); err != nil {
		return exclusivesConfigPatch{}, err
	} else if ok {
		if v, exists := m["enabled"]; exists {
			b, isBool := v.(bool)
			if !isBool {
				return invalid("rewriter.enabled must be a boolean, got %v", v)
			}
			out.rewriter = &b
		}
	}

	if m, ok, err := section("ouroboros"); err != nil {
		return exclusivesConfigPatch{}, err
	} else if ok {
		if v, exists := m["enabled"]; exists {
			b, isBool := v.(bool)
			if !isBool {
				return invalid("ouroboros.enabled must be a boolean, got %v", v)
			}
			if b {
				// Startup refuses an enabled Ouroboros without a provider and
				// key, so never persist one that would stop the next start.
				provider := strings.TrimSpace(s.cfg.Ouroboros.Provider)
				if provider == "" {
					return invalid("ouroboros.enabled needs ouroboros.provider set in config.toml first")
				}
				envVar := strings.ToUpper(provider) + "_API_KEY"
				if s.cfg.Ouroboros.APIKey == "" && os.Getenv(envVar) == "" {
					return invalid("ouroboros.enabled needs ouroboros.api_key or %s", envVar)
				}
			}
			out.ouroboros = &b
		}
	}

	if m, ok, err := section("compaction"); err != nil {
		return exclusivesConfigPatch{}, err
	} else if ok {
		if v, exists := m["strategy"]; exists {
			str, isStr := v.(string)
			str = strings.ToLower(strings.TrimSpace(str))
			candidate := s.cfg.Compaction
			candidate.Strategy = str
			if !isStr {
				return invalid("compaction.strategy must be auto, seahorse, lcm or legacy, got %v", v)
			}
			if _, err := candidate.ResolveStrategy(s.db != nil); err != nil {
				return invalid("%v", err)
			}
			out.strategy = &str
		}
	}

	for key, path := range contextEngineSwitches {
		m, ok, err := section(path[0])
		if err != nil {
			return exclusivesConfigPatch{}, err
		}
		if !ok {
			continue
		}
		v, exists := m[path[1]]
		if !exists {
			continue
		}
		b, isBool := v.(bool)
		if !isBool {
			return invalid("%s must be a boolean, got %v", key, v)
		}
		if out.engines == nil {
			out.engines = map[string]bool{}
		}
		out.engines[key] = b
	}
	for _, sw := range []struct {
		section string
		target  **bool
	}{{"deploy_hours", &out.deploy}, {"loop_detection", &out.loops}} {
		m, ok, err := section(sw.section)
		if err != nil {
			return exclusivesConfigPatch{}, err
		}
		if v, exists := m["enabled"]; ok && exists {
			b, isBool := v.(bool)
			if !isBool {
				return invalid("%s.enabled must be a boolean, got %v", sw.section, v)
			}
			*sw.target = &b
		}
	}
	if m, ok, err := section("drift"); err != nil {
		return exclusivesConfigPatch{}, err
	} else if ok {
		if v, exists := m["intent_enabled"]; exists {
			b, isBool := v.(bool)
			if !isBool {
				return invalid("drift.intent_enabled must be a boolean, got %v", v)
			}
			out.intent = &b
		}
	}

	if m, ok, err := section("features"); err != nil {
		return exclusivesConfigPatch{}, err
	} else if ok && len(m) > 0 {
		if s.featureMgr == nil {
			return invalid("feature flags are unavailable on this server")
		}
		out.flags = make(map[string]bool, len(m))
		for name, v := range m {
			b, isBool := v.(bool)
			if !isBool {
				return invalid("features.%s must be a boolean, got %v", name, v)
			}
			if s.featureMgr.Get(name) == nil {
				return invalid("features.%s is not a registered feature flag", name)
			}
			out.flags[name] = b
		}
	}
	return out, nil
}

// addExclusivesConfig adds the exclusive switches to a config.get result.
// The caller holds s.mu.
func (s *Server) addExclusivesConfig(result *ConfigGetResult) {
	if result == nil || s.cfg == nil {
		return
	}
	level := s.cfg.Personality.Level
	if level == "" {
		level = "off"
	}
	language := s.cfg.Personality.Language
	if language == "" {
		language = "en"
	}
	result.Personality = map[string]interface{}{"level": level, "language": language}
	result.Rewriter = map[string]interface{}{"enabled": s.cfg.Rewriter.Enabled}
	if result.Ouroboros == nil {
		result.Ouroboros = map[string]interface{}{}
	}
	result.Ouroboros["enabled"] = s.cfg.Ouroboros.Enabled
	result.Ouroboros["provider"] = s.cfg.Ouroboros.Provider
	if result.Compaction == nil {
		result.Compaction = map[string]interface{}{}
	}
	strategy := s.cfg.Compaction.Strategy
	if strategy == "" {
		strategy = "auto"
	}
	result.Compaction["strategy"] = strategy
	result.Compaction["prompt_compress"] = s.cfg.Compaction.PromptCompress
	result.Reflexion = map[string]interface{}{"enabled": s.cfg.Reflexion.Enabled}
	result.HarnessDigest = map[string]interface{}{"enabled": s.cfg.HarnessDigest.Enabled, "journal_alerts": s.cfg.HarnessDigest.JournalAlerts}
	result.StandingOrders = map[string]interface{}{"inject": s.cfg.StandingOrders.Inject}
	result.Introspection = map[string]interface{}{"inject": s.cfg.Introspection.Inject}
	result.DeployHours = map[string]interface{}{"enabled": s.cfg.DeployHours.Enabled, "action": s.cfg.DeployHours.Action, "timezone": s.cfg.DeployHours.Timezone}
	// summary is the configured windows and scope in words (the TUI row shows
	// it), active_window the risky window in force right now, if any.
	if gate, err := deployhours.New(s.cfg.DeployHours); err == nil {
		result.DeployHours["summary"] = gate.Describe()
		if name, ok := gate.ActiveWindow(timeNow()); ok {
			result.DeployHours["active_window"] = name
		}
	}
	result.LoopDetection = map[string]interface{}{"enabled": s.cfg.LoopDetection.Enabled, "action": s.cfg.LoopDetection.Action}
	if s.featureMgr != nil {
		flags := map[string]interface{}{}
		for _, f := range s.featureMgr.List() {
			flags[f.Name] = f.Default
		}
		result.Features = flags
	}
}
