package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/settings"
)

var settingsJSON bool

// settingsGroupView is one registered settings group with its effective values.
type settingsGroupView struct {
	Key    string               `json:"key"`
	Values map[string]any       `json:"values"`
	Schema []settings.SettingUI `json:"schema"`
}

type settingsView struct {
	SettingsFile string              `json:"settings_file"`
	Exists       bool                `json:"exists"`
	ConfigFile   string              `json:"config_file"`
	Groups       []settingsGroupView `json:"groups"`
}

var settingsCmd = &cobra.Command{
	Use:   "settings",
	Short: "Show the effective settings.toml groups (defaults applied)",
	Long: `Shows every settings group registered by the runtime (for example
"agent" and "thinking") with its effective value after OVERKILL_HOME/settings.toml
and the declared defaults are applied, plus each field's description and bounds.

The main configuration (providers, gateways, security, ...) lives in config.toml:
use 'overkill config show' for that and 'overkill config set' to change it.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfgDir, err := config.ConfigDir()
		if err != nil {
			return fmt.Errorf("settings: cannot resolve config dir: %w", err)
		}
		if err := settings.LoadAll(cfgDir); err != nil {
			return fmt.Errorf("settings: load: %w", err)
		}
		view := buildSettingsView(cfgDir, settings.DefaultGroups())
		if configPath, err := config.ConfigPath(); err == nil {
			view.ConfigFile = configPath
		}
		if resolvedCfgPath != "" {
			view.ConfigFile = resolvedCfgPath
		}
		if settingsJSON {
			enc := json.NewEncoder(cmd.OutOrStdout())
			enc.SetIndent("", "  ")
			return enc.Encode(view)
		}
		printSettingsView(cmd, view)
		return nil
	},
	SilenceUsage: true,
}

func buildSettingsView(cfgDir string, groups []settings.Group) settingsView {
	path := filepath.Join(cfgDir, "settings.toml")
	_, statErr := os.Stat(path)
	view := settingsView{SettingsFile: path, Exists: statErr == nil, Groups: []settingsGroupView{}}
	for _, g := range groups {
		values := map[string]any{}
		collectSettingValues(reflect.ValueOf(g.Ptr), "", values)
		view.Groups = append(view.Groups, settingsGroupView{Key: g.Key, Values: values, Schema: settings.UISchema(g.Ptr)})
	}
	sort.Slice(view.Groups, func(i, j int) bool { return view.Groups[i].Key < view.Groups[j].Key })
	return view
}

// collectSettingValues mirrors settings.UISchema's key naming (setting tag,
// else lower-cased field name, dotted for nested structs).
func collectSettingValues(v reflect.Value, prefix string, out map[string]any) {
	for v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return
	}
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		key := f.Tag.Get("setting")
		if key == "" {
			key = strings.ToLower(f.Name)
		}
		if prefix != "" {
			key = prefix + "." + key
		}
		if f.Type.Kind() == reflect.Struct {
			collectSettingValues(v.Field(i), key, out)
			continue
		}
		out[key] = v.Field(i).Interface()
	}
}

func printSettingsView(cmd *cobra.Command, view settingsView) {
	w := cmd.OutOrStdout()
	state := "not present, defaults only"
	if view.Exists {
		state = "loaded"
	}
	fmt.Fprintf(w, "settings file: %s (%s)\n", view.SettingsFile, state)
	if view.ConfigFile != "" {
		fmt.Fprintf(w, "config file:   %s (see 'overkill config show')\n", view.ConfigFile)
	}
	for _, g := range view.Groups {
		fmt.Fprintf(w, "\n[%s]\n", g.Key)
		for _, s := range g.Schema {
			line := fmt.Sprintf("  %s = %v", s.Key, g.Values[s.Key])
			if s.Default != "" {
				line += fmt.Sprintf("  (default %s)", s.Default)
			}
			if s.Description != "" {
				line += "  " + s.Description
			}
			fmt.Fprintln(w, line)
		}
	}
}

func init() {
	settingsCmd.Flags().BoolVar(&settingsJSON, "json", false, "print JSON")
	rootCmd.AddCommand(settingsCmd)
}
