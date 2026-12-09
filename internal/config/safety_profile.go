package config

import (
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// LoadSafetyProfile reads the safety profile from a user.yaml file. It returns
// nil (and no error) when the file is missing, empty or names no profile, so
// callers keep their built-in behaviour. When a profile is named, the profile's
// defaults are applied first and every field written explicitly in the file
// then wins over them (an explicit `cost_cap_monthly: 0` removes the paranoid
// cap, an explicit `denied_tools: []` clears the remote list, and so on).
//
// Unlike LoadUserOverrides, nothing here starts from the yolo baseline: a
// field that neither the profile nor the file sets stays unset.
func LoadSafetyProfile(path string) (*UserOverrides, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("config: read user.yaml: %w", err)
	}
	return ParseSafetyProfile(data)
}

// ParseSafetyProfile is LoadSafetyProfile for bytes already in memory.
func ParseSafetyProfile(data []byte) (*UserOverrides, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil, nil
	}
	var probe struct {
		Profile string `yaml:"profile"`
	}
	if err := yaml.Unmarshal(data, &probe); err != nil {
		return nil, fmt.Errorf("config: parse user.yaml: %w", err)
	}
	if strings.TrimSpace(probe.Profile) == "" {
		return nil, nil
	}
	u := &UserOverrides{SchemaVersion: UserOverridesSchemaVersion}
	if err := ApplyProfile(u, probe.Profile); err != nil {
		return nil, err
	}
	profile := u.Profile
	// Second pass: the file's explicit fields overlay the profile defaults.
	if err := yaml.Unmarshal(data, u); err != nil {
		return nil, fmt.Errorf("config: parse user.yaml: %w", err)
	}
	u.Profile = profile
	migrateUserOverrides(u)
	return u, nil
}
