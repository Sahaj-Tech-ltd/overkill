package main

import "github.com/Sahaj-Tech-ltd/overkill/internal/config"

// overkillHomeDir is the runtime's data directory: OVERKILL_HOME when set,
// else %LOCALAPPDATA%\overkill on Windows, else ~/.overkill. It creates the
// directory. Every command that reads or writes Overkill state must use it
// (not os.UserHomeDir()/.overkill), or on Windows it looks somewhere the
// runtime never writes.
func overkillHomeDir() (string, error) {
	return config.ConfigDir()
}
