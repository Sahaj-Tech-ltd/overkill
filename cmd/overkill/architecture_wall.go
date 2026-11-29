package main

import (
	"log"
	"path/filepath"

	"github.com/Sahaj-Tech-ltd/overkill/internal/config"
	"github.com/Sahaj-Tech-ltd/overkill/internal/walls"
)

// architectureWall builds the wall behind the wall_architecture tool from
// [architecture_wall]. A rules file that cannot be read is logged and the
// built-in rules still apply.
func architectureWall(cfg config.ArchitectureWallConfig, home string) *walls.ArchitectureWall {
	w := walls.NewArchitectureWall(walls.ArchitectureConfig{Enabled: cfg.IsEnabled(), StrictMode: cfg.StrictMode, ArchFile: cfg.RulesFile})
	if cfg.RulesFile == "" {
		return w
	}
	path := cfg.RulesFile
	if !filepath.IsAbs(path) && home != "" {
		path = filepath.Join(home, path)
	}
	if err := w.LoadRules(path); err != nil {
		log.Printf("architecture_wall.rules_file: %v", err)
	}
	return w
}
